package server

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// These tests cover follow-ups folded into the running turn (IMM-2209): a
// message sent while a turn runs goes to the harness at once and stays
// queued until the agent takes it in (PromptConsumed); one folded into the
// turn completes with it; one that arrives too late runs as the next turn;
// and a message the agent never took in survives a stop between turns, to
// be sent when the session resumes.
//
// serialHarness is the fake harness. It models the Claude harness since
// IMM-2209 rather than the CLI's timing, which no test here can reach
// without a live model (the fold point comes from the #109 probes, see
// harnesses/claude/README.md): one turn at a time per session, prompts that
// arrive mid-turn held until the test folds them or the turn ends, and a
// stop failing every prompt it holds.

// serialHarness is a fake harness (onPrompt and onStop for fakeLabLauncher)
// that advertises prompt_consumed.
type serialHarness struct {
	mu   sync.Mutex
	seq  uint64
	turn int
	// hold says whether a prompt's turn stays open until the test calls
	// complete; otherwise it completes as soon as it starts.
	hold func(promptID string) bool
	st   map[*fakeLabSession]*serialState
	// noConsumed models a harness that advertises prompt_consumed and
	// never sends one, for the server's belt (followTurnLocked).
	noConsumed bool
	// interrupts are the turn ids InterruptTurn was sent for, and
	// ignoreInterrupt makes the harness ignore them (IMM-2026).
	interrupts      []string
	ignoreInterrupt bool
}

// serialState is one session's turn: the prompt it answers, its id, the
// prompts folded into it and the ones waiting for the next turn.
type serialState struct {
	host, turnID string
	folded       []string
	waiting      []string
}

func newSerialHarness(hold func(string) bool) *serialHarness {
	return &serialHarness{hold: hold, st: map[*fakeLabSession]*serialState{}}
}

// install makes l's sessions this harness, saying Hello with
// prompt_consumed.
func (h *serialHarness) install(l *fakeLabLauncher) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.onPrompt, l.onStop = h.onPrompt, h.onStop
	l.caps = &harnessv1.Capabilities{PromptConsumed: true}
}

func (h *serialHarness) next() uint64 { h.seq++; return h.seq }

func (h *serialHarness) state(s *fakeLabSession) *serialState {
	st := h.st[s]
	if st == nil {
		st = &serialState{}
		h.st[s] = st
		// InterruptTurn (IMM-2026) reaches this harness's model of it.
		interruptHooks.Store(s, func(turnID string) { h.interrupt(s, turnID) })
	}
	return st
}

func (h *serialHarness) onPrompt(s *fakeLabSession, promptID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.state(s)
	if st.host != "" {
		st.waiting = append(st.waiting, promptID)
		return
	}
	h.startLocked(s, st, promptID)
}

// startLocked opens promptID's turn under a turn id unique across every
// session, as the Claude harness's uuids are. h.mu must be held.
func (h *serialHarness) startLocked(s *fakeLabSession, st *serialState, promptID string) {
	h.turn++
	st.host, st.turnID = promptID, fmt.Sprintf("uuid-%d", h.turn)
	if !h.noConsumed {
		s.send(agentEvent("main", h.next(), &harnessv1.PromptConsumed{PromptId: promptID}))
	}
	s.send(agentEvent("main", h.next(), &harnessv1.TurnStarted{TurnId: st.turnID, PromptId: promptID}))
	if h.hold == nil || !h.hold(promptID) {
		h.completeLocked(s, st)
	}
}

// fold takes every waiting prompt of s into its open turn, between tool
// rounds: a tool call, then a PromptConsumed for each.
func (h *serialHarness) fold(s *fakeLabSession) {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.state(s)
	s.send(agentEvent("main", h.next(), &harnessv1.ToolStarted{ToolCallId: fmt.Sprintf("tool-%d", h.seq), Name: "Bash"}))
	for _, id := range st.waiting {
		if !h.noConsumed {
			s.send(agentEvent("main", h.next(), &harnessv1.PromptConsumed{PromptId: id}))
		}
	}
	st.folded, st.waiting = append(st.folded, st.waiting...), nil
}

// complete ends s's open turn, its folded prompts with it under its id,
// and starts the next waiting prompt's turn.
func (h *serialHarness) complete(s *fakeLabSession) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.completeLocked(s, h.state(s))
}

