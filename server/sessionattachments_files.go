package server

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/files/brokerclient"
)

// Attachments by project path (IMM-2432). A message may name a file of its
// project's files (such as one the UI uploaded to chat_attachments/ through
// the files write routes) instead of a URL. The API reads it through the
// files broker when it accepts the message, never by URL, as the sender:
// the sender must hold ProjectFiles: Read in the session's project.
// The bytes then follow the same path as a fetched attachment (the same
// caps, sniffing and delivery; the harness still copies it into
// attachments/<prompt_id>/), and the stored attachment records the
// project path so the log can link to the file. docs/sessions.md,
// Attachments.

// projectFilesRead is what a sender must hold to attach a project file.
// sessionsReadPermission is what a state stream needs besides the events permission (IMM-2648).
var sessionsReadPermission = Permission{Resource: AgentConversations, Verb: Read}

var projectFilesReadPermission = Permission{Resource: ProjectFiles, Verb: Read}

// ProjectFileAccess is how the session handlers decide that a sender
// may read a project's files: the authorizer for a signed-in user, and the
// role table for a project token (as the guard does for the files routes).
type ProjectFileAccess struct {
	Authorizer Authorizer
	Roles      RoleAuthorizer
}

// WithProjectFiles lets a message attach files of its project by path
// (IMM-2432): reader is the files broker's read side (nil leaves
// attachments by path refused with 503) and access decides who may. Without
// access every attachment by path is refused with 403 (it fails closed).
func (a *SessionAPI) WithProjectFiles(reader ProjectFileReader, access ProjectFileAccess) *SessionAPI {
	a.attachmentFiles, a.fileAccess = reader, access
	return a
}

// mayReadProjectFiles reports whether the caller holds ProjectFiles: Read
// in project. A project token holds it only for its own project and only
// when its role grants it. It fails closed: no authorizer, an unreadable
// project or an error is a no.
func (a *SessionAPI) mayReadProjectFiles(ctx context.Context, project pgtype.UUID) bool {
	return a.mayInProject(ctx, project, projectFilesReadPermission)
}

// mayInProject is mayReadProjectFiles for any role permission perm held in
// project, decided by the same wiring (IMM-2648 uses it for
// AgentConversations: Read on the state stream).
func (a *SessionAPI) mayInProject(ctx context.Context, project pgtype.UUID, perm Permission) bool {
	if t, ok := TokenFromContext(ctx); ok {
		if !a.tokenInProject(ctx, t, project) {
			return false
		}
		ok, err := t.Allows(a.fileAccess.Roles, string(perm.Resource), string(perm.Verb))
		return err == nil && ok
	}
	s, ok := SessionFromContext(ctx)
	if !ok || a.fileAccess.Authorizer == nil {
		return false
	}
	p, err := a.q.GetProject(ctx, project)
	if err != nil {
		return false
	}
	scope := db.Scope{Project: uuidString(project), Organization: organizationDomainOf(uuidString(p.OrganizationID))}
	ok, err = a.fileAccess.Authorizer.Authorize(s.UserID, scope, string(perm.Resource), string(perm.Verb))
	return err == nil && ok
}

// tokenInProject reports whether token t reaches project: a project token its
// own project, an organization token any project its organization owns (read
// from the project row), an install token none (it holds no project
// permission). It fails closed on a store error or a scope it does not know.
func (a *SessionAPI) tokenInProject(ctx context.Context, t *Token, project pgtype.UUID) bool {
	switch t.Scope {
	case db.TokenScopeProject:
		return t.ProjectID != "" && t.ProjectID == uuidString(project)
	case db.TokenScopeOrganization:
		p, err := a.q.GetProject(ctx, project)
		return err == nil && t.OrganizationID != "" && t.OrganizationID == uuidString(p.OrganizationID)
	}
	return false
}

// checkProjectFileAccess refuses, before anything is read, a message that
// names a project file when the broker is not configured (503) or the
// sender may not read the project's files (403).
func (a *SessionAPI) checkProjectFileAccess(ctx context.Context, project pgtype.UUID, reqs []attachmentRequest) error {
	named := false
	for _, r := range reqs {
		named = named || r.projectPath != ""
	}
	if !named {
		return nil
	}
	if !a.mayReadProjectFiles(ctx, project) {
		return huma.Error403Forbidden("attaching a project file needs " + projectFilesReadPermission.String() + " in the project")
	}
	if a.attachmentFiles == nil {
		return huma.Error503ServiceUnavailable("project files are not available: the files broker is not configured on this server")
	}
	return nil
}

// pathReader reads the bytes of one attachment named by project path.
type pathReader func(ctx context.Context, i int, r attachmentRequest) ([]byte, error)

// readProjectFile is a pathReader over the files broker for project (its
// canonical uuid): at most maxAttachmentBytes, non-empty. The broker
// confines the path to the project's folder, so a path that escapes it is
// refused there too.
func (a *SessionAPI) readProjectFile(project string) pathReader {
	return func(ctx context.Context, i int, r attachmentRequest) ([]byte, error) {
		c, err := a.attachmentFiles.Content(ctx, project, r.projectPath, brokerclient.ReadOptions{})
		if err != nil {
			return nil, a.pathReadError(ctx, i, err)
		}
		defer c.Body.Close()
		if c.Size > maxAttachmentBytes {
			return nil, &attachmentFetchError{i: i, msg: fmt.Sprintf("the file is larger than %d bytes", maxAttachmentBytes)}
		}
		data, err := io.ReadAll(io.LimitReader(c.Body, maxAttachmentBytes+1))
		if err != nil {
			return nil, a.pathReadError(ctx, i, err)
		}
		if len(data) > maxAttachmentBytes {
			return nil, &attachmentFetchError{i: i, msg: fmt.Sprintf("the file is larger than %d bytes", maxAttachmentBytes)}
		}
		if len(data) == 0 {
			return nil, &attachmentFetchError{i: i, msg: "the file is empty"}
		}
		return data, nil
	}
}

// pathReadError is a failed read of a project file as the API answers it: a
// path the caller can fix is a 422 naming the attachment, a files service
// that is busy, down or failing is a 502 (transient), and the caller going
// away is its context error.
func (a *SessionAPI) pathReadError(ctx context.Context, i int, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	switch {
	case errors.Is(err, brokerclient.ErrNotFound):
		return &attachmentFetchError{i: i, msg: "no such file in the project's files"}
	case errors.Is(err, brokerclient.ErrUnprocessable):
		return &attachmentFetchError{i: i, msg: "the project path is not a file"}
	case errors.Is(err, brokerclient.ErrBadRequest), errors.Is(err, brokerclient.ErrForbidden):
		return &attachmentFetchError{i: i, msg: "the project path cannot be read"}
	case errors.Is(err, brokerclient.ErrTooLarge):
		return &attachmentFetchError{i: i, msg: fmt.Sprintf("the file is larger than %d bytes", maxAttachmentBytes)}
	}
	a.log.Warn("session: read project file attachment failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Int("attachment", i), zap.Error(err))
	return &attachmentFetchError{i: i, msg: "the project's files could not be read", transient: true}
}
