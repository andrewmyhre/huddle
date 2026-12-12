package db

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

// updateUIRoles rewrites the UI's role fixture from the role table:
// go test ./db -run TestUIRoleFixture -update-ui-roles
var updateUIRoles = flag.Bool("update-ui-roles", false, "rewrite ui/src/lib/api/role-permissions.json")

// uiRolePermissions are the permissions whose roles the UI mirrors to
// decide what to show (ui/src/lib/api/index.ts): reading the Activity
// listing (IMM-2154), stopping a conversation (IMM-2155), writing projects
// (PROJECT_WRITE_ROLES), reading providers (PROVIDER_READ_ROLES), writing them
// (PROVIDER_WRITE_ROLES; Create, Patch and Delete go together),
// administering an organization (ORGANIZATION_ADMIN_ROLES; the Patch of
// Organizations is the one only Organization Admin and what inherits it
// hold). IMM-2240 added those three, so the new roles are checked, and IMM-2253
// added ActivityCounts: Read (the Admin's counts section, ACTIVITY_COUNTS_ROLES).
// IMM-2024 added Requests: Read (the request queue's menu entry, REQUESTS_READ_ROLES).
// IMM-2449 added AgentConversations: Delete (Delete and Delete queued,
// CONVERSATION_DELETE_ROLES). IMM-2484 added ProjectImages: Create (the
// project Images tab's controls, PROJECT_IMAGE_WRITE_ROLES). IMM-2753 added
// OrganizationEmail: Read and Patch (the organization Email tab shares
// ORGANIZATION_ADMIN_ROLES with Organizations: Patch; IMM-3005 folded them into
// OrganizationIntegrations: Read and Patch, held by the same roles). IMM-2745 added
// OrganizationMCPServers: Read and Patch (the organization MCP servers tab,
// ORGANIZATION_MCP_ROLES). IMM-2880 added ProjectSkills: Create and
// OrganizationSkills: Read and Patch (the Skills tabs, PROJECT_SKILLS_WRITE_ROLES
// and ORGANIZATION_SKILLS_ROLES). IMM-2908 added OrganizationPermissionRules: Read, Create
// and Delete (the organization Permissions tab, ORGANIZATION_PERMISSION_RULES_ROLES).
// IMM-2894 added ProjectProfiles: Create and OrganizationProfiles: Read and Patch (the
// Profiles tabs, PROJECT_PROFILES_WRITE_ROLES and ORGANIZATION_PROFILES_ROLES).
// IMM-2760 added ProjectFiles: Read (the project page's Files tab, PROJECT_FILES_READ_ROLES).
// IMM-2028 added Workflows: Read and Patch (the organization Workflows tab,
// ORGANIZATION_WORKFLOWS_READ_ROLES and ORGANIZATION_WORKFLOWS_WRITE_ROLES; the
// roles with the project-scoped reads are listed too, and the UI only counts
// the ones bound in the organization's own domain). IMM-2999 added
// OrganizationIntegrations: Read and Patch (the organization Integrations tab,
// ORGANIZATION_INTEGRATIONS_ROLES) and ProjectIntegrations: Read and Create (the
// project Integrations tab and its controls, PROJECT_INTEGRATIONS_READ_ROLES and
// PROJECT_INTEGRATIONS_WRITE_ROLES). IMM-3236 added PermissionRules: Read and Create
// (a workflow run's permission mode choice, PROJECT_PERMISSION_RULES_READ_ROLES and
// PROJECT_PERMISSION_RULES_CREATE_ROLES).
var uiRolePermissions = []string{
	"ActivityCounts: Read", "AgentConversations: Read", "AgentMessages: Create", "Requests: Read",
	"Projects: Create", "Providers: Read", "Providers: Create", "Organizations: Patch",
	"HarnessLab: Run", "AgentConversations: Delete", "ProjectImages: Create", "ProjectMCPServers: Create",
	"OrganizationMCPServers: Read", "OrganizationMCPServers: Patch",
	"ProjectSkills: Create", "OrganizationSkills: Read", "OrganizationSkills: Patch",
	"ProjectProfiles: Create", "OrganizationProfiles: Read", "OrganizationProfiles: Patch",
	"OrganizationPermissionRules: Read", "OrganizationPermissionRules: Create", "OrganizationPermissionRules: Delete",
	"ProjectFiles: Read",
	"Workflows: Read", "Workflows: Patch", "Workflows: Run", "WorkflowRuns: Read",
	"OrganizationIntegrations: Read", "OrganizationIntegrations: Patch",
	"ProjectIntegrations: Read", "ProjectIntegrations: Create",
	"PermissionRules: Read", "PermissionRules: Create",
}

// uiScopeKey is the fixture key listing the user roles of organization
// scope, which the UI's ORGANIZATION_ROLES (and its project counterpart)
// must be a subset of: the roles the bindings form may offer in an
// organization.
const uiScopeKey = "scope: organization"

// TestUIRoleFixture pins ui/src/lib/api/role-permissions.json to the role
// table: for each permission the UI mirrors, the user roles (token roles
// are never in /me) whose flattened permissions include it. The UI's own
// test (index.test.ts) checks its role lists against the same file, so a
// change to the role graph fails one side or the other until both agree.
func TestUIRoleFixture(t *testing.T) {
	t.Parallel()
	perms := RolePermissions()
	want := map[string][]string{}
	for _, p := range uiRolePermissions {
		names := []string{}
		for _, r := range roles {
			if r.token {
				continue
			}
			for _, have := range perms[r.name] {
				if have == p {
					names = append(names, r.name)
					break
				}
			}
		}
		sort.Strings(names)
		want[p] = names
	}
	orgRoles := []string{}
	for _, r := range roles {
		if !r.token && r.scope == organizationScope {
			orgRoles = append(orgRoles, r.name)
		}
	}
	sort.Strings(orgRoles)
	want[uiScopeKey] = orgRoles
	path := filepath.Join("..", "ui", "src", "lib", "api", "role-permissions.json")
	if *updateUIRoles {
		b, err := json.MarshalIndent(want, "", "\t")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v (regenerate with -update-ui-roles)", path, err)
	}
	var got map[string][]string
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s is stale:\n got %v\nwant %v\nregenerate: go test ./db -run TestUIRoleFixture -update-ui-roles", path, got, want)
	}
}
