// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"context"
	"errors"

	"github.com/danielgtaylor/huma/v2"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/harness/state"
)

// Dismissing an agent (IMM-2625): the Agents dialog lists a failed
// sub-agent until a person dismisses it. Dismiss reuses the retirement the
// sweep applies to a finished sub-agent after state.FinishedAgentTTL
// (IMM-2584), for that one agent now: the hub's state tree drops it and a
// harness snapshot that still lists it does not bring it back. The tree lives
// with the session's run, so the dismissal holds for the run on every
// device and across a reload, and a run that ends has no live view to list
// it in. The event stream is untouched: the agent's events stay in the
// session.

// agentRetirer is what a LabSession offers when it can retire a finished
// agent; the hub's Session does. Optional, so other LabSession
// implementations need not change.
type agentRetirer interface {
	RetireAgent(agentID string) error
}

// DismissAgentInput is the request of POST .../conversations/{conversationID}/agents/{agentID}/dismiss.
type DismissAgentInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"conversationID" format:"uuid" doc:"Conversation id."`
	AgentID   string `path:"agentID" maxLength:"200" doc:"The agent's id, as the live view names it."`
}

// DismissAgentOutput is the response of POST .../conversations/{conversationID}/agents/{agentID}/dismiss.
type DismissAgentOutput struct {
	Body struct {
		AgentID string `json:"agent_id" doc:"The agent that was dismissed."`
	}
}

// DismissAgent is POST .../conversations/{conversationID}/agents/{agentID}/dismiss.
func (a *SessionAPI) DismissAgent(ctx context.Context, in *DismissAgentInput) (*DismissAgentOutput, error) {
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
		return nil, huma.Error409Conflict(errSessionEnded.Error())
	}
	r.mu.Lock()
	sess, closing := r.session, r.closing
	r.mu.Unlock()
	if closing {
		return nil, huma.Error409Conflict(errSessionEnded.Error())
	}
	ret, ok := sess.(agentRetirer)
	if !ok {
		return nil, huma.Error501NotImplemented("the conversation's harness session cannot retire an agent")
	}
	switch err := ret.RetireAgent(in.AgentID); {
	case err == nil:
	case errors.Is(err, state.ErrNoAgent):
		return nil, huma.Error404NotFound("the live view holds no agent with that id")
	case errors.Is(err, state.ErrNotRetirable):
		return nil, huma.Error409Conflict(err.Error())
	default:
		return nil, a.internal(ctx, "dismiss agent", err)
	}
	// The Agents dialog lists the agent no more; nothing is stored, so wake the lists (IMM-2649).
	a.listingChanged(row.ProjectID)
	a.log.Info("agent dismissed by a person",
		zap.String("scope", logging.ScopeAPI),
		zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("session_id", uuidString(row.ID)),
		zap.String("agent_id", in.AgentID))
	out := &DismissAgentOutput{}
	out.Body.AgentID = in.AgentID
	return out, nil
}
