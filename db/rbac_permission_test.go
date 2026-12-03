package db_test

import (
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/server"
)

// TestRolePermissionsAreServerPermissions proves every permission a role
// grants is one a route can declare, so a route's server.Permission and the
// enforcer's policy use the same strings. It is an external test package so
// server may later import db without a cycle.
func TestRolePermissionsAreServerPermissions(t *testing.T) {
	t.Parallel()
	for role, perms := range db.RolePermissions() {
		if len(perms) == 0 {
			t.Errorf("role %q grants nothing", role)
		}
		for _, p := range perms {
			res, verb, ok := strings.Cut(p, ": ")
			if !ok {
				t.Errorf("%s: malformed permission %q", role, p)
				continue
			}
			perm := server.Permission{Resource: server.Resource(res), Verb: server.Verb(verb)}
			if err := perm.Validate(); err != nil {
				t.Errorf("%s: %s: %v", role, p, err)
			}
		}
	}
}

// TestAdminGrantsHarnessLabRun pins the lab permission (IMM-2240):
// Provider Manager and Organization Owner (which inherits Provider Manager)
// grant HarnessLab: Run, and no other role may pick it up through
// inheritance. In particular Organization Admin does not, and the global
// Admin no longer does (IMM-2254).
func TestAdminGrantsHarnessLabRun(t *testing.T) {
	t.Parallel()
	const want = "HarnessLab: Run"
	grants := func(role string) bool {
		for _, p := range db.RolePermissions()[role] {
			if p == want {
				return true
			}
		}
		return false
	}
	if !grants(db.ProviderManagerRole) {
		t.Fatalf("%s does not grant %s: %v", db.ProviderManagerRole, want, db.RolePermissions()[db.ProviderManagerRole])
	}
	allowed := map[string]bool{db.ProviderManagerRole: true, db.OrganizationOwnerRole: true}
	for role, perms := range db.RolePermissions() {
		if got := grants(role); got != allowed[role] {
			t.Errorf("role %q grants %s = %v, want %v: %v", role, want, got, allowed[role], perms)
		}
	}
}
