package server

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// These tests cover the provider slot yield (IMM-2654): a parent whose turn
// waits on a dispatched child gives its slot back for the wait and takes one
// again, in line, afterwards.

// yieldRig is a queuedRig whose first turn never completes by itself, so the
// test decides when the parent's turn ends. The provider's limit is 1.
type yieldRig struct {
	*queuedRig
	plan *sessionPlan
	run  *sessionRun
	key  string
}

func newYieldRig(t *testing.T) *yieldRig {
	t.Helper()
	plan := &sessionPlan{hang: map[int]bool{1: true}}
	y := &yieldRig{queuedRig: newQueuedRig(t, plan), plan: plan}
	y.key = slotKey(y.provider)
	y.run = y.start(t, "parent")
	y.waitCounts(t, 1, 0)
	return y
}

func (y *yieldRig) waitCounts(t *testing.T, running, waiting int) {
	t.Helper()
	waitUntil(t, "slot counts", func() bool {
		r, w := y.runner.slots.counts(y.key)
		return r == running && w == waiting
	})
}

func (y *yieldRig) assertCounts(t *testing.T, running, waiting int) {
	t.Helper()
	if r, w := y.runner.slots.counts(y.key); r != running || w != waiting {
		t.Errorf("slot counts running %d waiting %d, want %d and %d", r, w, running, waiting)
	}
}

// acquire asks for a slot as another turn (a child, a stranger) would.
func (y *yieldRig) acquire() *providerSlot {
	return y.runner.slots.acquire(context.Background(), y.provider, y.limit)
}

// completeTurn ends the parent's hung first turn.
func (y *yieldRig) completeTurn(t *testing.T) {
	t.Helper()
	waitUntil(t, "the first prompt", func() bool { return len(y.launcher.all()) == 1 && len(y.launcher.all()[0].promptList()) >= 1 })
	s := y.launcher.all()[0]
	id := strings.SplitN(s.promptList()[0], "|", 2)[0]
	s.send(agentEvent("main", y.plan.next(), &harnessv1.TurnCompleted{TurnId: "turn-1", PromptId: id, Success: true}))
}

// bounded is a context that ends well before go test's timeout, so a
// mutant that blocks a reacquire fails an assertion, not the package.
func bounded(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), loadFactor*3*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func isReady(p *providerSlot) bool {
	select {
	case <-p.ready:
		return true
	default:
		return false
	}
}

func (y *yieldRig) reacquireAsync(ctx context.Context) <-chan error {
	c := make(chan error, 1)
	go func() { c <- y.run.reacquireSlot(ctx) }()
	return c
}

func waitErr(t *testing.T, c <-chan error) error {
	t.Helper()
	select {
	case err := <-c:
		return err
	case <-time.After(loadFactor * 5 * time.Second):
		t.Fatal("reacquireSlot did not return")
		return nil
	}
}

func notYet(t *testing.T, c <-chan error, what string) {
	t.Helper()
	select {
	case err := <-c:
		t.Fatalf("reacquireSlot returned (%v) %s", err, what)
	case <-time.After(60 * time.Millisecond):
	}
}

// TestYieldedSlotLetsAChildRunThenTheParentTakesItBack: with a limit of 1 a
// child cannot get a slot while its parent holds it; the yield frees it, and
// after the child is done the parent is granted a slot again and finishes.
// Kills: a yield that releases nothing leaves the child waiting (assertion on
// ready); a reacquire that takes no slot leaves running at 0 (assertion).
func TestYieldedSlotLetsAChildRunThenTheParentTakesItBack(t *testing.T) {
	t.Parallel()
	y := newYieldRig(t)
	child := y.acquire()
	if isReady(child) {
		t.Fatal("the child was granted while the parent held the only slot")
	}
	if err := y.run.yieldSlot(bounded(t)); err != nil {
		t.Fatal(err)
	}
	if !isReady(child) {
		t.Fatal("the child was not granted the slot the parent yielded")
	}
	y.assertCounts(t, 1, 0)
	child.release()
	y.assertCounts(t, 0, 0)
	if err := y.run.reacquireSlot(bounded(t)); err != nil {
		t.Fatal(err)
	}
	y.assertCounts(t, 1, 0)
	if y.run.slotWaitingNow() {
		t.Error("the run still reads queued after its slot was granted")
	}
	y.completeTurn(t)
	y.waitStatuses(t, SessionRunning, SessionIdle)
	y.waitCounts(t, 0, 0)
}

