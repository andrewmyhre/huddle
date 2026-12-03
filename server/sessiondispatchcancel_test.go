package server

import (
	"strings"
	"testing"
	"time"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// Dispatch cancel (IMM-2659): a harness whose dispatch_agent call was aborted
// sends DispatchCancel, and the server stops the child that request started.

func sendDispatchCancel(s *fakeLabSession, id string) {
	s.send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_DispatchCancel{DispatchCancel: &harnessv1.DispatchCancel{RequestId: id}}})
}

// markerPassed makes sure everything s sent before has been read by its run
// loop: an empty-prompt request is refused at once, and the loop reads
// events in order, so its answer proves the earlier ones were handled. It
// is the way to observe "nothing happened" without sleeping.
func markerPassed(t *testing.T, s *fakeLabSession, id string) {
	t.Helper()
	sendDispatch(s, id, "  ")
	if r := s.waitResult(t, id); !strings.Contains(r.GetError(), "prompt is empty") {
		t.Fatalf("marker result = %+v, want the empty-prompt refusal", r)
	}
}

// reservationsClear asserts the parent holds no reservation and no live child.
func (rig *dispatchRig) reservationsClear(t *testing.T, parent *sessionRun) {
	t.Helper()
	rig.runner.mu.Lock()
	byParent, byProject := rig.runner.reserved.byParent[parent.idStr], rig.runner.reserved.byProject[parent.projectID]
	pending := len(rig.runner.reserved.pending[parent.idStr])
	rig.runner.mu.Unlock()
	if byParent != 0 || byProject != 0 || pending != 0 {
		t.Errorf("reservations: byParent %d byProject %d pending %d, want all 0", byParent, byProject, pending)
	}
}

func (rig *dispatchRig) child(t *testing.T, n int) *sessionRun {
	t.Helper()
	waitUntil(t, "a child", func() bool { rig.mu.Lock(); defer rig.mu.Unlock(); return len(rig.children) > n })
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return rig.children[n]
}

// TestDispatchCancelStopsTheChild: the cancel stops the child as a stop does
// (its harness is told to stop), the request is answered with an error that
// still carries the kept worktree, the parent carries on, and the
// reservation counters are 0. A repeated cancel changes nothing.
// Kills: see the notes: no-op cancelDispatch (timeout in finishedWithin);
// dropping child.requestStop() (assertion on stopCount/userStopped after the
// bound); dropping worktreeOutcome (assertion on the path); close without
// the Once (panic on the repeat).
func TestDispatchCancelStopsTheChild(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	parent, ps := rig.parentRun(t)
	rig.hangChildren()
	sendDispatch(ps, "d1", "work")
	child := rig.child(t, 0)
	rig.hello(t, child)
	cs := rig.sessionOf(t, child)
	cs.mu.Lock()
	cs.onStop = func(s *fakeLabSession) {
		s.send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_WorktreeReport{WorktreeReport: &harnessv1.WorktreeReport{
			Path: "/workspace/.huddle/worktrees/kept", Branch: "huddle/kept", Dirty: true}}})
	}
	cs.mu.Unlock()
	ps.noResult(t, "d1")

	sendDispatchCancel(ps, "d1")
	sendDispatchCancel(ps, "d1")
	// A short bounded poll, then a plain assertion: a cancel that does not
	// stop the child fails here as an assertion within seconds, not as the
	// long wait for the run to finish (which only the 2x stop timeout would
	// end).
	deadline := time.Now().Add(loadFactor * 2 * time.Second)
	for cs.stopCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if n := cs.stopCount(); n != 1 {
		t.Fatalf("the child's harness was stopped %d times shortly after the cancel, want 1", n)
	}
	finishedWithin(t, "the cancelled child", child)
	res := ps.waitResult(t, "d1")
	if !strings.Contains(res.GetError(), "dispatch was cancelled") || res.GetText() != "" {
		t.Fatalf("result = %+v, want a cancelled error", res)
	}
	if !strings.Contains(res.GetError(), "/workspace/.huddle/worktrees/kept") {
		t.Errorf("result error %q does not report the kept worktree", res.GetError())
	}
	if cs.stopCount() != 1 {
		t.Errorf("the child's harness was stopped %d times, want 1", cs.stopCount())
	}
	child.mu.Lock()
	stopped := child.userStopped
	child.mu.Unlock()
	if !stopped {
		t.Error("the child was not stopped through requestStop")
	}
	markerPassed(t, ps, "m")
	if n := ps.resultCount(); n != 2 {
		t.Errorf("%d results, want 2 (d1 once, then the marker)", n)
	}
	rig.reservationsClear(t, parent)
	if kids := rig.runner.activeChildrenOf(parent.idStr); len(kids) != 0 {
		t.Errorf("%d children still active", len(kids))
	}
	select {
	case <-parent.finished:
		t.Fatal("the parent's run ended: a cancel must not stop it")
	default:
	}
}

