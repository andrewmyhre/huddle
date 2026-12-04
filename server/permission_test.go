package server

import (
	"errors"
	"net/http"
	"testing"
)

// The registry NewRouter gives core is built from roles.Resources(), and
// core's Check is what refuses a route whose permission names something the
// plan does not. These cases keep the plan's verdicts.
func TestResourceRegistryChecksPermissions(t *testing.T) {
	t.Parallel()
	rs := resourceRegistry()
	cases := []struct {
		name string
		p    Permission
		want error // nil means valid
	}{
		{"zero value", Permission{}, ErrNoPermission},
		{"public", Public, nil},
		{"authenticated", Authenticated, nil},
		{"standard verb", Permission{Resource: Projects, Verb: Read}, nil},
		{"Answer on PermissionPrompts", Permission{Resource: PermissionPrompts, Verb: Answer}, nil},
		{"Run on Workflows", Permission{Resource: Workflows, Verb: Run}, nil},
		{"Run on HarnessLab", Permission{Resource: HarnessLab, Verb: Run}, nil},
		{"unknown resource", Permission{Resource: "Widgets", Verb: Read}, ErrUnknownResource},
		{"resource only", Permission{Resource: Projects}, ErrUnknownVerb},
		{"verb only", Permission{Verb: Read}, ErrUnknownResource},
		{"unknown verb", Permission{Resource: Projects, Verb: "Write"}, ErrUnknownVerb},
		{"verb in the wrong case", Permission{Resource: Projects, Verb: "read"}, ErrUnknownVerb},
		{"Answer on another resource", Permission{Resource: Projects, Verb: Answer}, ErrVerbNotAllowed},
		{"Run on another resource", Permission{Resource: Projects, Verb: Run}, ErrVerbNotAllowed},
		{"Run on Providers", Permission{Resource: Providers, Verb: Run}, ErrVerbNotAllowed},
		{"Answer on HarnessLab", Permission{Resource: HarnessLab, Verb: Answer}, ErrVerbNotAllowed},
		{"scoped unknown resource", InProject(Permission{Resource: "Widgets", Verb: Read}), ErrUnknownResource},
		{"scoped zero", InProject(Permission{}), ErrUnknownResource},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := rs.Check(tc.p)
			if tc.want == nil {
				if err != nil {
					t.Fatalf("Check(%#v) = %v, want valid", tc.p, err)
				}
				return
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("Check(%#v) = %v, want %v", tc.p, err, tc.want)
			}
		})
	}
}

// Every resource the plan names is accepted with every standard verb.
func TestEveryPlanResourceIsKnown(t *testing.T) {
	t.Parallel()
	resources := []Resource{
		Projects, AgentConversations, AgentMessages, PermissionPrompts, PermissionRules,
		Requests, ProjectFiles, Workflows, WorkflowSteps, Secrets,
		UserInvitation, WorkflowLink, Users, AccessReviews, Providers,
		HarnessLab, Organizations, RoleBindingsResource, ActivityCounts,
		ProjectEgress, HarnessImages, ProjectImages, ProjectMCPServers, OrganizationEmail,
		OrganizationMCPServers, InstallMCPServers, InstallProviders, InstallTokens, OrganizationLimits,
		ProjectSkills, OrganizationSkills, InstallSkills,
		ProjectProfiles, OrganizationProfiles, InstallProfiles,
		OrganizationPermissionRules, InstallPermissionRules, InstallEgressGrants, InstallDirectory,
		OrganizationIntegrations, ProjectIntegrations, InstallIntegrations, WorkflowRuns,
	}
	rs := resourceRegistry()
	if len(resources) != len(rs.Names()) {
		t.Fatalf("%d resource constants, %d registered", len(resources), len(rs.Names()))
	}
	for _, r := range resources {
		for _, v := range []Verb{Read, Create, Patch, Delete} {
			if err := rs.Check(Permission{Resource: r, Verb: v}); err != nil {
				t.Errorf("%s: %s refused: %v", r, v, err)
			}
		}
	}
}

// A route whose permission core's registry refuses does not build, even
// though Register (which core does not check against the registry) took it.
func TestBuildRefusesAnUnknownResource(t *testing.T) {
	t.Parallel()
	for name, p := range map[string]Permission{
		"unknown resource": {Resource: "Widgets", Verb: Read},
		"unknown verb":     {Resource: Projects, Verb: "Write"},
		"Answer misused":   {Resource: Projects, Verb: Answer},
	} {
		t.Run(name, func(t *testing.T) {
			router := newTestRouter()
			if err := Register(router, op(http.MethodGet, "/x", p), okHandler); err != nil {
				t.Fatalf("Register refused %#v: %v (core checks at Build)", p, err)
			}
			if _, err := router.Build(nil); err == nil {
				t.Fatalf("Build accepted %#v", p)
			}
		})
	}
}

