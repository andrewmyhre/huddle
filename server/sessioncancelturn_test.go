package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// These tests cover cancel turn (IMM-2452): the running turn is cut, its
// messages are stored as cancelled with who and when, nothing is requeued,
// what is queued behind it runs next, and the session goes idle once
// nothing is left.

func (s *sendNowRig) cancel(t *testing.T, by, want string) (turnCancel, error) {
	t.Helper()
	return s.run.cancelTurn(context.Background(), by, want)
}

// The turn running is cut and stored as cancelled, nothing is requeued, the
// session goes idle and the same harness takes the next message.
func TestCancelTurnWhileRunning(t *testing.T) {
	t.Parallel()
	s := newSendNowRig(t, true, "first")
	turn := s.turnOf(t, 1)
	c, err := s.cancel(t, "u-cancel", "")
	if err != nil {
		t.Fatalf("cancelTurn = %v", err)
	}
	if c.turnID != turn || c.by != "u-cancel" || c.at.IsZero() {
		t.Errorf("cancel = %+v, want turn %q by u-cancel with a time", c, turn)
	}
	if got := s.h.interruptList(); len(got) != 1 || got[0] != turn {
		t.Fatalf("interrupts = %v, want exactly turn %q", got, turn)
	}
	// Cancel turn stops the turn's sub-agents: it is the plain InterruptTurn,
	// not the detaching one a send now uses (IMM-3096).
	if wasInterruptedDetaching(s.sess) {
		t.Error("Cancel turn sent an interrupt that detaches children")
	}
	rigIdle(t, s)
	one := s.msg(t, 1)
	if one.Success == nil || *one.Success || one.Failure != failureCancelled || one.Queued {
		t.Errorf("message 1 = %+v, want failed cancelled", one)
	}
	s.run.mu.Lock()
	n, cutting := len(s.run.prompts), s.run.interrupting
	s.run.mu.Unlock()
	if n != 1 || cutting != "" {
		t.Errorf("prompts = %d, interrupting = %q; want 1 and the hold lifted", n, cutting)
	}
	two := s.send(t, "next")
	waitUntil(t, "the next message runs", func() bool { return s.turnOf(t, two) != "" })
	s.h.complete(s.sess)
	waitUntil(t, "it succeeds", func() bool {
		m := s.msg(t, two)
		return m.Success != nil && *m.Success
	})
}

// rigIdle waits for the stored idle write after the cut.
func rigIdle(t *testing.T, s *sendNowRig) {
	t.Helper()
	waitUntil(t, "the session goes idle", func() bool {
		s.run.flush()
		st := s.store.statusList()
		return len(st) > 0 && st[len(st)-1] == SessionIdle
	})
}

// While the agent thinks or runs a tool the turn is just as open: the cut is
// the same.
func TestCancelTurnMidThoughtOrTool(t *testing.T) {
	t.Parallel()
	for name, ev := range map[string]any{
		"thinking":  &harnessv1.Thought{Text: "hmm"},
		"tool call": &harnessv1.ToolStarted{ToolCallId: "tool-1", Name: "Bash"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSendNowRig(t, true, "first")
			s.sess.send(agentEvent("main", 500, ev))
			if _, err := s.cancel(t, "u1", ""); err != nil {
				t.Fatal(err)
			}
			rigIdle(t, s)
			if m := s.msg(t, 1); m.Failure != failureCancelled {
				t.Errorf("message 1 = %+v, want cancelled", m)
			}
		})
	}
}

// What is queued behind the cut turn is kept and runs next in the order it
// was sent: a message the harness holds, then one the server held for its
// attachment. A message the agent had folded into the cut turn is cancelled
// with it. No idle is written until the queue has run.
func TestCancelTurnKeepsTheQueue(t *testing.T) {
	t.Parallel()
	s := newSendNowRig(t, true, "first")
	folded := s.send(t, "folded")
	s.h.fold(s.sess)
	waitUntil(t, "the fold is taken in", func() bool { return !s.msg(t, folded).Queued })
	held := s.send(t, "held by the harness")
	server := s.send(t, "held by the server", attachment())
	if got := s.sent(); got != s.ids(1, folded, held) {
		t.Fatalf("harness has %v before the cancel", got)
	}
	if _, err := s.cancel(t, "u1", ""); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{1, folded} {
		waitUntil(t, "the cut lands", func() bool { return s.msg(t, n).CompletedAt != nil })
		if m := s.msg(t, n); m.Failure != failureCancelled {
			t.Errorf("message %d = %+v, want cancelled", n, m)
		}
	}
	waitUntil(t, "the harness's message runs next", func() bool { return s.turnOf(t, held) != "" })
	if m := s.msg(t, held); m.Failure != "" || m.CompletedAt != nil {
		t.Errorf("held message = %+v, want running, not cancelled", m)
	}
	if st := strings.Join(s.store.statusList(), ","); strings.Contains(st, SessionIdle) {
		t.Errorf("statuses = %v, want no idle while the queue runs", st)
	}
	s.h.complete(s.sess)
	waitUntil(t, "the server's message goes after it", func() bool { return s.sent() == s.ids(1, folded, held, server) })
	waitUntil(t, "its turn starts", func() bool { return s.turnOf(t, server) != "" })
	s.h.complete(s.sess)
	waitUntil(t, "it succeeds", func() bool {
		m := s.msg(t, server)
		return m.Success != nil && *m.Success
	})
}

