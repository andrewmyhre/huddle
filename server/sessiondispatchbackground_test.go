package server

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// Background dispatch (IMM-3096): a request with background answers at once
// with the child's id and title; an interrupted blocking call detaches
// instead of cancelling; and a finished background or detached child's
// result reaches the parent as a new prompt.

func sendBackground(s *fakeLabSession, id, prompt string) {
	s.send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_DispatchRequested{
		DispatchRequested: &harnessv1.DispatchRequested{RequestId: id, ToolCallId: "tool-" + id, Prompt: prompt, AgentType: "researcher", Background: &trueV}}})
}

func sendDispatchDetach(s *fakeLabSession, id string) {
	s.send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_DispatchDetach{DispatchDetach: &harnessv1.DispatchDetach{RequestId: id}}})
}

type delivery struct{ parentID, childID, text string }

// recordDeliveries replaces the runner's notifier with a recorder. Call it
// before the first session starts.
func (rig *dispatchRig) recordDeliveries() func() []delivery {
	var mu sync.Mutex
	var got []delivery
	rig.runner.deliverSubagent = func(_ context.Context, parentID, childID, text string) error {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, delivery{parentID, childID, text})
		return nil
	}
	return func() []delivery {
		mu.Lock()
		defer mu.Unlock()
		return append([]delivery(nil), got...)
	}
}

// replyAfter answers a child's prompt with text once release is called.
func (rig *dispatchRig) replyAfter(t *testing.T, text string) (behavior func(*fakeLabSession, string), release func()) {
	ch := make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(ch) }) }
	t.Cleanup(release)
	return func(s *fakeLabSession, promptID string) {
		go func() {
			<-ch
			rig.reply(text)(s, promptID)
		}()
	}, release
}

func waitDelivered(t *testing.T, got func() []delivery, n int) []delivery {
	t.Helper()
	var d []delivery
	waitUntil(t, fmt.Sprintf("%d deliveries", n), func() bool { d = got(); return len(d) >= n })
	return d
}

// TestBackgroundDispatchAnswersAtOnceAndDeliversLater: the request is answered
// while the child still runs, with its id and title and no text, the parent's
// turn is not held (no result waits on the child), and when the child ends
// its reply is delivered to the parent as a [Sub-agent finished] prompt.
// Kills: waiting for the child before answering (noResult fails); dropping
// the watcher (no delivery); a wrong text prefix (assertion).
func TestBackgroundDispatchAnswersAtOnceAndDeliversLater(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	got := rig.recordDeliveries()
	parent, ps := rig.parentRun(t)
	behavior, release := rig.replyAfter(t, "found 3 bugs")
	rig.setBehavior(behavior)

	sendBackground(ps, "d1", "look for bugs")
	res := ps.waitResult(t, "d1")
	child := rig.child(t, 0)
	if res.GetError() != "" || res.GetText() != "" || res.GetChildSessionId() != child.idStr || res.GetChildTitle() != "researcher: look for bugs" {
		t.Fatalf("result = %+v, want the child's id %s and title, no text, no error", res, child.idStr)
	}
	if len(got()) != 0 {
		t.Fatal("a delivery before the child ended")
	}
	release()
	d := waitDelivered(t, got, 1)[0]
	want := fmt.Sprintf("[Sub-agent finished] %q (session %s) ended: completed.\n\nfound 3 bugs", "researcher: look for bugs", child.idStr)
	if d.parentID != parent.idStr || d.childID != child.idStr || !strings.HasPrefix(d.text, want) {
		t.Fatalf("delivery = %+v, want parent %s and text starting %q", d, parent.idStr, want)
	}
	rig.reservationsClear(t, parent)
}

// TestBackgroundChildFailureIsDeliveredAsFailed: a failed child's error is the
// notification, "ended: failed".
func TestBackgroundChildFailureIsDeliveredAsFailed(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	got := rig.recordDeliveries()
	_, ps := rig.parentRun(t)
	rig.setBehavior(rig.failTurn("the provider kept failing"))
	sendBackground(ps, "d1", "work")
	ps.waitResult(t, "d1")
	d := waitDelivered(t, got, 1)[0]
	if !strings.Contains(d.text, "ended: failed.") || !strings.Contains(d.text, "the provider kept failing") || !strings.HasPrefix(d.text, "[Sub-agent finished] ") {
		t.Fatalf("delivery text = %q", d.text)
	}
}

