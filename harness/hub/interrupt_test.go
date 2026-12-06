// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package hub

import (
	"context"
	"errors"
	"testing"
	"time"
)

// InterruptTurn (IMM-2026) reaches the harness on the stream with the turn
// id whole, and is refused before a stream is attached or without a turn.
func TestInterruptTurn(t *testing.T) {
	th := startHub(t)
	sess, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if err := sess.InterruptTurn(context.Background(), "turn-1"); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("InterruptTurn before attach = %v, want ErrNotConnected", err)
	}
	if err := sess.InterruptTurn(context.Background(), ""); !errors.Is(err, ErrInvalidTurn) {
		t.Fatalf("InterruptTurn with no turn = %v, want ErrInvalidTurn", err)
	}
	token := th.driver.dial(sess.ID()).Token
	s := th.attach(t, sess.ID(), token)
	send(t, s, helloMsg())
	waitFor(t, "hello applied", func() bool { return sess.View().Helloed })
	recvAttached(t, s, map[string]uint64{})

	if err := sess.InterruptTurn(context.Background(), "turn-1"); err != nil {
		t.Fatalf("InterruptTurn: %v", err)
	}
	got := recvTo(t, s, 2*time.Second)
	if it := got.GetInterruptTurn(); it == nil || it.GetTurnId() != "turn-1" || it.GetDetachChildren() {
		t.Fatalf("message on stream = %v, want InterruptTurn turn-1 that cancels children", got)
	}

	// A send now keeps the turn's sub-agents running (IMM-3096).
	if err := sess.InterruptTurnDetaching(context.Background(), "turn-2"); err != nil {
		t.Fatalf("InterruptTurnDetaching: %v", err)
	}
	got = recvTo(t, s, 2*time.Second)
	if it := got.GetInterruptTurn(); it == nil || it.GetTurnId() != "turn-2" || !it.GetDetachChildren() {
		t.Fatalf("message on stream = %v, want InterruptTurn turn-2 detaching children", got)
	}
}