func (h *serialHarness) completeLocked(s *fakeLabSession, st *serialState) {
	if st.host == "" {
		panic("serialHarness: no open turn to complete")
	}
	s.send(agentEvent("main", h.next(), &harnessv1.Message{Text: "answer to " + st.host}))
	for _, id := range append([]string{st.host}, st.folded...) {
		s.send(agentEvent("main", h.next(), &harnessv1.TurnCompleted{TurnId: st.turnID, PromptId: id, Success: true}))
	}
	st.host, st.turnID, st.folded = "", "", nil
	if len(st.waiting) > 0 {
		next := st.waiting[0]
		st.waiting = st.waiting[1:]
		h.startLocked(s, st, next)
	}
}

// onStop fails every prompt s holds, as the Claude harness's stop does: the
// open turn and its folded prompts under its id, and each waiting prompt
// under a turn of its own, all with TURN_FAILURE_STOPPED.
func (h *serialHarness) onStop(s *fakeLabSession) {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.state(s)
	const reason = "The session stopped before this message finished"
	if st.host != "" {
		for _, id := range append([]string{st.host}, st.folded...) {
			s.send(agentEvent("main", h.next(), &harnessv1.TurnCompleted{TurnId: st.turnID, PromptId: id, Error: reason, Failure: harnessv1.TurnFailure_TURN_FAILURE_STOPPED}))
		}
	}
	for _, id := range st.waiting {
		h.turn++
		turn := fmt.Sprintf("uuid-%d", h.turn)
		s.send(
			agentEvent("main", h.next(), &harnessv1.TurnStarted{TurnId: turn, PromptId: id}),
			agentEvent("main", h.next(), &harnessv1.TurnCompleted{TurnId: turn, PromptId: id, Error: reason, Failure: harnessv1.TurnFailure_TURN_FAILURE_STOPPED}),
		)
	}
	h.st[s] = &serialState{}
}

// die fails every prompt s holds as the harness's query dying does (the
// SDK session ended under it, not a stop): the session stays up.
func (h *serialHarness) die(s *fakeLabSession) {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.state(s)
	const reason = "The SDK session ended before this message finished"
	if st.host != "" {
		for _, id := range append([]string{st.host}, st.folded...) {
			s.send(agentEvent("main", h.next(), &harnessv1.TurnCompleted{TurnId: st.turnID, PromptId: id, Error: reason}))
		}
	}
	for _, id := range st.waiting {
		h.turn++
		turn := fmt.Sprintf("uuid-%d", h.turn)
		s.send(
			agentEvent("main", h.next(), &harnessv1.TurnStarted{TurnId: turn, PromptId: id}),
			agentEvent("main", h.next(), &harnessv1.TurnCompleted{TurnId: turn, PromptId: id, Error: reason}),
		)
	}
	h.st[s] = &serialState{}
}

// liveMessage is session r's live message n.
func liveMessage(t *testing.T, r *sessionRun, n int) ConversationMessage {
	t.Helper()
	for _, m := range r.liveMessages() {
		if m.N == n {
			return m
		}
	}
	t.Fatalf("no message %d", n)
	return ConversationMessage{}
}

// consumedNs is the message numbers whose consumed_at was stored, in order.
func (f *fakeConvStore) consumedNs() []int32 {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []int32
	for _, c := range f.consumes {
		out = append(out, c.N)
	}
	return out
}

