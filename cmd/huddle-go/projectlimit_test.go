package main

import (
	"net/http"
	"testing"

	"github.com/andrewmyhre/huddle/server"
)

// TestProjectLimitRoutesPermissions: the organization project limit routes
// (IMM-2849) are registered at their paths. Reading it needs
// Organizations: Read in the organization; setting it needs
// OrganizationLimits: Patch checked globally, which only the Admin holds, so
// not Organizations: Patch (an Owner has that in its own organization and
// could raise its own limit). The behaviour is tested in
// server/projectlimit_db_test.go. Kills: the setter registered with
// Organizations: Patch, or with an organization-scoped permission
// (assertion on the permission).
func TestProjectLimitRoutesPermissions(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, projects: server.NewProjectAPI(nil, nil, nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]server.RouteInfo{}
	for _, r := range router.Routes() {
		got[r.OperationID] = r
	}
	for _, w := range []struct {
		method, id, path string
		perm             server.Permission
	}{
		{http.MethodGet, "get-organization-project-limit", "/api/v1/orgs/{orgID}/project-limit", server.InOrganization(server.Permission{Resource: server.Organizations, Verb: server.Read})},
		{http.MethodPut, "set-organization-project-limit", "/api/v1/admin/organizations/{organizationID}/project-limit", server.Permission{Resource: server.OrganizationLimits, Verb: server.Patch}},
	} {
		r, ok := got[w.id]
		if !ok {
			t.Errorf("route %s is not registered", w.id)
			continue
		}
		if r.Method != w.method || r.Path != w.path || r.Permission != w.perm {
			t.Errorf("route %s = %+v, want %s %s %v", w.id, r, w.method, w.path, w.perm)
		}
	}
}
