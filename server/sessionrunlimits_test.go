package server

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/harness/state"
)

// IMM-2201: a session has no max run. A turn runs while its harness is
// alive; a harness whose live view reads lost for the runner's lostTimeout
// is stopped, failing an open turn; and a provider's optional run cap stops
// a turn that runs past it.

// goSilent makes s's live view read lost since since, as the hub's does
// once nothing has arrived for its liveness timeout.
func (s *fakeLabSession) goSilent(since time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.view.Lost, s.view.LostSince = true, since
}

// fastLiveness gives rig's runner a short lost timeout, read every 10ms.
func (rig *convRig) fastLiveness(lostTimeout time.Duration) {
	rig.runner.lostTimeout, rig.runner.lostCheck = lostTimeout, 10*time.Millisecond
}

// stillRunning fails t unless r is in flight and running.
func stillRunning(t *testing.T, r *sessionRun, when string) {
	t.Helper()
	if finished(r) {
		t.Fatalf("%s: the session ended", when)
	}
	if status, _ := r.live(); status != SessionRunning {
		t.Fatalf("%s: status = %s, want running", when, status)
	}
}

func heartbeat() *harnessv1.FromHarness {
	return &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_Heartbeat{Heartbeat: &harnessv1.Heartbeat{}}}
}

// TestSessionLongTurnWhileAliveDoesNotFail: a turn whose harness keeps
// beating runs on, many liveness checks and lost timeouts past its start,
// and nothing stops it.
func TestSessionLongTurnWhileAliveDoesNotFail(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	rig.fastLiveness(50 * time.Millisecond)
	r := rig.start(t, "hi")
	rig.waitTurnStarted(t)
	s := rig.launcher.all()[0]
	for end := time.Now().Add(500 * time.Millisecond); time.Now().Before(end); {
		s.send(heartbeat())
		time.Sleep(20 * time.Millisecond)
	}
	stillRunning(t, r, "after 10 lost timeouts with heartbeats")
	if n := s.stopCount(); n != 0 {
		t.Errorf("stops = %d, want 0", n)
	}
	if !r.requestStop() {
		t.Fatal("stop refused")
	}
	waitDone(t, r)
}

// TestSessionBrieflySilentIsNotLost: a view that reads lost for less
// than lostTimeout is left alone; the harness may only be slow.
func TestSessionBrieflySilentIsNotLost(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	rig.fastLiveness(time.Minute)
	r := rig.start(t, "hi")
	rig.waitTurnStarted(t)
	s := rig.launcher.all()[0]
	s.goSilent(time.Now())
	time.Sleep(200 * time.Millisecond)
	stillRunning(t, r, "lost for 200ms of a 1m lost timeout")
	if n := s.stopCount(); n != 0 {
		t.Errorf("stops = %d, want 0", n)
	}
	if !r.requestStop() {
		t.Fatal("stop refused")
	}
	waitDone(t, r)
}

// TestSessionLostHarnessFailsItsTurn: a harness that goes silent
// mid-turn, its stream still open, is stopped once it has read lost for
// lostTimeout. The turn cannot complete, so the session fails, saying
// why, and a message the agent never took in is not sent (an error ended
// it; IMM-2209).
func TestSessionLostHarnessFailsItsTurn(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	rig.fastLiveness(50 * time.Millisecond)
	h := newSerialHarness(func(string) bool { return true })
	h.install(rig.launcher)
	r := rig.start(t, "hi")
	rig.waitTurnStarted(t)
	if _, err := r.sendPrompt(context.Background(), "later", "u1", nil); err != nil {
		t.Fatal(err)
	}
	s := rig.launcher.all()[0]
	s.goSilent(time.Now().Add(-time.Second))
	waitDone(t, r)
	rig.assertStatuses(t, SessionRunning, SessionFailed)
	sum := rig.store.lastSummary(t)
	if sum.EndReason != SessionEndLost {
		t.Errorf("end reason = %q, want %q", sum.EndReason, SessionEndLost)
	}
	errs := strings.Join(sum.Errors, "|")
	if !strings.Contains(errs, "the harness stopped responding (nothing arrived for 50ms) and was stopped") {
		t.Errorf("errors = %v, want the lost harness named", sum.Errors)
	}
	if !strings.Contains(errs, "1 queued message(s) were not sent") {
		t.Errorf("errors = %v, want the unsent message noted", sum.Errors)
	}
	if n := s.stopCount(); n != 1 {
		t.Errorf("stops = %d, want 1", n)
	}
	if m := liveMessage(t, r, 1); m.Success == nil || *m.Success {
		t.Errorf("message 1 = %+v, want failed", m)
	}
}