// TestReacquireJoinsTheBackOfTheLine: a waiter that was already queued is
// granted before the parent that comes back, and the parent reads queued
// while it waits. Kills: a re-acquire that promotes its slot jumps the
// queue (the waiter is not granted first: assertion).
func TestReacquireJoinsTheBackOfTheLine(t *testing.T) {
	t.Parallel()
	y := newYieldRig(t)
	if err := y.run.yieldSlot(bounded(t)); err != nil {
		t.Fatal(err)
	}
	child := y.acquire() // takes the yielded slot
	other := y.acquire() // queued before the parent comes back
	if !isReady(child) || isReady(other) {
		t.Fatal("setup: the child should hold the slot and the other wait")
	}
	back := y.reacquireAsync(bounded(t))
	y.waitCounts(t, 1, 2)
	// A bounded poll ending in an assertion: the mutant that drops the queued
	// write must fail here in about a second, not at the shared wait's limit.
	if !pollFor(2*time.Second, func() bool { return strings.Join(y.store.statusList(), ",") == "running,queued" }) {
		t.Fatalf("stored statuses = %v while the parent waits in line, want running,queued", y.store.statusList())
	}
	if !y.run.slotWaitingNow() {
		t.Error("the run does not read queued while it waits in line")
	}
	child.release()
	if !isReady(other) {
		t.Fatal("the waiter ahead of the parent was not granted first")
	}
	notYet(t, back, "while a waiter ahead of it held the slot")
	other.release()
	if err := waitErr(t, back); err != nil {
		t.Fatal(err)
	}
	y.assertCounts(t, 1, 0)
	y.completeTurn(t)
	y.waitCounts(t, 0, 0)
}

// TestStopWhileYieldedReleasesNothingTwice: a run stopped during the wait
// holds no slot, so the stop must not release one: afterwards the provider
// still has exactly one slot (a second asker waits), and a late reacquire
// answers that the run has ended. Kills: a yield that leaves the slot
// reachable by the run's defer releases a slot the child holds (the counts
// read 0 while the child runs: assertion).
func TestStopWhileYieldedReleasesNothingTwice(t *testing.T) {
	t.Parallel()
	y := newYieldRig(t)
	if err := y.run.yieldSlot(bounded(t)); err != nil {
		t.Fatal(err)
	}
	child := y.acquire()
	if !isReady(child) {
		t.Fatal("setup: the child should hold the yielded slot")
	}
	if !y.run.requestStop() {
		t.Fatal("stop refused")
	}
	waitDone(t, y.run)
	y.assertCounts(t, 1, 0) // the child's slot, not released by the parent's end
	if err := y.run.reacquireSlot(bounded(t)); !errors.Is(err, errLabRunEnded) {
		t.Errorf("reacquire after the run ended = %v, want errLabRunEnded", err)
	}
	child.release()
	y.assertCounts(t, 0, 0)
	a, b := y.acquire(), y.acquire()
	if !isReady(a) || isReady(b) {
		t.Errorf("after the stop the provider has the wrong number of slots: first granted %v, second granted %v", isReady(a), isReady(b))
	}
	a.release()
	b.release()
}

// TestStopWhileQueuedForReacquireEnds: a parent stopped while it waits in
// line to take its slot back ends, leaves the line and leaks nothing; the
// waiting reacquire returns an error. Kills: a run that does not release a
// queued slot as it ends leaves waiting at 1 (assertion).
func TestStopWhileQueuedForReacquireEnds(t *testing.T) {
	t.Parallel()
	y := newYieldRig(t)
	if err := y.run.yieldSlot(bounded(t)); err != nil {
		t.Fatal(err)
	}
	child := y.acquire()
	back := y.reacquireAsync(bounded(t))
	y.waitCounts(t, 1, 1)
	if !y.run.requestStop() {
		t.Fatal("stop refused")
	}
	waitDone(t, y.run)
	if err := waitErr(t, back); err == nil {
		t.Error("reacquire of a stopped run returned nil")
	}
	y.assertCounts(t, 1, 0) // only the child's
	child.release()
	y.assertCounts(t, 0, 0)
}

