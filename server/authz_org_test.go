package server

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
)

// projectOrgs is a ProjectOrganizations over a project id -> organization
// id map. It fails every lookup when fail is set.
type projectOrgs struct {
	orgOf map[string]string
	fail  bool
	calls int
}

func (o *projectOrgs) GetProjectOrganizationID(_ context.Context, id pgtype.UUID) (pgtype.UUID, error) {
	o.calls++
	var out pgtype.UUID
	if o.fail {
		return out, errors.New("store down")
	}
	org, ok := o.orgOf[uuidString(id)]
	if !ok {
		return out, pgx.ErrNoRows
	}
	if err := out.Scan(org); err != nil {
		return out, err
	}
	return out, nil
}

const (
	guardOrgA  = "a0000000-0000-4000-8000-0000000000a0"
	guardOrgB  = "b0000000-0000-4000-8000-0000000000b0"
	guardProjA = "a1000000-0000-4000-8000-0000000000a1"
	guardProjB = "b1000000-0000-4000-8000-0000000000b1"
)

func orgDomain(t *testing.T, id string) string {
	t.Helper()
	var u pgtype.UUID
	if err := u.Scan(id); err != nil {
		t.Fatal(err)
	}
	return db.OrganizationDomain(u)
}

// orgGuardRig is a router over the real role definitions (in memory) with a
// project route needing Projects: Delete, a global route needing
// Providers: Read, and the organization store orgs.
func orgGuardRig(t *testing.T, orgs ProjectOrganizations) (*db.Enforcer, http.Handler) {
	t.Helper()
	e, err := db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	r := NewRouter("t", "0").WithAuth(newMemStore(), CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}})
	if orgs != nil {
		r = r.WithProjectOrganizations(orgs)
	}
	if err := Register(r, op(http.MethodDelete, "/projects/{projectID}", InProject(Permission{Resource: Projects, Verb: Delete})), okHandler); err != nil {
		t.Fatal(err)
	}
	if err := Register(r, op(http.MethodGet, "/providers", Permission{Resource: Providers, Verb: Read}), okHandler); err != nil {
		t.Fatal(err)
	}
	if err := Register(r, op(http.MethodGet, "/users", Permission{Resource: Users, Verb: Read}), okHandler); err != nil {
		t.Fatal(err)
	}
	return e, mustBuild(t, r, zap.NewNop())
}

func newProjectOrgs() *projectOrgs {
	return &projectOrgs{orgOf: map[string]string{guardProjA: guardOrgA, guardProjB: guardOrgB}}
}

// TestGuardChecksTheProjectsOrganization: a user bound only in organization
// A passes a project route for A's project and is refused for B's, for an
// unknown project, and for a path that names A's organization domain as if
// it were a project. It never reaches a global route.
func TestGuardChecksTheProjectsOrganization(t *testing.T) {
	t.Parallel()
	orgs := newProjectOrgs()
	e, h := orgGuardRig(t, orgs)
	if _, err := e.AddGroupingPolicy(testSub, db.OrganizationAdminRole, orgDomain(t, guardOrgA)); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]int{
		"/projects/" + guardProjA:                        http.StatusOK,
		"/projects/" + guardProjB:                        http.StatusForbidden,
		"/projects/c1000000-0000-4000-8000-0000000000c1": http.StatusForbidden, // no such project
		"/projects/" + orgDomain(t, guardOrgA):           http.StatusForbidden,
		"/projects/" + guardOrgA:                         http.StatusForbidden, // the organization's bare id
	} {
		if rec := serve(t, h, http.MethodDelete, path); rec.Code != want {
			t.Errorf("DELETE %s = %d, want %d: %s", path, rec.Code, want, rec.Body)
		}
	}
	if rec := serve(t, h, http.MethodGet, "/providers"); rec.Code != http.StatusForbidden {
		t.Errorf("GET /providers as an Organization Admin = %d, want 403", rec.Code)
	}
}

// TestGuardOrganizationStore: without an organization store only project
// and global bindings apply, so the organization binding grants nothing;
// with a failing one the request is a 503, never a 403; and a global route
// does not ask it.
func TestGuardOrganizationStore(t *testing.T) {
	t.Parallel()
	e, h := orgGuardRig(t, nil)
	if _, err := e.AddGroupingPolicy(testSub, db.OrganizationManagerRole, orgDomain(t, guardOrgA)); err != nil {
		t.Fatal(err)
	}
	if rec := serve(t, h, http.MethodDelete, "/projects/"+guardProjA); rec.Code != http.StatusForbidden {
		t.Errorf("no organization store: %d, want 403", rec.Code)
	}

	orgs := newProjectOrgs()
	orgs.fail = true
	e, h = orgGuardRig(t, orgs)
	if _, err := e.AddGroupingPolicy(testSub, db.OrganizationManagerRole, orgDomain(t, guardOrgA)); err != nil {
		t.Fatal(err)
	}
	if rec := serve(t, h, http.MethodDelete, "/projects/"+guardProjA); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("organization store down: %d, want 503", rec.Code)
	}
	orgs.calls = 0
	serve(t, h, http.MethodGet, "/providers")
	if orgs.calls != 0 {
		t.Errorf("a global route asked the organization store %d times", orgs.calls)
	}
}

