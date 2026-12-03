package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// These tests cover the organization token management API (IMM-2839, epic
// IMM-2836) over an in-memory store: the real router and guard, the real role
// definitions in a memory enforcer for tokens, and a grants table for the
// signed-in user. No Postgres: the table's own constraints and the three
// queries are in db/organization_tokens_db_test.go.

// organizationTokensManage is cmd/huddle-go's permission for the routes (its
// own test pins it): Organizations: Patch in the organization.
var organizationTokensPerm = InOrganization(Permission{Resource: Organizations, Verb: Patch})

type memOrgTokenStore struct {
	mu        sync.Mutex
	orgs      map[pgtype.UUID]bool
	rows      []sqlc.ProjectToken
	audit     []sqlc.OrganizationAuditEvent
	failAudit bool
	// hideNames makes the name check say every name is free, as it does for
	// a name another request takes between the check and the insert.
	hideNames bool
}

func (m *memOrgTokenStore) GetOrganization(_ context.Context, id pgtype.UUID) (sqlc.Organization, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.orgs[id] {
		return sqlc.Organization{}, pgx.ErrNoRows
	}
	return sqlc.Organization{ID: id}, nil
}

func (m *memOrgTokenStore) ListOrganizationTokens(_ context.Context, org pgtype.UUID) ([]sqlc.ListOrganizationTokensRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []sqlc.ListOrganizationTokensRow
	for i := len(m.rows) - 1; i >= 0; i-- {
		r := m.rows[i]
		if r.Scope != string(db.TokenScopeOrganization) || r.OrganizationID != org {
			continue
		}
		out = append(out, sqlc.ListOrganizationTokensRow{ID: r.ID, OrganizationID: r.OrganizationID, Name: r.Name, Role: r.Role,
			CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt, LastUsedAt: r.LastUsedAt, ExpiresAt: r.ExpiresAt, RevokedAt: r.RevokedAt, RotatedAt: r.RotatedAt, Permissions: r.Permissions})
	}
	return out, nil
}

func (m *memOrgTokenStore) inTx(_ context.Context, fn func(organizationTokenTx) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	tx := &memOrgTokenTx{m: m, rows: append([]sqlc.ProjectToken(nil), m.rows...), audit: append([]sqlc.OrganizationAuditEvent(nil), m.audit...)}
	if err := fn(tx); err != nil {
		return err
	}
	m.rows, m.audit = tx.rows, tx.audit
	return nil
}

type memOrgTokenTx struct {
	m     *memOrgTokenStore
	rows  []sqlc.ProjectToken
	audit []sqlc.OrganizationAuditEvent
}

func (t *memOrgTokenTx) CreateProjectToken(_ context.Context, a sqlc.CreateProjectTokenParams) (sqlc.ProjectToken, error) {
	for _, r := range t.rows {
		if r.Scope == a.Scope && r.OrganizationID == a.OrganizationID && r.Name == a.Name {
			return sqlc.ProjectToken{}, &pgconn.PgError{Code: "23505", ConstraintName: "project_tokens_organization_id_name_key"}
		}
	}
	row := sqlc.ProjectToken{ID: a.ID, Scope: a.Scope, ProjectID: a.ProjectID, OrganizationID: a.OrganizationID, Name: a.Name,
		SecretSha256: a.SecretSha256, Role: a.Role, CreatedBy: a.CreatedBy, CreatedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
		ExpiresAt: a.ExpiresAt, Permissions: a.Permissions}
	t.rows = append(t.rows, row)
	return row, nil
}

func (t *memOrgTokenTx) GetOrganizationToken(_ context.Context, a sqlc.GetOrganizationTokenParams) (sqlc.GetOrganizationTokenRow, error) {
	for _, r := range t.rows {
		if r.ID == a.ID && r.OrganizationID == a.OrganizationID && r.Scope == string(db.TokenScopeOrganization) {
			return sqlc.GetOrganizationTokenRow{ID: r.ID, Name: r.Name, Role: r.Role}, nil
		}
	}
	return sqlc.GetOrganizationTokenRow{}, pgx.ErrNoRows
}

func (t *memOrgTokenTx) RevokeOrganizationToken(_ context.Context, a sqlc.RevokeOrganizationTokenParams) (int64, error) {
	for i, r := range t.rows {
		if r.ID == a.ID && r.OrganizationID == a.OrganizationID && r.Scope == string(db.TokenScopeOrganization) && !r.RevokedAt.Valid {
			t.rows[i].RevokedAt = pgtype.Timestamptz{Time: time.Now(), Valid: true}
			return 1, nil
		}
	}
	return 0, nil
}

