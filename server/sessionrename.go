package server

import (
	"context"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Renaming a session (IMM-2610). The title is given at create; this
// changes it later. The route needs AgentConversations: Patch (a
// Contributor's, so neither project token role holds it), and the handler
// then lets only the person who started the session, or one who holds
// AgentConversations: Delete in the project (a Project Manager and above, the
// same line Delete draws for removing a session others share), change
// it. Everyone else is 403. The change and its audit row (kind
// conversation_title) are one statement. updated_at does not move, so a
// rename does not reorder the lists.

// maxSessionTitle is the longest title, in characters, as at create.
const maxSessionTitle = 200

// convDeletePermission is what makes a person a manager of the project's
// sessions, who may rename one they did not start.
var convDeletePermission = Permission{Resource: AgentConversations, Verb: Delete}

// validSessionTitle trims title and reports it, or why it is refused:
// 1 to 200 characters after trimming and no control character (a newline,
// a tab or a NUL).
func validSessionTitle(title string) (string, string) {
	t := strings.TrimSpace(title)
	switch {
	case t == "":
		return "", "title must not be empty"
	case utf8.RuneCountInString(t) > maxSessionTitle:
		return "", "title must be at most 200 characters"
	case strings.IndexFunc(t, unicode.IsControl) >= 0:
		return "", "title must not contain a newline or other control character"
	}
	return t, ""
}

// defaultSessionTitle is the title of a session created without one
// (IMM-2712): its project's name. A project name is checked only for
// length, so it may hold a newline or a NUL; singleLine turns those into
// spaces, and the result is cut to the title limit on a rune boundary. It
// then goes through validSessionTitle, so a default always passes the rules
// a rename does. validSessionTitle returns "" for a name with nothing left,
// and the session stays untitled. (That return is also the belt-and-braces
// guard: the cut and singleLine leave only text validSessionTitle accepts,
// so no case reaches an error here.)
func defaultSessionTitle(projectName string) string {
	t := singleLine(projectName)
	if rs := []rune(t); len(rs) > maxSessionTitle {
		t = string(rs[:maxSessionTitle])
	}
	v, _ := validSessionTitle(t)
	return v
}

// RenameConversationInput is the request of PATCH .../conversations/{conversationID}.
type RenameConversationInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SessionID string `path:"conversationID" format:"uuid" doc:"Conversation id."`
	Body      struct {
		Title string `json:"title" maxLength:"1000" doc:"The new title: trimmed, then 1 to 200 characters with no newline or other control character (422 otherwise)."`
	}
}

// RenameConversationOutput is the response of PATCH .../conversations/{conversationID}.
type RenameConversationOutput struct {
	Body struct {
		Conversation Conversation `json:"conversation" doc:"The conversation with its new title."`
	}
}

// Rename is PATCH .../conversations/{conversationID}.
func (a *SessionAPI) Rename(ctx context.Context, in *RenameConversationInput) (*RenameConversationOutput, error) {
	defer a.wakeStream(in.SessionID)
	by, ok := actorFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	row, err := a.session(ctx, in.ProjectID, in.SessionID)
	if err != nil {
		return nil, err
	}
	title, bad := validSessionTitle(in.Body.Title)
	if bad != "" {
		return nil, huma.Error422UnprocessableEntity(bad, &huma.ErrorDetail{Location: "body.title", Message: bad})
	}
	if row.CreatedBy != by && !a.mayHold(ctx, by, row.ProjectID, convDeletePermission) {
		return nil, huma.Error403Forbidden("only the person who started the conversation, or a project manager, can rename it")
	}
	auditID, err := newUUID()
	if err != nil {
		return nil, a.internal(ctx, "mint audit id", err)
	}
	defer a.listingChanged(row.ProjectID)
	set, err := a.q.RenameSession(ctx, sqlc.RenameSessionParams{
		ID: row.ID, ProjectID: row.ProjectID, Title: title, AuditID: auditID, RenamedBy: by,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, errNoSuchSession()
		}
		return nil, a.internal(ctx, "rename session", err)
	}
	a.log.Info("session renamed",
		zap.String("scope", logging.ScopeAPI),
		zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("session_id", uuidString(row.ID)),
		zap.String("by", by))
	row.Title = set.Title
	out := &RenameConversationOutput{}
	out.Body.Conversation = a.fromRow(row, a.runner.activeSession(uuidString(row.ID)))
	return out, nil
}
