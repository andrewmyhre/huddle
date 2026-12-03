package client

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// waitServer answers GET .../sessions/{testConv} with details[i] on
// poll i, repeating the last one, and counts the polls.
type waitServer struct {
	mu      sync.Mutex
	polls   int
	details []string
	// statuses, when set, is poll i's error status (0: answer details);
	// past its end, details answer.
	statuses []int
	// queries is each poll's raw query string (IMM-2456).
	queries []string
	// problem, when set, is the body of an error status instead of the
	// default one.
	problem string
}

func (s *waitServer) client(t *testing.T) *Client {
	t.Helper()
	old, oldFirst, oldMax, oldBudget := replyPollInterval, replyRetryFirst, replyRetryMax, replyRetryBudget
	replyPollInterval, replyRetryFirst, replyRetryMax = time.Millisecond, time.Millisecond, 4*time.Millisecond
	t.Cleanup(func() {
		replyPollInterval, replyRetryFirst, replyRetryMax, replyRetryBudget = old, oldFirst, oldMax, oldBudget
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/projects/"+testProject+"/sessions/"+testConv {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		s.mu.Lock()
		d := s.details[min(s.polls, len(s.details)-1)]
		status := 0
		if s.polls < len(s.statuses) {
			status = s.statuses[s.polls]
		}
		s.polls++
		s.queries = append(s.queries, r.URL.RawQuery)
		problem := s.problem
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if status != 0 {
			w.WriteHeader(status)
			if problem == "" {
				problem = `{"status":` + strconv.Itoa(status) + `,"detail":"down"}`
			}
			_, _ = w.Write([]byte(problem))
			return
		}
		_, _ = w.Write([]byte(d))
	}))
	t.Cleanup(srv.Close)
	return New(srv.URL, nil)
}

func (s *waitServer) pollCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.polls
}

// waitDetail is a session in status holding messages, each a JSON message
// body.
func waitDetail(status string, messages ...string) string {
	return `{"session":` + sessionBody(status) + `,"messages":[` + strings.Join(messages, ",") + `],"view":null}`
}

// waitMsg is message n with prompt id pN; done is "" while open, else
// `"completed_at":...,"success":...` and any further fields.
func waitMsg(n, done string) string {
	open := `"completed_at":null,"success":null`
	if done != "" {
		open = done
	}
	return `{"n":` + n + `,"prompt_id":"p` + n + `","message":"m","sent_at":"` + testTime.Format(time.RFC3339) + `",` + open + `}`
}

var completed = `"completed_at":"` + testTime.Format(time.RFC3339) + `","success":true`

