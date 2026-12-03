package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/harness/state"
)

// Held-call deadlines (IMM-2012): an unanswered permission prompt is denied
// after the timeout, with answered_by TIMEOUT, and its turn completes.

func TestOverdueHeldCalls(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	const timeout = 10 * time.Minute
	v := state.View{Roots: []*state.Node{{
		ID: "root",
		PermissionRequests: []state.PermissionRequest{
			{RequestID: "due", ListedAt: t0},
			{RequestID: "early", ListedAt: t0.Add(time.Minute)},
			{RequestID: "answered", ListedAt: t0, Answer: &state.PermissionAnswer{AnsweredBy: harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_PERSON}},
			{RequestID: "undated"},
		},
		Children: []*state.Node{{ID: "child", PermissionRequests: []state.PermissionRequest{{RequestID: "child-due", ListedAt: t0.Add(-time.Hour)}}}},
	}}}
	ids := func(cs []heldCall) string {
		var out []string
		for _, c := range cs {
			if c.kind != heldPermission {
				t.Errorf("call %s kind = %v, want permission", c.id, c.kind)
			}
			out = append(out, c.id)
		}
		return strings.Join(out, ",")
	}
	for _, tc := range []struct {
		now  time.Time
		want string
	}{
		{t0.Add(timeout - time.Nanosecond), "child-due"},
		// The deadline itself is overdue.
		{t0.Add(timeout), "due,child-due"},
		{t0.Add(timeout + time.Minute), "due,early,child-due"},
	} {
		if got := ids(overdueHeldCalls(v, tc.now, timeout)); got != tc.want {
			t.Errorf("overdue at %s = %q, want %q", tc.now.Sub(t0), got, tc.want)
		}
	}
	if got := ids(heldCalls(v)); got != "due,early,answered,undated,child-due" {
		t.Errorf("held calls = %q, want every listed request", got)
	}
	if got := overdueHeldCalls(v, t0.Add(24*time.Hour), 0); len(got) != 0 {
		t.Errorf("with no timeout: %d overdue, want none", len(got))
	}
}

func TestTimeoutDecision(t *testing.T) {
	t.Parallel()
	d := timeoutDecision("req-1", 10*time.Minute)
	if d.GetRequestId() != "req-1" || d.GetAllow() ||
		d.GetAnsweredBy() != harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_TIMEOUT ||
		d.GetAnswerer() != "" || len(d.GetSuggestionIds()) != 0 || d.GetUpdatedInput() != "" {
		t.Fatalf("timeout decision = %v, want a plain deny answered by TIMEOUT", d)
	}
	if !strings.Contains(d.GetMessage(), "within 10 minutes, so") {
		t.Fatalf("timeout message = %q, want it to name the timeout", d.GetMessage())
	}
}

func TestSpokenDuration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		d    time.Duration
		want string
	}{
		{10 * time.Minute, "10 minutes"},
		{time.Second, "1 second"},
		{90 * time.Second, "1 minute and 30 seconds"},
		{time.Hour + 30*time.Minute + 5*time.Second, "1 hour, 30 minutes and 5 seconds"},
		{time.Hour + 59*time.Minute + 59*time.Second, "1 hour, 59 minutes and 59 seconds"},
		{2 * time.Hour, "2 hours"},
		{400 * time.Millisecond, "400ms"},
	} {
		if got := spokenDuration(tc.d); got != tc.want {
			t.Errorf("spokenDuration(%s) = %q, want %q", tc.d, got, tc.want)
		}
	}
}

func TestHeldCallSweepEvery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ timeout, want time.Duration }{
		{10 * time.Minute, 5 * time.Second},
		{30 * time.Second, 3 * time.Second},
		{50 * time.Millisecond, 10 * time.Millisecond},
	} {
		if got := heldCallSweepEvery(tc.timeout); got != tc.want {
			t.Errorf("sweep under %s = %s, want %s", tc.timeout, got, tc.want)
		}
	}
}

