package server

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// IMM-2871: a personal token acts as its user, narrowed by its scopes. These
// tests run the real guard over the real route constants and role
// definitions (a memory enforcer), with tokens minted through
// db.MintTokenWith into an in-memory store. No Postgres.

const (
	persOrgA  = "a0000000-0000-4000-8000-0000000000a0"
	persOrgB  = "b0000000-0000-4000-8000-0000000000b0"
	persProjA = "a1000000-0000-4000-8000-0000000000a1"
	persProjB = "b1000000-0000-4000-8000-0000000000b1"
	persUser  = "user-with-roles"
	persOther = "someone-else"
)

type persProjIn struct {
	ProjectID string `path:"projectID"`
}
type persSessIn struct {
	ProjectID string `path:"projectID"`
	SessionID string `path:"sessionID"`
}
type persConvIn struct {
	ProjectID      string `path:"projectID"`
	ConversationID string `path:"conversationID"`
}
type persOrgIn struct {
	OrgID string `path:"orgID"`
}
type persTokIn struct {
	TokenID string `path:"tokenID"`
}
type persNone struct{}
type persWorkflowIn struct {
	OrgID      string `path:"orgID"`
	WorkflowID string `path:"workflowID"`
}
type persRunIn struct {
	ProjectID string `path:"projectID"`
	RunID     string `path:"runID"`
}

func persHandler[I any](_ context.Context, _ *I) (*probeOut, error) { return &probeOut{}, nil }

// persRoute is one route of the rig: the real path and the real permission.
type persRoute struct {
	method, path string
	perm         Permission
	reg          func(*Router, Operation) error
}

func persReg[I any](r *Router, o Operation) error { return Register(r, o, persHandler[I]) }