// TestOverlappingYieldsShareOneRelease: two dispatches waiting at once give
// the slot back once, and each reacquire returns only once the slot is held,
// which is after the last of them. Kills: a reacquire that returns at the
// first call without a slot (it returns while counts read 0: assertion); a
// re-acquire at the first return takes the slot while a child still runs
// (running 1 before the second reacquire: assertion); a yield counted per
// call releases twice (the provider would show 2 slots).
func TestOverlappingYieldsShareOneRelease(t *testing.T) {
	t.Parallel()
	y := newYieldRig(t)
	for i := 0; i < 2; i++ {
		if err := y.run.yieldSlot(bounded(t)); err != nil {
			t.Fatal(err)
		}
	}
	y.assertCounts(t, 0, 0)
	first := y.reacquireAsync(bounded(t))
	notYet(t, first, "before the last dispatch came back")
	y.assertCounts(t, 0, 0)
	if err := y.run.reacquireSlot(bounded(t)); err != nil {
		t.Fatal(err)
	}
	if err := waitErr(t, first); err != nil {
		t.Fatal(err)
	}
	y.assertCounts(t, 1, 0)
	y.completeTurn(t)
	y.waitCounts(t, 0, 0)
}

// TestYieldWhileAReacquireIsQueuedStillLetsTheChildRun: a second dispatch
// yields while the first one's re-acquire waits in line (limit 1). The
// queued slot is given back, so the second child can run, and both
// reacquires return once the slot is held. Kills: a yield that skips the
// release while a re-acquire is queued leaves the slot waiting behind the
// child it waits for (counts 1 and 1 after the yield: assertion).
func TestYieldWhileAReacquireIsQueuedStillLetsTheChildRun(t *testing.T) {
	t.Parallel()
	y := newYieldRig(t)
	if err := y.run.yieldSlot(bounded(t)); err != nil {
		t.Fatal(err)
	}
	child := y.acquire()
	a := y.reacquireAsync(bounded(t))
	y.waitCounts(t, 1, 1)
	if err := y.run.yieldSlot(bounded(t)); err != nil {
		t.Fatal(err)
	}
	y.assertCounts(t, 1, 0) // the queued slot left the line
	// No longer waiting in line, so no longer queued.
	if !pollFor(2*time.Second, func() bool { return strings.Join(y.store.statusList(), ",") == "running,queued,running" }) {
		t.Errorf("stored statuses = %v after the queued slot was given back, want running,queued,running", y.store.statusList())
	}
	child.release()
	child2 := y.acquire()
	if !isReady(child2) {
		t.Fatal("the second child was not granted the freed slot")
	}
	notYet(t, a, "while the second dispatch still waits")
	child2.release()
	if err := y.run.reacquireSlot(bounded(t)); err != nil {
		t.Fatal(err)
	}
	if err := waitErr(t, a); err != nil {
		t.Fatal(err)
	}
	y.assertCounts(t, 1, 0)
	y.completeTurn(t)
	y.waitCounts(t, 0, 0)
}

// TestYieldRightAfterAReacquireIsGranted: the same, with the grant arriving
// just before the second yield (the run may or may not have noticed it
// yet). Either order must end with the child running and both returning.
// Kills: a yield that skips a granted-but-unnoticed slot keeps it, so the
// second child is never granted (assertion).
func TestYieldRightAfterAReacquireIsGranted(t *testing.T) {
	t.Parallel()
	for i := 0; i < 20; i++ {
		y := newYieldRig(t)
		if err := y.run.yieldSlot(bounded(t)); err != nil {
			t.Fatal(err)
		}
		child := y.acquire()
		a := y.reacquireAsync(bounded(t))
		y.waitCounts(t, 1, 1)
		child.release() // grants the parent's slot
		if err := y.run.yieldSlot(bounded(t)); err != nil {
			t.Fatal(err)
		}
		child2 := y.acquire()
		if !pollFor(time.Second*loadFactor, func() bool { return isReady(child2) }) {
			t.Fatalf("round %d: the second child was not granted the slot", i)
		}
		child2.release()
		if err := y.run.reacquireSlot(bounded(t)); err != nil {
			t.Fatal(err)
		}
		if err := waitErr(t, a); err != nil {
			t.Fatal(err)
		}
		y.assertCounts(t, 1, 0)
	}
}