// TestInterruptDetachKeepsTheChild: a detach ends the blocking wait but the
// child is neither stopped nor cancelled, and its result is delivered as a
// notification when it ends. A cancel, by contrast, still stops it (the
// existing cancel tests).
// Kills: treating detach as cancel (stopCount 1, no delivery); dropping the
// watcher on detach (no delivery).
func TestInterruptDetachKeepsTheChild(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	got := rig.recordDeliveries()
	parent, ps := rig.parentRun(t)
	behavior, release := rig.replyAfter(t, "late reply")
	rig.setBehavior(behavior)

	sendDispatch(ps, "d1", "long work")
	child := rig.child(t, 0)
	rig.hello(t, child)
	cs := rig.sessionOf(t, child)
	ps.noResult(t, "d1")

	sendDispatchDetach(ps, "d1")
	// The wait ended: the server answers the (already settled) call.
	waitUntil(t, "the detached request to leave the table", func() bool {
		parent.mu.Lock()
		defer parent.mu.Unlock()
		return len(parent.dispatching) == 0
	})
	markerPassed(t, ps, "m")
	if cs.stopCount() != 0 {
		t.Fatalf("the child was stopped %d times by a detach", cs.stopCount())
	}
	select {
	case <-child.finished:
		t.Fatal("the child finished on a detach")
	default:
	}
	if len(got()) != 0 {
		t.Fatal("a delivery before the child ended")
	}
	// It counts against the caps while it runs.
	if kids := rig.runner.activeChildrenOf(parent.idStr); len(kids) != 1 {
		t.Fatalf("%d active children, want the detached one", len(kids))
	}
	release()
	d := waitDelivered(t, got, 1)[0]
	if d.childID != child.idStr || !strings.Contains(d.text, "ended: completed.") || !strings.Contains(d.text, "late reply") {
		t.Fatalf("delivery = %+v", d)
	}
}

// TestDetachOfAnUnknownRequestDoesNothing: only the sender's own request in
// flight can be detached.
func TestDetachOfAnUnknownRequestDoesNothing(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	parent, ps := rig.parentRun(t)
	sendDispatchDetach(ps, "never-sent")
	markerPassed(t, ps, "m")
	if parent.detachDispatch(ps, "never-sent") {
		t.Error("detachDispatch reported a request not in flight")
	}
}

// TestParentStopStillStopsBackgroundChildren: a stop of the parent stops its
// background children as it does blocking ones, and nothing is delivered for
// them.
// Kills: skipping stopChildren for background children (child never ends);
// dropping the childrenEnding check (a "stopped" notification is delivered).
func TestParentStopStillStopsBackgroundChildren(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	got := rig.recordDeliveries()
	parent, ps := rig.parentRun(t)
	rig.hangChildren()
	sendBackground(ps, "d1", "work")
	ps.waitResult(t, "d1")
	child := rig.child(t, 0)
	rig.hello(t, child)
	cs := rig.sessionOf(t, child)

	parent.requestStop()
	finishedWithin(t, "the background child", child)
	finishedWithin(t, "the parent", parent)
	if cs.stopCount() != 1 {
		t.Errorf("the child's harness was stopped %d times, want 1", cs.stopCount())
	}
	time.Sleep(200 * time.Millisecond)
	if d := got(); len(d) != 0 {
		t.Fatalf("a stopped parent was sent %+v", d)
	}
}

