package main

import (
	"net/http"
	"testing"

	"github.com/andrewmyhre/huddle/server"
)

// TestMCPOAuthRoutePermissions: the OAuth routes (IMM-2674) are registered at
// their paths with the permissions the issue gives: connect and the manual
// client need ProjectMCPServers: Patch, disconnect Delete, all in the
// project, and the callback needs only a session (the record the sign-in
// started with names the user who may finish it). The behaviour is
// server/mcpoauth_test.go's.
func TestMCPOAuthRoutePermissions(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, projectMCPOAuth: mustMCPOAuth()})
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
		method, path, id string
		perm             server.Permission
	}{
		{http.MethodPost, server.ProjectMCPServerConnectPath, "connect-project-mcp-server", in(server.Patch)},
		{http.MethodPost, server.ProjectMCPServerDisconnectPath, "disconnect-project-mcp-server", in(server.Delete)},
		{http.MethodPatch, server.ProjectMCPServerOAuthClientPath, "set-project-mcp-server-oauth-client", in(server.Patch)},
		{http.MethodPost, server.ProjectMCPServerOAuthCompletePath, "complete-project-mcp-server-oauth", in(server.Patch)},
		{http.MethodGet, server.MCPOAuthCallbackPath, "mcp-oauth-callback", server.Authenticated},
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
	if server.MCPOAuthCallbackPath != "/api/v1/mcp/oauth/callback" {
		t.Errorf("MCPOAuthCallbackPath = %s", server.MCPOAuthCallbackPath)
	}
}

// TestWireMCPOAuth: the OAuth API is the proxy store's token source and the
// registry's revoker. Without this wiring every oauth call is ErrNeedsAuth
// and a deleted server's tokens stay valid, with nothing else failing.
func TestWireMCPOAuth(t *testing.T) {
	d := &deps{mcpStore: server.NewMCPStore(nil, nil, nil), projectMCP: server.NewProjectMCPServerAPI(nil, nil), tieredMCP: server.NewTieredMCPServerAPI(nil, nil)}
	if d.mcpStore.HasOAuth() || d.projectMCP.HasOAuthRevoker() || d.tieredMCP.HasOAuthRevoker() {
		t.Fatal("wired before wireMCPOAuth ran")
	}
	if err := wireMCPOAuth(d, nil, nil, nil, nil, "https://huddle.test/api/v1/mcp/oauth/callback", nil); err != nil {
		t.Fatal(err)
	}
	if d.projectMCPOAuth == nil {
		t.Error("the OAuth API was not kept for its routes")
	}
	if !d.mcpStore.HasOAuth() {
		t.Error("the store has no token source")
	}
	if !d.projectMCP.HasOAuthRevoker() {
		t.Error("the registry has no revoker")
	}
	// A deleted organization or install server's tokens are revoked too
	// (IMM-2742), or they stay valid at the provider.
	if !d.tieredMCP.HasOAuthRevoker() {
		t.Error("the organization and install registry has no revoker")
	}
}
