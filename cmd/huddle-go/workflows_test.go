package main

import (
	"sort"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/go-web-base/core/app"
	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/roles"
	"github.com/andrewmyhre/huddle/server"
)

// TestWorkflowRoutesPermissionMatrix (IMM-2028): who may call which of the
// workflow routes (the five, and IMM-3082's export and import), decided by the real route table, the real role
// definitions and a memory enforcer. Each row is a person bound to one role.
// Workflows is organization-scoped here (docs/roles.md, IMM-2254), so a
// project-scoped Contributor reaches none of them even though that role holds
// Workflows: Read for the later run routes.
func TestWorkflowRoutesPermissionMatrix(t *testing.T) {
	workflowMatrix(t, "workflows")
}

// TestWorkflowStepRoutesPermissionMatrix (IMM-2029): the same table for the
// five step routes, which hold WorkflowSteps and not Workflows. A workflow
// route is no step route and the reverse, so each matrix sees only its own
// five.
func TestWorkflowStepRoutesPermissionMatrix(t *testing.T) {
	workflowMatrix(t, "steps")
}

// TestWorkflowLinkRoutesPermissionMatrix (IMM-2030): the three link routes.
// Reading holds WorkflowSteps: Read (so the Organization Manager and Admin
// read), creating and deleting hold WorkflowLink, which only the Workflow
// Manager and the Owner have.
func TestWorkflowLinkRoutesPermissionMatrix(t *testing.T) {
	workflowMatrix(t, "links")
}

// workflowMatrix checks the five routes of one family: the workflows (steps
// false) or the steps under them (steps true).
func workflowMatrix(t *testing.T, family string) {
	const (
		orgA  = "a0000000-0000-4000-8000-0000000000a0"
		orgB  = "b0000000-0000-4000-8000-0000000000b0"
		projA = "a1000000-0000-4000-8000-0000000000a1"
	)
	uid := func(s string) pgtype.UUID {
		var u pgtype.UUID
		if err := u.Scan(s); err != nil {
			t.Fatal(err)
		}
		return u
	}
	e, err := db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	authz := server.CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}
	orgADomain := db.OrganizationDomain(uid(orgA))
	for _, b := range []struct{ sub, role, domain string }{
		{"contributor", roles.Contributor, projA},
		{"pm", roles.ProjectManager, projA},
		{"workflow-manager", roles.WorkflowManager, orgADomain},
		{"org-manager", db.OrganizationManagerRole, orgADomain},
		{"org-admin", db.OrganizationAdminRole, orgADomain},
		{"provider-manager", db.ProviderManagerRole, orgADomain},
		{"org-owner", db.OrganizationOwnerRole, orgADomain},
		{"admin", db.AdminRole, db.Global},
	} {
		if _, err := e.AddGroupingPolicy(b.sub, b.role, b.domain); err != nil {
			t.Fatal(err)
		}
	}
	router, err := newRouter(specDeps(app.Deps{Sessions: specOnlyStore{}}))
	if err != nil {
		t.Fatal(err)
	}
	routes := map[string]server.RouteInfo{}
	for _, r := range router.Routes() {
		if !strings.Contains(r.Path, "/orgs/{orgID}/workflows") {
			continue
		}
		in := "workflows"
		if strings.Contains(r.Path, "/steps") || strings.Contains(r.Path, "/groups") {
			in = "steps"
		} else if strings.Contains(r.Path, "/links") {
			in = "links"
		}
		if in == family {
			routes[r.OperationID] = r
		}
	}
	wantRoutes := 7
	if family == "steps" {
		wantRoutes = 10
	}
	if family == "links" {
		wantRoutes = 3
	}
	if len(routes) != wantRoutes {
		t.Fatalf("%d %s routes, want %d: the control is broken", len(routes), family, wantRoutes)
	}
	// Each route holds exactly the permission its verb names, in the organization.
	resource, names := server.Workflows, map[string]server.Verb{
		"list-workflows": server.Read, "get-workflow": server.Read, "create-workflow": server.Create,
		"patch-workflow": server.Patch, "delete-workflow": server.Delete,
		// IMM-3082: the YAML routes hold the read and create permissions.
		"export-workflow": server.Read, "import-workflow": server.Create,
	}
	if family == "steps" {
		resource, names = server.WorkflowSteps, map[string]server.Verb{
			"list-workflow-steps": server.Read, "get-workflow-step": server.Read, "create-workflow-step": server.Create,
			"patch-workflow-step": server.Patch, "delete-workflow-step": server.Delete, "set-workflow-layout": server.Patch,
			"list-workflow-groups": server.Read, "create-workflow-group": server.Create, "patch-workflow-group": server.Patch, "delete-workflow-group": server.Delete,
		}
	}
	// The links are read with WorkflowSteps: Read and written with WorkflowLink.
	perms := map[string]server.Resource{}
	if family == "links" {
		names = map[string]server.Verb{"list-workflow-links": server.Read, "create-workflow-link": server.Create, "delete-workflow-link": server.Delete}
		perms = map[string]server.Resource{"list-workflow-links": server.WorkflowSteps, "create-workflow-link": server.WorkflowLink, "delete-workflow-link": server.WorkflowLink}
	}
	for id, verb := range names {
		if res, ok := perms[id]; ok {
			resource = res
		}
		r, ok := routes[id]
		if !ok {
			t.Errorf("no route %s", id)
			continue
		}
		if r.Permission.Resource != resource || r.Permission.Verb != verb {
			t.Errorf("%s needs %s: %s, want %s: %s", id, r.Permission.Resource, r.Permission.Verb, resource, verb)
		}
		if !server.IsOrganizationScoped(r.Permission) || server.IsProjectScoped(r.Permission) {
			t.Errorf("%s is not organization-scoped", id)
		}
	}
	reads := []string{"list-workflows", "get-workflow", "export-workflow"}
	writes := []string{"create-workflow", "patch-workflow", "delete-workflow", "import-workflow"}
	switch family {
	case "steps":
		reads = []string{"list-workflow-steps", "get-workflow-step", "list-workflow-groups"}
		writes = []string{"create-workflow-step", "patch-workflow-step", "delete-workflow-step", "set-workflow-layout", "create-workflow-group", "patch-workflow-group", "delete-workflow-group"}
	case "links":
		reads = []string{"list-workflow-links"}
		writes = []string{"create-workflow-link", "delete-workflow-link"}
	}
	all := append(append([]string{}, reads...), writes...)
	// The Organization Admin holds Workflows: Read (it inherits Contributor)
	// but none of the writes: those are the Workflow Manager's and the Owner's.
	want := map[string][]string{
		"contributor":      nil,
		"pm":               nil,
		"workflow-manager": all,
		"org-manager":      reads,
		"org-admin":        reads,
		"provider-manager": nil,
		"org-owner":        all,
		"admin":            nil,
	}
	scopeOf := func(org string) db.Scope { return db.Scope{Organization: db.OrganizationDomain(uid(org))} }
	for sub, w := range want {
		got := []string{}
		for id, r := range routes {
			ok, err := authz.Authorize(sub, scopeOf(orgA), string(r.Permission.Resource), string(r.Permission.Verb))
			if err != nil {
				t.Fatal(err)
			}
			if ok {
				got = append(got, id)
			}
		}
		sort.Strings(got)
		w = append([]string{}, w...)
		sort.Strings(w)
		if strings.Join(got, ",") != strings.Join(w, ",") {
			t.Errorf("%s may call\n %v\nwant\n %v", sub, got, w)
		}
		// Every binding is in organization A (or project A), so none reaches organization B.
		for id, r := range routes {
			if ok, _ := authz.Authorize(sub, scopeOf(orgB), string(r.Permission.Resource), string(r.Permission.Verb)); ok {
				t.Errorf("%s may call %s in organization B", sub, id)
			}
		}
	}
}