func TestWithHeldDeadlines(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	as := []LabAgent{{PermissionRequests: []LabPermissionRequest{{RequestID: "a", listedAt: t0}, {RequestID: "z"}},
		Children: []LabAgent{{PermissionRequests: []LabPermissionRequest{{RequestID: "c", listedAt: t0.Add(time.Second)}}}}}}
	withHeldDeadlines(as, time.Minute)
	if got := as[0].PermissionRequests[0].ExpiresAt; got == nil || !got.Equal(t0.Add(time.Minute)) {
		t.Errorf("expires_at = %v, want listed at plus the timeout", got)
	}
	if got := as[0].PermissionRequests[1].ExpiresAt; got != nil {
		t.Errorf("undated request expires_at = %v, want none", got)
	}
	if got := as[0].Children[0].PermissionRequests[0].ExpiresAt; got == nil || !got.Equal(t0.Add(time.Minute+time.Second)) {
		t.Errorf("child expires_at = %v, want its own deadline", got)
	}
}

// watchedLauncher wraps the rig's launcher so a test can see the decisions
// each session took and the snapshots it applied.
type watchedLauncher struct {
	LabLauncher
	mu       sync.Mutex
	sessions []*watchedSession
}

func (l *watchedLauncher) Launch(ctx context.Context, spec runtime.Spec) (LabSession, error) {
	s, err := l.LabLauncher.Launch(ctx, spec)
	if err != nil {
		return nil, err
	}
	w := &watchedSession{LabSession: s, events: make(chan *harnessv1.FromHarness)}
	go func() {
		defer close(w.events)
		for m := range s.Events() {
			if m.GetSnapshot() != nil {
				w.mu.Lock()
				w.snapshots++
				w.mu.Unlock()
			}
			w.events <- m
		}
	}()
	l.mu.Lock()
	l.sessions = append(l.sessions, w)
	l.mu.Unlock()
	return w, nil
}

func (l *watchedLauncher) session(i int) *watchedSession {
	l.mu.Lock()
	defer l.mu.Unlock()
	if i >= len(l.sessions) {
		return nil
	}
	return l.sessions[i]
}

type watchedSession struct {
	LabSession
	events chan *harnessv1.FromHarness

	mu        sync.Mutex
	decisions []*harnessv1.PermissionDecision // the ones the hub took
	answers   []*harnessv1.QuestionAnswer     // likewise
	snapshots int
}

func (s *watchedSession) RespondQuestion(ctx context.Context, a *harnessv1.QuestionAnswer) error {
	err := s.LabSession.(questionResponder).RespondQuestion(ctx, a)
	if err == nil {
		s.mu.Lock()
		s.answers = append(s.answers, a)
		s.mu.Unlock()
	}
	return err
}

// answersTaken counts the question answers the hub took, by answerer.
func (s *watchedSession) answersTaken() map[harnessv1.PermissionAnswerer]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[harnessv1.PermissionAnswerer]int{}
	for _, a := range s.answers {
		out[a.GetAnsweredBy()]++
	}
	return out
}

func (s *watchedSession) Events() <-chan *harnessv1.FromHarness { return s.events }

func (s *watchedSession) RespondPermission(ctx context.Context, d *harnessv1.PermissionDecision) error {
	err := s.LabSession.(permissionResponder).RespondPermission(ctx, d)
	if err == nil {
		s.mu.Lock()
		s.decisions = append(s.decisions, d)
		s.mu.Unlock()
	}
	return err
}

// decisionsTaken is a copy of the decisions the hub took.
func (s *watchedSession) decisionsTaken() []*harnessv1.PermissionDecision {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*harnessv1.PermissionDecision(nil), s.decisions...)
}

// taken counts the decisions the hub took, by answerer.
func (s *watchedSession) taken() map[harnessv1.PermissionAnswerer]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[harnessv1.PermissionAnswerer]int{}
	for _, d := range s.decisions {
		out[d.GetAnsweredBy()]++
	}
	return out
}

