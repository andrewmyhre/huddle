package server

import (
	"context"
	"errors"
	"strings"
	"testing"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// These tests cover "send now" (IMM-2026, part b) on a session run with
// the serial fake harness: the running turn is cut, not requeued, and the
// message that waited for it is taken in at once.

// interrupt models the Claude harness's handling of InterruptTurn (the proto
// comment on InterruptTurn): the turn running now, if it is turnID, and every
// prompt folded into it complete as failed turn_interrupted; a prompt the
// harness holds but the agent has not taken in stays and runs next. Any other
// turn id is ignored.
func (h *serialHarness) interrupt(s *fakeLabSession, turnID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.interrupts = append(h.interrupts, turnID)
	st := h.state(s)
	if st.host == "" || st.turnID != turnID || h.ignoreInterrupt {
		return
	}
	for _, id := range append([]string{st.host}, st.folded...) {
		s.send(agentEvent("main", h.next(), &harnessv1.TurnCompleted{
			TurnId: st.turnID, PromptId: id, Error: "interrupted",
			Failure: harnessv1.TurnFailure_TURN_FAILURE_TURN_INTERRUPTED,
		}))
	}
	st.host, st.turnID, st.folded = "", "", nil
	if len(st.waiting) > 0 {
		next := st.waiting[0]
		st.waiting = st.waiting[1:]
		h.startLocked(s, st, next)
	}
}

func (h *serialHarness) interruptList() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.interrupts...)
}

// sendNowRig is a session run on a serial harness that holds every
// turn open until the test completes it.
type sendNowRig struct {
	*convRig
	h    *serialHarness
	run  *sessionRun
	sess *fakeLabSession
}

func newSendNowRig(t *testing.T, interruptCapable bool, first string) *sendNowRig {
	t.Helper()
	rig := newConvRig(t, &sessionPlan{})
	h := newSerialHarness(func(string) bool { return true })
	h.install(rig.launcher)
	rig.launcher.mu.Lock()
	rig.launcher.caps = &harnessv1.Capabilities{PromptConsumed: true, InterruptTurn: interruptCapable, AttachmentFiles: true}
	rig.launcher.mu.Unlock()
	r := rig.start(t, first)
	waitUntil(t, "the first turn is open", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return len(r.prompts) == 1 && r.prompts[0].turnID != "" && !r.prompts[0].queued
	})
	return &sendNowRig{convRig: rig, h: h, run: r, sess: rig.launcher.all()[0]}
}

func attachment() promptAttachment {
	return promptAttachment{
		stored: storedAttachment{ID: "att-1", ConversationAttachment: ConversationAttachment{Name: "a.txt", MediaType: "text/plain", SizeBytes: 1}},
		data:   []byte("x"),
	}
}

// send queues text; with an attachment it stays unsent while a turn runs.
func (s *sendNowRig) send(t *testing.T, text string, ats ...promptAttachment) int {
	t.Helper()
	p, err := s.run.sendMessage(context.Background(), text, "u1", nil, nil, false, ats...)
	if err != nil {
		t.Fatal(err)
	}
	return p.N
}

func (s *sendNowRig) sent() string { return strings.Join(sentIDs(s.sess), ",") }

func (s *sendNowRig) ids(ns ...int) string {
	var out []string
	for _, n := range ns {
		out = append(out, promptID(s.run, n))
	}
	return strings.Join(out, ",")
}

func (s *sendNowRig) msg(t *testing.T, n int) ConversationMessage {
	t.Helper()
	return liveMessage(t, s.run, n)
}

func (s *sendNowRig) turnOf(t *testing.T, n int) string { return s.msg(t, n).TurnID }