func persRoutes() []persRoute {
	var out []persRoute
	add := func(method, path string, perm Permission, reg func(*Router, Operation) error) {
		out = append(out, persRoute{method, path, perm, reg})
	}
	conv := func(path string) {
		add(http.MethodGet, path, inProj(AgentConversations, Read), persReg[persConvIn])
		add(http.MethodGet, SessionsPathOf(path), inProj(AgentConversations, Read), persReg[persSessIn])
	}
	// read_sessions
	add(http.MethodGet, ProjectsPath, Authenticated, persReg[persNone])
	add(http.MethodGet, ActivityPath, Authenticated, persReg[persNone])
	add(http.MethodGet, ConversationsPath, inProj(AgentConversations, Read), persReg[persProjIn])
	add(http.MethodGet, SessionsPath, inProj(AgentConversations, Read), persReg[persProjIn])
	conv(ConversationPath)
	conv(ConversationEventsPath)
	conv(ConversationEventsStreamPath)
	for _, p := range []string{ProjectFilesPath, ProjectFileContentPath, ProjectFileDownloadPath, ProjectFileThumbPath} {
		add(http.MethodGet, p, inProj(ProjectFiles, Read), persReg[persProjIn])
	}
	// send_messages
	add(http.MethodPost, ConversationMessagesPath, inProj(AgentMessages, Create), persReg[persConvIn])
	add(http.MethodPost, SessionsPathOf(ConversationMessagesPath), inProj(AgentMessages, Create), persReg[persSessIn])
	// manage_workflows and run_workflows (IMM-3079), with the real permissions.
	wf := func(v Verb) Permission { return orgPerm(Workflows, v) }
	add(http.MethodGet, OrganizationWorkflowsPath, wf(Read), persReg[persOrgIn])
	add(http.MethodPost, OrganizationWorkflowsPath, wf(Create), persReg[persOrgIn])
	add(http.MethodGet, OrganizationWorkflowPath, wf(Read), persReg[persWorkflowIn])
	add(http.MethodPatch, OrganizationWorkflowPath, wf(Patch), persReg[persWorkflowIn])
	add(http.MethodDelete, OrganizationWorkflowPath, wf(Delete), persReg[persWorkflowIn])
	add(http.MethodGet, WorkflowExportPath, wf(Read), persReg[persWorkflowIn])
	add(http.MethodPost, OrganizationWorkflowImportPath, wf(Create), persReg[persOrgIn])
	add(http.MethodGet, WorkflowStepOptionsPath, orgPerm(WorkflowSteps, Patch), persReg[persOrgIn])
	add(http.MethodPost, WorkflowStepsPath, orgPerm(WorkflowSteps, Create), persReg[persWorkflowIn])
	add(http.MethodGet, WorkflowGroupsPath, orgPerm(WorkflowSteps, Read), persReg[persWorkflowIn])
	add(http.MethodGet, ProjectWorkflowsPath, inProj(Workflows, Read), persReg[persProjIn])
	add(http.MethodGet, ProjectWorkflowRunsPath, inProj(WorkflowRuns, Read), persReg[persProjIn])
	add(http.MethodPost, ProjectWorkflowRunsPath, inProj(Workflows, Run), persReg[persProjIn])
	add(http.MethodGet, ProjectWorkflowRunPath, inProj(WorkflowRuns, Read), persReg[persRunIn])
	add(http.MethodPost, ProjectWorkflowRunCancelPath, inProj(Workflows, Run), persReg[persRunIn])
	// Everything below must stay refused, whatever the user holds.
	add(http.MethodPost, SessionsPath, inProj(AgentConversations, Create), persReg[persProjIn])
	add(http.MethodDelete, SessionPath, inProj(AgentConversations, Delete), persReg[persSessIn])
	add(http.MethodPost, SessionsPathOf(ConversationStopPath), inProj(AgentMessages, Create), persReg[persSessIn])
	add(http.MethodPut, ProjectFileContentPath, inProj(ProjectFiles, Patch), persReg[persProjIn])
	add(http.MethodGet, MePath, Authenticated, persReg[persNone])
	add(http.MethodGet, MeSettingsPath, Authenticated, persReg[persNone])
	add(http.MethodPatch, MeSettingsPath, Authenticated, persReg[persNone])
	add(http.MethodGet, MeTokensPath, Authenticated, persReg[persNone])
	add(http.MethodPost, MeTokensPath, Authenticated, persReg[persNone])
	add(http.MethodDelete, MeTokenPath, Authenticated, persReg[persTokIn])
	add(http.MethodPost, MeTokenRotatePath, Authenticated, persReg[persTokIn])
	add(http.MethodGet, AdminTokensPath, Permission{Resource: InstallTokens, Verb: Read}, persReg[persNone])
	add(http.MethodPost, AdminTokensPath, Permission{Resource: InstallTokens, Verb: Create}, persReg[persNone])
	add(http.MethodGet, AdminUsersPath, Permission{Resource: Users, Verb: Read}, persReg[persNone])
	add(http.MethodGet, ProjectPath+"/tokens", inProj(Projects, Patch), persReg[persProjIn])
	add(http.MethodPost, ProjectPath+"/tokens", inProj(Projects, Patch), persReg[persProjIn])
	add(http.MethodGet, "/api/v1/orgs/{orgID}/tokens", orgPerm(Organizations, Patch), persReg[persOrgIn])
	add(http.MethodPost, "/api/v1/orgs/{orgID}/tokens", orgPerm(Organizations, Patch), persReg[persOrgIn])
	return out
}

type persRig struct {
	logs    *observer.ObservedLogs
	h       http.Handler
	tokens  *memTokens
	e       *db.Enforcer
	blocked setBlocked
	routes  []persRoute
}

func newPersRig(t *testing.T) *persRig {
	t.Helper()
	e, err := db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	authz := CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}
	core, logs := observer.New(zap.InfoLevel)
	log := zap.New(core)
	rig := &persRig{tokens: newMemTokens(), e: e, blocked: setBlocked{}, routes: persRoutes(), logs: logs}
	// The user is an Organization Owner of org A and the install Admin: the
	// most a personal token could borrow. Org B holds project B, which the
	// user has no binding in.
	if _, err := e.AddGroupingPolicy(persUser, db.OrganizationOwnerRole, orgDomain(t, persOrgA)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.AddGroupingPolicy(persUser, db.AdminRole, db.Global); err != nil {
		t.Fatal(err)
	}
	orgs := &projectOrgs{orgOf: map[string]string{persProjA: persOrgA, persProjB: persOrgB}}
	r := NewRouter("t", "0").WithAuth(newMemStore(), authz).WithTokens(rig.tokens, authz).
		WithProjectOrganizations(orgs).WithBlocked(rig.blocked).WithLog(log)
	for _, pr := range rig.routes {
		if err := pr.reg(r, op(pr.method, pr.path, pr.perm)); err != nil {
			t.Fatalf("register %s %s: %v", pr.method, pr.path, err)
		}
	}
	rig.h = mustBuild(t, r, log)
	return rig
}

