package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// These tests run the token management API (IMM-2150) against the real
// test Postgres and the real Casbin enforcer, with project tokens switched
// on, so the guard decides every caller (users and tokens) exactly as in
// production. The routes are registered with the permission cmd/huddle-go
// declares for them (its own test pins it): Projects: Patch in the project.

// tokensPerm is cmd/huddle-go's projectTokensManage.
var tokensPerm = InProject(Permission{Resource: Projects, Verb: Patch})

const (
	tokProjectA = "a1a1a1a1-0000-4000-8000-000000000001"
	tokProjectB = "b2b2b2b2-0000-4000-8000-000000000002"
	// A project id that names no project.
	tokProjectNone = "c3c3c3c3-0000-4000-8000-000000000003"
)

type tokenRig struct {
	q    *sqlc.Queries
	api  *ProjectTokenAPI
	h    http.Handler
	logs *lockedLog
	// bodies is every response body served, for the secret checks.
	bodies []string
}

func newTokenRig(t *testing.T) *tokenRig {
	t.Helper()
	pool := testDBPool(t)
	e, err := db.NewEnforcer(context.Background(), pool, subAdmin)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range [][3]string{
		// The operator: Admin (bootstrapped above) and Owner of the default
		// organization, which holds both projects (migration 000030).
		{subAdmin, db.OrganizationOwnerRole, db.OrganizationDomain(db.DefaultOrganization())},
		{subManagerA, db.OrganizationManagerRole, tokProjectA},
		{subReaderA, "Contributor", tokProjectA},
	} {
		if _, err := e.AddGroupingPolicy(b[0], b[1], b[2]); err != nil {
			t.Fatal(err)
		}
	}
	q := sqlc.New(pool)
	for _, p := range []struct{ id, slug string }{{tokProjectA, "alpha"}, {tokProjectB, "beta"}} {
		var id pgtype.UUID
		if err := id.Scan(p.id); err != nil {
			t.Fatal(err)
		}
		if _, err := q.CreateProject(context.Background(), sqlc.CreateProjectParams{ID: id, Slug: p.slug, Name: p.slug, CreatedBy: subAdmin, OrganizationID: db.DefaultOrganization()}); err != nil {
			t.Fatal(err)
		}
	}
	store := newMemStore()
	for _, sub := range []string{subManagerA, subReaderA, subAdmin} {
		store.data[sessionFor(sub)] = map[string]string{sessionSub: sub, sessionName: "n", sessionEmail: "e@example.com", sessionAvatar: ""}
	}
	logs := &lockedLog{}
	log := zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.AddSync(logs), zapcore.DebugLevel))
	authz := CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}
	api := NewProjectTokenAPI(pool, log).WithAuthorizer(authz)
	r := NewRouter("t", "0").WithAuth(store, authz).WithTokens(q, authz).WithProjectOrganizations(q)
	for _, err := range []error{
		Register(r, op(http.MethodGet, ProjectTokensPath, tokensPerm), api.List),
		Register(r, Operation{OperationID: "create-project-token", Method: http.MethodPost, Path: ProjectTokensPath,
			Permission: tokensPerm, DefaultStatus: http.StatusCreated}, api.Create),
		Register(r, op(http.MethodDelete, ProjectTokenPath, tokensPerm), api.Revoke),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	return &tokenRig{q: q, api: api, h: mustBuild(t, r, log), logs: logs}
}

func tokensURL(project string) string {
	return strings.Replace(ProjectTokensPath, "{"+ProjectIDParam+"}", project, 1)
}

func tokenURL(project, token string) string { return tokensURL(project) + "/" + token }

// do sends a request as the signed-in user as (sessionFor), or, when as
// starts with "Bearer ", with that Authorization header and no cookie.
func (rig *tokenRig) do(t *testing.T, as, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if strings.HasPrefix(as, "Bearer ") {
		req.Header.Set("Authorization", as)
	} else {
		req.AddCookie(&http.Cookie{Name: SessionCookie, Value: sessionFor(as)})
	}
	rig.h.ServeHTTP(rec, req)
	rig.bodies = append(rig.bodies, rec.Body.String())
	return rec
}

