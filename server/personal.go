package server

import (
	"context"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	coreserver "github.com/andrewmyhre/go-web-base/core/server"
	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Personal API tokens (IMM-2871). A personal token is a project_tokens row of
// scope db.TokenScopeUser: it acts as one user (the row's created_by), across
// every organization and project that user can reach, and is narrowed by the
// scopes it was minted with (db.PersonalTokenScopes).
//
// How the two halves decide a request:
//
//   - personalGate (here, run first by guard.Check) is the narrowing. A route
//     is reachable only if personalRoutes lists it for a scope the token
//     holds, and the default for every route not listed is deny: no admin
//     route, no token management, no settings, no other write.
//   - The rest of the guard is the user's own check. The request carries the
//     user as its Session (SessionFromContext), so the authorizer asks about
//     the user: a personal token reaches what the user can see (including the
//     personal organization's General project) and nothing the user cannot,
//     and it loses access the moment the user loses membership, or is
//     blocked, with nothing stored on the token to go stale.
//
// A personal token is never a Token (TokenFromContext is false for it), so
// the handlers that exist to refuse a project, organization or install token
// do not apply; the handlers meant for people only (token management, via
// signedInPerson) refuse it by name.

// PersonalToken is the personal token a request authenticated with.
type PersonalToken struct {
	ID   string
	Name string
	// User is the OIDC subject the token acts as.
	User string
	// Scopes are the scopes it was minted with.
	Scopes []string
}

// Has reports whether the token holds scope.
func (p *PersonalToken) Has(scope string) bool { return slices.Contains(p.Scopes, scope) }

type personalTokenKey struct{}

// PersonalTokenFromContext returns the personal token the request
// authenticated with, if it presented a valid one.
func PersonalTokenFromContext(ctx context.Context) (*PersonalToken, bool) {
	p, ok := ctx.Value(personalTokenKey{}).(*PersonalToken)
	return p, ok && p != nil
}

// notePersonalToken puts the token on the request context and records its
// user for the access log: the request is the user's.
func notePersonalToken(ctx context.Context, p *PersonalToken) context.Context {
	coreserver.NoteRequestUser(ctx, p.User)
	return context.WithValue(ctx, personalTokenKey{}, p)
}

// personalRoutes is the whole of what a personal token may call, keyed
// "METHOD pattern", with the scope that opens each route. A route that is not
// here is refused (personalGate), so adding a route to the API never widens a
// personal token.
//
// read_sessions: the project list and the activity list (how a client finds
// what to read), a project's session list, one session, its events and its
// event stream (the messages and their attachment records are events), and
// the project files a session shows (list, content, download, thumbnail and
// the /files link). send_messages: posting a message or prompt to a session.
// Each session route has its /conversations twin, which is the same route
// under its old name.
//
// OWNER DECISION (IMM-2871, review of PR 555): send_messages is the user
// sending a message, all of it. A personal token may therefore resume a
// session that has no run (SessionAPI.sendMessage falls through to resume)
// and may carry mentions (which invite people into the session). A project
// token cannot mention (422); a personal token is the user, so it can. This
// is deliberate, not an accident: the token acts as the user, who could do
// both by hand. Resume is bounded: a relaunch resets the session to Ask
// permission mode (resetPermissionMode, IMM-2591) unless a rollout or a
// person's restart recorded that it keeps its mode, so a resume does not by
// itself start unattended tool runs. TestPersonalTokenMayResumeAndMention
// pins it. Attribution: the stored message names the user alone, so every
// message sent with a personal token also writes a project audit row (kind
// token, action message, auditPersonalSend) and an api log line.
var personalRoutes = func() map[string]string {
	m := map[string]string{}
	add := func(scope, method string, paths ...string) {
		for _, p := range paths {
			m[method+" "+p] = scope
		}
	}
	both := func(p string) []string { return []string{p, SessionsPathOf(p)} }
	add(db.PersonalScopeReadSessions, http.MethodGet, ProjectsPath, ActivityPath)
	add(db.PersonalScopeReadSessions, http.MethodGet, both(ConversationsPath)...)
	add(db.PersonalScopeReadSessions, http.MethodGet, both(ConversationPath)...)
	add(db.PersonalScopeReadSessions, http.MethodGet, both(ConversationEventsPath)...)
	add(db.PersonalScopeReadSessions, http.MethodGet, both(ConversationEventsStreamPath)...)
	add(db.PersonalScopeReadSessions, http.MethodGet, ProjectFilesPath, ProjectFileContentPath, ProjectFileDownloadPath, ProjectFileThumbPath, ProjectFileLinkPath)
	add(db.PersonalScopeSendMessages, http.MethodPost, both(ConversationMessagesPath)...)
	// IMM-3079. manage_workflows: an organization's workflows (and, IMM-3082,
	// their YAML export and import), their steps, links and inputs, and the step editor's option lists. run_workflows: a
	// project's workflow list and its runs. The user's own role still decides
	// every call (Workflow Manager to manage, Workflows: Run in the project to
	// run). The handlers' refuseToken calls do not apply: a personal token is
	// never a Token, and its user is the run's started_by.
	add(db.PersonalScopeManageWorkflows, http.MethodGet, OrganizationWorkflowsPath, OrganizationWorkflowPath, WorkflowExportPath, WorkflowStepsPath, WorkflowStepPath, WorkflowStepOptionsPath, WorkflowLinksPath, WorkflowGroupsPath)
	add(db.PersonalScopeManageWorkflows, http.MethodPost, OrganizationWorkflowsPath, OrganizationWorkflowImportPath, WorkflowStepsPath, WorkflowLinksPath, WorkflowGroupsPath)
	add(db.PersonalScopeManageWorkflows, http.MethodPatch, OrganizationWorkflowPath, WorkflowStepPath, WorkflowGroupPath)
	add(db.PersonalScopeManageWorkflows, http.MethodPut, WorkflowStepsPath+"/layout")
	add(db.PersonalScopeManageWorkflows, http.MethodDelete, OrganizationWorkflowPath, WorkflowStepPath, WorkflowLinkPath, WorkflowGroupPath)
	add(db.PersonalScopeRunWorkflows, http.MethodGet, ProjectWorkflowsPath, ProjectWorkflowRunsPath, ProjectWorkflowRunPath)
	add(db.PersonalScopeRunWorkflows, http.MethodPost, ProjectWorkflowRunsPath, ProjectWorkflowRunCancelPath, ProjectWorkflowGateAnswerPath)
	return m
}()

// PersonalRoutes lists, as "METHOD pattern", every route a personal token may
// call, for the test that checks each is registered.
func PersonalRoutes() map[string]string {
	out := make(map[string]string, len(personalRoutes))
	for k, v := range personalRoutes {
		out[k] = v
	}
	return out
}

// personalGate decides whether a personal token may call a route at all. It
// returns 0 to let the request on to the user's own check, or the status and
// detail to refuse it with, and writes the rbac deny line. Public routes are
// not asked.
func (g *guard) personalGate(ctx context.Context, req coreserver.GuardRequest, pt *PersonalToken) (int, string) {
	scope, listed := personalRoutes[req.Method+" "+req.Path]
	if listed && pt.Has(scope) {
		return 0, ""
	}
	logging.New(g.log).Check(logging.RBACDecision{
		Subject:   pt.User,
		Domain:    db.Global,
		Object:    "personal-token",
		Action:    req.Method + " " + req.Path,
		Decision:  logging.Deny,
		RequestID: RequestIDFromContext(ctx),
	})
	if listed {
		return http.StatusForbidden, "a personal token does not have the " + scope + " scope here"
	}
	return http.StatusForbidden, "a personal token does not have access here: it reaches only the routes its scopes open"
}

// logPersonalUse records one use of a personal token under its user, with
// the token's name: the audit line of IMM-2871.
func (g *guard) logPersonalUse(ctx context.Context, req coreserver.GuardRequest, pt *PersonalToken) {
	g.log.Info("personal token used",
		zap.String("request_id", RequestIDFromContext(ctx)), zap.String("user", pt.User),
		zap.String("token", pt.ID), zap.String("token_name", pt.Name), zap.String("route", req.Method+" "+req.Path))
}

// personalSendAuditor is the audit write of a message sent with a personal
// token; *sqlc.Queries implements it.
type personalSendAuditor interface {
	InsertPersonalTokenMessageAudit(ctx context.Context, arg sqlc.InsertPersonalTokenMessageAuditParams) error
}

// auditPersonalSend writes the project audit row (kind token, action
// message) for a message the session accepted from a personal token. The
// stored message names the user alone (the token is the user), so this row,
// and the api log line, are what tell it from one the person typed. The
// message is already accepted, so a failure is logged, not returned.
func (a *SessionAPI) auditPersonalSend(ctx context.Context, in *SendConversationMessageInput) {
	pt, ok := PersonalTokenFromContext(ctx)
	if !ok {
		return
	}
	w, ok := a.q.(personalSendAuditor)
	if !ok {
		return
	}
	ctx = context.WithoutCancel(ctx)
	row, err := a.session(ctx, in.ProjectID, in.SessionID)
	if err == nil {
		err = writePersonalSendAudit(ctx, w, pt, row.ProjectID, uuidString(row.ID))
	}
	a.log.Info("message sent with a personal token", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("user", pt.User),
		zap.String("token", pt.ID), zap.String("token_name", pt.Name), zap.String("session", in.SessionID))
	if err != nil {
		a.log.Warn("personal token message audit row not written", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	}
}

// writePersonalSendAudit writes the audit row for a message pt sent to
// session in project: the user is the actor, and the subject names the token
// and the session.
func writePersonalSendAudit(ctx context.Context, w personalSendAuditor, pt *PersonalToken, project pgtype.UUID, session string) error {
	id, err := newUUID()
	if err != nil {
		return err
	}
	return w.InsertPersonalTokenMessageAudit(ctx, sqlc.InsertPersonalTokenMessageAuditParams{ID: id, ProjectID: project, Actor: pt.User,
		Subject: "personal token " + pt.Name + " (" + pt.ID + "): message to session " + session})
}