// TestSessionLostBetweenTurnsEndsIdle: a harness that goes silent with
// no turn open is stopped the same way, but nothing was lost, so the
// session ends idle and can be resumed.
func TestSessionLostBetweenTurnsEndsIdle(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{})
	rig.fastLiveness(50 * time.Millisecond)
	r := rig.start(t, "hi")
	rig.waitCompleted(t, 1)
	rig.launcher.all()[0].goSilent(time.Now().Add(-time.Second))
	waitDone(t, r)
	rig.assertStatuses(t, SessionRunning, SessionIdle, SessionIdle)
	sum := rig.store.lastSummary(t)
	if sum.EndReason != SessionEndLost || sum.ErrorCount != 1 || !strings.Contains(sum.Errors[0], "stopped responding") {
		t.Errorf("end reason %q, errors %v; want %q and the lost harness noted", sum.EndReason, sum.Errors, SessionEndLost)
	}
}

// capRig is a session rig whose run cap seconds are unit long, over a
// serial harness that holds every turn open.
func capRig(t *testing.T, unit time.Duration) (*convRig, *serialHarness) {
	t.Helper()
	rig := newConvRig(t, &sessionPlan{})
	rig.runner.runCapUnit = unit
	h := newSerialHarness(func(string) bool { return true })
	h.install(rig.launcher)
	return rig, h
}

func capProvider(t *testing.T, capUnits *int32) sqlc.Provider {
	t.Helper()
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	return sqlc.Provider{ID: id, Name: "p", RunCapSeconds: capUnits}
}

// TestSessionRunCapStopsATurn: a turn still running at its provider's
// run cap is stopped. The session fails with end_reason run_cap and
// the cap named, and a message the agent never took in is not sent, and
// says so.
func TestSessionRunCapStopsATurn(t *testing.T) {
	t.Parallel()
	three := int32(3)
	rig, _ := capRig(t, 20*time.Millisecond)
	r := rig.startProvider(t, "hi", capProvider(t, &three))
	rig.waitTurnStarted(t)
	if _, err := r.sendPrompt(context.Background(), "later", "u1", nil); err != nil {
		t.Fatal(err)
	}
	waitDone(t, r)
	rig.assertStatuses(t, SessionRunning, SessionFailed)
	sum := rig.store.lastSummary(t)
	if sum.EndReason != SessionEndRunCap {
		t.Errorf("end reason = %q, want %q", sum.EndReason, SessionEndRunCap)
	}
	errs := strings.Join(sum.Errors, "|")
	if strings.Count(errs, "the provider's run cap of 60ms was reached") != 1 {
		t.Errorf("errors = %v, want the run cap named once", sum.Errors)
	}
	if !strings.Contains(errs, "1 queued message(s) were not sent") {
		t.Errorf("errors = %v, want the unsent message noted", sum.Errors)
	}
	rig.store.mu.Lock()
	defer rig.store.mu.Unlock()
	if len(rig.store.unqueues) != 1 {
		t.Errorf("unqueues = %d, want 1", len(rig.store.unqueues))
	}
}

// TestSessionNoRunCapByDefault: with no run cap on the provider, the
// default, a turn runs on.
func TestSessionNoRunCapByDefault(t *testing.T) {
	t.Parallel()
	rig, _ := capRig(t, time.Millisecond)
	r := rig.startProvider(t, "hi", capProvider(t, nil))
	rig.waitTurnStarted(t)
	time.Sleep(300 * time.Millisecond)
	stillRunning(t, r, "300ms into a turn with no cap")
	if !r.requestStop() {
		t.Fatal("stop refused")
	}
	waitDone(t, r)
	if s := rig.store.lastSummary(t); s.EndReason == SessionEndRunCap {
		t.Error("end reason run_cap with no cap set")
	}
}