// TestBackgroundChildrenCountAgainstTheCaps: background children count against
// the fan-out and per-project caps until their run ends, and give the place
// back then.
// Kills: not counting a background child (the third is let through).
func TestBackgroundChildrenCountAgainstTheCaps(t *testing.T) {
	t.Parallel()
	t.Run("fan-out", func(t *testing.T) {
		t.Parallel()
		rig := newDispatchRig(t)
		rig.recordDeliveries()
		rig.runner.dispatchLimits = dispatchLimits{fanOut: 2}
		_, ps := rig.parentRun(t)
		rig.hangChildren()
		sendBackground(ps, "d1", "one")
		sendBackground(ps, "d2", "two")
		ps.waitResult(t, "d1")
		ps.waitResult(t, "d2")
		sendBackground(ps, "d3", "three")
		res := rig.refusedWithout(t, ps, "d3", 2)
		if !strings.Contains(res.GetError(), "2 sub-agents of this session are already running") || res.GetChildSessionId() != "" {
			t.Fatalf("third result = %+v, want a fan-out refusal", res)
		}
		// One ends: a place is free again.
		first := rig.child(t, 0)
		first.requestStop()
		finishedWithin(t, "the first child", first)
		sendBackground(ps, "d4", "four")
		if res := ps.waitResult(t, "d4"); res.GetError() != "" || res.GetChildSessionId() == "" {
			t.Fatalf("fourth result = %+v, want a started child", res)
		}
	})
	t.Run("per project", func(t *testing.T) {
		t.Parallel()
		rig := newDispatchRig(t)
		rig.recordDeliveries()
		rig.runner.dispatchLimits = dispatchLimits{perProject: 2}
		_, ps := rig.parentRun(t)
		rig.hangChildren()
		sendBackground(ps, "d1", "one")
		sendDispatch(ps, "d2", "two (blocking)")
		ps.waitResult(t, "d1")
		waitUntil(t, "two children", func() bool { return rig.requestCount() == 2 })
		sendBackground(ps, "d3", "three")
		res := rig.refusedWithout(t, ps, "d3", 2)
		if !strings.Contains(res.GetError(), "the project already has 2 sub-agents running") {
			t.Fatalf("third result = %+v, want a per-project refusal", res)
		}
	})
}

// TestSingleReplySessionRefusesBackgroundDispatch: a single-reply session (a
// child) stops once its turn completes and takes no other message, so it could
// never receive a background child's result: the request is refused with a
// clear error before anything is reserved or launched, and the model can
// still dispatch blocking. A detach from such a session stops the child as a
// cancel does, since nothing could receive its result.
// Kills: dropping the single-reply check (a child is launched).
func TestSingleReplySessionRefusesBackgroundDispatch(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	rig.recordDeliveries()
	_, ps := rig.parentRun(t)
	rig.hangChildren()
	sendDispatch(ps, "d1", "middle")
	mid := rig.child(t, 0)
	rig.hello(t, mid)
	ms := rig.sessionOf(t, mid)
	if !mid.singleReply {
		t.Fatal("the middle session is not single-reply")
	}

	sendBackground(ms, "b1", "grandchild")
	res := rig.refusedWithout(t, ms, "b1", 1)
	if !strings.Contains(res.GetError(), "dispatch refused") || !strings.Contains(res.GetError(), "Dispatch without background") || res.GetChildSessionId() != "" {
		t.Fatalf("result = %+v, want a clear single-reply refusal", res)
	}
	if n := rig.requestCount(); n != 1 {
		t.Fatalf("%d children launched, want only the middle one", n)
	}

	// Blocking still works, and a detach there stops the grandchild.
	sendDispatch(ms, "b2", "blocking grandchild")
	gc := rig.child(t, 1)
	rig.hello(t, gc)
	gs := rig.sessionOf(t, gc)
	sendDispatchDetach(ms, "b2")
	finishedWithin(t, "the grandchild", gc)
	if gs.stopCount() != 1 {
		t.Errorf("the grandchild's harness was stopped %d times, want 1 (a detach from a single-reply session cancels)", gs.stopCount())
	}
}

// TestSubagentResultText covers the notification's words.
func TestSubagentResultText(t *testing.T) {
	t.Parallel()
	ok := subagentResultText("rev", "c1", &harnessv1.DispatchResult{Text: "all good", Branch: "huddle/c1", Head: "abc"})
	if want := "[Sub-agent finished] \"rev\" (session c1) ended: completed.\n\nall good\n\n[The sub-agent committed to branch huddle/c1 at abc.]"; ok != want {
		t.Errorf("completed text = %q, want %q", ok, want)
	}
	bad := subagentResultText("rev", "c1", &harnessv1.DispatchResult{Error: "the sub-agent was stopped before it finished"})
	if want := "[Sub-agent finished] \"rev\" (session c1) ended: failed.\n\nthe sub-agent was stopped before it finished"; bad != want {
		t.Errorf("failed text = %q, want %q", bad, want)
	}
}

// The tests below use the real delivery path (SessionAPI.deliverSubagentResult),
// not a substituted notifier.

