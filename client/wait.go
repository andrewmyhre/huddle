package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// replyPollInterval is how long WaitForReply waits between polls of
// GetSessionSince. A var so the tests can shorten it.
var replyPollInterval = time.Second

// The retry of a poll that failed transiently (transientPollError): the
// first wait, doubled each time up to the cap, until the failures have
// lasted the budget. A dev deploy restarts the API in well under the
// budget. Vars so the tests can shorten them.
var (
	replyRetryBudget = 30 * time.Second
	replyRetryFirst  = 500 * time.Millisecond
	replyRetryMax    = 5 * time.Second
)

// transientPollError reports whether a poll's error is worth retrying: a
// 502, 503 or 504 (the API restarting behind its proxy, say), or one that
// is not an answer at all (the connection refused or reset). Any other
// answer, a 4xx among them, is final.
func transientPollError(err error) bool {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		switch apiErr.Status {
		case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return true
		}
		return false
	}
	return true
}

// sessionRunning is the status of a session with a turn in flight, and
// sessionQueued that of one whose next turn waits for a slot of its
// provider (IMM-2413). Both are live: the server's run holds the session.
const (
	sessionRunning = "running"
	sessionQueued  = "queued"
)

// stillToCome reports whether m may yet be answered in a session at status:
// it is running or queued, or m is queued on an idle or interrupted session, which
// the server resumes on its own to send it (IMM-2209).
func stillToCome(m *SessionMessage, status string) bool {
	return status == sessionRunning || status == sessionQueued || (m.Queued && (status == "idle" || status == "interrupted"))
}

// ErrNoPromptID is WaitForReply's and Watch's error for an empty prompt id,
// and what SendMessage's error wraps when the server answers a message
// without one: a server older than IMM-2198 does not answer a new
// session's first message.
var ErrNoPromptID = errors.New("no prompt id to wait for")

// ErrPromptNotFound is WaitForReply's error when the session has no message
// with the prompt id: a prompt id of another session, or a mistyped one.
var ErrPromptNotFound = errors.New("the session has no message with that prompt id")

// SessionEndedError is WaitForReply's error when the session is no longer
// running and the message's turn never completed, so it never will: the
// session was stopped, failed or was interrupted (the server stopped
// mid-turn) before the message was answered. A message still queued on an
// idle or interrupted session is not this: the server resumes the session
// to send it (IMM-2209), and the wait goes on. Sending another message to
// an idle or interrupted session resumes it, but does not resend one whose
// turn was cut off.
type SessionEndedError struct {
	// Status is the session's status: stopped, failed, interrupted or idle.
	Status string
}

func (e *SessionEndedError) Error() string {
	return "the session is " + e.Status + " and the message's turn did not complete"
}