// TestSessionFoldsAMessageIntoTheRunningTurn: a message sent mid-turn
// goes to the harness at once, queued until the agent folds it in; then it
// completes with the turn, under its id and with its reply, the turn
// counts once and the session goes idle once, after both.
func TestSessionFoldsAMessageIntoTheRunningTurn(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	clock := &labClock{t: time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)}
	rig.runner.now = clock.now
	h := newSerialHarness(func(id string) bool { return strings.HasSuffix(id, "-1") })
	h.install(rig.launcher)
	r := rig.start(t, "one")
	rig.waitTurnStarted(t)
	clock.advance(time.Second)

	p, err := r.sendPrompt(context.Background(), "two", "u1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.N != 2 || !p.Queued || p.TurnID != "" {
		t.Errorf("send mid-turn = %+v, want n 2, queued", p)
	}
	// sendPrompt answers after the run tried to send it.
	s := rig.launcher.all()[0]
	if got := s.promptList(); len(got) != 2 || got[1] != promptID(r, 2)+"|two" {
		t.Fatalf("prompts = %v, want the follow-up sent mid-turn", got)
	}
	if m := liveMessage(t, r, 2); !m.Queued || m.ConsumedAt != nil {
		t.Errorf("message 2 before the agent took it in: queued %v consumed_at %v, want queued", m.Queued, m.ConsumedAt)
	}

	h.fold(s)
	rig.sentinel(t, s)
	m2 := liveMessage(t, r, 2)
	if m2.Queued || m2.ConsumedAt == nil || m2.CompletedAt != nil {
		t.Errorf("message 2 folded: queued %v consumed_at %v completed %v, want taken in, open", m2.Queued, m2.ConsumedAt, m2.CompletedAt)
	}
	// A repeated PromptConsumed changes nothing: it is taken in once.
	clock.advance(time.Second)
	s.send(agentEvent("main", 900, &harnessv1.PromptConsumed{PromptId: promptID(r, 2)}))
	rig.sentinel(t, s)
	if m := liveMessage(t, r, 2); m2.ConsumedAt != nil && (m.ConsumedAt == nil || !m.ConsumedAt.Equal(*m2.ConsumedAt)) {
		t.Errorf("consumed_at after a repeat = %v, want %v", m.ConsumedAt, m2.ConsumedAt)
	}
	if status, _ := r.live(); status != SessionRunning {
		t.Errorf("status with the folded message open = %s, want running", status)
	}

	clock.advance(time.Second)
	h.complete(s)
	rig.waitCompleted(t, 2)
	m1, m2 := liveMessage(t, r, 1), liveMessage(t, r, 2)
	if m1.TurnID == "" || m2.TurnID != m1.TurnID {
		t.Errorf("turn ids = %q, %q; want the folded message under its host's", m1.TurnID, m2.TurnID)
	}
	if m2.Success == nil || !*m2.Success || m2.Reply != m1.Reply || m1.Reply != "answer to "+promptID(r, 1) {
		t.Errorf("replies = %q, %q (success %v); want the host turn's for both", m1.Reply, m2.Reply, m2.Success)
	}
	if got := rig.store.consumedNs(); len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Errorf("consumed_at stored for %v, want 1 then 2", got)
	}
	if !r.requestStop() {
		t.Fatal("stop refused")
	}
	waitDone(t, r)
	rig.assertStatuses(t, SessionRunning, SessionIdle, SessionStopped)
	// Message 1 ran 3s and message 2, accepted 1s in, ended with it: the
	// overlap counts once.
	if s := rig.store.lastSummary(t); s.Turns != 1 || s.Prompts != 2 || s.ErrorCount != 0 || s.WallTimeMS != 3000 {
		t.Errorf("summary turns %d prompts %d wall %dms errors %v, want 1 turn for 2 messages over 3000ms", s.Turns, s.Prompts, s.WallTimeMS, s.Errors)
	}
}

// TestSessionRunsALateMessageAsItsOwnTurn: a follow-up the agent does
// not fold (it came after the last tool round) stays queued while the
// turn finishes, then runs as a turn of its own; the session stays
// running in between.
func TestSessionRunsALateMessageAsItsOwnTurn(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	h := newSerialHarness(func(id string) bool { return strings.HasSuffix(id, "-1") })
	h.install(rig.launcher)
	r := rig.start(t, "one")
	rig.waitTurnStarted(t)
	if _, err := r.sendPrompt(context.Background(), "two", "u1", nil); err != nil {
		t.Fatal(err)
	}
	s := rig.launcher.all()[0]
	h.complete(s)
	rig.waitCompleted(t, 2)
	m1, m2 := liveMessage(t, r, 1), liveMessage(t, r, 2)
	if m2.TurnID == "" || m2.TurnID == m1.TurnID || m2.Reply != "answer to "+promptID(r, 2) {
		t.Errorf("message 2 turn %q reply %q, message 1 turn %q; want its own turn and reply", m2.TurnID, m2.Reply, m1.TurnID)
	}
	if !r.requestStop() {
		t.Fatal("stop refused")
	}
	waitDone(t, r)
	rig.assertStatuses(t, SessionRunning, SessionIdle, SessionStopped)
	if s := rig.store.lastSummary(t); s.Turns != 2 {
		t.Errorf("summary turns = %d, want 2", s.Turns)
	}
}