// Refusals send nothing and arm nothing.
func TestCancelTurnRefusals(t *testing.T) {
	t.Parallel()
	quiet := func(t *testing.T, s *sendNowRig) {
		t.Helper()
		if got := s.h.interruptList(); len(got) != 0 {
			t.Errorf("a refused cancel reached the harness: %v", got)
		}
		s.run.mu.Lock()
		defer s.run.mu.Unlock()
		if s.run.interrupting != "" || s.run.cancelled.turnID != "" {
			t.Errorf("a refused cancel armed the run: interrupting=%q cancelled=%+v", s.run.interrupting, s.run.cancelled)
		}
	}
	t.Run("no turn running", func(t *testing.T) {
		s := newSendNowRig(t, true, "first")
		s.h.complete(s.sess)
		rigIdle(t, s)
		if _, err := s.cancel(t, "u1", ""); !errors.Is(err, errNoTurnRunning) {
			t.Fatalf("cancelTurn = %v, want errNoTurnRunning", err)
		}
		quiet(t, s)
	})
	t.Run("the harness cannot interrupt", func(t *testing.T) {
		s := newSendNowRig(t, false, "first")
		if _, err := s.cancel(t, "u1", ""); !errors.Is(err, errInterruptUnsupported) {
			t.Fatalf("cancelTurn = %v, want errInterruptUnsupported", err)
		}
		quiet(t, s)
	})
	t.Run("another turn than the one named", func(t *testing.T) {
		s := newSendNowRig(t, true, "first")
		if _, err := s.cancel(t, "u1", "uuid-other"); !errors.Is(err, errNoTurnRunning) {
			t.Fatalf("cancelTurn = %v, want errNoTurnRunning", err)
		}
		quiet(t, s)
	})
	t.Run("the conversation is ending", func(t *testing.T) {
		s := newSendNowRig(t, true, "first")
		s.run.mu.Lock()
		s.run.closing = true
		s.run.mu.Unlock()
		if _, err := s.cancel(t, "u1", ""); !errors.Is(err, errSessionEnded) {
			t.Fatalf("cancelTurn = %v, want errSessionEnded", err)
		}
		quiet(t, s)
	})
	t.Run("a send now is cutting the turn", func(t *testing.T) {
		s := newSendNowRig(t, true, "first")
		s.run.mu.Lock()
		s.run.interrupting = s.run.prompts[0].turnID
		s.run.mu.Unlock()
		if _, err := s.cancel(t, "u1", ""); !errors.Is(err, errSendNowBusy) {
			t.Fatalf("cancelTurn = %v, want errSendNowBusy", err)
		}
		if got := s.h.interruptList(); len(got) != 0 {
			t.Errorf("interrupts = %v, want none", got)
		}
	})
}

// A message is with the harness but its turn has not started: nothing to
// cut yet.
func TestCancelTurnBeforeTheTurnStarts(t *testing.T) {
	t.Parallel()
	run := &sessionRun{
		interruptCapable: true, session: &fakeLabSession{},
		prompts: []labPrompt{{n: 1, id: "p-1", sent: true, queued: true}},
	}
	if _, err := run.cancelTurn(context.Background(), "u1", ""); !errors.Is(err, errSendNowStarting) {
		t.Fatalf("cancelTurn = %v, want errSendNowStarting", err)
	}
	if _, err := run.cancelTurn(context.Background(), "u1", "t-1"); !errors.Is(err, errNoTurnRunning) {
		t.Fatalf("cancelTurn naming a turn = %v, want errNoTurnRunning: the named turn is not running", err)
	}
	if run.interrupting != "" {
		t.Errorf("interrupting = %q, want unarmed", run.interrupting)
	}
}

