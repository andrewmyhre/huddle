package server

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/andrewmyhre/huddle/db"
	"go.uber.org/zap"
)

// These tests cover the ceiling of a token of every scope (IMM-2837) against
// the real role definitions in a memory enforcer, and the guard's refusal of
// the two new scopes until IMM-2838 teaches it their reach. No Postgres.

const ceilOtherOrg = "d9000000-0000-4000-8000-0000000000d9"

// The creator must hold each permission in the token's own scope: a project
// token in the project, an organization token in the organization, an install
// token globally.
func TestTokenCeilingMissingPerScope(t *testing.T) {
	t.Parallel()
	e, err := db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	authz := CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}
	org, other := mustUUID(t, permOrg), mustUUID(t, ceilOtherOrg)
	orgDom, otherDom := db.OrganizationDomain(org), db.OrganizationDomain(other)
	for _, b := range [][3]string{
		{"contrib", "Contributor", permProj},
		{"orgmgr", db.OrganizationManagerRole, orgDom},
		{"othermgr", db.OrganizationManagerRole, otherDom},
		{"projmgr", "Project Manager", permProj},
		{"admin", db.AdminRole, db.Global},
	} {
		if _, err := e.AddGroupingPolicy(b[0], b[1], b[2]); err != nil {
			t.Fatal(err)
		}
	}
	proj := mustUUID(t, permProj)
	project, organization, install := db.ProjectTokenTarget(proj), db.OrganizationTokenTarget(org), db.InstallTokenTarget()
	for _, c := range []struct {
		name    string
		who     string
		target  db.TokenTarget
		perms   []string
		missing string
	}{
		// Project: held in the project's own domain.
		{"project: contributor, files", "contrib", project, []string{"ProjectFiles: Read"}, ""},
		{"project: contributor, delete conv", "contrib", project, []string{"AgentConversations: Delete"}, "AgentConversations: Delete"},
		// Organization: a role held in the organization's domain reaches it.
		{"org: manager, files and Projects: Create", "orgmgr", organization, []string{"ProjectFiles: Read", "Projects: Create"}, ""},
		{"org: manager of another org", "othermgr", organization, []string{"ProjectFiles: Read"}, "ProjectFiles: Read"},
		// A binding in one project of the organization is not the organization's.
		{"org: project-only manager", "projmgr", organization, []string{"ProjectFiles: Read"}, "ProjectFiles: Read"},
		{"org: contributor lacks Projects: Create", "contrib", organization, []string{"Projects: Create"}, "Projects: Create"},
		// Order of the request does not change the answer.
		{"org: manager, set order does not matter", "orgmgr", organization, []string{"Projects: Create", "ProjectFiles: Read"}, ""},
		// Install: global only.
		{"install: admin, operator reads", "admin", install, []string{"Organizations: Read", "ActivityCounts: Read", "Users: Read"}, ""},
		{"install: org manager lacks Organizations: Read", "orgmgr", install, []string{"Organizations: Read"}, "Organizations: Read"},
		{"install: nobody", "nobody", install, []string{"Users: Read"}, "Users: Read"},
	} {
		got, err := TokenCeilingMissing(authz, c.who, c.target, other, c.perms)
		if err != nil || got != c.missing {
			t.Errorf("%s: missing %q, %v; want %q", c.name, got, err, c.missing)
		}
	}
}

