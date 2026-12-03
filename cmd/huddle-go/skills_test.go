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

// TestSkillRoutesPermissionMatrix (IMM-2877): who may call which of the 18
// skills routes, decided by the real route table, the real role definitions
// and a memory enforcer. A route is allowed when the caller holds the
// route's permission in the route's scope. Each row is a person bound to one
// role; the want list is the operations they may call.
func TestSkillRoutesPermissionMatrix(t *testing.T) {
	const (
		orgA  = "a0000000-0000-4000-8000-0000000000a0"
		orgB  = "b0000000-0000-4000-8000-0000000000b0"
		projA = "a1000000-0000-4000-8000-0000000000a1"
		projB = "b1000000-0000-4000-8000-0000000000b1"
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
	// The routes by tier: an operation id is "<verb>-<tier>-skill".
	ops := func(tier string) (read, create, patch, del []string) {
		return []string{"list-" + tier + "-skills", "get-" + tier + "-skill", "download-" + tier + "-skill"},
			[]string{"upload-" + tier + "-skill"}, []string{"replace-" + tier + "-skill"}, []string{"delete-" + tier + "-skill"}
	}
	all := func(tier string) []string {
		r, c, p, d := ops(tier)
		return append(append(append(append([]string{}, r...), c...), p...), d...)
	}
	readOnly := func(tier string) []string { r, _, _, _ := ops(tier); return r }
	cat := func(ls ...[]string) []string {
		var out []string
		for _, l := range ls {
			out = append(out, l...)
		}
		return out
	}
	want := map[string][]string{
		"contributor":      readOnly("project"),
		"pm":               all("project"),
		"workflow-manager": nil,
		"org-manager":      all("project"),
		"org-admin":        cat(all("project"), all("organization")),
		"org-owner":        cat(all("project"), all("organization")),
		"admin":            all("install"),
	}
	skillRoutes := map[string]server.RouteInfo{}
	for _, r := range router.Routes() {
		if strings.Contains(r.Path, "/skills") {
			skillRoutes[r.OperationID] = r
		}
	}
	if len(skillRoutes) != 18 {
		t.Fatalf("%d skills routes, want 18: the control is broken", len(skillRoutes))
	}
	// Each route holds exactly the permission its tier and verb name, at the
	// tier's scope: a project's in the project, an organization's in the
	// organization, the install's globally. The role sets above cannot tell
	// Patch from Delete on a role that holds both, so this pins it.
	for id, r := range skillRoutes {
		tier, verb := "", server.Verb("")
		switch {
		case strings.HasPrefix(id, "list-"), strings.HasPrefix(id, "get-"), strings.HasPrefix(id, "download-"):
			verb = server.Read
		case strings.HasPrefix(id, "upload-"):
			verb = server.Create
		case strings.HasPrefix(id, "replace-"):
			verb = server.Patch
		case strings.HasPrefix(id, "delete-"):
			verb = server.Delete
		}
		var res server.Resource
		switch {
		case strings.Contains(id, "-project-"):
			tier, res = "project", server.ProjectSkills
		case strings.Contains(id, "-organization-"):
			tier, res = "organization", server.OrganizationSkills
		case strings.Contains(id, "-install-"):
			tier, res = "install", server.InstallSkills
		}
		if verb == "" || tier == "" {
			t.Errorf("operation %s is not <verb>-<tier>-skill(s)", id)
			continue
		}
		if r.Permission.Resource != res || r.Permission.Verb != verb {
			t.Errorf("%s needs %s: %s, want %s: %s", id, r.Permission.Resource, r.Permission.Verb, res, verb)
		}
		if got := [3]bool{server.IsProjectScoped(r.Permission), server.IsOrganizationScoped(r.Permission), !r.Permission.IsPublic() && !server.IsProjectScoped(r.Permission) && !server.IsOrganizationScoped(r.Permission)}; got != map[string][3]bool{"project": {true, false, false}, "organization": {false, true, false}, "install": {false, false, true}}[tier] {
			t.Errorf("%s has the wrong scope: project %v, organization %v, global %v", id, got[0], got[1], got[2])
		}
	}
	scopeOf := func(p server.Permission, proj, org string) db.Scope {
		switch {
		case server.IsProjectScoped(p):
			return db.Scope{Project: proj, Organization: db.OrganizationDomain(uid(org))}
		case server.IsOrganizationScoped(p):
			return db.Scope{Organization: db.OrganizationDomain(uid(org))}
		}
		return db.Scope{}
	}
	for sub, w := range want {
		got := []string{}
		for id, r := range skillRoutes {
			ok, err := authz.Authorize(sub, scopeOf(r.Permission, projA, orgA), string(r.Permission.Resource), string(r.Permission.Verb))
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
		// Nobody reaches the other project's or organization's routes: every
		// binding above is in project A or organization A, and the admin's is
		// global, which reaches only the install tier.
		if sub == "admin" {
			continue
		}
		for id, r := range skillRoutes {
			if ok, _ := authz.Authorize(sub, scopeOf(r.Permission, projB, orgB), string(r.Permission.Resource), string(r.Permission.Verb)); ok {
				t.Errorf("%s may call %s in project B or organization B", sub, id)
			}
		}
	}
	// The install tier's routes are the global Admin's alone: an Owner of the
	// install organization holds none of them.
	install := server.Permission{Resource: server.InstallSkills, Verb: server.Read}
	if ok, _ := authz.Authorize("org-owner", db.Scope{}, string(install.Resource), string(install.Verb)); ok {
		t.Error("an organization Owner holds InstallSkills: Read globally")
	}
}

// No token allow-list, for any kind of token, holds a skills permission
// (IMM-2877): a token must not read, upload or delete skills.
func TestNoTokenAllowListHoldsASkillsPermission(t *testing.T) {
	n := 0
	for _, scope := range []db.TokenScope{db.TokenScopeProject, db.TokenScopeOrganization, db.TokenScopeInstall, db.TokenScopeUser} {
		for _, p := range db.GrantableTokenPermissionsFor(scope) {
			n++
			if strings.Contains(p, "Skills") {
				t.Errorf("the %s token allow-list holds %s", scope, p)
			}
		}
	}
	if n < 20 {
		t.Fatalf("only %d grantable permissions seen: the control is broken", n)
	}
}
