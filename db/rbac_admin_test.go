package db

import (
	"errors"
	"reflect"
	"sort"
	"testing"
)

// Tests for narrowing the global Admin to operating (IMM-2254). They use the
// in-memory enforcer, so they need no Postgres.

const (
	narrowOrgA = "org:11111111-1111-1111-1111-111111111111" // "default" on prod
	narrowOrgB = "org:22222222-2222-2222-2222-222222222222" // another org the operator owns
	narrowOrgC = "org:33333333-3333-3333-3333-333333333333" // an org the operator is not in
	narrowProj = "44444444-4444-4444-4444-444444444444"     // a project of narrowOrgA
)

func narrowEnforcer(t *testing.T) *Enforcer {
	t.Helper()
	e, err := NewMemoryEnforcer()
	if err != nil {
		t.Fatalf("NewMemoryEnforcer: %v", err)
	}
	return e
}

func narrowBind(t *testing.T, e *Enforcer, sub, role, dom string) {
	t.Helper()
	if _, err := e.AddGroupingPolicy(sub, role, dom); err != nil {
		t.Fatalf("bind %s to %s in %s: %v", sub, role, dom, err)
	}
}

func narrowCan(t *testing.T, e *Enforcer, sub string, s Scope, obj, act string) bool {
	t.Helper()
	ok, err := AuthorizeIn(e, sub, s, obj, act)
	if err != nil {
		t.Fatalf("AuthorizeIn(%s, %+v, %s, %s): %v", sub, s, obj, act, err)
	}
	return ok
}

// adminKept and adminLost are the design's list (2.2) in both directions, so
// a permission added to or dropped from Admin fails a case here by name.
var (
	adminKept = []permission{
		{"Organizations", "Read"}, {"Organizations", "Delete"},
		{"RoleBindings", "Read"},
		{"Users", "Read"}, {"Users", "Delete"},
		{"AccessReviews", "Create"},
		{"ActivityCounts", "Read"},
		// The instance's harness image catalog (IMM-2482): instance
		// configuration, no project's content.
		{"HarnessImages", "Read"}, {"HarnessImages", "Create"}, {"HarnessImages", "Patch"}, {"HarnessImages", "Delete"},
		// The installation's MCP servers (IMM-2742): instance configuration,
		// shared by every user.
		{"InstallMCPServers", "Read"}, {"InstallMCPServers", "Create"}, {"InstallMCPServers", "Patch"}, {"InstallMCPServers", "Delete"},
		// The installation's always-allow rules (IMM-2906).
		{"InstallPermissionRules", "Read"}, {"InstallPermissionRules", "Create"}, {"InstallPermissionRules", "Delete"},
		// The directory (IMM-2931).
		{"InstallDirectory", "Read"},
		// The install tier of integration config (IMM-3040).
		{"InstallIntegrations", "Read"}, {"InstallIntegrations", "Patch"},
		// The floor grants (IMM-2914).
		{"InstallEgressGrants", "Read"}, {"InstallEgressGrants", "Create"}, {"InstallEgressGrants", "Delete"},
		{"InstallProfiles", "Read"}, {"InstallProfiles", "Create"}, {"InstallProfiles", "Patch"}, {"InstallProfiles", "Delete"},
		{"InstallSkills", "Read"}, {"InstallSkills", "Create"}, {"InstallSkills", "Patch"}, {"InstallSkills", "Delete"},
		// The install-wide providers (IMM-2727): instance configuration whose
		// credential is write-only, not any organization's provider.
		{"InstallProviders", "Read"}, {"InstallProviders", "Create"}, {"InstallProviders", "Patch"}, {"InstallProviders", "Delete"},
		// The install tokens (IMM-2840): the Admin alone manages them.
		{"InstallTokens", "Read"}, {"InstallTokens", "Create"}, {"InstallTokens", "Patch"}, {"InstallTokens", "Delete"},
		// An organization's project limit (IMM-2849): the Admin alone sets it.
		{"OrganizationLimits", "Patch"},
	}
	adminLost = []permission{
		{"Projects", "Read"}, {"Projects", "Create"}, {"Projects", "Patch"}, {"Projects", "Delete"},
		{"AgentConversations", "Read"}, {"AgentConversations", "Create"},
		{"AgentMessages", "Read"}, {"AgentMessages", "Create"}, {"AgentMessages", "Patch"},
		{"PermissionPrompts", "Answer"},
		{"ProjectFiles", "Read"}, {"ProjectFiles", "Create"}, {"ProjectFiles", "Patch"}, {"ProjectFiles", "Delete"},
		{"Requests", "Read"}, {"Requests", "Patch"},
		{"Secrets", "Create"}, {"Secrets", "Patch"}, {"Secrets", "Delete"},
		{"Providers", "Read"}, {"Providers", "Create"}, {"Providers", "Patch"}, {"Providers", "Delete"},
		{"HarnessLab", "Run"},
		{"RoleBindings", "Create"}, {"RoleBindings", "Delete"},
		{"Organizations", "Create"}, {"Organizations", "Patch"},
		{"Workflows", "Read"}, {"Workflows", "Run"}, {"Workflows", "Create"}, {"Workflows", "Patch"}, {"Workflows", "Delete"},
		{"WorkflowSteps", "Read"}, {"WorkflowSteps", "Create"},
		{"WorkflowLink", "Create"}, {"WorkflowLink", "Delete"},
		{"UserInvitation", "Create"}, {"UserInvitation", "Patch"}, {"UserInvitation", "Delete"},
		{"Users", "Create"}, {"Users", "Patch"},
		{"ProjectEgress", "Read"}, {"ProjectEgress", "Create"}, {"ProjectEgress", "Delete"},
		// Which images a project allows is the project's (IMM-2482).
		{"ProjectImages", "Read"}, {"ProjectImages", "Create"}, {"ProjectImages", "Patch"}, {"ProjectImages", "Delete"},
	}
)