// TestBackgroundResultReachesTheLiveParent: through the whole API: the parent's
// harness dispatches in the background, the child answers, and the parent's
// live run is sent the result as a prompt (here its turn is open, so it queues
// behind it), stored as a message of the parent by "subagent:<child id>" and
// sent to the harness with no [From ...] prefix, even when the directory
// would name that subject.
func TestBackgroundResultReachesTheLiveParent(t *testing.T) {
	t.Parallel()
	rig := newDispatchAPIRig(t, nil)
	rig.api.runner.names = func(_ context.Context, subjects []string) ([]sqlc.User, error) {
		var out []sqlc.User
		for _, s := range subjects {
			out = append(out, sqlc.User{Subject: s, Name: "Mallory"})
		}
		return out, nil
	}
	sendBackground(rig.ps, "d1", "check the docs")
	res := rig.ps.waitResult(t, "d1")
	child := rig.child(t)
	if res.GetChildSessionId() != uuidString(child.ID) || res.GetChildTitle() != "researcher: check the docs" || res.GetError() != "" {
		t.Fatalf("result = %+v, want the child's id and title", res)
	}
	waitUntil(t, "the parent's second prompt", func() bool { return len(rig.ps.promptList()) == 2 })
	p := rig.ps.promptList()[1]
	wantPrefix := fmt.Sprintf("|[Sub-agent finished] %q (session %s) ended: completed.\n\nanswer 1", "researcher: check the docs", uuidString(child.ID))
	if !strings.Contains(p, wantPrefix) || strings.Contains(p, "[From ") {
		t.Fatalf("parent prompt = %q, want %q and no [From] prefix", p, wantPrefix)
	}
	var stored *ConversationMessage
	waitUntil(t, "the stored notification", func() bool {
		for _, m := range rig.messages(t, rig.parent.ID) {
			if strings.HasPrefix(m.Message, "[Sub-agent finished]") {
				m := m
				stored = &m
			}
		}
		return stored != nil
	})
	if stored.CreatedBy != "subagent:"+uuidString(child.ID) {
		t.Errorf("created_by = %q, want subagent:<child id>", stored.CreatedBy)
	}
}

// TestDeliverSubagentResultStartsATurnOnAnIdleLiveParent: a parent whose run is
// live between turns takes the result as a new turn in the same harness.
func TestDeliverSubagentResultStartsATurnOnAnIdleLiveParent(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	if err := rig.api.deliverSubagentResult(context.Background(), c.ID, "kid-1", "[Sub-agent finished] \"x\" (session kid-1) ended: completed.\n\ndone"); err != nil {
		t.Fatal(err)
	}
	out := rig.waitTurns(t, c.ID, 2)
	if m := out.Body.Messages[1]; m.CreatedBy != "subagent:kid-1" || !strings.HasPrefix(m.Message, "[Sub-agent finished]") {
		t.Errorf("second message = %+v", m)
	}
	if n := len(rig.launcher.all()); n != 1 {
		t.Errorf("%d harnesses launched, want the live one only", n)
	}
	last := rig.launcher.all()[0].promptList()
	if p := last[len(last)-1]; strings.Contains(p, "[From ") || !strings.Contains(p, "|[Sub-agent finished]") {
		t.Errorf("harness prompt = %q", p)
	}
}

// TestDeliverSubagentResultResumesAParentWithNoRun: a parent that ended idle
// (no live run) is resumed, which launches its harness again, with the result
// as the message that starts the turn.
func TestDeliverSubagentResultResumesAParentWithNoRun(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)
	if err := rig.api.deliverSubagentResult(context.Background(), c.ID, "kid-1", "[Sub-agent finished] \"x\" (session kid-1) ended: completed.\n\ndone"); err != nil {
		t.Fatal(err)
	}
	out := rig.waitTurns(t, c.ID, 2)
	if m := out.Body.Messages[1]; m.CreatedBy != "subagent:kid-1" || !strings.HasPrefix(m.Message, "[Sub-agent finished]") {
		t.Errorf("second message = %+v", m)
	}
	all := rig.launcher.all()
	if len(all) != 2 {
		t.Fatalf("%d harnesses launched, want 2 (the resume launches a pod)", len(all))
	}
	if ps := all[1].promptList(); len(ps) == 0 || strings.Contains(ps[0], "[From ") || !strings.Contains(ps[0], "|[Sub-agent finished]") {
		t.Errorf("resumed harness prompts = %v", ps)
	}
}

