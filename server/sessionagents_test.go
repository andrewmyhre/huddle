package server

import (
	"context"
	"fmt"
	"strings"
	"testing"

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

	sendListAgents(ps, "l1")
	got := ps.waitAgents(t, "l1")
	if got.GetError() != "" || len(got.GetAgents()) != 2 {
		t.Fatalf("list = %+v, want the two own children", got)
	}
	a, b := got.GetAgents()[0], got.GetAgents()[1]
	if a.GetSessionId() != done.idStr || a.GetState() != "finished" || a.GetBackground() || a.GetTitle() != "researcher" || a.GetStartedUnixMs() == 0 {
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
// parent running, and a second stop reports it had already ended.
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
	if r2 := ps.waitAgents(t, "s2"); r2.GetError() != "" || !strings.Contains(r2.GetText(), "already ended") {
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
