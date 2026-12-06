package server

import (
	"context"
	"errors"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Send now (IMM-2026, part b): a message that waits for the turn running to
// complete is taken in at once, by cutting that turn. The interrupt is part
// (a) (sessioninterrupt.go, InterruptTurn); this file is what a
// session run does around it.
//
// What waits for the turn: a message the server holds back (it has
// attachments, which are never folded into a running turn) and a message
// already sent to the harness that the agent has not taken in (queued, sent).
// Send now on one of them, with a turn open:
//
//  1. If it is held by the server, it is raised above every other unsent
//     message (the priority of process next).
//  2. The run stops sending further messages (interrupting) and sends
//     InterruptTurn for the open turn.
//  3. The harness completes that turn, and every message the agent had taken
//     into it, as failed turn_interrupted. They are NOT requeued: the turn's
//     partial work stays in the session's history, so the agent sees what it
//     had done, and the failed rows stay as the record. Nothing is copied.
//  4. The messages the harness holds survive the interrupt (no
//     cancel_queued) and the agent takes them in next, in the order they were
//     sent; send now does not reorder what the harness already holds. If
//     several wait, they may be taken in together. The message that was held
//     by the server goes to the harness at once (the run keeps the provider
//     slot the cut turn held, slotHandoff), ahead of any other server-held
//     message, and is folded into the new turn or runs after it. It cannot
//     overtake a message the harness already holds, and one with attachments
//     still waits for the turn after the cut to end.
//
// With no turn open send now is process next. The target of a send now in
// the same session as the turn it cuts is the only case; another
// session's turn is never interrupted.
var (
	// errSendNowBusy: a send now is already cutting a turn of this
	// session (also what process next answers meanwhile, so a move
	// cannot outrank the chosen message).
	errSendNowBusy = errors.New("a running request of this conversation is being interrupted; try again shortly")
	// errSendNowStarting: a turn is open but the agent has not started it
	// yet, so there is no turn id to interrupt.
	errSendNowStarting = errors.New("the running request has not started its turn yet; try again shortly")
)

// queuedPromptLocked is the index of message n, which must be one of this
// launch's and queued (the agent has not taken it in), sent to the harness
// or not. r.mu must be held.
func (r *sessionRun) queuedPromptLocked(n int) (int, error) {
	for i := range r.prompts {
		if r.prompts[i].n != n {
			continue
		}
		if !r.prompts[i].queued {
			return -1, errMessageNotQueued
		}
		return i, nil
	}
	for _, m := range r.priorMessages {
		if m.N == n {
			return -1, errMessageNotQueued
		}
	}
	return -1, errNoSuchMessage
}

// sendNow takes queued message n in at once (IMM-2026). With no turn open it
// is process next. With a turn open it interrupts that turn (see above).
func (r *sessionRun) sendNow(ctx context.Context, n int) (ConversationMessage, error) {
	r.mu.Lock()
	if r.closing {
		r.mu.Unlock()
		return ConversationMessage{}, errSessionEnded
	}
	idx, err := r.queuedPromptLocked(n)
	if err != nil {
		r.mu.Unlock()
		return ConversationMessage{}, err
	}
	if !r.turnOpenLocked() && r.interrupting == "" {
		r.mu.Unlock()
		return r.processNext(n)
	}
	turnID, cutBy, err := r.sendNowTurnLocked()
	if err == nil {
		// A caller who may change only requests it sent may cut only a turn
		// whose every message is its own; another sender's request is not
		// confirmed to exist (404, as redirect's own-only rule).
		for _, by := range cutBy {
			if !requestPatchable(ctx, by) {
				err = errNoSuchMessage
				break
			}
		}
	}
	if err != nil {
		r.mu.Unlock()
		return ConversationMessage{}, err
	}
	if p := &r.prompts[idx]; !p.sent {
		// Held by the server: above every other message it holds.
		var top int64
		for i := range r.prompts {
			if i != idx && !r.prompts[i].sent {
				top = max(top, r.prompts[i].priority)
			}
		}
		if p.priority <= top {
			p.priority = top + 1
			r.ops = append(r.ops, sessionOp{priority: &sqlc.SetSessionMessagePriorityParams{
				SessionID: r.id, Generation: r.gen, N: int32(n), Priority: p.priority,
			}})
		}
	}
	r.interrupting = turnID
	out := sessionMessageFromPrompt(r.prompts[idx].api())
	r.mu.Unlock()
	switch err := r.interruptTurn(ctx, turnID, true); {
	case err == nil, errors.Is(err, errNoOpenTurn):
		// The turn finished by itself meanwhile: the message goes next all
		// the same (its completion lifted the hold).
		return out, nil
	case errors.Is(err, errInterruptUnsupported), errors.Is(err, errSessionEnded):
		// A definite refusal before anything was sent: disarm.
		r.mu.Lock()
		if r.interrupting == turnID {
			r.interrupting = ""
		}
		r.mu.Unlock()
		return ConversationMessage{}, err
	default:
		// The frame may have reached the harness (a failed write says
		// nothing about the far end), so the hold stays armed: the turn's
		// completion, cut or not, lifts it and sends what waits.
		return ConversationMessage{}, err
	}
}

// sendNowTurnLocked is the id of the turn to interrupt and the senders of
// every message the cut would fail (the messages the agent has taken in
// whose turn is open), or why the turn cannot be interrupted. A message the
// harness holds but the agent has not taken in is not cut: it survives.
// r.mu must be held.
func (r *sessionRun) sendNowTurnLocked() (turnID string, cutBy []string, err error) {
	if r.interrupting != "" {
		return "", nil, errSendNowBusy
	}
	if _, ok := r.session.(turnInterrupter); !ok || !r.interruptCapable {
		return "", nil, errInterruptUnsupported
	}
	for i := range r.prompts {
		p := r.prompts[i]
		if p.sent && !p.done && !p.consumedAt.IsZero() {
			if turnID == "" {
				turnID = p.turnID
			}
			cutBy = append(cutBy, p.author)
		}
	}
	if turnID == "" {
		return "", nil, errSendNowStarting
	}
	return turnID, cutBy, nil
}

// takeSlotHandoff reports, once, that a turn "send now" cut is over and the
// run keeps its provider slot for what is unsent.
func (r *sessionRun) takeSlotHandoff() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	h := r.slotHandoff
	r.slotHandoff = false
	return h
}
