package server

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// The detach handshake (IMM-3096): the harness settles an interrupted call at
// once and keeps its request id until the server answers the detach with
// DispatchResult.detached. Whatever order the detach and the child's end fall
// in, the child's result reaches the parent once, as a prompt.

// results are every DispatchResult sent to the session for request id.
func (s *fakeLabSession) results(id string) []*harnessv1.DispatchResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*harnessv1.DispatchResult
	for _, r := range s.dispatched {
		if r.GetRequestId() == id {
			out = append(out, r)
		}
	}
	return out
}

func (s *fakeLabSession) acks(id string) int {
	n := 0
	for _, r := range s.results(id) {
		if r.GetDetached() {
			n++
		}
	}
	return n
}

// TestDetachAfterTheBlockingResultWasSentStillDelivers: the child finished and
// its blocking result went out, then the detach arrives (the harness had
// settled the call before the result reached it, so it dropped it). The
// result reaches the parent as a prompt, the detach is answered, and a repeat
// of the detach is answered again without a second delivery.
// Kills: ignoring a detach for a request that is gone (no delivery, no ack);
// no delivered flag (two deliveries).
func TestDetachAfterTheBlockingResultWasSentStillDelivers(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	got := rig.recordDeliveries()
	_, ps := rig.parentRun(t)
	rig.setBehavior(rig.reply("the real answer"))

	sendDispatch(ps, "d1", "work")
	if res := ps.waitResult(t, "d1"); res.GetText() != "the real answer" {
		t.Fatalf("result = %+v", res)
	}
	sendDispatchDetach(ps, "d1")
	d := waitDelivered(t, got, 1)[0]
	if !strings.Contains(d.text, "ended: completed.") || !strings.Contains(d.text, "the real answer") {
		t.Fatalf("delivery = %+v", d)
	}
	waitUntil(t, "the detach's ack", func() bool { return ps.acks("d1") == 1 })
	sendDispatchDetach(ps, "d1")
	waitUntil(t, "the repeat's ack", func() bool { return ps.acks("d1") == 2 })
	time.Sleep(50 * time.Millisecond)
	if n := len(got()); n != 1 {
		t.Fatalf("%d deliveries, want 1", n)
	}
}

// TestDetachOfAnUnknownRequestIsAnswered: nothing is delivered or stopped, but
// the harness, which keeps the id until the answer, gets one.
func TestDetachOfAnUnknownRequestIsAnswered(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	got := rig.recordDeliveries()
	parent, ps := rig.parentRun(t)
	if parent.detachDispatch(ps, "never-sent") {
		t.Error("detachDispatch reported a request not in flight")
	}
	waitUntil(t, "the ack", func() bool { return ps.acks("never-sent") == 1 })
	time.Sleep(30 * time.Millisecond)
	if len(got()) != 0 || rig.requestCount() != 0 {
		t.Fatalf("a delivery or a launch for a request that never was: %+v", got())
	}
}

// TestFinishDispatchAnswersADetachedRequestWithTheAck: once a detach reached a
// request in flight, serveDispatch's end sends the ack, never the blocking
// result, and the child's own result (not a slot error that replaced it) is
// what reaches the parent. The check and the table's removal are one section,
// so a detach after it finds the remembered result instead.
// Kills: sending the blocking result of a detached request (out is res);
// delivering the slot error instead of the child's result.
func TestFinishDispatchAnswersADetachedRequestWithTheAck(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	got := rig.recordDeliveries()
	parent, ps := rig.parentRun(t)
	add := func(id string) {
		parent.mu.Lock()
		defer parent.mu.Unlock()
		if parent.dispatching == nil {
			parent.dispatching = map[string]*dispatchCall{}
		}
		parent.dispatching[id] = &dispatchCall{cancelC: make(chan struct{}), detachC: make(chan struct{}),
			childID: "kid", title: "researcher", final: &harnessv1.DispatchResult{Text: "real"}}
	}
	slotErr := func(id string) *harnessv1.DispatchResult {
		return &harnessv1.DispatchResult{RequestId: id, Error: "your turn ended before the sub-agent finished, so its result cannot be used"}
	}

	// Detached while in flight: ack, and the child's result to deliver.
	add("a")
	if !parent.detachDispatch(ps, "a") {
		t.Fatal("a request in flight was not detached")
	}
	out, deliver := parent.finishDispatch("a", slotErr("a"))
	if !out.GetDetached() || out.GetError() != "" || out.GetRequestId() != "a" {
		t.Fatalf("answer = %+v, want the detach's ack", out)
	}
	if deliver == nil || deliver.childID != "kid" || !strings.Contains(deliver.text, "real") || strings.Contains(deliver.text, "your turn ended") {
		t.Fatalf("delivery = %+v, want the child's own result", deliver)
	}

	// Not detached when it ended: the result goes out and is remembered, and a
	// detach that arrives afterwards delivers it (once).
	add("b")
	out, deliver = parent.finishDispatch("b", &harnessv1.DispatchResult{RequestId: "b", Text: "sent"})
	if out.GetDetached() || out.GetText() != "sent" || deliver != nil {
		t.Fatalf("answer = %+v, delivery %+v, want the blocking result and no delivery", out, deliver)
	}
	if parent.detachDispatch(ps, "b") {
		t.Error("a finished request reported as in flight")
	}
	d := waitDelivered(t, got, 1)[0]
	if !strings.Contains(d.text, "real") {
		t.Fatalf("delivery = %+v", d)
	}
	waitUntil(t, "the ack", func() bool { return ps.acks("b") == 1 })
	parent.detachDispatch(ps, "b")
	waitUntil(t, "the repeat's ack", func() bool { return ps.acks("b") == 2 })
	time.Sleep(30 * time.Millisecond)
	if n := len(got()); n != 1 {
		t.Fatalf("%d deliveries, want 1", n)
	}
}