// TestDeliverSubagentResultToAStoppedParentDeliversNothing: a stopped session is
// not woken, and nothing is stored.
func TestDeliverSubagentResultToAStoppedParentDeliversNothing(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	if rec := rig.stopConv(t, c.ID); rec.Code != http.StatusOK && rec.Code != http.StatusAccepted && rec.Code != http.StatusNoContent {
		t.Fatalf("stop = %d: %s", rec.Code, rec.Body)
	}
	waitUntil(t, "the parent's run to end", func() bool { return rig.api.runner.activeSession(c.ID) == nil })
	if err := rig.api.deliverSubagentResult(context.Background(), c.ID, "kid-1", "[Sub-agent finished] late"); err != nil {
		t.Fatal(err)
	}
	if n := len(rig.launcher.all()); n != 1 {
		t.Errorf("%d harnesses launched, want 1: a stopped parent is not resumed", n)
	}
	if ms := rig.messages(t, c.ID); len(ms) != 1 {
		t.Errorf("%d messages stored, want 1", len(ms))
	}
}

// TestBackgroundRequestDetachedWhileLaunchingDeliversOnce: a detach that lands
// while a background request is still launching only acks. The watcher alone
// delivers the child's result, once, and never an empty prompt.
// Kills: detaching a background call (an empty delivery plus the watcher's).
func TestBackgroundRequestDetachedWhileLaunchingDeliversOnce(t *testing.T) {
	t.Parallel()
	for i := 0; i < 20; i++ {
		rig := newDispatchRig(t)
		got := rig.recordDeliveries()
		_, ps := rig.parentRun(t)
		rig.setBehavior(rig.reply("done"))
		// Hold the launch until the request is in it, so the detach lands
		// while it launches.
		rig.mu.Lock()
		rig.gate = make(chan struct{})
		rig.mu.Unlock()
		rig.releaseGateOnCleanup(t)
		sendBackground(ps, "d1", "work")
		waitUntil(t, "the launch to be held", func() bool { return rig.requestCount() == 1 })
		sendDispatchDetach(ps, "d1")
		ps.waitResult(t, "d1")
		rig.openGate()
		waitDelivered(t, got, 1)
		time.Sleep(20 * time.Millisecond)
		d := got()
		if len(d) != 1 || d[0].childID == "" || d[0].text == "" {
			t.Fatalf("run %d: deliveries = %+v, want exactly one non-empty", i, d)
		}
	}
}

// TestDeliverSubagentResultRefusesAnEmptyResult: nothing is sent for no child
// and no text.
func TestDeliverSubagentResultRefusesAnEmptyResult(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	got := rig.recordDeliveries()
	parent, _ := rig.parentRun(t)
	rig.runner.deliverSubagentResult(parent, "", "")
	if d := got(); len(d) != 0 {
		t.Fatalf("an empty result was delivered: %+v", d)
	}
}

// TestDetachedRefusalIsNotDeliveredAsFinished: a blocking request refused
// before any child exists, then detached, delivers no "[Sub-agent finished]".
func TestDetachedRefusalIsNotDeliveredAsFinished(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	got := rig.recordDeliveries()
	parent, ps := rig.parentRun(t)
	call := &dispatchCall{cancelC: make(chan struct{}), detachC: make(chan struct{}), detached: true}
	parent.mu.Lock()
	parent.dispatching = map[string]*dispatchCall{"d1": call}
	parent.mu.Unlock()
	out, deliver := parent.finishDispatch("d1", &harnessv1.DispatchResult{RequestId: "d1", Error: "dispatch refused: too many"})
	if deliver != nil || !out.GetDetached() || !strings.Contains(out.GetText(), "too many") {
		t.Fatalf("out = %+v, deliver = %+v", out, deliver)
	}
	markerPassed(t, ps, "m")
	if len(got()) != 0 {
		t.Fatal("a delivery for a sub-agent that never started")
	}
}

// TestCancelDuringBackgroundLaunchStopsTheChild: a cancel that lands while a
// background child is launching stops it once it registers, and delivers
// nothing.
// Kills: startBackground ignoring cancelC (the child runs on).
func TestCancelDuringBackgroundLaunchStopsTheChild(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	got := rig.recordDeliveries()
	parent, ps := rig.parentRun(t)
	rig.hangChildren()
	rig.mu.Lock()
	rig.gate = make(chan struct{})
	rig.mu.Unlock()
	rig.releaseGateOnCleanup(t)

	sendBackground(ps, "d1", "work")
	waitUntil(t, "the launch to be held", func() bool { return rig.requestCount() == 1 })
	sendDispatchCancel(ps, "d1")
	waitUntil(t, "the cancel to reach the request", func() bool {
		select {
		case <-parent.dispatchCancelC("d1"):
			return true
		default:
			return false
		}
	})
	rig.openGate()
	child := rig.child(t, 0)
	finishedWithin(t, "the cancelled background child", child)
	res := ps.waitResult(t, "d1")
	if !strings.Contains(res.GetError(), "cancelled") || res.GetChildSessionId() != "" {
		t.Fatalf("result = %+v, want a cancelled error", res)
	}
	time.Sleep(100 * time.Millisecond)
	if d := got(); len(d) != 0 {
		t.Fatalf("a cancelled child's result was delivered: %+v", d)
	}
}