// create mints a token over the API and returns the answer.
func (rig *tokenRig) create(t *testing.T, as, project, body string) ProjectTokenCreatedOutput {
	t.Helper()
	rec := rig.do(t, as, http.MethodPost, tokensURL(project), body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST %s %s as %s = %d: %s", tokensURL(project), body, as, rec.Code, rec.Body)
	}
	var out ProjectTokenCreatedOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	return out
}

func (rig *tokenRig) list(t *testing.T, as, project string) []ProjectToken {
	t.Helper()
	rec := rig.do(t, as, http.MethodGet, tokensURL(project), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s as %s = %d: %s", tokensURL(project), as, rec.Code, rec.Body)
	}
	var out ListProjectTokensOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	return out.Body.Tokens
}

// mintIn stores a token for project directly, as db.MintProjectToken does.
func (rig *tokenRig) mintIn(t *testing.T, project, name, role string) string {
	t.Helper()
	var id pgtype.UUID
	if err := id.Scan(project); err != nil {
		t.Fatal(err)
	}
	secret, _, err := db.MintProjectToken(context.Background(), rig.q, id, name, role, subAdmin, time.Time{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return secret
}

// assertSecretHidden fails if secret is in any answer but the create's,
// or in any log line.
func (rig *tokenRig) assertSecretHidden(t *testing.T, secret string, createAnswers int) {
	t.Helper()
	seen := 0
	for _, b := range rig.bodies {
		if strings.Contains(b, strings.TrimPrefix(secret, db.ProjectTokenPrefix)) {
			seen++
		}
	}
	if seen != createAnswers {
		t.Errorf("the secret was in %d answers, want %d (the create's only)", seen, createAnswers)
	}
	if strings.Contains(rig.logs.String(), strings.TrimPrefix(secret, db.ProjectTokenPrefix)) {
		t.Error("the secret was logged")
	}
}

// TestProjectTokensCreateListRevoke: a project's Manager creates a token
// (201, the secret once, role defaulting to Agent Client), the secret
// authenticates, the list shows it without the secret or its hash, a revoke
// answers 204 and ends its access, a second revoke answers 204 and keeps
// the first revoked_at, and the secret is in no other answer and no log.
func TestProjectTokensCreateListRevoke(t *testing.T) {
	t.Parallel()
	rig := newTokenRig(t)
	expires := time.Now().Add(48 * time.Hour).UTC().Truncate(time.Second)
	created := rig.create(t, subManagerA, tokProjectA, `{"name":"acme-app","expires_at":"`+expires.Format(time.RFC3339)+`"}`)
	tok, secret := created.Body.Token, created.Body.Secret
	if !db.ValidProjectTokenShape(secret) {
		t.Fatalf("secret %d chars does not have the minted shape", len(secret))
	}
	if tok.Name != "acme-app" || tok.Role != db.AgentClientRole || tok.Status != ProjectTokenActive || tok.CreatedBy != subManagerA {
		t.Errorf("created = %+v, want acme-app, Agent Client, active, by %s", tok, subManagerA)
	}
	if tok.ExpiresAt == nil || !tok.ExpiresAt.Equal(expires) || tok.RevokedAt != nil || tok.LastUsedAt != nil {
		t.Errorf("created times = expires %v revoked %v last used %v, want expires %v and the rest null", tok.ExpiresAt, tok.RevokedAt, tok.LastUsedAt, expires)
	}

	// The secret authenticates: the token reaches the project, and is
	// refused on this route only because its role lacks Projects: Patch.
	if rec := rig.do(t, "Bearer "+secret, http.MethodGet, tokensURL(tokProjectA), ""); rec.Code != http.StatusForbidden {
		t.Errorf("token on its own project's tokens = %d, want 403: %s", rec.Code, rec.Body)
	}

	rec := rig.do(t, subManagerA, http.MethodGet, tokensURL(tokProjectA), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d: %s", rec.Code, rec.Body)
	}
	for _, field := range []string{`"secret"`, "secret_sha256", "SecretSha256"} {
		if strings.Contains(rec.Body.String(), field) {
			t.Errorf("the list carries %s: %s", field, rec.Body)
		}
	}
	listed := rig.list(t, subManagerA, tokProjectA)
	if len(listed) != 1 || listed[0].ID != tok.ID || listed[0].Status != ProjectTokenActive {
		t.Fatalf("list = %+v, want the one active token %s", listed, tok.ID)
	}

	if rec := rig.do(t, subManagerA, http.MethodDelete, tokenURL(tokProjectA, tok.ID), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("revoke = %d: %s", rec.Code, rec.Body)
	}
	if rec := rig.do(t, "Bearer "+secret, http.MethodGet, tokensURL(tokProjectA), ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("revoked token = %d, want 401: %s", rec.Code, rec.Body)
	}
	first := rig.list(t, subManagerA, tokProjectA)
	if len(first) != 1 || first[0].Status != ProjectTokenRevoked || first[0].RevokedAt == nil {
		t.Fatalf("after revoke list = %+v, want it revoked", first)
	}
	if rec := rig.do(t, subManagerA, http.MethodDelete, tokenURL(tokProjectA, tok.ID), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("second revoke = %d, want 204: %s", rec.Code, rec.Body)
	}
	again := rig.list(t, subManagerA, tokProjectA)
	if len(again) != 1 || again[0].RevokedAt == nil || !again[0].RevokedAt.Equal(*first[0].RevokedAt) {
		t.Errorf("second revoke moved revoked_at: %v then %v", first[0].RevokedAt, again[0].RevokedAt)
	}
	rig.assertSecretHidden(t, secret, 1)

	// The create and the first revoke are in the project's audit, newest
	// first, naming the token and its role and nothing else; the second
	// revoke wrote nothing (IMM-2839).
	events, err := rig.q.ListProjectAuditEvents(context.Background(), sqlc.ListProjectAuditEventsParams{ProjectID: mustUUID(t, tokProjectA), Kind: "token", RowLimit: 10})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range events {
		got = append(got, e.Actor+"|"+e.Action+"|"+e.Subject)
	}
	if want := []string{subManagerA + "|revoke|acme-app (Agent Client)", subManagerA + "|create|acme-app (Agent Client)"}; !reflect.DeepEqual(got, want) {
		t.Errorf("token audit rows = %v, want %v", got, want)
	}
}

// TestProjectTokensCreateRoles: the role is Agent Client when omitted,
// Project Agent Client when asked for, and anything else is 422.
func TestProjectTokensCreateRoles(t *testing.T) {
	t.Parallel()
	rig := newTokenRig(t)
	wide := rig.create(t, subManagerA, tokProjectA, `{"name":"wide","role":"Project Agent Client"}`)
	if wide.Body.Token.Role != db.ProjectAgentClientRole || wide.Body.Token.ExpiresAt != nil {
		t.Errorf("wide = %+v, want Project Agent Client, no expiry", wide.Body.Token)
	}
	for _, body := range []string{
		`{"name":"x","role":"Admin"}`,
		`{"name":"x","role":"Manager"}`,
		`{"name":"Bad Name"}`,
		`{"name":"x","expires_at":"2001-01-01T00:00:00Z"}`,
	} {
		if rec := rig.do(t, subManagerA, http.MethodPost, tokensURL(tokProjectA), body); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("create %s = %d, want 422: %s", body, rec.Code, rec.Body)
		}
	}
	if got := rig.list(t, subManagerA, tokProjectA); len(got) != 1 {
		t.Errorf("list = %+v, want only the wide token", got)
	}
}

// TestProjectTokensDuplicateName: a name the project already has is 409,
// revoked tokens included; another project may use it.
func TestProjectTokensDuplicateName(t *testing.T) {
	t.Parallel()
	rig := newTokenRig(t)
	first := rig.create(t, subManagerA, tokProjectA, `{"name":"acme-app"}`)
	if rec := rig.do(t, subManagerA, http.MethodPost, tokensURL(tokProjectA), `{"name":"acme-app"}`); rec.Code != http.StatusConflict {
		t.Errorf("duplicate = %d, want 409: %s", rec.Code, rec.Body)
	}
	if rec := rig.do(t, subManagerA, http.MethodDelete, tokenURL(tokProjectA, first.Body.Token.ID), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("revoke = %d", rec.Code)
	}
	if rec := rig.do(t, subManagerA, http.MethodPost, tokensURL(tokProjectA), `{"name":"acme-app"}`); rec.Code != http.StatusConflict {
		t.Errorf("duplicate of a revoked token = %d, want 409: %s", rec.Code, rec.Body)
	}
	rig.create(t, subAdmin, tokProjectB, `{"name":"acme-app"}`)
}

// TestProjectTokensStatusExpired: a token past its expiry lists as expired.
func TestProjectTokensStatusExpired(t *testing.T) {
	t.Parallel()
	rig := newTokenRig(t)
	created := rig.create(t, subManagerA, tokProjectA, `{"name":"soon","expires_at":"`+time.Now().Add(time.Hour).UTC().Format(time.RFC3339)+`"}`)
	rig.api.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	got := rig.list(t, subManagerA, tokProjectA)
	if len(got) != 1 || got[0].ID != created.Body.Token.ID || got[0].Status != ProjectTokenExpired {
		t.Errorf("list = %+v, want it expired", got)
	}
}

// TestProjectTokensPermissions: each route needs Projects: Patch in the
// project. A Contributor of the project is 403, a Manager of another
// project is 403 (whether or not the project exists), and a project token,
// of either role, of this project or another, is 403 on every route and
// creates nothing.
func TestProjectTokensPermissions(t *testing.T) {
	t.Parallel()
	rig := newTokenRig(t)
	existing := rig.create(t, subManagerA, tokProjectA, `{"name":"keep"}`).Body.Token
	narrow := "Bearer " + rig.mintIn(t, tokProjectA, "narrow", db.AgentClientRole)
	wide := "Bearer " + rig.mintIn(t, tokProjectA, "wide", db.ProjectAgentClientRole)
	otherWide := "Bearer " + rig.mintIn(t, tokProjectB, "wide-b", db.ProjectAgentClientRole)

	type route struct{ method, path, body string }
	routes := func(project, token string) []route {
		return []route{
			{http.MethodGet, tokensURL(project), ""},
			{http.MethodPost, tokensURL(project), `{"name":"sneaky"}`},
			{http.MethodDelete, tokenURL(project, token), ""},
		}
	}
	for _, c := range []struct {
		who, as, project string
	}{
		{"a Contributor of the project", subReaderA, tokProjectA},
		{"a Manager of another project", subManagerA, tokProjectB},
		{"a Manager, for a project that does not exist", subManagerA, tokProjectNone},
		{"an Agent Client token of the project", narrow, tokProjectA},
		{"a Project Agent Client token of the project", wide, tokProjectA},
		{"a token of another project", otherWide, tokProjectA},
		{"a token, on its own project", otherWide, tokProjectB},
	} {
		for _, r := range routes(c.project, existing.ID) {
			rec := rig.do(t, c.as, r.method, r.path, r.body)
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s: %s %s = %d, want 403: %s", c.who, r.method, r.path, rec.Code, rec.Body)
				continue
			}
			// The guard refuses, not only the handler's own check behind
			// it (TestProjectTokenHandlersRefuseNonUsers), so each layer
			// is pinned on its own.
			want := "you do not have Projects: Patch"
			if strings.HasPrefix(c.as, "Bearer ") {
				want = "a project token does not have Projects: Patch here"
			}
			if !strings.Contains(rec.Body.String(), want) {
				t.Errorf("%s: %s %s refused with %s, want the guard's %q", c.who, r.method, r.path, rec.Body, want)
			}
		}
	}
	got := rig.list(t, subManagerA, tokProjectA)
	if len(got) != 3 {
		t.Errorf("project A after the refusals = %+v, want its 3 tokens unchanged", got)
	}
	for _, tok := range got {
		if tok.Name == "sneaky" || tok.RevokedAt != nil {
			t.Errorf("a refused caller changed %+v", tok)
		}
	}
	// A global Admin may manage any project's tokens.
	if len(rig.list(t, subAdmin, tokProjectB)) != 1 {
		t.Error("the global Admin does not see project B's token")
	}
}