// TestSessionStopFailsQueuedMessages: a person's stop with a message
// the agent never took in ends the session stopped; the harness fails
// the message, it is never sent again, the summary says so, and the rows
// are unqueued.
func TestSessionStopFailsQueuedMessages(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	h := newSerialHarness(func(string) bool { return true })
	h.install(rig.launcher)
	r := rig.start(t, "hi")
	rig.waitTurnStarted(t)
	if p, err := r.sendPrompt(context.Background(), "later", "u1", nil); err != nil || !p.Queued {
		t.Fatalf("send mid-turn = %+v, %v; want it queued", p, err)
	}
	if !r.requestStop() {
		t.Fatal("stop refused")
	}
	waitDone(t, r)
	rig.assertStatuses(t, SessionRunning, SessionStopped)
	m := liveMessage(t, r, 2)
	if m.Queued || m.CompletedAt == nil || m.Success == nil || *m.Success || m.TurnID != "" || m.ConsumedAt != nil {
		t.Errorf("message 2 after the stop: %+v, want failed with no turn, not queued", m)
	}
	if s := rig.store.lastSummary(t); !strings.Contains(strings.Join(s.Errors, "|"), "1 queued message(s) were not sent") {
		t.Errorf("errors = %v, want the unsent message noted", s.Errors)
	}
	rig.store.mu.Lock()
	defer rig.store.mu.Unlock()
	if len(rig.store.unqueues) != 1 {
		t.Errorf("unqueues = %d, want 1", len(rig.store.unqueues))
	}
	if st := rig.store.starts; len(st) != 1 || st[0].N != 1 {
		t.Errorf("turn starts stored = %+v, want message 1's only", st)
	}
}

// TestSessionQueryDeathFailsQueued: the harness failing what it holds
// because its query died (no stop) fails a message the agent never took
// in; the session goes on, idle, and is not resumed for it.
func TestSessionQueryDeathFailsQueued(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	h := newSerialHarness(func(string) bool { return true })
	h.install(rig.launcher)
	r := rig.start(t, "hi")
	rig.waitTurnStarted(t)
	if _, err := r.sendPrompt(context.Background(), "later", "u1", nil); err != nil {
		t.Fatal(err)
	}
	s := rig.launcher.all()[0]
	h.die(s)
	rig.waitCompleted(t, 2)
	if m := liveMessage(t, r, 2); m.Queued || m.Success == nil || *m.Success || m.TurnID != "" {
		t.Errorf("message 2 = %+v, want failed with no turn, not queued", m)
	}
	if status, _ := r.live(); status != SessionIdle {
		t.Errorf("status = %s, want idle", status)
	}
	if !r.requestStop() {
		t.Fatal("stop refused")
	}
	waitDone(t, r)
}

// TestSessionTakesAMessageInAtItsTurnStart: from a harness that does
// not send PromptConsumed, a message is taken in when its turn starts.
func TestSessionTakesAMessageInAtItsTurnStart(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	r := rig.start(t, "hi")
	rig.waitTurnStarted(t)
	waitUntil(t, "message 1 taken in", func() bool { return liveMessage(t, r, 1).ConsumedAt != nil })
	if m := liveMessage(t, r, 1); m.Queued || m.CompletedAt != nil {
		t.Errorf("message 1 = %+v, want taken in, open", m)
	}
	if !r.requestStop() {
		t.Fatal("stop refused")
	}
	waitDone(t, r)
}

// TestSessionResumeSendsOnlyQueued: a resume adopts the stored
// messages still queued, and no other: a message cut off mid-turn (a turn
// id, no completion, not queued) is not sent again. Both queued ones go to
// the harness on its Hello, in order, though the first's turn is open.
func TestSessionResumeSendsOnlyQueued(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	h := newSerialHarness(func(id string) bool { return strings.HasSuffix(id, "-2") })
	h.install(rig.launcher)
	at := pgtype.Timestamptz{Time: time.Now(), Valid: true}
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	idStr := uuidString(id)
	stored := []sqlc.SessionMessage{
		{SessionID: id, N: 1, PromptID: "conv-" + idStr + "-1", Prompt: "cut off", SentAt: at, TurnID: "uuid-a"},
		{SessionID: id, N: 2, PromptID: "conv-" + idStr + "-2", Prompt: "waiting", SentAt: at, Queued: true},
		{SessionID: id, N: 3, PromptID: "conv-" + idStr + "-3", Prompt: "also waiting", SentAt: at, Queued: true},
	}
	p := labPlan{
		cfg:     LabConfig{Harness: LabHarnessClaude, Model: "claude-test"},
		env:     map[string]string{"ANTHROPIC_API_KEY": convSecret, "HUDDLE_MODEL": "claude-test"},
		secret:  []byte(convSecret),
		harness: LabHarness{Image: "registry.invalid/harness:1", Command: []string{"node", "main.js"}},
	}
	row := sqlc.Session{ID: id, ProjectID: rig.project, Status: SessionRunning, Generation: rig.store.claim()}
	r, _, err := rig.runner.resumeSession(row, p, "", nil, sessionResume{from: SessionInterrupted, messages: stored})
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "message 2 taken in", func() bool { return liveMessage(t, r, 2).ConsumedAt != nil })
	s := rig.launcher.all()[0]
	rig.sentinel(t, s)
	want := "conv-" + idStr + "-2|waiting,conv-" + idStr + "-3|also waiting"
	if got := strings.Join(s.promptList(), ","); got != want {
		t.Errorf("prompts = %v, want the queued messages only, both at once", got)
	}
	h.complete(s)
	waitUntil(t, "message 3 completed", func() bool { return liveMessage(t, r, 3).CompletedAt != nil })
	if !r.requestStop() {
		t.Fatal("stop refused")
	}
	waitDone(t, r)
}