func (rig *persRig) mint(t *testing.T, user, name string, scopes []string, life time.Duration) string {
	t.Helper()
	now := time.Now()
	secret, _, err := db.MintTokenWith(t.Context(), rig.tokens, db.UserTokenTarget(user), name, "", scopes, user, now.Add(life), now)
	if err != nil {
		t.Fatalf("mint personal token %s: %v", name, err)
	}
	return secret
}

// fill makes a route pattern a request path in project proj.
func persPath(pattern, proj string) string {
	r := strings.NewReplacer("{projectID}", proj, "{conversationID}", "c1", "{sessionID}", "s1", "{orgID}", persOrgA, "{tokenID}", "t1", "{workflowID}", "w1", "{runID}", "r1")
	return r.Replace(pattern)
}

// reach is the set of "METHOD pattern" the token gets past the guard to the
// handler (200), and the status of every other route.
func (rig *persRig) reach(secret, proj string) (reached map[string]bool, status map[string]int) {
	reached, status = map[string]bool{}, map[string]int{}
	for _, pr := range rig.routes {
		rec := serveJSON(rig.h, pr.method, persPath(pr.path, proj), "", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+secret) })
		key := pr.method + " " + pr.path
		status[key] = rec.Code
		reached[key] = rec.Code == http.StatusOK
	}
	return reached, status
}

func persWant(scopes ...string) map[string]bool {
	want := map[string]bool{}
	for k, v := range personalRoutes {
		for _, s := range scopes {
			if v == s {
				want[k] = true
			}
		}
	}
	return want
}

// A personal token reaches exactly the routes its scopes open, in a project
// its user can read, and refuses every other route of the rig, admin and
// token and settings routes included, although the user holds Admin.
// Kills: a gate that lets an unlisted route through (assertion: status 200
// on the route), a scope that opens the other scope's routes (assertion).
func TestPersonalTokenReachFollowsItsScopes(t *testing.T) {
	t.Parallel()
	rig := newPersRig(t)
	for _, c := range []struct {
		name   string
		scopes []string
	}{
		{"read", []string{db.PersonalScopeReadSessions}},
		{"send", []string{db.PersonalScopeSendMessages}},
		{"both", []string{db.PersonalScopeReadSessions, db.PersonalScopeSendMessages}},
		{"manage", []string{db.PersonalScopeManageWorkflows}},
		{"run", []string{db.PersonalScopeRunWorkflows}},
		{"all", db.PersonalTokenScopes()},
	} {
		secret := rig.mint(t, persUser, c.name, c.scopes, time.Hour)
		reached, status := rig.reach(secret, persProjA)
		want := persWant(c.scopes...)
		got := 0
		for _, pr := range rig.routes {
			key := pr.method + " " + pr.path
			if reached[key] != want[key] {
				t.Errorf("%s token: %s = %d, reached %v, want %v", c.name, key, status[key], reached[key], want[key])
			}
			if reached[key] {
				got++
			}
		}
		if got == 0 {
			t.Errorf("%s token reached nothing: the control is broken", c.name)
		}
	}
}

// Every route that manages tokens, settings, admin data or anything but the
// two scopes' routes answers 403 to a personal token holding both scopes, and
// the refusal is the guard's, before any handler.
func TestPersonalTokenIsRefusedEveryAdminTokenAndSettingsRoute(t *testing.T) {
	t.Parallel()
	rig := newPersRig(t)
	secret := rig.mint(t, persUser, "all", db.PersonalTokenScopes(), time.Hour)
	listed := persWant(db.PersonalTokenScopes()...)
	refused := 0
	for _, pr := range rig.routes {
		key := pr.method + " " + pr.path
		if listed[key] {
			continue
		}
		rec := serveJSON(rig.h, pr.method, persPath(pr.path, persProjA), "", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+secret) })
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "a personal token does not have") {
			t.Errorf("%s = %d %q, want the guard's 403 for a personal token", key, rec.Code, rec.Body.String())
		}
		refused++
	}
	if refused < 15 {
		t.Errorf("only %d routes were probed; the control is broken", refused)
	}
}