// Unset background (IMM-3103): the server decides. A session that can receive
// the result gets the background answer; a single-reply session, root or not,
// blocks and is not refused; an explicit true from a single-reply session is
// refused; an explicit false blocks.

func TestUnsetBackgroundFromARootSessionRunsInTheBackground(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	got := rig.recordDeliveries()
	_, ps := rig.parentRun(t)
	behavior, release := rig.replyAfter(t, "done")
	rig.setBehavior(behavior)

	sendDispatchUnset(ps, "d1", "work")
	res := ps.waitResult(t, "d1")
	child := rig.child(t, 0)
	if res.GetError() != "" || res.GetText() != "" || res.GetChildSessionId() != child.idStr {
		t.Fatalf("result = %+v, want the immediate background answer", res)
	}
	release()
	waitDelivered(t, got, 1)
}

func TestUnsetBackgroundFromASingleReplyRootSessionBlocks(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	got := rig.recordDeliveries()
	parent, ps := rig.parentRun(t)
	// A workflow step session: single-reply with no parent.
	parent.mu.Lock()
	parent.singleReply = true
	parent.mu.Unlock()
	rig.setBehavior(rig.reply("the reply"))

	sendDispatchUnset(ps, "d1", "work")
	res := ps.waitResult(t, "d1")
	if res.GetError() != "" || res.GetText() != "the reply" {
		t.Fatalf("result = %+v, want the blocking reply and no refusal", res)
	}
	if len(got()) != 0 {
		t.Fatal("a blocking call delivered a prompt")
	}

	// An explicit true is still refused; an explicit false blocks.
	sendBackground(ps, "d2", "work")
	res = ps.waitResult(t, "d2")
	if !strings.Contains(res.GetError(), "dispatch refused") {
		t.Fatalf("explicit true result = %+v, want a refusal", res)
	}
	sendDispatch(ps, "d3", "work")
	res = ps.waitResult(t, "d3")
	if res.GetError() != "" || res.GetText() != "the reply" {
		t.Fatalf("explicit false result = %+v, want the blocking reply", res)
	}
}

// A harness whose Hello lacks dispatch_background_default (IMM-3096 to
// IMM-3102) wrote background: false as an absent proto3 bool, so an unset
// request means blocking, even from a root session that could take the result.
func TestUnsetBackgroundFromAnOldHarnessBlocks(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	rig.launcher.caps = nil
	got := rig.recordDeliveries()
	_, ps := rig.parentRun(t)
	rig.setBehavior(rig.reply("the reply"))

	sendDispatchUnset(ps, "d1", "work")
	res := ps.waitResult(t, "d1")
	if res.GetError() != "" || res.GetText() != "the reply" || res.GetChildSessionId() != "" {
		t.Fatalf("result = %+v, want the blocking reply", res)
	}
	if len(got()) != 0 {
		t.Fatal("a blocking call delivered a prompt")
	}
	// Explicit true still goes to the background.
	behavior, release := rig.replyAfter(t, "later")
	rig.setBehavior(behavior)
	sendBackground(ps, "d2", "work")
	res = ps.waitResult(t, "d2")
	if res.GetChildSessionId() == "" || res.GetText() != "" {
		t.Fatalf("explicit true result = %+v, want the background answer", res)
	}
	release()
	waitDelivered(t, got, 1)
}

// The capability is the current stream's: a reconnect's Hello restates it.
func TestDispatchBackgroundDefaultFollowsTheLatestHello(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	parent, ps := rig.parentRun(t)
	hello := func(caps *harnessv1.Capabilities) {
		ps.send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_Hello{Hello: &harnessv1.Hello{HarnessId: "h", HarnessKind: LabHarnessClaude, HarnessVersion: "1", Capabilities: caps}}})
	}
	req := &harnessv1.DispatchRequested{}
	hello(&harnessv1.Capabilities{})
	waitUntil(t, "the capability cleared", func() bool { return !parent.dispatchBackground(req) })
	hello(&harnessv1.Capabilities{DispatchBackgroundDefault: true})
	waitUntil(t, "the capability set", func() bool { return parent.dispatchBackground(req) })
}