// TestSessionNoHelloRetriesAfterABackoff: a resume whose harness never
// said Hello ends with its queued messages kept and is resumed again after
// a backoff, as one that ran is at once; past maxNoHelloResumes launches in
// a row that never said Hello it is left for the next message (IMM-2209).
func TestSessionNoHelloRetriesAfterABackoff(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		hello        bool
		before       int // earlier launches in a row that never said Hello
		wantResumed  bool
		wantLog      string
		wantNoHellos int
		from         string // the status resumed from; "" is idle
	}{
		// A launch that said Hello and then ended with messages still queued
		// is now only a later turn waiting with its harness up (a first
		// launch holds its slot before the pod exists, IMM-2438): that case
		// is TestSessionOnlyWaitingIsBetweenTurns.
		{"no hello", false, 0, true, "retrying after a backoff", 1, ""},
		{"no hello, last retry", false, maxNoHelloResumes - 1, true, "retrying after a backoff", maxNoHelloResumes, ""},
		{"no hello, past the cap", false, maxNoHelloResumes, false, "keeps ending before Hello", maxNoHelloResumes + 1, ""},
		// A server start resumes an interrupted session too; a launch
		// of it that never says Hello leaves it interrupted, and it is
		// retried all the same.
		{"no hello, interrupted", false, 0, true, "retrying after a backoff", 1, SessionInterrupted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			from := tc.from
			if from == "" {
				from = SessionIdle
			}
			rig := newConvRig(t, &sessionPlan{})
			rig.launcher.noHello = !tc.hello
			resumed := make(chan time.Time, 1)
			rig.runner.mu.Lock()
			rig.runner.autoResume = func(string) resumeOutcome { resumed <- time.Now(); return resumeSettled }
			rig.runner.resumeBackoff, rig.runner.resumeBackoffMax = 40*time.Millisecond, 80*time.Millisecond
			rig.runner.mu.Unlock()
			id, err := newUUID()
			if err != nil {
				t.Fatal(err)
			}
			for range tc.before {
				rig.runner.noteNoHello(uuidString(id))
			}
			at := pgtype.Timestamptz{Time: time.Now(), Valid: true}
			stored := []sqlc.SessionMessage{{SessionID: id, N: 1, PromptID: "conv-" + uuidString(id) + "-1", Prompt: "waiting", SentAt: at, Queued: true}}
			p := labPlan{
				cfg:     LabConfig{Harness: LabHarnessClaude, Model: "claude-test"},
				env:     map[string]string{"ANTHROPIC_API_KEY": convSecret, "HUDDLE_MODEL": "claude-test"},
				secret:  []byte(convSecret),
				harness: LabHarness{Image: "registry.invalid/harness:1", Command: []string{"node", "main.js"}},
			}
			row := sqlc.Session{ID: id, ProjectID: rig.project, Status: SessionRunning, Generation: rig.store.claim()}
			r, _, err := rig.runner.resumeSession(row, p, "", nil, sessionResume{from: from, messages: stored})
			if err != nil {
				t.Fatal(err)
			}
			waitUntil(t, "launched", func() bool { return len(rig.launcher.all()) == 1 })
			rig.launcher.all()[0].end(nil)
			waitDone(t, r)
			ended := time.Now()
			end := SessionIdle
			if !tc.hello {
				end = from // the agent saw nothing, so it can be resumed again
			}
			rig.assertStatuses(t, SessionRunning, end)
			select {
			case at := <-resumed:
				if !tc.wantResumed {
					t.Fatal("resumed past the cap")
				}
				// A launch that never said Hello waits its backoff first.
				if wait := at.Sub(ended); !tc.hello && wait < 30*time.Millisecond {
					t.Errorf("resumed %v after the run ended, want the backoff first", wait)
				}
			case <-time.After(2 * time.Second):
				if tc.wantResumed {
					t.Fatal("not resumed")
				}
			}
			if !strings.Contains(rig.logs.String(), tc.wantLog) {
				t.Errorf("logs lack %q:\n%s", tc.wantLog, rig.logs.String())
			}
			rig.runner.mu.Lock()
			got := rig.runner.noHello[uuidString(id)]
			rig.runner.mu.Unlock()
			if got != tc.wantNoHellos {
				t.Errorf("launches in a row without Hello = %d, want %d", got, tc.wantNoHellos)
			}
		})
	}
}

