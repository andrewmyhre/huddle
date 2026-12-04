package db

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// hasPerm reports whether perms grants action on resource.
func hasPerm(perms []permission, resource, action string) bool {
	for _, p := range perms {
		if p.resource == resource && p.action == action {
			return true
		}
	}
	return false
}

func sorted(s []string) []string {
	c := append([]string(nil), s...)
	sort.Strings(c)
	return c
}

// goldenBefore is roles/testdata/before.json: the p rules db wrote for the
// role graph while it was defined in this package (IMM-2284).
type goldenBefore struct {
	Permissions map[string][]string `json:"permissions"`
	Policies    []string            `json:"policies"`
}

func loadGolden(t *testing.T) goldenBefore {
	t.Helper()
	b, err := os.ReadFile("../roles/testdata/before.json")
	if err != nil {
		t.Fatal(err)
	}
	var g goldenBefore
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

// TestPoliciesUnchanged proves the p rules the enforcer writes into
// casbin_rule from the roles package are exactly the ones the old in-package
// table wrote: same roles, resources, verbs and domain, nothing added and
// nothing lost. The role graph's docs check is roles.TestRolesMatchDocs.
func TestPoliciesUnchanged(t *testing.T) {
	t.Parallel()
	g := loadGolden(t)
	if len(g.Policies) != 371 {
		t.Fatalf("golden has %d p rules, want 371; the control is broken", len(g.Policies))
	}
	var got []string
	for _, r := range wantedPolicies() {
		got = append(got, strings.Join(r, "|"))
	}
	sort.Strings(got)
	if !reflect.DeepEqual(got, g.Policies) {
		t.Errorf("p rules changed: %d now, %d before", len(got), len(g.Policies))
		have := map[string]bool{}
		for _, p := range g.Policies {
			have[p] = true
		}
		for _, p := range got {
			if !have[p] {
				t.Errorf("new rule %s", p)
			}
			delete(have, p)
		}
		for p := range have {
			t.Errorf("lost rule %s", p)
		}
	}
	if !reflect.DeepEqual(RolePermissions(), g.Permissions) {
		t.Error("RolePermissions() differs from the golden permission sets")
	}
}

// TestStoredPoliciesMatchTheGolden (IMM-2285 review): TestPoliciesUnchanged
// compares the golden file with wantedPolicies(), this package's own idea of
// the rules. This compares it with what core's enforcer really holds: the p
// rules it reconciled into casbin_rule and loaded back, read through
// GetPolicy on a real (Postgres-backed) enforcer and again after a reload
// from the table, and on the in-memory one.
func TestStoredPoliciesMatchTheGolden(t *testing.T) {
	t.Parallel()
	g := loadGolden(t)
	if len(g.Policies) != 371 {
		t.Fatalf("golden has %d p rules, want 371; the control is broken", len(g.Policies))
	}
	read := func(e *Enforcer) []string {
		t.Helper()
		rules, err := e.GetPolicy()
		if err != nil {
			t.Fatalf("GetPolicy: %v", err)
		}
		var out []string
		for _, r := range rules {
			out = append(out, strings.Join(r, "|"))
		}
		sort.Strings(out)
		return out
	}
	pool, _ := testAdapter(t)
	real := mustEnforcer(t, pool, "")
	for name, got := range map[string][]string{
		"real enforcer":           read(real),
		"memory enforcer":         read(memEnforcer(t)),
		"real, reloaded from sql": func() []string { _ = real.LoadPolicy(); return read(real) }(),
		"a second real one":       read(mustEnforcer(t, pool, "")),
	} {
		if !reflect.DeepEqual(got, g.Policies) {
			t.Errorf("%s holds %d p rules, the golden file %d, and they differ", name, len(got), len(g.Policies))
		}
	}
}

// TestFlatten pins inheritance per edge of the graph, and that a role does
// not reach up or across it.
func TestFlatten(t *testing.T) {
	t.Parallel()
	cases := []struct {
		role, resource, verb string
		want                 bool
	}{
		{"Contributor", "Projects", "Read", true},
		{"Contributor", "Secrets", "Create", false},
		{"Contributor", "UserInvitation", "Create", false},
		{"Secrets Manager", "Secrets", "Delete", true},
		{"Secrets Manager", "Projects", "Read", false},
		{"Project Manager", "Projects", "Read", true},         // from Contributor
		{"Project Manager", "Secrets", "Patch", true},         // from Secrets Manager
		{"Project Manager", "UserInvitation", "Delete", true}, // own
		{"Project Manager", "Projects", "Create", false},
		{"Workflow Manager", "WorkflowLink", "Create", true},
		{"Organization Owner", "WorkflowLink", "Create", true}, // inherits Workflow Manager (IMM-2254)
		{"Organization Admin", "WorkflowLink", "Create", false},
		{"Workflow Manager", "AgentMessages", "Create", false},
		{"Workflow Manager", "Workflows", "Run", false},
		{"Organization Manager", "UserInvitation", "Create", true}, // from Project Manager
		{"Organization Manager", "Secrets", "Create", true},        // via Project Manager
		{"Organization Manager", "Projects", "Delete", true},       // own
		{"Organization Manager", "Workflows", "Create", false},     // not a Workflow Manager
		{"Organization Manager", "Users", "Read", false},
		// IMM-2254: Admin operates and inherits nothing.
		{"Admin", "Workflows", "Create", false},
		{"Admin", "Projects", "Delete", false},
		{"Admin", "Providers", "Delete", false},
		{"Admin", "AccessReviews", "Create", true},
		{"Admin", "Organizations", "Read", true},
		{"Admin", "Organizations", "Patch", false},
		{"Admin", "Secrets", "Read", false}, // no role reads secret values
		// IMM-2240: Provider Manager is narrow, Organization Owner is
		// Organization Admin plus Provider Manager plus its own delete.
		{"Provider Manager", "Providers", "Create", true},
		{"Provider Manager", "HarnessLab", "Run", true},
		{"Provider Manager", "Projects", "Read", false},
		{"Provider Manager", "RoleBindings", "Create", false},
		{"Provider Manager", "Organizations", "Read", false},
		{"Organization Manager", "Providers", "Read", true},
		{"Organization Manager", "Providers", "Create", false},
		{"Organization Manager", "HarnessLab", "Run", false},
		{"Organization Admin", "Providers", "Read", true},       // via Organization Manager
		{"Organization Admin", "Providers", "Patch", false},     // does not inherit Provider Manager
		{"Organization Admin", "HarnessLab", "Run", false},      // likewise
		{"Organization Owner", "Providers", "Delete", true},     // from Provider Manager
		{"Organization Owner", "HarnessLab", "Run", true},       // from Provider Manager
		{"Organization Owner", "RoleBindings", "Create", true},  // from Organization Admin
		{"Organization Owner", "Projects", "Delete", true},      // via Organization Admin
		{"Organization Owner", "Organizations", "Delete", true}, // own
		{"Organization Owner", "Organizations", "Create", false},
		{"Organization Owner", "Users", "Read", false},
		// IMM-2252: the Admin alone counts sessions it may not read.
		{"Admin", "ActivityCounts", "Read", true},
		{"Organization Owner", "ActivityCounts", "Read", false},
		{"Organization Admin", "ActivityCounts", "Read", false},
		{"Provider Manager", "ActivityCounts", "Read", false},
		{"Workflow Manager", "ActivityCounts", "Read", false},
		{"Contributor", "ActivityCounts", "Read", false},
	}
	for _, c := range cases {
		if got := hasPerm(flatten(c.role), c.resource, c.verb); got != c.want {
			t.Errorf("%s has %s: %s = %v, want %v", c.role, c.resource, c.verb, got, c.want)
		}
	}
}

func mustEnforcer(t *testing.T, pool *pgxpool.Pool, adminSub string) *Enforcer {
	t.Helper()
	e, err := NewEnforcer(context.Background(), pool, adminSub)
	if err != nil {
		t.Fatalf("NewEnforcer(%q): %v", adminSub, err)
	}
	return e
}

func bind(t *testing.T, e *Enforcer, sub, role, dom string) {
	t.Helper()
	if _, err := e.AddGroupingPolicy(sub, role, dom); err != nil {
		t.Fatalf("bind %s to %s in %s: %v", sub, role, dom, err)
	}
}

func wantAuth(t *testing.T, e *Enforcer, sub, proj, obj, act string, want bool) {
	t.Helper()
	ok, err := Authorize(e, sub, proj, obj, act)
	if err != nil {
		t.Errorf("Authorize(%s, %s, %s, %s): %v", sub, proj, obj, act, err)
		return
	}
	if ok != want {
		t.Errorf("Authorize(%s, %s, %s, %s) = %v, want %v", sub, proj, obj, act, ok, want)
	}
}

func casbinRows(t *testing.T, pool *pgxpool.Pool) (p, g int) {
	t.Helper()
	err := pool.QueryRow(context.Background(),
		`SELECT count(*) FILTER (WHERE ptype = 'p'), count(*) FILTER (WHERE ptype = 'g') FROM casbin_rule`).Scan(&p, &g)
	if err != nil {
		t.Fatalf("count casbin_rule: %v", err)
	}
	return p, g
}

// TestRBACScoping proves a project binding applies only in its own project.
func TestRBACScoping(t *testing.T) {
	t.Parallel()
	pool, _ := testAdapter(t)
	e := mustEnforcer(t, pool, "")
	bind(t, e, "alice", "Contributor", "proj-1")
	bind(t, e, "bob", "Contributor", "proj-2")

	wantAuth(t, e, "alice", "proj-1", "AgentConversations", "Read", true)
	wantAuth(t, e, "alice", "proj-2", "AgentConversations", "Read", false)
	wantAuth(t, e, "alice", Global, "AgentConversations", "Read", false)
	wantAuth(t, e, "bob", "proj-2", "AgentConversations", "Read", true)
	wantAuth(t, e, "bob", "proj-1", "AgentConversations", "Read", false)
}

// TestRBACGlobalBinding proves a stored global binding of an ordinary role
// grants nothing in any project (IMM-2254): only Admin grants globally.
func TestRBACGlobalBinding(t *testing.T) {
	t.Parallel()
	pool, _ := testAdapter(t)
	e := mustEnforcer(t, pool, "")
	bind(t, e, "erin", "Contributor", Global)
	for _, proj := range []string{"proj-1", "proj-2", Global} {
		wantAuth(t, e, "erin", proj, "ProjectFiles", "Patch", false)
		wantAuth(t, e, "erin", proj, "Secrets", "Create", false)
	}
}

// TestRBACInheritance proves a bound user draws inherited permissions, but
// only in the project they are bound in.
func TestRBACInheritance(t *testing.T) {
	t.Parallel()
	pool, _ := testAdapter(t)
	e := mustEnforcer(t, pool, "")
	bind(t, e, "carol", "Project Manager", "proj-9")

	wantAuth(t, e, "carol", "proj-9", "Requests", "Patch", true)        // Contributor
	wantAuth(t, e, "carol", "proj-9", "Secrets", "Delete", true)        // Secrets Manager
	wantAuth(t, e, "carol", "proj-9", "UserInvitation", "Create", true) // own
	wantAuth(t, e, "carol", "proj-9", "Projects", "Create", false)      // Manager's
	wantAuth(t, e, "carol", "proj-8", "Requests", "Patch", false)
}

// TestRBACDefaultDeny proves an unbound user, an unknown resource and an
// unknown verb are all denied.
func TestRBACDefaultDeny(t *testing.T) {
	t.Parallel()
	pool, _ := testAdapter(t)
	e := mustEnforcer(t, pool, "admin-sub")
	wantAuth(t, e, "nobody", "proj-1", "Projects", "Read", false)
	wantAuth(t, e, "admin-sub", "proj-1", "Nonsense", "Read", false)
	wantAuth(t, e, "admin-sub", "proj-1", "Projects", "Nonsense", false)
	wantAuth(t, e, "admin-sub", "proj-1", "Secrets", "Read", false)
}

// TestAuthorizeRefusesRoleSubject proves a subject that is a role name gets
// nothing. Casbin links every name to itself, so without the guard a caller
// whose subject is "Admin" holds Admin with no binding at all.
func TestAuthorizeRefusesRoleSubject(t *testing.T) {
	t.Parallel()
	pool, _ := testAdapter(t)
	e := mustEnforcer(t, pool, "")
	for _, r := range roles {
		ok, err := Authorize(e, r.name, "proj-1", "Projects", "Read")
		if ok || !errors.Is(err, ErrSubjectIsRole) {
			t.Errorf("Authorize(%q) = %v, %v; want false, ErrSubjectIsRole", r.name, ok, err)
		}
	}
	if ok, err := Authorize(e, "", "proj-1", "Projects", "Read"); ok || !errors.Is(err, ErrEmptySubject) {
		t.Errorf("Authorize(\"\") = %v, %v; want false, ErrEmptySubject", ok, err)
	}
}

// TestRBACGlobalAdmin proves the bootstrapped admin operates in every
// project and reads no content there (IMM-2254).
func TestRBACGlobalAdmin(t *testing.T) {
	t.Parallel()
	pool, _ := testAdapter(t)
	e := mustEnforcer(t, pool, "admin-sub")
	for _, proj := range []string{"proj-1", "proj-2", Global} {
		wantAuth(t, e, "admin-sub", proj, "Users", "Delete", true)
		wantAuth(t, e, "admin-sub", proj, "Workflows", "Create", false)
		wantAuth(t, e, "admin-sub", proj, "ProjectFiles", "Delete", false)
	}
}

// TestBootstrapRefusesBadAdminSub proves the bootstrap binds only an OIDC
// sub: not an email and not a role name.
func TestBootstrapRefusesBadAdminSub(t *testing.T) {
	t.Parallel()
	pool, _ := testAdapter(t)
	for sub, want := range map[string]error{
		"robin@example.com": ErrAdminSubIsEmail,
		"Admin":             ErrSubjectIsRole,
		"Contributor":       ErrSubjectIsRole,
	} {
		if _, err := NewEnforcer(context.Background(), pool, sub); !errors.Is(err, want) {
			t.Errorf("NewEnforcer(%q) err = %v, want %v", sub, err, want)
		}
	}
	if _, g := casbinRows(t, pool); g != 0 {
		t.Errorf("refused bootstraps left %d g rules, want 0", g)
	}
}

// TestBootstrapEmptySkips proves an empty admin subject binds nobody.
func TestBootstrapEmptySkips(t *testing.T) {
	t.Parallel()
	pool, _ := testAdapter(t)
	mustEnforcer(t, pool, "")
	if _, g := casbinRows(t, pool); g != 0 {
		t.Errorf("g rules = %d, want 0", g)
	}
}

// TestRBACIdempotent proves rebuilding the enforcer over the same database
// writes nothing: the row counts do not move.
func TestRBACIdempotent(t *testing.T) {
	t.Parallel()
	pool, _ := testAdapter(t)
	mustEnforcer(t, pool, "admin-sub")
	p1, g1 := casbinRows(t, pool)
	wantP := len(wantedPolicies())
	if p1 != wantP || g1 != 1 {
		t.Fatalf("first start: p=%d g=%d, want p=%d g=1", p1, g1, wantP)
	}
	e2 := mustEnforcer(t, pool, "admin-sub")
	if p2, g2 := casbinRows(t, pool); p2 != p1 || g2 != g1 {
		t.Errorf("restart: p=%d g=%d, want p=%d g=%d", p2, g2, p1, g1)
	}
	wantAuth(t, e2, "admin-sub", "proj-7", "Users", "Read", true)
}

// TestRoleDefinitionsReconcile proves a p rule the code no longer defines
// (a permission removed from a role, or one written by hand) is deleted on
// the next start, so it stops granting anything.
func TestRoleDefinitionsReconcile(t *testing.T) {
	t.Parallel()
	pool, _ := testAdapter(t)
	e := mustEnforcer(t, pool, "")
	for _, rule := range [][]string{
		{"Contributor", "Users", "Delete", Global},
		{"Contributor", "Secrets", "Create", "proj-1"},
	} {
		if _, err := e.AddPolicy(rule); err != nil {
			t.Fatalf("seed stale %v: %v", rule, err)
		}
	}
	e2 := mustEnforcer(t, pool, "")
	bind(t, e2, "dave", "Contributor", "proj-1")
	wantAuth(t, e2, "dave", "proj-1", "Users", "Delete", false)
	wantAuth(t, e2, "dave", "proj-1", "Secrets", "Create", false)
	wantAuth(t, e2, "dave", "proj-1", "Projects", "Read", true)
	if p, _ := casbinRows(t, pool); p != len(wantedPolicies()) {
		t.Errorf("p rows = %d, want %d", p, len(wantedPolicies()))
	}
}

// TestHasRoleBinding proves the sign-in gate: a binding in any domain, a
// project's or the global one, counts, and a subject with none does not.
// The bootstrapped admin, bound only globally, has one. A subject that
// shares a prefix with a bound one, or that is a role name or empty, has
// none.
func TestHasRoleBinding(t *testing.T) {
	t.Parallel()
	pool, _ := testAdapter(t)
	e := mustEnforcer(t, pool, "admin-sub")
	bind(t, e, "alice", "Contributor", "proj-a")
	bind(t, e, "erin", "Contributor", Global)

	for sub, want := range map[string]bool{
		"admin-sub": true, // the bootstrap binding, global
		"alice":     true, // project-scoped only
		"erin":      true, // global, ordinary role
		"nobody":    false,
		"alic":      false,
		"alice2":    false,
	} {
		got, err := HasRoleBinding(e, sub)
		if err != nil {
			t.Errorf("HasRoleBinding(%q): %v", sub, err)
			continue
		}
		if got != want {
			t.Errorf("HasRoleBinding(%q) = %v, want %v", sub, got, want)
		}
	}
	for _, r := range roles {
		if ok, err := HasRoleBinding(e, r.name); ok || !errors.Is(err, ErrSubjectIsRole) {
			t.Errorf("HasRoleBinding(%q) = %v, %v; want false, ErrSubjectIsRole", r.name, ok, err)
		}
	}
	if ok, err := HasRoleBinding(e, ""); ok || !errors.Is(err, ErrEmptySubject) {
		t.Errorf("HasRoleBinding(\"\") = %v, %v; want false, ErrEmptySubject", ok, err)
	}
}

// TestHasRoleBindingAfterRestart proves the gate reads bindings stored in
// Postgres, not only ones added to this enforcer in memory: a second
// enforcer over the same pool still finds them.
func TestHasRoleBindingAfterRestart(t *testing.T) {
	t.Parallel()
	pool, _ := testAdapter(t)
	bind(t, mustEnforcer(t, pool, "admin-sub"), "alice", "Contributor", "proj-a")
	e := mustEnforcer(t, pool, "")
	for sub, want := range map[string]bool{"admin-sub": true, "alice": true, "nobody": false} {
		if got, err := HasRoleBinding(e, sub); err != nil || got != want {
			t.Errorf("after restart HasRoleBinding(%q) = %v, %v; want %v", sub, got, err, want)
		}
	}
}

// TestRoleBindingsOf proves /api/v1/me reads roles from the bindings: every role a
// subject holds, in every domain, sorted by domain then role; none for an
// unbound subject or one sharing a prefix; and a refusal for an empty or
// role-name subject.
func TestRoleBindingsOf(t *testing.T) {
	t.Parallel()
	pool, _ := testAdapter(t)
	e := mustEnforcer(t, pool, "admin-sub")
	bind(t, e, "alice", "Contributor", "proj-b")
	bind(t, e, "alice", "Manager", "proj-a")
	bind(t, e, "alice", "Contributor", "proj-a")
	bind(t, e, "erin", "Contributor", Global)

	for sub, want := range map[string][]Binding{
		"admin-sub": {{AdminRole, Global}},
		"alice":     {{"Contributor", "proj-a"}, {"Manager", "proj-a"}, {"Contributor", "proj-b"}},
		"erin":      {{"Contributor", Global}},
		"nobody":    {},
		"alic":      {},
	} {
		got, err := RoleBindingsOf(e, sub)
		if err != nil {
			t.Errorf("RoleBindingsOf(%q): %v", sub, err)
			continue
		}
		if got == nil || !reflect.DeepEqual(got, want) {
			t.Errorf("RoleBindingsOf(%q) = %#v, want %#v", sub, got, want)
		}
	}
	for _, r := range roles {
		if got, err := RoleBindingsOf(e, r.name); got != nil || !errors.Is(err, ErrSubjectIsRole) {
			t.Errorf("RoleBindingsOf(%q) = %v, %v; want nil, ErrSubjectIsRole", r.name, got, err)
		}
	}
	if got, err := RoleBindingsOf(e, ""); got != nil || !errors.Is(err, ErrEmptySubject) {
		t.Errorf("RoleBindingsOf(\"\") = %v, %v; want nil, ErrEmptySubject", got, err)
	}
}

// TestRBACHarnessLabRunAdminOnly proves the seeded policy grants
// HarnessLab: Run to Provider Manager and Organization Owner (IMM-2240) and
// to nobody bound to any other role, including the bootstrapped Admin
// (IMM-2254). The roles are bound in a project domain here only to read the
// policy; CanGrant refuses it. A global binding grants nothing at all.
func TestRBACHarnessLabRunAdminOnly(t *testing.T) {
	t.Parallel()
	pool, _ := testAdapter(t)
	e := mustEnforcer(t, pool, "admin-sub")
	wantAuth(t, e, "admin-sub", Global, "HarnessLab", "Run", false)
	for _, r := range roles {
		if r.name == AdminRole {
			continue
		}
		want := r.name == ProviderManagerRole || r.name == OrganizationOwnerRole
		sub := "user-" + strings.ReplaceAll(r.name, " ", "-")
		bind(t, e, sub, r.name, Global)
		bind(t, e, sub, r.name, "proj-1")
		wantAuth(t, e, sub, Global, "HarnessLab", "Run", false)
		wantAuth(t, e, sub, "proj-1", "HarnessLab", "Run", want)
	}
}
