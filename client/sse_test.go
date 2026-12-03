package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// sseServer fakes the session endpoints a followed stream touches:
// the stream (one script per connection), the session read and the events
// page.
type sseServer struct {
	mu sync.Mutex
	// conns[i] serves stream connection i; past the end the last repeats.
	conns []func(w http.ResponseWriter, r *http.Request, f http.Flusher)
	// reqs is each stream request's Last-Event-ID, after_seq and Authorization.
	reqs []sseReq
	// detail answers session read i (repeating the last).
	detail         func(i int) string
	sessionGets    int
	eventGets      int
	sessionQueries []string
	noStreamRoute  bool // the stream route is not registered: the mux's 404
	// lastSeq is the session read's last_seq; noLastSeq leaves it out, as a
	// server older than the field does.
	lastSeq            int64
	noLastSeq          bool
	streamContentTypes string
	// events are the stored events the pages serve (seq order); visible,
	// when set, is how many page call i may see (repeating the last).
	events    func() []string
	visible   []int
	afterSeqs []int64
}

type sseReq struct{ lastID, afterSeq, auth, accept string }

func (s *sseServer) start(t *testing.T, opts ...Option) *Client {
	t.Helper()
	shortenWatch(t)
	oldPoll, oldFirst, oldMax, oldBudget := replyPollInterval, replyRetryFirst, replyRetryMax, replyRetryBudget
	oldRetry, oldRetryMax, oldIdle, oldRecheck, oldBudget := streamRetryDefault, streamRetryMax, streamIdleTimeout, replyStreamRecheck, streamFailBudget
	streamFailBudget = 5 * time.Second
	replyPollInterval = time.Millisecond
	streamRetryDefault, streamRetryMax, streamIdleTimeout, replyStreamRecheck = time.Millisecond, 4*time.Millisecond, 5*time.Second, 5*time.Second
	t.Cleanup(func() {
		replyPollInterval, replyRetryFirst, replyRetryMax, replyRetryBudget = oldPoll, oldFirst, oldMax, oldBudget
		streamRetryDefault, streamRetryMax, streamIdleTimeout, replyStreamRecheck, streamFailBudget = oldRetry, oldRetryMax, oldIdle, oldRecheck, oldBudget
	})
	base := "/api/v1/projects/" + testProject + "/sessions/" + testConv
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == base+"/events/stream" && !s.noStreamRoute:
			s.mu.Lock()
			i := len(s.reqs)
			s.reqs = append(s.reqs, sseReq{r.Header.Get("Last-Event-ID"), r.URL.Query().Get("after_seq"), r.Header.Get("Authorization"), r.Header.Get("Accept")})
			script := s.conns[min(i, len(s.conns)-1)]
			s.mu.Unlock()
			f, _ := w.(http.Flusher)
			script(w, r, f)
		case r.URL.Path == base:
			s.mu.Lock()
			i := s.sessionGets
			s.sessionGets++
			s.sessionQueries = append(s.sessionQueries, r.URL.RawQuery)
			s.mu.Unlock()
			body := s.detail(i)
			if !s.noLastSeq {
				body = strings.Replace(body, `{"session":{`, `{"session":{"last_seq":`+strconv.FormatInt(s.lastSeq, 10)+`,`, 1)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
		case r.URL.Path == base+"/events":
			s.mu.Lock()
			i := s.eventGets
			s.eventGets++
			after, _ := strconv.ParseInt(r.URL.Query().Get("after_seq"), 10, 64)
			s.afterSeqs = append(s.afterSeqs, after)
			var all []string
			if s.events != nil {
				all = s.events()
			}
			if len(s.visible) > 0 {
				all = all[:min(len(all), s.visible[min(i, len(s.visible)-1)])]
			}
			s.mu.Unlock()
			var page []string
			next := after
			for _, e := range all {
				if seq := seqOf(e); seq > after {
					page = append(page, e)
					next = seq
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"events":[` + strings.Join(page, ",") + `],"next_after_seq":` + strconv.FormatInt(next, 10) + `}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	checkNoStreamGoroutines(t)
	return New(srv.URL, nil, opts...)
}

func (s *sseServer) counts() (conns, sessions, events int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.reqs), s.sessionGets, s.eventGets
}

// checkNoStreamGoroutines fails the test if a stream's goroutine is still
// running once it and its servers are closed.
func checkNoStreamGoroutines(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		deadline := time.Now().Add(2 * time.Second)
		for {
			buf := make([]byte, 1<<20)
			stacks := string(buf[:runtime.Stack(buf, true)])
			if !strings.Contains(stacks, "client.(*eventStream).run") {
				return
			}
			if time.Now().After(deadline) {
				t.Errorf("an event stream goroutine outlived the test:\n%s", stacks)
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	})
}

// frames the scripts write.
func ssePrelude(w http.ResponseWriter, retryMS int) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	if retryMS > 0 {
		fmt.Fprintf(w, "retry: %d\n\n", retryMS)
	}
}

func sseData(w http.ResponseWriter, f http.Flusher, seq int64, ev string) {
	fmt.Fprintf(w, "id: %d\ndata: %s\n\n", seq, ev)
	f.Flush()
}

func sseRaw(w http.ResponseWriter, f http.Flusher, s string) {
	fmt.Fprint(w, s)
	f.Flush()
}

// hold keeps the connection open until the client goes away.
func hold(r *http.Request) { <-r.Context().Done() }

type script = func(w http.ResponseWriter, r *http.Request, f http.Flusher)

func openAnd(events ...string) script {
	return func(w http.ResponseWriter, r *http.Request, f http.Flusher) {
		ssePrelude(w, 1)
		f.Flush()
		for _, e := range events {
			sseRaw(w, f, e)
		}
		hold(r)
	}
}

func status(code int) script {
	return func(w http.ResponseWriter, r *http.Request, f http.Flusher) {
		errorAnswer(w, code)
	}
}