func (t *memOrgTokenTx) InsertOrganizationAuditEvent(_ context.Context, a sqlc.InsertOrganizationAuditEventParams) error {
	if t.m.failAudit {
		return errors.New("audit write failed")
	}
	t.audit = append(t.audit, sqlc.OrganizationAuditEvent{ID: a.ID, OrganizationID: a.OrganizationID, Actor: a.Actor, Kind: a.Kind,
		Action: a.Action, Subject: a.Subject, At: pgtype.Timestamptz{Time: time.Now(), Valid: true}})
	return nil
}

type orgTokenRig struct {
	store  *memOrgTokenStore
	grants *orgGrants
	tokens *memTokens
	h      http.Handler
	api    *OrganizationTokenAPI
}

// newOrgTokenRig serves the three routes with perm (organizationTokensPerm in
// production). The signed-in user's rights are the grants table's; tokens are
// decided by the real role definitions.
func newOrgTokenRig(t *testing.T, perm Permission) *orgTokenRig {
	t.Helper()
	e, err := db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	roles := CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}
	rig := &orgTokenRig{
		store:  &memOrgTokenStore{orgs: map[pgtype.UUID]bool{mustUUID(t, scopeOrgA): true, mustUUID(t, scopeOrgB): true}},
		grants: &orgGrants{},
		tokens: newMemTokens(),
	}
	rig.api = (&OrganizationTokenAPI{store: rig.store, log: zap.NewNop(), now: time.Now}).WithAuthorizer(rig.grants)
	r := NewRouter("t", "0").WithAuth(newMemStore(), rig.grants).WithTokens(rig.tokens, roles).WithLog(zap.NewNop())
	for _, err := range []error{
		Register(r, op(http.MethodGet, OrganizationTokensPath, perm), rig.api.List),
		Register(r, Operation{OperationID: "create-organization-token", Method: http.MethodPost, Path: OrganizationTokensPath,
			Permission: perm, DefaultStatus: http.StatusCreated}, rig.api.Create),
		Register(r, op(http.MethodDelete, OrganizationTokenPath, perm), rig.api.Revoke),
		Register(r, Operation{OperationID: "rotate-organization-token", Method: http.MethodPost, Path: OrganizationTokenRotatePath,
			Permission: perm, DefaultStatus: http.StatusCreated}, rig.api.Rotate),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	rig.h = mustBuild(t, r, zap.NewNop())
	rig.grantIn(scopeOrgA, organizationsPatch)
	return rig
}

// grantIn holds perms in one organization's domain, and nothing anywhere
// else.
func (rig *orgTokenRig) grantIn(org string, perms ...Permission) {
	out := map[string]bool{}
	for _, p := range perms {
		out[organizationDomainOf(org)+"|"+string(p.Resource)+"|"+string(p.Verb)] = true
	}
	rig.grants.set(out)
}

func orgTokensPath(org string) string {
	return strings.Replace(OrganizationTokensPath, "{"+OrganizationIDParam+"}", org, 1)
}

func orgTokenPath(org, token string) string {
	return strings.Replace(orgTokensPath(org)+"/{tokenID}", "{tokenID}", token, 1)
}

// asUser sends a request as the signed-in test user.
func (rig *orgTokenRig) asUser(method, path, body string) *httptest.ResponseRecorder {
	return serveJSON(rig.h, method, path, body, func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	})
}

func (rig *orgTokenRig) asToken(secret, method, path, body string) *httptest.ResponseRecorder {
	return serveJSON(rig.h, method, path, body, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+secret) })
}

type createdOrgToken struct {
	Token  OrganizationToken `json:"token"`
	Secret string            `json:"secret"`
}