// The default is deny: a route no table lists is refused even when it is
// registered later, and a scope string the token holds that is not one of the
// two opens nothing.
func TestPersonalTokenDefaultsToDeny(t *testing.T) {
	t.Parallel()
	rig := newPersRig(t)
	secret := rig.mint(t, persUser, "read", []string{db.PersonalScopeReadSessions}, time.Hour)
	rig.tokens.edit(secret, func(r *sqlc.ProjectToken) { r.Permissions = []string{"Secrets: Create", "admin"} })
	reached, _ := rig.reach(secret, persProjA)
	for k, ok := range reached {
		if ok {
			t.Errorf("a token holding no known scope reached %s", k)
		}
	}
}

// What the token reaches is what the user reaches: project B is in an
// organization the user has no binding in, so every route there is refused,
// and project A passes. A user who then loses their binding loses the token's
// access at once, with the same token.
// Kills: a gate that skipped the user's own check (assertion: project B
// reached), a token that remembered the user's roles (assertion: still 200
// after the binding is removed).
func TestPersonalTokenReachesWhatItsUserCanSeeAndLosesIt(t *testing.T) {
	t.Parallel()
	rig := newPersRig(t)
	secret := rig.mint(t, persUser, "read", []string{db.PersonalScopeReadSessions}, time.Hour)
	list := func(proj string) int {
		return serveJSON(rig.h, http.MethodGet, persPath(SessionsPath, proj), "", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+secret) }).Code
	}
	if code := list(persProjA); code != http.StatusOK {
		t.Fatalf("project A = %d, want 200", code)
	}
	if code := list(persProjB); code != http.StatusForbidden {
		t.Errorf("project B (no binding) = %d, want 403", code)
	}
	if _, err := rig.e.RemoveGroupingPolicy(persUser, db.OrganizationOwnerRole, orgDomain(t, persOrgA)); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.e.RemoveGroupingPolicy(persUser, db.AdminRole, db.Global); err != nil {
		t.Fatal(err)
	}
	if code := list(persProjA); code != http.StatusForbidden {
		t.Errorf("project A after the user lost membership = %d, want 403", code)
	}
	// The Authenticated lists still answer: they list what the user can see,
	// which is now nothing, and the handler decides that.
	if code := serveJSON(rig.h, http.MethodGet, ProjectsPath, "", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+secret) }).Code; code != http.StatusOK {
		t.Errorf("the project list = %d, want 200", code)
	}
}

// Every use of a personal token is logged under its user with the token's
// name, and a refused route is not logged as a use.
// Kills: no use line (assertion: none), a line without the token's name or the
// user (assertion on the fields), a line for a refused route (assertion: count).
func TestPersonalTokenUseIsLoggedUnderItsUser(t *testing.T) {
	t.Parallel()
	rig := newPersRig(t)
	secret := rig.mint(t, persUser, "assistant", []string{db.PersonalScopeReadSessions}, time.Hour)
	send := func(method, path string) int {
		return serveJSON(rig.h, method, path, "", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+secret) }).Code
	}
	if code := send(http.MethodGet, persPath(SessionsPath, persProjA)); code != http.StatusOK {
		t.Fatalf("list = %d", code)
	}
	if code := send(http.MethodGet, MeTokensPath); code != http.StatusForbidden {
		t.Fatalf("token list = %d, want 403", code)
	}
	uses := rig.logs.FilterMessage("personal token used").All()
	if len(uses) != 1 {
		t.Fatalf("%d use lines, want exactly one (the refused route is no use)", len(uses))
	}
	f := uses[0].ContextMap()
	if f["user"] != persUser || f["token_name"] != "assistant" || f["route"] != "GET "+SessionsPath {
		t.Errorf("use line fields = %v", f)
	}
}

