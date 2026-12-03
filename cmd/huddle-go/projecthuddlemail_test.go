package main

import (
	"net/http"
	"testing"

	"github.com/andrewmyhre/go-web-base/core/app"
	"github.com/andrewmyhre/huddle/server"
)

// TestProjectHuddleMailRoutePermissions: a project's Huddle Mail opt-in
// (IMM-2755) is read with ProjectMCPServers: Read and switched with
// ProjectMCPServers: Patch, the permissions that manage its MCP servers.
func TestProjectHuddleMailRoutePermissions(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, projectHuddleMail: server.NewProjectHuddleMailAPI(nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]server.RouteInfo{}
	for _, r := range router.Routes() {
		got[r.OperationID] = r
	}
	in := func(v server.Verb) server.Permission {
		return server.InProject(server.Permission{Resource: server.ProjectMCPServers, Verb: v})
	}
	for _, w := range []struct {
		method, id string
		perm       server.Permission
	}{
		{http.MethodGet, "get-project-huddle-mail", in(server.Read)},
		{http.MethodPut, "set-project-huddle-mail", in(server.Patch)},
	} {
		r, ok := got[w.id]
		if !ok {
			t.Errorf("route %s is not registered", w.id)
			continue
		}
		if r.Method != w.method || r.Path != server.ProjectHuddleMailPath || r.Permission != w.perm {
			t.Errorf("route %s = %+v, want %s %s %v", w.id, r, w.method, server.ProjectHuddleMailPath, w.perm)
		}
	}
}

// TestProjectHuddleMailIsInTheSpec: the OpenAPI command's deps carry the
// opt-in API, so the routes reach ui/openapi.json.
func TestProjectHuddleMailIsInTheSpec(t *testing.T) {
	if specDeps(app.Deps{}).projectHuddleMail == nil {
		t.Fatal("the OpenAPI deps carry no Huddle Mail opt-in API")
	}
}