func (rig *orgTokenRig) create(t *testing.T, org, body string) createdOrgToken {
	t.Helper()
	rec := rig.asUser(http.MethodPost, orgTokensPath(org), body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create %s = %d: %s", body, rec.Code, rec.Body)
	}
	var out createdOrgToken
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func (rig *orgTokenRig) list(t *testing.T, org string) []OrganizationToken {
	t.Helper()
	rec := rig.asUser(http.MethodGet, orgTokensPath(org), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d: %s", rec.Code, rec.Body)
	}
	var out struct {
		Tokens []OrganizationToken `json:"tokens"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Tokens
}

func (rig *orgTokenRig) auditLines() []string {
	var out []string
	for _, e := range rig.store.audit {
		out = append(out, strings.Join([]string{uuidString(e.OrganizationID), e.Actor, e.Kind, e.Action, e.Subject}, "|"))
	}
	return out
}

// Create, list and revoke work for a holder of Organizations: Patch in the
// organization, and the secret is in the create's answer only.
func TestOrganizationTokensCreateListRevoke(t *testing.T) {
	t.Parallel()
	rig := newOrgTokenRig(t, organizationTokensPerm)
	if got := rig.list(t, scopeOrgA); len(got) != 0 {
		t.Fatalf("a new organization lists %d tokens", len(got))
	}
	created := rig.create(t, scopeOrgA, `{"name":"ci","role":"Project Agent Client"}`)
	tok := created.Token
	if !strings.HasPrefix(created.Secret, "hgo_") || !db.ValidProjectTokenShape(created.Secret) {
		t.Errorf("secret %q is not an hgo_ secret", created.Secret)
	}
	if tok.Name != "ci" || tok.Role != db.ProjectAgentClientRole || tok.OrganizationID != scopeOrgA || tok.Status != ProjectTokenActive ||
		tok.CreatedBy != testSub || tok.ExpiresAt != nil || len(tok.Permissions) != 0 {
		t.Errorf("created token = %+v", tok)
	}
	// The stored row is an organization token carrying the org and no project.
	if n := len(rig.store.rows); n != 1 || rig.store.rows[0].Scope != "organization" || rig.store.rows[0].ProjectID.Valid ||
		uuidString(rig.store.rows[0].OrganizationID) != scopeOrgA {
		t.Fatalf("stored %+v", rig.store.rows)
	}
	// The default role is Agent Client.
	if def := rig.create(t, scopeOrgA, `{"name":"plain"}`); def.Token.Role != db.AgentClientRole {
		t.Errorf("default role = %q", def.Token.Role)
	}
	rec := rig.asUser(http.MethodGet, orgTokensPath(scopeOrgA), "")
	if strings.Contains(rec.Body.String(), created.Secret) || strings.Contains(strings.ToLower(rec.Body.String()), "sha256") {
		t.Errorf("the list carries a secret or its hash: %s", rec.Body)
	}
	if got := rig.list(t, scopeOrgA); len(got) != 2 || got[0].Name != "plain" || got[1].Name != "ci" {
		t.Errorf("list = %+v, want newest first", got)
	}
	if rec := rig.asUser(http.MethodDelete, orgTokenPath(scopeOrgA, tok.ID), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("revoke = %d: %s", rec.Code, rec.Body)
	}
	got := rig.list(t, scopeOrgA)
	if got[1].Status != ProjectTokenRevoked || got[1].RevokedAt == nil || got[0].Status != ProjectTokenActive {
		t.Errorf("after revoke = %+v", got)
	}
	// A name stays taken after a revoke.
	if rec := rig.asUser(http.MethodPost, orgTokensPath(scopeOrgA), `{"name":"ci"}`); rec.Code != http.StatusConflict {
		t.Errorf("reusing a revoked token's name = %d, want 409", rec.Code)
	}
	// Two organizations may each have a token of one name.
	rig.grantIn(scopeOrgB, organizationsPatch)
	if rec := rig.asUser(http.MethodPost, orgTokensPath(scopeOrgB), `{"name":"ci"}`); rec.Code != http.StatusCreated {
		t.Errorf("the same name in another organization = %d: %s", rec.Code, rec.Body)
	}
	// Revoking again is 204 and keeps the first revoked_at.
	first := got[1].RevokedAt
	rig.grantIn(scopeOrgA, organizationsPatch)
	if rec := rig.asUser(http.MethodDelete, orgTokenPath(scopeOrgA, tok.ID), ""); rec.Code != http.StatusNoContent {
		t.Errorf("second revoke = %d", rec.Code)
	}
	if again := rig.list(t, scopeOrgA)[1]; !again.RevokedAt.Equal(*first) {
		t.Errorf("revoked_at moved from %v to %v", first, again.RevokedAt)
	}
	// An organization that does not exist, and a token that does not.
	rig.grantIn(scopeGhost, organizationsPatch)
	if rec := rig.asUser(http.MethodGet, orgTokensPath(scopeGhost), ""); rec.Code != http.StatusNotFound {
		t.Errorf("list in a missing organization = %d, want 404", rec.Code)
	}
	if rec := rig.asUser(http.MethodPost, orgTokensPath(scopeGhost), `{"name":"x"}`); rec.Code != http.StatusNotFound {
		t.Errorf("create in a missing organization = %d, want 404", rec.Code)
	}
	if rec := rig.asUser(http.MethodDelete, orgTokenPath(scopeGhost, tok.ID), ""); rec.Code != http.StatusNotFound {
		t.Errorf("revoke in a missing organization = %d, want 404", rec.Code)
	}
	rig.grantIn(scopeOrgA, organizationsPatch)
	if rec := rig.asUser(http.MethodDelete, orgTokenPath(scopeOrgA, scopeNone), ""); rec.Code != http.StatusNotFound {
		t.Errorf("revoke a missing token = %d, want 404", rec.Code)
	}
}

// Create, list and revoke each need Organizations: Patch in the organization
// the request names: Read alone, nothing, and Patch in another organization
// are all refused, and a refusal stores and audits nothing.
func TestOrganizationTokensNeedPatchInTheOrganization(t *testing.T) {
	t.Parallel()
	rig := newOrgTokenRig(t, organizationTokensPerm)
	made := rig.create(t, scopeOrgA, `{"name":"keep"}`)
	before := len(rig.store.audit)
	for name, grant := range map[string]func(){
		"Read only":              func() { rig.grantIn(scopeOrgA, organizationsRead) },
		"nothing":                func() { rig.grantIn(scopeOrgA) },
		"Projects: Create":       func() { rig.grantIn(scopeOrgA, Permission{Resource: Projects, Verb: Create}) },
		"Patch in the other org": func() { rig.grantIn(scopeOrgB, organizationsPatch) },
		"everything but Patch":   func() { rig.grantIn(scopeOrgA, organizationsRead, Permission{Resource: Organizations, Verb: Delete}) },
	} {
		grant()
		for route, rec := range map[string]*httptest.ResponseRecorder{
			"list":   rig.asUser(http.MethodGet, orgTokensPath(scopeOrgA), ""),
			"create": rig.asUser(http.MethodPost, orgTokensPath(scopeOrgA), `{"name":"nope"}`),
			"revoke": rig.asUser(http.MethodDelete, orgTokenPath(scopeOrgA, made.Token.ID), ""),
		} {
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s: %s = %d, want 403: %s", name, route, rec.Code, rec.Body)
			}
		}
	}
	rig.grantIn(scopeOrgA, organizationsPatch)
	got := rig.list(t, scopeOrgA)
	if len(got) != 1 || got[0].Status != ProjectTokenActive {
		t.Errorf("a refused call changed the tokens: %+v", got)
	}
	if n := len(rig.store.audit); n != before {
		t.Errorf("%d audit rows after refusals, want %d", n, before)
	}
	// Without a session at all.
	if rec := serveJSON(rig.h, http.MethodGet, orgTokensPath(scopeOrgA), "", func(*http.Request) {}); rec.Code != http.StatusUnauthorized {
		t.Errorf("no session = %d, want 401", rec.Code)
	}
}

// Another organization's and a missing organization's refusals read the
// same, and a token of another organization cannot be revoked or even seen.
func TestOrganizationTokensDoNotProbeAcrossOrganizations(t *testing.T) {
	t.Parallel()
	rig := newOrgTokenRig(t, organizationTokensPerm)
	rig.grantIn(scopeOrgB, organizationsPatch)
	theirs := rig.create(t, scopeOrgB, `{"name":"theirs"}`)
	rig.grantIn(scopeOrgA, organizationsPatch)
	mine := rig.create(t, scopeOrgA, `{"name":"mine"}`)
	// A holder of Patch in A, asking about B (which exists) and about an
	// organization that does not exist.
	var bodies []string
	for _, org := range []string{scopeOrgB, scopeGhost} {
		for _, rec := range []*httptest.ResponseRecorder{
			rig.asUser(http.MethodGet, orgTokensPath(org), ""),
			rig.asUser(http.MethodPost, orgTokensPath(org), `{"name":"x"}`),
			rig.asUser(http.MethodDelete, orgTokenPath(org, theirs.Token.ID), ""),
		} {
			if rec.Code != http.StatusForbidden {
				t.Errorf("org %s = %d, want 403: %s", org, rec.Code, rec.Body)
			}
			bodies = append(bodies, rec.Body.String())
		}
	}
	for _, b := range bodies[1:] {
		if b != bodies[0] {
			t.Errorf("refusal texts differ:\n%s\n%s", bodies[0], b)
		}
	}
	if len(bodies) == 0 || bodies[0] == "" {
		t.Fatal("no refusal text to compare")
	}
	// Control: the same user is served in their own organization.
	if got := rig.list(t, scopeOrgA); len(got) != 1 || got[0].Name != "mine" {
		t.Errorf("own list = %+v", got)
	}
	// Revoking B's token through A is the same 404 as a token that does not
	// exist, and leaves B's token alone.
	absent := rig.asUser(http.MethodDelete, orgTokenPath(scopeOrgA, scopeNone), "")
	crossed := rig.asUser(http.MethodDelete, orgTokenPath(scopeOrgA, theirs.Token.ID), "")
	if absent.Code != http.StatusNotFound || crossed.Code != http.StatusNotFound || absent.Body.String() != crossed.Body.String() {
		t.Errorf("absent = %d %q, crossed = %d %q: want the same 404", absent.Code, absent.Body, crossed.Code, crossed.Body)
	}
	rig.grantIn(scopeOrgB, organizationsPatch)
	if got := rig.list(t, scopeOrgB); len(got) != 1 || got[0].Status != ProjectTokenActive {
		t.Errorf("B's tokens after the crossed revoke = %+v", got)
	}
	// A project token that shares an id space is not an organization token.
	rig.store.rows = append(rig.store.rows, sqlc.ProjectToken{ID: mustUUID(t, scopeA1), Scope: "project", ProjectID: mustUUID(t, scopeA1),
		Name: "proj", Role: db.AgentClientRole})
	rig.grantIn(scopeOrgA, organizationsPatch)
	if rec := rig.asUser(http.MethodDelete, orgTokenPath(scopeOrgA, scopeA1), ""); rec.Code != http.StatusNotFound {
		t.Errorf("revoking a project token through an organization = %d, want 404", rec.Code)
	}
	if got := rig.list(t, scopeOrgA); len(got) != 1 || got[0].ID != mine.Token.ID {
		t.Errorf("the list shows %+v, want only the organization's own token", got)
	}
}

// The ceiling: a token holds no more than its creator holds in the
// organization, and only what an organization token may hold at all.
func TestOrganizationTokenCeilingAndAllowList(t *testing.T) {
	t.Parallel()
	rig := newOrgTokenRig(t, organizationTokensPerm)
	fileRead := Permission{Resource: ProjectFiles, Verb: Read}
	convRead := Permission{Resource: AgentConversations, Verb: Read}
	rig.grantIn(scopeOrgA, organizationsPatch, fileRead, convRead)
	count := func() int { return len(rig.store.rows) }
	// Held: allowed, and the set is stored with the role Custom.
	ok := rig.create(t, scopeOrgA, `{"name":"held","permissions":["ProjectFiles: Read","AgentConversations: Read"]}`)
	if ok.Token.Role != db.CustomTokenRole || !reflect.DeepEqual(ok.Token.Permissions, []string{"AgentConversations: Read", "ProjectFiles: Read"}) {
		t.Errorf("custom token = %+v", ok.Token)
	}
	for name, c := range map[string]struct {
		body string
		want int
		text string
	}{
		"one not held":              {`{"name":"a","permissions":["ProjectFiles: Read","ProjectFiles: Delete"]}`, http.StatusForbidden, "ProjectFiles: Delete"},
		"Projects: Create not held": {`{"name":"b","permissions":["Projects: Create"]}`, http.StatusForbidden, "Projects: Create"},
		"role and set":              {`{"name":"c","role":"Agent Client","permissions":["ProjectFiles: Read"]}`, http.StatusUnprocessableEntity, "not both"},
		"role and a set not held":   {`{"name":"c2","role":"Agent Client","permissions":["ProjectFiles: Delete"]}`, http.StatusUnprocessableEntity, "not both"},
		"an empty set":              {`{"name":"d","permissions":[]}`, http.StatusUnprocessableEntity, ""},
		"an expiry in the past":     {`{"name":"e","expires_at":"2020-01-01T00:00:00Z"}`, http.StatusUnprocessableEntity, "future"},
		"a bad name":                {`{"name":"Bad Name"}`, http.StatusUnprocessableEntity, ""},
		"a role that is not one":    {`{"name":"f","role":"Admin"}`, http.StatusUnprocessableEntity, ""},
	} {
		before := count()
		rec := rig.asUser(http.MethodPost, orgTokensPath(scopeOrgA), c.body)
		if rec.Code != c.want || !strings.Contains(rec.Body.String(), c.text) {
			t.Errorf("%s = %d: %s, want %d containing %q", name, rec.Code, rec.Body, c.want, c.text)
		}
		if count() != before {
			t.Errorf("%s stored a token", name)
		}
	}
	// Held in a project of the organization only, or in another
	// organization, is not held here.
	rig.grantIn(scopeOrgB, organizationsPatch, fileRead)
	rig.grants.mu.Lock()
	rig.grants.allowed[organizationDomainOf(scopeOrgA)+"|Organizations|Patch"] = true
	rig.grants.mu.Unlock()
	if rec := rig.asUser(http.MethodPost, orgTokensPath(scopeOrgA), `{"name":"g","permissions":["ProjectFiles: Read"]}`); rec.Code != http.StatusForbidden {
		t.Errorf("a right held in another organization = %d, want 403", rec.Code)
	}
	// A name no organization token may hold is 422 even when the creator
	// holds it (the allow-list is checked before the ceiling), and nothing
	// is stored.
	everything := map[string]bool{}
	for _, p := range []string{"Organizations|Patch", "Organizations|Delete", "Secrets|Create", "Projects|Patch", "Projects|Delete",
		"RoleBindings|Create", "ProjectEgress|Create", "Users|Read"} {
		everything[organizationDomainOf(scopeOrgA)+"|"+p] = true
	}
	rig.grants.set(everything)
	for _, perm := range []string{"Organizations: Patch", "Organizations: Delete", "Secrets: Create", "Projects: Patch", "Projects: Delete",
		"RoleBindings: Create", "ProjectEgress: Create", "Users: Read"} {
		before := count()
		rec := rig.asUser(http.MethodPost, orgTokensPath(scopeOrgA), `{"name":"h","permissions":["`+perm+`"]}`)
		// The body's enum refuses it first (422), or the store does.
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s = %d: %s, want 422", perm, rec.Code, rec.Body)
		}
		if count() != before {
			t.Errorf("%s stored a token", perm)
		}
	}
	// Projects: Create is allowed for an organization token when held, and
	// stored; and it is the only preset-free way to hold it.
	rig.grantIn(scopeOrgA, organizationsPatch, Permission{Resource: Projects, Verb: Create})
	mk := rig.create(t, scopeOrgA, `{"name":"maker","permissions":["Projects: Create"]}`)
	if !reflect.DeepEqual(mk.Token.Permissions, []string{"Projects: Create"}) {
		t.Errorf("Projects: Create token = %+v", mk.Token)
	}
	// Own variants count as held when the full verb is held.
	rig.grantIn(scopeOrgA, organizationsPatch, Permission{Resource: AgentMessages, Verb: Read})
	rig.create(t, scopeOrgA, `{"name":"own","permissions":["AgentMessages: ReadOwn"]}`)
	// No ceiling check is possible without an authorizer: custom is refused.
	rig.api.authorizer = nil
	if rec := rig.asUser(http.MethodPost, orgTokensPath(scopeOrgA), `{"name":"noauth","permissions":["ProjectFiles: Read"]}`); rec.Code != http.StatusForbidden {
		t.Errorf("custom token with no authorizer = %d, want 403", rec.Code)
	}
	// A preset role needs no ceiling.
	if rec := rig.asUser(http.MethodPost, orgTokensPath(scopeOrgA), `{"name":"preset","role":"Project Files Writer"}`); rec.Code != http.StatusCreated {
		t.Errorf("preset with no authorizer = %d: %s", rec.Code, rec.Body)
	}
}

// A token never manages tokens: every kind and set is refused on all three
// routes, even holding every permission an organization token can hold.
func TestATokenCannotMintOrganizationTokens(t *testing.T) {
	t.Parallel()
	rig := newOrgTokenRig(t, organizationTokensPerm)
	victim := rig.create(t, scopeOrgA, `{"name":"victim"}`)
	before, beforeAudit := len(rig.store.rows), len(rig.store.audit)
	mint := func(name, role string, perms []string) string {
		s, _, err := db.MintTokenWith(t.Context(), rig.tokens, db.OrganizationTokenTarget(mustUUID(t, scopeOrgA)), name, role, perms, testSub, time.Time{}, time.Now())
		if err != nil {
			t.Fatalf("mint %s: %v", name, err)
		}
		return s
	}
	all := db.GrantableTokenPermissionsFor(db.TokenScopeOrganization)
	secrets := map[string]string{
		"agent":          mint("agent", db.AgentClientRole, nil),
		"project-agent":  mint("project-agent", db.ProjectAgentClientRole, nil),
		"files-writer":   mint("files-writer", db.ProjectFilesWriterRole, nil),
		"everything-set": mint("everything-set", "", all),
	}
	now := time.Now()
	inst, _, err := db.MintTokenWith(t.Context(), rig.tokens, db.InstallTokenTarget(), "inst", "", []string{"Organizations: Read", "Users: Read"}, testSub, now.Add(time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	secrets["install"] = inst
	// The permission itself cannot be given to a token of any scope.
	for _, perm := range []string{"Organizations: Patch", "Organizations: Delete"} {
		if _, _, err := db.MintTokenWith(t.Context(), rig.tokens, db.OrganizationTokenTarget(mustUUID(t, scopeOrgA)), "x", "", []string{perm}, testSub, time.Time{}, now); !errors.Is(err, db.ErrProjectTokenPermission) {
			t.Errorf("minting a token with %s = %v, want ErrProjectTokenPermission", perm, err)
		}
	}
	for name, secret := range secrets {
		for route, rec := range map[string]*httptest.ResponseRecorder{
			"list":   rig.asToken(secret, http.MethodGet, orgTokensPath(scopeOrgA), ""),
			"create": rig.asToken(secret, http.MethodPost, orgTokensPath(scopeOrgA), `{"name":"escalate"}`),
			"revoke": rig.asToken(secret, http.MethodDelete, orgTokenPath(scopeOrgA, victim.Token.ID), ""),
		} {
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s token: %s = %d, want 403: %s", name, route, rec.Code, rec.Body)
			}
		}
	}
	if len(rig.store.rows) != before || len(rig.store.audit) != beforeAudit {
		t.Errorf("a token changed the store: %d rows (was %d), %d audit rows (was %d)", len(rig.store.rows), before, len(rig.store.audit), beforeAudit)
	}
	if got := rig.list(t, scopeOrgA); got[len(got)-1].Status != ProjectTokenActive {
		t.Errorf("a token revoked the victim: %+v", got)
	}
}

// The handlers refuse anything but a signed-in user themselves, so a route
// whose permission a token DOES hold still does not let one manage tokens.
func TestOrganizationTokenHandlersRefuseNonUsers(t *testing.T) {
	t.Parallel()
	// A permission an organization token can hold, so the guard lets it by.
	rig := newOrgTokenRig(t, InOrganization(Permission{Resource: Projects, Verb: Read}))
	rig.grantIn(scopeOrgA, Permission{Resource: Projects, Verb: Read})
	victim := rig.create(t, scopeOrgA, `{"name":"victim"}`)
	s, _, err := db.MintTokenWith(t.Context(), rig.tokens, db.OrganizationTokenTarget(mustUUID(t, scopeOrgA)), "reader", "", []string{"Projects: Read"}, testSub, time.Time{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	before, beforeAudit := len(rig.store.rows), len(rig.store.audit)
	for route, rec := range map[string]*httptest.ResponseRecorder{
		"list":   rig.asToken(s, http.MethodGet, orgTokensPath(scopeOrgA), ""),
		"create": rig.asToken(s, http.MethodPost, orgTokensPath(scopeOrgA), `{"name":"escalate"}`),
		"revoke": rig.asToken(s, http.MethodDelete, orgTokenPath(scopeOrgA, victim.Token.ID), ""),
	} {
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "only a signed-in user") {
			t.Errorf("%s by a token = %d: %s, want the handler's own 403", route, rec.Code, rec.Body)
		}
	}
	// And called with no session in the context at all.
	ctx := context.Background()
	if _, err := rig.api.List(ctx, &OrganizationTokensInput{OrgID: scopeOrgA}); err == nil {
		t.Error("List served a caller with no session")
	}
	in := &CreateOrganizationTokenInput{OrgID: scopeOrgA}
	in.Body.Name = "x"
	if _, err := rig.api.Create(ctx, in); err == nil {
		t.Error("Create served a caller with no session")
	}
	if _, err := rig.api.Revoke(ctx, &RevokeOrganizationTokenInput{OrgID: scopeOrgA, TokenID: victim.Token.ID}); err == nil {
		t.Error("Revoke served a caller with no session")
	}
	if len(rig.store.rows) != before || len(rig.store.audit) != beforeAudit || rig.store.rows[0].RevokedAt.Valid {
		t.Error("a non-user changed the store")
	}
}

// Create and revoke each write one audit row for the organization, naming
// the token and its role and never the set, in the same transaction as the
// change.
func TestOrganizationTokenAudit(t *testing.T) {
	t.Parallel()
	rig := newOrgTokenRig(t, organizationTokensPerm)
	rig.grantIn(scopeOrgA, organizationsPatch, Permission{Resource: ProjectFiles, Verb: Read}, Permission{Resource: Projects, Verb: Create})
	ci := rig.create(t, scopeOrgA, `{"name":"ci","role":"Project Agent Client"}`)
	rig.create(t, scopeOrgA, `{"name":"maker","permissions":["ProjectFiles: Read","Projects: Create"]}`)
	if rec := rig.asUser(http.MethodDelete, orgTokenPath(scopeOrgA, ci.Token.ID), ""); rec.Code != http.StatusNoContent {
		t.Fatal(rec.Code)
	}
	// A repeated revoke, a refused create and a missing token write nothing.
	rig.asUser(http.MethodDelete, orgTokenPath(scopeOrgA, ci.Token.ID), "")
	rig.asUser(http.MethodPost, orgTokensPath(scopeOrgA), `{"name":"ci"}`)
	rig.asUser(http.MethodDelete, orgTokenPath(scopeOrgA, scopeNone), "")
	want := []string{
		scopeOrgA + "|" + testSub + "|token|create|ci (Project Agent Client)",
		scopeOrgA + "|" + testSub + "|token|create|maker (Custom)",
		scopeOrgA + "|" + testSub + "|token|revoke|ci (Project Agent Client)",
	}
	if got := rig.auditLines(); !reflect.DeepEqual(got, want) {
		t.Errorf("audit rows:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, e := range rig.store.audit {
		if strings.Contains(e.Subject, "Projects") || strings.Contains(e.Subject, "ProjectFiles") || strings.Contains(e.Subject, "hgo_") {
			t.Errorf("audit subject %q names a permission or a secret", e.Subject)
		}
		if e.Kind != "token" {
			t.Errorf("audit kind %q", e.Kind)
		}
	}
}

// A failed audit write rolls the change back: no token is stored, and none
// is left revoked.
func TestOrganizationTokenAuditFailureRollsBack(t *testing.T) {
	t.Parallel()
	rig := newOrgTokenRig(t, organizationTokensPerm)
	keep := rig.create(t, scopeOrgA, `{"name":"keep"}`)
	rig.store.failAudit = true
	rec := rig.asUser(http.MethodPost, orgTokensPath(scopeOrgA), `{"name":"lost"}`)
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "hgo_") {
		t.Errorf("create with a failing audit = %d: %s", rec.Code, rec.Body)
	}
	if rec := rig.asUser(http.MethodDelete, orgTokenPath(scopeOrgA, keep.Token.ID), ""); rec.Code != http.StatusInternalServerError {
		t.Errorf("revoke with a failing audit = %d", rec.Code)
	}
	rig.store.failAudit = false
	got := rig.list(t, scopeOrgA)
	if len(got) != 1 || got[0].Name != "keep" || got[0].Status != ProjectTokenActive {
		t.Errorf("tokens after the rolled-back writes = %+v", got)
	}
	if n := len(rig.store.audit); n != 1 {
		t.Errorf("%d audit rows, want the one create", n)
	}
}

// The create body's permission enum is exactly the organization allow-list,
// so the OpenAPI document never offers one the store would refuse or hides
// one it accepts.
func TestOrganizationTokenEnumMatchesAllowList(t *testing.T) {
	t.Parallel()
	f, ok := reflect.TypeOf(CreateOrganizationTokenInput{}.Body).FieldByName("Permissions")
	if !ok {
		t.Fatal("no Permissions field")
	}
	got := strings.Split(f.Tag.Get("enum"), ",")
	if want := db.GrantableTokenPermissionsFor(db.TokenScopeOrganization); !reflect.DeepEqual(got, want) {
		t.Errorf("enum = %v\nallow-list = %v", got, want)
	}
}

// The handler's own allow-list check does not rely on the request body's
// enum: called directly (as a client that skips validation would), a name no
// organization token may hold is 422 whatever the creator holds, and nothing
// is stored.
func TestOrganizationTokenAllowListWithoutTheEnum(t *testing.T) {
	t.Parallel()
	rig := newOrgTokenRig(t, organizationTokensPerm)
	held := map[string]bool{}
	for _, p := range []string{"Organizations|Patch", "Secrets|Create", "Projects|Patch", "RoleBindings|Create"} {
		held[organizationDomainOf(scopeOrgA)+"|"+p] = true
	}
	rig.grants.set(held)
	ctx := noteRequestSession(context.Background(), &Session{UserID: testSub})
	for _, perm := range []string{"Organizations: Patch", "Secrets: Create", "Projects: Patch", "RoleBindings: Create"} {
		in := &CreateOrganizationTokenInput{OrgID: scopeOrgA}
		in.Body.Name = "x"
		in.Body.Permissions = []string{perm}
		_, err := rig.api.Create(ctx, in)
		var se interface{ GetStatus() int }
		if !errors.As(err, &se) || se.GetStatus() != http.StatusUnprocessableEntity {
			t.Errorf("%s = %v, want 422", perm, err)
		}
	}
	if len(rig.store.rows) != 0 {
		t.Errorf("%d tokens stored", len(rig.store.rows))
	}
}
