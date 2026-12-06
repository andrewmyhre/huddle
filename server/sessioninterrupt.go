// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"context"
	"errors"
)

// Interrupting a turn (IMM-2026, part a): the session runner can ask its
// harness to cut the turn running short, keeping the harness and the
// session up. There is no route for it yet (part b builds "send now"
// on top).
//
// What the harness does is in the InterruptTurn comment of
// proto/huddle/harness/v1/harness.proto: the turn and every message folded
// into it complete as failed with TURN_FAILURE_TURN_INTERRUPTED, stored as
// failure "turn_interrupted" (settleStructuredTurn, failureName), and a message
// the agent has not taken in stays queued and runs afterwards, so none is
// lost or run twice. The session stays running and goes idle when its
// last open message completes, as after any failed turn.

// Why interruptTurn refuses.
var (
	// errInterruptUnsupported: the harness's Hello did not advertise
	// interrupt_turn (or its session cannot send one), and an older harness
	// would ignore the request and run the turn on.
	errInterruptUnsupported = errors.New("the conversation's harness does not support interrupting a turn (its Hello did not advertise interrupt_turn)")
	// errNoOpenTurn: no message of this run has an open turn with that id,
	// because it completed already, never started or belongs to an earlier
	// launch.
	errNoOpenTurn = errors.New("no turn with that id is open in this conversation")
)

// turnInterrupter is what a LabSession offers when it can send
// InterruptTurn; the hub's Session does. It is optional so other
// LabSession implementations need not change.
type turnInterrupter interface {
	InterruptTurn(ctx context.Context, turnID string) error
}

// turnDetachInterrupter is what a LabSession offers to interrupt a turn for a
// person's new message (send now, IMM-3096): the turn's pending sub-agents
// are kept running. A session without it is sent the plain InterruptTurn.
type turnDetachInterrupter interface {
	InterruptTurnDetaching(ctx context.Context, turnID string) error
}

// interruptTurn asks the harness to interrupt turn turnID, which must be the
// turn of a message of this run that has not completed. The harness ignores
// the request if the turn finished meanwhile, so a race with the turn's own
// end is harmless; the outcome arrives as the turn's completion on the
// event stream, not as a return value.
//
// detach says the interrupt is a person's new message (send now), so the
// harness keeps the turn's sub-agents running (IMM-3096); false is Cancel turn,
// which stops them.
func (r *sessionRun) interruptTurn(ctx context.Context, turnID string, detach bool) error {
	r.mu.Lock()
	sess, capable, closing := r.session, r.interruptCapable, r.closing
	open := false
	for i := range r.prompts {
		if p := r.prompts[i]; turnID != "" && p.turnID == turnID && !p.done {
			open = true
			break
		}
	}
	r.mu.Unlock()
	if closing {
		return errSessionEnded
	}
	if !open {
		return errNoOpenTurn
	}
	ti, ok := sess.(turnInterrupter)
	if !capable || !ok {
		return errInterruptUnsupported
	}
	if td, ok := sess.(turnDetachInterrupter); ok && detach {
		return td.InterruptTurnDetaching(ctx, turnID)
	}
	return ti.InterruptTurn(ctx, turnID)
}
