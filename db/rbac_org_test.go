package db

import (
	"errors"
	"reflect"
	"sort"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
)

// Organization-scope RBAC (IMM-2183). Every test here runs on the in-memory
// enforcer, the same model and role definitions as NewEnforcer, so it needs
// no database.

const (
	orgAID = "a0000000-0000-4000-8000-0000000000a0"
	orgBID = "b0000000-0000-4000-8000-0000000000b0"
	// Two projects in organization A, one in B.
	projA1 = "a1000000-0000-4000-8000-0000000000a1"
	projA2 = "a2000000-0000-4000-8000-0000000000a2"
	projB1 = "b1000000-0000-4000-8000-0000000000b1"
)

func orgDomainOf(t *testing.T, id string) string {
	t.Helper()
	var u pgtype.UUID
	if err := u.Scan(id); err != nil {
		t.Fatal(err)
	}
	return OrganizationDomain(u)
}

func memEnforcer(t *testing.T) *Enforcer {
	t.Helper()
	e, err := NewMemoryEnforcer()
	if err != nil {
		t.Fatalf("NewMemoryEnforcer: %v", err)
	}
	return e
}

// scopes of the three projects, and of each organization alone.
type orgFixture struct {
	orgA, orgB         string
	inA1, inA2, inB1   Scope
	onlyA, onlyB, glob Scope
}

func newOrgFixture(t *testing.T) orgFixture {
	t.Helper()
	a, b := orgDomainOf(t, orgAID), orgDomainOf(t, orgBID)
	return orgFixture{
		orgA: a, orgB: b,
		inA1:  Scope{Project: projA1, Organization: a},
		inA2:  Scope{Project: projA2, Organization: a},
		inB1:  Scope{Project: projB1, Organization: b},
		onlyA: Scope{Organization: a}, onlyB: Scope{Organization: b},
		glob: Scope{Project: Global},
	}
}

func wantIn(t *testing.T, e *Enforcer, sub string, s Scope, obj, act string, want bool) {
	t.Helper()
	ok, err := AuthorizeIn(e, sub, s, obj, act)
	if err != nil {
		t.Errorf("AuthorizeIn(%s, %+v, %s, %s): %v", sub, s, obj, act, err)
		return
	}
	if ok != want {
		t.Errorf("AuthorizeIn(%s, %+v, %s, %s) = %v, want %v", sub, s, obj, act, ok, want)
	}
}

func permStrings(ps []permission) []string {
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		out = append(out, p.resource+": "+p.action)
	}
	sort.Strings(out)
	return out
}

// TestOrganizationDomain: an organization's domain is "org:" and its
// canonical id, so it is never "global" and never a project's id; an
// invalid id has none.
func TestOrganizationDomain(t *testing.T) {
	t.Parallel()
	var u pgtype.UUID
	if err := u.Scan("A0000000-0000-4000-8000-0000000000A0"); err != nil {
		t.Fatal(err)
	}
	if got, want := OrganizationDomain(u), "org:"+orgAID; got != want {
		t.Errorf("OrganizationDomain = %q, want %q", got, want)
	}
	if got := OrganizationDomain(pgtype.UUID{}); got != "" {
		t.Errorf("OrganizationDomain(invalid) = %q, want empty", got)
	}
	for d, want := range map[string]bool{
		"org:" + orgAID: true,
		"org:":          false, // the prefix alone names nothing
		orgAID:          false, // a bare id is a project's domain
		Global:          false,
		"":              false,
	} {
		if got := IsOrganizationDomain(d); got != want {
			t.Errorf("IsOrganizationDomain(%q) = %v, want %v", d, got, want)
		}
	}
}

// userPerms is a user role's flattened permissions, as strings.
func userPerms(name string) []string { return permStrings(flatten(name)) }

