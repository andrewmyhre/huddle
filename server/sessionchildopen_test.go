package server

import (
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// holdChild makes the rig's child sessions keep their first turn open until
// release is called: the child's harness session and prompt id are kept.
func holdChild(rig *dispatchAPIRig) (release func()) {
	var mu sync.Mutex
	var held []func()
	inner := rig.launcher.onPrompt
	rig.launcher.onPrompt = func(s *fakeLabSession, promptID string) {
		if l := s.promptList(); len(l) == 1 && strings.Contains(l[0], "|stall child") {
			mu.Lock()
			held = append(held, func() { inner(s, promptID) })
			mu.Unlock()
			return
		}
		inner(s, promptID)
	}
	return func() {
		mu.Lock()
		defer mu.Unlock()
		for _, f := range held {
			f()
		}
		held = nil
	}
}

func (rig *dispatchAPIRig) finishedMessages(t *testing.T) int {
	n := 0
	for _, m := range rig.messages(t, rig.parent.ID) {
		if strings.HasPrefix(m.Message, "[Sub-agent finished]") {
			n++
		}
	}
	return n
}

// TestDispatchedChildTakesMessagesOnceItsResultIsHandedOver (IMM-3101): a send
// to a dispatched child is refused while its first turn is pending, so the
// parent's dispatch is never disturbed. Once its result is delivered to the
// parent the child is an ordinary session (single_reply cleared in the
// store): Resume reopens it, a message resumes it in its own harness, and the
// parent gets no second result.
// Kills: refusing every message to a child; clearing the flag before the
// result is handed over; delivering the resumed run's end to the parent.
func TestDispatchedChildTakesMessagesOnceItsResultIsHandedOver(t *testing.T) {
	t.Parallel()
	rig := newDispatchAPIRig(t, nil)
	release := holdChild(rig)
	sendBackground(rig.ps, "d1", "stall child")
	rig.ps.waitResult(t, "d1")
	child := rig.child(t)
	cid := uuidString(child.ID)
	if !child.SingleReply {
		t.Fatal("a dispatched child starts single-reply")
	}
	if rec := rig.send(t, cid, "push your branch"); rec.Code != http.StatusConflict {
		t.Fatalf("send before the first reply = %d: %s, want 409", rec.Code, rec.Body)
	}
	if rec := rig.resumeConv(t, cid); rec.Code != http.StatusOK && rec.Code != http.StatusConflict {
		t.Fatalf("resume before the first reply = %d", rec.Code)
	}
	release()
	waitUntil(t, "the result in the parent", func() bool { return rig.finishedMessages(t) == 1 })
	waitUntil(t, "the child opened to messages", func() bool { return !rig.child(t).SingleReply })
	waitUntil(t, "the child's run to end", func() bool { return rig.api.runner.activeSession(cid) == nil })
	if rec := rig.resumeConv(t, cid); rec.Code != http.StatusOK {
		t.Fatalf("resume after the first reply = %d: %s", rec.Code, rec.Body)
	}
	launched := len(rig.launcher.all())
	if rec := rig.send(t, cid, "push your branch"); rec.Code != http.StatusAccepted {
		t.Fatalf("send after the first reply = %d: %s, want 202", rec.Code, rec.Body)
	}
	waitUntil(t, "the child's harness relaunched", func() bool { return len(rig.launcher.all()) == launched+1 })
	waitUntil(t, "the resumed child's turn", func() bool {
		ps := rig.launcher.all()[launched].promptList()
		return len(ps) == 1 && strings.Contains(ps[0], "push your branch")
	})
	waitUntil(t, "the resumed run to end its turn", func() bool {
		for _, m := range rig.messages(t, cid) {
			if m.Message == "push your branch" {
				return true
			}
		}
		return false
	})
	// It ends after its turn, as a single-reply run does: no idle harness
	// holds a pod, and the session is stopped (IMM-3101).
	waitUntil(t, "the resumed child's run to end", func() bool { return rig.api.runner.activeSession(cid) == nil })
	waitUntil(t, "the resumed child stopped", func() bool { return rig.child(t).Status == SessionStopped })
	if n := rig.finishedMessages(t); n != 1 {
		t.Errorf("the parent holds %d [Sub-agent finished] messages, want 1", n)
	}
	if n := len(rig.ps.promptList()); n != 2 {
		t.Errorf("the parent's harness got %d prompts, want 2 (its task and the one result)", n)
	}
	if got := rig.child(t); got.SingleReply {
		t.Error("the stored child is single-reply again")
	}
}

// TestChildOpenIsPersisted (IMM-3101): the child's openness is in the store,
// not in a run, so a restarted server (a new runner over the same rows) still
// sends to it, and a root session is untouched by it.
func TestChildOpenIsPersisted(t *testing.T) {
	t.Parallel()
	rig := newDispatchAPIRig(t, nil)
	sendBackground(rig.ps, "d1", "work")
	rig.ps.waitResult(t, "d1")
	cid := uuidString(rig.child(t).ID)
	waitUntil(t, "the child opened", func() bool { return !rig.child(t).SingleReply })
	rig.db.mu.Lock()
	row := rig.db.convs[mustUUID(t, cid)]
	rig.db.mu.Unlock()
	if row.SingleReply {
		t.Fatal("the row still says single_reply")
	}
	n, err := rig.db.ClearChildSingleReply(t.Context(), mustUUID(t, rig.parent.ID))
	if err != nil || n != 0 {
		t.Errorf("clearing a session with no parent = %d, %v; want 0 rows", n, err)
	}
}

// resumedChildRig puts two runs of one parent in flight on a bare runner: a
// child still owed to it (single-reply) and one resumed after its flag was
// cleared (IMM-3101).
func resumedChildRig() (c *sessionRunner, parent, owed, resumed *sessionRun) {
	c = &sessionRunner{active: map[string]*sessionRun{}, now: time.Now, stopTimeout: 5 * time.Second}
	mk := func(id, parentID string, single bool) *sessionRun {
		r := &sessionRun{c: c, idStr: id, projectID: "p", parentID: parentID, singleReply: single,
			finished: make(chan struct{}), stopReq: make(chan struct{})}
		c.active[id] = r
		return r
	}
	parent = mk("parent", "", false)
	owed = mk("owed", "parent", true)
	resumed = mk("resumed", "parent", false)
	return
}

// TestResumedChildHoldsNoCapSlot: a resumed child does not count against its
// parent's fan-out or the project's sub-agent cap.
// Kills: counting every run with a parent.
func TestResumedChildHoldsNoCapSlot(t *testing.T) {
	t.Parallel()
	c, parent, _, _ := resumedChildRig()
	// One owed child is in flight, so a limit of 1 refuses, and a limit of 2
	// admits though two runs have the parent.
	c.dispatchLimits = dispatchLimits{fanOut: 1, perProject: 5}
	if _, err := c.reserveChild(parent, "a"); err == nil || !strings.Contains(err.Error(), "1 sub-agents") {
		t.Fatalf("fan-out 1 with one owed child: err = %v, want a refusal naming 1", err)
	}
	c.dispatchLimits = dispatchLimits{fanOut: 2, perProject: 2}
	release, err := c.reserveChild(parent, "a")
	if err != nil {
		t.Fatalf("a resumed child held a slot: %v", err)
	}
	release()
	c.dispatchLimits = dispatchLimits{fanOut: 5, perProject: 1}
	if _, err := c.reserveChild(parent, "a"); err == nil {
		t.Fatal("project cap 1 with one owed child admitted a dispatch")
	}
}

// TestResumedChildLaunchesWithoutParentPriority: only a single-reply child
// jumps the launch line.
// Kills: priority for every run with a parent.
func TestResumedChildLaunchesWithoutParentPriority(t *testing.T) {
	t.Parallel()
	_, _, owed, resumed := resumedChildRig()
	if !owed.launchKey().IsZero() {
		t.Error("an owed child lost its priority")
	}
	if resumed.launchKey().IsZero() {
		t.Error("a resumed child kept the parent's priority")
	}
}

// TestParentStopLeavesResumedChild: stopping a parent stops a child still
// owed to it but not one a person resumed.
// Kills: stopping every child of the parent.
func TestParentStopLeavesResumedChild(t *testing.T) {
	t.Parallel()
	c, parent, owed, resumed := resumedChildRig()
	finishOnStop(c, owed)
	parent.stopChildren()
	if !stopped(owed) {
		t.Error("an owed child was not stopped")
	}
	if stopped(resumed) {
		t.Error("a resumed child was stopped by its parent")
	}
	c2, parent2, owed2, resumed2 := resumedChildRig()
	finishOnStop(c2, owed2)
	parent2.requestStop()
	if !stopped(owed2) || stopped(resumed2) {
		t.Errorf("requestStop: owed stopped=%v resumed stopped=%v, want true false", stopped(owed2), stopped(resumed2))
	}
}

// TestResumedChildHandlesAQueuedMessageBeforeItEnds (IMM-3101): a message sent
// while the resumed child's turn is open is handled too, then the run ends and
// the session is stopped. Nothing more reaches the parent.
// Kills: ending the run on the first turn with another message waiting.
func TestResumedChildHandlesAQueuedMessageBeforeItEnds(t *testing.T) {
	t.Parallel()
	rig := newDispatchAPIRig(t, nil)
	sendBackground(rig.ps, "d1", "work")
	rig.ps.waitResult(t, "d1")
	cid := uuidString(rig.child(t).ID)
	waitUntil(t, "the child opened", func() bool { return !rig.child(t).SingleReply })
	waitUntil(t, "the child's run to end", func() bool { return rig.api.runner.activeSession(cid) == nil })
	if rec := rig.resumeConv(t, cid); rec.Code != http.StatusOK {
		t.Fatalf("resume = %d: %s", rec.Code, rec.Body)
	}
	// The first follow-up's turn is held open while the second is sent, so
	// the second is waiting when the first completes.
	var mu sync.Mutex
	var finish func()
	inner := rig.launcher.onPrompt
	rig.launcher.onPrompt = func(s *fakeLabSession, promptID string) {
		if l := s.promptList(); len(l) == 1 && strings.Contains(l[0], "first follow-up") {
			mu.Lock()
			finish = func() { inner(s, promptID) }
			mu.Unlock()
			return
		}
		inner(s, promptID)
	}
	if rec := rig.send(t, cid, "first follow-up"); rec.Code != http.StatusAccepted {
		t.Fatalf("first send = %d: %s, want 202", rec.Code, rec.Body)
	}
	waitUntil(t, "the first turn open", func() bool { mu.Lock(); defer mu.Unlock(); return finish != nil })
	if rec := rig.send(t, cid, "second follow-up"); rec.Code != http.StatusAccepted {
		t.Fatalf("second send = %d: %s, want 202", rec.Code, rec.Body)
	}
	mu.Lock()
	finish()
	mu.Unlock()
	waitUntil(t, "both follow-ups answered", func() bool {
		done := 0
		for _, m := range rig.messages(t, cid) {
			if (m.Message == "first follow-up" || m.Message == "second follow-up") && m.CompletedAt != nil {
				done++
			}
		}
		return done == 2
	})
	waitUntil(t, "the resumed child's run to end", func() bool { return rig.api.runner.activeSession(cid) == nil })
	waitUntil(t, "the resumed child stopped", func() bool { return rig.child(t).Status == SessionStopped })
	if n := rig.finishedMessages(t); n != 1 {
		t.Errorf("the parent holds %d [Sub-agent finished] messages, want 1", n)
	}
	if n := len(rig.ps.promptList()); n != 2 {
		t.Errorf("the parent's harness got %d prompts, want 2", n)
	}
}
