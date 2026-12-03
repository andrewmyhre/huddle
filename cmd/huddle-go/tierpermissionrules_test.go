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

// TestTierPermissionRulePermissionMatrix (IMM-2906): who may call which of
// the tier rule routes, decided by the real route table, the real role
// definitions and a memory enforcer.
func TestTierPermissionRulePermissionMatrix(t *testing.T) {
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
	orgOps := []string{"list-organization-permission-rules", "create-organization-permission-rule", "delete-organization-permission-rule"}
	instOps := []string{"list-install-permission-rules", "create-install-permission-rule", "delete-install-permission-rule"}
	overrideOps := []string{"put-project-permission-rule-override", "delete-project-permission-rule-override"}
	cat := func(ls ...[]string) []string {
		var out []string
		for _, l := range ls {
			out = append(out, l...)
		}
		return out
	}
	// A Project Manager switches rules off and on; no role below the
	// organization Admin holds the organization routes.
	want := map[string][]string{
		"contributor": nil,
		"pm":          overrideOps,
		"org-manager": overrideOps,
		"org-admin":   cat(overrideOps, orgOps),
		"org-owner":   cat(overrideOps, orgOps),
		"admin":       instOps,
	}
	byID := map[string]server.RouteInfo{}
	for _, r := range router.Routes() {
		if strings.Contains(r.Path, "permission-rules") && (strings.Contains(r.OperationID, "organization-permission") || strings.Contains(r.OperationID, "install-permission") || strings.Contains(r.OperationID, "override")) {
			byID[r.OperationID] = r
		}
	}
	if len(byID) != 8 {
		t.Fatalf("%d tier rule routes, want 8: the control is broken", len(byID))
	}
	pin := map[string]struct {
		res  server.Resource
		verb server.Verb
	}{
		orgOps[0]: {server.OrganizationPermissionRules, server.Read}, orgOps[1]: {server.OrganizationPermissionRules, server.Create}, orgOps[2]: {server.OrganizationPermissionRules, server.Delete},
		instOps[0]: {server.InstallPermissionRules, server.Read}, instOps[1]: {server.InstallPermissionRules, server.Create}, instOps[2]: {server.InstallPermissionRules, server.Delete},
		overrideOps[0]: {server.PermissionRules, server.Delete}, overrideOps[1]: {server.PermissionRules, server.Delete},
	}
	for id, r := range byID {
		if p := pin[id]; r.Permission.Resource != p.res || r.Permission.Verb != p.verb {
			t.Errorf("%s needs %s: %s, want %s: %s", id, r.Permission.Resource, r.Permission.Verb, p.res, p.verb)
		}
		switch {
		case strings.Contains(id, "-organization-"):
			if !server.IsOrganizationScoped(r.Permission) {
				t.Errorf("%s is not organization scoped", id)
			}
		case strings.Contains(id, "-install-"):
			if server.IsProjectScoped(r.Permission) || server.IsOrganizationScoped(r.Permission) {
				t.Errorf("%s is not global", id)
			}
		default:
			if !server.IsProjectScoped(r.Permission) {
				t.Errorf("%s is not project scoped", id)
			}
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
		for id, r := range byID {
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
		if sub == "admin" {
			continue
		}
		for id, r := range byID {
			if ok, _ := authz.Authorize(sub, scopeOf(r.Permission, projB, orgB), string(r.Permission.Resource), string(r.Permission.Verb)); ok {
				t.Errorf("%s may call %s in project B or organization B", sub, id)
			}
		}
	}
	// The install tier is the global Admin's alone: an Owner of an
	// organization holds none of it, and the Admin holds none of the organization's.
	for _, v := range []server.Verb{server.Read, server.Create, server.Delete} {
		if ok, _ := authz.Authorize("org-owner", db.Scope{}, string(server.InstallPermissionRules), string(v)); ok {
			t.Errorf("an organization Owner holds InstallPermissionRules: %s globally", v)
		}
		if ok, _ := authz.Authorize("admin", db.Scope{Organization: orgADomain}, string(server.OrganizationPermissionRules), string(v)); ok {
			t.Errorf("the global Admin holds OrganizationPermissionRules: %s in an organization", v)
		}
	}
}

// No token allow-list, for any kind of token, holds an always-allow rule
// permission (IMM-2906): a token must not set rules for a tier or for itself.
func TestNoTokenAllowListHoldsAPermissionRulePermission(t *testing.T) {
	n := 0
	for _, scope := range []db.TokenScope{db.TokenScopeProject, db.TokenScopeOrganization, db.TokenScopeInstall, db.TokenScopeUser} {
		for _, p := range db.GrantableTokenPermissionsFor(scope) {
			n++
			if strings.Contains(p, "PermissionRules") {
				t.Errorf("the %s token allow-list holds %s", scope, p)
			}
		}
	}
	if n < 20 {
		t.Fatalf("only %d grantable permissions seen: the control is broken", n)
	}
}