// TestOrganizationRolesGrantExactly pins each new role's full permission
// set, and that Manager grants exactly what it did before IMM-2183
// (Project Manager plus Projects: Create, Patch and Delete).
func TestOrganizationRolesGrantExactly(t *testing.T) {
	t.Parallel()
	pm := userPerms("Project Manager")
	plus := func(base []string, extra ...string) []string {
		out := append(append([]string(nil), base...), extra...)
		sort.Strings(out)
		return out
	}
	orgManager := plus(pm, "Projects: Create", "Projects: Patch", "Projects: Delete", "Providers: Read")
	orgAdmin := plus(orgManager,
		"Organizations: Read", "Organizations: Patch",
		"RoleBindings: Read", "RoleBindings: Create", "RoleBindings: Delete",
		// The egress allow-list is an Organization Admin's (ADR 0002 D6).
		"ProjectEgress: Create", "ProjectEgress: Delete",
		// The organization's email backend (IMM-2753).
		"OrganizationEmail: Read", "OrganizationEmail: Patch",
		// The organization's MCP servers (IMM-2742).
		"OrganizationMCPServers: Read", "OrganizationMCPServers: Create", "OrganizationMCPServers: Patch", "OrganizationMCPServers: Delete",
		// The organization's skills (IMM-2877).
		"OrganizationSkills: Read", "OrganizationSkills: Create", "OrganizationSkills: Patch", "OrganizationSkills: Delete",
		// The organization's profiles (IMM-2891).
		"OrganizationProfiles: Read", "OrganizationProfiles: Create", "OrganizationProfiles: Patch", "OrganizationProfiles: Delete",
		// The organization's always-allow rules (IMM-2906).
		"OrganizationPermissionRules: Read", "OrganizationPermissionRules: Create", "OrganizationPermissionRules: Delete",
		// The organization's integrations (IMM-2996).
		"OrganizationIntegrations: Read", "OrganizationIntegrations: Create", "OrganizationIntegrations: Patch", "OrganizationIntegrations: Delete")
	providerManager := []string{
		"HarnessLab: Run",
		"Providers: Create", "Providers: Delete", "Providers: Patch", "Providers: Read",
	}
	owner := plus(orgAdmin, "HarnessLab: Run", "Organizations: Delete", "Providers: Create", "Providers: Delete", "Providers: Patch",
		"Workflows: Create", "Workflows: Delete", "Workflows: Patch", "WorkflowSteps: Create", "WorkflowSteps: Delete", "WorkflowSteps: Patch", "WorkflowLink: Create", "WorkflowLink: Delete")
	for name, want := range map[string][]string{
		OrganizationManagerRole: orgManager,
		OrganizationAdminRole:   orgAdmin,
		ProviderManagerRole:     providerManager,
		OrganizationOwnerRole:   owner,
	} {
		if got := userPerms(name); !reflect.DeepEqual(got, want) {
			t.Errorf("%s grants\n %v\nwant\n %v", name, got, want)
		}
	}
	// Admin operates (IMM-2254): exactly the operating set, no content.
	if got, want := userPerms(AdminRole), []string{
		"AccessReviews: Create", "ActivityCounts: Read",
		"HarnessImages: Create", "HarnessImages: Delete", "HarnessImages: Patch", "HarnessImages: Read",
		"InstallDirectory: Read", "InstallEgressGrants: Create", "InstallEgressGrants: Delete", "InstallEgressGrants: Read",
		"InstallIntegrations: Patch", "InstallIntegrations: Read",
		"InstallMCPServers: Create", "InstallMCPServers: Delete", "InstallMCPServers: Patch", "InstallMCPServers: Read",
		"InstallPermissionRules: Create", "InstallPermissionRules: Delete", "InstallPermissionRules: Read",
		"InstallProfiles: Create", "InstallProfiles: Delete", "InstallProfiles: Patch", "InstallProfiles: Read",
		"InstallProviders: Create", "InstallProviders: Delete", "InstallProviders: Patch", "InstallProviders: Read",
		"InstallSkills: Create", "InstallSkills: Delete", "InstallSkills: Patch", "InstallSkills: Read",
		"InstallTokens: Create", "InstallTokens: Delete", "InstallTokens: Patch", "InstallTokens: Read",
		"OrganizationLimits: Patch",
		"Organizations: Delete", "Organizations: Read",
		"RoleBindings: Read", "Users: Delete", "Users: Read",
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("Admin grants\n %v\nwant\n %v", got, want)
	}
	// Nobody holds Organizations: Create (any signed-in user creates an
	// organization, IMM-2247), and Organizations: Delete is Admin's and
	// Organization Owner's.
	for _, r := range roles {
		if contains(userPerms(r.name), "Organizations: Create") {
			t.Errorf("%s grants Organizations: Create; nobody may", r.name)
		}
		if r.name != AdminRole && r.name != OrganizationOwnerRole && contains(userPerms(r.name), "Organizations: Delete") {
			t.Errorf("%s grants Organizations: Delete; only Admin and %s may", r.name, OrganizationOwnerRole)
		}
	}
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// TestOrganizationBindingScope: an organization binding applies in each of
// its organization's projects and on the organization itself, and in no
// other organization's or globally; a global Admin binding applies
// everywhere (and a global binding of any other role nowhere, IMM-2254); a
// project binding only in its project. Each binding is the only one that
// could grant its check, so dropping any one domain from the chain
// (project, organization, global) fails a case here.
func TestOrganizationBindingScope(t *testing.T) {
	t.Parallel()
	e := memEnforcer(t)
	f := newOrgFixture(t)
	bind(t, e, "olivia", OrganizationManagerRole, f.orgA)
	bind(t, e, "erin", AdminRole, Global)
	bind(t, e, "ivan", "Contributor", Global) // stray: grants nothing
	bind(t, e, "carol", "Contributor", projA1)

	for _, s := range []Scope{f.inA1, f.inA2, f.onlyA} {
		wantIn(t, e, "olivia", s, "Projects", "Delete", true)
		wantIn(t, e, "olivia", s, "Secrets", "Create", true) // via Project Manager
	}
	for _, s := range []Scope{f.inB1, f.onlyB, f.glob, {Project: projA1}} {
		// The last: project A1 asked without its organization.
		wantIn(t, e, "olivia", s, "Projects", "Delete", false)
		wantIn(t, e, "olivia", s, "Projects", "Read", false)
	}

	for _, s := range []Scope{f.inA1, f.inA2, f.inB1, f.onlyA, f.onlyB, f.glob} {
		wantIn(t, e, "erin", s, "Organizations", "Read", true)
		wantIn(t, e, "erin", s, "Secrets", "Create", false)
		wantIn(t, e, "ivan", s, "ProjectFiles", "Patch", false)
	}

	wantIn(t, e, "carol", f.inA1, "AgentMessages", "Create", true)
	for _, s := range []Scope{f.inA2, f.inB1, f.onlyA, f.glob} {
		wantIn(t, e, "carol", s, "AgentMessages", "Create", false)
	}
}

// TestOrganizationRolesReachNoGlobalAction: an Organization Admin or
// Manager, bound in its organization, holds none of the operating
// permissions only Admin grants (Users, AccessReviews, ActivityCounts)
// anywhere: not in its organization, not in its projects, not globally.
func TestOrganizationRolesReachNoGlobalAction(t *testing.T) {
	t.Parallel()
	e := memEnforcer(t)
	f := newOrgFixture(t)
	bind(t, e, "oa", OrganizationAdminRole, f.orgA)
	bind(t, e, "om", OrganizationManagerRole, f.orgA)
	orgAdmin := map[permission]bool{}
	for _, p := range flatten(OrganizationAdminRole) {
		orgAdmin[p] = true
	}
	var adminOnly []permission
	for _, p := range flatten(AdminRole) {
		if !orgAdmin[p] {
			adminOnly = append(adminOnly, p)
		}
	}
	if len(adminOnly) < 4 {
		t.Fatalf("only %d Admin-only permissions; the role table is not what this test expects: %v", len(adminOnly), adminOnly)
	}
	for _, sub := range []string{"oa", "om"} {
		for _, s := range []Scope{f.inA1, f.onlyA, f.glob, f.inB1} {
			for _, p := range adminOnly {
				wantIn(t, e, sub, s, p.resource, p.action, false)
			}
		}
	}
	// The organization's own permissions are Organization Admin's, not
	// Organization Manager's, and only in its organization.
	wantIn(t, e, "oa", f.onlyA, "Organizations", "Patch", true)
	wantIn(t, e, "oa", f.onlyB, "Organizations", "Patch", false)
	wantIn(t, e, "om", f.onlyA, "Organizations", "Patch", false)
	wantIn(t, e, "om", f.onlyA, "RoleBindings", "Create", false)
}

// TestScopeRefusesMixedDomains: an organization's domain asked as a project
// and a project's asked as an organization are both refused with an error,
// even where a binding in that domain exists, so one kind of domain is
// never checked as the other.
func TestScopeRefusesMixedDomains(t *testing.T) {
	t.Parallel()
	e := memEnforcer(t)
	f := newOrgFixture(t)
	bind(t, e, "olivia", OrganizationManagerRole, f.orgA)
	bind(t, e, "carol", "Contributor", projA1)
	bind(t, e, "pat", "Contributor", "org:")
	for _, c := range []struct {
		sub string
		s   Scope
	}{
		{"olivia", Scope{Project: f.orgA}},
		{"carol", Scope{Organization: projA1}},
		{"carol", Scope{Project: projA2, Organization: projA1}},
		{"pat", Scope{Organization: "org:"}},
		{"pat", Scope{Project: "org:"}},
	} {
		ok, err := AuthorizeIn(e, c.sub, c.s, "Projects", "Read")
		if ok || !errors.Is(err, ErrBadScope) {
			t.Errorf("AuthorizeIn(%s, %+v) = %v, %v; want false, ErrBadScope", c.sub, c.s, ok, err)
		}
	}
}

// TestCanGrant: binding a role needs RoleBindings: Create where the binding
// is made, every permission the role grants there, and a domain no
// narrower than the role's scope. So an Organization Admin can grant at
// most Organization Admin, in its own organization and its projects, and
// nothing globally or in another organization; an Organization Manager can
// grant nothing; and nobody can grant a token role.
func TestCanGrant(t *testing.T) {
	t.Parallel()
	e := memEnforcer(t)
	f := newOrgFixture(t)
	bind(t, e, "root", AdminRole, Global)
	bind(t, e, "oa", OrganizationAdminRole, f.orgA)
	bind(t, e, "om", OrganizationManagerRole, f.orgA)

	type grant struct {
		granter string
		s       Scope
		role    string
	}
	allowed := []grant{
		{"oa", f.onlyA, OrganizationAdminRole}, // a peer, never wider
		{"oa", f.onlyA, OrganizationManagerRole},
		{"oa", f.onlyA, "Contributor"},
		{"oa", f.inA1, "Project Manager"},
		{"oa", f.inA2, "Secrets Manager"},
	}
	for _, g := range allowed {
		if ok, err := CanGrant(e, g.granter, g.s, g.role); !ok || err != nil {
			t.Errorf("CanGrant(%s, %+v, %s) = %v, %v; want true", g.granter, g.s, g.role, ok, err)
		}
	}

	refused := []grant{
		// Not where it holds RoleBindings: Create.
		{"oa", f.onlyB, "Contributor"},
		// The operating Admin binds nothing: no RoleBindings: Create, so it
		// cannot grant itself or anyone a role in an organization it is not
		// in, nor Admin globally (IMM-2254).
		{"root", f.glob, AdminRole},
		{"root", f.onlyB, OrganizationAdminRole},
		{"root", f.onlyA, "Contributor"},
		{"oa", f.inB1, "Contributor"},
		{"oa", Scope{Project: projA1}, "Contributor"}, // A1 without its organization
		// Holds every permission of the role but cannot bind.
		{"om", f.onlyA, "Contributor"},
		{"om", f.inA1, "Contributor"},
	}
	for _, g := range refused {
		if ok, err := CanGrant(e, g.granter, g.s, g.role); ok || err != nil {
			t.Errorf("CanGrant(%s, %+v, %s) = %v, %v; want false, nil", g.granter, g.s, g.role, ok, err)
		}
	}

	tooNarrow := []grant{
		{"oa", f.onlyA, AdminRole},              // the one global role, only globally
		{"oa", f.inA1, OrganizationManagerRole}, // organization roles, not in a project
		{"oa", f.inA1, OrganizationAdminRole},
		{"root", f.onlyA, AdminRole}, // even Admin cannot narrow a global role
		{"root", f.inA1, AdminRole},
		// Project global names no project: the binding would be in A, not
		// global, so a global role is still too narrow there.
		{"oa", Scope{Project: Global, Organization: f.orgA}, AdminRole},
	}
	for _, g := range tooNarrow {
		if ok, err := CanGrant(e, g.granter, g.s, g.role); ok || !errors.Is(err, ErrScopeTooNarrow) {
			t.Errorf("CanGrant(%s, %+v, %s) = %v, %v; want false, ErrScopeTooNarrow", g.granter, g.s, g.role, ok, err)
		}
	}

	// Nothing but Admin is bound globally, whoever asks (IMM-2254).
	for _, g := range []grant{{"oa", f.glob, "Contributor"}, {"root", f.glob, "Contributor"}, {"oa", f.glob, OrganizationAdminRole}} {
		if ok, err := CanGrant(e, g.granter, g.s, g.role); ok || !errors.Is(err, ErrGlobalRoleNotAdmin) {
			t.Errorf("CanGrant(%s, %+v, %s) = %v, %v; want false, ErrGlobalRoleNotAdmin", g.granter, g.s, g.role, ok, err)
		}
	}

	for _, g := range []grant{
		{"root", f.inA1, AgentClientRole},
		{"root", f.inA1, ProjectAgentClientRole},
		{"root", f.inA1, ProjectFilesWriterRole},
		{"oa", f.inA1, AgentClientRole},
		{"root", f.glob, "Superuser"},
	} {
		if ok, err := CanGrant(e, g.granter, g.s, g.role); ok || !errors.Is(err, ErrNotGrantable) {
			t.Errorf("CanGrant(%s, %+v, %s) = %v, %v; want false, ErrNotGrantable", g.granter, g.s, g.role, ok, err)
		}
	}
}

// TestCanGrantNeedsEveryPermission: holding RoleBindings: Create is not
// enough; the granter must also hold every permission of the role it
// binds. No role in the plan can bind without holding all of them, so the
// test adds a narrow one that can.
func TestCanGrantNeedsEveryPermission(t *testing.T) {
	// Serial: replaces the package variable roles.
	saved := roles
	t.Cleanup(func() { roles = saved })
	roles = append(append([]role(nil), saved...), role{
		name:        "Binder",
		scope:       organizationScope,
		permissions: []permission{{"RoleBindings", "Create"}, {"Projects", "Read"}},
	})
	e := memEnforcer(t)
	f := newOrgFixture(t)
	bind(t, e, "bea", "Binder", f.orgA)
	if ok, err := CanGrant(e, "bea", f.onlyA, "Binder"); !ok || err != nil {
		t.Errorf("CanGrant(bea, Binder) = %v, %v; want true (its own role)", ok, err)
	}
	if ok, err := CanGrant(e, "bea", f.onlyA, "Contributor"); ok || err != nil {
		t.Errorf("CanGrant(bea, Contributor) = %v, %v; want false, nil (it lacks AgentMessages: Create and more)", ok, err)
	}
}

// TestGrantDomain: a binding is made in the most specific domain its scope
// names.
func TestGrantDomain(t *testing.T) {
	t.Parallel()
	f := newOrgFixture(t)
	for s, want := range map[Scope]string{
		f.inA1: projA1, f.onlyA: f.orgA, f.glob: Global, {}: Global,
		// Global names no project, so the organization is the domain.
		{Project: Global, Organization: f.orgA}: f.orgA,
	} {
		if got := GrantDomain(s); got != want {
			t.Errorf("GrantDomain(%+v) = %q, want %q", s, got, want)
		}
	}
}

// TestRemoveProjectBindingsRefusesOrganization: deleting a project's
// bindings never takes an organization's.
func TestRemoveProjectBindingsRefusesOrganization(t *testing.T) {
	t.Parallel()
	e := memEnforcer(t)
	f := newOrgFixture(t)
	bind(t, e, "olivia", OrganizationManagerRole, f.orgA)
	if err := RemoveProjectBindings(e, f.orgA); !errors.Is(err, ErrGlobalDomain) {
		t.Fatalf("RemoveProjectBindings(org) = %v, want ErrGlobalDomain", err)
	}
	wantIn(t, e, "olivia", f.inA1, "Projects", "Read", true)
}

// TestCanGrantProviderManagerAndOwner is the "Who can grant what" table of
// docs/self-service-organizations.md 2.2 (IMM-2240), one row per granter and
// role, plus the scope rules and the organization boundary. Every verdict is
// the table's except the global Admin's, which differs on purpose: Admin
// still inherits Organization Admin at this step (the narrowing is a later
// issue), so it holds RoleBindings: Create everywhere and every permission of
// both roles, and may bind them. The doc's "no" for a global Admin that is
// not a member starts to hold when the narrowing lands, and this row flips
// with it.
func TestCanGrantProviderManagerAndOwner(t *testing.T) {
	t.Parallel()
	e := memEnforcer(t)
	f := newOrgFixture(t)
	bind(t, e, "owner", OrganizationOwnerRole, f.orgA)
	bind(t, e, "oa", OrganizationAdminRole, f.orgA)
	bind(t, e, "oa+pm", OrganizationAdminRole, f.orgA)
	bind(t, e, "oa+pm", ProviderManagerRole, f.orgA)
	bind(t, e, "pm", ProviderManagerRole, f.orgA)
	bind(t, e, "om", OrganizationManagerRole, f.orgA)
	bind(t, e, "root", AdminRole, Global)
	bind(t, e, "owner-b", OrganizationOwnerRole, f.orgB)

	cases := []struct {
		name    string
		granter string
		s       Scope
		role    string
		want    bool
	}{
		{"owner binds Provider Manager", "owner", f.onlyA, ProviderManagerRole, true},
		{"owner binds Owner", "owner", f.onlyA, OrganizationOwnerRole, true},
		{"owner binds Organization Admin", "owner", f.onlyA, OrganizationAdminRole, true},
		{"owner binds Workflow Manager (IMM-2254)", "owner", f.onlyA, "Workflow Manager", true},
		{"owner binds Contributor in a project of A", "owner", f.inA1, "Contributor", true},
		{"Organization Admin alone cannot bind Provider Manager", "oa", f.onlyA, ProviderManagerRole, false},
		{"Organization Admin alone cannot bind Owner", "oa", f.onlyA, OrganizationOwnerRole, false},
		{"Organization Admin with Provider Manager binds Provider Manager", "oa+pm", f.onlyA, ProviderManagerRole, true},
		{"Organization Admin with Provider Manager cannot bind Owner", "oa+pm", f.onlyA, OrganizationOwnerRole, false},
		{"Provider Manager alone cannot bind Provider Manager", "pm", f.onlyA, ProviderManagerRole, false},
		{"Provider Manager alone cannot bind Owner", "pm", f.onlyA, OrganizationOwnerRole, false},
		{"Organization Manager cannot bind Provider Manager", "om", f.onlyA, ProviderManagerRole, false},
		{"global Admin, not a member, cannot bind Provider Manager (IMM-2254)", "root", f.onlyA, ProviderManagerRole, false},
		{"global Admin, not a member, cannot bind Owner (IMM-2254)", "root", f.onlyA, OrganizationOwnerRole, false},
		// An owner of B holds nothing in A.
		{"owner of B cannot bind Provider Manager in A", "owner-b", f.onlyA, ProviderManagerRole, false},
		{"owner of B cannot bind Owner in A", "owner-b", f.onlyA, OrganizationOwnerRole, false},
		{"owner of B cannot bind in a project of A", "owner-b", f.inA1, "Contributor", false},
	}
	for _, c := range cases {
		ok, err := CanGrant(e, c.granter, c.s, c.role)
		if err != nil || ok != c.want {
			t.Errorf("%s: CanGrant(%s, %+v, %s) = %v, %v; want %v, nil", c.name, c.granter, c.s, c.role, ok, err, c.want)
		}
	}

	// Both are organization roles: never in a project, whoever binds.
	// Binding one globally is refused too (ErrGlobalRoleNotAdmin, IMM-2254).
	for _, role := range []string{ProviderManagerRole, OrganizationOwnerRole} {
		for _, granter := range []string{"owner", "root"} {
			for _, s := range []Scope{f.inA1} {
				if ok, err := CanGrant(e, granter, s, role); ok || !errors.Is(err, ErrScopeTooNarrow) {
					t.Errorf("CanGrant(%s, %+v, %s) = %v, %v; want false, ErrScopeTooNarrow", granter, s, role, ok, err)
				}
			}
		}
	}

	// An Owner holds every permission of every organization role, Workflow
	// Manager's included (IMM-2254), so it can bind each in its own
	// organization.
	for _, r := range roles {
		if r.token || r.scope > organizationScope {
			continue
		}
		if ok, err := CanGrant(e, "owner", f.onlyA, r.name); !ok || err != nil {
			t.Errorf("owner cannot bind %s in its organization: %v, %v", r.name, ok, err)
		}
	}
}
