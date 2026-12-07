package server

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// list_agents, read_agent and stop_agent (IMM-3097) over the run loop and
// fake harnesses: a request is answered with an AgentsResult, scoped to the
// requesting session's own children.

// RespondAgents records the result a run sent its harness.
func (s *fakeLabSession) RespondAgents(_ context.Context, r *harnessv1.AgentsResult) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.agentResults = append(s.agentResults, r)
	return nil
}

func (s *fakeLabSession) waitAgents(t *testing.T, id string) *harnessv1.AgentsResult {
	t.Helper()
	var got *harnessv1.AgentsResult
	waitUntil(t, "the agents result of "+id, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, r := range s.agentResults {
			if r.GetRequestId() == id {
				got = r
			}
		}
		return got != nil
	})
	return got
}

func sendListAgents(s *fakeLabSession, id string) {
	s.send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_ListAgentsRequested{ListAgentsRequested: &harnessv1.ListAgentsRequested{RequestId: id}}})
}

func sendReadAgent(s *fakeLabSession, id, session string) {
	s.send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_ReadAgentRequested{ReadAgentRequested: &harnessv1.ReadAgentRequested{RequestId: id, SessionId: session}}})
}

func sendStopAgent(s *fakeLabSession, id, session string) {
	s.send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_StopAgentRequested{StopAgentRequested: &harnessv1.StopAgentRequested{RequestId: id, SessionId: session}}})
}

// TestListAgentsShowsTheOwnChildren: a running background child and a
// finished blocking one are listed, oldest first, with their state, title,
// background flag and a start time; another session's child is not.
// Kills: listing every registered child (the other parent's child shows);
// a wrong state or background flag.
func TestListAgentsShowsTheOwnChildren(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	rig.recordDeliveries()
	_, ps := rig.parentRun(t)
	other, os := rig.parentRun(t)
	_ = other

	sendDispatch(ps, "d1", "quick")
	ps.waitResult(t, "d1")
	done := rig.child(t, 0)
	rig.hangChildren()
	sendBackground(ps, "d2", "slow")
	res := ps.waitResult(t, "d2")
	sendBackground(os, "o1", "elsewhere")
	os.waitResult(t, "o1")
	rig.hello(t, rig.child(t, 1)) // "starting" until the harness says Hello

	sendListAgents(ps, "l1")
	got := ps.waitAgents(t, "l1")
	if got.GetError() != "" || len(got.GetAgents()) != 2 {
		t.Fatalf("list = %+v, want the two own children", got)
	}
	a, b := got.GetAgents()[0], got.GetAgents()[1]
	if a.GetSessionId() != done.idStr || a.GetState() != "finished" || a.GetBackground() || a.GetTitle() != "researcher: quick" || a.GetStartedUnixMs() == 0 {
		t.Errorf("first = %+v, want the finished blocking child", a)
	}
	if b.GetSessionId() != res.GetChildSessionId() || b.GetState() != "running" || !b.GetBackground() {
		t.Errorf("second = %+v, want the running background child %s", b, res.GetChildSessionId())
	}
}

// TestReadAgentReturnsTheReplyAndCapsIt: a finished child's reply is the
// text, a long one is cut and flagged, and a running one reads as running.
// Kills: no cap (the long reply returns whole, truncated false).
func TestReadAgentReturnsTheReplyAndCapsIt(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	rig.recordDeliveries()
	_, ps := rig.parentRun(t)

	rig.setBehavior(rig.reply("short answer"))
	sendBackground(ps, "d1", "a")
	c1 := ps.waitResult(t, "d1").GetChildSessionId()
	waitUntil(t, "the child ended", func() bool { return rig.child(t, 0).finishedNow() })
	sendReadAgent(ps, "r1", c1)
	got := ps.waitAgents(t, "r1")
	if got.GetError() != "" || got.GetText() != "short answer" || got.GetTruncated() || got.GetAgents()[0].GetState() != "finished" {
		t.Fatalf("read = %+v", got)
	}

	rig.setBehavior(rig.reply(strings.Repeat("é", agentReadMaxBytes)))
	sendBackground(ps, "d2", "b")
	c2 := ps.waitResult(t, "d2").GetChildSessionId()
	waitUntil(t, "the second child ended", func() bool { return rig.child(t, 1).finishedNow() })
	sendReadAgent(ps, "r2", c2)
	long := ps.waitAgents(t, "r2")
	if !long.GetTruncated() || len(long.GetText()) > agentReadMaxBytes || len(long.GetText()) < agentReadMaxBytes-4 || strings.ContainsRune(long.GetText(), '�') {
		t.Fatalf("long read: truncated %v, %d bytes, want cut at a character boundary under %d", long.GetTruncated(), len(long.GetText()), agentReadMaxBytes)
	}

	rig.hangChildren()
	sendBackground(ps, "d3", "c")
	c3 := ps.waitResult(t, "d3").GetChildSessionId()
	rig.hello(t, rig.child(t, 2)) // "starting" until the harness says Hello
	sendReadAgent(ps, "r3", c3)
	if r := ps.waitAgents(t, "r3"); r.GetError() != "" || r.GetAgents()[0].GetState() != "running" {
		t.Fatalf("running read = %+v", r)
	}
}