// A message the server holds (attachments) is taken in as soon as the turn
// running is cut: message 1 fails turn_interrupted and is NOT requeued (no
// copy, no extra row), and message 2 goes to the harness at once, followed
// by the plain message behind it.
func TestSendNowCutsTheTurnForAHeldMessage(t *testing.T) {
	t.Parallel()
	s := newSendNowRig(t, true, "first")
	two := s.send(t, "urgent", attachment())
	three := s.send(t, "later")
	if got := s.sent(); got != s.ids(1) {
		t.Fatalf("before send now the harness has %v, want only message 1", got)
	}
	turn1 := s.turnOf(t, 1)
	m, err := s.run.sendNow(context.Background(), two)
	if err != nil || m.N != two {
		t.Fatalf("sendNow = %+v, %v", m, err)
	}
	if got := s.h.interruptList(); len(got) != 1 || got[0] != turn1 {
		t.Fatalf("interrupts = %v, want exactly turn %q", got, turn1)
	}
	waitUntil(t, "the held messages go", func() bool { return s.sent() == s.ids(1, two, three) })
	one := s.msg(t, 1)
	if one.Success == nil || *one.Success || one.Failure != "turn_interrupted" || one.Queued {
		t.Errorf("message 1 = %+v, want failed turn_interrupted", one)
	}
	s.run.mu.Lock()
	n := len(s.run.prompts)
	s.run.mu.Unlock()
	if n != 3 {
		t.Errorf("the run has %d messages, want 3: the cut request is not requeued", n)
	}
	waitUntil(t, "the messages are stored", func() bool {
		s.run.flush()
		s.store.mu.Lock()
		defer s.store.mu.Unlock()
		return len(s.store.inserts) >= 3
	})
	s.store.mu.Lock()
	inserts := len(s.store.inserts)
	s.store.mu.Unlock()
	if inserts != 3 {
		t.Errorf("stored %d messages, want 3", inserts)
	}
	if st := s.store.statusList(); strings.Contains(strings.Join(st, ","), SessionIdle) {
		t.Errorf("statuses = %v, want no idle: messages still go", st)
	}
}

// A message already with the harness is taken in next, but send now does not
// reorder what the harness holds: of two held messages, the one sent first
// runs first even when the second is the one sent now. Messages the agent
// had folded in fail with the cut turn.
func TestSendNowKeepsTheHarnessOrder(t *testing.T) {
	t.Parallel()
	s := newSendNowRig(t, true, "first")
	two := s.send(t, "held first")
	three := s.send(t, "held second")
	if got := s.sent(); got != s.ids(1, two, three) {
		t.Fatalf("harness has %v, want all three", got)
	}
	if _, err := s.run.sendNow(context.Background(), three); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "message 2 is the next turn", func() bool { return s.msg(t, two).TurnID != "" })
	if m := s.msg(t, three); m.TurnID != "" {
		t.Errorf("message 3 started before message 2: %+v", m)
	}
	if one := s.msg(t, 1); one.Failure != "turn_interrupted" {
		t.Errorf("message 1 = %+v, want failed turn_interrupted", one)
	}
	if got := s.sent(); got != s.ids(1, two, three) {
		t.Errorf("harness has %v, want the same three and nothing resent", got)
	}
}

// A prompt folded into the cut turn fails with it and is not requeued.
func TestSendNowFailsFoldedPromptsWithoutRequeueing(t *testing.T) {
	t.Parallel()
	s := newSendNowRig(t, true, "first")
	two := s.send(t, "folded")
	s.h.fold(s.sess)
	waitUntil(t, "message 2 is taken in", func() bool { return !s.msg(t, two).Queued })
	three := s.send(t, "urgent", attachment())
	if _, err := s.run.sendNow(context.Background(), three); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "message 3 is sent", func() bool { return s.sent() == s.ids(1, two, three) })
	for _, n := range []int{1, two} {
		if m := s.msg(t, n); m.Failure != "turn_interrupted" {
			t.Errorf("message %d = %+v, want failed turn_interrupted", n, m)
		}
	}
	s.run.mu.Lock()
	defer s.run.mu.Unlock()
	if len(s.run.prompts) != 3 {
		t.Errorf("the run has %d messages, want 3", len(s.run.prompts))
	}
}