// TestSessionRunCapIsPerTurn: the cap counts one turn from its
// TurnStarted to its TurnCompleted. Two turns that together run past it do
// not reach it, the session sitting idle past it does not either, and
// an event that is not a new turn of a message (a repeated TurnStarted, a
// sub-agent's turn, a TurnStarted with no turn id) does not restart it.
func TestSessionRunCapIsPerTurn(t *testing.T) {
	t.Parallel()
	four := int32(4)
	t.Run("two short turns", func(t *testing.T) {
		rig, h := capRig(t, 100*time.Millisecond)
		r := rig.startProvider(t, "hi", capProvider(t, &four))
		rig.waitTurnStarted(t)
		s := rig.launcher.all()[0]
		time.Sleep(250 * time.Millisecond)
		h.complete(s)
		rig.waitCompleted(t, 1)
		if _, err := r.sendPrompt(context.Background(), "next", "u1", nil); err != nil {
			t.Fatal(err)
		}
		time.Sleep(250 * time.Millisecond)
		h.complete(s)
		rig.waitCompleted(t, 2)
		// Idle past the cap of the turn that just ended.
		time.Sleep(500 * time.Millisecond)
		if finished(r) {
			t.Fatal("the session ended")
		}
		if status, _ := r.live(); status != SessionIdle {
			t.Fatalf("status = %s, want idle", status)
		}
		if !r.requestStop() {
			t.Fatal("stop refused")
		}
		waitDone(t, r)
	})
	t.Run("not a new turn", func(t *testing.T) {
		rig, h := capRig(t, 100*time.Millisecond)
		r := rig.startProvider(t, "hi", capProvider(t, &four))
		rig.waitTurnStarted(t)
		s := rig.launcher.all()[0]
		// 300ms into the 400ms cap: none of these may move it to 700ms.
		time.Sleep(300 * time.Millisecond)
		h.mu.Lock()
		host, turnID := h.state(s).host, h.state(s).turnID
		s.send(
			agentEvent("main", h.next(), &harnessv1.TurnStarted{TurnId: turnID, PromptId: host}),
			agentEvent("sub", h.next(), &harnessv1.TurnStarted{TurnId: "sub-turn"}),
			agentEvent("main", h.next(), &harnessv1.TurnStarted{PromptId: host}),
		)
		h.mu.Unlock()
		// Completed at 600ms if the cap has not stopped it by then.
		time.Sleep(300 * time.Millisecond)
		if !finished(r) {
			h.complete(s)
			r.requestStop()
		}
		waitDone(t, r)
		if s := rig.store.lastSummary(t); s.EndReason != SessionEndRunCap {
			t.Errorf("end reason = %q, want %q: the cap should have fired at 400ms", s.EndReason, SessionEndRunCap)
		}
	})
}

// TestSessionLostThroughARealTree: the lost check reads the hub's own
// state machine. A tree that heard Hello and nothing since reads lost after
// its liveness timeout, and the run stops the harness once it has read lost
// for lostTimeout, failing the open turn.
func TestSessionLostThroughARealTree(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	rig.fastLiveness(50 * time.Millisecond)
	r := rig.start(t, "hi")
	rig.waitTurnStarted(t)
	s := rig.launcher.all()[0]
	tree := state.New(state.Options{LivenessTimeout: 20 * time.Millisecond})
	tree.Hello(&harnessv1.Hello{HarnessId: "h"}, time.Now())
	var mu sync.Mutex
	s.mu.Lock()
	s.viewFn = func() state.View { mu.Lock(); defer mu.Unlock(); return tree.View(time.Now()) }
	s.mu.Unlock()
	waitDone(t, r)
	rig.assertStatuses(t, SessionRunning, SessionFailed)
	if sum := rig.store.lastSummary(t); sum.EndReason != SessionEndLost {
		t.Errorf("end reason = %q, want %q", sum.EndReason, SessionEndLost)
	}
}

// TestSessionLostStopsOnce: the lost check acts once. A harness that
// takes a while to stop (as a hub Stop waits for its stream to drain) does
// not get a second stop or a second error from the ticks meanwhile.
func TestSessionLostStopsOnce(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	rig.fastLiveness(20 * time.Millisecond)
	hold := make(chan struct{})
	rig.launcher.holdStop = hold
	r := rig.start(t, "hi")
	rig.waitTurnStarted(t)
	s := rig.launcher.all()[0]
	s.goSilent(time.Now().Add(-time.Second))
	waitUntil(t, "stopped", func() bool { return s.stopCount() == 1 })
	// Twenty lost checks while the stop is held.
	time.Sleep(200 * time.Millisecond)
	close(hold)
	waitDone(t, r)
	if n := s.stopCount(); n != 1 {
		t.Errorf("stops = %d, want 1", n)
	}
	n := 0
	for _, e := range rig.store.lastSummary(t).Errors {
		if strings.Contains(e, "stopped responding") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("lost errors = %d, want 1", n)
	}
}