// boundedCtx is a context that ends well inside the test's timeout, so a
// wait that should have returned fails as an assertion on its answer
// rather than hanging the run.
// 30s, not 2s (IMM-2544): an upper bound only, so a long one costs a passing
// test nothing, and 2s was missed by TestWatchPageCounts on a busy CI node.
func boundedCtx(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// TestWaitForReplySucceeds: a queued message, behind an open one, is waited
// for across polls until its own turn completes, and the message is
// answered with its structured output. The earlier message completing
// first does not end the wait.
func TestWaitForReplySucceeds(t *testing.T) {
	s := &waitServer{details: []string{
		waitDetail("running", waitMsg("1", ""), waitMsg("2", "")),
		waitDetail("running", waitMsg("1", completed), waitMsg("2", "")),
		waitDetail("idle", waitMsg("1", completed), waitMsg("2", completed+`,"output_schema":{"type":"object"},"structured_output":{"n":42}`)),
	}}
	c := s.client(t)
	m, err := c.WaitForReply(boundedCtx(t), testProject, testConv, "p2")
	if err != nil {
		t.Fatal(err)
	}
	if m.PromptID != "p2" || string(m.StructuredOutput) != `{"n":42}` {
		t.Errorf("message = %+v, want p2 with its structured output", m)
	}
	if n := s.pollCount(); n != 3 {
		t.Errorf("%d polls, want 3", n)
	}
	got, err := DecodeStructured[struct{ N int }](m)
	if err != nil || got.N != 42 {
		t.Errorf("decoded %+v, %v", got, err)
	}
}

// TestWaitForReplyUnstructured: an unstructured message's completed turn
// is answered as is, with no structured output.
func TestWaitForReplyUnstructured(t *testing.T) {
	s := &waitServer{details: []string{waitDetail("idle", waitMsg("1", completed))}}
	m, err := s.client(t).WaitForReply(boundedCtx(t), testProject, testConv, "p1")
	if err != nil || m.PromptID != "p1" || m.StructuredOutput != nil || m.CompletedAt == nil {
		t.Errorf("WaitForReply = %+v, %v", m, err)
	}
}

// TestWaitForReplyTurnFailed: a turn that completed failed is the message
// and a *TurnFailedError carrying its failure and reason, even while the
// session is still running.
func TestWaitForReplyTurnFailed(t *testing.T) {
	failed := `"completed_at":"` + testTime.Format(time.RFC3339) + `","success":false,"error":"no reply","failure":"structured_output_retries"`
	s := &waitServer{details: []string{waitDetail("running", waitMsg("1", failed))}}
	m, err := s.client(t).WaitForReply(boundedCtx(t), testProject, testConv, "p1")
	var tf *TurnFailedError
	if !errors.As(err, &tf) || tf.Failure != FailureStructuredOutputRetries || tf.Reason != "no reply" {
		t.Fatalf("err = %v, want a *TurnFailedError with the failure and reason", err)
	}
	if m == nil || m.PromptID != "p1" {
		t.Errorf("message = %+v, want p1", m)
	}
}

// TestWaitForReplySessionEnded: a session no longer running with the
// message's turn not completed is the message and a *SessionEndedError
// with the status, for every status but running.
func TestWaitForReplySessionEnded(t *testing.T) {
	for _, status := range []string{"stopped", "failed", "interrupted", "idle"} {
		s := &waitServer{details: []string{waitDetail(status, waitMsg("1", completed), waitMsg("2", ""))}}
		m, err := s.client(t).WaitForReply(boundedCtx(t), testProject, testConv, "p2")
		var ended *SessionEndedError
		if !errors.As(err, &ended) || ended.Status != status || m == nil || m.PromptID != "p2" {
			t.Errorf("%s: WaitForReply = %+v, %v; want p2 and a *SessionEndedError %s", status, m, err, status)
		}
		if n := s.pollCount(); n != 1 {
			t.Errorf("%s: %d polls, want 1", status, n)
		}
	}
}

// TestWaitForReplyQueuedThroughAResume (IMM-2209): a message still queued
// on an idle or interrupted session is waited for, since the server
// resumes the session to send it; its reply then ends the wait. A queued
// message on a stopped one is never sent.
func TestWaitForReplyQueuedThroughAResume(t *testing.T) {
	queued := `"completed_at":null,"success":null,"queued":true`
	for _, status := range []string{"idle", "interrupted"} {
		s := &waitServer{details: []string{
			waitDetail(status, waitMsg("1", completed), waitMsg("2", queued)),
			waitDetail("running", waitMsg("1", completed), waitMsg("2", "")),
			waitDetail("idle", waitMsg("1", completed), waitMsg("2", completed+`,"reply":"done"`)),
		}}
		m, err := s.client(t).WaitForReply(boundedCtx(t), testProject, testConv, "p2")
		if err != nil || m == nil || m.Reply != "done" {
			t.Errorf("%s: WaitForReply = %+v, %v; want p2's reply after the resume", status, m, err)
		}
		if n := s.pollCount(); n != 3 {
			t.Errorf("%s: %d polls, want 3", status, n)
		}
	}
	s := &waitServer{details: []string{waitDetail("stopped", waitMsg("1", completed), waitMsg("2", queued))}}
	var ended *SessionEndedError
	if _, err := s.client(t).WaitForReply(boundedCtx(t), testProject, testConv, "p2"); !errors.As(err, &ended) {
		t.Errorf("stopped with a queued message: err = %v, want a *SessionEndedError", err)
	}
}

// TestWaitForReplyContext: a turn that never completes is waited for until
// ctx ends, which is ctx's error, and the wait stops polling.
func TestWaitForReplyContext(t *testing.T) {
	s := &waitServer{details: []string{waitDetail("running", waitMsg("1", ""))}}
	c := s.client(t)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	m, err := c.WaitForReply(ctx, testProject, testConv, "p1")
	if !errors.Is(err, context.DeadlineExceeded) || m != nil {
		t.Fatalf("WaitForReply = %+v, %v; want nil, the deadline", m, err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("returned after %s, want soon after the deadline", d)
	}
	if n := s.pollCount(); n < 2 {
		t.Errorf("%d polls before the deadline, want it to have kept polling", n)
	}
	// Between polls the wait is on ctx, not only on the next poll's
	// request: with a long interval, the deadline still ends it at once,
	// after one poll.
	replyPollInterval = 10 * time.Second
	slow := &waitServer{details: s.details}
	sc := slow.client(t)
	replyPollInterval = 10 * time.Second // client() set it short again
	sctx, scancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer scancel()
	start = time.Now()
	if _, err := sc.WaitForReply(sctx, testProject, testConv, "p1"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("long interval: err = %v, want the deadline", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("long interval: returned after %s, want at the deadline, not the next poll", d)
	}
	if n := slow.pollCount(); n != 1 {
		t.Errorf("long interval: %d polls, want 1", n)
	}
	// A canceled ctx before the first poll ends it at once.
	cctx, ccancel := context.WithCancel(context.Background())
	ccancel()
	if _, err := c.WaitForReply(cctx, testProject, testConv, "p1"); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled ctx: err = %v, want context.Canceled", err)
	}
}

// TestWaitForReplyRefusals: an empty prompt id is ErrNoPromptID with no
// request, one the session does not have is ErrPromptNotFound, and an API
// error ends the wait with it.
func TestWaitForReplyRefusals(t *testing.T) {
	s := &waitServer{details: []string{waitDetail("running", waitMsg("1", ""))}}
	c := s.client(t)
	if _, err := c.WaitForReply(boundedCtx(t), testProject, testConv, ""); !errors.Is(err, ErrNoPromptID) {
		t.Errorf("empty prompt id: err = %v, want ErrNoPromptID", err)
	}
	if n := s.pollCount(); n != 0 {
		t.Errorf("%d polls for an empty prompt id, want none", n)
	}
	if _, err := c.WaitForReply(boundedCtx(t), testProject, testConv, "p9"); !errors.Is(err, ErrPromptNotFound) {
		t.Errorf("unknown prompt id: err = %v, want ErrPromptNotFound", err)
	}
	var apiErr *APIError
	if _, err := c.WaitForReply(boundedCtx(t), testProject, "other", "p1"); !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound {
		t.Errorf("unknown session: err = %v, want a 404 APIError", err)
	}
}

// TestWaitForReplyRetriesTransientErrors: 502, 503 and 504 answers, as
// while the API restarts, are retried and the wait then succeeds; a 4xx
// is returned at once, with no retry.
func TestWaitForReplyRetriesTransientErrors(t *testing.T) {
	s := &waitServer{statuses: []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout},
		details: []string{waitDetail("idle", waitMsg("1", completed))}}
	m, err := s.client(t).WaitForReply(boundedCtx(t), testProject, testConv, "p1")
	if err != nil || m == nil || m.PromptID != "p1" {
		t.Fatalf("WaitForReply after three transient errors = %+v, %v; want p1", m, err)
	}
	if n := s.pollCount(); n != 4 {
		t.Errorf("%d polls, want 4 (three retried)", n)
	}
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusInternalServerError} {
		s := &waitServer{statuses: []int{status}, details: []string{waitDetail("idle", waitMsg("1", completed))}}
		_, err := s.client(t).WaitForReply(boundedCtx(t), testProject, testConv, "p1")
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Status != status {
			t.Errorf("%d: err = %v, want that APIError", status, err)
		}
		if n := s.pollCount(); n != 1 {
			t.Errorf("%d: %d polls, want 1 (no retry)", status, n)
		}
	}
}