// detailAfter answers an open message p1 until read n, then the completed one.
func detailAfter(n int) func(int) string {
	return func(i int) string {
		if i < n {
			return waitDetail("running", waitMsg("1", ""))
		}
		return waitDetail("idle", waitMsg("1", completed+`,"reply":"hello"`))
	}
}

func TestWaitForReplyFollowsTheStreamWithoutPolling(t *testing.T) {
	s := &sseServer{detail: detailAfter(1)}
	s.conns = []script{func(w http.ResponseWriter, r *http.Request, f http.Flusher) {
		ssePrelude(w, 1)
		f.Flush()
		sseData(w, f, 1, turnStarted(t, 1, "p1"))
		sseRaw(w, f, ": keep-alive\n\n")
		sseData(w, f, 2, message(t, 2, "main", "hi"))
		time.Sleep(60 * time.Millisecond) // quiet: a poll would show here
		sseData(w, f, 3, turnCompleted(t, 3, "p1", true))
		hold(r)
	}}
	c := s.start(t, WithToken("tok"))
	m, err := c.WaitForReply(boundedCtx(t), testProject, testConv, "p1")
	if err != nil {
		t.Fatal(err)
	}
	if m.Reply != "hello" {
		t.Errorf("reply %q", m.Reply)
	}
	conns, sessions, events := s.counts()
	// One read to find the message, one for the answer; nothing between.
	if conns != 1 || sessions != 2 || events != 0 {
		t.Errorf("stream connections %d, session reads %d, event pages %d; want 1, 2, 0", conns, sessions, events)
	}
	if got := s.reqs[0]; got.auth != "Bearer tok" || got.accept != "text/event-stream" || got.afterSeq != "0" || got.lastID != "" {
		t.Errorf("first request %+v", got)
	}
	for _, q := range s.sessionQueries {
		if q != "since=p1" {
			t.Errorf("session read query %q, want since=p1", q)
		}
	}
}

func TestWaitForReplyIgnoresOtherPromptsCompletion(t *testing.T) {
	var released atomic.Bool
	s := &sseServer{detail: func(int) string {
		if released.Load() {
			return waitDetail("idle", waitMsg("1", completed+`,"reply":"hello"`))
		}
		return waitDetail("running", waitMsg("1", ""))
	}}
	s.conns = []script{func(w http.ResponseWriter, r *http.Request, f http.Flusher) {
		ssePrelude(w, 1)
		f.Flush()
		sseData(w, f, 1, turnCompleted(t, 1, "p0", true)) // an earlier prompt's turn
		time.Sleep(40 * time.Millisecond)
		released.Store(true)
		sseData(w, f, 2, turnCompleted(t, 2, "p1", true))
		hold(r)
	}}
	c := s.start(t)
	if _, err := c.WaitForReply(boundedCtx(t), testProject, testConv, "p1"); err != nil {
		t.Fatal(err)
	}
	if _, sessions, _ := s.counts(); sessions != 2 {
		t.Errorf("%d session reads, want 2: another prompt's completion must not wake the wait", sessions)
	}
}

func TestWaitForReplyPollsOnUntilTheMessageCompletesAfterItsEvent(t *testing.T) {
	// The event leads the stored message: the first read after it still
	// shows the turn open, so the wait polls on rather than wait for an
	// event that has already come.
	s := &sseServer{detail: detailAfter(3)}
	s.conns = []script{openAnd(turnCompleted2(t, 1, "p1"))}
	c := s.start(t)
	m, err := c.WaitForReply(boundedCtx(t), testProject, testConv, "p1")
	if err != nil {
		t.Fatal(err)
	}
	if m.Reply != "hello" {
		t.Errorf("reply %q", m.Reply)
	}
}

// turnCompleted2 is a data frame for a completion.
func turnCompleted2(t *testing.T, seq int64, prompt string) string {
	return "id: " + strconv.FormatInt(seq, 10) + "\ndata: " + turnCompleted(t, seq, prompt, true) + "\n\n"
}

func TestWaitForReplyReconnectsWithLastEventID(t *testing.T) {
	s := &sseServer{detail: detailAfter(1)}
	s.conns = []script{
		func(w http.ResponseWriter, r *http.Request, f http.Flusher) {
			ssePrelude(w, 1)
			f.Flush()
			sseData(w, f, 1, turnStarted(t, 1, "p1"))
			sseData(w, f, 2, message(t, 2, "main", "hi"))
			// returns: the connection drops with no end frame
		},
		func(w http.ResponseWriter, r *http.Request, f http.Flusher) {
			ssePrelude(w, 1)
			f.Flush()
			sseData(w, f, 2, message(t, 2, "main", "hi")) // repeated
			sseData(w, f, 3, turnCompleted(t, 3, "p1", true))
			hold(r)
		},
	}
	c := s.start(t)
	if _, err := c.WaitForReply(boundedCtx(t), testProject, testConv, "p1"); err != nil {
		t.Fatal(err)
	}
	conns, sessions, _ := s.counts()
	if conns != 2 || sessions != 2 {
		t.Fatalf("connections %d, session reads %d; want 2, 2", conns, sessions)
	}
	if got := s.reqs[1]; got.lastID != "2" || got.afterSeq != "2" {
		t.Errorf("reconnect %+v, want Last-Event-ID 2 and after_seq 2", got)
	}
}

// watchSeqs runs Watch on the server and returns the seqs delivered.
func watchSeqs(t *testing.T, c *Client, opts ...WatchOption) ([]int64, error) {
	t.Helper()
	var (
		mu   sync.Mutex
		seqs []int64
	)
	err := c.Watch(boundedCtx(t), testProject, testConv, Handlers{Any: func(e Event) error {
		mu.Lock()
		defer mu.Unlock()
		seqs = append(seqs, e.Seq)
		return nil
	}}, opts...)
	return seqs, err
}