// TestSessionRunCapKeepsTheHostTurn (review of #138): a follow-up the
// harness fails at once mid-turn (mapper.failPrompt: a TurnStarted and a
// TurnCompleted under a turn id of its own) leaves the host turn's clock
// alone: the host turn still reaches the cap.
func TestSessionRunCapKeepsTheHostTurn(t *testing.T) {
	t.Parallel()
	four := int32(4)
	rig, h := capRig(t, 100*time.Millisecond)
	r := rig.startProvider(t, "hi", capProvider(t, &four))
	rig.waitTurnStarted(t)
	s := rig.launcher.all()[0]
	p, err := r.sendPrompt(context.Background(), "bad schema follow-up", "u1", nil)
	if err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	// The fake holds the follow-up as waiting; the real harness fails it.
	h.state(s).waiting = nil
	s.send(
		agentEvent("main", h.next(), &harnessv1.TurnStarted{TurnId: "fail-1", PromptId: p.PromptID}),
		agentEvent("main", h.next(), &harnessv1.TurnCompleted{TurnId: "fail-1", PromptId: p.PromptID, Success: false, Error: "schema"}),
	)
	h.mu.Unlock()
	// The host turn's cap is 400ms. A bounded poll, not a fixed sleep: a
	// starved node can be late, and only a cap that never fires is the defect.
	ended := pollFor(loadFactor*5*time.Second, func() bool { return finished(r) })
	if !ended {
		h.complete(s)
		r.requestStop()
	}
	waitDone(t, r)
	if sum := rig.store.lastSummary(t); sum.EndReason != SessionEndRunCap {
		t.Errorf("end reason = %q (finished by itself: %v), want run_cap: the host turn ran past a 400ms cap", sum.EndReason, ended)
	}
}

// TestSessionRunCapCoversAMessageWithNoTurn: a message sent to the
// harness that no turn takes up (a structured message waiting for the
// running query to go quiet, which can wait with no bound) is timed from
// when it was sent, so the cap still bounds it.
func TestSessionRunCapCoversAMessageWithNoTurn(t *testing.T) {
	t.Parallel()
	three := int32(3)
	rig := newConvRig(t, &sessionPlan{})
	rig.runner.runCapUnit = 20 * time.Millisecond
	rig.launcher.onPrompt = func(*fakeLabSession, string) {} // never starts a turn
	r := rig.startProvider(t, "hi", capProvider(t, &three))
	waitUntil(t, "sent", func() bool { return len(rig.launcher.all()) == 1 && len(rig.launcher.all()[0].promptList()) == 1 })
	waitDone(t, r)
	rig.assertStatuses(t, SessionRunning, SessionFailed)
	sum := rig.store.lastSummary(t)
	if sum.EndReason != SessionEndRunCap || !strings.Contains(strings.Join(sum.Errors, "|"), "the provider's run cap of 60ms was reached") {
		t.Errorf("end reason %q, errors %v; want run_cap named", sum.EndReason, sum.Errors)
	}
}

// TestSessionRunCapIsNotTheQueueWait: messages queued behind running
// turns are not timed while those turns run: each turn gets its own cap,
// though the last message waited longer than the cap from when it was sent.
func TestSessionRunCapIsNotTheQueueWait(t *testing.T) {
	t.Parallel()
	four := int32(4)
	rig, h := capRig(t, 100*time.Millisecond)
	r := rig.startProvider(t, "hi", capProvider(t, &four))
	rig.waitTurnStarted(t)
	s := rig.launcher.all()[0]
	for _, text := range []string{"two", "three"} {
		if _, err := r.sendPrompt(context.Background(), text, "u1", nil); err != nil {
			t.Fatal(err)
		}
	}
	// Turn starts that are no message's turn and never complete: a
	// sub-agent's, and a message's with no turn id. Neither may be timed,
	// or turns 2 and 3 would be timed from turn 1's start.
	h.mu.Lock()
	host := h.state(s).host
	s.send(
		agentEvent("sub", h.next(), &harnessv1.TurnStarted{TurnId: "sub-turn"}),
		agentEvent("main", h.next(), &harnessv1.TurnStarted{PromptId: host}),
	)
	h.mu.Unlock()
	// Three turns of 250ms against a 400ms cap: message 3 waits 500ms.
	for n := 1; n <= 3; n++ {
		time.Sleep(250 * time.Millisecond)
		if finished(r) {
			t.Fatalf("the session ended during turn %d", n)
		}
		h.complete(s)
		rig.waitCompleted(t, n)
	}
	if status, _ := r.live(); status != SessionIdle {
		t.Fatalf("status = %s, want idle", status)
	}
	if !r.requestStop() {
		t.Fatal("stop refused")
	}
	waitDone(t, r)
}

