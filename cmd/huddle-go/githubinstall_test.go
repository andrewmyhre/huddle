package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/server"
)

// TestGitHubInstallRoutes: the install flow (IMM-2981) is registered at its
// literal paths. Starting needs OrganizationIntegrations: Patch in the
// organization; the App's Setup URL needs only a session (the handler checks
// the one-time state and the permission itself), so it is Authenticated and
// never Public: an anonymous browser cannot bind an installation.
func TestGitHubInstallRoutes(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, githubInstall: server.NewGitHubInstallAPI(nil, nil, nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]server.RouteInfo{}
	for _, r := range router.Routes() {
		got[r.OperationID] = r
	}
	start, ok := got["start-github-install"]
	if !ok || start.Method != http.MethodPost || start.Path != "/api/v1/orgs/{orgID}/integrations/github/install" ||
		start.Permission != server.InOrganization(server.Permission{Resource: server.OrganizationIntegrations, Verb: server.Patch}) {
		t.Errorf("start-github-install = %+v (registered %v)", start, ok)
	}
	setup, ok := got["github-install-setup"]
	if !ok || setup.Method != http.MethodGet || setup.Path != "/api/v1/integrations/github/setup" || setup.Permission != server.Authenticated {
		t.Errorf("github-install-setup = %+v (registered %v)", setup, ok)
	}
}

// An anonymous browser at the Setup URL is refused before any handler runs.
func TestGitHubSetupURLRefusesAnonymous(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, githubInstall: server.NewGitHubInstallAPI(nil, nil, nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	h, err := router.Build(zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/integrations/github/setup?installation_id=1&setup_action=install&state=x"},
		{http.MethodPost, "/api/v1/orgs/default/integrations/github/install"},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(c.method, c.path, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s anonymous = %d, want 401", c.method, c.path, rec.Code)
		}
	}
}