// TestCancelledContextsDoNotSplitAYield: a caller whose context is already
// done still has its yield and re-acquire applied, so the count balances,
// the slot comes back and a later message is sent. Kills: an op that gives
// up on the caller's context leaves the yield open for good (the pump is
// gated: the follow-up is never sent: assertion).
func TestCancelledContextsDoNotSplitAYield(t *testing.T) {
	t.Parallel()
	y := newYieldRig(t)
	dead, cancel := context.WithCancel(context.Background())
	cancel()
	if err := y.run.yieldSlot(dead); err != nil {
		t.Fatalf("yield with a done context = %v, want it applied", err)
	}
	y.assertCounts(t, 0, 0)
	_ = y.run.reacquireSlot(dead) // applied whichever way it answers
	if !pollFor(time.Second*loadFactor, func() bool { r, w := y.runner.slots.counts(y.key); return r == 1 && w == 0 }) {
		r, w := y.runner.slots.counts(y.key)
		t.Fatalf("the slot did not come back after a cancelled reacquire: running %d waiting %d", r, w)
	}
	if _, err := y.run.sendPrompt(bounded(t), "two", "u1", nil); err != nil {
		t.Fatal(err)
	}
	if !pollFor(time.Second*loadFactor, func() bool { return len(y.launcher.all()[0].promptList()) == 2 }) {
		t.Error("a follow-up after a cancelled yield was never sent")
	}
	if err := y.run.reacquireSlot(bounded(t)); !errors.Is(err, errSlotNotYielded) {
		t.Errorf("a further reacquire = %v, want errSlotNotYielded (the yield was balanced)", err)
	}
}

// TestReacquireWithoutYieldChangesNothing: an unpaired reacquire answers an
// error and does not take a second slot or release the held one. Kills: a
// reacquire that does not check the count takes a second slot (running 2).
func TestReacquireWithoutYieldChangesNothing(t *testing.T) {
	t.Parallel()
	y := newYieldRig(t)
	if err := y.run.reacquireSlot(bounded(t)); !errors.Is(err, errSlotNotYielded) {
		t.Fatalf("unpaired reacquire = %v, want errSlotNotYielded", err)
	}
	y.assertCounts(t, 1, 0)
	y.completeTurn(t)
	y.waitCounts(t, 0, 0)
}

// TestTurnEndedWhileYieldedTakesNoSlot: if the turn ends during the wait
// (a cancel), the reacquire reports it and takes no slot, so none leaks.
// Kills: a reacquire that takes a slot for a finished turn leaves running at
// 1 with nothing to release it (assertion).
func TestTurnEndedWhileYieldedTakesNoSlot(t *testing.T) {
	t.Parallel()
	y := newYieldRig(t)
	if err := y.run.yieldSlot(bounded(t)); err != nil {
		t.Fatal(err)
	}
	y.completeTurn(t)
	waitUntil(t, "the turn ended", func() bool { return !y.run.turnOpen() })
	if err := y.run.reacquireSlot(bounded(t)); !errors.Is(err, errSlotTurnOver) {
		t.Fatalf("reacquire after the turn ended = %v, want errSlotTurnOver", err)
	}
	y.assertCounts(t, 0, 0)
}

// TestMessageAcceptedWhileYieldedWaitsForTheSlot: a follow-up sent during the
// wait is not sent (it would take a new slot for an open turn); it goes once
// the parent has its slot back. Kills: a pump that ignores the yield sends it
// at once (prompt list length 2 and running 1 while yielded: assertions).
func TestMessageAcceptedWhileYieldedWaitsForTheSlot(t *testing.T) {
	t.Parallel()
	y := newYieldRig(t)
	if err := y.run.yieldSlot(bounded(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := y.run.sendPrompt(context.Background(), "two", "u1", nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if n := len(y.launcher.all()[0].promptList()); n != 1 {
		t.Errorf("%d prompts sent during the yield, want 1", n)
	}
	y.assertCounts(t, 0, 0)
	if err := y.run.reacquireSlot(bounded(t)); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the follow-up goes", func() bool { return len(y.launcher.all()[0].promptList()) == 2 })
	y.assertCounts(t, 1, 0)
}

// TestReacquireAbandonedByItsCallerLeaksNothing: a caller whose context ends
// while queued returns its error, and the slot it queued is the turn's own,
// given back when the turn ends. Kills: a slot lost from the run's ownership
// stays waiting forever (counts: waiting 1 after the turn ends).
func TestReacquireAbandonedByItsCallerLeaksNothing(t *testing.T) {
	t.Parallel()
	y := newYieldRig(t)
	if err := y.run.yieldSlot(bounded(t)); err != nil {
		t.Fatal(err)
	}
	child := y.acquire()
	ctx, cancel := context.WithCancel(context.Background())
	back := y.reacquireAsync(ctx)
	y.waitCounts(t, 1, 1)
	cancel()
	if err := waitErr(t, back); !errors.Is(err, context.Canceled) {
		t.Errorf("abandoned reacquire = %v, want context.Canceled", err)
	}
	child.release()
	y.waitCounts(t, 1, 0)
	y.completeTurn(t)
	y.waitCounts(t, 0, 0)
}