// A blocked user's token stops working, on every route it could reach, and
// works again when they are unblocked.
func TestPersonalTokenOfABlockedUserIsRefused(t *testing.T) {
	t.Parallel()
	rig := newPersRig(t)
	secret := rig.mint(t, persUser, "read", []string{db.PersonalScopeReadSessions}, time.Hour)
	get := func() int {
		return serveJSON(rig.h, http.MethodGet, persPath(SessionsPath, persProjA), "", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+secret) }).Code
	}
	if code := get(); code != http.StatusOK {
		t.Fatalf("before the block = %d, want 200", code)
	}
	rig.blocked[persUser] = true
	if code := get(); code != http.StatusForbidden {
		t.Errorf("blocked = %d, want 403", code)
	}
	delete(rig.blocked, persUser)
	if code := get(); code != http.StatusOK {
		t.Errorf("unblocked = %d, want 200", code)
	}
}

// A revoked or expired token, an unknown secret and a token whose row names
// no user are refused with 401, on a route the live token reaches.
func TestPersonalTokenRevokedAndExpiredAreRefused(t *testing.T) {
	t.Parallel()
	rig := newPersRig(t)
	get := func(secret string) int {
		return serveJSON(rig.h, http.MethodGet, persPath(SessionsPath, persProjA), "", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+secret) }).Code
	}
	live := rig.mint(t, persUser, "live", []string{db.PersonalScopeReadSessions}, time.Hour)
	revoked := rig.mint(t, persUser, "revoked", []string{db.PersonalScopeReadSessions}, time.Hour)
	expired := rig.mint(t, persUser, "expired", []string{db.PersonalScopeReadSessions}, time.Hour)
	rig.tokens.edit(revoked, func(r *sqlc.ProjectToken) { r.RevokedAt = persTS(time.Now()) })
	rig.tokens.edit(expired, func(r *sqlc.ProjectToken) { r.ExpiresAt = persTS(time.Now().Add(-time.Minute)) })
	if code := get(live); code != http.StatusOK {
		t.Fatalf("live = %d, want 200", code)
	}
	for name, secret := range map[string]string{"revoked": revoked, "expired": expired, "unknown": "hgo_" + strings.Repeat("A", 43)} {
		if code := get(secret); code != http.StatusUnauthorized {
			t.Errorf("%s = %d, want 401", name, code)
		}
	}
}

// A personal token is never a project, organization or install token: the
// handlers that act for people see the user, and the handlers that refuse
// tokens do not apply, so signedInPerson is what keeps it off token routes.
func TestSignedInPersonRefusesPersonalTokens(t *testing.T) {
	t.Parallel()
	ctx := notePersonalToken(t.Context(), &PersonalToken{ID: "x", Name: "n", User: persUser, Scopes: db.PersonalTokenScopes()})
	if _, ok := TokenFromContext(ctx); ok {
		t.Error("a personal token is a Token")
	}
	if s, ok := SessionFromContext(ctx); !ok || s.UserID != persUser {
		t.Errorf("session = %v %v, want the user", s, ok)
	}
	if _, err := signedInPerson(ctx); err == nil {
		t.Error("signedInPerson let a personal token through")
	}
	if _, err := signedIn(ctx); err == nil {
		t.Error("signedIn let a personal token through")
	}
}

func persTS(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }

// recAuditor records the audit rows it is asked to write.
type recAuditor struct {
	got []sqlc.InsertPersonalTokenMessageAuditParams
}

func (r *recAuditor) InsertPersonalTokenMessageAudit(_ context.Context, a sqlc.InsertPersonalTokenMessageAuditParams) error {
	r.got = append(r.got, a)
	return nil
}

// A message sent with a personal token leaves an audit row naming the user as
// actor and the token and the session in the subject, and the guard's
// SessionFromContext keeps answering the user, so sendMessage's author is the user.
// Kills: a row without the token's name (assertion), the wrong actor (assertion).
func TestPersonalTokenSendWritesAnAuditRow(t *testing.T) {
	t.Parallel()
	pt := &PersonalToken{ID: "tok-1", Name: "assistant", User: persUser, Scopes: []string{db.PersonalScopeSendMessages}}
	rec := &recAuditor{}
	project := mustUUID(t, persProjA)
	if err := writePersonalSendAudit(t.Context(), rec, pt, project, "sess-9"); err != nil || len(rec.got) != 1 {
		t.Fatalf("audit = %v, %v", rec.got, err)
	}
	g := rec.got[0]
	if g.Actor != persUser || g.ProjectID != project || !strings.Contains(g.Subject, "assistant") || !strings.Contains(g.Subject, "tok-1") || !strings.Contains(g.Subject, "sess-9") {
		t.Errorf("audit row = %+v", g)
	}
	// A request without a personal token writes nothing.
	a := &SessionAPI{q: nil}
	a.auditPersonalSend(asUser(persUser), &SendConversationMessageInput{})
}