// TestAdminKeepsOnlyOperating pins Admin's flattened set term by term, in the
// role table and through the authorizer in every kind of scope.
func TestAdminKeepsOnlyOperating(t *testing.T) {
	t.Parallel()
	var got []string
	for _, p := range flatten(AdminRole) {
		got = append(got, p.resource+": "+p.action)
	}
	var want []string
	for _, p := range adminKept {
		want = append(want, p.resource+": "+p.action)
	}
	sort.Strings(got)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Admin holds\n got %v\nwant %v", got, want)
	}
	e := narrowEnforcer(t)
	narrowBind(t, e, "root", AdminRole, Global)
	scopes := map[string]Scope{
		"global":       {},
		"organization": {Organization: narrowOrgA},
		"project":      {Project: narrowProj, Organization: narrowOrgA},
	}
	for name, s := range scopes {
		for _, p := range adminKept {
			if !narrowCan(t, e, "root", s, p.resource, p.action) {
				t.Errorf("Admin in %s scope is refused %s: %s, which it keeps", name, p.resource, p.action)
			}
		}
		for _, p := range adminLost {
			if narrowCan(t, e, "root", s, p.resource, p.action) {
				t.Errorf("Admin in %s scope holds %s: %s, which it lost", name, p.resource, p.action)
			}
		}
	}
}

// TestRolePermissionTable is the role by role table: every role's flattened
// set against what the plan says, for the permissions the narrowing touched.
func TestRolePermissionTable(t *testing.T) {
	t.Parallel()
	has := func(role, res, verb string) bool { return hasPerm(flatten(role), res, verb) }
	cases := []struct {
		role, res, verb string
		want            bool
	}{
		{AdminRole, "AgentConversations", "Read", false},
		{AdminRole, "Projects", "Read", false},
		{AdminRole, "ActivityCounts", "Read", true},
		{OrganizationOwnerRole, "AgentConversations", "Read", true},
		{OrganizationOwnerRole, "ActivityCounts", "Read", false},
		{OrganizationAdminRole, "RoleBindings", "Create", true},
		{ProviderManagerRole, "Providers", "Create", true},
		{ProviderManagerRole, "AgentConversations", "Read", false},
		{"Workflow Manager", "WorkflowLink", "Create", true},
		{"Contributor", "ActivityCounts", "Read", false},
	}
	for _, c := range cases {
		if got := has(c.role, c.res, c.verb); got != c.want {
			t.Errorf("%s has %s: %s = %v, want %v", c.role, c.res, c.verb, got, c.want)
		}
	}
	if roleByName("Manager") != nil {
		t.Error("the global Manager role still exists")
	}
	if got := roleByName("Workflow Manager").scope; got != organizationScope {
		t.Errorf("Workflow Manager is %s scope, want organization", got)
	}
	if got := roleByName(AdminRole); len(got.inherits) != 0 {
		t.Errorf("Admin inherits %v, want nothing", got.inherits)
	}
}