func watchDetail(endAt int) func(int) string {
	return func(i int) string {
		if i < endAt {
			return waitDetail("running")
		}
		return waitDetail("stopped")
	}
}

func TestWatchFollowsTheStreamAcrossAReconnect(t *testing.T) {
	s := &sseServer{detail: watchDetail(1)}
	s.conns = []script{
		func(w http.ResponseWriter, r *http.Request, f http.Flusher) {
			ssePrelude(w, 1)
			f.Flush()
			sseData(w, f, 1, heartbeat(t, 1))
			sseData(w, f, 2, heartbeat(t, 2))
		},
		func(w http.ResponseWriter, r *http.Request, f http.Flusher) {
			ssePrelude(w, 1)
			f.Flush()
			sseData(w, f, 2, heartbeat(t, 2)) // a repeat
			sseData(w, f, 3, heartbeat(t, 3))
			sseData(w, f, 4, heartbeat(t, 4))
			sseRaw(w, f, "event: end\ndata: {\"status\":\"stopped\"}\n\n")
		},
	}
	c := s.start(t)
	seqs, err := watchSeqs(t, c)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(seqs) != "[1 2 3 4]" {
		t.Errorf("delivered %v, want [1 2 3 4] once each", seqs)
	}
	conns, sessions, events := s.counts()
	// The stream opens after one pass over the pages and one status read;
	// the end frame is followed by a pass, one status read and a last pass.
	if conns != 2 || sessions != 2 || events != 3 {
		t.Errorf("connections %d, session reads %d, event pages %d; want 2, 2, 3", conns, sessions, events)
	}
	if got := s.reqs[0]; got.afterSeq != "0" {
		t.Errorf("first stream request %+v", got)
	}
	if got := s.reqs[1]; got.lastID != "2" {
		t.Errorf("reconnect %+v, want Last-Event-ID 2", got)
	}
}

func TestWatchEndFrameThenTheSessionDecides(t *testing.T) {
	// The end frame does not end Watch by itself: an idle session keeps it
	// going (polling), and a stopped one ends it.
	var gets int
	s := &sseServer{}
	s.detail = func(i int) string {
		gets = i
		if i == 0 {
			return waitDetail("running")
		}
		if i < 3 {
			return waitDetail("idle")
		}
		return waitDetail("stopped")
	}
	s.conns = []script{func(w http.ResponseWriter, r *http.Request, f http.Flusher) {
		ssePrelude(w, 1)
		sseRaw(w, f, "event: end\ndata: {\"status\":\"idle\"}\n\n")
	}}
	c := s.start(t)
	if _, err := watchSeqs(t, c); err != nil {
		t.Fatal(err)
	}
	if conns, _, _ := s.counts(); conns != 1 {
		t.Errorf("%d connections, want 1: after an end frame Watch polls", conns)
	}
	if gets < 3 {
		t.Errorf("session read %d times, want it polled to the stopped status", gets)
	}
}

func TestStreamKeepAliveCommentsAreLiveness(t *testing.T) {
	s := &sseServer{detail: detailAfter(1)}
	s.conns = []script{func(w http.ResponseWriter, r *http.Request, f http.Flusher) {
		ssePrelude(w, 1)
		f.Flush()
		for i := 0; i < 12; i++ {
			sseRaw(w, f, ": keep-alive\n\n")
			time.Sleep(10 * time.Millisecond)
		}
		sseData(w, f, 1, turnCompleted(t, 1, "p1", true))
		hold(r)
	}}
	c := s.start(t)
	streamIdleTimeout = 60 * time.Millisecond // shorter than the quiet, longer than a beat
	if _, err := c.WaitForReply(boundedCtx(t), testProject, testConv, "p1"); err != nil {
		t.Fatal(err)
	}
	if conns, _, _ := s.counts(); conns != 1 {
		t.Errorf("%d connections, want 1: keep-alives must hold the stream open", conns)
	}
}

func TestStreamSilentConnectionIsDropped(t *testing.T) {
	s := &sseServer{detail: detailAfter(1)}
	s.conns = []script{
		openAnd(), // opens and says nothing
		openAnd(turnCompleted2(t, 1, "p1")),
	}
	c := s.start(t)
	streamIdleTimeout = 40 * time.Millisecond
	if _, err := c.WaitForReply(boundedCtx(t), testProject, testConv, "p1"); err != nil {
		t.Fatal(err)
	}
	if conns, _, _ := s.counts(); conns != 2 {
		t.Errorf("%d connections, want 2: the silent one is dropped and reopened", conns)
	}
}

func TestStreamAuthFailureIsReturnedNotPolled(t *testing.T) {
	for _, code := range []int{401, 403} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			s := &sseServer{detail: detailAfter(99), conns: []script{status(code)}}
			c := s.start(t)
			_, err := c.WaitForReply(boundedCtx(t), testProject, testConv, "p1")
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.Status != code {
				t.Fatalf("err = %v, want an APIError %d", err, code)
			}
			if _, sessions, _ := s.counts(); sessions != 1 {
				t.Errorf("%d session reads, want 1: an auth failure is not polled around", sessions)
			}

			s2 := &sseServer{detail: watchDetail(99), conns: []script{status(code)}}
			c2 := s2.start(t)
			_, err = watchSeqs(t, c2)
			if !errors.As(err, &apiErr) || apiErr.Status != code {
				t.Fatalf("Watch err = %v, want an APIError %d", err, code)
			}
		})
	}
}