func (s *watchedSession) snapshotCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshots
}

// newTimeoutRig is a permission rig whose prompts time out after timeout,
// with its launches watched.
func newTimeoutRig(t *testing.T, timeout time.Duration, env map[string]string) (*convAPIRig, *watchedLauncher) {
	t.Helper()
	rig := newPermissionRig(t, env)
	rig.api.WithPermissionTimeout(timeout)
	rig.api.runner.mu.Lock()
	w := &watchedLauncher{LabLauncher: rig.api.runner.launcher}
	rig.api.runner.launcher = w
	rig.api.runner.mu.Unlock()
	return rig, w
}

// pollFor polls cond every 5 ms for up to d and reports whether it held, so
// the caller can assert on what it then sees rather than fail on a wait.
func pollFor(d time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(5 * time.Millisecond)
	}
	return true
}

// waitLastMessage polls until the session's last message is want, for up
// to 5s, and returns the final value. waitTurns only proves the turn finished
// its bookkeeping; the reply text can be stored after that, so read it here.
func (rig *convAPIRig) waitLastMessage(t *testing.T, id, want string) string {
	t.Helper()
	pollFor(5*time.Second, func() bool { return rig.lastMessage(id) == want })
	return rig.lastMessage(id)
}

// resolutions are the session's stored permission_resolved events, as
// outcome/answered_by/answerer.
func (rig *convAPIRig) resolutions(t *testing.T, id string) []string {
	t.Helper()
	var out []string
	for _, e := range rig.db.storedEvents(id) {
		if e.Kind != "permission_resolved" {
			continue
		}
		var ev struct {
			AgentEvent struct {
				PermissionResolved struct {
					Outcome    string `json:"outcome"`
					AnsweredBy string `json:"answered_by"`
					Answerer   string `json:"answerer"`
				} `json:"permission_resolved"`
			} `json:"agent_event"`
		}
		if err := json.Unmarshal(e.Event, &ev); err != nil {
			t.Fatal(err)
		}
		r := ev.AgentEvent.PermissionResolved
		out = append(out, r.Outcome+"/"+r.AnsweredBy+"/"+r.Answerer)
	}
	return out
}

const timedOutResolution = "PERMISSION_OUTCOME_DENIED/PERMISSION_ANSWERER_TIMEOUT/"

// TestPermissionPromptTimesOut: a prompt nobody answers is denied once the
// timeout passes; the live view gave its deadline; the agent is told why and
// its turn completes, which releases the provider slot, so a second
// session waiting at a concurrency limit of 1 then runs. The stored
// resolution names TIMEOUT.
func TestPermissionPromptTimesOut(t *testing.T) {
	t.Parallel()
	const timeout = time.Second
	rig, w := newTimeoutRig(t, timeout, nil)
	one := int32(1)
	rig.api.runner.slots.limitOf = func(context.Context, pgtype.UUID) (*int32, error) { return &one, nil }

	created := time.Now()
	a := rig.create(t, "run ls")
	req := rig.waitPending(t, a.ID)
	// The fake harness stamps no event time, so this deadline can only
	// come from the hub's own clock.
	if req.ExpiresAt == nil || req.ExpiresAt.Before(created.Add(timeout)) || req.ExpiresAt.After(time.Now().Add(timeout)) {
		t.Fatalf("pending request expires_at %v, want between %v and %v", req.ExpiresAt, created.Add(timeout), time.Now().Add(timeout))
	}

	// A second session on the same provider waits for A's slot.
	b := rig.create(t, "hello")
	time.Sleep(timeout / 3)
	if out := rig.get(t, b.ID); len(out.Body.Messages) != 1 || out.Body.Messages[0].CompletedAt != nil {
		t.Fatalf("B before A's timeout: %+v, want its one message not completed (A holds the only slot)", out.Body.Messages)
	}
	if got := pendingRequests(rig.get(t, a.ID)); len(got) != 1 || got[0].Answered {
		t.Fatalf("A before its timeout: %+v, want the request still pending and unanswered", got)
	}

	// Wait for A's reply for up to well past the timeout, then assert it.
	pollFor(timeout+4*time.Second, func() bool { return rig.lastMessage(a.ID) != "" })
	if got := rig.lastMessage(a.ID); !strings.HasPrefix(got, "denied: Nobody answered this permission prompt within 1 second, so") {
		t.Fatalf("A's reply = %q, want the timeout's denial", got)
	}
	rig.waitTurns(t, a.ID, 1)
	pollFor(2*time.Second, func() bool { return len(rig.resolutions(t, a.ID)) == 1 })
	if got := rig.resolutions(t, a.ID); len(got) != 1 || got[0] != timedOutResolution {
		t.Fatalf("A's resolutions = %v, want one %s", got, timedOutResolution)
	}
	if got := w.session(0).taken(); got[harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_TIMEOUT] != 1 || len(got) != 1 {
		t.Fatalf("decisions taken = %v, want exactly one TIMEOUT", got)
	}

	// The slot went back, so B ran.
	pollFor(3*time.Second, func() bool { return strings.HasPrefix(rig.lastMessage(b.ID), "reply to ") })
	if got := rig.lastMessage(b.ID); !strings.HasPrefix(got, "reply to ") {
		t.Fatalf("B's reply = %q, want its turn to have run once A's slot was released", got)
	}
	rig.waitTurns(t, b.ID, 1)
	if st := rig.get(t, a.ID).Body.Conversation.Status; st != SessionIdle {
		t.Fatalf("A status = %s, want idle (a timed-out prompt does not fail the session)", st)
	}
}