// A message folded into the turn has no turn id of its own until the turn
// completes, and may be listed before the turn's own message (process next
// sent it first): the running turn is the one with an id.
func TestCancelTurnFindsTheTurnPastAFoldedMessage(t *testing.T) {
	t.Parallel()
	now := time.Now()
	run := &sessionRun{
		interruptCapable: true, session: &fakeLabSession{},
		prompts: []labPrompt{
			{n: 1, id: "p-1", sent: true, consumedAt: now},
			{n: 2, id: "p-2", sent: true, consumedAt: now, turnID: "t-2"},
		},
	}
	run.mu.Lock()
	got := run.runningTurnLocked()
	run.mu.Unlock()
	if got != "t-2" {
		t.Fatalf("runningTurnLocked = %q, want t-2", got)
	}
}

// A second cancel while the first is cutting the turn answers the first's
// record and sends nothing more; once the turn is over, a repeat naming it
// is refused and does not cut the turn that runs next.
func TestCancelTurnTwice(t *testing.T) {
	t.Parallel()
	s := newSendNowRig(t, true, "first")
	s.h.mu.Lock()
	s.h.ignoreInterrupt = true
	s.h.mu.Unlock()
	turn := s.turnOf(t, 1)
	first, err := s.cancel(t, "u1", turn)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.cancel(t, "u2", turn)
	if err != nil || second != first {
		t.Fatalf("second cancel = %+v, %v; want the first's %+v", second, err, first)
	}
	if _, err := s.cancel(t, "u2", "uuid-other"); !errors.Is(err, errNoTurnRunning) {
		t.Fatalf("a repeat naming another turn = %v, want errNoTurnRunning", err)
	}
	if got := s.h.interruptList(); len(got) != 1 {
		t.Fatalf("interrupts = %v, want one", got)
	}
	next := s.send(t, "next")
	s.h.mu.Lock()
	s.h.ignoreInterrupt = false
	s.h.mu.Unlock()
	s.h.interrupt(s.sess, turn)
	waitUntil(t, "the next message runs", func() bool { return s.turnOf(t, next) != "" })
	if _, err := s.cancel(t, "u1", turn); !errors.Is(err, errNoTurnRunning) {
		t.Fatalf("a late repeat = %v, want errNoTurnRunning", err)
	}
	if m := s.msg(t, next); m.CompletedAt != nil {
		t.Errorf("the next turn was cut by a late repeat: %+v", m)
	}
}

// The turn ends by itself before the harness hears: it is stored as it
// came (success), not as cancelled, and the hold lifts.
func TestCancelTurnRacingTheNaturalEnd(t *testing.T) {
	t.Parallel()
	s := newSendNowRig(t, true, "first")
	s.h.mu.Lock()
	s.h.ignoreInterrupt = true
	s.h.mu.Unlock()
	if _, err := s.cancel(t, "u1", ""); err != nil {
		t.Fatal(err)
	}
	s.h.complete(s.sess)
	rigIdle(t, s)
	if m := s.msg(t, 1); m.Success == nil || !*m.Success || m.Failure != "" {
		t.Errorf("message 1 = %+v, want success", m)
	}
	s.run.mu.Lock()
	defer s.run.mu.Unlock()
	if s.run.interrupting != "" {
		t.Error("the hold outlived the turn")
	}
}

// The send errors after the frame may have reached the harness: the hold and
// the record stay, and the cut still lands as cancelled.
func TestCancelTurnWhenTheSendErrors(t *testing.T) {
	t.Parallel()
	s := newSendNowRig(t, true, "first")
	interruptErrors.Store(s.sess, errors.New("write: broken pipe"))
	t.Cleanup(func() { interruptErrors.Delete(s.sess) })
	s.h.mu.Lock()
	s.h.ignoreInterrupt = true
	s.h.mu.Unlock()
	if _, err := s.cancel(t, "u1", ""); err == nil {
		t.Fatal("cancelTurn = nil, want the send's error")
	}
	s.h.mu.Lock()
	s.h.ignoreInterrupt = false
	s.h.mu.Unlock()
	s.h.interrupt(s.sess, s.turnOf(t, 1))
	rigIdle(t, s)
	if m := s.msg(t, 1); m.Failure != failureCancelled {
		t.Errorf("message 1 = %+v, want cancelled", m)
	}
}

