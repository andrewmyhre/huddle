package client

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The session event stream (IMM-2467): GET .../events/stream, server-sent
// events (IMM-2407). WaitForReply and Watch follow it instead of polling, and
// poll when it is not available. The rules for "not available" are on
// eventStream.

// Stream timings. Vars so the tests can shorten them.
var (
	// streamRetryDefault is the wait before a reconnect until the server
	// says otherwise with a `retry:` field; it doubles per failure in a row.
	streamRetryDefault = 2 * time.Second
	// streamRetryMax caps that wait.
	streamRetryMax = 30 * time.Second
	// streamIdleTimeout is how long a connection may be silent before it is
	// dropped and reopened. The server writes a `: keep-alive` comment every
	// 15s, so three missed beats mean the connection is dead.
	streamIdleTimeout = 45 * time.Second
	// replyStreamRecheck is how long WaitForReply and Watch follow a quiet
	// stream before they read the session once anyway, in case the event
	// that would have woken them never came.
	replyStreamRecheck = 30 * time.Second
	// streamFailBudget is how long the stream may keep failing (a failure
	// is a connection that did not open, was dropped, or ended with a
	// retry-able event: error, with nothing received from the server in
	// between) before it is given up for polling. A restart of the API in a
	// deploy takes about a minute, so a count of attempts would give up
	// inside one.
	streamFailBudget = 90 * time.Second
)

// maxSSEFrame bounds one frame, so a server that never ends a line cannot
// grow the client without limit.
const maxSSEFrame = 16 << 20

// errStreamUnavailable is why a stream was given up for polling: it is
// never returned by WaitForReply or Watch, which poll instead.
type errStreamUnavailable struct{ reason string }

func (e *errStreamUnavailable) Error() string { return "the event stream is unavailable: " + e.reason }

// StreamError is the error of an `event: error` frame the server closed the
// stream with and said retrying cannot help (retry false): the caller is no
// longer authorized, say. WaitForReply and Watch return it.
type StreamError struct {
	// Reason is the server's reason: "unauthorized", for one.
	Reason string
}

func (e *StreamError) Error() string { return "the event stream was closed by the server: " + e.Reason }

type streamItemKind int

const (
	itemEvent   streamItemKind = iota // ev holds a stored event
	itemSkipped                       // the server skipped an undecodable event at seq
	itemEnd                           // event: end, the session is no longer live
	itemTimer                         // the wait elapsed with nothing to deliver
)

type streamItem struct {
	kind   streamItemKind
	ev     storedEvent
	seq    int64
	status string
}

// eventStream is one session's event stream, with its reconnect loop.
// A goroutine reads the connection and hands over frames; close stops it and
// waits for it, so nothing outlives the call that opened the stream.
//
// It reconnects with Last-Event-ID (and after_seq) set to the last seq it
// handed over, waiting the server's `retry` (else streamRetryDefault),
// doubled per failure in a row; it drops events at or before that seq, so a
// reconnect repeats none. It gives the stream up, as errStreamUnavailable,
// for the cases where polling can work and the stream cannot:
//
//   - 404, 405 or 501 on the route: a server without it. (A 404 for an
//     unknown session gets here too; the poll then reports it.)
//   - 429: the server's limit of open streams per user or project token.
//   - a 2xx that is not text/event-stream, or a data frame that is not an
//     event: something between is not the server's stream.
//   - failures for streamFailBudget in a row (see there).
//
// Any other error answer (401 and 403 among them) is returned as the
// *APIError: polling would meet the same one. `event: error` with retry
// false is a *StreamError.
type eventStream struct {
	c                    *Client
	projectID, sessionID string

	cancel context.CancelFunc
	items  chan streamItem
	done   chan struct{} // closed when the goroutine has exited
	err    error         // why items closed; read after it
	once   sync.Once

	// Owned by the goroutine.
	cursor   int64
	failures int
	// failingSince is when the current run of failures began; zero while
	// the last connection made progress.
	failingSince time.Time
	retry        time.Duration
}

