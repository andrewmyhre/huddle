package main

import (
	"net/http"
	"testing"

	"github.com/andrewmyhre/huddle/server"
)

// TestProjectSecretRoutesPermissions: the project secret routes (IMM-2461)
// are registered at their paths with ADR 0002 D6's permissions: names and
// the audit list for Projects: Read, set for Secrets: Create (the handler
// adds Secrets: Patch for a replace) and delete for Secrets: Delete, all in
// the project. Neither token role holds any of them. The behaviour is
// tested in server/projectsecrets_test.go with these same permissions.
func TestProjectSecretRoutesPermissions(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, projectSecrets: server.NewProjectSecretAPI(nil, nil, nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]server.RouteInfo{}
	for _, r := range router.Routes() {
		got[r.OperationID] = r
	}
	read := server.InProject(server.Permission{Resource: server.Projects, Verb: server.Read})
	for _, w := range []struct {
		method, path, id string
		perm             server.Permission
	}{
		{http.MethodGet, server.ProjectSecretsPath, "list-project-secrets", read},
		{http.MethodPut, server.ProjectSecretPath, "set-project-secret", server.InProject(server.Permission{Resource: server.Secrets, Verb: server.Create})},
		{http.MethodDelete, server.ProjectSecretPath, "delete-project-secret", server.InProject(server.Permission{Resource: server.Secrets, Verb: server.Delete})},
		{http.MethodGet, server.ProjectAuditEventsPath, "list-project-audit-events", read},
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

// TestEgressDiscoveryRoutePermission: the egress discovery route (IMM-2462)
// is registered at its path with ADR 0002 D6's permission, ProjectEgress:
// Create in the project, which only an Organization Admin and an Owner hold
// (roles/testdata/before.json pins who holds it).
func TestEgressDiscoveryRoutePermission(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, egressDiscovery: server.NewEgressDiscoveryAPI(nil, nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range router.Routes() {
		if r.OperationID != "list-discovered-egress" {
			continue
		}
		want := server.InProject(server.Permission{Resource: server.ProjectEgress, Verb: server.Create})
		if r.Method != http.MethodGet || r.Path != server.ProjectEgressDiscoveredPath || r.Permission != want ||
			server.ProjectEgressDiscoveredPath != "/api/v1/projects/{projectID}/egress/discovered" {
			t.Errorf("route = %+v, want GET %s %v", r, server.ProjectEgressDiscoveredPath, want)
		}
		return
	}
	t.Error("list-discovered-egress is not registered")
}

// TestProjectEgressRoutesPermissions: the allow-list routes (IMM-2464) are
// registered at their paths with ADR 0002 D6's permissions: list for
// ProjectEgress: Read (every member), add and remove for ProjectEgress:
// Create and Delete (an Organization Admin or Owner), all in the project.
// The behaviour is tested in server/projectegress_test.go with these same
// permissions.
func TestProjectEgressRoutesPermissions(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, projectEgress: server.NewProjectEgressAPI(nil, nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]server.RouteInfo{}
	for _, r := range router.Routes() {
		got[r.OperationID] = r
	}
	in := func(v server.Verb) server.Permission {
		return server.InProject(server.Permission{Resource: server.ProjectEgress, Verb: v})
	}
	for _, w := range []struct {
		method, path, id string
		perm             server.Permission
	}{
		{http.MethodGet, "/api/v1/projects/{projectID}/egress", "list-project-egress", in(server.Read)},
		{http.MethodPost, "/api/v1/projects/{projectID}/egress", "add-project-egress", in(server.Create)},
		{http.MethodDelete, "/api/v1/projects/{projectID}/egress/{entryID}", "delete-project-egress", in(server.Delete)},
		// The internet egress toggle (IMM-2486).
		{http.MethodGet, "/api/v1/projects/{projectID}/egress/internet", "get-project-internet-egress", in(server.Read)},
		{http.MethodPost, "/api/v1/projects/{projectID}/egress/internet", "enable-project-internet-egress", in(server.Create)},
		{http.MethodDelete, "/api/v1/projects/{projectID}/egress/internet", "disable-project-internet-egress", in(server.Delete)},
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

// TestProjectInstructionsRoutesPermissions: a project's agent instructions
// routes (IMM-2566) are registered at their path with Projects: Read to read
// and Projects: Patch to replace, in the project: the permission of every
// other project setting. The behaviour is tested in
// server/projectinstructions_test.go with these same permissions.
func TestProjectInstructionsRoutesPermissions(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, projectInstructions: server.NewProjectInstructionAPI(nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]server.RouteInfo{}
	for _, r := range router.Routes() {
		got[r.OperationID] = r
	}
	for _, w := range []struct {
		method, id string
		perm       server.Permission
	}{
		{http.MethodGet, "get-project-instructions", server.Permission{Resource: server.Projects, Verb: server.Read}},
		{http.MethodPut, "set-project-instructions", server.Permission{Resource: server.Projects, Verb: server.Patch}},
	} {
		r, ok := got[w.id]
		if !ok {
			t.Errorf("route %s is not registered", w.id)
			continue
		}
		if r.Method != w.method || r.Path != server.ProjectInstructionsPath || r.Permission != server.InProject(w.perm) ||
			server.ProjectInstructionsPath != "/api/v1/projects/{projectID}/instructions" {
			t.Errorf("route %s = %+v, want %s %s %v", w.id, r, w.method, server.ProjectInstructionsPath, w.perm)
		}
	}
}

// TestOrganizationInstructionsRoutesPermissions: an organization's agent
// instructions routes (IMM-2567) are registered at their path with
// Organizations: Read to read and Organizations: Patch to replace, in the
// organization: an Organization Admin or Owner. The behaviour is tested in
// server/organizationinstructions_test.go with these same permissions.
func TestOrganizationInstructionsRoutesPermissions(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, organizationInstructions: server.NewOrganizationInstructionAPI(nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]server.RouteInfo{}
	for _, r := range router.Routes() {
		got[r.OperationID] = r
	}
	for _, w := range []struct {
		method, id string
		perm       server.Permission
	}{
		{http.MethodGet, "get-organization-instructions", server.Permission{Resource: server.Organizations, Verb: server.Read}},
		{http.MethodPut, "set-organization-instructions", server.Permission{Resource: server.Organizations, Verb: server.Patch}},
	} {
		r, ok := got[w.id]
		if !ok {
			t.Errorf("route %s is not registered", w.id)
			continue
		}
		if r.Method != w.method || r.Path != server.OrganizationInstructionsPath || r.Permission != server.InOrganization(w.perm) ||
			server.OrganizationInstructionsPath != "/api/v1/orgs/{orgID}/instructions" {
			t.Errorf("route %s = %+v, want %s %s %v", w.id, r, w.method, server.OrganizationInstructionsPath, w.perm)
		}
	}
}

// TestOrganizationEmailRoutesPermissions: an organization's email backend
// routes (IMM-2753) are registered at their paths with OrganizationIntegrations:
// Read to read and OrganizationIntegrations: Patch to replace and to send the test,
// in the organization. The behaviour is tested in
// server/organizationemail_test.go with these same permissions.
func TestOrganizationEmailRoutesPermissions(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, organizationEmail: server.NewOrganizationEmailAPI(nil, nil, nil)})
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
		{http.MethodGet, "get-organization-email", "/api/v1/orgs/{orgID}/email", server.Permission{Resource: server.OrganizationIntegrations, Verb: server.Read}},
		{http.MethodPut, "set-organization-email", "/api/v1/orgs/{orgID}/email", server.Permission{Resource: server.OrganizationIntegrations, Verb: server.Patch}},
		{http.MethodPost, "test-organization-email", "/api/v1/orgs/{orgID}/email/test", server.Permission{Resource: server.OrganizationIntegrations, Verb: server.Patch}},
	} {
		r, ok := got[w.id]
		if !ok {
			t.Errorf("route %s is not registered", w.id)
			continue
		}
		if r.Method != w.method || r.Path != w.path || r.Permission != server.InOrganization(w.perm) {
			t.Errorf("route %s = %+v, want %s %s %v", w.id, r, w.method, w.path, w.perm)
		}
	}
}

// TestOrganizationIntegrationRoutesPermissions: an organization's integration
// routes (IMM-2995) are registered at their paths with
// OrganizationIntegrations: Read to list and read, Patch to install or
// replace and Delete to remove, in the organization. The behaviour is tested
// in server/organizationintegrations_test.go with these same permissions.
func TestOrganizationIntegrationRoutesPermissions(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, organizationIntegrations: server.NewOrganizationIntegrationsAPI(nil, nil, nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]server.RouteInfo{}
	for _, r := range router.Routes() {
		got[r.OperationID] = r
	}
	p := func(v server.Verb) server.Permission {
		return server.Permission{Resource: server.OrganizationIntegrations, Verb: v}
	}
	for _, w := range []struct {
		method, id, path string
		perm             server.Permission
	}{
		{http.MethodGet, "list-organization-integrations", "/api/v1/orgs/{orgID}/integrations", p(server.Read)},
		{http.MethodGet, "list-organization-integration-kinds", "/api/v1/orgs/{orgID}/integrations/kinds", p(server.Read)},
		{http.MethodGet, "get-organization-integration", "/api/v1/orgs/{orgID}/integrations/{kind}", p(server.Read)},
		{http.MethodPut, "set-organization-integration", "/api/v1/orgs/{orgID}/integrations/{kind}", p(server.Patch)},
		{http.MethodDelete, "delete-organization-integration", "/api/v1/orgs/{orgID}/integrations/{kind}", p(server.Delete)},
	} {
		r, ok := got[w.id]
		if !ok {
			t.Errorf("route %s is not registered", w.id)
			continue
		}
		if r.Method != w.method || r.Path != w.path || r.Permission != server.InOrganization(w.perm) {
			t.Errorf("route %s = %+v, want %s %s %v", w.id, r, w.method, w.path, w.perm)
		}
	}
}

// TestProjectIntegrationRoutesPermissions: a project's integration link routes
// (IMM-2999) are registered at their paths with ProjectIntegrations: Read to
// list (every member), and Create to list what a kind offers and to link, and
// Delete to unlink (a Project Manager), in the project. There is no Patch. The
// behaviour is tested in server/projectintegrations_test.go.
func TestProjectIntegrationRoutesPermissions(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, projectIntegrations: server.NewProjectIntegrationsAPI(nil, nil, nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]server.RouteInfo{}
	for _, r := range router.Routes() {
		got[r.OperationID] = r
	}
	p := func(v server.Verb) server.Permission {
		return server.Permission{Resource: server.ProjectIntegrations, Verb: v}
	}
	for _, w := range []struct {
		method, id, path string
		perm             server.Permission
	}{
		{http.MethodGet, "list-project-integrations", "/api/v1/projects/{projectID}/integrations", p(server.Read)},
		{http.MethodGet, "list-project-integration-candidates", "/api/v1/projects/{projectID}/integrations/candidates/{kind}", p(server.Create)},
		{http.MethodGet, "list-project-volume-classes", "/api/v1/projects/{projectID}/integrations/volumes/classes", p(server.Read)},
		{http.MethodPost, "create-project-integration-link", "/api/v1/projects/{projectID}/integrations", p(server.Create)},
		{http.MethodDelete, "delete-project-integration-link", "/api/v1/projects/{projectID}/integrations/links/{linkID}", p(server.Delete)},
		{http.MethodGet, "get-project-integration-config", "/api/v1/projects/{projectID}/integrations/config/{kind}", p(server.Read)},
		{http.MethodPut, "set-project-integration-config", "/api/v1/projects/{projectID}/integrations/config/{kind}", p(server.Create)},
		{http.MethodDelete, "delete-project-integration-config", "/api/v1/projects/{projectID}/integrations/config/{kind}", p(server.Delete)},
	} {
		r, ok := got[w.id]
		if !ok {
			t.Errorf("route %s is not registered", w.id)
			continue
		}
		if r.Method != w.method || r.Path != w.path || r.Permission != server.InProject(w.perm) {
			t.Errorf("route %s = %+v, want %s %s %v", w.id, r, w.method, w.path, w.perm)
		}
	}
}

// TestProjectMCPServerRoutesPermissions: the MCP server routes (IMM-2673)
// are registered at their paths with the registry's permissions: list and
// get for ProjectMCPServers: Read (every member), create, patch and delete
// for Create, Patch and Delete (a Project Manager), all in the project. The
// behaviour, per role, is tested in server/projectmcpservers_test.go.
func TestProjectMCPServerRoutesPermissions(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, projectMCP: server.NewProjectMCPServerAPI(nil, nil), projectBuiltinTools: server.NewProjectBuiltinMCPToolsAPI(nil, nil)})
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
		{http.MethodGet, server.ProjectMCPServersPath, "list-project-mcp-servers", in(server.Read)},
		{http.MethodPost, server.ProjectMCPServersPath, "create-project-mcp-server", in(server.Create)},
		{http.MethodGet, server.ProjectMCPServerPath, "get-project-mcp-server", in(server.Read)},
		{http.MethodPatch, server.ProjectMCPServerPath, "patch-project-mcp-server", in(server.Patch)},
		{http.MethodDelete, server.ProjectMCPServerPath, "delete-project-mcp-server", in(server.Delete)},
		// Switching an inherited server off is a Patch, like enabling a project's own (IMM-2745).
		{http.MethodPut, server.ProjectMCPOverridePath, "put-project-mcp-server-override", in(server.Patch)},
		{http.MethodDelete, server.ProjectMCPOverridePath, "delete-project-mcp-server-override", in(server.Patch)},
		// Choosing a server's tools reads with Read and writes with Patch (IMM-2870).
		{http.MethodGet, server.ProjectMCPToolsPath, "get-project-mcp-server-tools", in(server.Read)},
		{http.MethodPut, server.ProjectMCPToolsPath, "put-project-mcp-server-tools", in(server.Patch)},
		// A built-in server's tools take the same permissions (IMM-3001).
		{http.MethodGet, server.ProjectBuiltinMCPToolsPath, "get-project-builtin-mcp-server-tools", in(server.Read)},
		{http.MethodPut, server.ProjectBuiltinMCPToolsPath, "put-project-builtin-mcp-server-tools", in(server.Patch)},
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
	if server.ProjectMCPServersPath != "/api/v1/projects/{projectID}/mcp-servers" {
		t.Errorf("ProjectMCPServersPath = %s", server.ProjectMCPServersPath)
	}
}