// Nothing goes to the harness while the interrupt is pending, process next is
// refused meanwhile, and a second send now too; the held message goes when
// the turn lands.
func TestSendNowHoldsTheQueueUntilTheTurnIsCut(t *testing.T) {
	t.Parallel()
	s := newSendNowRig(t, true, "first")
	s.h.mu.Lock()
	s.h.ignoreInterrupt = true // the cut has not happened yet
	s.h.mu.Unlock()
	two := s.send(t, "urgent", attachment())
	if _, err := s.run.sendNow(context.Background(), two); err != nil {
		t.Fatal(err)
	}
	late := s.send(t, "late")
	if got := s.sent(); got != s.ids(1) {
		t.Fatalf("harness has %v while the interrupt is pending, want only message 1", got)
	}
	if _, err := s.run.sendNow(context.Background(), late); !errors.Is(err, errSendNowBusy) {
		t.Fatalf("second send now = %v, want errSendNowBusy", err)
	}
	if _, err := s.run.processNext(late); !errors.Is(err, errSendNowBusy) {
		t.Fatalf("process next meanwhile = %v, want errSendNowBusy", err)
	}
	s.h.mu.Lock()
	s.h.ignoreInterrupt = false
	s.h.mu.Unlock()
	s.h.interrupt(s.sess, s.turnOf(t, 1))
	waitUntil(t, "the held messages go in order", func() bool { return s.sent() == s.ids(1, two, late) })
}

// While an interrupt is pending even a plain message, which would otherwise
// go straight to the harness and be folded into the turn being cut, waits.
func TestSendNowHoldsEvenAPlainMessage(t *testing.T) {
	t.Parallel()
	s := newSendNowRig(t, true, "first")
	turn := s.turnOf(t, 1)
	s.run.mu.Lock()
	s.run.interrupting = turn
	s.run.mu.Unlock()
	late := s.send(t, "late")
	if got := s.sent(); got != s.ids(1) {
		t.Fatalf("harness has %v while an interrupt is pending, want only message 1", got)
	}
	s.run.mu.Lock()
	s.run.interrupting = ""
	s.run.mu.Unlock()
	s.send(t, "after") // a later message pumps the queue again
	waitUntil(t, "both go once the hold lifts", func() bool { return s.sent() == s.ids(1, late, late+1) })
}

// The call errors after the frame may have reached the harness: the hold
// stays armed, the cut still lands, and the held message goes then.
func TestSendNowWhenTheInterruptCallErrors(t *testing.T) {
	t.Parallel()
	s := newSendNowRig(t, true, "first")
	interruptErrors.Store(s.sess, errors.New("write: broken pipe"))
	t.Cleanup(func() { interruptErrors.Delete(s.sess) })
	s.h.mu.Lock()
	s.h.ignoreInterrupt = true // the cut lands later than the error
	s.h.mu.Unlock()
	two := s.send(t, "urgent", attachment())
	if _, err := s.run.sendNow(context.Background(), two); err == nil {
		t.Fatal("sendNow = nil, want the call's error")
	}
	s.run.mu.Lock()
	armed := s.run.interrupting
	s.run.mu.Unlock()
	if armed == "" {
		t.Fatal("the hold was disarmed after an error that may have sent the frame")
	}
	s.h.mu.Lock()
	s.h.ignoreInterrupt = false
	s.h.mu.Unlock()
	s.h.interrupt(s.sess, s.turnOf(t, 1))
	waitUntil(t, "the held message goes after the cut", func() bool { return s.sent() == s.ids(1, two) })
	s.run.mu.Lock()
	defer s.run.mu.Unlock()
	if s.run.interrupting != "" {
		t.Error("the hold outlived the turn")
	}
}

// The turn ended by itself before the harness heard: nothing was cut, and the
// held message goes next.
func TestSendNowWhenTheTurnEndsFirst(t *testing.T) {
	t.Parallel()
	s := newSendNowRig(t, true, "first")
	s.h.mu.Lock()
	s.h.ignoreInterrupt = true
	s.h.mu.Unlock()
	two := s.send(t, "urgent", attachment())
	if _, err := s.run.sendNow(context.Background(), two); err != nil {
		t.Fatal(err)
	}
	s.h.complete(s.sess) // success, not interrupted
	waitUntil(t, "message 2 is sent", func() bool { return s.sent() == s.ids(1, two) })
	if m := s.msg(t, 1); m.Success == nil || !*m.Success {
		t.Errorf("message 1 = %+v, want success", m)
	}
}

