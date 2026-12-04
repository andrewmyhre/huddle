package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/server"
)

// installIntegrationRoutes pins the permission matrix of the install tier of
// integration config (IMM-3040): Read for the two reads, Patch for every
// change including the whole GitHub App manifest flow. Global, never
// organization scoped.
var installIntegrationRoutes = []struct {
	method, path, id string
	perm             server.Permission
}{
	{http.MethodGet, server.AdminIntegrationsPath, "list-install-integrations", server.Permission{Resource: server.InstallIntegrations, Verb: server.Read}},
	{http.MethodGet, server.AdminIntegrationPath, "get-install-integration", server.Permission{Resource: server.InstallIntegrations, Verb: server.Read}},
	{http.MethodPut, server.AdminIntegrationPath, "set-install-integration", server.Permission{Resource: server.InstallIntegrations, Verb: server.Patch}},
	{http.MethodDelete, server.AdminIntegrationPath, "delete-install-integration", server.Permission{Resource: server.InstallIntegrations, Verb: server.Patch}},
	{http.MethodPost, server.GitHubManifestPath, "start-github-app-manifest", server.Permission{Resource: server.InstallIntegrations, Verb: server.Patch}},
	{http.MethodGet, server.GitHubManifestCallbackPath, "github-app-manifest-callback", server.Permission{Resource: server.InstallIntegrations, Verb: server.Patch}},
}

func TestInstallIntegrationRoutesDeclareTheirPermissions(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, installIntegrations: server.NewInstallIntegrationsAPI(nil, nil, nil, nil, "", nil)})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]server.RouteInfo{}
	for _, r := range router.Routes() {
		got[r.OperationID] = r
	}
	for _, w := range installIntegrationRoutes {
		r, ok := got[w.id]
		if !ok || r.Method != w.method || r.Path != w.path || r.Permission != w.perm {
			t.Errorf("route %s = %+v (registered %v), want %s %s %s", w.id, r, ok, w.method, w.path, w.perm)
		}
		if server.IsOrganizationScoped(r.Permission) {
			t.Errorf("route %s is organization scoped: an organization role could reach it", w.id)
		}
	}
}

// A caller holding only Read is refused on every Patch route, a caller
// holding only Patch is refused on every Read route, one holding neither (an
// organization Owner has no InstallIntegrations) is refused on all, and an
// anonymous browser gets 401. The handler is nil: it is never reached.
func TestInstallIntegrationRoutesRefuseTheWrongVerb(t *testing.T) {
	sessions := sessionsOf{sessionID(1): "reader", sessionID(2): "patcher", sessionID(3): "org-owner"}
	authz := grantsOnly{
		"reader":    {"InstallIntegrations: Read": true},
		"patcher":   {"InstallIntegrations: Patch": true},
		"org-owner": {"OrganizationIntegrations: Read": true, "OrganizationIntegrations: Patch": true, "OrganizationIntegrations: Create": true, "OrganizationIntegrations: Delete": true},
	}
	router, err := newRouter(deps{sessions: sessions, authorizer: authz, installIntegrations: server.NewInstallIntegrationsAPI(nil, nil, nil, nil, "", nil)})
	if err != nil {
		t.Fatal(err)
	}
	h, err := router.Build(nil)
	if err != nil {
		t.Fatal(err)
	}
	refused := 0
	for _, r := range installIntegrationRoutes {
		path := strings.NewReplacer("{kind}", "github").Replace(r.path)
		for i, holds := range map[int]string{1: "InstallIntegrations: Read", 2: "InstallIntegrations: Patch", 3: ""} {
			if holds == r.perm.String() {
				continue
			}
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(r.method, path, strings.NewReader(`{}`))
			req.Header.Set("Content-Type", "application/json")
			req.AddCookie(&http.Cookie{Name: server.SessionCookie, Value: sessionID(i)})
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Errorf("caller %d (%q): %s %s = %d, want 403", i, holds, r.method, path, rec.Code)
			}
			refused++
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(r.method, path, strings.NewReader(`{}`)))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("anonymous %s %s = %d, want 401", r.method, path, rec.Code)
		}
	}
	if refused < 12 {
		t.Fatalf("only %d refusals checked: the control is broken", refused)
	}
}