// TestPersonalMCPSwitchRoutesPermissions: the allow_personal_mcp switches
// (IMM-2749) are registered at their paths, reading with Read and replacing
// with Patch, in the organization and in the project. The behaviour is tested
// in server/personalmcpswitches_test.go. Kills: a setter registered with the
// read permission (assertion on the permission).
func TestPersonalMCPSwitchRoutesPermissions(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, personalMCPSwitches: server.NewPersonalMCPSwitchAPI(nil, nil)})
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
		{http.MethodGet, "get-organization-personal-mcp", "/api/v1/orgs/{orgID}/personal-mcp", server.InOrganization(server.Permission{Resource: server.Organizations, Verb: server.Read})},
		{http.MethodPut, "set-organization-personal-mcp", "/api/v1/orgs/{orgID}/personal-mcp", server.InOrganization(server.Permission{Resource: server.Organizations, Verb: server.Patch})},
		{http.MethodGet, "get-project-personal-mcp", "/api/v1/projects/{projectID}/personal-mcp", server.InProject(server.Permission{Resource: server.Projects, Verb: server.Read})},
		{http.MethodPut, "set-project-personal-mcp", "/api/v1/projects/{projectID}/personal-mcp", server.InProject(server.Permission{Resource: server.Projects, Verb: server.Patch})},
	} {
		r, ok := got[w.id]
		if !ok {
			t.Errorf("route %s is not registered", w.id)
			continue
		}
		if r.Method != w.method || r.Path != w.path || r.Permission != w.perm ||
			server.OrganizationPersonalMCPPath != "/api/v1/orgs/{orgID}/personal-mcp" || server.ProjectPersonalMCPPath != "/api/v1/projects/{projectID}/personal-mcp" {
			t.Errorf("route %s = %+v, want %s %s %v", w.id, r, w.method, w.path, w.perm)
		}
	}
}