func (r *sessionRun) finishedNow() bool {
	select {
	case <-r.finished:
		return true
	default:
		return false
	}
}

// TestAgentRequestsAreScopedToTheCallersChildren: another session's child, a
// grandchild and an unknown id are refused with an error in words, for read
// and for stop, and the other session's child keeps running.
// Kills: looking children up by id alone or by project (the other session's
// child is read and stopped), or through all descendants (the grandchild is).
func TestAgentRequestsAreScopedToTheCallersChildren(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	rig.recordDeliveries()
	rig.hangChildren()
	parent, ps := rig.parentRun(t)
	_, os := rig.parentRun(t)

	sendBackground(os, "o1", "theirs")
	theirs := os.waitResult(t, "o1").GetChildSessionId()
	sendBackground(ps, "d1", "mine")
	mine := ps.waitResult(t, "d1").GetChildSessionId()
	child := rig.child(t, 1)
	rig.hello(t, child)
	cs := rig.sessionOf(t, child)
	sendDispatch(cs, "g1", "grand")
	waitUntil(t, "the grandchild", func() bool { return rig.requestCount() >= 3 })
	grand := rig.child(t, 2)
	if grand.parentID != mine || child.parentID != parent.idStr {
		t.Fatalf("setup: grandchild parent %s, child parent %s", grand.parentID, child.parentID)
	}

	for i, sid := range []string{theirs, grand.idStr, "no-such-session", ""} {
		rid, sid := fmt.Sprintf("read-%d", i), sid
		sendReadAgent(ps, rid, sid)
		if r := ps.waitAgents(t, rid); r.GetError() == "" || len(r.GetAgents()) != 0 || r.GetText() != "" {
			t.Errorf("read of %q = %+v, want a refusal", sid, r)
		}
		sid2 := fmt.Sprintf("stop-%d", i)
		sendStopAgent(ps, sid2, sid)
		if r := ps.waitAgents(t, sid2); r.GetError() == "" || len(r.GetAgents()) != 0 {
			t.Errorf("stop of %q = %+v, want a refusal", sid, r)
		}
	}
	if grand.finishedNow() || rig.child(t, 0).finishedNow() {
		t.Error("a refused stop stopped a child")
	}
	// The grandchild is the child's own: the child can read it.
	sendReadAgent(cs, "own", grand.idStr)
	if r := cs.waitAgents(t, "own"); r.GetError() != "" || len(r.GetAgents()) != 1 {
		t.Errorf("a child reading its own child = %+v", r)
	}
}