func TestOperationMetadataCarriesPermission(t *testing.T) {
	t.Parallel()
	router := newTestRouter()
	if err := Register(router, op(http.MethodGet, "/things", projectsRead), okHandler); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if routes := router.Routes(); routes[len(routes)-1].Permission != projectsRead {
		t.Fatalf("Routes() = %+v, want the last route to carry %v", routes, projectsRead)
	}
}

// TestProjectScopeMustMatchThePath: a project-scoped permission needs a
// {projectID} route and a {projectID} route needs a project-scoped one. Core
// accepts any scope on any path, so checkScopes (in Register) enforces it.
func TestProjectScopeMustMatchThePath(t *testing.T) {
	t.Parallel()
	read := Permission{Resource: Projects, Verb: Read}
	for _, c := range []struct {
		name, path string
		perm       Permission
		want       error
	}{
		{"project-scoped without the param", "/things/{id}", InProject(read), ErrProjectScope},
		{"global role on a project route", "/projects/{projectID}", read, ErrProjectScope},
		{"public on a project route", "/projects/{projectID}", Public, ErrProjectScope},
		{"authenticated on a project route", "/projects/{projectID}/x", Authenticated, ErrProjectScope},
		{"project-scoped on a project route", "/projects/{projectID}", InProject(read), nil},
		{"global role elsewhere", "/projects", read, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := Register(NewRouter("t", "0"), op(http.MethodGet, c.path, c.perm), okHandler)
			if c.want == nil && err != nil {
				t.Fatalf("Register = %v, want success", err)
			}
			if c.want != nil && !errors.Is(err, c.want) {
				t.Fatalf("Register = %v, want %v", err, c.want)
			}
			hErr := RegisterHandler(NewRouter("t", "0"), op(http.MethodGet, c.path, c.perm), http.NotFoundHandler())
			if (c.want == nil) != (hErr == nil) {
				t.Fatalf("RegisterHandler = %v, want the same verdict as Register (%v)", hErr, err)
			}
		})
	}
	if InProject(read).String() != read.String() || !IsProjectScoped(InProject(read)) || IsProjectScoped(read) {
		t.Fatal("InProject must mark the scope and keep the name")
	}
}

// TestOrganizationScopedPermission (IMM-2184): a route has {orgID} exactly
// when its permission is organization-scoped.
func TestOrganizationScopedPermission(t *testing.T) {
	t.Parallel()
	read := Permission{Resource: Organizations, Verb: Read}
	if !IsOrganizationScoped(InOrganization(read)) || IsProjectScoped(InOrganization(read)) || IsOrganizationScoped(read) {
		t.Fatal("InOrganization must mark the organization scope, and only it")
	}
	r := NewRouter("t", "0")
	for _, c := range []struct {
		path string
		perm Permission
	}{
		{"/orgs", InOrganization(read)},
		{"/orgs/{orgID}", read},
		{"/orgs/{orgID}/projects/{projectID}", InOrganization(read)},
	} {
		if err := Register(r, op(http.MethodGet, c.path, c.perm), okHandler); !errors.Is(err, ErrProjectScope) {
			t.Errorf("Register %s with %s = %v, want ErrProjectScope", c.path, c.perm, err)
		}
	}
	if err := Register(r, op(http.MethodGet, "/orgs/{orgID}", InOrganization(read)), okHandler); err != nil {
		t.Errorf("Register /orgs/{orgID} organization-scoped = %v, want nil", err)
	}
}

// TestResourceConstantsAreRegistered keeps the Resource constants inside
// the roles package's list, which the registry reads, and the other way:
// every registered resource has a constant a route can use.
func TestResourceConstantsAreRegistered(t *testing.T) {
	t.Parallel()
	consts := []Resource{
		Projects, AgentConversations, AgentMessages, PermissionPrompts, Requests,
		ProjectFiles, Workflows, WorkflowSteps, Secrets, UserInvitation,
		WorkflowLink, Organizations, RoleBindingsResource, Users, AccessReviews,
		Providers, HarnessLab, ActivityCounts, PermissionRules, ProjectEgress,
		HarnessImages, ProjectImages, ProjectMCPServers, OrganizationEmail,
		OrganizationMCPServers, InstallMCPServers, InstallProviders, InstallTokens, OrganizationLimits,
		ProjectSkills, OrganizationSkills, InstallSkills,
		ProjectProfiles, OrganizationProfiles, InstallProfiles,
		OrganizationPermissionRules, InstallPermissionRules, InstallEgressGrants, InstallDirectory,
		OrganizationIntegrations, ProjectIntegrations, InstallIntegrations, WorkflowRuns,
	}
	registered := map[Resource]bool{}
	for _, r := range resourceRegistry().Names() {
		registered[r] = true
	}
	if len(registered) != len(consts) {
		t.Errorf("%d registered resources, %d constants", len(registered), len(consts))
	}
	for _, r := range consts {
		if !registered[r] {
			t.Errorf("constant %q is not in roles.Resources()", r)
		}
	}
}