// WaitForReply waits until the turn answering promptID
// (SendMessageResponse.PromptID) completes, and returns that message as
// stored: CompletedAt, Success, Reply (the agent's answer, the root agent's
// last text in the turn, IMM-2212) and, for a structured message, the
// StructuredOutput (decode it with DecodeStructured). Message is the prompt
// that was sent, not the answer. Without a logger it delivers no events:
// text earlier in the turn, and a sub-agent's, is only on the events (see
// Watch).
//
// It follows the session's event stream (IMM-2467): it reads the
// session once (GetSessionSince), opens the stream after the session's
// LastSeq, so the history is not replayed, waits for the turn_completed
// event of promptID, and reads the session again for the answer. A stream
// that stays quiet for 30 seconds is cut off for one read anyway. It polls
// GetSessionSince every second instead, from the start or part way, when
// the stream is unavailable: the route answers 404, 405, 501 or 429 (the
// limit of open streams per user or project token), the answer is not an
// event stream, the stream keeps failing for 90 seconds (a deploy's restart
// is shorter), the server does not report LastSeq, the stream ends with the
// message still to come (a queued message on an idle session), or the
// client was made WithoutEventStream. A 401 or 403 from the stream is
// returned, and so is an error frame the server closed it with for good
// (*StreamError).
//
// With a logger (WithLogger, IMM-2206) it reads the events too, to log
// them: first it follows the message's turn as SendMessageResponse.Watch
// does, with no handlers, logging each event of the turn from its
// TurnStarted once, and then it reads the answer as above, so the answer
// and the errors are the same with a logger as without one. That costs
// reading the events from seq 0 to find the turn (every page of a long
// session's history first), and, when the turn's completion event is never
// stored, up to 10 more seconds before the answer comes from the message. Through an outage it fails when it
// would without a logger: the poll shares the following's retry deadline. Anything that ends the turn's
// following early other than ctx (an event it cannot read, the session
// ending, an API error) only stops the logging: the poll then answers.
//
// A queued message is waited for like any other: the agent takes it in
// mid-turn or after the turn ahead of it, and one folded into a running
// turn completes with that turn, with its Reply. A message still queued
// when its session stops between turns is waited for through the resume
// the server starts on its own. Errors:
//
//   - the turn completed and failed: the message and a *TurnFailedError
//     with the server's reason, and for a structured message the Failure
//     constant saying why there is no value;
//   - the session stopped, failed or was interrupted first: the message
//     and a *SessionEndedError with the session's status;
//   - ctx ended: ctx's error. A turn can run long, and one waiting on a
//     person lasts until someone answers or the server's timeout does, so
//     give ctx a deadline;
//   - ErrNoPromptID, ErrPromptNotFound (also the server's 422 for a since
//     naming no message of the session), or GetSessionSince's error. A read that
//     fails transiently (a network error, or a 502, 503 or 504, as while
//     the API restarts) is retried, waiting 0.5s and doubling up to 5s,
//     until the failures have lasted 30 seconds in a row; then the last
//     error is returned. Any other answer, a 4xx among them, ends the wait
//     at once, as does ctx.
func (c *Client) WaitForReply(ctx context.Context, projectID, sessionID, promptID string) (*SessionMessage, error) {
	if err := checkIDs("WaitForReply", "project", projectID, "session", sessionID); err != nil {
		return nil, err
	}
	if promptID == "" {
		return nil, ErrNoPromptID
	}
	if strings.TrimSpace(promptID) == "" {
		return nil, fmt.Errorf("client: WaitForReply: prompt %w (%w)", ErrMissingID, ErrNoPromptID)
	}
	var (
		retry retrier
		// lost is whether the harness was lost at the last poll, carried
		// over from the turn's following so a loss is logged once.
		lost bool
	)
	if c.log != nil {
		w := &watcher{c: c, projectID: projectID, sessionID: sessionID, promptID: promptID, quiet: true}
		if err := w.run(ctx); err != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		lost = w.lost
		if !w.failingSince.IsZero() {
			// The turn's following gave up on an outage: the poll's
			// retries share its deadline rather than start their own, so
			// the wait fails when it would have without a logger.
			retry.failingSince, retry.wait = w.failingSince, replyRetryFirst
		}
	}
	var (
		st       *eventStream
		useSt    = !c.noStream
		turnSeen bool // the stream said the turn completed; the poll has not
	)
	defer func() {
		if st != nil {
			st.close()
		}
	}()
	for {
		// Only the message onward (IMM-2456): a poll of a long session
		// stays small. A server that ignores since answers every message,
		// and findPrompt finds it there just the same.
		d, err := c.GetSessionSince(polling(ctx), projectID, sessionID, promptID)
		if unknownSince(err) {
			return nil, fmt.Errorf("%w: %s", ErrPromptNotFound, promptID)
		}
		if err != nil {
			if out := retry.after(ctx, err); out != nil {
				if !retry.failingSince.IsZero() {
					c.logRetriesSpent(ctx, retry.failingSince, out)
				}
				return nil, out
			}
			continue
		}
		retry.reset()
		c.logLost(ctx, sessionID, d, &lost)
		m := findPrompt(d.Messages, promptID)
		switch {
		case m == nil:
			return nil, fmt.Errorf("%w: %s", ErrPromptNotFound, promptID)
		case m.CompletedAt != nil && m.Success != nil && *m.Success:
			return m, nil
		case m.CompletedAt != nil:
			return m, &TurnFailedError{Failure: m.Failure, Reason: m.Error}
		case !stillToCome(m, d.Session.Status):
			return m, &SessionEndedError{Status: d.Session.Status}
		}
		if useSt && st == nil && d.Session.LastSeq == nil {
			// A server that does not say where its events end: the stream
			// could only replay the whole history, which costs more than the
			// polls do. Poll.
			useSt = false
		}
		if useSt && !turnSeen {
			// Follow the stream until it says the turn completed, then read
			// the answer once. A quiet stream is cut off at
			// replyStreamRecheck for one read anyway.
			if st == nil {
				// After the last stored event as of this read; one stored
				// since is sent by the stream, which sends every stored
				// event after its cursor. A completion at or before it was
				// stored after its message was completed, so this read has it.
				st = c.openEventStream(ctx, projectID, sessionID, *d.Session.LastSeq)
			}
			done, ended, err := waitOnStream(ctx, st, promptID)
			if err != nil {
				var unavailable *errStreamUnavailable
				if !errors.As(err, &unavailable) {
					return nil, err
				}
				// Poll instead, from the wait below.
				st.close()
				st, useSt = nil, false
			} else {
				if ended {
					st.close()
					st, useSt = nil, false
				}
				turnSeen = turnSeen || done
				continue
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(replyPollInterval):
		}
	}
}

// waitOnStream follows st until the turn answering promptID completes
// (done), the stream ends (ended: the session is no longer live), or
// replyStreamRecheck passes with neither. err is the stream's, unavailable
// included, or ctx's.
func waitOnStream(ctx context.Context, st *eventStream, promptID string) (done, ended bool, err error) {
	for {
		it, err := st.next(ctx, replyStreamRecheck)
		if err != nil {
			return false, false, err
		}
		switch it.kind {
		case itemTimer:
			return false, false, nil
		case itemEnd:
			return false, true, nil
		case itemEvent:
			if it.ev.Kind != "turn_completed" {
				continue
			}
			env, err := openEnvelope(it.ev)
			if err != nil {
				continue
			}
			var p struct {
				PromptID string `json:"prompt_id"`
			}
			if unmarshalPayload(env.payload, &p) == nil && p.PromptID == promptID {
				return true, false, nil
			}
		}
	}
}