// TestWaitForReplyRetryBudget: transient failures that outlast the budget
// end the wait with the last error, well before ctx; a network error (no
// answer at all) is retried the same way; and ctx ending during a retry's
// wait is ctx's error.
func TestWaitForReplyRetryBudget(t *testing.T) {
	s := &waitServer{statuses: make([]int, 1000), details: []string{waitDetail("idle", waitMsg("1", completed))}}
	for i := range s.statuses {
		s.statuses[i] = http.StatusServiceUnavailable
	}
	c := s.client(t)
	replyRetryBudget = 50 * time.Millisecond
	_, err := c.WaitForReply(boundedCtx(t), testProject, testConv, "p1")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusServiceUnavailable {
		t.Errorf("past the budget: err = %v, want the last 503", err)
	}
	if n := s.pollCount(); n < 3 {
		t.Errorf("%d polls within the budget, want it to have retried", n)
	}

	// No server at all: retried, then the transport error, not ctx's.
	srv := httptest.NewServer(http.NotFoundHandler())
	dead := New(srv.URL, nil)
	srv.Close()
	start := time.Now()
	_, err = dead.WaitForReply(boundedCtx(t), testProject, testConv, "p1")
	if err == nil || errors.As(err, &apiErr) || errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("no server: err = %v, want the transport error", err)
	}
	if d := time.Since(start); d < replyRetryBudget {
		t.Errorf("no server: returned after %s, want it to have retried for the %s budget", d, replyRetryBudget)
	}

	// ctx ending while a retry waits is ctx's error.
	replyRetryBudget, replyRetryFirst, replyRetryMax = time.Minute, 10*time.Second, 10*time.Second
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start = time.Now()
	if _, err := c.WaitForReply(ctx, testProject, testConv, "p1"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("ctx during a retry: err = %v, want the deadline", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("ctx during a retry: returned after %s, want at the deadline", d)
	}
}

