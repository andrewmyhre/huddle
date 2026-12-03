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

// TestDirectoryPermissionMatrix (IMM-2931): who may call the directory
// routes, decided by the real route table, the real role definitions and a
// memory enforcer. The global Admin alone may; an Organization Owner, an
// Organization Admin, an Organization Manager, a Project Manager and a
// Contributor may not, in any scope.
func TestDirectoryPermissionMatrix(t *testing.T) {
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
	pin := map[string]string{
		"list-directory-organizations":        server.AdminDirectoryOrganizationsPath,
		"list-directory-organization-members": server.AdminDirectoryOrgMembersPath,
		"list-directory-projects":             server.AdminDirectoryProjectsPath,
		"list-directory-project-members":      server.AdminDirectoryProjectMembersPath,
		"list-directory-sessions":             server.AdminDirectorySessionsPath,
		"list-directory-session-participants": server.AdminDirectorySessionParticipantsPath,
	}
	byID := map[string]server.RouteInfo{}
	for _, r := range router.Routes() {
		if _, ok := pin[r.OperationID]; ok {
			byID[r.OperationID] = r
		}
	}
	if len(byID) != len(pin) {
		t.Fatalf("%d directory routes, want %d: the control is broken", len(byID), len(pin))
	}
	all := []string{}
	for id, r := range byID {
		all = append(all, id)
		if r.Permission.Resource != server.InstallDirectory || r.Permission.Verb != server.Read || r.Path != pin[id] || r.Method != "GET" {
			t.Errorf("%s = %s: %s %s at %s, want a GET of InstallDirectory: Read at %s", id, r.Permission.Resource, r.Permission.Verb, r.Method, r.Path, pin[id])
		}
		if server.IsProjectScoped(r.Permission) || server.IsOrganizationScoped(r.Permission) {
			t.Errorf("%s is not global", id)
		}
	}
	sort.Strings(all)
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
	for _, sub := range []string{"org-owner", "org-admin", "org-manager", "pm", "contributor"} {
		for _, sc := range []db.Scope{{Organization: orgADomain}, {Project: projA, Organization: orgADomain}} {
			if ok, _ := authz.Authorize(sub, sc, string(server.InstallDirectory), string(server.Read)); ok {
				t.Errorf("%s holds InstallDirectory: Read in %+v", sub, sc)
			}
		}
	}
}

// No token allow-list, for any kind of token, holds the directory
// permission: no token reads who is in every organization.
func TestNoTokenAllowListHoldsInstallDirectory(t *testing.T) {
	n := 0
	for _, scope := range []db.TokenScope{db.TokenScopeProject, db.TokenScopeOrganization, db.TokenScopeInstall, db.TokenScopeUser} {
		for _, p := range db.GrantableTokenPermissionsFor(scope) {
			n++
			if strings.Contains(p, "InstallDirectory") {
				t.Errorf("the %s token allow-list holds %s", scope, p)
			}
		}
	}
	if n < 20 {
		t.Fatalf("only %d grantable permissions seen: the control is broken", n)
	}
}