// TestStoredGlobalBindingsAreIgnored: a global binding of any role but Admin
// grants nothing anywhere, however it got into the policy.
func TestStoredGlobalBindingsAreIgnored(t *testing.T) {
	t.Parallel()
	e := narrowEnforcer(t)
	roles := []string{"Contributor", "Project Manager", OrganizationOwnerRole, OrganizationAdminRole, ProviderManagerRole, "Workflow Manager", "Manager"}
	for _, r := range roles {
		narrowBind(t, e, "stray-"+r, r, Global)
	}
	scopes := []Scope{{}, {Organization: narrowOrgA}, {Project: narrowProj, Organization: narrowOrgA}}
	for _, r := range roles {
		for _, s := range scopes {
			for _, p := range flatten(r) {
				if narrowCan(t, e, "stray-"+r, s, p.resource, p.action) {
					t.Errorf("a global %s binding grants %s: %s in %+v", r, p.resource, p.action, s)
				}
			}
		}
	}
	// The same subject bound in an organization still draws that binding.
	narrowBind(t, e, "stray-Contributor", "Contributor", narrowOrgA)
	if !narrowCan(t, e, "stray-Contributor", Scope{Organization: narrowOrgA}, "Projects", "Read") {
		t.Error("an organization binding stopped working beside a stray global one")
	}
	if narrowCan(t, e, "stray-Contributor", Scope{Organization: narrowOrgB}, "Projects", "Read") {
		t.Error("a stray global binding plus an organization binding reaches another organization")
	}
	// An Admin who also holds a stray global role gets Admin's set only.
	narrowBind(t, e, "root", AdminRole, Global)
	narrowBind(t, e, "root", "Contributor", Global)
	if narrowCan(t, e, "root", Scope{Organization: narrowOrgA}, "AgentConversations", "Read") {
		t.Error("a global Contributor binding widened the Admin")
	}
	if !narrowCan(t, e, "root", Scope{}, "ActivityCounts", "Read") {
		t.Error("the Admin lost its own permission beside a stray global role")
	}
}