// Each refusal sends nothing and changes no priority.
func TestSendNowRefusals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	noChange := func(t *testing.T, s *sendNowRig) {
		t.Helper()
		if got := s.h.interruptList(); len(got) != 0 {
			t.Errorf("a refused send now reached the harness: %v", got)
		}
		s.run.mu.Lock()
		armed := s.run.interrupting
		s.run.mu.Unlock()
		if armed != "" {
			t.Errorf("a refused send now armed the hold: %q", armed)
		}
		s.store.mu.Lock()
		defer s.store.mu.Unlock()
		if len(s.store.priorities) != 0 {
			t.Errorf("a refused send now wrote priorities %+v", s.store.priorities)
		}
	}
	t.Run("the harness cannot interrupt", func(t *testing.T) {
		s := newSendNowRig(t, false, "first")
		two := s.send(t, "urgent", attachment())
		if _, err := s.run.sendNow(ctx, two); !errors.Is(err, errInterruptUnsupported) {
			t.Fatalf("sendNow = %v, want errInterruptUnsupported", err)
		}
		noChange(t, s)
	})
	t.Run("not queued, unknown", func(t *testing.T) {
		s := newSendNowRig(t, true, "first")
		for _, tc := range []struct {
			n    int
			want error
		}{{1, errMessageNotQueued}, {99, errNoSuchMessage}} {
			if _, err := s.run.sendNow(ctx, tc.n); !errors.Is(err, tc.want) {
				t.Errorf("sendNow(%d) = %v, want %v", tc.n, err, tc.want)
			}
		}
		noChange(t, s)
	})
	t.Run("the conversation is ending", func(t *testing.T) {
		s := newSendNowRig(t, true, "first")
		two := s.send(t, "urgent", attachment())
		s.run.mu.Lock()
		s.run.closing = true
		s.run.mu.Unlock()
		if _, err := s.run.sendNow(ctx, two); !errors.Is(err, errSessionEnded) {
			t.Fatalf("sendNow = %v, want errSessionEnded", err)
		}
		noChange(t, s)
	})
}

// A turn is open but nothing the agent took in has a turn id yet: there is
// nothing to interrupt.
func TestSendNowBeforeTheTurnHasAnID(t *testing.T) {
	t.Parallel()
	run := &sessionRun{
		interruptCapable: true, session: &fakeLabSession{},
		prompts: []labPrompt{{n: 1, id: "p-1", sent: true}, {n: 2, id: "p-2", queued: true, attachments: []promptAttachment{attachment()}}},
	}
	if _, err := run.sendNow(context.Background(), 2); !errors.Is(err, errSendNowStarting) {
		t.Fatalf("sendNow = %v, want errSendNowStarting", err)
	}
	if run.interrupting != "" || run.prompts[1].priority != 0 {
		t.Errorf("a refused send now changed the run: interrupting=%q priority=%d", run.interrupting, run.prompts[1].priority)
	}
}

// With no turn running, send now is process next: it moves the session's
// wait to the front of the provider's line and interrupts nobody, the
// session holding the slot included.
func TestSendNowWithoutATurnIsProcessNext(t *testing.T) {
	t.Parallel()
	one := int32(1)
	rig := newConvRig(t, &sessionPlan{})
	h := newSerialHarness(func(string) bool { return true })
	h.install(rig.launcher)
	rig.launcher.mu.Lock()
	rig.launcher.caps = &harnessv1.Capabilities{PromptConsumed: true, InterruptTurn: true}
	rig.launcher.mu.Unlock()
	provider, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	rig.startOn(t, "a", provider, &one)
	rig.waitTurnStarted(t)
	b := waitingOn(t, rig, "b1", provider, &one, 1)
	c := waitingOn(t, rig, "c1", provider, &one, 2)
	if _, err := b.sendPrompt(context.Background(), "b2", "u1", nil); err != nil {
		t.Fatal(err)
	}
	sa := rig.launcher.all()[0]

	if m, err := c.sendNow(context.Background(), 1); err != nil || m.N != 1 {
		t.Fatalf("c.sendNow = %+v, %v", m, err)
	}
	if m, err := b.sendNow(context.Background(), 2); err != nil || m.N != 2 {
		t.Fatalf("b.sendNow = %+v, %v", m, err)
	}
	if got := h.interruptList(); len(got) != 0 {
		t.Fatalf("send now with no turn interrupted %v", got)
	}
	h.complete(sa)
	waitUntil(t, "b launches and runs first, message 2 first", func() bool {
		all := rig.launcher.all()
		return len(all) == 2 && len(sentIDs(all[1])) >= 1
	})
	sb := rig.launcher.all()[1]
	if sb.spec.SessionID != b.idStr {
		t.Errorf("the harness launched next is session %s, want b's", sb.spec.SessionID)
	}
	if got := sentIDs(sb)[0]; got != promptID(b, 2) {
		t.Errorf("b sent %v first, want message 2", got)
	}
	if n := len(rig.launcher.all()); n != 2 {
		t.Errorf("%d harnesses launched, want c's to wait for b's turn to end", n)
	}
	_ = c
}