// TestDispatchCancelFromAnotherRunIsIgnored: a cancel naming another run's
// request id does nothing; the owner can still cancel it afterwards.
// Kills: looking the request up across every run (instead of the sender's
// own table) stops A's child on B's cancel (assertion on stopCount).
func TestDispatchCancelFromAnotherRunIsIgnored(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	_, as := rig.parentRun(t)
	other := rig.start(t, "other root")
	rig.scriptFor(other.idStr, rig.hang())
	rig.hello(t, other)
	bs := rig.sessionOf(t, other)
	rig.hangChildren()
	sendDispatch(as, "d1", "work")
	child := rig.child(t, 0)
	rig.hello(t, child)
	cs := rig.sessionOf(t, child)

	sendDispatchCancel(bs, "d1")
	markerPassed(t, bs, "m")
	if cs.stopCount() != 0 {
		t.Fatalf("the child was stopped by another run's cancel (%d stops)", cs.stopCount())
	}
	select {
	case <-child.finished:
		t.Fatal("the child finished on another run's cancel")
	default:
	}
	as.noResult(t, "d1")

	// Control: the owner's cancel does stop it.
	sendDispatchCancel(as, "d1")
	finishedWithin(t, "the child after its owner's cancel", child)
	as.waitResult(t, "d1")
}

// TestDispatchCancelAfterTheResultDoesNothing: a request already answered is
// no longer in flight, so its cancel is dropped and nothing is sent twice.
// An id never seen is dropped the same way.
func TestDispatchCancelAfterTheResultDoesNothing(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	parent, ps := rig.parentRun(t)
	rig.setBehavior(rig.reply("all done"))
	sendDispatch(ps, "d1", "work")
	if res := ps.waitResult(t, "d1"); res.GetText() != "all done" {
		t.Fatalf("result = %+v", res)
	}
	waitUntil(t, "the request to leave the table", func() bool {
		parent.mu.Lock()
		defer parent.mu.Unlock()
		return len(parent.dispatching) == 0
	})
	sendDispatchCancel(ps, "d1")
	sendDispatchCancel(ps, "never-sent")
	markerPassed(t, ps, "m")
	if n := ps.resultCount(); n != 2 {
		t.Errorf("%d results, want 2 (d1 once, the marker)", n)
	}
	if parent.cancelDispatch("d1") || parent.cancelDispatch("never-sent") {
		t.Error("cancelDispatch reported a cancel of a request not in flight")
	}
	rig.reservationsClear(t, parent)
}

// TestDispatchCancelLeavesAConcurrentDispatchRunning: with two requests in
// flight, cancelling one stops only its child; the other keeps its place and
// still answers.
func TestDispatchCancelLeavesAConcurrentDispatchRunning(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	parent, ps := rig.parentRun(t)
	rig.hangChildren()
	sendDispatch(ps, "d1", "one")
	c1 := rig.child(t, 0)
	rig.hello(t, c1)
	sendDispatch(ps, "d2", "two")
	c2 := rig.child(t, 1)
	rig.hello(t, c2)
	s1, s2 := rig.sessionOf(t, c1), rig.sessionOf(t, c2)

	sendDispatchCancel(ps, "d1")
	finishedWithin(t, "the cancelled child", c1)
	// d1's answer waits for d2's call to return as well: overlapping
	// dispatches share one slot grant (reacquireSlot). The harness settled
	// the cancelled call itself, so nothing waits on that answer.
	markerPassed(t, ps, "m")
	select {
	case <-c2.finished:
		t.Fatal("the other child finished")
	default:
	}
	if s2.stopCount() != 0 || s1.stopCount() != 1 {
		t.Errorf("stops: cancelled child %d (want 1), other child %d (want 0)", s1.stopCount(), s2.stopCount())
	}
	ps.noResult(t, "d2")
	if kids := rig.runner.activeChildrenOf(parent.idStr); len(kids) != 1 || kids[0] != c2 {
		t.Fatalf("active children = %v, want only the second", kids)
	}
	// Control: its own cancel works too, and then nothing is reserved.
	sendDispatchCancel(ps, "d2")
	finishedWithin(t, "the second child", c2)
	for _, id := range []string{"d1", "d2"} {
		if res := ps.waitResult(t, id); !strings.Contains(res.GetError(), "dispatch was cancelled") {
			t.Errorf("%s = %+v, want cancelled", id, res)
		}
	}
	rig.reservationsClear(t, parent)
}