// No token allow-list, for any kind of token, holds a workflow permission
// (IMM-2028): the workflow handlers refuse a token, and no allow-list could
// grant one.
func TestNoTokenAllowListHoldsAWorkflowPermission(t *testing.T) {
	n := 0
	for _, scope := range []db.TokenScope{db.TokenScopeProject, db.TokenScopeOrganization, db.TokenScopeInstall, db.TokenScopeUser} {
		for _, p := range db.GrantableTokenPermissionsFor(scope) {
			n++
			if strings.Contains(p, "Workflow") {
				t.Errorf("the %s token allow-list holds %s", scope, p)
			}
		}
	}
	if n < 20 {
		t.Fatalf("only %d grantable permissions seen: the control is broken", n)
	}
}

// TestWorkflowStepOptionsRoute (IMM-3107): the names-only read for the step
// editor is the Workflow Manager's and the Owner's (it holds WorkflowSteps:
// Patch, a write permission), and the Workflow Manager still cannot read the
// organization's full skill and profile lists.
func TestWorkflowStepOptionsRoute(t *testing.T) {
	const orgA = "a0000000-0000-4000-8000-0000000000a0"
	var u pgtype.UUID
	if err := u.Scan(orgA); err != nil {
		t.Fatal(err)
	}
	e, err := db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	authz := server.CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}
	domain := db.OrganizationDomain(u)
	for _, b := range []struct{ sub, role string }{
		{"workflow-manager", roles.WorkflowManager},
		{"org-manager", db.OrganizationManagerRole},
		{"org-admin", db.OrganizationAdminRole},
		{"org-owner", db.OrganizationOwnerRole},
	} {
		if _, err := e.AddGroupingPolicy(b.sub, b.role, domain); err != nil {
			t.Fatal(err)
		}
	}
	router, err := newRouter(specDeps(app.Deps{Sessions: specOnlyStore{}}))
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]server.RouteInfo{}
	for _, r := range router.Routes() {
		byID[r.OperationID] = r
	}
	may := func(sub, op string) bool {
		r, ok := byID[op]
		if !ok {
			t.Fatalf("no route %s", op)
		}
		if r.Path != server.WorkflowStepOptionsPath && op == "list-workflow-step-options" {
			t.Fatalf("path %s", r.Path)
		}
		ok, err := authz.Authorize(sub, db.Scope{Organization: domain}, string(r.Permission.Resource), string(r.Permission.Verb))
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	for sub, want := range map[string]bool{"workflow-manager": true, "org-owner": true, "org-manager": false, "org-admin": false} {
		if got := may(sub, "list-workflow-step-options"); got != want {
			t.Errorf("%s may read step options = %v, want %v", sub, got, want)
		}
	}
	for _, op := range []string{"list-organization-skills", "list-organization-profiles"} {
		if may("workflow-manager", op) {
			t.Errorf("the Workflow Manager may call %s", op)
		}
		if !may("org-admin", op) {
			t.Errorf("the Organization Admin may not call %s: the control is broken", op)
		}
	}
}
