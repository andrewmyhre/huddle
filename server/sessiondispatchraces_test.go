package server

import (
	"strings"
	"sync"
	"testing"
	"time"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// Narrow races of the background dispatch and the agents registry (IMM-3102),
// each forced to one interleaving.

func (g *agentRegistry) markStoppedForTest(id string) { g.markStopped(id) }

// stoppedBackgroundChild dispatches a background child, stops it (marked, so
// its watcher delivers nothing), waits until it is snapshotted and its mark
// is gone, and returns it ended with the stopped outcome.
func (rig *dispatchRig) stoppedBackgroundChild(t *testing.T, parent *sessionRun, ps *fakeLabSession) *sessionRun {
	t.Helper()
	rig.hangChildren()
	sendBackground(ps, "bg", "work")
	id := ps.waitResult(t, "bg").GetChildSessionId()
	child := rig.child(t, 0)
	rig.runner.agents.markStoppedForTest(id)
	child.requestStop()
	finishedWithin(t, "the stopped child", child)
	waitUntil(t, "the watcher to finish with the child", func() bool {
		ch := rig.runner.agents.find(parent.idStr, id)
		rig.runner.agents.mu.Lock()
		defer rig.runner.agents.mu.Unlock()
		_, marked := rig.runner.agents.stopped[id]
		return ch.snap != nil && !marked
	})
	return child
}

// TestLateCancelAfterTheBackgroundCheckStopsTheChild: a dispatch_cancel that
// lands after startBackground's last cancel check, before the child is
// watched, still stops the child and delivers nothing.
// Kills: a watcher that does not read cancelC (the child runs on).
func TestLateCancelAfterTheBackgroundCheckStopsTheChild(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	got := rig.recordDeliveries()
	rig.hangChildren()
	rig.runner.afterBackgroundCheck = func(r *sessionRun, id string) { r.cancelDispatch(id) }
	_, ps := rig.parentRun(t)

	sendBackground(ps, "d1", "work")
	finishedWithin(t, "the late-cancelled background child", rig.child(t, 0))
	time.Sleep(100 * time.Millisecond)
	if d := got(); len(d) != 0 {
		t.Fatalf("a cancelled child's result was delivered: %+v", d)
	}
}

// TestDetachedBlockingRequestDeliversNothingToAStoppingParent: a detach lands
// while the child launches and the parent is stopped before the wait: the
// wait may end on either, and no "ended before the sub-agent finished" is
// delivered to a resumed parent.
// Kills: finishDispatch delivering when the run is stopping.
func TestDetachedBlockingRequestDeliversNothingToAStoppingParent(t *testing.T) {
	t.Parallel()
	for i := 0; i < 10; i++ {
		rig := newDispatchRig(t)
		got := rig.recordDeliveries()
		parent, ps := rig.parentRun(t)
		rig.hangChildren()
		// Hold the launch after the child exists, so the detach and the
		// stop are both in before the wait begins.
		hold := make(chan struct{})
		rig.mu.Lock()
		rig.holdAfter = hold
		rig.mu.Unlock()

		sendDispatch(ps, "d1", "work")
		waitUntil(t, "the launch to be held", func() bool { return rig.requestCount() == 1 })
		sendDispatchDetach(ps, "d1")
		waitUntil(t, "the detach to reach the request", func() bool {
			select {
			case <-parent.dispatchDetachC("d1"):
				return true
			default:
				return false
			}
		})
		parent.requestStop()
		close(hold)
		waitUntil(t, "the request to end", func() bool {
			parent.mu.Lock()
			defer parent.mu.Unlock()
			return len(parent.dispatching) == 0
		})
		time.Sleep(20 * time.Millisecond)
		if d := got(); len(d) != 0 {
			t.Fatalf("run %d: deliveries = %+v, want none for a stopping parent", i, d)
		}
	}
}

// TestFinishDispatchDeliversNothingWhenTheWaitWasAbandoned: the wait ended
// on a stop, the run's end or a newer launch (abandoned), so a detach that
// crossed it delivers nothing, though the run is not stopping.
// Kills: finishDispatch ignoring abandoned (and, with the stop test, childrenEnding).
func TestFinishDispatchDeliversNothingWhenTheWaitWasAbandoned(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	parent, _ := rig.parentRun(t)
	call := &dispatchCall{cancelC: make(chan struct{}), detachC: make(chan struct{}), detached: true, childID: "c1", title: "t"}
	parent.mu.Lock()
	parent.dispatching = map[string]*dispatchCall{"d1": call}
	parent.mu.Unlock()
	parent.abandonDispatch("d1")
	res := &harnessv1.DispatchResult{RequestId: "d1", Error: "this conversation was taken over by a newer launch before the sub-agent finished"}
	out, deliver := parent.finishDispatch("d1", res)
	if deliver != nil || !out.GetDetached() {
		t.Fatalf("out = %+v, deliver = %+v, want an ack and no delivery", out, deliver)
	}
}

// TestStoppedMarkSurvivesAChildEndingBeforeItsCallIsGone: a blocking child's
// end must not clear its stop_agent mark: a detach crossing the end still
// reads it (finishDispatch clears it).
// Kills: registerChild's goroutine clearing the mark of a not yet detached call.
func TestStoppedMarkSurvivesAChildEndingBeforeItsCallIsGone(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	rig.recordDeliveries()
	parent, ps := rig.parentRun(t)
	child := rig.stoppedBackgroundChild(t, parent, ps)
	rig.runner.agents.markStoppedForTest(child.idStr)
	parent.mu.Lock()
	parent.dispatching = map[string]*dispatchCall{"d1": {childID: child.idStr}}
	parent.mu.Unlock()
	parent.registerChild(child, "t", false)
	waitUntil(t, "the second snapshot", func() bool {
		kids := rig.runner.agents.list(parent.idStr)
		rig.runner.agents.mu.Lock()
		defer rig.runner.agents.mu.Unlock()
		return len(kids) == 2 && kids[1].snap != nil
	})
	time.Sleep(50 * time.Millisecond)
	if !rig.runner.agents.stoppedByParent(child.idStr) {
		t.Fatal("the mark was cleared by the child's end, before its dispatch call was gone")
	}
}

// TestDetachedFinishDoesNotDeliverAChildStoppedByTheParent: the delivery
// branch of finishDispatch respects the stop_agent mark, and clears it.
// Kills: finishDispatch delivering a stopped child.
func TestDetachedFinishDoesNotDeliverAChildStoppedByTheParent(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	got := rig.recordDeliveries()
	parent, ps := rig.parentRun(t)
	child := rig.stoppedBackgroundChild(t, parent, ps)
	rig.runner.agents.markStoppedForTest(child.idStr)
	call := &dispatchCall{cancelC: make(chan struct{}), detachC: make(chan struct{}), detached: true, childID: child.idStr, title: "t"}
	parent.mu.Lock()
	parent.dispatching = map[string]*dispatchCall{"d1": call}
	parent.mu.Unlock()
	out, deliver := parent.finishDispatch("d1", &harnessv1.DispatchResult{RequestId: "d1", Error: childStoppedError})
	if deliver != nil || !out.GetDetached() {
		t.Fatalf("out = %+v, deliver = %+v, want an ack and no delivery", out, deliver)
	}
	if rig.runner.agents.stoppedByParent(child.idStr) {
		t.Error("the mark was not cleared once the call was gone")
	}
	if d := got(); len(d) != 0 {
		t.Fatalf("deliveries = %+v", d)
	}
}

// TestSentResultOfAStoppedChildIsNotDeliveredByALateDetach: a blocking result
// already sent for a child stop_agent stopped is not delivered when a detach
// crosses it.
// Kills: the sent-result detach path ignoring the stop_agent mark.
func TestSentResultOfAStoppedChildIsNotDeliveredByALateDetach(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	got := rig.recordDeliveries()
	parent, ps := rig.parentRun(t)
	child := rig.stoppedBackgroundChild(t, parent, ps)
	rig.runner.agents.markStoppedForTest(child.idStr)
	call := &dispatchCall{cancelC: make(chan struct{}), detachC: make(chan struct{}), childID: child.idStr, title: "t"}
	parent.mu.Lock()
	parent.dispatching = map[string]*dispatchCall{"d2": call}
	parent.mu.Unlock()
	parent.finishDispatch("d2", &harnessv1.DispatchResult{RequestId: "d2", Error: childStoppedError})
	sendDispatchDetach(ps, "d2")
	res := ps.waitResult(t, "d2")
	if !res.GetDetached() || !strings.Contains(res.GetText(), "stop_agent") {
		t.Fatalf("ack = %+v", res)
	}
	time.Sleep(50 * time.Millisecond)
	if d := got(); len(d) != 0 {
		t.Fatalf("a stopped child's result was delivered: %+v", d)
	}
}

// TestListAgentsOfAnOwnerWithNoChildrenAddsNoActivityEntry: the activity map
// holds owners with children only.
// Kills: list touching every owner (the map grows without bound).
func TestListAgentsOfAnOwnerWithNoChildrenAddsNoActivityEntry(t *testing.T) {
	t.Parallel()
	g := &agentRegistry{}
	for _, owner := range []string{"a", "b", "c"} {
		if kids := g.list(owner); len(kids) != 0 {
			t.Fatalf("list(%s) = %v", owner, kids)
		}
	}
	if len(g.active) != 0 {
		t.Fatalf("active = %v, want empty", g.active)
	}
}

// TestStopAgentDoesNotMarkAChildAPersonIsStopping: stop_agent finds the child
// already stopping (a person's stop), so it does not suppress the child's
// result: it is delivered as usual.
// Kills: marking before requestStop refuses (the result is suppressed).
func TestStopAgentDoesNotMarkAChildAPersonIsStopping(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	got := rig.recordDeliveries()
	rig.hangChildren()
	_, ps := rig.parentRun(t)
	sendBackground(ps, "d1", "work")
	id := ps.waitResult(t, "d1").GetChildSessionId()
	child := rig.child(t, 0)
	rig.hello(t, child)
	cs := rig.sessionOf(t, child)
	hold := make(chan struct{})
	cs.mu.Lock()
	cs.holdStop = hold
	cs.mu.Unlock()
	t.Cleanup(func() {
		select {
		case <-hold:
		default:
			close(hold)
		}
	})

	child.requestStop()
	sendStopAgent(ps, "s1", id)
	// Give the stop_agent goroutine time to meet the held stop.
	time.Sleep(100 * time.Millisecond)
	close(hold)
	finishedWithin(t, "the stopped child", child)
	waitDelivered(t, got, 1)
}

// TestAbandonedBlockingChildsMarkIsClearedWhenItEnds: a blocking call ended
// abandoned while its child still ran; stop_agent marks the child later, and
// the child's end clears the mark (nothing leaks).
// Kills: registerChild's goroutine never clearing the mark of a child with no
// call in flight (the mark stays for good).
func TestAbandonedBlockingChildsMarkIsClearedWhenItEnds(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	rig.recordDeliveries()
	rig.hangChildren()
	parent, ps := rig.parentRun(t)
	sendBackground(ps, "bg", "work")
	id := ps.waitResult(t, "bg").GetChildSessionId()
	child := rig.child(t, 0)
	// A second, blocking registration of the same run: no call in flight.
	parent.registerChild(child, "t", false)
	sendStopAgent(ps, "s1", id)
	ps.waitAgents(t, "s1")
	finishedWithin(t, "the stopped child", child)
	waitUntil(t, "the mark to be cleared", func() bool { return !rig.runner.agents.stoppedByParent(id) })
}

// TestStopAgentOfAClosingChildSaysItIsEnding: a child closing normally
// refuses the stop; the answer says it was already ending, not that someone
// else stops it, and nothing is marked.
// Kills: one note for both refusals.
func TestStopAgentOfAClosingChildSaysItIsEnding(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	rig.recordDeliveries()
	rig.hangChildren()
	parent, ps := rig.parentRun(t)
	sendBackground(ps, "bg", "work")
	id := ps.waitResult(t, "bg").GetChildSessionId()
	child := rig.child(t, 0)
	child.mu.Lock()
	child.closing = true
	child.mu.Unlock()
	// The closing child ends within the wait, so stop_agent is not timed out
	// into a cancel.
	go func() {
		time.Sleep(50 * time.Millisecond)
		child.cancel()
	}()
	res := parent.stopAgent(id)
	if res.GetText() != agentAlreadyEnding {
		t.Fatalf("note = %q", res.GetText())
	}
	if rig.runner.agents.stoppedByParent(id) {
		t.Error("a refused stop marked the child")
	}
}

// TestNestedStopAgentAndGrandchildFinishComplete: the parent stops its child
// with stop_agent while the child's dispatch of a grandchild finishes. A smoke
// test of the nested flow only (timing based, no lock cycle in either order);
// the lock rule is pinned by TestStoppedChildOutcomeHoldsNoRegistryLockOnRunLock.
func TestNestedStopAgentAndGrandchildFinishComplete(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	rig.recordDeliveries()
	rig.hangChildren()
	_, ps := rig.parentRun(t)
	sendBackground(ps, "bg", "work")
	cid := ps.waitResult(t, "bg").GetChildSessionId()
	child := rig.child(t, 0)
	rig.hello(t, child)
	cs := rig.sessionOf(t, child)
	sendDispatch(cs, "g1", "deeper")
	waitUntil(t, "the grandchild", func() bool { return rig.requestCount() >= 2 })
	grand := rig.child(t, 1)
	gid := grand.idStr
	rig.runner.agents.markStoppedForTest(gid)

	done := make(chan struct{})
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); sendStopAgent(ps, "s1", cid); ps.waitAgents(t, "s1") }()
		go func() {
			defer wg.Done()
			grand.requestStop()
			finishedWithin(t, "the grandchild", grand)
		}()
		wg.Wait()
	}()
	select {
	case <-done:
	case <-time.After(loadFactor * 20 * time.Second):
		t.Fatal("deadlock: stop_agent and the grandchild's finish did not complete")
	}
}

