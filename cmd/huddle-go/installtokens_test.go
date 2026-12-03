package main

import (
	"net/http"
	"testing"

	"github.com/andrewmyhre/huddle/server"
)

// TestInstallTokenRoutesNeedInstallTokens: the install token management routes
// (IMM-2840) are registered at their paths with the InstallTokens permission,
// checked globally (not in a project or an organization), which only the
// Admin holds. Their behaviour, the denials included, is tested in
// server/installtokens_test.go with these same permissions.
func TestInstallTokenRoutesNeedInstallTokens(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, installTokens: server.NewInstallTokenAPI(nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]server.RouteInfo{}
	for _, r := range router.Routes() {
		got[r.OperationID] = r
	}
	for _, w := range []struct {
		method, path, id string
		verb             server.Verb
	}{
		{http.MethodGet, server.AdminTokensPath, "list-install-tokens", server.Read},
		{http.MethodPost, server.AdminTokensPath, "create-install-token", server.Create},
		{http.MethodDelete, server.AdminTokenPath, "revoke-install-token", server.Delete},
		{http.MethodPost, server.AdminTokenRotatePath, "rotate-install-token", server.Create},
	} {
		r, ok := got[w.id]
		if !ok {
			t.Errorf("route %s is not registered", w.id)
			continue
		}
		want := server.Permission{Resource: server.InstallTokens, Verb: w.verb}
		if r.Method != w.method || r.Path != w.path || r.Permission != want {
			t.Errorf("route %s = %+v, want %s %s needing InstallTokens: %s globally", w.id, r, w.method, w.path, w.verb)
		}
	}
}

// With no install token API wired the routes are left out, as the other
// optional route groups are.
func TestInstallTokenRoutesAreOptional(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{}})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range router.Routes() {
		if r.Path == server.AdminTokensPath || r.Path == server.AdminTokenPath {
			t.Errorf("route %s is registered without an install token API", r.OperationID)
		}
	}
}
