package main

import (
	"net/http"
	"testing"

	"github.com/andrewmyhre/huddle/server"
)

// TestTieredMCPServerRoutesPermissions (IMM-2742): the organization and
// install MCP server routes are registered at their paths with their own
// tier's resource and verb: organization-scoped under /orgs/{orgID}, global
// under /admin. Connecting is Patch and disconnecting Delete, as for a
// project's server. The behaviour is tested in
// server/tieredmcpservers_test.go with these same permissions.
func TestTieredMCPServerRoutesPermissions(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{},
		tieredMCP: server.NewTieredMCPServerAPI(nil, nil), projectMCPOAuth: mustMCPOAuth()})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]server.RouteInfo{}
	for _, r := range router.Routes() {
		got[r.OperationID] = r
	}
	org := func(v server.Verb) server.Permission {
		return server.InOrganization(server.Permission{Resource: server.OrganizationMCPServers, Verb: v})
	}
	inst := func(v server.Verb) server.Permission {
		return server.Permission{Resource: server.InstallMCPServers, Verb: v}
	}
	const o, a = "/api/v1/orgs/{orgID}/mcp-servers", "/api/v1/admin/mcp-servers"
	for _, w := range []struct {
		method, path, id string
		perm             server.Permission
	}{
		{http.MethodGet, o, "list-organization-mcp-servers", org(server.Read)},
		{http.MethodPost, o, "create-organization-mcp-server", org(server.Create)},
		{http.MethodGet, o + "/{serverID}", "get-organization-mcp-server", org(server.Read)},
		{http.MethodPatch, o + "/{serverID}", "patch-organization-mcp-server", org(server.Patch)},
		{http.MethodDelete, o + "/{serverID}", "delete-organization-mcp-server", org(server.Delete)},
		{http.MethodPost, o + "/{serverID}/connect", "connect-organization-mcp-server", org(server.Patch)},
		{http.MethodPost, o + "/{serverID}/disconnect", "disconnect-organization-mcp-server", org(server.Delete)},
		{http.MethodPatch, o + "/{serverID}/oauth-client", "set-organization-mcp-server-oauth-client", org(server.Patch)},
		{http.MethodPost, o + "/{serverID}/oauth/complete", "complete-organization-mcp-server-oauth", org(server.Patch)},
		{http.MethodGet, a, "list-install-mcp-servers", inst(server.Read)},
		{http.MethodPost, a, "create-install-mcp-server", inst(server.Create)},
		{http.MethodGet, a + "/{serverID}", "get-install-mcp-server", inst(server.Read)},
		{http.MethodPatch, a + "/{serverID}", "patch-install-mcp-server", inst(server.Patch)},
		{http.MethodDelete, a + "/{serverID}", "delete-install-mcp-server", inst(server.Delete)},
		{http.MethodPost, a + "/{serverID}/connect", "connect-install-mcp-server", inst(server.Patch)},
		{http.MethodPost, a + "/{serverID}/disconnect", "disconnect-install-mcp-server", inst(server.Delete)},
		{http.MethodPatch, a + "/{serverID}/oauth-client", "set-install-mcp-server-oauth-client", inst(server.Patch)},
		{http.MethodPost, a + "/{serverID}/oauth/complete", "complete-install-mcp-server-oauth", inst(server.Patch)},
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
