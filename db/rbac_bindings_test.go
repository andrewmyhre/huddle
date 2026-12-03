package db

import (
	"errors"
	"reflect"
	"testing"
)

// The organizations API's binding writes (IMM-2184), on the in-memory
// enforcer: no database.

const (
	subOrgAdminA = "300000000000000000001" // Organization Admin in A
	subOrgMgrA   = "300000000000000000002" // Organization Manager in A
	subAdmin     = "300000000000000000003" // Admin, global
	subUser      = "300000000000000000004" // the one being bound
	subOrgAdminB = "300000000000000000005" // Organization Admin in B
	subGlobalOA  = "300000000000000000006" // Organization Admin, bound globally
)

func bound(t *testing.T, e *Enforcer, sub, role, domain string) bool {
	t.Helper()
	ok, err := e.HasGroupingPolicy(sub, role, domain)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

// TestCheckGrantee: contract 2 of IMM-2183. An empty or blank grantee, a
// role name, and anything with the token prefix (a token's subject is the
// prefix and its id, its actor the prefix and its name) are refused; an
// OIDC sub is not.
func TestCheckGrantee(t *testing.T) {
	t.Parallel()
	for sub, want := range map[string]error{
		"":                           ErrEmptySubject,
		"   ":                        ErrEmptySubject,
		AdminRole:                    ErrSubjectIsRole,
		"Contributor":                ErrSubjectIsRole,
		OrganizationAdminRole:        ErrSubjectIsRole,
		AgentClientRole:              ErrSubjectIsRole,
		TokenSubjectPrefix + "a0b1":  ErrTokenSubject,
		TokenSubjectPrefix + "ci":    ErrTokenSubject,
		TokenSubjectPrefix:           ErrTokenSubject,
		"TOKEN:x":                    ErrTokenSubject,
		"Token:ci":                   ErrTokenSubject,
		"Admin ":                     ErrBadGrantee,
		" 100000000000000000001":     ErrBadGrantee,
		"100000000000000000001\n":    ErrBadGrantee,
		Global:                       ErrBadGrantee,
		"GLOBAL":                     ErrBadGrantee,
		"org:" + orgAID:              ErrBadGrantee,
		"ORG:x":                      ErrBadGrantee,
		projA1:                       ErrBadGrantee,
		"100000000000000000001":      nil,
		"tokens-are-not-a-prefix-of": nil,
		"global-ish":                 nil,
	} {
		if err := CheckGrantee(sub); !errors.Is(err, want) || (want == nil) != (err == nil) {
			t.Errorf("CheckGrantee(%q) = %v, want %v", sub, err, want)
		}
	}
}

// TestBind: an Organization Admin binds in its organization and its
// projects; never another organization's, never a role wider than its
// scope, never a role or token as grantee; and a plain refusal is
// ErrNotPermitted. Every refusal writes nothing.
func TestBind(t *testing.T) {
	t.Parallel()
	f := newOrgFixture(t)
	e := memEnforcer(t)
	for _, b := range [][3]string{
		{subOrgAdminA, OrganizationAdminRole, f.orgA},
		{subOrgMgrA, OrganizationManagerRole, f.orgA},
		{subAdmin, AdminRole, Global},
		{subOrgAdminB, OrganizationAdminRole, f.orgB},
	} {
		if _, err := e.AddGroupingPolicy(b[0], b[1], b[2]); err != nil {
			t.Fatal(err)
		}
	}
	before, _ := e.GetGroupingPolicy()

	refusals := []struct {
		name          string
		granter       string
		scope         Scope
		grantee, role string
		want          error
	}{
		{"no organization", subAdmin, Scope{Project: projA1}, subUser, "Contributor", ErrNoOrganization},
		{"global scope", subAdmin, f.glob, subUser, "Contributor", ErrNoOrganization},
		{"empty grantee", subOrgAdminA, f.onlyA, "", "Contributor", ErrEmptySubject},
		{"role as grantee", subOrgAdminA, f.onlyA, AdminRole, "Contributor", ErrSubjectIsRole},
		{"token as grantee", subOrgAdminA, f.onlyA, TokenSubjectPrefix + "x", "Contributor", ErrTokenSubject},
		{"token role", subOrgAdminA, f.inA1, subUser, AgentClientRole, ErrNotGrantable},
		{"not a role", subOrgAdminA, f.onlyA, subUser, "Root", ErrNotGrantable},
		{"the removed Manager role", subOrgAdminA, f.onlyA, subUser, "Manager", ErrNotGrantable},
		{"Admin in an organization", subAdmin, f.onlyA, subUser, AdminRole, ErrScopeTooNarrow},
		{"organization role in a project", subOrgAdminA, f.inA1, subUser, OrganizationManagerRole, ErrScopeTooNarrow},
		{"another organization", subOrgAdminA, f.onlyB, subUser, "Contributor", ErrNotPermitted},
		{"another organization's project", subOrgAdminA, f.inB1, subUser, "Contributor", ErrNotPermitted},
		{"no RoleBindings: Create", subOrgMgrA, f.onlyA, subUser, "Contributor", ErrNotPermitted},
		{"unbound granter", subUser, f.onlyA, subUser, "Contributor", ErrNotPermitted},
	}
	for _, c := range refusals {
		added, err := Bind(e, c.granter, c.scope, c.grantee, c.role)
		if added || !errors.Is(err, c.want) {
			t.Errorf("%s: Bind = %v, %v; want %v", c.name, added, err, c.want)
		}
	}
	if after, _ := e.GetGroupingPolicy(); !reflect.DeepEqual(before, after) {
		t.Fatalf("a refused Bind wrote a binding: %v", after)
	}

	for _, c := range []struct {
		scope  Scope
		role   string
		domain string
	}{
		{f.onlyA, OrganizationAdminRole, f.orgA},
		{f.onlyA, "Project Manager", f.orgA},
		{f.inA1, "Contributor", projA1},
		{f.inA2, "Secrets Manager", projA2},
	} {
		added, err := Bind(e, subOrgAdminA, c.scope, subUser, c.role)
		if err != nil || !added {
			t.Errorf("Bind(%s in %+v) = %v, %v; want added", c.role, c.scope, added, err)
		}
		if !bound(t, e, subUser, c.role, c.domain) {
			t.Errorf("Bind(%s in %+v) did not write it in %s", c.role, c.scope, c.domain)
		}
	}
	if added, err := Bind(e, subOrgAdminA, f.inA1, subUser, "Contributor"); err != nil || added {
		t.Errorf("Bind again = %v, %v; want not added, no error", added, err)
	}
}

// TestUnbind: contracts 3 and 4 of IMM-2183. Removing needs RoleBindings:
// Delete in the scope (not CanGrant), and only ever touches the scope's own
// domain: an Organization Admin naming a global binding, or another
// organization's, removes nothing.
func TestUnbind(t *testing.T) {
	t.Parallel()
	f := newOrgFixture(t)
	e := memEnforcer(t)
	for _, b := range [][3]string{
		{subOrgAdminA, OrganizationAdminRole, f.orgA},
		{subOrgMgrA, OrganizationManagerRole, f.orgA},
		{subAdmin, AdminRole, Global},
		{subOrgAdminB, OrganizationAdminRole, f.orgB},
		{subUser, "Contributor", projA1},
		{subUser, "Contributor", projB1},
		{subUser, "Manager", Global},
		{subUser, "Project Manager", f.orgB},
	} {
		if _, err := e.AddGroupingPolicy(b[0], b[1], b[2]); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name    string
		remover string
		scope   Scope
		role    string
		want    error
	}{
		{"no organization", subAdmin, Scope{Project: projA1}, "Contributor", ErrNoOrganization},
		{"global scope", subAdmin, f.glob, "Manager", ErrNoOrganization},
		{"organization manager", subOrgMgrA, f.inA1, "Contributor", ErrNotPermitted},
		{"another organization's project", subOrgAdminA, f.inB1, "Contributor", ErrNotPermitted},
		{"another organization", subOrgAdminA, f.onlyB, "Project Manager", ErrNotPermitted},
	} {
		removed, err := Unbind(e, c.remover, c.scope, subUser, c.role)
		if removed || !errors.Is(err, c.want) {
			t.Errorf("%s: Unbind = %v, %v; want %v", c.name, removed, err, c.want)
		}
	}
	// Naming the global Manager binding from A's own scopes finds nothing
	// to remove: the domain is A's or its project's, never global.
	for _, s := range []Scope{f.onlyA, f.inA1} {
		if removed, err := Unbind(e, subOrgAdminA, s, subUser, "Manager"); err != nil || removed {
			t.Errorf("Unbind Manager in %+v = %v, %v; want nothing removed", s, removed, err)
		}
	}
	for _, b := range [][3]string{
		{subUser, "Manager", Global},
		{subUser, "Contributor", projB1},
		{subUser, "Project Manager", f.orgB},
		{subUser, "Contributor", projA1},
	} {
		if !bound(t, e, b[0], b[1], b[2]) {
			t.Fatalf("a refused Unbind removed %v", b)
		}
	}
	// An Organization Admin removes its own project's binding, and may
	// remove a binding it could not grant (another Organization Admin).
	if removed, err := Unbind(e, subOrgAdminA, f.inA1, subUser, "Contributor"); err != nil || !removed {
		t.Errorf("Unbind Contributor in A1 = %v, %v; want removed", removed, err)
	}
	if bound(t, e, subUser, "Contributor", projA1) {
		t.Error("Contributor in A1 still bound")
	}
	if removed, err := Unbind(e, subOrgAdminA, f.onlyA, subOrgMgrA, OrganizationManagerRole); err != nil || !removed {
		t.Errorf("Unbind Organization Manager in A = %v, %v; want removed", removed, err)
	}
	if removed, err := Unbind(e, subOrgAdminA, f.onlyA, subUser, "Contributor"); err != nil || removed {
		t.Errorf("Unbind of a binding that is not there = %v, %v; want false, nil", removed, err)
	}
	// A global Admin that is not a member of B removes nothing there
	// (IMM-2254): it holds no RoleBindings: Delete outside organizations it
	// is bound in.
	if removed, err := Unbind(e, subAdmin, f.onlyB, subUser, "Project Manager"); removed || !errors.Is(err, ErrNotPermitted) {
		t.Errorf("a non-member Admin Unbind in B = %v, %v; want false, ErrNotPermitted", removed, err)
	}
	if removed, err := Unbind(e, subOrgAdminB, f.onlyB, subUser, "Project Manager"); err != nil || !removed {
		t.Errorf("B's Organization Admin Unbind in B = %v, %v; want removed", removed, err)
	}
}

// TestBindingsIn: the bindings of the named domains only, sorted, and
// never a global listing.
func TestBindingsIn(t *testing.T) {
	t.Parallel()
	f := newOrgFixture(t)
	e := memEnforcer(t)
	for _, b := range [][3]string{
		{"u2", "Contributor", projA1},
		{"u1", OrganizationAdminRole, f.orgA},
		{"u1", "Contributor", projA1},
		{"u3", "Manager", Global},
		{"u4", "Contributor", projB1},
		{"u5", OrganizationAdminRole, f.orgB},
	} {
		if _, err := e.AddGroupingPolicy(b[0], b[1], b[2]); err != nil {
			t.Fatal(err)
		}
	}
	got, err := BindingsIn(e, []string{f.orgA, projA1, projA2})
	if err != nil {
		t.Fatal(err)
	}
	want := []DomainBinding{
		{"u1", "Contributor", projA1},
		{"u2", "Contributor", projA1},
		{"u1", OrganizationAdminRole, f.orgA},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("BindingsIn(A) = %v, want %v", got, want)
	}
	for _, bad := range []string{Global, ""} {
		if _, err := BindingsIn(e, []string{f.orgA, bad}); !errors.Is(err, ErrGlobalDomain) {
			t.Errorf("BindingsIn with %q = %v, want ErrGlobalDomain", bad, err)
		}
	}
	if got, err := BindingsIn(e, nil); err != nil || got == nil || len(got) != 0 {
		t.Errorf("BindingsIn(nil) = %#v, %v; want an empty, non-nil list", got, err)
	}
}

// TestRemoveOrganizationBindings: contract 5 of IMM-2183. Deleting an
// organization drops every binding in its domain, so a member can no
// longer sign in on it, and nothing else; it refuses anything that is not
// an organization's domain.
func TestRemoveOrganizationBindings(t *testing.T) {
	t.Parallel()
	f := newOrgFixture(t)
	e := memEnforcer(t)
	for _, b := range [][3]string{
		{"u1", OrganizationAdminRole, f.orgA},
		{"u2", "Contributor", projA1},
		{"u3", OrganizationAdminRole, f.orgB},
		{"u4", "Manager", Global},
	} {
		if _, err := e.AddGroupingPolicy(b[0], b[1], b[2]); err != nil {
			t.Fatal(err)
		}
	}
	if err := RemoveOrganizationBindings(e, f.orgA); err != nil {
		t.Fatal(err)
	}
	if ok, err := HasRoleBinding(e, "u1"); err != nil || ok {
		t.Errorf("u1 after deleting A: HasRoleBinding = %v, %v; want false", ok, err)
	}
	for _, sub := range []string{"u2", "u3", "u4"} {
		if ok, _ := HasRoleBinding(e, sub); !ok {
			t.Errorf("%s lost its binding", sub)
		}
	}
	for _, bad := range []string{Global, "", projA1, "org:"} {
		if err := RemoveOrganizationBindings(e, bad); !errors.Is(err, ErrBadScope) {
			t.Errorf("RemoveOrganizationBindings(%q) = %v, want ErrBadScope", bad, err)
		}
	}
	if ok, _ := HasRoleBinding(e, "u4"); !ok {
		t.Error("a refused call removed the global binding")
	}
}

// TestUnbindLastOrganizationOwner (IMM-2241): nobody removes an
// organization's last Organization Owner binding, a global Admin included;
// the refusal leaves it bound. An Owner may remove another Owner, and itself
// while another is left. The rule is for the organization's own domain, and
// the old last-Organization-Admin rule is gone: the last Organization Admin
// can be removed, and an organization with an Owner and no Organization
// Admin is fine.
func TestUnbindLastOrganizationOwner(t *testing.T) {
	t.Parallel()
	f := newOrgFixture(t)
	e := memEnforcer(t)
	for _, b := range [][3]string{
		{subOrgAdminA, OrganizationOwnerRole, f.orgA},
		{subOrgAdminB, OrganizationOwnerRole, f.orgA},
		{subAdmin, AdminRole, Global},
		{subGlobalOA, OrganizationAdminRole, Global},
		{subUser, OrganizationAdminRole, f.orgA},
		{subUser, OrganizationOwnerRole, projA1},
	} {
		if _, err := e.AddGroupingPolicy(b[0], b[1], b[2]); err != nil {
			t.Fatal(err)
		}
	}
	step := func(name, remover, grantee string, scope Scope, wantRemoved bool, want error) {
		t.Helper()
		removed, err := Unbind(e, remover, scope, grantee, OrganizationOwnerRole)
		if removed != wantRemoved || !errors.Is(err, want) || (want == nil) != (err == nil) {
			t.Errorf("%s: Unbind = %v, %v; want %v, %v", name, removed, err, wantRemoved, want)
		}
	}
	step("a stray Owner binding in a project", subOrgAdminA, subUser, f.inA1, true, nil)
	step("a peer Owner removes the other", subOrgAdminA, subOrgAdminB, f.onlyA, true, nil)
	step("the last one removes itself", subOrgAdminA, subOrgAdminA, f.onlyA, false, ErrLastOrganizationOwner)
	step("a global Admin that is not a member removes the last", subAdmin, subOrgAdminA, f.onlyA, false, ErrNotPermitted)
	if !bound(t, e, subOrgAdminA, OrganizationOwnerRole, f.orgA) {
		t.Fatal("a refused removal of the last Owner removed it")
	}
	if _, err := e.AddGroupingPolicy(subOrgAdminB, OrganizationOwnerRole, f.orgA); err != nil {
		t.Fatal(err)
	}
	step("one of two removes itself", subOrgAdminA, subOrgAdminA, f.onlyA, true, nil)
	step("the one left removes itself", subOrgAdminB, subOrgAdminB, f.onlyA, false, ErrLastOrganizationOwner)
	step("a global Admin that is not a member removes the last, again", subAdmin, subOrgAdminB, f.onlyA, false, ErrNotPermitted)
	step("an Owner of another organization", subOrgAdminA, subOrgAdminB, f.onlyB, false, ErrNotPermitted)
	// A global Organization Admin holds RoleBindings: Delete in A but
	// could not grant Owner: refused for that, before the count.
	step("a global Organization Admin removes the last", subGlobalOA, subOrgAdminB, f.onlyA, false, ErrNotPermitted)
	if !bound(t, e, subOrgAdminB, OrganizationOwnerRole, f.orgA) {
		t.Error("the last Owner binding is gone")
	}
	// The last Organization Admin may go: the Owner remains.
	if removed, err := Unbind(e, subOrgAdminB, f.onlyA, subUser, OrganizationAdminRole); err != nil || !removed {
		t.Errorf("an Owner removes the last Organization Admin = %v, %v; want removed", removed, err)
	}
	// The count is per organization: B's Owner does not count for A.
	if _, err := e.AddGroupingPolicy(subUser, OrganizationOwnerRole, f.orgB); err != nil {
		t.Fatal(err)
	}
	step("another organization's Owner does not count", subOrgAdminB, subOrgAdminB, f.onlyA, false, ErrLastOrganizationOwner)
	// A binding that is not there is not found, whatever the count.
	step("no such binding", subOrgAdminB, subOrgAdminA, f.onlyA, false, nil)
}

// TestUnbindNeedsCanGrant (IMM-2241): removing a binding needs CanGrant on
// its role as well as RoleBindings: Delete, so nobody removes a role they
// could not grant.
func TestUnbindNeedsCanGrant(t *testing.T) {
	t.Parallel()
	f := newOrgFixture(t)
	const (
		owner = "300000000000000000011"
		oa    = "300000000000000000012" // Organization Admin alone
		oaPM  = "300000000000000000013" // Organization Admin and Provider Manager
		pm    = "300000000000000000014" // Provider Manager alone
		other = "300000000000000000015" // a second Owner, so the last-Owner rule is not in play
	)
	setup := func() *Enforcer {
		e := memEnforcer(t)
		for _, b := range [][3]string{
			{owner, OrganizationOwnerRole, f.orgA},
			{other, OrganizationOwnerRole, f.orgA},
			{oa, OrganizationAdminRole, f.orgA},
			{oaPM, OrganizationAdminRole, f.orgA},
			{oaPM, ProviderManagerRole, f.orgA},
			{pm, ProviderManagerRole, f.orgA},
			{subAdmin, AdminRole, Global},
			{subUser, ProviderManagerRole, f.orgA},
			{subUser, OrganizationAdminRole, f.orgA},
			{subUser, OrganizationManagerRole, f.orgA},
			{subUser, "Contributor", projA1},
		} {
			if _, err := e.AddGroupingPolicy(b[0], b[1], b[2]); err != nil {
				t.Fatal(err)
			}
		}
		return e
	}
	for _, c := range []struct {
		name    string
		remover string
		scope   Scope
		grantee string
		role    string
		want    error
	}{
		{"Organization Admin alone, Owner", oa, f.onlyA, other, OrganizationOwnerRole, ErrNotPermitted},
		{"Organization Admin alone, Provider Manager", oa, f.onlyA, pm, ProviderManagerRole, ErrNotPermitted},
		{"Organization Admin and Provider Manager, Owner", oaPM, f.onlyA, other, OrganizationOwnerRole, ErrNotPermitted},
		{"Provider Manager alone, anything", pm, f.onlyA, subUser, OrganizationManagerRole, ErrNotPermitted},
		{"Organization Admin alone, Organization Admin", oa, f.onlyA, subUser, OrganizationAdminRole, nil},
		{"Organization Admin alone, Organization Manager", oa, f.onlyA, subUser, OrganizationManagerRole, nil},
		{"Organization Admin alone, a project role", oa, f.inA1, subUser, "Contributor", nil},
		{"Organization Admin and Provider Manager, Provider Manager", oaPM, f.onlyA, pm, ProviderManagerRole, nil},
		{"Owner, Owner", owner, f.onlyA, other, OrganizationOwnerRole, nil},
		{"Owner, Provider Manager", owner, f.onlyA, subUser, ProviderManagerRole, nil},
		{"Owner, Organization Admin", owner, f.onlyA, subUser, OrganizationAdminRole, nil},
		{"Owner removes itself, another left", owner, f.onlyA, owner, OrganizationOwnerRole, nil},
		{"global Admin, not a member, Provider Manager", subAdmin, f.onlyA, subUser, ProviderManagerRole, ErrNotPermitted},
	} {
		e := setup()
		removed, err := Unbind(e, c.remover, c.scope, c.grantee, c.role)
		if c.want == nil {
			if err != nil || !removed || bound(t, e, c.grantee, c.role, GrantDomain(c.scope)) {
				t.Errorf("%s: Unbind = %v, %v; want removed", c.name, removed, err)
			}
			continue
		}
		if removed || !errors.Is(err, c.want) || !bound(t, e, c.grantee, c.role, GrantDomain(c.scope)) {
			t.Errorf("%s: Unbind = %v, %v; want %v and the binding left", c.name, removed, err, c.want)
		}
	}
}

// TestUnbindStrayBinding (IMM-2241): a binding CanGrant calls too narrow for
// its role (an organization role bound in a project) could never have been
// made, so only the scope-width check is skipped when it is removed. The
// remover must still hold every permission of the role: an Organization Admin
// cannot remove a stray Owner or Provider Manager, an Owner can, and
// RoleBindings: Delete is still needed.
func TestUnbindStrayBinding(t *testing.T) {
	t.Parallel()
	f := newOrgFixture(t)
	const owner = "300000000000000000021"
	for _, c := range []struct {
		name    string
		remover string
		role    string
		want    error
	}{
		{"Owner removes a stray Owner", owner, OrganizationOwnerRole, nil},
		{"Owner removes a stray Provider Manager", owner, ProviderManagerRole, nil},
		{"Organization Admin removes a stray Organization Admin", subOrgAdminA, OrganizationAdminRole, nil},
		{"Organization Admin cannot remove a stray Owner", subOrgAdminA, OrganizationOwnerRole, ErrNotPermitted},
		{"Organization Admin cannot remove a stray Provider Manager", subOrgAdminA, ProviderManagerRole, ErrNotPermitted},
		{"no RoleBindings: Delete", subOrgMgrA, OrganizationManagerRole, ErrNotPermitted},
	} {
		e := memEnforcer(t)
		for _, b := range [][3]string{
			{subOrgAdminA, OrganizationAdminRole, f.orgA},
			{subOrgMgrA, OrganizationManagerRole, f.orgA},
			{owner, OrganizationOwnerRole, f.orgA},
			{subUser, c.role, projA1},
		} {
			if _, err := e.AddGroupingPolicy(b[0], b[1], b[2]); err != nil {
				t.Fatal(err)
			}
		}
		removed, err := Unbind(e, c.remover, f.inA1, subUser, c.role)
		stillBound := bound(t, e, subUser, c.role, projA1)
		if c.want == nil && (err != nil || !removed || stillBound) ||
			c.want != nil && (removed || !errors.Is(err, c.want) || !stillBound) {
			t.Errorf("%s: Unbind = %v, %v (still bound %v); want %v", c.name, removed, err, stillBound, c.want)
		}
	}
}

// TestRevoke: removes the named binding with no permission check, and
// never in the global domain.
func TestRevoke(t *testing.T) {
	t.Parallel()
	f := newOrgFixture(t)
	e := memEnforcer(t)
	for _, b := range [][3]string{{subUser, "Contributor", f.orgA}, {subUser, "Manager", Global}} {
		if _, err := e.AddGroupingPolicy(b[0], b[1], b[2]); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{"", Global} {
		if err := Revoke(e, subUser, "Manager", d); !errors.Is(err, ErrGlobalDomain) {
			t.Errorf("Revoke in %q = %v, want ErrGlobalDomain", d, err)
		}
	}
	if !bound(t, e, subUser, "Manager", Global) {
		t.Fatal("a refused Revoke removed the global binding")
	}
	if err := Revoke(e, subUser, "Contributor", f.orgA); err != nil || bound(t, e, subUser, "Contributor", f.orgA) {
		t.Errorf("Revoke in A = %v, still bound %v", err, bound(t, e, subUser, "Contributor", f.orgA))
	}
}

// IMM-2607: SubjectsIn is every subject bound in the project's domain, its
// organization's or global, once each and sorted, and nobody bound only in
// another project or organization.
func TestSubjectsIn(t *testing.T) {
	t.Parallel()
	f := newOrgFixture(t)
	e := memEnforcer(t)
	for _, b := range [][3]string{
		{"u2", "Contributor", projA1},
		{"u1", OrganizationAdminRole, f.orgA},
		{"u1", "Contributor", projA1},
		{"u3", "Manager", Global},
		{"u4", "Contributor", projA2},
		{"u5", OrganizationAdminRole, f.orgB},
	} {
		if _, err := e.AddGroupingPolicy(b[0], b[1], b[2]); err != nil {
			t.Fatal(err)
		}
	}
	got, err := SubjectsIn(e, Scope{Project: projA1, Organization: f.orgA})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"u1", "u2", "u3"}; !reflect.DeepEqual(got, want) {
		t.Errorf("SubjectsIn = %v, want %v", got, want)
	}
	if _, err := SubjectsIn(e, Scope{Project: f.orgA}); !errors.Is(err, ErrBadScope) {
		t.Errorf("SubjectsIn with an organization as the project = %v, want ErrBadScope", err)
	}
}