// TestDetachRacesTheChildsFinish: the detach is sent at once, a little before
// or after the child finishes, so the select in waitForChild, the check before
// the blocking send and the remembered result each get their turn. Every run
// ends the same way: the detach is answered, and exactly one delivery of the
// child's result reaches the parent, never none and never two.
// Kills: a detach that loses to child.finished delivering nothing; a
// blocking send that ignores a detach.
func TestDetachRacesTheChildsFinish(t *testing.T) {
	t.Parallel()
	for i := 0; i < 30; i++ {
		i := i
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			rig := newDispatchRig(t)
			got := rig.recordDeliveries()
			_, ps := rig.parentRun(t)
			rig.setBehavior(rig.reply("raced answer"))
			sendDispatch(ps, "d1", "work")
			time.Sleep(time.Duration(i%6) * 500 * time.Microsecond)
			sendDispatchDetach(ps, "d1")
			waitUntil(t, "the ack", func() bool { return ps.acks("d1") >= 1 })
			d := waitDelivered(t, got, 1)[0]
			if !strings.Contains(d.text, "raced answer") {
				t.Fatalf("delivery = %+v", d)
			}
			time.Sleep(30 * time.Millisecond)
			if n := len(got()); n != 1 {
				t.Fatalf("%d deliveries, want exactly 1", n)
			}
		})
	}
}

// TestSingleReplyDetachAckSaysStopped: the child of a single-reply session is
// stopped, and the ack says so rather than that it continues.
func TestSingleReplyDetachAckSaysStopped(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	got := rig.recordDeliveries()
	_, ps := rig.parentRun(t)
	rig.hangChildren()
	sendDispatch(ps, "d1", "middle")
	mid := rig.child(t, 0)
	rig.hello(t, mid)
	ms := rig.sessionOf(t, mid)
	sendDispatch(ms, "b2", "grandchild")
	gc := rig.child(t, 1)
	rig.hello(t, gc)
	sendDispatchDetach(ms, "b2")
	finishedWithin(t, "the grandchild", gc)
	waitUntil(t, "the ack", func() bool { return ms.acks("b2") == 1 })
	ack := ms.results("b2")
	if text := ack[len(ack)-1].GetText(); !strings.Contains(text, "was stopped") || strings.Contains(text, "continues") {
		t.Errorf("ack text = %q, want it to say the sub-agent was stopped", text)
	}
	time.Sleep(30 * time.Millisecond)
	if n := len(got()); n != 0 {
		t.Errorf("%d deliveries, want none: a single-reply session cannot receive one", n)
	}
}

// TestDeliverSubagentResultStopsOnceTheRunTookIt: the run took the message and
// the context ended before its answer: the message may be in, so it is not sent
// again.
// Kills: ignoring sendTaken's taken flag (the error is returned and the
// caller's retry sends the message a second time).
func TestDeliverSubagentResultStopsOnceTheRunTookIt(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	pid := uuidString(id)
	run := &sessionRun{promptReq: make(chan labPromptReq), finished: make(chan struct{})}
	rig.api.runner.mu.Lock()
	rig.api.runner.active[pid] = run
	rig.api.runner.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var taken atomic.Int32
	go func() {
		<-run.promptReq
		taken.Add(1)
		cancel() // the run has the message and never answers in time
	}()
	if err := rig.api.deliverSubagentResult(ctx, pid, "kid", "[Sub-agent finished] x"); err != nil {
		t.Fatalf("deliverSubagentResult = %v, want nil: the run took the message", err)
	}
	if n := taken.Load(); n != 1 {
		t.Fatalf("the run took the message %d times, want 1", n)
	}
}

// TestSubagentResultResumeKeepsTheParentsAuthor: the resume a sub-agent's
// result causes stores the message under "subagent:<id>", but the run's
// person for built-in MCP calls stays the parent's author. A person's resume
// still sets it to that person.
func TestSubagentResultResumeKeepsTheParentsAuthor(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	owner := rig.messages(t, c.ID)[0].CreatedBy
	rig.endIdle(t, c.ID, 0)
	if err := rig.api.deliverSubagentResult(context.Background(), c.ID, "kid-1", "[Sub-agent finished] \"x\" (session kid-1) ended: completed.\n\ndone"); err != nil {
		t.Fatal(err)
	}
	rig.waitTurns(t, c.ID, 2)
	run := rig.api.runner.activeSession(c.ID)
	if run == nil {
		t.Fatal("the parent has no live run after the resume")
	}
	if run.firstBy != "subagent:kid-1" {
		t.Errorf("firstBy = %q, want the sub-agent (it authors the first message)", run.firstBy)
	}
	if run.starter != owner || owner == "" {
		t.Errorf("starter = %q, want the parent's author %q", run.starter, owner)
	}
}

// TestValidSubjectRefusesASubagent: a person's id is never a sub-agent's.
func TestValidSubjectRefusesASubagent(t *testing.T) {
	t.Parallel()
	if validSubject("subagent:abc") {
		t.Error("validSubject accepted a subagent: subject")
	}
	if !validSubject("user-1") {
		t.Error("validSubject refused an ordinary subject")
	}
}