// TestPermissionAnsweredBeforeTimeout: a person who answers first wins, and
// the timeout does not fire later.
func TestPermissionAnsweredBeforeTimeout(t *testing.T) {
	t.Parallel()
	const timeout = 400 * time.Millisecond
	rig, w := newTimeoutRig(t, timeout, nil)
	c := rig.create(t, "run ls")
	req := rig.waitPending(t, c.ID)
	if code := rig.answer(t, c.ID, req.RequestID, map[string]any{"allow": true}); code != http.StatusOK {
		t.Fatalf("allow = %d, want 200", code)
	}
	rig.waitTurns(t, c.ID, 1)
	// Wait for the reply itself before the window: the window below is the
	// measurement, so it must come after the reply is stored, not replace the wait.
	rig.waitLastMessage(t, c.ID, "ran ls")
	// Hold past the deadline: the claim is that no timeout decision ever
	// comes, so this is a window, not a poll.
	time.Sleep(3 * timeout)
	if got := rig.lastMessage(c.ID); got != "ran ls" {
		t.Fatalf("reply = %q, want %q", got, "ran ls")
	}
	if got := rig.resolutions(t, c.ID); len(got) != 1 || got[0] != "PERMISSION_OUTCOME_ALLOWED/PERMISSION_ANSWERER_PERSON/"+testSub {
		t.Fatalf("resolutions = %v, want the person's allow only", got)
	}
	if got := w.session(0).taken(); got[harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_PERSON] != 1 || len(got) != 1 {
		t.Fatalf("decisions taken = %v, want exactly the person's", got)
	}
}