// TestProjectTokensOtherProjectToken: a token of project B named under
// project A is 404 to revoke and is not touched, and A's list never shows
// it. An unknown project is 404 to its admin.
func TestProjectTokensOtherProjectToken(t *testing.T) {
	t.Parallel()
	rig := newTokenRig(t)
	b := rig.create(t, subAdmin, tokProjectB, `{"name":"b-token"}`).Body.Token
	rig.create(t, subAdmin, tokProjectA, `{"name":"a-token"}`)
	if rec := rig.do(t, subAdmin, http.MethodDelete, tokenURL(tokProjectA, b.ID), ""); rec.Code != http.StatusNotFound {
		t.Errorf("revoke B's token under A = %d, want 404: %s", rec.Code, rec.Body)
	}
	if got := rig.list(t, subAdmin, tokProjectB); len(got) != 1 || got[0].RevokedAt != nil {
		t.Errorf("B's token after a revoke under A = %+v, want it active", got)
	}
	for _, tok := range rig.list(t, subAdmin, tokProjectA) {
		if tok.ID == b.ID {
			t.Error("A's list shows B's token")
		}
	}
	for _, r := range []struct {
		method, path, body string
		want               int
	}{
		// A project that does not exist is the guard's 403 (IMM-2254: the
		// global Admin no longer holds Projects: Patch everywhere, so the
		// handler's 404 is reached only for a token of a real project).
		{http.MethodGet, tokensURL(tokProjectNone), "", http.StatusForbidden},
		{http.MethodPost, tokensURL(tokProjectNone), `{"name":"x"}`, http.StatusForbidden},
		{http.MethodDelete, tokenURL(tokProjectNone, b.ID), "", http.StatusForbidden},
		{http.MethodDelete, tokenURL(tokProjectA, "d4d4d4d4-0000-4000-8000-000000000004"), "", http.StatusNotFound},
	} {
		if rec := rig.do(t, subAdmin, r.method, r.path, r.body); rec.Code != r.want {
			t.Errorf("%s %s = %d, want %d: %s", r.method, r.path, rec.Code, r.want, rec.Body)
		}
	}
}