// TestGuardGlobalBindingGrantsOnlyAdmin (IMM-2254): a global binding passes
// the global operating route and no project route; a stored global binding
// of any other role, a Manager written by hand, passes nothing; and the
// Admin passes a project route only where an organization binding says so.
func TestGuardGlobalBindingGrantsOnlyAdmin(t *testing.T) {
	t.Parallel()
	e, h := orgGuardRig(t, newProjectOrgs())
	if _, err := e.AddGroupingPolicy(testSub, "Manager", db.Global); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{guardProjA, guardProjB} {
		if rec := serve(t, h, http.MethodDelete, "/projects/"+p); rec.Code != http.StatusForbidden {
			t.Errorf("stray global Manager: DELETE /projects/%s = %d, want 403", p, rec.Code)
		}
	}
	if rec := serve(t, h, http.MethodGet, "/users"); rec.Code != http.StatusForbidden {
		t.Errorf("stray global Manager: GET /users = %d, want 403", rec.Code)
	}
	if _, err := e.AddGroupingPolicy(testSub, db.AdminRole, db.Global); err != nil {
		t.Fatal(err)
	}
	if rec := serve(t, h, http.MethodGet, "/users"); rec.Code != http.StatusOK {
		t.Errorf("global Admin: GET /users = %d, want 200", rec.Code)
	}
	for _, p := range []string{guardProjA, guardProjB} {
		if rec := serve(t, h, http.MethodDelete, "/projects/"+p); rec.Code != http.StatusForbidden {
			t.Errorf("global Admin and a stray Manager: DELETE /projects/%s = %d, want 403", p, rec.Code)
		}
	}
	// Owner of A only: A's project passes, B's does not.
	if _, err := e.AddGroupingPolicy(testSub, db.OrganizationOwnerRole, orgDomain(t, guardOrgA)); err != nil {
		t.Fatal(err)
	}
	if rec := serve(t, h, http.MethodDelete, "/projects/"+guardProjA); rec.Code != http.StatusOK {
		t.Errorf("Admin and Owner of A: DELETE A's project = %d, want 200", rec.Code)
	}
	if rec := serve(t, h, http.MethodDelete, "/projects/"+guardProjB); rec.Code != http.StatusForbidden {
		t.Errorf("Admin and Owner of A: DELETE B's project = %d, want 403", rec.Code)
	}
}

// TestGuardHandsTheResolvedScope: a handler reads the scope the guard
// authorized in from the context, and it carries the organization the
// store says the project is in, never one taken from the request. A
// global route gets the global scope; an Authenticated one none.
func TestGuardHandsTheResolvedScope(t *testing.T) {
	t.Parallel()
	e, err := db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	// The operator: Admin, and Owner of both organizations (IMM-2254).
	for _, g := range [][3]string{{testSub, db.AdminRole, db.Global}, {testSub, db.OrganizationOwnerRole, orgDomain(t, guardOrgA)}, {testSub, db.OrganizationOwnerRole, orgDomain(t, guardOrgB)}} {
		if _, err := e.AddGroupingPolicy(g[0], g[1], g[2]); err != nil {
			t.Fatal(err)
		}
	}
	r := NewRouter("t", "0").WithAuth(newMemStore(), CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}).WithProjectOrganizations(newProjectOrgs())
	var got db.Scope
	var gotOK bool
	capture := http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		got, gotOK = AuthScopeFromContext(req.Context())
	})
	for _, reg := range []struct {
		path string
		perm Permission
	}{
		{"/projects/{projectID}", InProject(Permission{Resource: Projects, Verb: Read})},
		{"/users", Permission{Resource: Users, Verb: Read}},
		{"/me", Authenticated},
	} {
		if err := RegisterHandler(r, op(http.MethodGet, reg.path, reg.perm), capture); err != nil {
			t.Fatal(err)
		}
	}
	h := mustBuild(t, r, zap.NewNop())
	for _, c := range []struct {
		path   string
		code   int
		want   db.Scope
		wantOK bool
	}{
		// The organization the request names only selects; the scope is
		// the store's answer. Naming another organization than the
		// project's never becomes the scope: the project is not found
		// there (IMM-2184), and no handler runs. The answer is 403: a hidden
		// project is checked globally and no global role holds a project
		// permission since IMM-2254, so it is no longer a 404 to anyone.
		{"/projects/" + guardProjA + "?organization=" + guardOrgA, http.StatusOK, db.Scope{Project: guardProjA, Organization: orgDomain(t, guardOrgA)}, true},
		{"/projects/" + guardProjA + "?organization=" + guardOrgB, http.StatusForbidden, db.Scope{}, false},
		{"/projects/" + guardProjB, http.StatusOK, db.Scope{Project: guardProjB, Organization: orgDomain(t, guardOrgB)}, true},
		{"/users", http.StatusOK, db.Scope{Project: db.Global}, true},
		{"/me", http.StatusOK, db.Scope{}, false},
	} {
		got, gotOK = db.Scope{}, false
		if rec := serve(t, h, http.MethodGet, c.path); rec.Code != c.code {
			t.Fatalf("GET %s = %d, want %d", c.path, rec.Code, c.code)
		}
		if got != c.want || gotOK != c.wantOK {
			t.Errorf("GET %s: AuthScopeFromContext = %+v, %v; want %+v, %v", c.path, got, gotOK, c.want, c.wantOK)
		}
	}
}