// settleCancelled rewrites only the cancelled turn's TURN_INTERRUPTED
// completions, and drops a cancellation a harness sent.
func TestSettleCancelled(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	c := turnCancel{turnID: "t1", by: "u1", at: at}
	cut := &harnessv1.TurnCompleted{TurnId: "t1", PromptId: "p", Failure: harnessv1.TurnFailure_TURN_FAILURE_TURN_INTERRUPTED, Error: "interrupted"}
	got := settleCancelled(cut, c)
	if got == cut || got.GetFailure() != harnessv1.TurnFailure_TURN_FAILURE_CANCELLED ||
		got.GetCancellation().GetBy() != "u1" || !got.GetCancellation().GetAt().AsTime().Equal(at) {
		t.Errorf("cut turn = %v, want a cancelled copy by u1 at %v", got, at)
	}
	if cut.GetFailure() != harnessv1.TurnFailure_TURN_FAILURE_TURN_INTERRUPTED || cut.GetCancellation() != nil {
		t.Errorf("the input was changed: %v", cut)
	}
	for name, tc := range map[string]*harnessv1.TurnCompleted{
		"another turn":     {TurnId: "t2", Failure: harnessv1.TurnFailure_TURN_FAILURE_TURN_INTERRUPTED},
		"success":          {TurnId: "t1", Success: true},
		"success, failure": {TurnId: "t1", Success: true, Failure: harnessv1.TurnFailure_TURN_FAILURE_TURN_INTERRUPTED},
		"another failure":  {TurnId: "t1", Failure: harnessv1.TurnFailure_TURN_FAILURE_STOPPED},
	} {
		if got := settleCancelled(tc, c); got != tc {
			t.Errorf("%s = %v, want it as it came", name, got)
		}
	}
	if got := settleCancelled(cut, turnCancel{}); got != cut {
		t.Errorf("with no cancel = %v, want it as it came", got)
	}
	noID := &harnessv1.TurnCompleted{PromptId: "p", Failure: harnessv1.TurnFailure_TURN_FAILURE_TURN_INTERRUPTED}
	if got := settleCancelled(noID, turnCancel{}); got != noID {
		t.Errorf("a completion with no turn id and no cancel = %v, want it as it came", got)
	}
	forged := &harnessv1.TurnCompleted{TurnId: "t9", Success: true, Cancellation: &harnessv1.TurnCancellation{By: "harness", At: timestamppb.New(at)}}
	if got := settleCancelled(forged, c); got.GetCancellation() != nil || !got.GetSuccess() {
		t.Errorf("a harness's cancellation = %v, want dropped", got)
	}
}