// TestSessionResumeLaterWaitsForTheRun: the automatic resume runs once
// the run that left the messages has ended, not before (a resume while it
// is still registered would be refused as busy).
func TestSessionResumeLaterWaitsForTheRun(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	after := make(chan struct{})
	closedAtCall := make(chan bool, 1)
	rig.runner.mu.Lock()
	rig.runner.autoResume = func(string) resumeOutcome {
		select {
		case <-after:
			closedAtCall <- true
		default:
			closedAtCall <- false
		}
		return resumeSettled
	}
	rig.runner.mu.Unlock()
	rig.runner.resumeLater("x", after, 0)
	time.Sleep(50 * time.Millisecond)
	close(after)
	select {
	case ok := <-closedAtCall:
		if !ok {
			t.Error("resumed before the run ended")
		}
	case <-time.After(loadFactor * 5 * time.Second):
		t.Fatal("not resumed")
	}
}

// TestSessionKeepsQueuedTerms: each condition of keepsQueuedLocked.
func TestSessionKeepsQueuedTerms(t *testing.T) {
	t.Parallel()
	failed := &harnessv1.TurnCompleted{PromptId: "p", Error: "stopped"}
	base := func() *sessionRun {
		return &sessionRun{closing: true, prompts: []labPrompt{{id: "p", queued: true, sent: true}}}
	}
	if !base().keepsQueuedLocked(failed) {
		t.Fatal("a queued message failed by a stop is not kept")
	}
	for name, c := range map[string]struct {
		tc  *harnessv1.TurnCompleted
		mod func(r *sessionRun)
	}{
		"no completion":  {nil, nil},
		"succeeded":      {&harnessv1.TurnCompleted{PromptId: "p", Success: true}, nil},
		"not closing":    {failed, func(r *sessionRun) { r.closing = false }},
		"person stopped": {failed, func(r *sessionRun) { r.userStopped = true }},
		"error":          {failed, func(r *sessionRun) { r.fatal = true }},
		"other prompt":   {&harnessv1.TurnCompleted{PromptId: "q", Error: "stopped"}, nil},
		"already done":   {failed, func(r *sessionRun) { r.prompts[0].done = true }},
		"taken in":       {failed, func(r *sessionRun) { r.prompts[0].queued = false }},
	} {
		r := base()
		if c.mod != nil {
			c.mod(r)
		}
		if r.keepsQueuedLocked(c.tc) {
			t.Errorf("%s: kept queued", name)
		}
	}
}

// TestSessionUntakenCount: a message counts as never taken in while
// it has no consumed_at and has not succeeded.
func TestSessionUntakenCount(t *testing.T) {
	t.Parallel()
	at := time.Now()
	r := &sessionRun{prompts: []labPrompt{
		{queued: true},               // waiting: counts
		{done: true},                 // failed before it was read: counts
		{done: true, ok: true},       // answered, never seen consumed: does not
		{consumedAt: at, done: true}, // read, then failed: does not
		{consumedAt: at},             // read, open: does not
	}}
	if n := r.untakenCountLocked(); n != 2 {
		t.Errorf("untaken = %d, want 2", n)
	}
}

// TestLabCounterCountsATurnOnce: completions under one turn id count one
// turn; ones with no turn id each count.
func TestLabCounterCountsATurnOnce(t *testing.T) {
	t.Parallel()
	c := newLabCounter()
	for i, id := range []string{"u1", "u1", "", ""} {
		c.add(agentEvent("main", uint64(i+1), &harnessv1.TurnCompleted{TurnId: id, PromptId: fmt.Sprint(i), Success: true}), labScrubber{})
	}
	if got := c.summary().Turns; got != 3 {
		t.Errorf("turns = %d, want 3", got)
	}
}

// newConvRunner is a runner over rig's store and launcher with resume as
// its autoResume hook, started with ctx.
func (rig *convRig) newConvRunner(t *testing.T, ctx context.Context, resume func(string) resumeOutcome) *sessionRunner {
	t.Helper()
	c := newSessionRunner(rig.store, zap.NewNop())
	c.flushEvery, c.autoResume = 5*time.Millisecond, resume
	ctx, cancel := context.WithCancel(ctx)
	if err := c.Start(ctx, rig.launcher); err != nil {
		cancel()
		t.Fatal(err)
	}
	// A test that fails part way leaves its runs up: end them, then wait.
	// Bounded, so a goroutine a mutant leaves blocked fails the test rather
	// than hanging the package until go test's timeout.
	t.Cleanup(func() { cancel(); waitRunner(t, c, 10*time.Second) })
	return c
}

