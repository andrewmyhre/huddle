package server

import (
	"context"
	"errors"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/andrewmyhre/go-web-base/core/logging"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// Cancel turn (IMM-2452): a person cuts the turn running short and the
// session goes on without it, its harness up. It is the interrupt of
// IMM-2026 (sessioninterrupt.go) with no message to send in its place.
//
//  1. The run arms the same hold as send now (r.interrupting), so nothing
//     more goes to the harness until the cut turn has completed, and sends
//     InterruptTurn for it.
//  2. The harness completes the turn, and every message the agent had taken
//     into it, as failed TURN_INTERRUPTED. The run stores each of those
//     completions as TURN_FAILURE_CANCELLED with TurnCompleted.cancellation
//     (who asked, and when), and the messages as failure "cancelled", so the
//     event log and the UI tell a person's cancel from a send now's cut and
//     from a failed turn. A completion that is not TURN_INTERRUPTED (the turn
//     finished, or failed, before the harness heard) is stored as it came.
//  3. The session goes idle when nothing is queued, as after any
//     completed turn, and takes the next message.
//
// What is queued behind the cut turn is kept, and runs next, in order. The
// protocol cannot take back a message already sent to the harness: the
// InterruptTurn comment in harness.proto says a message the agent has not
// taken in survives the interrupt and runs next, and the Claude harness
// cannot cancel one its CLI holds (harnesses/claude/src/runner.ts,
// interruptTurn). Holding back only the messages the server still holds
// (those with attachments) would run the queue out of the order it was sent
// in, so they go too. The session is idle afterwards only when nothing
// was queued; a person who wants the queue gone deletes or stops it.
var (
	// errNoTurnRunning: no turn of the session is running here: it is
	// idle, or the turn ended before the cancel reached it.
	errNoTurnRunning = errors.New("no turn of the conversation is running")
)

// turnCancel is a person's cancel of a turn: the turn, who asked and when.
// The run keeps the latest one; turn ids are unique within a session,
// so a kept one never matches a later turn.
type turnCancel struct {
	turnID string
	by     string
	at     time.Time
}

// runningTurnLocked is the id of the turn the agent is running: of a message
// sent to the harness, taken in and not completed. Empty when none is.
// r.mu must be held.
func (r *sessionRun) runningTurnLocked() string {
	for i := range r.prompts {
		if p := r.prompts[i]; p.sent && !p.done && !p.consumedAt.IsZero() && p.turnID != "" {
			return p.turnID
		}
	}
	return ""
}

// cancelTurn cancels the turn running (see above) on behalf of by; with want
// set, only if want is that turn, so a repeated press cannot cancel the turn
// that started after the first press's (errNoTurnRunning). It
// answers the cancel recorded, also for a repeat while the first is still
// cutting the turn (which sends nothing more). Refusals: errSessionEnded
// (the run is ending), errSendNowBusy (a send now is cutting the turn),
// errSendNowStarting (a message is with the harness but its turn has not
// started), errNoTurnRunning, errInterruptUnsupported (the harness's Hello
// did not advertise interrupt_turn). Any other error is the send's, after
// which the hold stays armed as for send now.
func (r *sessionRun) cancelTurn(ctx context.Context, by, want string) (turnCancel, error) {
	r.mu.Lock()
	if r.closing {
		r.mu.Unlock()
		return turnCancel{}, errSessionEnded
	}
	if r.interrupting != "" {
		c, cutting := r.cancelled, r.interrupting
		r.mu.Unlock()
		switch {
		case c.turnID != cutting:
			// A send now is cutting the turn.
			return turnCancel{}, errSendNowBusy
		case want != "" && want != c.turnID:
			return turnCancel{}, errNoTurnRunning
		}
		// A repeat while the first cancel is cutting the turn.
		return c, nil
	}
	turnID := r.runningTurnLocked()
	if turnID == "" || (want != "" && want != turnID) {
		starting := turnID == "" && r.turnOpenLocked()
		r.mu.Unlock()
		if starting && want == "" {
			return turnCancel{}, errSendNowStarting
		}
		return turnCancel{}, errNoTurnRunning
	}
	if _, ok := r.session.(turnInterrupter); !ok || !r.interruptCapable {
		r.mu.Unlock()
		return turnCancel{}, errInterruptUnsupported
	}
	c := turnCancel{turnID: turnID, by: by, at: r.c.now()}
	r.interrupting, r.cancelled = turnID, c
	r.mu.Unlock()
	switch err := r.interruptTurn(ctx, turnID, false); {
	case err == nil:
		return c, nil
	case errors.Is(err, errNoOpenTurn):
		// The turn completed by itself between the two reads; its
		// completion lifted the hold and was stored as it came.
		return turnCancel{}, errNoTurnRunning
	case errors.Is(err, errInterruptUnsupported), errors.Is(err, errSessionEnded):
		// A definite refusal before anything was sent: disarm.
		r.mu.Lock()
		if r.interrupting == turnID {
			r.interrupting = ""
		}
		if r.cancelled.turnID == turnID {
			r.cancelled = turnCancel{}
		}
		r.mu.Unlock()
		return turnCancel{}, err
	default:
		// The frame may have reached the harness: the hold and the record
		// stay, and the turn's completion, cut or not, settles both.
		return turnCancel{}, err
	}
}

// settleCancelled is tc as stored: a completion of the turn a person
// cancelled that the harness cut (TURN_INTERRUPTED) becomes CANCELLED with
// who and when; a cancellation a harness sent itself is dropped. tc is
// returned as is otherwise, and never changed in place.
func settleCancelled(tc *harnessv1.TurnCompleted, c turnCancel) *harnessv1.TurnCompleted {
	ours := c.turnID != "" && tc.GetTurnId() == c.turnID && !tc.GetSuccess() &&
		tc.GetFailure() == harnessv1.TurnFailure_TURN_FAILURE_TURN_INTERRUPTED
	if !ours && tc.GetCancellation() == nil {
		return tc
	}
	out := proto.Clone(tc).(*harnessv1.TurnCompleted)
	out.Cancellation = nil
	if ours {
		out.Failure = harnessv1.TurnFailure_TURN_FAILURE_CANCELLED
		out.Error = "cancelled: a person cancelled the turn before it finished"
		out.Cancellation = &harnessv1.TurnCancellation{By: c.by, At: timestamppb.New(c.at)}
	}
	return out
}

// CancelTurnInput is the request of POST .../conversations/{conversationID}/cancel-turn.
type CancelTurnInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"conversationID" format:"uuid" doc:"Conversation id."`
	TurnID    string `query:"turn_id" required:"false" maxLength:"200" doc:"Cancel only if this is the turn running (a message's turn_id), so a repeated press cannot cancel the turn that started after it: 409 otherwise. Omit to cancel whichever turn is running."`
}

// CancelTurnOutput is the response of POST .../conversations/{conversationID}/cancel-turn.
type CancelTurnOutput struct {
	// Status is the success status Register applies (Operation.DefaultStatus).
	Status int
	Body   struct {
		TurnID      string    `json:"turn_id" doc:"The turn being cancelled."`
		CancelledBy string    `json:"cancelled_by" doc:"Who cancelled it: a user's OIDC subject, or token:<name> for a project token. A repeat answers the first cancel's."`
		CancelledAt time.Time `json:"cancelled_at" doc:"When the cancel was accepted."`
	}
}

// CancelTurn is POST .../conversations/{conversationID}/cancel-turn
// (IMM-2452): it cuts the running turn short and keeps the session and
// its harness (see above). 202: the harness has been asked; the turn's
// completion arrives on the event stream as failed with failure cancelled.
// 409: no turn is running (also when it ended first), its turn has not
// started yet, a send now is cutting it, the session ended or its run
// is on another server. 501: the harness cannot interrupt a turn.
func (a *SessionAPI) CancelTurn(ctx context.Context, in *CancelTurnInput) (*CancelTurnOutput, error) {
	defer a.wakeStream(in.SessionID)
	row, err := a.participantSession(ctx, in.ProjectID, in.SessionID)
	if err != nil {
		return nil, err
	}
	r := a.runner.activeSession(uuidString(row.ID))
	if r == nil {
		cur, err := a.q.GetSession(ctx, row.ID)
		if err != nil {
			return nil, a.internal(ctx, "read session", err)
		}
		if sessionInFlightStatus(cur.Status) {
			return nil, huma.Error409Conflict("the conversation's run is on another server; try again there")
		}
		return nil, huma.Error409Conflict(errNoTurnRunning.Error())
	}
	by, _ := actorFromContext(ctx)
	c, err := r.cancelTurn(ctx, by, in.TurnID)
	switch {
	case err == nil:
	case errors.Is(err, errInterruptUnsupported):
		return nil, huma.Error501NotImplemented(err.Error())
	case errors.Is(err, errNoTurnRunning), errors.Is(err, errSendNowBusy),
		errors.Is(err, errSendNowStarting), errors.Is(err, errSessionEnded):
		return nil, huma.Error409Conflict(err.Error())
	default:
		return nil, a.internal(ctx, "cancel turn", err)
	}
	a.log.Info("turn cancelled by a person",
		zap.String("scope", logging.ScopeAPI),
		zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("session_id", uuidString(row.ID)),
		zap.String("turn_id", c.turnID))
	out := &CancelTurnOutput{}
	out.Body.TurnID, out.Body.CancelledBy, out.Body.CancelledAt = c.turnID, c.by, c.at
	return out, nil
}