// TestStopAgentStopsTheChildLikeAParentStop: stop_agent stops the child
// through requestStop (its harness is told to stop), answers stopped, does
// not deliver a [Sub-agent finished] message, leaves a sibling and the
// parent running, and a second stop reports it had already finished.
// Kills: delivering the stopped child's result; stopping the sibling; not
// waiting for the child to end (state still running).
func TestStopAgentStopsTheChildLikeAParentStop(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	got := rig.recordDeliveries()
	rig.hangChildren()
	parent, ps := rig.parentRun(t)

	sendBackground(ps, "d1", "one")
	one := ps.waitResult(t, "d1").GetChildSessionId()
	sendBackground(ps, "d2", "two")
	ps.waitResult(t, "d2")
	c1, c2 := rig.child(t, 0), rig.child(t, 1)
	rig.hello(t, c2) // the sibling reads "running" only once it has said Hello

	sendStopAgent(ps, "s1", one)
	r := ps.waitAgents(t, "s1")
	if r.GetError() != "" || len(r.GetAgents()) != 1 || r.GetAgents()[0].GetState() != "stopped" || !strings.Contains(r.GetText(), "was stopped") {
		t.Fatalf("stop = %+v, want the child stopped", r)
	}
	finishedWithin(t, "the stopped child", c1)
	if rig.sessionOf(t, c1).stopCount() == 0 {
		t.Error("the child's harness was not told to stop")
	}
	if c2.finishedNow() || parent.finishedNow() {
		t.Error("the sibling or the parent ended")
	}
	sendStopAgent(ps, "s2", one)
	if r2 := ps.waitAgents(t, "s2"); r2.GetError() != "" || !strings.Contains(r2.GetText(), "already finished") {
		t.Errorf("second stop = %+v", r2)
	}
	sendListAgents(ps, "l1")
	if l := ps.waitAgents(t, "l1"); len(l.GetAgents()) != 2 || l.GetAgents()[0].GetState() != "stopped" || l.GetAgents()[1].GetState() != "running" {
		t.Errorf("list after stop = %+v", l)
	}
	// Give a wrongly started delivery time to show up.
	waitUntil(t, "the child was snapshotted", func() bool { return rig.runner.agents.list(parent.idStr)[0].snap != nil })
	if d := got(); len(d) != 0 {
		t.Errorf("deliveries after stop_agent = %+v, want none", d)
	}
}

// TestStoppedChildKeepingAWorktreeIsStopped: a child stopped by stop_agent
// that kept its git worktree is reported stopped (not failed), and the
// worktree note is in the text.
// Kills: classifying the state after worktreeOutcome appended its note (the
// exact-match on the stopped error fails: state failed, text empty).
func TestStoppedChildKeepingAWorktreeIsStopped(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	rig.recordDeliveries()
	rig.hangChildren()
	_, ps := rig.parentRun(t)
	sendBackground(ps, "d1", "work")
	id := ps.waitResult(t, "d1").GetChildSessionId()
	child := rig.child(t, 0)
	rig.hello(t, child)
	cs := rig.sessionOf(t, child)
	cs.mu.Lock()
	cs.onStop = func(s *fakeLabSession) {
		s.send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_WorktreeReport{WorktreeReport: &harnessv1.WorktreeReport{
			Path: "/workspace/.huddle/worktrees/kept", Branch: "huddle/kept", Dirty: true}}})
	}
	cs.mu.Unlock()

	sendStopAgent(ps, "s1", id)
	if r := ps.waitAgents(t, "s1"); r.GetError() != "" || r.GetAgents()[0].GetState() != "stopped" {
		t.Fatalf("stop = %+v, want stopped", r)
	}
	waitUntil(t, "the snapshot", func() bool { return rig.runner.agents.find(child.parentID, id).snap != nil })
	sendReadAgent(ps, "r1", id)
	got := ps.waitAgents(t, "r1")
	if info := got.GetAgents()[0]; info.GetState() != "stopped" || info.GetError() != childStoppedError {
		t.Errorf("read info = %+v, want stopped with the plain stopped error", info)
	}
	if !strings.Contains(got.GetText(), "/workspace/.huddle/worktrees/kept") {
		t.Errorf("read text %q does not carry the worktree note", got.GetText())
	}
}

// fillRegistry adds live children (no snapshot) of n filler parents, and
// ended children under owner, as a busy server would hold.
func fillRegistry(g *agentRegistry, parents int, endedUnder string, ended int) {
	for i := 0; i < parents; i++ {
		g.add(fmt.Sprintf("filler-%d", i), &dispatchedChild{id: fmt.Sprintf("live-%d", i), run: &sessionRun{}})
	}
	for i := 0; i < ended; i++ {
		ch := &dispatchedChild{id: fmt.Sprintf("ended-%d", i), run: &sessionRun{}}
		g.add(endedUnder, ch)
		g.setSnapshot(endedUnder, ch, &agentSnapshot{info: &harnessv1.AgentInfo{SessionId: ch.id}})
	}
}

