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

// TestEgressGrantPermissionMatrix (IMM-2914): who may call the floor grant
// routes, decided by the real route table, the real role definitions and a
// memory enforcer. The global Admin alone may; an Organization Owner, an
// Organization Admin and a Project Manager, who hold every project egress
// route, may not.
func TestEgressGrantPermissionMatrix(t *testing.T) {
	const (
		orgA  = "a0000000-0000-4000-8000-0000000000a0"
		projA = "a1000000-0000-4000-8000-0000000000a1"
	)
	var org pgtype.UUID
	if err := org.Scan(orgA); err != nil {
		t.Fatal(err)
	}
	e, err := db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	authz := server.CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}
	orgADomain := db.OrganizationDomain(org)
	for _, b := range []struct{ sub, role, domain string }{
		{"contributor", roles.Contributor, projA},
		{"pm", roles.ProjectManager, projA},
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
	pin := map[string]struct {
		verb server.Verb
		path string
	}{
		"list-egress-floor":           {server.Read, server.AdminEgressFloorPath},
		"list-project-egress-grants":  {server.Read, server.AdminProjectEgressGrantsPath},
		"list-admin-projects":         {server.Read, server.AdminProjectsPath},
		"create-project-egress-grant": {server.Create, server.AdminProjectEgressGrantsPath},
		"delete-project-egress-grant": {server.Delete, server.AdminProjectEgressGrantPath},
	}
	byID := map[string]server.RouteInfo{}
	for _, r := range router.Routes() {
		if _, ok := pin[r.OperationID]; ok {
			byID[r.OperationID] = r
		}
	}
	if len(byID) != len(pin) {
		t.Fatalf("%d grant routes, want %d: the control is broken", len(byID), len(pin))
	}
	for id, r := range byID {
		p := pin[id]
		if r.Permission.Resource != server.InstallEgressGrants || r.Permission.Verb != p.verb || r.Path != p.path {
			t.Errorf("%s = %s: %s at %s, want InstallEgressGrants: %s at %s", id, r.Permission.Resource, r.Permission.Verb, r.Path, p.verb, p.path)
		}
		if server.IsProjectScoped(r.Permission) || server.IsOrganizationScoped(r.Permission) {
			t.Errorf("%s is not global", id)
		}
	}
	all := []string{"create-project-egress-grant", "delete-project-egress-grant", "list-admin-projects", "list-egress-floor", "list-project-egress-grants"}
	for sub, want := range map[string][]string{
		"contributor": nil, "pm": nil, "org-manager": nil, "org-admin": nil, "org-owner": nil, "admin": all,
	} {
		got := []string{}
		for id, r := range byID {
			ok, err := authz.Authorize(sub, db.Scope{}, string(r.Permission.Resource), string(r.Permission.Verb))
			if err != nil {
				t.Fatal(err)
			}
			if ok {
				got = append(got, id)
			}
		}
		sort.Strings(got)
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s may call %v, want %v", sub, got, want)
		}
	}
	// An organization or project scope does not lend it either.
	for _, sub := range []string{"org-owner", "org-admin", "pm"} {
		for _, v := range []server.Verb{server.Read, server.Create, server.Delete} {
			for _, sc := range []db.Scope{{Organization: orgADomain}, {Project: projA, Organization: orgADomain}} {
				if ok, _ := authz.Authorize(sub, sc, string(server.InstallEgressGrants), string(v)); ok {
					t.Errorf("%s holds InstallEgressGrants: %s in %+v", sub, v, sc)
				}
			}
		}
	}
}

// No token allow-list, for any kind of token, holds the floor grant
// permission (IMM-2914): a token must never widen a project's reach into the
// protected floor.
func TestNoTokenAllowListHoldsInstallEgressGrants(t *testing.T) {
	n := 0
	for _, scope := range []db.TokenScope{db.TokenScopeProject, db.TokenScopeOrganization, db.TokenScopeInstall, db.TokenScopeUser} {
		for _, p := range db.GrantableTokenPermissionsFor(scope) {
			n++
			if strings.Contains(p, "InstallEgressGrants") {
				t.Errorf("the %s token allow-list holds %s", scope, p)
			}
		}
	}
	if n < 20 {
		t.Fatalf("only %d grantable permissions seen: the control is broken", n)
	}
}
