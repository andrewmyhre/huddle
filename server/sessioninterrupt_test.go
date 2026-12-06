// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// interruptHooks are the InterruptTurn handlers of fake sessions, by
// session. The fake session type lives in harnessfakes_test.go, shared by many
// tests, so its InterruptTurn is declared here and looks its hook up.
var interruptHooks sync.Map // *fakeLabSession -> func(turnID string)

// InterruptTurn makes fakeLabSession a turnInterrupter (IMM-2026).
func (s *fakeLabSession) InterruptTurn(_ context.Context, turnID string) error {
	if f, ok := interruptHooks.Load(s); ok {
		f.(func(string))(turnID)
	}
	if e, ok := interruptErrors.Load(s); ok {
		return e.(error)
	}
	return nil
}

// detachingInterrupts holds the sessions an InterruptTurnDetaching (a send
// now, IMM-3096) was sent to; a Cancel turn's plain InterruptTurn is not in it.
var detachingInterrupts sync.Map // *fakeLabSession -> true

// InterruptTurnDetaching makes fakeLabSession a turnDetachInterrupter: it
// records the detaching kind and then behaves as InterruptTurn does.
func (s *fakeLabSession) InterruptTurnDetaching(ctx context.Context, turnID string) error {
	detachingInterrupts.Store(s, true)
	return s.InterruptTurn(ctx, turnID)
}

func wasInterruptedDetaching(s *fakeLabSession) bool {
	_, ok := detachingInterrupts.Load(s)
	return ok
}

// interruptErrors are errors InterruptTurn returns, by session (after its
// hook ran, so the frame "may have reached" the harness).
var interruptErrors sync.Map // *fakeLabSession -> error

// TestInterruptTurn (IMM-2026): interrupting the open turn of a session
// whose harness advertised interrupt_turn reaches the harness with the
// turn's id, the turn that completes as TURN_INTERRUPTED is recorded as
// failed "turn_interrupted", and the session stays up, goes idle and runs
// the next message. A turn that is not open, or a harness without the
// capability, is refused and sends nothing.
func TestInterruptTurn(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	rig.launcher.caps = &harnessv1.Capabilities{PromptConsumed: true, InterruptTurn: true}
	c := rig.create(t, "a long task")

	var run *sessionRun
	waitUntil(t, "the first turn is open", func() bool {
		run = rig.api.runner.activeSession(c.ID)
		if run == nil {
			return false
		}
		run.mu.Lock()
		defer run.mu.Unlock()
		return len(run.prompts) == 1 && run.prompts[0].turnID != ""
	})
	sess := rig.launcher.all()[0]
	var seq uint64 = 1000
	// The agent read the message before the turn ran, as a real one does.
	sess.send(agentEvent("main", 999, &harnessv1.PromptConsumed{PromptId: run.prompts[0].id}))
	interrupted := make(chan string, 4)
	interruptHooks.Store(sess, func(turnID string) {
		interrupted <- turnID
		seq++
		sess.send(agentEvent("main", seq, &harnessv1.TurnCompleted{
			TurnId: turnID, PromptId: run.prompts[0].id, Error: "interrupted",
			Failure: harnessv1.TurnFailure_TURN_FAILURE_TURN_INTERRUPTED,
		}))
	})
	t.Cleanup(func() { interruptHooks.Delete(sess) })

	// Not an open turn: refused, nothing sent.
	if err := run.interruptTurn(context.Background(), "turn-99", false); !errors.Is(err, errNoOpenTurn) {
		t.Fatalf("interruptTurn(unknown) = %v, want errNoOpenTurn", err)
	}
	if err := run.interruptTurn(context.Background(), "", false); !errors.Is(err, errNoOpenTurn) {
		t.Fatalf("interruptTurn(empty) = %v, want errNoOpenTurn", err)
	}
	select {
	case id := <-interrupted:
		t.Fatalf("a refused interrupt reached the harness: %q", id)
	default:
	}

	if err := run.interruptTurn(context.Background(), "turn-1", false); err != nil {
		t.Fatalf("interruptTurn: %v", err)
	}
	select {
	case id := <-interrupted:
		if id != "turn-1" {
			t.Errorf("harness was asked to interrupt %q, want turn-1", id)
		}
	case <-time.After(loadFactor * 2 * time.Second):
		t.Fatal("the interrupt never reached the harness")
	}

	out := rig.waitTurns(t, c.ID, 1)
	m := out.Body.Messages[0]
	if m.Success == nil || *m.Success || m.Failure != "turn_interrupted" || m.TurnID != "turn-1" {
		t.Errorf("message = %+v, want failed with failure turn_interrupted on turn-1", m)
	}
	if out.Body.Conversation.Status != SessionIdle {
		t.Errorf("status = %q, want idle: an interrupted turn does not end the session", out.Body.Conversation.Status)
	}
	// The same harness takes the next message and answers it.
	if rec := rig.send(t, c.ID, "do this instead"); rec.Code != 202 {
		t.Fatalf("send = %d: %s", rec.Code, rec.Body)
	}
	out = rig.waitTurns(t, c.ID, 2)
	if m := out.Body.Messages[1]; m.Success == nil || !*m.Success || m.Failure != "" {
		t.Errorf("second message = %+v, want success", m)
	}
	if n := len(rig.launcher.all()); n != 1 {
		t.Errorf("launched %d harnesses, want 1", n)
	}
	// The completed turn is no longer open.
	if err := run.interruptTurn(context.Background(), "turn-1", false); !errors.Is(err, errNoOpenTurn) {
		t.Errorf("interruptTurn(done) = %v, want errNoOpenTurn", err)
	}
}

// A harness whose Hello did not advertise interrupt_turn is never sent one.
func TestInterruptTurnNeedsTheCapability(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	rig.launcher.caps = &harnessv1.Capabilities{PromptConsumed: true}
	c := rig.create(t, "a long task")
	var run *sessionRun
	waitUntil(t, "the first turn is open", func() bool {
		run = rig.api.runner.activeSession(c.ID)
		if run == nil {
			return false
		}
		run.mu.Lock()
		defer run.mu.Unlock()
		return len(run.prompts) == 1 && run.prompts[0].turnID != ""
	})
	sent := false
	interruptHooks.Store(rig.launcher.all()[0], func(string) { sent = true })
	t.Cleanup(func() { interruptHooks.Delete(rig.launcher.all()[0]) })
	if err := run.interruptTurn(context.Background(), "turn-1", false); !errors.Is(err, errInterruptUnsupported) {
		t.Fatalf("interruptTurn = %v, want errInterruptUnsupported", err)
	}
	if sent {
		t.Error("an interrupt was sent to a harness without interrupt_turn")
	}
}

// A message that has no turn yet has an empty turn id, and an empty id must
// not match it; and an ended session is refused.
func TestInterruptTurnRefusals(t *testing.T) {
	t.Parallel()
	run := &sessionRun{prompts: []labPrompt{{id: "p-1", sent: true}}}
	if err := run.interruptTurn(context.Background(), "", false); !errors.Is(err, errNoOpenTurn) {
		t.Errorf("interruptTurn(empty) = %v, want errNoOpenTurn", err)
	}
	run.prompts[0].turnID = "turn-1"
	run.closing = true
	if err := run.interruptTurn(context.Background(), "turn-1", false); !errors.Is(err, errSessionEnded) {
		t.Errorf("interruptTurn(ending) = %v, want errSessionEnded", err)
	}
}
