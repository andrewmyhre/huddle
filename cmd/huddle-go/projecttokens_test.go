package main

import (
	"net/http"
	"testing"

	"github.com/andrewmyhre/huddle/server"
)

// TestProjectTokenRoutesNeedProjectPatch: the token management routes
// (IMM-2150) are registered at their paths with the project settings
// permission, Projects: Patch in the project, which neither token role
// holds. Their behaviour, the permission denials included, is tested in
// server/projecttokens_test.go with this same permission.
func TestProjectTokenRoutesNeedProjectPatch(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, projectTokens: server.NewProjectTokenAPI(nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]server.RouteInfo{}
	for _, r := range router.Routes() {
		got[r.OperationID] = r
	}
	want := server.InProject(server.Permission{Resource: server.Projects, Verb: server.Patch})
	for _, w := range []struct{ method, path, id string }{
		{http.MethodGet, server.ProjectTokensPath, "list-project-tokens"},
		{http.MethodPost, server.ProjectTokensPath, "create-project-token"},
		{http.MethodDelete, server.ProjectTokenPath, "revoke-project-token"},
		{http.MethodPost, server.ProjectTokenRotatePath, "rotate-project-token"},
	} {
		r, ok := got[w.id]
		if !ok {
			t.Errorf("route %s is not registered", w.id)
			continue
		}
		if r.Method != w.method || r.Path != w.path || r.Permission != want {
			t.Errorf("route %s = %+v, want %s %s Projects: Patch in the project", w.id, r, w.method, w.path)
		}
	}
}