// openEventStream starts following the session's events after seq.
func (c *Client) openEventStream(ctx context.Context, projectID, sessionID string, after int64) *eventStream {
	sctx, cancel := context.WithCancel(ctx)
	s := &eventStream{
		c: c, projectID: projectID, sessionID: sessionID,
		cancel: cancel, items: make(chan streamItem), done: make(chan struct{}),
		cursor: after, retry: streamRetryDefault,
	}
	go s.run(sctx)
	return s
}

// close stops the stream and waits for its goroutine. Safe to call twice.
func (s *eventStream) close() {
	s.once.Do(s.cancel)
	<-s.done
}

// next returns the stream's next item. wait > 0 bounds how long it blocks:
// an itemTimer then says nothing came. The errors are those of eventStream,
// ctx's, or the one the stream ended with.
func (s *eventStream) next(ctx context.Context, wait time.Duration) (streamItem, error) {
	var timer <-chan time.Time
	if wait > 0 {
		t := time.NewTimer(wait)
		defer t.Stop()
		timer = t.C
	}
	select {
	case it, ok := <-s.items:
		if !ok {
			<-s.done
			return streamItem{}, s.err
		}
		return it, nil
	case <-timer:
		return streamItem{kind: itemTimer}, nil
	case <-ctx.Done():
		return streamItem{}, ctx.Err()
	}
}

func (s *eventStream) send(ctx context.Context, it streamItem) bool {
	select {
	case s.items <- it:
		return true
	case <-ctx.Done():
		return false
	}
}

func (s *eventStream) run(ctx context.Context) {
	defer close(s.done)
	defer close(s.items)
	for {
		if !s.failingSince.IsZero() && time.Since(s.failingSince) >= streamFailBudget {
			s.err = &errStreamUnavailable{reason: fmt.Sprintf("%d failures over %v", s.failures, streamFailBudget)}
			return
		}
		if s.failures > 0 {
			// retry, doubled per failure in a row up to streamRetryMax; a
			// retry the server asked for above the cap is honoured as is.
			wait, limit := s.retry, max(streamRetryMax, s.retry)
			for i := 1; i < s.failures && wait < limit; i++ {
				wait = min(2*wait, limit)
			}
			t := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				t.Stop()
				s.err = ctx.Err()
				return
			case <-t.C:
			}
		}
		terminal, err := s.once1(ctx)
		if ctx.Err() != nil {
			s.err = ctx.Err()
			return
		}
		if terminal {
			s.err = err
			return
		}
	}
}

// once1 is one connection: terminal reports that the stream is over (err
// nil after an end frame); otherwise a failure was counted and the caller
// reconnects.
func (s *eventStream) once1(ctx context.Context) (terminal bool, err error) {
	conn, cancel := context.WithCancel(ctx)
	defer cancel()
	q := url.Values{"after_seq": {strconv.FormatInt(s.cursor, 10)}}
	req, err := http.NewRequestWithContext(conn, http.MethodGet, s.c.base+sessionPath(s.projectID, s.sessionID, "/events/stream")+"?"+q.Encode(), nil)
	if err != nil {
		return true, err
	}
	s.c.decorate(req)
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Cache-Control", "no-cache")
	if s.cursor > 0 {
		req.Header.Set("Last-Event-ID", strconv.FormatInt(s.cursor, 10))
	}
	resp, err := s.c.http.Do(req)
	if err != nil {
		s.fail()
		return false, nil
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound, resp.StatusCode == http.StatusMethodNotAllowed,
		resp.StatusCode == http.StatusNotImplemented, resp.StatusCode == http.StatusTooManyRequests:
		return true, &errStreamUnavailable{reason: "the server answered " + strconv.Itoa(resp.StatusCode)}
	case resp.StatusCode >= 500:
		s.fail()
		return false, nil
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return true, apiErrorFrom(resp.StatusCode, data)
	}
	if mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); mt != "text/event-stream" {
		return true, &errStreamUnavailable{reason: "the answer is not text/event-stream"}
	}

	// A silent connection is dropped after streamIdleTimeout; every line,
	// a keep-alive comment included, is proof of life.
	idle := time.AfterFunc(streamIdleTimeout, cancel)
	defer idle.Stop()

	rd := bufio.NewReader(resp.Body)
	var f sseFrame
	for {
		line, err := readSSELine(rd)
		if err != nil {
			// EOF without an end frame, a reset, or the idle drop.
			s.fail()
			return false, nil
		}
		idle.Reset(streamIdleTimeout)
		if line == "" {
			done, terminal, err := s.dispatch(ctx, &f)
			f = sseFrame{}
			if done {
				return terminal, err
			}
			continue
		}
		f.add(line, s)
		if f.comment {
			// Liveness: the server is there.
			s.progress()
			f.comment = false
		}
	}
}