// TestProjectTokenHandlersRefuseNonUsers: the handlers themselves refuse a
// caller that is not a signed-in user, so a token cannot manage tokens even
// if a route's permission were widened past the guard. They are called
// directly, over the real store holding a live token, so a handler that
// skipped the check would answer (200, 201, 204) rather than fail.
func TestProjectTokenHandlersRefuseNonUsers(t *testing.T) {
	t.Parallel()
	rig := newTokenRig(t)
	live := rig.create(t, subManagerA, tokProjectA, `{"name":"live"}`).Body.Token
	api := rig.api
	tokenCtx := noteRequestToken(context.Background(), &Token{ID: live.ID, Scope: db.TokenScopeProject, ProjectID: tokProjectA, Name: "live", Role: db.ProjectAgentClientRole})
	for name, ctx := range map[string]context.Context{"no caller": context.Background(), "a token": tokenCtx} {
		_, errList := api.List(ctx, &ProjectTokensInput{ProjectID: tokProjectA})
		in := &CreateProjectTokenInput{ProjectID: tokProjectA}
		in.Body.Name = "by-" + strings.ReplaceAll(name, " ", "-")
		_, errCreate := api.Create(ctx, in)
		_, errRevoke := api.Revoke(ctx, &RevokeProjectTokenInput{ProjectID: tokProjectA, TokenID: live.ID})
		for op, err := range map[string]error{"list": errList, "create": errCreate, "revoke": errRevoke} {
			var se huma.StatusError
			if !errors.As(err, &se) || se.GetStatus() != http.StatusForbidden {
				t.Errorf("%s: %s = %v, want 403", name, op, err)
			}
		}
	}
	if got := rig.list(t, subManagerA, tokProjectA); len(got) != 1 || got[0].RevokedAt != nil {
		t.Errorf("tokens after the refusals = %+v, want only the live one, unrevoked", got)
	}
}

