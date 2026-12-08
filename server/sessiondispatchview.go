package server

import (
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// dispatchedChildren is kids as the session read lists them (IMM-2899). A
// child in flight here shows its live status, as its own read would. ends
// says when each ended child ended (IMM-3115).
func (a *SessionAPI) dispatchedChildren(kids []sqlc.Session, ends []sqlc.SessionEnd) []DispatchedChild {
	endedAt := make(map[pgtype.UUID]time.Time, len(ends))
	for _, e := range ends {
		if e.EndedAt.Valid {
			endedAt[e.SessionID] = e.EndedAt.Time
		}
	}
	var out []DispatchedChild
	for _, k := range kids {
		id := uuidString(k.ID)
		c := DispatchedChild{ID: id, Name: k.Title, Status: k.Status}
		if run := a.runner.activeSession(id); run != nil {
			c.Status, _ = run.live()
		}
		// After the live status: a child running here again (resumed before
		// its stored status moved) has no end, whatever session_ends says.
		if t, ok := endedAt[k.ID]; ok && childEnded(c.Status) {
			c.EndedAt = &t
		}
		if k.ParentToolCallID.Valid {
			c.ParentToolCallID = k.ParentToolCallID.String
		}
		out = append(out, c)
	}
	return out
}

// graftDispatched adds each of kids, the sessions the root agent of view
// dispatched (IMM-2899), to the root's children, as a sub-agent. A dispatched
// child runs in its own pod and its events are its own session's, so the
// parent's stream never says it started; without this the parent shows
// "waiting on a sub-agent" with nothing to open. The graft is of the read,
// never stored: the agent's id is the child's session id, its
// parent_tool_call_id is the dispatch call that started it, and session_id says
// its events are read from that session. A view with no root (nothing has said
// Hello) gets none, and a parent with no view at all has dispatched_children
// instead.
func (a *SessionAPI) graftDispatched(kids []sqlc.Session, view *LabView) {
	if view == nil || len(view.Roots) == 0 {
		return
	}
	root := &view.Roots[0]
	for _, k := range kids {
		id := uuidString(k.ID)
		agent := LabAgent{
			ID: id, ParentID: root.ID, Name: k.Title, Model: k.Model, Provider: k.ProviderName,
			State: dispatchedState(k.Status), SessionID: id,
			Tasks: []LabTask{}, Tools: []LabTool{}, PermissionRequests: []LabPermissionRequest{},
			QuestionRequests: []LabQuestionRequest{}, Children: []LabAgent{},
		}
		if k.ParentToolCallID.Valid {
			agent.ParentToolCallID = k.ParentToolCallID.String
		}
		if agent.Name == "" {
			agent.Name = "sub-agent"
		}
		// The child's own run knows more than its stored status: it can be
		// waiting on a person.
		if run := a.runner.activeSession(id); run != nil {
			if v := run.view(); v != nil && len(v.Roots) > 0 {
				agent.State, agent.Activity = v.Roots[0].State, v.Roots[0].Activity
				agent.LastMessage = v.Roots[0].LastMessage
				if len(v.Roots[0].PermissionRequests) > 0 || len(v.Roots[0].QuestionRequests) > 0 {
					agent.State = "AWAITING_PERMISSION"
				}
			}
		}
		agent.Terminal = agent.State == "STOPPED" || agent.State == "FAILED" || agent.State == "LOST"
		root.Children = append(root.Children, agent)
	}
}

// dispatchedState is the agent state of a child's stored status: a child that
// is between turns has ended its one task (it is single-reply), so idle reads
// as stopped.
func dispatchedState(status string) string {
	switch status {
	case SessionRunning:
		return "WORKING"
	case SessionQueued:
		return "STARTING"
	case SessionFailed, SessionInterrupted:
		return "FAILED"
	default:
		return "STOPPED"
	}
}