func TestStreamUnavailableFallsBackToPolling(t *testing.T) {
	for name, sc := range map[string]script{
		"404": status(404), "405": status(405), "501": status(501), "429": status(429),
		"not an event stream": func(w http.ResponseWriter, r *http.Request, f http.Flusher) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html>"))
		},
		"data that is not an event": openAnd("data: hello\n\n"),
		"an event with no seq":      openAnd("data: {\"kind\":\"heartbeat\"}\n\n"),
		"failures past the budget":  status(503),
	} {
		t.Run(name, func(t *testing.T) {
			s := &sseServer{detail: detailAfter(3), conns: []script{sc}}
			c := s.start(t)
			streamFailBudget = 40 * time.Millisecond
			m, err := c.WaitForReply(boundedCtx(t), testProject, testConv, "p1")
			if err != nil {
				t.Fatal(err)
			}
			if m.Reply != "hello" {
				t.Errorf("reply %q", m.Reply)
			}
			if _, sessions, _ := s.counts(); sessions < 3 {
				t.Errorf("%d session reads, want it polled to the answer", sessions)
			}
			conns, _, _ := s.counts()
			if name == "failures past the budget" {
				if conns < 2 {
					t.Errorf("%d stream connections, want it retried until the budget ran out", conns)
				}
			} else if conns != 1 {
				t.Errorf("%d stream connections, want 1: it is tried once and given up", conns)
			}

			// Watch falls back the same way and still delivers.
			s2 := &sseServer{detail: watchDetail(3), conns: []script{sc}}
			c2 := s2.start(t)
			streamFailBudget = 40 * time.Millisecond
			if _, err := watchSeqs(t, c2); err != nil {
				t.Fatalf("Watch: %v", err)
			}
		})
	}
}

// TestStreamSurvivesARestart (IMM-2467 review): a deploy takes the API down
// for longer than three attempts' backoff; the stream keeps trying until the
// budget, and is followed when the server is back.
func TestStreamSurvivesARestart(t *testing.T) {
	down := make([]script, 12)
	for i := range down {
		down[i] = status(503)
	}
	s := &sseServer{detail: detailAfter(1), conns: append(down, openAnd(turnCompleted2(t, 1, "p1")))}
	c := s.start(t)
	if _, err := c.WaitForReply(boundedCtx(t), testProject, testConv, "p1"); err != nil {
		t.Fatal(err)
	}
	if conns, sessions, _ := s.counts(); conns != 13 || sessions != 2 {
		t.Errorf("connections %d, session reads %d; want 13, 2: the stream was given up during the outage", conns, sessions)
	}
}

func TestStreamFailuresMustBeInARowToGiveUp(t *testing.T) {
	// Two failures, then a connection that delivers (which resets the count)
	// and drops, then one more: never three in a row, so it is not given up.
	s := &sseServer{detail: detailAfter(1)}
	s.conns = []script{
		status(503), status(503),
		func(w http.ResponseWriter, r *http.Request, f http.Flusher) {
			ssePrelude(w, 1)
			f.Flush()
			sseData(w, f, 1, heartbeat(t, 1)) // then drops: one failure
		},
		status(503),
		openAnd(turnCompleted2(t, 2, "p1")),
	}
	c := s.start(t)
	if _, err := c.WaitForReply(boundedCtx(t), testProject, testConv, "p1"); err != nil {
		t.Fatal(err)
	}
	conns, sessions, _ := s.counts()
	if conns != 5 || sessions != 2 {
		t.Errorf("connections %d, session reads %d; want 5, 2: the stream was given up early", conns, sessions)
	}
}

// TestWaitForReplyDoesNotReplayTheHistory (IMM-2467 review): on a session
// with 5000 stored events the stream opens after last_seq and only what
// follows is sent.
func TestWaitForReplyDoesNotReplayTheHistory(t *testing.T) {
	const history = 5000
	big := strings.Repeat("x", 4096)
	var sentBytes, sentEvents atomic.Int64
	s := &sseServer{detail: detailAfter(1), lastSeq: history}
	s.conns = []script{func(w http.ResponseWriter, r *http.Request, f http.Flusher) {
		after, _ := strconv.ParseInt(r.URL.Query().Get("after_seq"), 10, 64)
		ssePrelude(w, 1)
		f.Flush()
		// A faithful server: every stored event after the cursor.
		for seq := after + 1; seq <= history+1; seq++ {
			var e string
			if seq == history+1 {
				e = turnCompleted(t, seq, "p1", true)
			} else {
				e = strings.Replace(heartbeat(t, seq), `"kind":"heartbeat"`, `"kind":"heartbeat","pad":"`+big+`"`, 1)
			}
			frame := fmt.Sprintf("id: %d\ndata: %s\n\n", seq, e)
			sentBytes.Add(int64(len(frame)))
			sentEvents.Add(1)
			sseRaw(w, f, frame)
		}
		hold(r)
	}}
	c := s.start(t)
	if _, err := c.WaitForReply(boundedCtx(t), testProject, testConv, "p1"); err != nil {
		t.Fatal(err)
	}
	if got := s.reqs[0].afterSeq; got != strconv.Itoa(history) {
		t.Errorf("after_seq = %s, want %d", got, history)
	}
	if n, b := sentEvents.Load(), sentBytes.Load(); n != 1 || b > 64<<10 {
		t.Errorf("the server sent %d events, %d bytes; want the one after the history", n, b)
	}
}

func TestWaitForReplyPollsAgainstAServerWithoutLastSeq(t *testing.T) {
	s := &sseServer{detail: detailAfter(3), noLastSeq: true, conns: []script{openAnd()}}
	c := s.start(t)
	if _, err := c.WaitForReply(boundedCtx(t), testProject, testConv, "p1"); err != nil {
		t.Fatal(err)
	}
	if conns, sessions, _ := s.counts(); conns != 0 || sessions != 4 {
		t.Errorf("connections %d, session reads %d; want 0, 4: no stream without last_seq", conns, sessions)
	}
}