// denying is an Authorizer that refuses the listed "Resource: Verb" pairs
// and defers every other to inner. Every grantable permission is held by
// anyone who holds Projects: Patch today (an Organization Manager inherits
// Project Manager), so the ceiling can only be exercised by an authorizer
// that holds less.
type denying struct {
	inner Authorizer
	deny  map[string]bool
}

func (d denying) Authorize(sub string, scope db.Scope, object, action string) (bool, error) {
	if d.deny[object+": "+action] {
		return false, nil
	}
	return d.inner.Authorize(sub, scope, object, action)
}

// TestProjectTokensCustomPermissions (IMM-2468): a token minted with a chosen
// set is 201 with role Custom and the set sorted and de-duplicated, the list
// shows it, the stored row and the log line carry it, the token still cannot
// manage tokens, and a preset's answer carries an empty (not null) set.
func TestProjectTokensCustomPermissions(t *testing.T) {
	t.Parallel()
	rig := newTokenRig(t)
	created := rig.create(t, subManagerA, tokProjectA,
		`{"name":"custom","permissions":["ProjectFiles: Read","AgentConversations: ReadOwn","ProjectFiles: Read"]}`)
	tok := created.Body.Token
	want := []string{"AgentConversations: ReadOwn", "ProjectFiles: Read"}
	if tok.Role != db.CustomTokenRole || !reflect.DeepEqual(tok.Permissions, want) {
		t.Errorf("created = role %q permissions %v, want Custom %v", tok.Role, tok.Permissions, want)
	}
	listed := rig.list(t, subManagerA, tokProjectA)
	if len(listed) != 1 || !reflect.DeepEqual(listed[0].Permissions, want) || listed[0].Role != db.CustomTokenRole {
		t.Errorf("list = %+v, want the custom token with %v", listed, want)
	}
	row, err := rig.q.GetProjectTokenBySecret(context.Background(), db.HashProjectToken(created.Body.Secret))
	if err != nil || !reflect.DeepEqual(row.Permissions, want) || row.Role != db.CustomTokenRole {
		t.Errorf("stored row = %v %v, %v, want Custom %v", row.Role, row.Permissions, err, want)
	}
	if !strings.Contains(rig.logs.String(), `"permissions":["AgentConversations: ReadOwn","ProjectFiles: Read"]`) {
		t.Errorf("the create's log line does not record the set: %s", rig.logs.String())
	}
	// Authenticated, and refused here for lack of Projects: Patch.
	if rec := rig.do(t, "Bearer "+created.Body.Secret, http.MethodGet, tokensURL(tokProjectA), ""); rec.Code != http.StatusForbidden {
		t.Errorf("custom token on the tokens route = %d, want 403: %s", rec.Code, rec.Body)
	}
	// A preset's answer has an empty list, never null.
	preset := rig.do(t, subManagerA, http.MethodPost, tokensURL(tokProjectA), `{"name":"preset","role":"Project Files Writer"}`)
	if preset.Code != http.StatusCreated || !strings.Contains(preset.Body.String(), `"permissions":[]`) {
		t.Errorf("preset create = %d %s, want 201 with permissions []", preset.Code, preset.Body)
	}
	// A Contributor, who cannot manage tokens, cannot mint a custom one.
	if rec := rig.do(t, subReaderA, http.MethodPost, tokensURL(tokProjectA), `{"name":"nope","permissions":["ProjectFiles: Read"]}`); rec.Code != http.StatusForbidden {
		t.Errorf("Contributor custom create = %d, want 403: %s", rec.Code, rec.Body)
	}
}

