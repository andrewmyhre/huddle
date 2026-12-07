package server

import (
	"net/http"
	"strings"
	"sync"
	"testing"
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

// TestDispatchedChildStaysFinished (IMM-3108): a send to a dispatched child is
// refused while its first turn is pending, and after its result is handed to
// the parent it is stopped, still single_reply, and resume and send are
// refused with 409. The parent gets one result and no second prompt.
// Kills: clearing single_reply when the result is handed over; resuming or
// accepting a message for a finished child.
func TestDispatchedChildStaysFinished(t *testing.T) {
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
	release()
	waitUntil(t, "the result in the parent", func() bool { return rig.finishedMessages(t) == 1 })
	waitUntil(t, "the child's run to end", func() bool { return rig.api.runner.activeSession(cid) == nil })
	waitUntil(t, "the child stopped", func() bool { return rig.child(t).Status == SessionStopped })
	if !rig.child(t).SingleReply {
		t.Error("the finished child is no longer single-reply")
	}
	launched := len(rig.launcher.all())
	if rec := rig.resumeConv(t, cid); rec.Code != http.StatusConflict {
		t.Errorf("resume of a finished child = %d: %s, want 409", rec.Code, rec.Body)
	}
	if rec := rig.send(t, cid, "push your branch"); rec.Code != http.StatusConflict {
		t.Errorf("send to a finished child = %d: %s, want 409", rec.Code, rec.Body)
	}
	if n := len(rig.launcher.all()); n != launched {
		t.Errorf("a refused resume or send launched %d harnesses", n-launched)
	}
	if n := rig.finishedMessages(t); n != 1 {
		t.Errorf("the parent holds %d [Sub-agent finished] messages, want 1", n)
	}
	if n := len(rig.ps.promptList()); n != 2 {
		t.Errorf("the parent's harness got %d prompts, want 2 (its task and the one result)", n)
	}
}

// TestBlockingDispatchedChildStaysFinished (IMM-3108): on the blocking
// dispatch_agent path the parent gets the result as the call's answer, and the
// child stays stopped and single_reply; resume and send are refused with 409.
// Kills: clearing single_reply when a blocking result is handed over.
func TestBlockingDispatchedChildStaysFinished(t *testing.T) {
	t.Parallel()
	rig := newDispatchAPIRig(t, nil)
	sendDispatch(rig.ps, "d1", "work")
	if res := rig.ps.waitResult(t, "d1"); res.GetError() != "" {
		t.Fatalf("blocking dispatch error: %s", res.GetError())
	}
	cid := uuidString(rig.child(t).ID)
	waitUntil(t, "the child's run to end", func() bool { return rig.api.runner.activeSession(cid) == nil })
	waitUntil(t, "the child stopped", func() bool { return rig.child(t).Status == SessionStopped })
	if !rig.child(t).SingleReply {
		t.Error("the finished child is no longer single-reply")
	}
	launched := len(rig.launcher.all())
	if rec := rig.resumeConv(t, cid); rec.Code != http.StatusConflict {
		t.Errorf("resume of a finished child = %d: %s, want 409", rec.Code, rec.Body)
	}
	if rec := rig.send(t, cid, "more"); rec.Code != http.StatusConflict {
		t.Errorf("send to a finished child = %d: %s, want 409", rec.Code, rec.Body)
	}
	if n := len(rig.launcher.all()); n != launched {
		t.Errorf("a refused resume or send launched %d harnesses", n-launched)
	}
}