// TestPermissionTimeoutRacesAPerson: a person's answer and the timeout
// arriving together produce exactly one decision; the other is refused as
// not pending.
func TestPermissionTimeoutRacesAPerson(t *testing.T) {
	t.Parallel()
	// The sweep itself never fires here: the test drives the timeout's own
	// path, expireHeldCalls, against a clock past the deadline.
	rig, w := newTimeoutRig(t, time.Hour, nil)
	c := rig.create(t, "run ls")
	req := rig.waitPending(t, c.ID)
	r := rig.api.runner.activeSession(c.ID)
	if r == nil {
		t.Fatal("no active run")
	}
	view := w.session(0).View()

	in := &AnswerPermissionInput{RequestID: req.RequestID}
	in.Body.Allow = true
	var (
		start     = make(chan struct{})
		wg        sync.WaitGroup
		personErr error
		expired   int
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		personErr = r.decidePermission(context.Background(), personDecision(in, testSub))
	}()
	go func() {
		defer wg.Done()
		<-start
		expired = r.expireHeldCalls(context.Background(), view, time.Now().Add(2*time.Hour), time.Hour)
	}()
	close(start)
	wg.Wait()

	personWon := personErr == nil
	switch {
	case personWon && expired != 0, !personWon && expired != 1:
		t.Fatalf("person err %v, timeout decided %d: want exactly one winner", personErr, expired)
	case !personWon && personErr != errPermissionNotPending:
		t.Fatalf("person lost with %v, want errPermissionNotPending", personErr)
	}
	if got := w.session(0).taken(); len(got) != 1 {
		t.Fatalf("decisions taken = %v, want exactly one", got)
	}
	rig.waitTurns(t, c.ID, 1)
	pollFor(2*time.Second, func() bool { return len(rig.resolutions(t, c.ID)) == 1 })
	want := timedOutResolution
	if personWon {
		want = "PERMISSION_OUTCOME_ALLOWED/PERMISSION_ANSWERER_PERSON/" + testSub
	}
	if got := rig.resolutions(t, c.ID); len(got) != 1 || got[0] != want {
		t.Fatalf("resolutions = %v, want one %s", got, want)
	}
}

// TestPermissionTimeoutSurvivesReconnect: a harness that drops its stream
// and resyncs while holding a prompt keeps the prompt's deadline, and the
// timeout then denies it once, at the original deadline.
func TestPermissionTimeoutSurvivesReconnect(t *testing.T) {
	t.Parallel()
	const timeout = 2 * time.Second
	rig, w := newTimeoutRig(t, timeout, map[string]string{"FAKE_REDIAL_DELAY": "100ms"})
	c := rig.create(t, "redial ls")
	before := rig.waitPending(t, c.ID)

	waitUntil(t, "the resync snapshot applied", func() bool { s := w.session(0); return s != nil && s.snapshotCount() > 0 })
	after := pendingRequests(rig.get(t, c.ID))
	if len(after) != 1 || after[0].RequestID != before.RequestID || after[0].Answered {
		t.Fatalf("after the resync: %+v, want the same request, unanswered", after)
	}
	if before.ExpiresAt == nil || after[0].ExpiresAt == nil || !after[0].ExpiresAt.Equal(*before.ExpiresAt) {
		t.Fatalf("expires_at before the resync %v, after %v: want it set and unchanged (the deadline must not reset)",
			before.ExpiresAt, after[0].ExpiresAt)
	}

	pollFor(timeout+4*time.Second, func() bool { return rig.lastMessage(c.ID) != "" })
	if got := rig.lastMessage(c.ID); !strings.HasPrefix(got, "denied: Nobody answered") {
		t.Fatalf("reply = %q, want the timeout's denial", got)
	}
	rig.waitTurns(t, c.ID, 1)
	// Past the denial, no second timeout decision comes.
	time.Sleep(3 * heldCallSweepEvery(timeout))
	if got := w.session(0).taken(); got[harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_TIMEOUT] != 1 || len(got) != 1 {
		t.Fatalf("decisions taken = %v, want exactly one TIMEOUT", got)
	}
	if got := rig.resolutions(t, c.ID); len(got) != 1 || got[0] != timedOutResolution {
		t.Fatalf("resolutions = %v, want one %s", got, timedOutResolution)
	}
}

// Agent questions take the same deadline (IMM-2177): an unanswered question
// is answered as timed out, with answered_by TIMEOUT, and its turn completes.