// TestStoppedChildOutcomeHoldsNoRegistryLockOnRunLock: while
// stoppedChildOutcome waits for a finished child run's mu, agentRegistry.mu is
// free (the lock rule at the top of sessionagents.go).
// Kills: agentRegistry.mu held across run.stoppedOutcome().
func TestStoppedChildOutcomeHoldsNoRegistryLockOnRunLock(t *testing.T) {
	t.Parallel()
	g := &agentRegistry{}
	run := &sessionRun{finished: make(chan struct{})}
	close(run.finished)
	g.add("parent", &dispatchedChild{id: "child", run: run})
	g.markStopped("child")

	run.mu.Lock()
	locked := true
	defer func() {
		if locked {
			run.mu.Unlock()
		}
	}()
	result := make(chan bool, 1)
	go func() { result <- g.stoppedChildOutcome("parent", "child") }()

	// The goroutine is blocked on run.mu once it has not returned and the
	// registry lock has been released; poll the registry lock for that.
	deadline := time.Now().Add(loadFactor * 5 * time.Second)
	for {
		if g.mu.TryLock() {
			g.mu.Unlock()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("agentRegistry.mu is held while stoppedChildOutcome waits for the run's mu")
		}
		time.Sleep(time.Millisecond)
	}
	// Let the goroutine reach run.mu, then check again: it must still be
	// blocked and the registry free.
	time.Sleep(50 * time.Millisecond)
	select {
	case <-result:
		t.Fatal("stoppedChildOutcome returned without the run's mu")
	default:
	}
	if !g.mu.TryLock() {
		t.Fatal("agentRegistry.mu is held while stoppedChildOutcome waits for the run's mu")
	}
	g.mu.Unlock()

	run.mu.Unlock()
	locked = false
	select {
	case stopped := <-result:
		if stopped {
			t.Error("a finished child with no stop is not a stopped outcome")
		}
	case <-time.After(loadFactor * 5 * time.Second):
		t.Fatal("stoppedChildOutcome did not finish after the run's mu was released")
	}
}
