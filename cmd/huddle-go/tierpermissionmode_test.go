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

// TestTierPermissionModePermissionMatrix (IMM-2928): the default permission
// mode routes need the tier's always-allow rule permission, decided by the
// real route table and role definitions, so the right to change a tier's
// default is the right to store a rule there. A Project Manager holds neither
// tier, an Organization Admin holds the organization's, the Admin the
// install's, and no token allow-list holds either (the always-allow rule
// permissions are in none of them, TestNoTokenAllowListHoldsAPermissionRulePermission).
func TestTierPermissionModePermissionMatrix(t *testing.T) {
	const (
		orgA = "a0000000-0000-4000-8000-0000000000a0"
		orgB = "b0000000-0000-4000-8000-0000000000b0"
		proj = "a1000000-0000-4000-8000-0000000000a1"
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
		{"contributor", roles.Contributor, proj},
		{"pm", roles.ProjectManager, proj},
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
	orgOps := []string{"get-organization-permission-mode", "set-organization-permission-mode"}
	instOps := []string{"get-install-permission-mode", "set-install-permission-mode"}
	byID := map[string]server.RouteInfo{}
	for _, r := range router.Routes() {
		if strings.HasSuffix(r.OperationID, "-permission-mode") && (strings.Contains(r.OperationID, "organization") || strings.Contains(r.OperationID, "install")) {
			byID[r.OperationID] = r
		}
	}
	if len(byID) != 4 {
		t.Fatalf("%d tier mode routes, want 4: the control is broken", len(byID))
	}
	pin := map[string]server.Permission{
		orgOps[0]:  {Resource: server.OrganizationPermissionRules, Verb: server.Read},
		orgOps[1]:  {Resource: server.OrganizationPermissionRules, Verb: server.Create},
		instOps[0]: {Resource: server.InstallPermissionRules, Verb: server.Read},
		instOps[1]: {Resource: server.InstallPermissionRules, Verb: server.Create},
	}
	for id, r := range byID {
		if p := pin[id]; r.Permission.Resource != p.Resource || r.Permission.Verb != p.Verb {
			t.Errorf("%s needs %s: %s, want %s: %s", id, r.Permission.Resource, r.Permission.Verb, p.Resource, p.Verb)
		}
		if strings.Contains(id, "organization") != server.IsOrganizationScoped(r.Permission) {
			t.Errorf("%s organization scope is wrong", id)
		}
		if strings.Contains(id, "install") && (server.IsProjectScoped(r.Permission) || server.IsOrganizationScoped(r.Permission)) {
			t.Errorf("%s is not global", id)
		}
	}
	want := map[string][]string{
		"contributor": nil, "pm": nil, "org-manager": nil,
		"org-admin": orgOps, "org-owner": orgOps,
		"admin": instOps,
	}
	for sub, w := range want {
		got := []string{}
		for id, r := range byID {
			sc := db.Scope{}
			if server.IsOrganizationScoped(r.Permission) {
				sc = db.Scope{Organization: orgADomain}
			}
			ok, err := authz.Authorize(sub, sc, string(r.Permission.Resource), string(r.Permission.Verb))
			if err != nil {
				t.Fatal(err)
			}
			if ok {
				got = append(got, id)
			}
			// Never another organization's.
			if server.IsOrganizationScoped(r.Permission) && sub != "admin" {
				if ok, _ := authz.Authorize(sub, db.Scope{Organization: db.OrganizationDomain(uid(orgB))}, string(r.Permission.Resource), string(r.Permission.Verb)); ok {
					t.Errorf("%s may call %s in organization B", sub, id)
				}
			}
		}
		sort.Strings(got)
		w = append([]string{}, w...)
		sort.Strings(w)
		if strings.Join(got, ",") != strings.Join(w, ",") {
			t.Errorf("%s may call\n %v\nwant\n %v", sub, got, w)
		}
	}
}