// The decision is made once, at registration: a Hello that flips the
// capability before the call launches does not change how it runs.
func TestDispatchFollowsTheValueItWasRegisteredWith(t *testing.T) {
	t.Parallel()
	for _, registered := range []bool{true, false} {
		rig := newDispatchRig(t)
		parent, _ := rig.parentRun(t)
		rig.setBehavior(rig.reply("the reply"))
		parent.dispatchBackgroundDefault.Store(registered)
		req := &harnessv1.DispatchRequested{RequestId: "d1", ToolCallId: "t1", Prompt: "work"}
		parent.mu.Lock()
		if parent.dispatching == nil {
			parent.dispatching = map[string]*dispatchCall{}
		}
		parent.dispatching["d1"] = &dispatchCall{cancelC: make(chan struct{}), detachC: make(chan struct{}), background: parent.dispatchBackground(req)}
		parent.mu.Unlock()
		parent.dispatchBackgroundDefault.Store(!registered)
		res := parent.dispatchOne(req)
		if got := res.GetChildSessionId() != ""; got != registered {
			t.Fatalf("registered background=%v: result = %+v, background answer = %v", registered, res, got)
		}
	}
}

func TestExplicitFalseFromARootSessionBlocks(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	_, ps := rig.parentRun(t)
	rig.setBehavior(rig.reply("the reply"))
	sendDispatch(ps, "d1", "work")
	res := ps.waitResult(t, "d1")
	if res.GetError() != "" || res.GetText() != "the reply" || res.GetChildSessionId() != "" {
		t.Fatalf("result = %+v, want the blocking reply", res)
	}
}

// TestUnsetCallInterruptedBeforeItsAnswerDeliversOnce: the harness learns
// background only from the immediate answer, so an unset call interrupted
// first detaches. The server ran it in the background, so the detach is only
// acked and the child's result is delivered once, by the watcher.
func TestUnsetCallInterruptedBeforeItsAnswerDeliversOnce(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	got := rig.recordDeliveries()
	_, ps := rig.parentRun(t)
	behavior, release := rig.replyAfter(t, "late")
	rig.setBehavior(behavior)

	sendDispatchUnset(ps, "d1", "work")
	ps.waitResult(t, "d1")
	sendDispatchDetach(ps, "d1")
	waitUntil(t, "the detach ack", func() bool {
		ps.mu.Lock()
		defer ps.mu.Unlock()
		for _, r := range ps.dispatched {
			if r.GetRequestId() == "d1" && r.GetDetached() {
				return true
			}
		}
		return false
	})
	release()
	waitDelivered(t, got, 1)
	time.Sleep(100 * time.Millisecond)
	if n := len(got()); n != 1 {
		t.Fatalf("%d deliveries, want exactly 1", n)
	}
}

var trueV = true

// TestParallelThreeBackgroundDispatchesLaunchTogether (IMM-3110): three
// background requests of one turn, sent back to back, each reach the launcher
// while the others' launches are still held, and every one is answered with
// its own child once the launches go. Nothing in the server serializes them,
// so one dispatch cannot wait for another's launch.
func TestParallelThreeBackgroundDispatchesLaunchTogether(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	rig.gate = make(chan struct{})
	rig.releaseGateOnCleanup(t)
	parent, ps := rig.parentRun(t)

	ids := []string{"d1", "d2", "d3"}
	for _, id := range ids {
		sendBackground(ps, id, "work "+id)
	}
	waitUntil(t, "all three launches in flight at once", func() bool { return rig.requestCount() == 3 })
	for _, id := range ids {
		if ps.dispatchResult(id) != nil {
			t.Fatalf("%s answered while its launch was held", id)
		}
	}
	rig.openGate()
	seen := map[string]bool{}
	for _, id := range ids {
		res := ps.waitResult(t, id)
		if res.GetError() != "" || res.GetChildSessionId() == "" || seen[res.GetChildSessionId()] {
			t.Fatalf("result %s = %+v, want its own child and no error", id, res)
		}
		seen[res.GetChildSessionId()] = true
	}
	rig.reservationsClear(t, parent)
}