// TestSessionQueuedMessageSurvivesAShutdown: a server shutting down
// mid-turn leaves the session interrupted; the message the agent had
// not taken in stays queued, with no turn, and a resume with no message of
// its own sends it first, under its own number, then a new message after.
func TestSessionQueuedMessageSurvivesAShutdown(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	h := newSerialHarness(func(id string) bool { return strings.HasSuffix(id, "-1") })
	h.install(rig.launcher)
	r := rig.start(t, "one")
	rig.waitTurnStarted(t)
	if _, err := r.sendPrompt(context.Background(), "two", "u1", nil); err != nil {
		t.Fatal(err)
	}
	rig.cancel()
	waitDone(t, r)
	rig.assertStatuses(t, SessionRunning, SessionInterrupted)
	if m := liveMessage(t, r, 2); !m.Queued || m.CompletedAt != nil || m.TurnID != "" {
		t.Errorf("message 2 after the shutdown: %+v, want queued, no turn", m)
	}
	if s := rig.store.lastSummary(t); s.ErrorCount != 1 {
		// Message 1's turn failing is the one error; message 2 is kept.
		t.Errorf("errors = %v, want message 1's turn only", s.Errors)
	}
	stored := rig.store.storedMessages()
	if len(stored) != 2 || stored[0].Queued || !stored[1].Queued || stored[1].TurnID != "" {
		t.Fatalf("stored = %+v, want message 2 still queued with no turn", stored)
	}

	// The next server resumes it.
	c := rig.newConvRunner(t, context.Background(), nil)
	// The new server's clock reads an hour past message 2's sent_at, and
	// never moves: its time counts from the launch, so it adds nothing.
	clock := &labClock{t: stored[1].SentAt.Time.Add(time.Hour)}
	c.now = clock.now
	rig.runner = c
	p := labPlan{
		cfg:     LabConfig{Harness: LabHarnessClaude, Model: "claude-test"},
		env:     map[string]string{"ANTHROPIC_API_KEY": convSecret, "HUDDLE_MODEL": "claude-test"},
		secret:  []byte(convSecret),
		harness: LabHarness{Image: "registry.invalid/harness:1", Command: []string{"node", "main.js"}},
	}
	h.hold = func(string) bool { return false }
	row := sqlc.Session{ID: r.id, ProjectID: rig.project, Status: SessionRunning, Generation: rig.store.claim()}
	r2, sent, err := c.resumeSession(row, p, "", nil, sessionResume{from: SessionInterrupted, messages: stored})
	if err != nil {
		t.Fatal(err)
	}
	if sent.N != 0 {
		t.Errorf("a resume with no message answered %+v", sent)
	}
	waitUntil(t, "message 2 completed", func() bool { m := liveMessage(t, r2, 2); return m.CompletedAt != nil })
	waitUntil(t, "idle", func() bool { st, _ := r2.live(); return st == SessionIdle })
	p3, err := r2.sendPrompt(context.Background(), "three", "u1", nil)
	if err != nil || p3.N != 3 {
		t.Fatalf("message after the resume = %+v, %v; want n 3", p3, err)
	}
	waitUntil(t, "message 3 completed", func() bool { m := liveMessage(t, r2, 3); return m.CompletedAt != nil })
	s2 := rig.launcher.all()[1]
	if got := s2.promptList(); len(got) != 2 || got[0] != promptID(r, 2)+"|two" || got[1] != promptID(r, 3)+"|three" {
		t.Errorf("resumed prompts = %v, want the queued message, then the new one", got)
	}
	if msgs := r2.liveMessages(); len(msgs) != 3 || msgs[0].N != 1 || msgs[1].N != 2 || msgs[2].N != 3 {
		t.Errorf("messages after the resume = %+v, want 1, 2, 3 once each", msgs)
	}
	if !r2.requestStop() {
		t.Fatal("stop refused")
	}
	waitDone(t, r2)
	rig.assertStatuses(t, SessionRunning, SessionInterrupted, SessionRunning, SessionIdle,
		SessionRunning, SessionIdle, SessionStopped)
	if s := rig.store.lastSummary(t); s.WallTimeMS >= 60_000 {
		t.Errorf("wall time = %dms, want the first launch's only (under a minute)", s.WallTimeMS)
	}
	rig.store.mu.Lock()
	inserts := len(rig.store.inserts)
	rig.store.mu.Unlock()
	if inserts != 3 {
		t.Errorf("messages inserted = %d, want 3 (the queued one is not stored again)", inserts)
	}
}