// dispatch handles one complete frame. done is false to keep reading.
func (s *eventStream) dispatch(ctx context.Context, f *sseFrame) (done, terminal bool, err error) {
	if !f.has {
		return false, false, nil
	}
	switch f.event {
	case "", "message":
		var ev storedEvent
		if json.Unmarshal([]byte(f.data), &ev) != nil || ev.Seq <= 0 {
			return true, true, &errStreamUnavailable{reason: "a data frame that is not an event"}
		}
		s.progress()
		if ev.Seq <= s.cursor {
			return false, false, nil
		}
		s.cursor = ev.Seq
		if !s.send(ctx, streamItem{kind: itemEvent, ev: ev, seq: ev.Seq}) {
			return true, true, ctx.Err()
		}
	case "skipped":
		var p struct {
			Seq int64 `json:"seq"`
		}
		_ = json.Unmarshal([]byte(f.data), &p)
		if p.Seq == 0 {
			p.Seq, _ = strconv.ParseInt(f.id, 10, 64)
		}
		s.progress()
		if p.Seq > s.cursor {
			s.cursor = p.Seq
			if !s.send(ctx, streamItem{kind: itemSkipped, seq: p.Seq}) {
				return true, true, ctx.Err()
			}
		}
	case "end":
		var p struct {
			Status string `json:"status"`
		}
		_ = json.Unmarshal([]byte(f.data), &p)
		s.send(ctx, streamItem{kind: itemEnd, status: p.Status})
		return true, true, nil
	case "error":
		var p struct {
			Reason string `json:"reason"`
			Retry  bool   `json:"retry"`
		}
		_ = json.Unmarshal([]byte(f.data), &p)
		if !p.Retry {
			return true, true, &StreamError{Reason: p.Reason}
		}
		s.fail()
		return true, false, nil
	default:
		// A frame of a kind this client does not know: liveness only.
		s.progress()
	}
	return false, false, nil
}

// sseFrame is the fields of the frame being read.
type sseFrame struct {
	event, id, data string
	// has: a data or event field was seen, so a blank line dispatches.
	has bool
	// comment: the last line was a comment.
	comment bool
	hasData bool
}

// add reads one non-blank line: a comment, or a field. The retry field
// sets the stream's reconnect wait on the spot.
func (f *sseFrame) add(line string, s *eventStream) {
	if strings.HasPrefix(line, ":") {
		f.comment = true
		return
	}
	name, value, _ := strings.Cut(line, ":")
	value = strings.TrimPrefix(value, " ")
	switch name {
	case "event":
		f.event, f.has = value, true
	case "id":
		if !strings.Contains(value, "\x00") {
			f.id = value
		}
	case "data":
		if f.hasData {
			f.data += "\n"
		}
		f.data += value
		f.hasData, f.has = true, true
	case "retry":
		if ms, err := strconv.Atoi(value); err == nil && ms > 0 {
			s.retry = time.Duration(ms) * time.Millisecond
		}
	}
}

// readSSELine reads a line without its terminator (LF, CRLF or CR alone is
// not handled: the server writes LF).
func readSSELine(rd *bufio.Reader) (string, error) {
	var sb strings.Builder
	for {
		part, isPrefix, err := rd.ReadLine()
		if err != nil {
			return "", err
		}
		sb.Write(part)
		if sb.Len() > maxSSEFrame {
			return "", errors.New("sse line too long")
		}
		if !isPrefix {
			return sb.String(), nil
		}
	}
}

// fail counts a failure, noting when the run of them began.
func (s *eventStream) fail() {
	s.failures++
	if s.failingSince.IsZero() {
		s.failingSince = time.Now()
	}
}

// progress says the server was heard from: the run of failures is over.
func (s *eventStream) progress() { s.failures, s.failingSince = 0, time.Time{} }
