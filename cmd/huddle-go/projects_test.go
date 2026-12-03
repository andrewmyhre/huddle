package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/server"
)

// The project routes are registered in newRouter, so their permissions are
// tested here; their behaviour is tested in server/projects_test.go.

var projectRoutes = []struct {
	method, path, id string
	perm             server.Permission
}{
	{http.MethodGet, server.ProjectsPath, "list-projects", server.Authenticated},
	{http.MethodGet, server.ProjectPath, "get-project", server.InProject(server.Permission{Resource: server.Projects, Verb: server.Read})},
	{http.MethodPatch, server.ProjectPath, "patch-project", server.InProject(server.Permission{Resource: server.Projects, Verb: server.Patch})},
	{http.MethodDelete, server.ProjectPath, "delete-project", server.InProject(server.Permission{Resource: server.Projects, Verb: server.Delete})},
	{http.MethodPost, server.OrganizationProjectsPath, "create-organization-project", server.InOrganization(server.Permission{Resource: server.Projects, Verb: server.Create})},
	// The organizations API (IMM-2184).
	{http.MethodGet, server.OrganizationsPath, "list-organizations", server.Authenticated},
	{http.MethodPost, server.OrganizationsPath, "create-organization", server.Authenticated},
	{http.MethodGet, server.OrganizationPath, "get-organization", server.InOrganization(server.Permission{Resource: server.Organizations, Verb: server.Read})},
	{http.MethodPatch, server.OrganizationPath, "patch-organization", server.InOrganization(server.Permission{Resource: server.Organizations, Verb: server.Patch})},
	{http.MethodDelete, server.OrganizationPath, "delete-organization", server.InOrganization(server.Permission{Resource: server.Organizations, Verb: server.Delete})},
	// The Admin's list (IMM-2255): checked globally, never InOrganization, so
	// an Organization Admin or Owner (who hold Organizations: Read in their
	// own organization) is refused.
	{http.MethodGet, server.AdminOrganizationsPath, "list-admin-organizations", server.Permission{Resource: server.Organizations, Verb: server.Read}},
	{http.MethodGet, server.OrganizationBindingsPath, "list-organization-bindings", server.InOrganization(server.Permission{Resource: server.RoleBindingsResource, Verb: server.Read})},
	{http.MethodPost, server.OrganizationBindingsPath, "create-organization-binding", server.InOrganization(server.Permission{Resource: server.RoleBindingsResource, Verb: server.Create})},
	{http.MethodDelete, server.OrganizationBindingsPath, "delete-organization-binding", server.InOrganization(server.Permission{Resource: server.RoleBindingsResource, Verb: server.Delete})},
}

func TestProjectRoutesDeclareTheirPermissions(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, projects: server.NewProjectAPI(nil, nil, nil, nil), organizations: server.NewOrganizationAPI(nil, nil, nil, nil), admin: server.NewAdminAPI(nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]server.RouteInfo{}
	for _, r := range router.Routes() {
		got[r.OperationID] = r
	}
	for _, w := range projectRoutes {
		r := got[w.id]
		if r.Method != w.method || r.Path != w.path || r.Permission != w.perm {
			t.Errorf("route %s = %+v, want %s %s %s (project-scoped %v, organization-scoped %v)", w.id, r, w.method, w.path, w.perm, server.IsProjectScoped(w.perm), server.IsOrganizationScoped(w.perm))
		}
	}
}

// TestProjectRoutesOverRealRBAC: through newRouter and the real policy, a
// Contributor bound in project A reads A, by id and by slug, and is refused
// B either way; the admin creates both.
func TestProjectRoutesOverRealRBAC(t *testing.T) {
	const admin, reader, orgManager = "100000000000000000001", "100000000000000000002", "100000000000000000003"
	pool := testPool(t)
	e, err := db.NewEnforcer(context.Background(), pool, admin)
	if err != nil {
		t.Fatal(err)
	}
	// The operator is Owner of the default organization (migration 000030);
	// its global Admin binding creates no project (IMM-2254).
	if _, err := e.AddGroupingPolicy(admin, db.OrganizationOwnerRole, db.OrganizationDomain(db.DefaultOrganization())); err != nil {
		t.Fatal(err)
	}
	authz := server.CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}
	router, err := newRouter(deps{
		sessions:   sessionsOf{sessionID(1): admin, sessionID(2): reader, sessionID(3): orgManager},
		authorizer: authz, roles: authz,
		projects: server.NewProjectAPI(pool, authz, authz, nil),
		slugs:    sqlc.New(pool),
		// As in production (main.go), so an organization binding applies.
		projectOrgs: sqlc.New(pool),
	})
	if err != nil {
		t.Fatal(err)
	}
	h, err := router.Build(nil)
	if err != nil {
		t.Fatal(err)
	}
	do := func(as int, method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.AddCookie(&http.Cookie{Name: server.SessionCookie, Value: sessionID(as)})
		h.ServeHTTP(rec, req)
		return rec
	}
	var ids []string
	for _, slug := range []string{"a", "b"} {
		rec := do(1, http.MethodPost, server.OrganizationsPath+"/"+db.DefaultOrganizationID+"/projects", `{"slug":"`+slug+`","name":"x"}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("admin POST = %d %s", rec.Code, rec.Body)
		}
		ids = append(ids, between(rec.Body.String(), `"id":"`, `"`))
	}
	if _, err := e.AddGroupingPolicy(reader, "Contributor", ids[0]); err != nil {
		t.Fatal(err)
	}
	if rec := do(2, http.MethodGet, server.ProjectsPath+"/"+ids[0], ""); rec.Code != http.StatusOK {
		t.Errorf("reader GET A = %d %s, want 200", rec.Code, rec.Body)
	}
	if rec := do(2, http.MethodGet, server.ProjectsPath+"/"+ids[1], ""); rec.Code != http.StatusForbidden {
		t.Errorf("reader GET B = %d %s, want 403", rec.Code, rec.Body)
	}
	// newRouter wires the slug store (IMM-2179): the slug reaches A and is
	// answered with A's id, and B's slug is refused as B's id is.
	if rec := do(2, http.MethodGet, server.ProjectsPath+"/a", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"id":"`+ids[0]+`"`) {
		t.Errorf("reader GET a = %d %s, want 200 with A's id", rec.Code, rec.Body)
	}
	if rec := do(2, http.MethodGet, server.ProjectsPath+"/b", ""); rec.Code != http.StatusForbidden {
		t.Errorf("reader GET b = %d %s, want 403", rec.Code, rec.Body)
	}
	if rec := do(2, http.MethodGet, server.ProjectsPath, ""); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), ids[1]) || !strings.Contains(rec.Body.String(), ids[0]) {
		t.Errorf("reader list = %d %s, want only A", rec.Code, rec.Body)
	}
	// newRouter wires the organization store (IMM-2183): a binding in the
	// default organization's domain reaches B, which is in it.
	if _, err := e.AddGroupingPolicy(orgManager, db.OrganizationManagerRole, db.OrganizationDomain(db.DefaultOrganization())); err != nil {
		t.Fatal(err)
	}
	if rec := do(3, http.MethodPatch, server.ProjectsPath+"/"+ids[1], `{"name":"y"}`); rec.Code != http.StatusOK {
		t.Errorf("organization manager PATCH B = %d %s, want 200", rec.Code, rec.Body)
	}
}
