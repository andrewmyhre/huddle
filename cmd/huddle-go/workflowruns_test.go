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

// TestWorkflowRunRoutesPermissionMatrix (IMM-3034): who may call the four run
// routes, decided by the real route table, the real role definitions and a
// memory enforcer. They are PROJECT routes: Workflows: Run starts and cancels,
// Workflows: Read lists and reads, so every member of the project (a
// Contributor and above) sees every run. A Workflow Manager reaches none of them
// and nor does a Provider Manager. The authoring matrices in
// workflows_test.go see only the /workflows paths, so these four are pinned
// here.
func TestWorkflowRunRoutesPermissionMatrix(t *testing.T) {
	const (
		orgA  = "a0000000-0000-4000-8000-0000000000a0"
		orgB  = "b0000000-0000-4000-8000-0000000000b0"
		projA = "a1000000-0000-4000-8000-0000000000a1"
		projB = "b1000000-0000-4000-8000-0000000000b1"
		// projA2 is another project of organization A.
		projA2 = "a2000000-0000-4000-8000-0000000000a2"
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
		if strings.Contains(r.Path, "/workflow-runs") || r.Path == "/api/v1/projects/{projectID}/workflows" {
			routes[r.OperationID] = r
		}
	}
	if len(routes) != 6 {
		t.Fatalf("%d run routes, want 6: the control is broken", len(routes))
	}
	// Each route is at its path with exactly the permission its verb names, in the project.
	wantPerm := map[string]struct {
		method, path string
		resource     server.Resource
		verb         server.Verb
	}{
		"list-project-workflows": {"GET", "/api/v1/projects/{projectID}/workflows", server.Workflows, server.Read},
		"list-workflow-runs":     {"GET", "/api/v1/projects/{projectID}/workflow-runs", server.WorkflowRuns, server.Read},
		"get-workflow-run":       {"GET", "/api/v1/projects/{projectID}/workflow-runs/{runID}", server.WorkflowRuns, server.Read},
		"start-workflow-run":     {"POST", "/api/v1/projects/{projectID}/workflow-runs", server.Workflows, server.Run},
		"cancel-workflow-run":    {"POST", "/api/v1/projects/{projectID}/workflow-runs/{runID}/cancel", server.Workflows, server.Run},
		"answer-workflow-gate":   {"POST", "/api/v1/projects/{projectID}/workflow-runs/{runID}/steps/{executionID}/answer", server.Workflows, server.Run},
	}
	for id, w := range wantPerm {
		r, ok := routes[id]
		if !ok {
			t.Errorf("no route %s", id)
			continue
		}
		if r.Method != w.method || r.Path != w.path {
			t.Errorf("%s is %s %s, want %s %s", id, r.Method, r.Path, w.method, w.path)
		}
		if r.Permission.Resource != w.resource || r.Permission.Verb != w.verb {
			t.Errorf("%s needs %s: %s, want %s: %s", id, r.Permission.Resource, r.Permission.Verb, w.resource, w.verb)
		}
		if !server.IsProjectScoped(r.Permission) || server.IsOrganizationScoped(r.Permission) {
			t.Errorf("%s is not project-scoped", id)
		}
	}
	reads := []string{"list-workflow-runs", "get-workflow-run"}
	all := append(append([]string{}, reads...), "start-workflow-run", "cancel-workflow-run", "answer-workflow-gate", "list-project-workflows")
	// Everyone who is a member of the project, or an organization role that
	// inherits Contributor, reads and runs. The Workflow Manager holds
	// Workflows: Read at the organization, which reaches every project of it,
	// so the read routes check WorkflowRuns: Read instead, which only the
	// project roles hold (the owner's "project readers see runs"): it reaches
	// none of these routes, and it cannot start or cancel either. A Provider
	// Manager and the install Admin reach none.
	want := map[string][]string{
		"contributor": all,
		"pm":          all,
		// The Workflow Manager holds Workflows: Read, which reaches the project's
		// workflow list (names and inputs, its own content) and nothing else here.
		"workflow-manager": {"list-project-workflows"},
		"org-manager":      all,
		"org-admin":        all,
		"provider-manager": nil,
		"org-owner":        all,
		"admin":            nil,
	}
	scopeOf := func(proj, org string) db.Scope {
		return db.Scope{Project: proj, Organization: db.OrganizationDomain(uid(org))}
	}
	for sub, w := range want {
		got := []string{}
		for id, r := range routes {
			ok, err := authz.Authorize(sub, scopeOf(projA, orgA), string(r.Permission.Resource), string(r.Permission.Verb))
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
		// Nobody reaches another organization's project. A binding in project
		// A alone does not reach project A2 either; an organization-level
		// binding does, because it is the organization's.
		for id, r := range routes {
			if ok, _ := authz.Authorize(sub, scopeOf(projB, orgB), string(r.Permission.Resource), string(r.Permission.Verb)); ok {
				t.Errorf("%s may call %s in organization B", sub, id)
			}
			inA2, _ := authz.Authorize(sub, scopeOf(projA2, orgA), string(r.Permission.Resource), string(r.Permission.Verb))
			if projectBound := sub == "contributor" || sub == "pm"; projectBound && inA2 {
				t.Errorf("%s, bound in project A only, may call %s in project A2", sub, id)
			}
		}
	}
}