func TestOverdueHeldQuestions(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	const timeout = 10 * time.Minute
	two := []state.Question{{Text: "a"}, {Text: "b"}}
	v := state.View{Roots: []*state.Node{{
		ID:                 "root",
		PermissionRequests: []state.PermissionRequest{{RequestID: "perm", ListedAt: t0}},
		QuestionRequests: []state.QuestionRequest{
			{RequestID: "q-due", ListedAt: t0, Questions: two},
			{RequestID: "q-early", ListedAt: t0.Add(time.Minute), Questions: two[:1]},
			{RequestID: "q-answered", ListedAt: t0, Questions: two, Answer: &state.QuestionAnswerAudit{AnsweredBy: harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_PERSON}},
			{RequestID: "q-undated", Questions: two},
		},
		Children: []*state.Node{{ID: "child", QuestionRequests: []state.QuestionRequest{{RequestID: "q-child", ListedAt: t0.Add(-time.Hour), Questions: two[:1]}}}},
	}}}
	desc := func(cs []heldCall) string {
		var out []string
		for _, c := range cs {
			out = append(out, fmt.Sprintf("%s:%s:%d", c.kind, c.id, c.questions))
		}
		return strings.Join(out, ",")
	}
	if got, want := desc(heldCalls(v)), "permission:perm:0,question:q-due:2,question:q-early:1,question:q-answered:2,question:q-undated:2,question:q-child:1"; got != want {
		t.Errorf("held calls = %q, want %q", got, want)
	}
	for _, tc := range []struct {
		now  time.Time
		want string
	}{
		{t0.Add(timeout - time.Nanosecond), "question:q-child:1"},
		{t0.Add(timeout), "permission:perm:0,question:q-due:2,question:q-child:1"},
		{t0.Add(timeout + time.Minute), "permission:perm:0,question:q-due:2,question:q-early:1,question:q-child:1"},
	} {
		if got := desc(overdueHeldCalls(v, tc.now, timeout)); got != tc.want {
			t.Errorf("overdue at %s = %q, want %q", tc.now.Sub(t0), got, tc.want)
		}
	}
	if heldQuestion.String() != "question" {
		t.Errorf("heldQuestion = %q, want question", heldQuestion)
	}
}

func TestTimeoutAnswer(t *testing.T) {
	t.Parallel()
	a := timeoutAnswer("q-1", 2)
	if a.GetRequestId() != "q-1" || a.GetAnsweredBy() != harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_TIMEOUT || a.GetAnswerer() != "" || len(a.GetReplies()) != 2 {
		t.Fatalf("timeout answer = %v, want two replies answered by TIMEOUT", a)
	}
	for i, r := range a.GetReplies() {
		if !r.GetDiscuss() || len(r.GetSelected()) != 0 || r.GetCustom() != "" {
			t.Errorf("reply %d = %v, want a bare discuss", i, r)
		}
	}
	// It fits the question it answers, so answerQuestion sends it.
	q := state.QuestionRequest{Questions: []state.Question{{Text: "a", Options: []state.QuestionOption{{Label: "x"}}}, {Text: "b", MultiSelect: true}}}
	if err := checkReplies(q, a.GetReplies()); err != nil {
		t.Fatalf("checkReplies refused the timeout answer: %v", err)
	}
}

func TestWithHeldDeadlinesQuestions(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	as := []LabAgent{{QuestionRequests: []LabQuestionRequest{{RequestID: "a", listedAt: t0}, {RequestID: "z"}},
		Children: []LabAgent{{QuestionRequests: []LabQuestionRequest{{RequestID: "c", listedAt: t0.Add(time.Second)}}}}}}
	withHeldDeadlines(as, time.Minute)
	if got := as[0].QuestionRequests[0].ExpiresAt; got == nil || !got.Equal(t0.Add(time.Minute)) {
		t.Errorf("expires_at = %v, want listed at plus the timeout", got)
	}
	if got := as[0].QuestionRequests[1].ExpiresAt; got != nil {
		t.Errorf("undated question expires_at = %v, want none", got)
	}
	if got := as[0].Children[0].QuestionRequests[0].ExpiresAt; got == nil || !got.Equal(t0.Add(time.Minute+time.Second)) {
		t.Errorf("child expires_at = %v, want its own deadline", got)
	}
	if got := labQuestionRequest(state.QuestionRequest{RequestID: "q", ListedAt: t0}).listedAt; !got.Equal(t0) {
		t.Errorf("labQuestionRequest listedAt = %v, want the view's %v", got, t0)
	}
}