// TestWaitForReplyRetryBudgetIsPerStreak: the budget counts consecutive
// failures only. A success resets it, so two short streaks further apart
// than the budget are both retried. The poll interval (300ms) is longer
// than the budget (200ms), so a budget kept from the first streak would
// end the wait at the second.
func TestWaitForReplyRetryBudgetIsPerStreak(t *testing.T) {
	s := &waitServer{statuses: []int{http.StatusServiceUnavailable, 0, http.StatusServiceUnavailable},
		details: []string{waitDetail("running", waitMsg("1", "")), waitDetail("running", waitMsg("1", "")), waitDetail("idle", waitMsg("1", completed))}}
	c := s.client(t)
	replyPollInterval, replyRetryBudget = 300*time.Millisecond, 200*time.Millisecond
	m, err := c.WaitForReply(boundedCtx(t), testProject, testConv, "p1")
	if err != nil || m == nil || m.CompletedAt == nil {
		t.Fatalf("WaitForReply over two short streaks = %+v, %v; want the completed message", m, err)
	}
	if n := s.pollCount(); n != 4 {
		t.Errorf("%d polls, want 4", n)
	}
}

// TestStillToComeTreatsQueuedLikeRunning (IMM-2413): a session whose next
// turn waits for a provider slot is live, so a wait goes on.
func TestStillToComeTreatsQueuedLikeRunning(t *testing.T) {
	m := &SessionMessage{}
	for status, want := range map[string]bool{"running": true, "queued": true, "idle": false, "stopped": false, "failed": false} {
		if got := stillToCome(m, status); got != want {
			t.Errorf("stillToCome(%q) = %v, want %v", status, got, want)
		}
	}
}
