package server

import (
	"context"

	"github.com/danielgtaylor/huma/v2"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The read marker (IMM-2505): the last stored event of a session that
// a person has seen, kept per person, so the Sessions dashboard can show a
// session as idle with unread messages. The marker only moves forward
// and is private: it is keyed by the caller's own subject, and no route
// reads or writes another person's.

// ConversationReadPath is where a person advances their read marker.
const ConversationReadPath = ConversationPath + "/read"

// MarkConversationReadInput is the request of PUT .../conversations/{id}/read.
type MarkConversationReadInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"conversationID" format:"uuid" doc:"Conversation id."`
	Body      struct {
		Seq int64 `json:"seq" minimum:"0" doc:"The highest event seq the person has seen: the seq of the last event the page shows (GET .../events, or the stream's id). Only ever moves the marker forward, so a smaller seq than the stored one changes nothing, and it is capped at the conversation's last stored event."`
	}
}

// MarkConversationReadOutput is the response of PUT .../conversations/{id}/read.
type MarkConversationReadOutput struct {
	Body struct {
		Seq int64 `json:"seq" doc:"The caller's marker after the write: the larger of the stored one and the one sent, at most the conversation's last stored event."`
	}
}

// MarkRead is PUT .../conversations/{conversationID}/read. It needs the same
// permission as reading the session, and a ReadOwn caller reaches only
// its own sessions (404 for another's, as everywhere). A project token
// is refused: a marker is a person's.
func (a *SessionAPI) MarkRead(ctx context.Context, in *MarkConversationReadInput) (*MarkConversationReadOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error403Forbidden("a read marker belongs to a signed-in person")
	}
	row, err := a.session(ctx, in.ProjectID, in.SessionID)
	if err != nil {
		return nil, err
	}
	// Unread is per person: wake only this person's streams (IMM-2649).
	defer a.listingChangedFor(s.UserID)
	seq, err := a.q.UpsertSessionRead(ctx, sqlc.UpsertSessionReadParams{UserID: s.UserID, SessionID: row.ID, Seq: in.Body.Seq})
	if err != nil {
		return nil, a.internal(ctx, "advance read marker", err)
	}
	out := &MarkConversationReadOutput{}
	out.Body.Seq = seq
	return out, nil
}