// TestParentBeyondTheOldCapsStillListsAndStopsALiveChild: with more than 256
// parents and more than 64 children registered, a live child of the caller
// is still listed and stopped.
// Kills: evicting by insertion order regardless of liveness (the child is
// refused as not one of the caller's sub-agents).
func TestParentBeyondTheOldCapsStillListsAndStopsALiveChild(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	rig.recordDeliveries()
	rig.hangChildren()
	parent, ps := rig.parentRun(t)
	// The caller registered first, so insertion order would drop it first.
	fillRegistry(&rig.runner.agents, 300, parent.idStr, 100)
	sendBackground(ps, "d1", "work")
	id := ps.waitResult(t, "d1").GetChildSessionId()
	rig.hello(t, rig.child(t, 0)) // "starting" until the harness says Hello
	fillRegistry(&rig.runner.agents, 300, "another-"+parent.idStr, 100)

	sendListAgents(ps, "l1")
	l := ps.waitAgents(t, "l1")
	found := false
	for _, a := range l.GetAgents() {
		found = found || (a.GetSessionId() == id && a.GetState() == "running")
	}
	if !found {
		t.Fatalf("list = %d agents, none is the live child %s", len(l.GetAgents()), id)
	}
	sendStopAgent(ps, "s1", id)
	if r := ps.waitAgents(t, "s1"); r.GetError() != "" || r.GetAgents()[0].GetState() != "stopped" {
		t.Fatalf("stop = %+v, want the live child stopped", r)
	}
}

// TestEvictionDropsEndedSnapshotsOnly: past the per-parent and byte bounds
// only ended snapshots go, the least recently active parent first, and every
// live child stays.
// Kills: evicting live entries; evicting by insertion order.
func TestEvictionDropsEndedSnapshotsOnly(t *testing.T) {
	t.Parallel()
	var g agentRegistry
	for i := 0; i < 500; i++ {
		g.add(fmt.Sprintf("p%d", i), &dispatchedChild{id: fmt.Sprintf("live-%d", i), run: &sessionRun{}})
	}
	for i := 0; i < agentSnapshotsPerParent+10; i++ {
		ch := &dispatchedChild{id: fmt.Sprintf("big-%d", i), run: &sessionRun{}}
		g.add("p0", ch)
		g.setSnapshot("p0", ch, &agentSnapshot{info: &harnessv1.AgentInfo{}})
	}
	if n := g.endedCount(g.byOwner["p0"]); n != agentSnapshotsPerParent {
		t.Errorf("p0 keeps %d ended snapshots, want %d", n, agentSnapshotsPerParent)
	}
	// Six parents with full 16 KiB snapshots overflow the byte bound; p1 is
	// the least recently active.
	text := strings.Repeat("x", agentReadMaxBytes)
	for _, owner := range []string{"p1", "p2", "p3", "p4", "p5", "p6"} {
		for i := 0; i < agentSnapshotsPerParent; i++ {
			ch := &dispatchedChild{id: fmt.Sprintf("%s-e%d", owner, i), run: &sessionRun{}}
			g.add(owner, ch)
			g.setSnapshot(owner, ch, &agentSnapshot{info: &harnessv1.AgentInfo{}, text: text})
		}
	}
	if g.snapBytes > agentSnapshotBytesKept {
		t.Errorf("snapshot bytes %d exceed the bound %d", g.snapBytes, agentSnapshotBytesKept)
	}
	for i := 0; i < 500; i++ {
		if g.find(fmt.Sprintf("p%d", i), fmt.Sprintf("live-%d", i)) == nil {
			t.Fatalf("live child %d was evicted", i)
		}
	}
	if g.endedCount(g.byOwner["p1"]) >= g.endedCount(g.byOwner["p6"]) || g.endedCount(g.byOwner["p6"]) != agentSnapshotsPerParent {
		t.Errorf("p1 (least recently active) kept %d snapshots, p6 %d: want p1 evicted first", g.endedCount(g.byOwner["p1"]), g.endedCount(g.byOwner["p6"]))
	}
}

