package main

import (
	"net/http"
	"testing"

	"github.com/andrewmyhre/huddle/server"
)

// TestHarnessImageRoutesPermissions: the image routes (IMM-2482) are
// registered at their paths with the owner's permissions: the catalog
// under HarnessImages, globally (the Admin's), and a project's images under
// ProjectImages in the project: Read for every member, Create (allow, and
// the picker's catalog), Patch (the default) and Delete for a Project
// Manager and above. The behaviour is tested in
// server/harnessimages_test.go and server/harnessimages_roles_test.go with
// these same permissions.
func TestHarnessImageRoutesPermissions(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, images: server.NewHarnessImageAPI(nil, "", "", "", nil)})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]server.RouteInfo{}
	for _, r := range router.Routes() {
		got[r.OperationID] = r
	}
	global := func(v server.Verb) server.Permission {
		return server.Permission{Resource: server.HarnessImages, Verb: v}
	}
	in := func(v server.Verb) server.Permission {
		return server.InProject(server.Permission{Resource: server.ProjectImages, Verb: v})
	}
	for _, w := range []struct {
		method, path, id string
		perm             server.Permission
	}{
		{http.MethodGet, "/api/v1/admin/images", "list-harness-images", global(server.Read)},
		{http.MethodPost, "/api/v1/admin/images", "create-harness-image", global(server.Create)},
		{http.MethodPatch, "/api/v1/admin/images/{imageID}", "patch-harness-image", global(server.Patch)},
		{http.MethodDelete, "/api/v1/admin/images/{imageID}", "delete-harness-image", global(server.Delete)},
		{http.MethodGet, "/api/v1/admin/images/audit-events", "list-harness-image-audit-events", global(server.Read)},
		{http.MethodGet, "/api/v1/projects/{projectID}/images", "list-project-images", in(server.Read)},
		{http.MethodGet, "/api/v1/projects/{projectID}/images/catalog", "list-project-image-catalog", in(server.Create)},
		{http.MethodPost, "/api/v1/projects/{projectID}/images", "allow-project-image", in(server.Create)},
		{http.MethodDelete, "/api/v1/projects/{projectID}/images/{imageID}", "remove-project-image", in(server.Delete)},
		{http.MethodPut, "/api/v1/projects/{projectID}/images/default", "set-project-default-image", in(server.Patch)},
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
