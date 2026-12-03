package db

import (
	"reflect"
	"testing"
)

// The binding side of blocking (IMM-2256), over the in-memory enforcer.

const (
	blkOrgA = "org:aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	blkOrgB = "org:bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	blkOrgC = "org:cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	blkProj = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
)

func blkEnforcer(t *testing.T, rules ...[3]string) *Enforcer {
	t.Helper()
	e, err := NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rules {
		if _, err := e.AddGroupingPolicy(r[0], r[1], r[2]); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func TestIsGlobalAdmin(t *testing.T) {
	t.Parallel()
	e := blkEnforcer(t,
		[3]string{"admin1", AdminRole, Global},
		[3]string{"owner1", OrganizationOwnerRole, blkOrgA},
		[3]string{"adminInOrg", AdminRole, blkOrgA}, // Admin bound in an organization is not the global Admin
	)
	for sub, want := range map[string]bool{"admin1": true, "owner1": false, "adminInOrg": false, "nobody": false} {
		got, err := IsGlobalAdmin(e, sub)
		if err != nil || got != want {
			t.Errorf("IsGlobalAdmin(%q) = %v, %v; want %v", sub, got, err, want)
		}
	}
	if _, err := IsGlobalAdmin(e, ""); err == nil {
		t.Error("IsGlobalAdmin of an empty subject succeeded, want an error")
	}
}

func TestSoleOwnerOrganizations(t *testing.T) {
	t.Parallel()
	e := blkEnforcer(t,
		// u1 is the only Owner of A and C, and one of two in B.
		[3]string{"u1", OrganizationOwnerRole, blkOrgA},
		[3]string{"u1", OrganizationOwnerRole, blkOrgB},
		[3]string{"u2", OrganizationOwnerRole, blkOrgB},
		[3]string{"u1", OrganizationOwnerRole, blkOrgC},
		// An Admin in A does not count as an Owner.
		[3]string{"u3", OrganizationAdminRole, blkOrgA},
		// u1 is only a Contributor in a project: not an Owner binding.
		[3]string{"u1", "Contributor", blkProj},
		// u4 holds Owner nowhere.
		[3]string{"u4", OrganizationAdminRole, blkOrgB},
	)
	got, err := SoleOwnerOrganizations(e, "u1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{blkOrgA, blkOrgC}; !reflect.DeepEqual(got, want) {
		t.Fatalf("sole Owner of %v, want %v", got, want)
	}
	if got, _ := SoleOwnerOrganizations(e, "u2", nil); len(got) != 0 {
		t.Errorf("u2 shares B with u1 and is the sole Owner of %v, want none", got)
	}
	if got, _ := SoleOwnerOrganizations(e, "u4", nil); len(got) != 0 {
		t.Errorf("u4 holds no Owner binding but is the sole Owner of %v", got)
	}

	// An Owner the caller says does not count (a blocked user) leaves u2 alone in B.
	got, err = SoleOwnerOrganizations(e, "u2", func(o string) bool { return o == "u1" })
	if err != nil || !reflect.DeepEqual(got, []string{blkOrgB}) {
		t.Fatalf("with u1 ignored, u2 is the sole Owner of %v, %v; want [%s]", got, err, blkOrgB)
	}
	// ignore never excuses the subject itself from being skipped.
	got, _ = SoleOwnerOrganizations(e, "u1", func(string) bool { return false })
	if !reflect.DeepEqual(got, []string{blkOrgA, blkOrgC}) {
		t.Fatalf("with nobody ignored, sole Owner of %v", got)
	}
	if _, err := SoleOwnerOrganizations(e, "", nil); err == nil {
		t.Error("an empty subject was accepted")
	}
}

func TestRemoveBindingsOf(t *testing.T) {
	t.Parallel()
	e := blkEnforcer(t,
		[3]string{"u1", OrganizationOwnerRole, blkOrgA},
		[3]string{"u1", "Contributor", blkProj},
		[3]string{"u1", "Manager", Global}, // a hand-written global binding goes too
		[3]string{"u2", OrganizationOwnerRole, blkOrgA},
	)
	removed, err := RemoveBindingsOf(e, "u1")
	if err != nil || !removed {
		t.Fatalf("RemoveBindingsOf(u1) = %v, %v; want true", removed, err)
	}
	if ok, _ := HasRoleBinding(e, "u1"); ok {
		t.Error("u1 still holds a binding")
	}
	if ok, _ := HasRoleBinding(e, "u2"); !ok {
		t.Error("u2's binding went with u1's")
	}
	if removed, err := RemoveBindingsOf(e, "u1"); err != nil || removed {
		t.Errorf("second RemoveBindingsOf = %v, %v; want false, nil", removed, err)
	}
	// An empty subject would be a wildcard to the policy; it must be refused
	// before it reaches it, and a role name too.
	for _, bad := range []string{"", " ", AdminRole, "token:x"} {
		if _, err := RemoveBindingsOf(e, bad); err == nil {
			t.Errorf("RemoveBindingsOf(%q) succeeded, want an error", bad)
		}
	}
	if ok, _ := HasRoleBinding(e, "u2"); !ok {
		t.Fatal("a refused removal still removed u2's binding")
	}
}
