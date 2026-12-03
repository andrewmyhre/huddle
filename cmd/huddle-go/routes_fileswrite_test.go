package main

import (
	"net/http"
	"testing"

	"github.com/andrewmyhre/huddle/server"
)

// TestFilesWriteRoutePermissions (IMM-2427): each write route is registered at
// its path with the ProjectFiles verb it needs, in the project's domain.
// Create makes something new, Patch changes something that exists, Delete
// removes. The behaviour behind each is in server/fileswrite_test.go.
func TestFilesWriteRoutePermissions(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, filesWrite: server.NewFilesWriteAPI(nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]server.RouteInfo{}
	for _, r := range router.Routes() {
		got[r.OperationID] = r
	}
	perm := func(v server.Verb) server.Permission {
		return server.InProject(server.Permission{Resource: server.ProjectFiles, Verb: v})
	}
	for _, w := range []struct {
		id, method, path string
		verb             server.Verb
	}{
		{"upload-project-file", http.MethodPost, server.FilesUploadPath, server.Create},
		{"replace-project-file", http.MethodPut, server.FilesUploadPath, server.Patch},
		{"make-project-directory", http.MethodPost, server.FilesMkdirPath, server.Create},
		{"move-project-file", http.MethodPost, server.FilesMovePath, server.Patch},
		{"delete-project-file", http.MethodDelete, server.FilesEntryPath, server.Delete},
	} {
		r, ok := got[w.id]
		if !ok {
			t.Errorf("route %s is not registered", w.id)
			continue
		}
		if r.Method != w.method || r.Path != w.path || r.Permission != perm(w.verb) {
			t.Errorf("route %s = %+v, want %s %s ProjectFiles: %s in the project", w.id, r, w.method, w.path, w.verb)
		}
	}
}