func TestWatchFollowsASessionThroughIdleAndBackToRunning(t *testing.T) {
	// The stream ends when the session goes idle; when a message sets it
	// running again the stream is opened again, from the cursor, and its
	// events arrive without polling the pages.
	var mu sync.Mutex
	var phase int
	s := &sseServer{
		events: func() []string { return nil },
		detail: func(i int) string {
			mu.Lock()
			defer mu.Unlock()
			switch {
			case i == 0:
				return waitDetail("running")
			case phase == 0:
				return waitDetail("idle")
			case phase == 1:
				return waitDetail("running")
			}
			return waitDetail("stopped")
		},
		conns: []script{
			func(w http.ResponseWriter, r *http.Request, f http.Flusher) {
				ssePrelude(w, 1)
				f.Flush()
				sseData(w, f, 1, heartbeat(t, 1))
				sseRaw(w, f, "event: end\ndata: {\"status\":\"idle\"}\n\n")
				mu.Lock()
				phase = 1 // a message arrives: the next status read finds it running
				mu.Unlock()
			},
			func(w http.ResponseWriter, r *http.Request, f http.Flusher) {
				ssePrelude(w, 1)
				f.Flush()
				sseData(w, f, 2, heartbeat(t, 2))
				mu.Lock()
				phase = 2
				mu.Unlock()
				sseRaw(w, f, "event: end\ndata: {\"status\":\"stopped\"}\n\n")
			},
		},
	}
	c := s.start(t)
	seqs, err := watchSeqs(t, c)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(seqs) != "[1 2]" {
		t.Errorf("delivered %v, want [1 2]", seqs)
	}
	conns, _, _ := s.counts()
	if conns != 2 {
		t.Errorf("%d stream connections, want 2: the stream must be reopened after the idle", conns)
	}
	if len(s.reqs) == 2 && s.reqs[1].afterSeq != "1" {
		t.Errorf("the second stream opened at after_seq %q, want 1", s.reqs[1].afterSeq)
	}
}

func TestWatchIdleSessionIsNotStreamed(t *testing.T) {
	// An idle session has nothing to stream: it is polled until it runs.
	s := &sseServer{detail: func(i int) string {
		if i < 3 {
			return waitDetail("idle")
		}
		return waitDetail("stopped")
	}, conns: []script{openAnd()}}
	c := s.start(t)
	if _, err := watchSeqs(t, c); err != nil {
		t.Fatal(err)
	}
	if conns, _, _ := s.counts(); conns != 0 {
		t.Errorf("%d streams opened for an idle session", conns)
	}
}

func TestStreamErrorFrames(t *testing.T) {
	t.Run("retry false ends with an error", func(t *testing.T) {
		s := &sseServer{detail: detailAfter(99), conns: []script{openAnd("event: error\ndata: {\"reason\":\"unauthorized\",\"retry\":false}\n\n")}}
		c := s.start(t)
		_, err := c.WaitForReply(boundedCtx(t), testProject, testConv, "p1")
		var se *StreamError
		if !errors.As(err, &se) || se.Reason != "unauthorized" {
			t.Fatalf("err = %v, want a StreamError unauthorized", err)
		}
		if conns, sessions, _ := s.counts(); conns != 1 || sessions != 1 {
			t.Errorf("connections %d, session reads %d; want 1, 1", conns, sessions)
		}
		s2 := &sseServer{detail: watchDetail(99), conns: []script{openAnd("event: error\ndata: {\"reason\":\"unauthorized\",\"retry\":false}\n\n")}}
		_, err = watchSeqs(t, s2.start(t))
		if !errors.As(err, &se) {
			t.Fatalf("Watch err = %v, want a StreamError", err)
		}
	})
	t.Run("retry true reconnects", func(t *testing.T) {
		s := &sseServer{detail: detailAfter(1), conns: []script{
			func(w http.ResponseWriter, r *http.Request, f http.Flusher) {
				ssePrelude(w, 1)
				f.Flush()
				sseData(w, f, 1, heartbeat(t, 1))
				sseRaw(w, f, "event: error\ndata: {\"reason\":\"shutdown\",\"retry\":true}\n\n")
			},
			openAnd(turnCompleted2(t, 2, "p1")),
		}}
		c := s.start(t)
		if _, err := c.WaitForReply(boundedCtx(t), testProject, testConv, "p1"); err != nil {
			t.Fatal(err)
		}
		if got := s.reqs[1]; got.lastID != "1" {
			t.Errorf("reconnect %+v, want Last-Event-ID 1", got)
		}
	})
	t.Run("retry true forever gives up for polling", func(t *testing.T) {
		s := &sseServer{detail: detailAfter(3), conns: []script{openAnd("event: error\ndata: {\"reason\":\"stream_failed\",\"retry\":true}\n\n")}}
		// openAnd holds after the frame; the client closes it on the error.
		c := s.start(t)
		streamFailBudget = 40 * time.Millisecond
		if _, err := c.WaitForReply(boundedCtx(t), testProject, testConv, "p1"); err != nil {
			t.Fatal(err)
		}
		if conns, _, _ := s.counts(); conns < 2 {
			t.Errorf("%d connections, want it retried until the budget ran out", conns)
		}
	})
}

func TestStreamSkippedFrameMovesTheCursor(t *testing.T) {
	s := &sseServer{detail: watchDetail(1), conns: []script{
		func(w http.ResponseWriter, r *http.Request, f http.Flusher) {
			ssePrelude(w, 1)
			f.Flush()
			sseData(w, f, 1, heartbeat(t, 1))
			sseRaw(w, f, "id: 2\nevent: skipped\ndata: {\"seq\":2,\"reason\":\"undecodable\"}\n\n")
			sseRaw(w, f, "event: something-new\ndata: {}\n\n") // an unknown kind is ignored
		},
		func(w http.ResponseWriter, r *http.Request, f http.Flusher) {
			ssePrelude(w, 1)
			f.Flush()
			sseData(w, f, 3, heartbeat(t, 3))
			sseRaw(w, f, "event: end\ndata: {\"status\":\"stopped\"}\n\n")
		},
	}}
	c := s.start(t)
	seqs, err := watchSeqs(t, c)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(seqs) != "[1 3]" {
		t.Errorf("delivered %v, want [1 3]", seqs)
	}
	if got := s.reqs[1]; got.lastID != "2" {
		t.Errorf("reconnect %+v, want Last-Event-ID 2: the skipped seq counts", got)
	}
}