// TestStoppedMarkSurvivesEviction: the stopped mark is keyed by child id
// outside the snapshots, so a stopped child whose entry was evicted is still
// not delivered, and the mark is cleared once consulted by the watcher.
// Kills: keeping the flag on the evictable entry (false after eviction).
func TestStoppedMarkSurvivesEviction(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	got := rig.recordDeliveries()
	rig.hangChildren()
	parent, ps := rig.parentRun(t)
	sendBackground(ps, "d1", "work")
	id := ps.waitResult(t, "d1").GetChildSessionId()
	sendStopAgent(ps, "s1", id)
	ps.waitAgents(t, "s1")
	waitUntil(t, "the snapshot", func() bool { return rig.runner.agents.find(parent.idStr, id).snap != nil })
	g := &rig.runner.agents
	g.mu.Lock()
	g.dropOldestEnded(parent.idStr)
	g.mu.Unlock()
	if g.find(parent.idStr, id) != nil {
		t.Fatal("setup: the snapshot was not evicted")
	}
	// The watcher cleared the mark after skipping the delivery; setting it
	// again shows the mark needs no registry entry.
	g.mu.Lock()
	g.stopped = map[string]struct{}{id: {}}
	g.mu.Unlock()
	if !g.stoppedByParent(id) {
		t.Error("the stopped mark depends on the evicted entry")
	}
	g.clearStopped(id)
	if g.stoppedByParent(id) {
		t.Error("the stopped mark was not cleared")
	}
	if d := got(); len(d) != 0 {
		t.Errorf("deliveries = %+v, want none for a stopped child", d)
	}
}

// TestChildFinishingAsTheStopArrivesIsDelivered: a stop that lost the race
// with the child's own end (the mark is set, the child ends with its reply)
// does not drop the reply: it is delivered and the mark cleared. A stop that
// finds the child finished says so.
// Kills: skipping delivery on the mark alone.
func TestChildFinishingAsTheStopArrivesIsDelivered(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	got := rig.recordDeliveries()
	behavior, release := rig.replyAfter(t, "natural answer")
	rig.setBehavior(behavior)
	parent, ps := rig.parentRun(t)
	sendBackground(ps, "d1", "work")
	id := ps.waitResult(t, "d1").GetChildSessionId()
	g := &rig.runner.agents
	g.mu.Lock()
	g.stopped = map[string]struct{}{id: {}}
	g.mu.Unlock()
	release()
	d := waitDelivered(t, got, 1)
	if !strings.Contains(d[0].text, "natural answer") {
		t.Errorf("delivery = %q, want the natural answer", d[0].text)
	}
	waitUntil(t, "the mark cleared", func() bool { return !g.stoppedByParent(id) })

	waitUntil(t, "the snapshot", func() bool { return g.find(parent.idStr, id).snap != nil })
	sendStopAgent(ps, "s1", id)
	r := ps.waitAgents(t, "s1")
	if r.GetError() != "" || !strings.Contains(r.GetText(), "already finished") || r.GetAgents()[0].GetState() != "finished" {
		t.Errorf("stop of a finished child = %+v", r)
	}
	if g.stoppedByParent(id) {
		t.Error("a stop of a finished child marked it stopped")
	}
}

// TestStopAgentEndsAPendingBlockingDispatch: stopping a child whose blocking
// dispatch_agent call is still pending ends that call with its usual stopped
// error.
func TestStopAgentEndsAPendingBlockingDispatch(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	got := rig.recordDeliveries()
	rig.hangChildren()
	parent, ps := rig.parentRun(t)
	sendDispatch(ps, "d1", "work")
	waitUntil(t, "the child registered", func() bool { return len(rig.runner.agents.list(parent.idStr)) == 1 })
	id := rig.child(t, 0).idStr
	ps.noResult(t, "d1")
	sendStopAgent(ps, "s1", id)
	if r := ps.waitAgents(t, "s1"); r.GetError() != "" || r.GetAgents()[0].GetState() != "stopped" {
		t.Fatalf("stop = %+v", r)
	}
	res := ps.waitResult(t, "d1")
	if !strings.Contains(res.GetError(), childStoppedError) {
		t.Errorf("dispatch result = %+v, want the stopped error", res)
	}
	waitUntil(t, "the mark cleared", func() bool { return !rig.runner.agents.stoppedByParent(id) })
	if d := got(); len(d) != 0 {
		t.Errorf("deliveries = %+v, want none", d)
	}
}

// TestAgentsHarnessWaitCoversTheStopBound: the harness waits longer than
// the server's stop_agent bound (2 x stopTimeout), or a slow stop would be
// answered by the harness's timeout while the server still stops the child.
func TestAgentsHarnessWaitCoversTheStopBound(t *testing.T) {
	t.Parallel()
	if bound := 2 * defaultLabStopTimeout; agentsHarnessWait <= bound+10*time.Second {
		t.Errorf("harness wait %v does not clearly exceed the stop bound %v", agentsHarnessWait, bound)
	}
}