// TestSessionUnpromptedTurnIsNotBoundedByTheRunCap: a turn the CLI
// starts on its own (no prompt id, a background task's notification) is no
// message's turn, so the run cap does not time it; with no message open
// the run goes on until it is ended between turns, the session ending
// idle.
func TestSessionUnpromptedTurnIsNotBoundedByTheRunCap(t *testing.T) {
	t.Parallel()
	two := int32(2)
	rig := newConvRig(t, &sessionPlan{})
	rig.runner.runCapUnit = 20 * time.Millisecond
	r := rig.startProvider(t, "hi", capProvider(t, &two))
	rig.waitCompleted(t, 1)
	s := rig.launcher.all()[0]
	s.send(agentEvent("main", 1000, &harnessv1.TurnStarted{TurnId: "notice-1"}))
	// Four caps' worth: the cap does not time it.
	time.Sleep(160 * time.Millisecond)
	stillIdle := !finished(r)
	endBetweenTurns(t, r)
	waitDone(t, r)
	if !stillIdle {
		t.Error("the run cap stopped an unprompted turn")
	}
	if sum := rig.store.lastSummary(t); sum.EndReason != "" {
		t.Errorf("end reason = %q, want none", sum.EndReason)
	}
}

// TestSessionRunCapLimboStartsAfresh: each stretch with a message sent
// and no turn open is timed from its own start, not from an earlier one.
// Message 1 waits 200ms for its turn, runs 100ms; message 2 then waits for
// its turn. Against a 400ms cap it must still be waiting at 550ms.
func TestSessionRunCapLimboStartsAfresh(t *testing.T) {
	t.Parallel()
	four := int32(4)
	rig := newConvRig(t, &sessionPlan{})
	rig.runner.runCapUnit = 100 * time.Millisecond
	rig.launcher.onPrompt = func(*fakeLabSession, string) {} // turns are sent by hand
	r := rig.startProvider(t, "hi", capProvider(t, &four))
	waitUntil(t, "sent", func() bool { return len(rig.launcher.all()) == 1 && len(rig.launcher.all()[0].promptList()) == 1 })
	s := rig.launcher.all()[0]
	p1 := promptID(r, 1)
	time.Sleep(200 * time.Millisecond)
	s.send(agentEvent("main", 1, &harnessv1.TurnStarted{TurnId: "t1", PromptId: p1}))
	if _, err := r.sendPrompt(context.Background(), "two", "u1", nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	s.send(agentEvent("main", 2, &harnessv1.TurnCompleted{TurnId: "t1", PromptId: p1, Success: true}))
	rig.waitCompleted(t, 1)
	time.Sleep(250 * time.Millisecond)
	if finished(r) {
		t.Fatal("the cap fired 250ms into message 2's wait: it was timed from message 1's")
	}
	if !r.requestStop() {
		t.Fatal("stop refused")
	}
	waitDone(t, r)
}

// TestSessionEndingIsNotCapped: once the session is ending (here a
// lost harness, whose stop takes a while), the run cap does not fire as
// well and add a second reason.
func TestSessionEndingIsNotCapped(t *testing.T) {
	t.Parallel()
	two := int32(2)
	rig := newConvRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	rig.runner.runCapUnit = 50 * time.Millisecond
	rig.fastLiveness(10 * time.Millisecond)
	hold := make(chan struct{})
	rig.launcher.holdStop = hold
	r := rig.startProvider(t, "hi", capProvider(t, &two))
	rig.waitTurnStarted(t)
	s := rig.launcher.all()[0]
	s.goSilent(time.Now().Add(-time.Second))
	waitUntil(t, "stopped", func() bool { return s.stopCount() == 1 })
	// Three caps' worth while the stop is held.
	time.Sleep(300 * time.Millisecond)
	close(hold)
	waitDone(t, r)
	sum := rig.store.lastSummary(t)
	if sum.EndReason != SessionEndLost || strings.Contains(strings.Join(sum.Errors, "|"), "run cap") {
		t.Errorf("end reason %q, errors %v; want lost and no run cap", sum.EndReason, sum.Errors)

	}
}

// TestSessionRunLimitTextsAreScrubbed: the errors the run limits add
// (a lost harness mid-turn and between turns, the run cap, a missing Hello)
// go through the run's scrubber like the runner's other fail texts. Each
// case makes a phrase of its own text the "credential", so a text stored
// unscrubbed keeps the phrase. (The log is not checked: the runner's own
// log lines are fixed text that holds these phrases by design.)
func TestSessionRunLimitTextsAreScrubbed(t *testing.T) {
	t.Parallel()
	three := int32(3)
	for _, c := range []struct {
		name, secret string
		plan         *sessionPlan
		tune         func(*convRig)
		act          func(*convRig, *sessionRun)
	}{
		{name: "lost mid-turn", secret: "stopped responding", plan: &sessionPlan{hang: map[int]bool{1: true}},
			tune: func(rig *convRig) { rig.fastLiveness(20 * time.Millisecond) },
			act: func(rig *convRig, r *sessionRun) {
				rig.waitTurnStarted(t)
				rig.launcher.all()[0].goSilent(time.Now().Add(-time.Second))
			}},
		{name: "lost between turns", secret: "stopped responding", plan: &sessionPlan{},
			tune: func(rig *convRig) { rig.fastLiveness(20 * time.Millisecond) },
			act: func(rig *convRig, r *sessionRun) {
				rig.waitCompleted(t, 1)
				rig.launcher.all()[0].goSilent(time.Now().Add(-time.Second))
			}},
		{name: "run cap", secret: "run cap of", plan: &sessionPlan{hang: map[int]bool{1: true}},
			tune: func(rig *convRig) { rig.runner.runCapUnit = 20 * time.Millisecond },
			act:  func(*convRig, *sessionRun) {}},
		{name: "no hello", secret: "did not say Hello", plan: &sessionPlan{},
			tune: func(rig *convRig) { rig.launcher.noHello = true; rig.runner.helloTimeout = 50 * time.Millisecond },
			act:  func(*convRig, *sessionRun) {}},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig := newConvRig(t, c.plan)
			c.tune(rig)
			r := rig.startScrubbing(t, "hi", capProvider(t, &three), c.secret)
			c.act(rig, r)
			waitDone(t, r)
			sum := rig.store.lastSummary(t)
			errs := strings.Join(sum.Errors, "|")
			if strings.Contains(errs, c.secret) || !strings.Contains(errs, labRedacted) {
				t.Errorf("errors = %v, want %q scrubbed", sum.Errors, c.secret)
			}
		})
	}
}