// TestSessionStartResumesQueued: a server starting resumes every
// session the store lists with queued messages.
func TestSessionStartResumesQueued(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	var ids []pgtype.UUID
	for range 2 {
		id, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	rig.store.mu.Lock()
	rig.store.queuedIDs = ids
	rig.store.mu.Unlock()
	got := make(chan string, 4)
	rig.newConvRunner(t, context.Background(), func(id string) resumeOutcome { got <- id; return resumeSettled })
	seen := map[string]bool{}
	for range ids {
		select {
		case id := <-got:
			seen[id] = true
		case <-time.After(loadFactor * 5 * time.Second):
			t.Fatalf("resumed %v, want both", seen)
		}
	}
	for _, id := range ids {
		if !seen[uuidString(id)] {
			t.Errorf("%s not resumed", uuidString(id))
		}
	}
}

// TestSessionMessageFromRowQueued: a stored message is queued only
// until its turn completes, and carries its consumed_at.
func TestSessionMessageFromRowQueued(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	m := sessionMessageFromRow(sqlc.SessionMessage{N: 1, Queued: true})
	if !m.Queued || m.ConsumedAt != nil {
		t.Errorf("queued row = %+v", m)
	}
	m = sessionMessageFromRow(sqlc.SessionMessage{N: 1, Queued: true, CompletedAt: pgtype.Timestamptz{Time: at, Valid: true}})
	if m.Queued {
		t.Error("a completed row is queued")
	}
	m = sessionMessageFromRow(sqlc.SessionMessage{N: 1, ConsumedAt: pgtype.Timestamptz{Time: at, Valid: true}})
	if m.Queued || m.ConsumedAt == nil || !m.ConsumedAt.Equal(at) {
		t.Errorf("consumed row = %+v", m)
	}
}

// TestNewSessionAPIWiresAutoResume: the runner resumes a session
// with queued messages through the API's resume (IMM-2209).
func TestNewSessionAPIWiresAutoResume(t *testing.T) {
	t.Parallel()
	if a := NewSessionAPI(nil, nil, nil); a.runner.autoResume == nil {
		t.Error("autoResume not wired")
	}
}

// TestSessionAPIResumesQueued: the API's automatic resume relaunches an
// idle session and sends the message it holds queued, with no message
// of its own; the stored row then shows it taken in and answered. A
// queued row on a stopped session reads not queued.
func TestSessionAPIResumesQueued(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "first")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)
	var id pgtype.UUID
	if err := id.Scan(c.ID); err != nil {
		t.Fatal(err)
	}
	rig.db.mu.Lock()
	rig.db.messages[id] = append(rig.db.messages[id], sqlc.SessionMessage{
		SessionID: id, N: 2, PromptID: "conv-" + c.ID + "-2", Prompt: "left queued", CreatedBy: "u1",
		SentAt: pgtype.Timestamptz{Time: time.Now(), Valid: true}, Queued: true,
	})
	rig.db.mu.Unlock()
	if m := rig.get(t, c.ID).Body.Messages; len(m) != 2 || !m[1].Queued {
		t.Fatalf("messages before the resume = %+v, want the second queued", m)
	}

	rig.api.resumeQueued(c.ID)
	out := rig.waitTurns(t, c.ID, 2)
	if m := out.Body.Messages[1]; m.Queued || m.ConsumedAt == nil || m.Reply != "answer 2" {
		t.Errorf("message 2 after the resume = %+v, want taken in and answered", m)
	}
	ss := rig.launcher.all()
	if got := ss[len(ss)-1].promptList(); len(got) != 1 || got[0] != "conv-"+c.ID+"-2|left queued" {
		t.Errorf("resumed prompts = %v, want the queued message only", got)
	}
	rec := rig.do(t, http.MethodPost, convPath(ConversationStopPath, rig.project, c.ID), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("stop = %d %s", rec.Code, rec.Body)
	}
	rig.db.mu.Lock()
	ms := rig.db.messages[id]
	ms[len(ms)-1].Queued, ms[len(ms)-1].CompletedAt = true, pgtype.Timestamptz{}
	rig.db.mu.Unlock()
	if m := rig.get(t, c.ID).Body.Messages; m[1].Queued {
		t.Errorf("a queued row on a stopped session reads queued: %+v", m[1])
	}
}