// The provider slot the cut turn held stays with the session: of two on
// a provider with one slot, the one that sends now keeps running while the
// other, which was waiting, still waits. Asserted as soon as either side has
// moved, so the slot going back to the line fails by assertion.
func TestSendNowKeepsTheProvidersSlot(t *testing.T) {
	t.Parallel()
	one := int32(1)
	rig := newConvRig(t, &sessionPlan{})
	h := newSerialHarness(func(string) bool { return true })
	h.install(rig.launcher)
	rig.launcher.mu.Lock()
	rig.launcher.caps = &harnessv1.Capabilities{PromptConsumed: true, InterruptTurn: true, AttachmentFiles: true}
	rig.launcher.mu.Unlock()
	provider, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	a := rig.startOn(t, "a", provider, &one)
	rig.waitTurnStarted(t)
	waitingOn(t, rig, "b", provider, &one, 1)
	sa := rig.launcher.all()[0]
	waitUntil(t, "a's turn is taken in", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return !a.prompts[0].queued
	})
	p, err := a.sendMessage(context.Background(), "urgent", "u1", nil, nil, false, attachment())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.sendNow(context.Background(), p.N); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "a or b moves", func() bool { return len(sentIDs(sa)) == 2 || len(rig.launcher.all()) > 1 })
	if n := len(rig.launcher.all()); n != 1 {
		t.Fatalf("%d harnesses launched: the slot went back to the line instead of staying with a, so b launched", n)
	}
	if got := sentIDs(sa); len(got) != 2 {
		t.Fatalf("a sent %v, want the held message", got)
	}
	if _, waiting := rig.runner.slots.counts(uuidString(provider)); waiting != 1 {
		t.Errorf("waiting = %d, want b still waiting", waiting)
	}
	_ = h
}

// Of two messages the server holds, the one sent now goes first.
func TestSendNowGoesAheadOfOtherHeldMessages(t *testing.T) {
	t.Parallel()
	s := newSendNowRig(t, true, "first")
	two := s.send(t, "older", attachment())
	three := s.send(t, "chosen", attachment())
	if _, err := s.run.sendNow(context.Background(), three); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the chosen message goes", func() bool { return s.sent() == s.ids(1, three) })
	// A send now is a person's new message: the turn's sub-agents are kept
	// running, not cancelled (IMM-3096).
	if !wasInterruptedDetaching(s.sess) {
		t.Error("send now sent an interrupt that cancels children")
	}
	s.h.complete(s.sess)
	waitUntil(t, "the older one follows", func() bool { return s.sent() == s.ids(1, three, two) })
	// The priority write is made after the send is observable, so wait for it
	// (a parallel run under load read the gap).
	waitUntil(t, "the priority is written", func() bool {
		s.store.mu.Lock()
		defer s.store.mu.Unlock()
		return len(s.store.priorities) > 0
	})
	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	if len(s.store.priorities) != 1 || s.store.priorities[0].N != int32(three) || s.store.priorities[0].Priority != 1 {
		t.Errorf("priority writes = %+v, want message %d at 1", s.store.priorities, three)
	}
}