// IMM-2831: lost is derived when a list is read and nothing writes it, so the run's liveness check wakes the listing
// streams as the live view goes into lost and comes out of it.
func TestSessionLostTransitionWakesTheListingStreams(t *testing.T) {
	t.Parallel()
	rig := newConvRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	rig.fastLiveness(time.Minute)
	sub := rig.runner.listing.subscribe("watcher", listingScope{all: true})
	defer sub.close()
	r := rig.start(t, "hi")
	rig.waitTurnStarted(t)
	s := rig.launcher.all()[0]
	settle := func() {
		// Drain the wakes the run's own writes cause, until a quiet stretch.
		for quiet := false; !quiet; {
			select {
			case <-sub.C:
			case <-time.After(150 * time.Millisecond):
				quiet = true
			}
		}
	}
	woke := func() bool {
		select {
		case <-sub.C:
			return true
		case <-time.After(2 * time.Second):
			return false
		}
	}
	settle()
	s.goSilent(time.Now())
	if !woke() {
		t.Fatal("going lost did not wake the listing streams")
	}
	if sub.take() != listingStructure {
		t.Error("a lost transition must be a structure wake")
	}
	settle()
	s.mu.Lock()
	s.view.Lost = false
	s.mu.Unlock()
	if !woke() {
		t.Fatal("coming back from lost did not wake the listing streams")
	}
	if !r.requestStop() {
		t.Fatal("stop refused")
	}
	waitDone(t, r)
}