func TestStreamContextCancelStopsEverything(t *testing.T) {
	s := &sseServer{detail: detailAfter(99), conns: []script{openAnd()}}
	c := s.start(t)
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { _, err := c.WaitForReply(ctx, testProject, testConv, "p1"); errc <- err }()
	for i := 0; ; i++ {
		if conns, _, _ := s.counts(); conns > 0 {
			break
		}
		if i > 400 {
			t.Fatal("the stream was never opened")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-errc:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("WaitForReply did not return after cancel")
	}

	// And Watch.
	s2 := &sseServer{detail: watchDetail(99), conns: []script{openAnd()}}
	c2 := s2.start(t)
	ctx2, cancel2 := context.WithCancel(context.Background())
	errc2 := make(chan error, 1)
	go func() { errc2 <- c2.Watch(ctx2, testProject, testConv, Handlers{}) }()
	for i := 0; ; i++ {
		if conns, _, _ := s2.counts(); conns > 0 {
			break
		}
		if i > 400 {
			t.Fatal("the stream was never opened")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel2()
	select {
	case err := <-errc2:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Watch err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Watch did not return after cancel")
	}
}

func TestStreamQuietStreamIsRecheckedWithOneRead(t *testing.T) {
	s := &sseServer{detail: detailAfter(1), conns: []script{openAnd()}}
	c := s.start(t)
	replyStreamRecheck = 30 * time.Millisecond
	m, err := c.WaitForReply(boundedCtx(t), testProject, testConv, "p1")
	if err != nil || m.Reply != "hello" {
		t.Fatalf("%v, %v", m, err)
	}
	if conns, sessions, _ := s.counts(); conns != 1 || sessions != 2 {
		t.Errorf("connections %d, session reads %d; want 1, 2", conns, sessions)
	}
}

func TestStreamEndedStreamHandsOverToPolling(t *testing.T) {
	// The stream ends (idle, nothing running here) while the message is
	// still to come: the wait polls on and does not reopen it.
	s := &sseServer{detail: detailAfter(4), conns: []script{
		func(w http.ResponseWriter, r *http.Request, f http.Flusher) {
			ssePrelude(w, 1)
			sseRaw(w, f, "event: end\ndata: {\"status\":\"idle\"}\n\n")
		},
	}}
	c := s.start(t)
	if _, err := c.WaitForReply(boundedCtx(t), testProject, testConv, "p1"); err != nil {
		t.Fatal(err)
	}
	if conns, sessions, _ := s.counts(); conns != 1 || sessions != 5 {
		t.Errorf("connections %d, session reads %d; want 1, 5", conns, sessions)
	}
}

func TestWithoutEventStreamPolls(t *testing.T) {
	s := &sseServer{detail: detailAfter(3), conns: []script{openAnd()}}
	c := s.start(t, WithoutEventStream())
	if _, err := c.WaitForReply(boundedCtx(t), testProject, testConv, "p1"); err != nil {
		t.Fatal(err)
	}
	s2 := &sseServer{detail: watchDetail(2), conns: []script{openAnd()}}
	c2 := s2.start(t, WithoutEventStream())
	if _, err := watchSeqs(t, c2); err != nil {
		t.Fatal(err)
	}
	if a, _, _ := s.counts(); a != 0 {
		t.Errorf("WaitForReply opened %d streams", a)
	}
	if a, _, _ := s2.counts(); a != 0 {
		t.Errorf("Watch opened %d streams", a)
	}
}

func TestWatchOfAFinishedSessionOpensNoStream(t *testing.T) {
	s := &sseServer{detail: watchDetail(0), conns: []script{openAnd()}}
	c := s.start(t)
	if _, err := watchSeqs(t, c); err != nil {
		t.Fatal(err)
	}
	if conns, _, _ := s.counts(); conns != 0 {
		t.Errorf("%d streams opened for a stopped session", conns)
	}
}

func TestStreamHonoursTheServersRetry(t *testing.T) {
	s := &sseServer{detail: detailAfter(1), conns: []script{
		func(w http.ResponseWriter, r *http.Request, f http.Flusher) {
			ssePrelude(w, 150) // the server asks for 150ms
			f.Flush()
		},
		openAnd(turnCompleted2(t, 1, "p1")),
	}}
	c := s.start(t)
	streamRetryDefault = time.Millisecond
	start := time.Now()
	if _, err := c.WaitForReply(boundedCtx(t), testProject, testConv, "p1"); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took < 140*time.Millisecond {
		t.Errorf("reconnected after %v, want the server's 150ms", took)
	}
}

func TestStreamBacksOffPerFailure(t *testing.T) {
	// Failures wait retry, 2*retry, ...: two 503s then success take at
	// least 3*retry.
	s := &sseServer{detail: detailAfter(1), conns: []script{
		status(503), status(503), openAnd(turnCompleted2(t, 1, "p1")),
	}}
	c := s.start(t)
	streamRetryDefault, streamRetryMax = 40*time.Millisecond, time.Second
	start := time.Now()
	if _, err := c.WaitForReply(boundedCtx(t), testProject, testConv, "p1"); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took < 110*time.Millisecond {
		t.Errorf("took %v, want at least 40ms + 80ms of backoff", took)
	}
}

func TestSSEFrameParsing(t *testing.T) {
	// Multi-line data joins with a newline; a field with no space after the
	// colon and CRLF-free input both parse; an id with a NUL is ignored.
	var f sseFrame
	s := &eventStream{retry: time.Second}
	for _, l := range []string{"event:error", "data: a", "data:b", "id: 7", "retry: 25", "retry: nope", "unknown: x"} {
		f.add(l, s)
	}
	if f.event != "error" || f.data != "a\nb" || f.id != "7" || !f.has {
		t.Errorf("frame %+v", f)
	}
	if s.retry != 25*time.Millisecond {
		t.Errorf("retry %v, want 25ms", s.retry)
	}
	f = sseFrame{}
	f.add("id: a\x00b", s)
	if f.id != "" {
		t.Errorf("id %q, want it ignored", f.id)
	}
}

func TestStreamFailureCountIsResetByKeepAlives(t *testing.T) {
	// Each connection says a keep-alive and drops: one failure each, never
	// three in a row, because the comment proves the server was there.
	beat := func(w http.ResponseWriter, r *http.Request, f http.Flusher) {
		ssePrelude(w, 1)
		sseRaw(w, f, ": keep-alive\n\n")
	}
	s := &sseServer{detail: detailAfter(1), conns: []script{beat, beat, beat, beat, openAnd(turnCompleted2(t, 1, "p1"))}}
	c := s.start(t)
	if _, err := c.WaitForReply(boundedCtx(t), testProject, testConv, "p1"); err != nil {
		t.Fatal(err)
	}
	if conns, sessions, _ := s.counts(); conns != 5 || sessions != 2 {
		t.Errorf("connections %d, session reads %d; want 5, 2", conns, sessions)
	}
}

func TestEventStreamDropsRepeatedSeqs(t *testing.T) {
	s := &sseServer{conns: []script{
		func(w http.ResponseWriter, r *http.Request, f http.Flusher) {
			ssePrelude(w, 1)
			f.Flush()
			sseData(w, f, 1, heartbeat(t, 1))
			sseData(w, f, 2, heartbeat(t, 2))
		},
		func(w http.ResponseWriter, r *http.Request, f http.Flusher) {
			ssePrelude(w, 1)
			f.Flush()
			sseData(w, f, 2, heartbeat(t, 2))
			sseData(w, f, 1, heartbeat(t, 1))
			sseData(w, f, 3, heartbeat(t, 3))
			sseRaw(w, f, "event: end\ndata: {}\n\n")
		},
	}}
	c := s.start(t)
	st := c.openEventStream(boundedCtx(t), testProject, testConv, 0)
	defer st.close()
	var seqs []int64
	for {
		it, err := st.next(boundedCtx(t), 0)
		if err != nil {
			t.Fatal(err)
		}
		if it.kind == itemEnd {
			break
		}
		seqs = append(seqs, it.seq)
	}
	if fmt.Sprint(seqs) != "[1 2 3]" {
		t.Errorf("items %v, want [1 2 3]", seqs)
	}
}

func TestNothingOutlivesTheCall(t *testing.T) {
	s := &sseServer{detail: detailAfter(1), conns: []script{openAnd(turnCompleted2(t, 1, "p1"))}}
	c := s.start(t)
	if _, err := c.WaitForReply(boundedCtx(t), testProject, testConv, "p1"); err != nil {
		t.Fatal(err)
	}
	// The server still holds the connection open: only the client's own
	// close can have stopped the reader.
	expectNoStreamGoroutines(t, "WaitForReply")

	s2 := &sseServer{detail: watchDetail(1), conns: []script{openAnd("id: 1\ndata: " + heartbeat(t, 1) + "\n\n")}}
	c2 := s2.start(t)
	err := c2.Watch(boundedCtx(t), testProject, testConv, Handlers{Any: func(Event) error { return StopWatch }})
	if err != nil {
		t.Fatal(err)
	}
	expectNoStreamGoroutines(t, "Watch")
}

func expectNoStreamGoroutines(t *testing.T, call string) {
	t.Helper()
	buf := make([]byte, 1<<20)
	if stacks := string(buf[:runtime.Stack(buf, true)]); strings.Contains(stacks, "client.(*eventStream).run") {
		t.Errorf("%s returned with its event stream still running", call)
	}
}

func foldedEvents(t *testing.T) []string {
	// p1's turn, and p2 folded into it: p2's completion names turn-p1.
	return []string{
		turnStarted(t, 1, "p1"),
		message(t, 2, "main", "hi"),
		storedAgent(t, 3, "turn_completed", "main", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_TurnCompleted{TurnCompleted: &harnessv1.TurnCompleted{TurnId: "turn-p1", PromptId: "p2", Success: true}}
		}),
	}
}

func TestResponseWatchFoldedPromptRewindsThroughThePages(t *testing.T) {
	// The pages hold events 1 and 2 when the stream opens (at 2); the stream
	// brings 3, the folded completion, whose turn starts at 1: the watch
	// reads that turn again from the pages, and must not stay on the stream.
	ev := foldedEvents(t)
	s := &sseServer{
		events:  func() []string { return ev },
		visible: []int{2, 2, 3},
		detail:  func(int) string { return waitDetail("running", waitMsg("2", "")) },
		conns:   []script{openAnd("id: 3\ndata: " + ev[2] + "\n\n")},
	}
	c := s.start(t)
	var seqs []int64
	resp := &SendMessageResponse{client: c, projectID: testProject, SessionID: testConv, PromptID: "p2"}
	err := resp.Watch(boundedCtx(t), Handlers{Any: func(e Event) error { seqs = append(seqs, e.Seq); return nil }})
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(seqs) != "[1 2 3]" {
		t.Errorf("delivered %v, want [1 2 3]", seqs)
	}
	if got := s.reqs[0]; got.afterSeq != "2" {
		t.Errorf("the stream opened at after_seq %q, want 2: after the pages read", got.afterSeq)
	}
}

func TestWatchReadsTheSessionWhenTheStreamIsQuiet(t *testing.T) {
	// The stream says nothing and the status read is not due for an hour:
	// the quiet-stream timer is what reads it, and the pages are read once
	// more when it says stopped, for the events stored before it.
	var mu sync.Mutex
	var late bool
	s := &sseServer{
		events: func() []string {
			mu.Lock()
			defer mu.Unlock()
			evs := []string{heartbeat(t, 1)}
			if late {
				evs = append(evs, heartbeat(t, 2))
			}
			return evs
		},
		detail: func(i int) string {
			if i < 1 {
				return waitDetail("running")
			}
			mu.Lock()
			late = true
			mu.Unlock()
			return waitDetail("stopped")
		},
		conns: []script{openAnd()},
	}
	c := s.start(t)
	watchStatusEvery = time.Hour
	replyStreamRecheck = 30 * time.Millisecond
	seqs, err := watchSeqs(t, c)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(seqs) != "[1 2]" {
		t.Errorf("delivered %v, want [1 2]: the event stored before the final status was not read", seqs)
	}
}

func TestWatchEndFrameReadsTheSessionAtOnce(t *testing.T) {
	s := &sseServer{detail: watchDetail(1), conns: []script{func(w http.ResponseWriter, r *http.Request, f http.Flusher) {
		ssePrelude(w, 1)
		sseRaw(w, f, "event: end\ndata: {\"status\":\"stopped\"}\n\n")
	}}}
	c := s.start(t)
	watchStatusEvery = time.Hour
	if _, err := watchSeqs(t, c); err != nil {
		t.Fatal(err)
	}
}

func TestWatchSkippedFrameMovesThePageCursor(t *testing.T) {
	// A skipped event, then the stream ends and the pages take over: they
	// start after the skipped seq, not before it.
	s := &sseServer{
		events: func() []string { return []string{heartbeat(t, 1)} },
		detail: func(i int) string {
			if i < 2 {
				return waitDetail("running")
			}
			return waitDetail("stopped")
		},
		conns: []script{func(w http.ResponseWriter, r *http.Request, f http.Flusher) {
			ssePrelude(w, 1)
			f.Flush()
			sseRaw(w, f, "id: 5\nevent: skipped\ndata: {\"seq\":5,\"reason\":\"undecodable\"}\n\n")
			sseRaw(w, f, "event: end\ndata: {\"status\":\"idle\"}\n\n")
		}},
	}
	c := s.start(t)
	if _, err := watchSeqs(t, c); err != nil {
		t.Fatal(err)
	}
	if last := s.afterSeqs[len(s.afterSeqs)-1]; last != 5 {
		t.Errorf("the last page was read after seq %d, want 5", last)
	}
}

func TestWatchNoPollSleepAfterAQuietRecheck(t *testing.T) {
	// After the quiet-stream read of the session the watch goes straight
	// back to the stream: an event 80ms in is handled at once, not after
	// a pages-poll sleep.
	s := &sseServer{detail: watchDetail(99), conns: []script{func(w http.ResponseWriter, r *http.Request, f http.Flusher) {
		ssePrelude(w, 1)
		f.Flush()
		time.Sleep(80 * time.Millisecond)
		sseData(w, f, 1, heartbeat(t, 1))
		hold(r)
	}}}
	c := s.start(t)
	replyStreamRecheck = 20 * time.Millisecond
	watchPollInterval = 400 * time.Millisecond
	start := time.Now()
	err := c.Watch(boundedCtx(t), testProject, testConv, Handlers{Any: func(Event) error { return StopWatch }})
	if err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 300*time.Millisecond {
		t.Errorf("the event was handled after %v, want about 80ms", took)
	}
}

func TestResponseWatchGraceOnAQuietStream(t *testing.T) {
	// The session says the turn completed but its event never comes on
	// the stream: the watch answers from the message after the grace, and
	// does not wait out the quiet-stream recheck.
	s := &sseServer{
		detail: func(int) string { return waitDetail("idle", waitMsg("1", completed)) },
		conns:  []script{openAnd()},
	}
	c := s.start(t)
	resp := &SendMessageResponse{client: c, projectID: testProject, SessionID: testConv, PromptID: "p1"}
	if err := resp.Watch(boundedCtx(t), Handlers{}); err != nil {
		t.Fatal(err)
	}
}

func TestStreamBudgetRunsFromTheStartOfTheCurrentRun(t *testing.T) {
	// A failure, then a connection that delivers for longer than the budget,
	// then failures again: the budget counts from the later run, so the
	// stream is not given up.
	s := &sseServer{detail: detailAfter(1), conns: []script{
		status(503),
		func(w http.ResponseWriter, r *http.Request, f http.Flusher) {
			ssePrelude(w, 1)
			f.Flush()
			sseData(w, f, 1, heartbeat(t, 1))
			time.Sleep(120 * time.Millisecond)
		},
		status(503),
		openAnd(turnCompleted2(t, 2, "p1")),
	}}
	c := s.start(t)
	streamFailBudget = 60 * time.Millisecond
	if _, err := c.WaitForReply(boundedCtx(t), testProject, testConv, "p1"); err != nil {
		t.Fatal(err)
	}
	if conns, sessions, _ := s.counts(); conns != 4 || sessions != 2 {
		t.Errorf("connections %d, session reads %d; want 4, 2", conns, sessions)
	}
}

func TestWatchFollowsAQueuedSession(t *testing.T) {
	s := &sseServer{detail: func(i int) string {
		if i == 0 {
			return waitDetail("queued")
		}
		return waitDetail("stopped")
	}, conns: []script{func(w http.ResponseWriter, r *http.Request, f http.Flusher) {
		ssePrelude(w, 1)
		sseRaw(w, f, "event: end\ndata: {\"status\":\"stopped\"}\n\n")
	}}}
	c := s.start(t)
	if _, err := watchSeqs(t, c); err != nil {
		t.Fatal(err)
	}
	if conns, _, _ := s.counts(); conns != 1 {
		t.Errorf("%d streams opened for a queued session, want 1", conns)
	}
}