// newQuestionTimeoutRig is a question rig whose held calls time out after
// timeout, with its launches watched.
func newQuestionTimeoutRig(t *testing.T, timeout time.Duration) (*convAPIRig, *watchedLauncher) {
	t.Helper()
	return newTimeoutRig(t, timeout, map[string]string{"FAKE_SCRIPT": "question"})
}

const timedOutReply = "answers: timed out | timed out"

// TestQuestionTimesOut: a question nobody answers is answered as timed out
// once the timeout passes; the live view gave its deadline; the agent gets
// the timeout's answer and its turn completes, which releases the provider
// slot, so a second session waiting at a concurrency limit of 1 then
// runs. The stored answer names TIMEOUT and keeps the question.
func TestQuestionTimesOut(t *testing.T) {
	t.Parallel()
	const timeout = time.Second
	rig, w := newQuestionTimeoutRig(t, timeout)
	one := int32(1)
	rig.api.runner.slots.limitOf = func(context.Context, pgtype.UUID) (*int32, error) { return &one, nil }

	created := time.Now()
	a := rig.create(t, "ask")
	q := rig.waitQuestion(t, a.ID)
	if q.ExpiresAt == nil || q.ExpiresAt.Before(created.Add(timeout)) || q.ExpiresAt.After(time.Now().Add(timeout)) {
		t.Fatalf("pending question expires_at %v, want between %v and %v", q.ExpiresAt, created.Add(timeout), time.Now().Add(timeout))
	}

	b := rig.create(t, "hello")
	time.Sleep(timeout / 3)
	if out := rig.get(t, b.ID); len(out.Body.Messages) != 1 || out.Body.Messages[0].CompletedAt != nil {
		t.Fatalf("B before A's timeout: %+v, want its one message not completed (A holds the only slot)", out.Body.Messages)
	}
	if got := pendingQuestions(rig.get(t, a.ID)); len(got) != 1 || got[0].Answered {
		t.Fatalf("A before its timeout: %+v, want the question still pending and unanswered", got)
	}

	pollFor(timeout+4*time.Second, func() bool { return rig.lastMessage(a.ID) != "" })
	if got := rig.lastMessage(a.ID); got != timedOutReply {
		t.Fatalf("A's reply = %q, want %q", got, timedOutReply)
	}
	rig.waitTurns(t, a.ID, 1)
	pollFor(2*time.Second, func() bool { return len(rig.storedAnswers(a.ID)) == 1 })
	got := rig.storedAnswers(a.ID)
	if len(got) != 1 || got[0].GetRequestId() != q.RequestID || got[0].GetOutcome() != harnessv1.QuestionOutcome_QUESTION_OUTCOME_ANSWERED ||
		got[0].GetAnsweredBy() != harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_TIMEOUT || got[0].GetAnswerer() != "" ||
		len(got[0].GetAnswers()) != 2 || got[0].GetAnswers()[0].GetQuestion() != "Which colour?" || got[0].GetAnswers()[1].GetAnswer() != "timed out" {
		t.Fatalf("A's stored answers = %v, want one answered by TIMEOUT", got)
	}
	if got := w.session(0).answersTaken(); got[harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_TIMEOUT] != 1 || len(got) != 1 {
		t.Fatalf("answers taken = %v, want exactly one TIMEOUT", got)
	}

	pollFor(3*time.Second, func() bool { return strings.HasPrefix(rig.lastMessage(b.ID), "reply to ") })
	if got := rig.lastMessage(b.ID); !strings.HasPrefix(got, "reply to ") {
		t.Fatalf("B's reply = %q, want its turn to have run once A's slot was released", got)
	}
	rig.waitTurns(t, b.ID, 1)
	if st := rig.get(t, a.ID).Body.Conversation.Status; st != SessionIdle {
		t.Fatalf("A status = %s, want idle (a timed-out question does not fail the session)", st)
	}
	if strings.Contains(rig.logs.String(), "held call timeout not delivered") {
		t.Fatalf("the timeout logged a failed delivery: %s", rig.logs.String())
	}
}