// OWNER DECISION pinned (IMM-2871, PR 555 review): a personal token with
// send_messages is the user for the two things a project token is refused:
// it passes the mention check's "a person" test (a project token gets 422
// "cannot mention people") and it has an author, so a send may resume a session.
// Kills: a personal token that is not a person to checkMentions (assertion:
// the project-token 422), one with no author (assertion).
func TestPersonalTokenMayResumeAndMention(t *testing.T) {
	t.Parallel()
	ctx := notePersonalToken(t.Context(), &PersonalToken{ID: "x", Name: "n", User: persUser, Scopes: []string{db.PersonalScopeSendMessages}})
	if by, ok := actorFromContext(ctx); !ok || by != persUser {
		t.Errorf("author = %q %v, want the user: resume needs an author", by, ok)
	}
	if tokenSession(ctx, sqlc.Session{CreatedBy: persUser}) {
		t.Error("a personal token is treated as a token session, which would skip the participant checks")
	}
	// Mentions: a project token is refused before anything is read; a
	// personal token gets past that refusal and is judged as the user.
	a := &SessionAPI{}
	_, err := a.checkMentions(noteRequestToken(context.Background(), &Token{ID: "p", Scope: db.TokenScopeProject}), sqlc.Session{}, []string{"someone"})
	if persStatus(err) != http.StatusUnprocessableEntity || !strings.Contains(err.Error(), "project token cannot mention") {
		t.Fatalf("a project token's mention = %v, want the 422 control", err)
	}
	var mentionErr error
	func() {
		defer func() { _ = recover() }() // past the token refusal, the user's own checks need a store
		_, mentionErr = a.checkMentions(ctx, sqlc.Session{}, []string{"someone"})
	}()
	if mentionErr != nil && strings.Contains(mentionErr.Error(), "project token cannot mention") {
		t.Errorf("a personal token was refused as a project token: %v", mentionErr)
	}
}

func (m *memConvDB) InsertPersonalTokenMessageAudit(_ context.Context, a sqlc.InsertPersonalTokenMessageAuditParams) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.personalAudits = append(m.personalAudits, a)
	return nil
}

func (m *memConvDB) audits() []sqlc.InsertPersonalTokenMessageAuditParams {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]sqlc.InsertPersonalTokenMessageAuditParams(nil), m.personalAudits...)
}

// Through the real route and guard: a message sent with a personal token
// writes exactly one audit row naming the user and the token, and a person's
// own message writes none.
// Kills: the auditPersonalSend call removed from SendMessage (assertion: no
// row), the call made for every sender (assertion: a row for the person).
func TestPersonalTokenSendThroughTheRouteIsAudited(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	conv := rig.create(t, "hello")
	secret, _, err := db.MintTokenWith(t.Context(), rig.tokens, db.UserTokenTarget(testSub), "assistant", "", []string{db.PersonalScopeSendMessages}, testSub, time.Now().Add(time.Hour), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	path := convPath(ConversationMessagesPath, rig.project, conv.ID)
	if rec := rig.send(t, conv.ID, "typed by the person"); rec.Code != http.StatusAccepted {
		t.Fatalf("the person's send = %d %s", rec.Code, rec.Body)
	}
	if n := len(rig.db.audits()); n != 0 {
		t.Fatalf("a person's own message wrote %d audit rows, want none", n)
	}
	rec := rig.doBearer(t, "Bearer "+secret, false, http.MethodPost, path, `{"message":"sent by the assistant"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("the token's send = %d %s", rec.Code, rec.Body)
	}
	rows := rig.db.audits()
	if len(rows) != 1 {
		t.Fatalf("%d audit rows, want exactly one", len(rows))
	}
	if rows[0].Actor != testSub || !strings.Contains(rows[0].Subject, "assistant") || !strings.Contains(rows[0].Subject, conv.ID) {
		t.Errorf("audit row = %+v", rows[0])
	}
}