// The route: 202 with who cancelled, the stored turn_completed event says
// cancelled with who and when, the message reads cancelled, the
// session idle, and it takes the next message. With no turn running
// 409; a harness without the capability 501.
func TestCancelTurnRoute(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	h := newSerialHarness(func(id string) bool { return strings.HasSuffix(id, "-1") })
	h.install(rig.launcher)
	rig.launcher.mu.Lock()
	rig.launcher.caps = &harnessv1.Capabilities{PromptConsumed: true, InterruptTurn: true}
	rig.launcher.mu.Unlock()
	c := rig.create(t, "a long task")
	waitUntil(t, "the turn runs", func() bool {
		out := rig.get(t, c.ID)
		return len(out.Body.Messages) == 1 && out.Body.Messages[0].TurnID != "" && !out.Body.Messages[0].Queued
	})
	rec := rig.do(t, http.MethodPost, convPath(ConversationCancelTurnPath, rig.project, c.ID), "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("cancel-turn = %d: %s", rec.Code, rec.Body)
	}
	var body struct {
		TurnID      string    `json:"turn_id"`
		CancelledBy string    `json:"cancelled_by"`
		CancelledAt time.Time `json:"cancelled_at"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.CancelledBy != testSub || body.TurnID == "" || body.CancelledAt.IsZero() {
		t.Errorf("body = %+v, want the turn, by %s, with a time", body, testSub)
	}
	out := rig.waitTurns(t, c.ID, 1)
	if m := out.Body.Messages[0]; m.Failure != failureCancelled || m.Success == nil || *m.Success {
		t.Errorf("message = %+v, want failed cancelled", m)
	}
	type storedCompletion struct {
		Failure      string `json:"failure"`
		Cancellation struct {
			By string `json:"by"`
			At string `json:"at"`
		} `json:"cancellation"`
	}
	var tc *storedCompletion
	waitUntil(t, "the turn_completed event is stored", func() bool {
		ev := rig.do(t, http.MethodGet, convPath(ConversationEventsPath, rig.project, c.ID)+"?after_seq=0", "")
		var page struct {
			Events []struct {
				Kind  string `json:"kind"`
				Event struct {
					AgentEvent struct {
						TurnCompleted *storedCompletion `json:"turn_completed"`
					} `json:"agent_event"`
				} `json:"event"`
			} `json:"events"`
		}
		if err := json.Unmarshal(ev.Body.Bytes(), &page); err != nil {
			t.Fatalf("events: %v: %s", err, ev.Body)
		}
		for _, e := range page.Events {
			if e.Kind == "turn_completed" && e.Event.AgentEvent.TurnCompleted != nil {
				tc = e.Event.AgentEvent.TurnCompleted
				return true
			}
		}
		return false
	})
	if tc.Failure != "TURN_FAILURE_CANCELLED" || tc.Cancellation.By != testSub || tc.Cancellation.At == "" {
		t.Errorf("stored turn_completed = %+v, want cancelled by %s with a time", tc, testSub)
	}
	if rec := rig.do(t, http.MethodPost, convPath(ConversationCancelTurnPath, rig.project, c.ID), ""); rec.Code != http.StatusConflict {
		t.Errorf("cancel-turn while idle = %d, want 409: %s", rec.Code, rec.Body)
	}
	if rec := rig.send(t, c.ID, "do this instead"); rec.Code != http.StatusAccepted {
		t.Fatalf("send = %d: %s", rec.Code, rec.Body)
	}
	if out := rig.waitTurns(t, c.ID, 2); out.Body.Messages[1].Success == nil || !*out.Body.Messages[1].Success {
		t.Errorf("second message = %+v, want success", out.Body.Messages[1])
	}
}

func TestCancelTurnRouteWithoutTheCapability(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	rig.launcher.caps = &harnessv1.Capabilities{PromptConsumed: true}
	c := rig.create(t, "a long task")
	run := (*sessionRun)(nil)
	waitUntil(t, "the turn runs", func() bool {
		run = rig.api.runner.activeSession(c.ID)
		return run != nil && run.turnOpen()
	})
	sess := rig.launcher.all()[0]
	run.mu.Lock()
	id := run.prompts[0].id
	run.mu.Unlock()
	sess.send(agentEvent("main", 999, &harnessv1.PromptConsumed{PromptId: id}))
	waitUntil(t, "the agent took it in", func() bool {
		run.mu.Lock()
		defer run.mu.Unlock()
		return run.runningTurnLocked() != ""
	})
	if rec := rig.do(t, http.MethodPost, convPath(ConversationCancelTurnPath, rig.project, c.ID), ""); rec.Code != http.StatusNotImplemented {
		t.Errorf("cancel-turn = %d, want 501: %s", rec.Code, rec.Body)
	}
}

// A caller who passed the route's guard only as CreateOwn (AgentMessages:
// CreateOwn) may cancel a turn only in a session it created: another's
// answers 404, as Stop does, and nothing reaches the harness. The same
// caller on its own session cancels it (the control).
func TestCancelTurnOwnOnly(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	h := newSerialHarness(func(string) bool { return true })
	h.install(rig.launcher)
	rig.launcher.mu.Lock()
	rig.launcher.caps = &harnessv1.Capabilities{PromptConsumed: true, InterruptTurn: true}
	rig.launcher.mu.Unlock()
	c := rig.create(t, "someone else's task")
	waitUntil(t, "the turn runs", func() bool {
		r := rig.api.runner.activeSession(c.ID)
		if r == nil {
			return false
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.runningTurnLocked() != ""
	})
	me := &Token{Name: "me"}
	ctx := noteRequestToken(noteOwnOnly(context.Background()), me)
	in := &CancelTurnInput{ProjectID: rig.project, SessionID: c.ID}
	if _, err := rig.api.CancelTurn(ctx, in); errStatus(err) != http.StatusNotFound {
		t.Fatalf("CreateOwn cancel of another's session = %v, want 404", err)
	}
	if got := h.interruptList(); len(got) != 0 {
		t.Fatalf("a refused cancel reached the harness: %v", got)
	}
	id, err := parseUUID(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	rig.db.mu.Lock()
	row := rig.db.convs[id]
	row.CreatedBy = me.Actor()
	rig.db.convs[id] = row
	rig.db.mu.Unlock()
	out, err := rig.api.CancelTurn(ctx, in)
	if err != nil || out.Body.CancelledBy != me.Actor() {
		t.Fatalf("CreateOwn cancel of its own session = %+v, %v; want cancelled by %s", out, err, me.Actor())
	}
}