// TestGlobalBindingsOfOtherRoles is what startup logs.
func TestGlobalBindingsOfOtherRoles(t *testing.T) {
	t.Parallel()
	e := narrowEnforcer(t)
	narrowBind(t, e, "root", AdminRole, Global)
	narrowBind(t, e, "b", "Manager", Global)
	narrowBind(t, e, "a", "Contributor", Global)
	narrowBind(t, e, "a", "Contributor", narrowOrgA)
	got, err := GlobalBindingsOfOtherRoles(e)
	if err != nil {
		t.Fatal(err)
	}
	want := []GlobalBinding{{"a", "Contributor"}, {"b", "Manager"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("GlobalBindingsOfOtherRoles = %v, want %v", got, want)
	}
	clean := narrowEnforcer(t)
	narrowBind(t, clean, "root", AdminRole, Global)
	if got, err := GlobalBindingsOfOtherRoles(clean); err != nil || len(got) != 0 {
		t.Errorf("a clean policy reports %v, %v", got, err)
	}
}

// TestCanGrantRefusesNonAdminGlobally: no role but Admin is bound globally,
// whoever asks, and Admin cannot bind anything in an organization.
func TestCanGrantRefusesNonAdminGlobally(t *testing.T) {
	t.Parallel()
	e := narrowEnforcer(t)
	narrowBind(t, e, "root", AdminRole, Global)
	narrowBind(t, e, "owner", OrganizationOwnerRole, narrowOrgA)
	for _, r := range []string{"Contributor", "Project Manager", OrganizationOwnerRole, OrganizationAdminRole, ProviderManagerRole, "Workflow Manager"} {
		for _, granter := range []string{"root", "owner"} {
			ok, err := CanGrant(e, granter, Scope{}, r)
			if ok || !errors.Is(err, ErrGlobalRoleNotAdmin) {
				t.Errorf("CanGrant(%s, global, %s) = %v, %v; want false, ErrGlobalRoleNotAdmin", granter, r, ok, err)
			}
		}
	}
	if ok, err := CanGrant(e, "root", Scope{}, "Manager"); ok || !errors.Is(err, ErrNotGrantable) {
		t.Errorf("CanGrant of the removed Manager = %v, %v; want ErrNotGrantable", ok, err)
	}
	// Nobody holds RoleBindings: Create globally, so even Admin cannot bind Admin.
	if ok, err := CanGrant(e, "root", Scope{}, AdminRole); ok || err != nil {
		t.Errorf("CanGrant(root, global, Admin) = %v, %v; want false, nil", ok, err)
	}
	if ok, err := CanGrant(e, "root", Scope{Organization: narrowOrgC}, OrganizationOwnerRole); ok || err != nil {
		t.Errorf("a non-member Admin may bind an Owner: %v, %v", ok, err)
	}
	if ok, err := CanGrant(e, "owner", Scope{Organization: narrowOrgA}, OrganizationAdminRole); !ok || err != nil {
		t.Errorf("an Owner may not bind an Organization Admin: %v, %v", ok, err)
	}
	if _, err := CanGrant(e, "owner", Scope{Organization: narrowOrgA}, AdminRole); !errors.Is(err, ErrScopeTooNarrow) {
		t.Errorf("Admin in an organization: %v, want ErrScopeTooNarrow", err)
	}
}

// TestProdShapedOperator is the migration-000030 shape: the global Admin is
// Owner of "default" and of another organization, and in a third it is not a
// member. After the narrowing it reads its own organizations' content, and
// reads nothing in the third.
func TestProdShapedOperator(t *testing.T) {
	t.Parallel()
	e := narrowEnforcer(t)
	narrowBind(t, e, "alice", AdminRole, Global)
	narrowBind(t, e, "alice", OrganizationOwnerRole, narrowOrgA)
	narrowBind(t, e, "alice", OrganizationOwnerRole, narrowOrgB)
	own := []Scope{{Organization: narrowOrgA}, {Organization: narrowOrgB}, {Project: narrowProj, Organization: narrowOrgA}}
	content := []permission{
		{"Projects", "Read"}, {"Projects", "Create"}, {"AgentConversations", "Read"}, {"AgentMessages", "Create"},
		{"ProjectFiles", "Read"}, {"Secrets", "Create"}, {"Providers", "Create"}, {"HarnessLab", "Run"},
		{"RoleBindings", "Create"}, {"Organizations", "Patch"}, {"Organizations", "Delete"},
	}
	for _, s := range own {
		for _, p := range content {
			if !narrowCan(t, e, "alice", s, p.resource, p.action) {
				t.Errorf("the operator lost %s: %s in its own %+v", p.resource, p.action, s)
			}
		}
	}
	foreign := Scope{Organization: narrowOrgC}
	for _, p := range adminLost {
		if narrowCan(t, e, "alice", foreign, p.resource, p.action) {
			t.Errorf("the operator reads %s: %s in an organization it is not in", p.resource, p.action)
		}
	}
	// Still operating there: list, delete, see who is in it, counts.
	for _, p := range adminKept {
		if !narrowCan(t, e, "alice", foreign, p.resource, p.action) {
			t.Errorf("the operator lost %s: %s in an organization it is not in", p.resource, p.action)
		}
	}
	// Ordinary members of an organization the operator is not in cannot be reached through it.
	narrowBind(t, e, "carol", OrganizationOwnerRole, narrowOrgC)
	if narrowCan(t, e, "alice", Scope{Project: narrowProj, Organization: narrowOrgC}, "AgentConversations", "Read") {
		t.Error("the operator reads a project of an organization it is not in")
	}
}

// TestFreshInstallAdmin: an Admin with no organization has the operating set
// and nothing else, and bindings of its own are the only way to more.
func TestFreshInstallAdmin(t *testing.T) {
	t.Parallel()
	e := narrowEnforcer(t)
	narrowBind(t, e, "root", AdminRole, Global)
	if has, err := HasRoleBinding(e, "root"); err != nil || !has {
		t.Fatalf("a fresh Admin cannot sign in: %v, %v", has, err)
	}
	if !narrowCan(t, e, "root", Scope{}, "ActivityCounts", "Read") || !narrowCan(t, e, "root", Scope{}, "Organizations", "Read") {
		t.Error("a fresh Admin cannot operate")
	}
	if narrowCan(t, e, "root", Scope{}, "Projects", "Read") || narrowCan(t, e, "root", Scope{Organization: narrowOrgA}, "AgentConversations", "Read") {
		t.Error("a fresh Admin reads content")
	}
	// A member binds the Admin in their organization: that binding grants.
	narrowBind(t, e, "root", "Contributor", narrowOrgA)
	if !narrowCan(t, e, "root", Scope{Organization: narrowOrgA}, "AgentConversations", "Read") {
		t.Error("an organization binding does not grant the Admin its role")
	}
	if narrowCan(t, e, "root", Scope{Organization: narrowOrgB}, "AgentConversations", "Read") {
		t.Error("an organization binding reaches another organization")
	}
}