// TestProjectTokensCustomRefused: a set with nothing in it, a permission no
// token may hold, a role beside a set, or a permission above the creator's
// own is refused and creates nothing.
func TestProjectTokensCustomRefused(t *testing.T) {
	t.Parallel()
	rig := newTokenRig(t)
	for _, body := range []string{
		`{"name":"x","permissions":[]}`,
		`{"name":"x","permissions":["Secrets: Create"]}`,
		`{"name":"x","permissions":["ProjectEgress: Create"]}`,
		`{"name":"x","permissions":["RoleBindings: Create"]}`,
		`{"name":"x","permissions":["Projects: Patch"]}`,
		`{"name":"x","permissions":["Organizations: Read"]}`,
		`{"name":"x","permissions":["ProjectFiles: Read","Secrets: Delete"]}`,
		`{"name":"x","role":"Agent Client","permissions":["ProjectFiles: Read"]}`,
		`{"name":"x","role":"Custom"}`,
	} {
		if rec := rig.do(t, subManagerA, http.MethodPost, tokensURL(tokProjectA), body); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("create %s = %d, want 422: %s", body, rec.Code, rec.Body)
		}
	}
	// The ceiling: the creator does not hold ProjectFiles: Delete, so the
	// token cannot either, and an Own verb needs the full verb.
	rig.api.WithAuthorizer(nil)
	if rec := rig.do(t, subManagerA, http.MethodPost, tokensURL(tokProjectA), `{"name":"x","permissions":["ProjectFiles: Read"]}`); rec.Code != http.StatusForbidden {
		t.Errorf("create with no authorizer wired = %d, want 403 (fail closed): %s", rec.Code, rec.Body)
	}
	rig.api.WithAuthorizer(denying{inner: allowAll{}, deny: map[string]bool{"ProjectFiles: Delete": true, "AgentMessages: Create": true, "AgentMessages: CreateOwn": true}})
	for _, c := range []struct{ body, text string }{
		{`{"name":"x","permissions":["ProjectFiles: Read","ProjectFiles: Delete"]}`, "ProjectFiles: Delete"},
		{`{"name":"x","permissions":["AgentMessages: CreateOwn"]}`, "AgentMessages: CreateOwn"},
	} {
		rec := rig.do(t, subManagerA, http.MethodPost, tokensURL(tokProjectA), c.body)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "you do not hold "+c.text) {
			t.Errorf("create %s = %d %s, want 403 naming %s", c.body, rec.Code, rec.Body, c.text)
		}
	}
	// What the creator does hold still mints.
	if rec := rig.do(t, subManagerA, http.MethodPost, tokensURL(tokProjectA), `{"name":"ok","permissions":["ProjectFiles: Read","AgentMessages: ReadOwn"]}`); rec.Code != http.StatusCreated {
		t.Errorf("create within the ceiling = %d, want 201: %s", rec.Code, rec.Body)
	}
	if got := rig.list(t, subManagerA, tokProjectA); len(got) != 1 || got[0].Name != "ok" {
		t.Errorf("list = %+v, want only the token within the ceiling", got)
	}
}