// TestQuestionTimeoutAfterAPerson: a sweep that read the view before a
// person answered decides nothing once they have, and treats that as the
// lost race it is, not as a failed delivery.
func TestQuestionTimeoutAfterAPerson(t *testing.T) {
	t.Parallel()
	rig, w := newQuestionTimeoutRig(t, time.Hour)
	c := rig.create(t, "ask")
	q := rig.waitQuestion(t, c.ID)
	r := rig.api.runner.activeSession(c.ID)
	if r == nil {
		t.Fatal("no active run")
	}
	stale := w.session(0).View()
	if code := rig.answerQ(t, c.ID, q.RequestID, map[string]any{"selected": []string{"Red"}}, map[string]any{"selected": []string{"S"}}); code != http.StatusOK {
		t.Fatalf("answer = %d, want 200", code)
	}
	if n := r.expireHeldCalls(context.Background(), stale, time.Now().Add(2*time.Hour), time.Hour); n != 0 {
		t.Fatalf("the stale sweep decided %d, want none", n)
	}
	rig.waitTurns(t, c.ID, 1)
	if got := rig.waitLastMessage(t, c.ID, "answers: Red | S"); got != "answers: Red | S" {
		t.Fatalf("reply = %q, want the person's answer", got)
	}
	if got := w.session(0).answersTaken(); got[harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_PERSON] != 1 || len(got) != 1 {
		t.Fatalf("answers taken = %v, want exactly the person's", got)
	}
	if strings.Contains(rig.logs.String(), "held call timeout not delivered") {
		t.Fatal("a lost race was logged as a failed delivery")
	}
}

// TestQuestionTimeoutRacesAPerson: a person's answer and the timeout arriving
// together produce exactly one answer; the other is refused as not pending.
func TestQuestionTimeoutRacesAPerson(t *testing.T) {
	t.Parallel()
	rig, w := newQuestionTimeoutRig(t, time.Hour)
	c := rig.create(t, "ask")
	q := rig.waitQuestion(t, c.ID)
	r := rig.api.runner.activeSession(c.ID)
	if r == nil {
		t.Fatal("no active run")
	}
	view := w.session(0).View()
	in := &AnswerQuestionInput{RequestID: q.RequestID}
	in.Body.Answers = []QuestionReplyBody{{Selected: []string{"Red"}}, {Selected: []string{"S"}}}
	var (
		start     = make(chan struct{})
		wg        sync.WaitGroup
		personErr error
		expired   int
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		personErr = r.answerQuestion(context.Background(), personAnswer(in, testSub))
	}()
	go func() {
		defer wg.Done()
		<-start
		expired = r.expireHeldCalls(context.Background(), view, time.Now().Add(2*time.Hour), time.Hour)
	}()
	close(start)
	wg.Wait()

	personWon := personErr == nil
	switch {
	case personWon && expired != 0, !personWon && expired != 1:
		t.Fatalf("person err %v, timeout decided %d: want exactly one winner", personErr, expired)
	case !personWon && personErr != errQuestionNotPending:
		t.Fatalf("person lost with %v, want errQuestionNotPending", personErr)
	}
	if got := w.session(0).answersTaken(); len(got) != 1 {
		t.Fatalf("answers taken = %v, want exactly one", got)
	}
	rig.waitTurns(t, c.ID, 1)
	want := timedOutReply
	if personWon {
		want = "answers: Red | S"
	}
	pollFor(2*time.Second, func() bool { return rig.lastMessage(c.ID) != "" })
	if got := rig.lastMessage(c.ID); got != want {
		t.Fatalf("reply = %q, want %q", got, want)
	}
}