// A permission outside the scope's allow-list is db.ErrProjectTokenPermission
// whatever the creator holds (a 422, not a 403), a nil authorizer and a target
// that is not a scope fail closed.
func TestTokenCeilingRefusals(t *testing.T) {
	t.Parallel()
	e, err := db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	authz := CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}
	if _, err := e.AddGroupingPolicy("admin", db.AdminRole, db.Global); err != nil {
		t.Fatal(err)
	}
	org := mustUUID(t, permOrg)
	for _, c := range []struct {
		name   string
		target db.TokenTarget
		perms  []string
	}{
		{"install files", db.InstallTokenTarget(), []string{"ProjectFiles: Read"}},
		{"install conversations", db.InstallTokenTarget(), []string{"AgentConversations: Read"}},
		{"install Organizations: Delete", db.InstallTokenTarget(), []string{"Organizations: Delete"}},
		{"install Secrets", db.InstallTokenTarget(), []string{"Secrets: Read"}},
		{"org Projects: Patch", db.OrganizationTokenTarget(org), []string{"Projects: Patch"}},
		{"org Secrets", db.OrganizationTokenTarget(org), []string{"Secrets: Create"}},
		{"project Projects: Create", db.ProjectTokenTarget(mustUUID(t, permProj)), []string{"Projects: Create"}},
	} {
		if _, err := TokenCeilingMissing(authz, "admin", c.target, org, c.perms); !errors.Is(err, db.ErrProjectTokenPermission) {
			t.Errorf("%s = %v, want ErrProjectTokenPermission", c.name, err)
		}
	}
	if _, err := TokenCeilingMissing(nil, "admin", db.InstallTokenTarget(), org, []string{"Users: Read"}); !errors.Is(err, errNoCeilingAuthorizer) {
		t.Errorf("nil authorizer = %v, want errNoCeilingAuthorizer", err)
	}
	if _, err := TokenCeilingMissing(authz, "admin", db.TokenTarget{}, org, []string{"Users: Read"}); err == nil {
		t.Error("a target with no scope was checked")
	}
	if _, ok := tokenCeilingScope(db.TokenTarget{Scope: "galaxy"}, org); ok {
		t.Error("an unknown scope has a ceiling scope")
	}
}

// The scope a ceiling is checked in is exactly the token's own: project and
// its organization, organization alone, global alone.
func TestTokenCeilingScopeDomains(t *testing.T) {
	t.Parallel()
	proj, org := mustUUID(t, permProj), mustUUID(t, permOrg)
	orgDom := db.OrganizationDomain(org)
	for _, c := range []struct {
		name   string
		target db.TokenTarget
		want   db.Scope
	}{
		{"project", db.ProjectTokenTarget(proj), db.Scope{Project: permProj, Organization: orgDom}},
		{"organization", db.OrganizationTokenTarget(org), db.Scope{Organization: orgDom}},
		{"install", db.InstallTokenTarget(), db.Scope{}},
	} {
		got, ok := tokenCeilingScope(c.target, org)
		if !ok || got != c.want {
			t.Errorf("%s ceiling scope = %+v (%v), want %+v", c.name, got, ok, c.want)
		}
	}
}

// What a token's actor is, by scope, read back through the Token the
// middleware builds from a stored row.
func TestTokenActorByScope(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		scope db.TokenScope
		want  string
	}{
		{"", "token:ci"},
		{db.TokenScopeProject, "token:ci"},
		{db.TokenScopeOrganization, "token:org:" + permOrg + ":ci"},
		{db.TokenScopeInstall, "token:install:ci"},
	} {
		if got := (&Token{Scope: c.scope, OrganizationID: permOrg, Name: "ci"}).Actor(); got != c.want {
			t.Errorf("Actor() for scope %q = %q, want %q", c.scope, got, c.want)
		}
	}
}

// The middleware carries a stored row's scope and organization onto the
// Token, so IMM-2838's guard can read them.
func TestBearerCarriesScopeAndOrganization(t *testing.T) {
	t.Parallel()
	tokens := newMemTokens()
	org := mustUUID(t, permOrg)
	secret, row, err := db.MintTokenWith(t.Context(), tokens, db.OrganizationTokenTarget(org), "o", db.AgentClientRole, nil, "creator", time.Time{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var got *Token
	h := bearerMiddleware(tokens, time.Now, zap.NewNop())(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got, _ = TokenFromContext(r.Context())
	}))
	req, _ := http.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("Authorization", "Bearer "+secret)
	h.ServeHTTP(discard{}, req)
	if got == nil || got.Scope != db.TokenScopeOrganization || got.OrganizationID != permOrg || got.ProjectID != "" || got.Actor() != "token:org:"+permOrg+":o" {
		t.Errorf("token = %+v (row %v)", got, row.ID)
	}
}

type discard struct{}

func (discard) Header() http.Header         { return http.Header{} }
func (discard) Write(b []byte) (int, error) { return len(b), nil }
func (discard) WriteHeader(int)             {}
