package roles

import (
	"bufio"
	"encoding/json"
	"os"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	coredb "github.com/andrewmyhre/go-web-base/core/db"
	"github.com/andrewmyhre/go-web-base/core/server"
)

// docRole is one role as docs/roles.md writes it.
type docRole struct {
	scope    string
	inherits []string
	perms    []string
}

// parseRolesDoc reads docs/roles.md: each "## Name (scope)" heading, its
// "Everything a X and a Y has" line (or "Everything an X ..."), and its
// "- Resource: Verb" bullets.
func parseRolesDoc(t *testing.T) map[string]*docRole {
	t.Helper()
	f, err := os.Open("../docs/roles.md")
	if err != nil {
		t.Fatalf("open docs/roles.md: %v", err)
	}
	defer func() { _ = f.Close() }()
	out := map[string]*docRole{}
	var cur *docRole
	in := false
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case line == "# Roles":
			in = true
			continue
		case strings.HasPrefix(line, "# "):
			in = false
		}
		if !in {
			continue
		}
		if name, ok := strings.CutPrefix(line, "## "); ok {
			cur = &docRole{}
			if i := strings.Index(name, " ("); i >= 0 {
				cur.scope = strings.TrimSuffix(name[i+2:], " scope)")
				name = name[:i]
			}
			out[name] = cur
			continue
		}
		if cur == nil {
			continue
		}
		rest, ok := strings.CutPrefix(line, "Everything an ")
		if !ok {
			rest, ok = strings.CutPrefix(line, "Everything a ")
		}
		if ok {
			if i := strings.Index(rest, " ha"); i >= 0 {
				rest = rest[:i]
			}
			rest = strings.ReplaceAll(rest, " and ", ", ")
			for _, n := range strings.Split(rest, ", ") {
				n = strings.TrimSpace(n)
				n = strings.TrimPrefix(strings.TrimPrefix(n, "an "), "a ")
				cur.inherits = append(cur.inherits, n)
			}
			continue
		}
		if p, ok := strings.CutPrefix(line, "- "); ok {
			cur.perms = append(cur.perms, p)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("read docs/roles.md: %v", err)
	}
	if len(out) == 0 {
		t.Fatal("parsed no roles in docs/roles.md; the parser is blind, not the doc empty")
	}
	return out
}

func sorted(s []string) []string {
	c := append([]string(nil), s...)
	sort.Strings(c)
	return c
}

// TestRolesMatchDocs proves docs/roles.md describes the role graph in
// roles.go: the same roles, each with the same own permissions, the same
// parents and the same scope tag. It replaces db's TestRolesMatchPlan.
func TestRolesMatchDocs(t *testing.T) {
	doc := parseRolesDoc(t)
	roles := Roles()
	if len(doc) != len(roles) {
		t.Errorf("docs/roles.md has %d roles, roles.go has %d", len(doc), len(roles))
	}
	for _, r := range roles {
		d, ok := doc[r.Name]
		if !ok {
			t.Errorf("role %q is not in docs/roles.md", r.Name)
			continue
		}
		if got, want := sorted(r.Permissions), sorted(d.perms); !reflect.DeepEqual(got, want) {
			t.Errorf("%s own permissions:\n roles.go %v\n docs     %v", r.Name, got, want)
		}
		if got, want := sorted(r.Inherits), sorted(d.inherits); !reflect.DeepEqual(got, want) {
			t.Errorf("%s inherits %v in roles.go, docs say %v", r.Name, got, want)
		}
		sc, ok := ScopeOf(r.Name)
		if !ok {
			t.Errorf("%s has no scope tag", r.Name)
		} else if sc.String() != d.scope {
			t.Errorf("%s is %s scope in roles.go, docs say %q", r.Name, sc, d.scope)
		}
	}
	// A scope tag for a role that does not exist is a typo.
	for name := range scopes {
		if !slices.ContainsFunc(roles, func(r coredb.RoleDef) bool { return r.Name == name }) {
			t.Errorf("scope tag for %q, which is not a role", name)
		}
	}
}

// TestRolesAreEnforceable proves the graph is one core accepts: it is well
// formed (it has an Admin, no cycles, no empty role) and every permission
// names a resource and verb that Resources registers. Core checks the same
// at startup; this fails the build first.
func TestRolesAreEnforceable(t *testing.T) {
	if err := coredb.ValidateRoles(Roles()); err != nil {
		t.Fatal(err)
	}
	rs := server.NewResources()
	for _, def := range Resources() {
		if err := rs.Register(def); err != nil {
			t.Fatalf("register %q: %v", def.Name, err)
		}
	}
	for _, r := range Roles() {
		for _, p := range r.Permissions {
			if err := rs.CheckString(p); err != nil {
				t.Errorf("%s grants %q: %v", r.Name, p, err)
			}
		}
	}
}

// before is the role graph as it stood in db/rbac.go before the move
// (IMM-2284): every role's flattened permissions, and the p rules the
// enforcer wrote for them, captured from that code. Regenerating it hides a
// change, so edit it by hand when a permission is meant to change.
type before struct {
	Permissions map[string][]string `json:"permissions"`
	Policies    []string            `json:"policies"`
}

func loadBefore(t *testing.T) before {
	t.Helper()
	b, err := os.ReadFile("testdata/before.json")
	if err != nil {
		t.Fatal(err)
	}
	var out before
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestPermissionSetsUnchanged compares the permission set of every role
// with what db/rbac.go gave before the graph moved here: identical, role
// for role, and no role added or lost.
func TestPermissionSetsUnchanged(t *testing.T) {
	want := loadBefore(t).Permissions
	got := coredb.RolePermissions(Roles())
	if len(want) != 12 {
		t.Fatalf("golden has %d roles, want 12; the control is broken", len(want))
	}
	for name, w := range want {
		if g, ok := got[name]; !ok {
			t.Errorf("role %q was lost", name)
		} else if !reflect.DeepEqual(g, w) {
			t.Errorf("%s permissions changed:\n now    %v\n before %v", name, g, w)
		}
	}
	for name := range got {
		if _, ok := want[name]; !ok {
			t.Errorf("role %q is new", name)
		}
	}
}

// TestResourceExtraVerbs pins the extra verbs, which a permission string
// test alone does not reach: a verb moved to the wrong resource would still
// pass every role's strings.
func TestResourceExtraVerbs(t *testing.T) {
	got := map[string]string{}
	for _, d := range Resources() {
		if len(d.Verbs) == 0 {
			continue
		}
		vs := make([]string, len(d.Verbs))
		for i, v := range d.Verbs {
			vs[i] = string(v)
		}
		got[string(d.Name)] = strings.Join(sorted(vs), ",")
	}
	want := map[string]string{
		"AgentConversations": "ReadOwn",
		"AgentMessages":      "CreateOwn,ReadOwn",
		"PermissionPrompts":  "Answer",
		"Requests":           "PatchOwn,ReadOwn",
		"Workflows":          "Run",
		"HarnessLab":         "Run",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("extra verbs = %v, want %v", got, want)
	}
	if n := len(Resources()); n != 43 {
		t.Errorf("%d resources, want 43", n)
	}
}

// TestScopeTags pins the tag of every role: CanGrant refuses on them.
func TestScopeTags(t *testing.T) {
	want := map[string]Scope{
		"Contributor": ProjectScope, "Secrets Manager": ProjectScope, "Project Manager": ProjectScope,
		"Workflow Manager": OrganizationScope, "Organization Manager": OrganizationScope,
		"Organization Admin": OrganizationScope, "Provider Manager": OrganizationScope,
		"Organization Owner": OrganizationScope, "Admin": GlobalScope,
		"Agent Client": ProjectScope, "Project Agent Client": ProjectScope, "Project Files Writer": ProjectScope,
	}
	for name, w := range want {
		if g, ok := ScopeOf(name); !ok || g != w {
			t.Errorf("ScopeOf(%q) = %v, %v; want %v", name, g, ok, w)
		}
		if got, wantTok := IsTokenRole(name), strings.HasSuffix(name, "Agent Client") || name == "Project Files Writer"; got != wantTok {
			t.Errorf("IsTokenRole(%q) = %v, want %v", name, got, wantTok)
		}
	}
	if _, ok := ScopeOf("Manager"); ok {
		t.Error(`"Manager" has a scope tag; the global Manager role is gone (IMM-2254)`)
	}
	if len(scopes) != len(want) {
		t.Errorf("%d scope tags, want %d", len(scopes), len(want))
	}
}

// TestRolesReturnsACopy: core's CloneRoles aside, a caller that edits the
// slice it got must not change the next caller's graph.
func TestRolesReturnsACopy(t *testing.T) {
	a := Roles()
	a[0].Permissions[0] = "Hacked: Read"
	if Roles()[0].Permissions[0] == "Hacked: Read" {
		t.Fatal("Roles() shares storage between calls")
	}
}

// The UI's presets (PROJECT_TOKEN_ROLES in ui/src/lib/api/index.ts) fill the
// token grid with each fixed role's permissions. They are written out by hand
// there, so this reads them from the source and compares them with the role
// definitions: a role that gains or loses a permission fails here until the
// UI list follows (IMM-2468).
func TestTokenPresetsMatchRoles(t *testing.T) {
	src, err := os.ReadFile("../ui/src/lib/api/index.ts")
	if err != nil {
		t.Fatal(err)
	}
	text := string(src)
	start := strings.Index(text, "export const PROJECT_TOKEN_ROLES = [")
	end := strings.Index(text[start:], "] as const satisfies")
	if start < 0 || end < 0 {
		t.Fatal("cannot find PROJECT_TOKEN_ROLES in ui/src/lib/api/index.ts")
	}
	block := text[start : start+end]
	entries := regexp.MustCompile(`(?s)role: '([^']+)'.*?permissions: \[(.*?)\]`).FindAllStringSubmatch(block, -1)
	if len(entries) != 3 {
		t.Fatalf("found %d presets in the UI, want 3", len(entries))
	}
	perms := map[string][]string{}
	for _, r := range Roles() {
		perms[r.Name] = r.Permissions
	}
	for _, e := range entries {
		var got []string
		for _, q := range regexp.MustCompile(`'([^']+)'`).FindAllStringSubmatch(e[2], -1) {
			got = append(got, q[1])
		}
		want := append([]string(nil), perms[e[1]]...)
		sort.Strings(got)
		sort.Strings(want)
		if len(want) == 0 || !reflect.DeepEqual(got, want) {
			t.Errorf("UI preset %q = %v, roles.go = %v", e[1], got, want)
		}
	}
}

// effective is a role's permissions with everything it inherits.
func effective(roles []coredb.RoleDef, name string, seen map[string]bool) map[string]bool {
	out := map[string]bool{}
	if seen[name] {
		return out
	}
	seen[name] = true
	for _, r := range roles {
		if r.Name != name {
			continue
		}
		for _, p := range r.Permissions {
			out[p] = true
		}
		for _, in := range r.Inherits {
			for p := range effective(roles, in, seen) {
				out[p] = true
			}
		}
	}
	return out
}

// TestMCPWritersCanWriteSecrets pins a guard of IMM-2675: a header MCP server
// sends a project secret to the url it is registered with, so every role that
// may register or change a server must already be able to write secrets. If
// ProjectMCPServers Create or Patch is ever given to a role without Secrets
// write, this fails.
func TestMCPWritersCanWriteSecrets(t *testing.T) {
	roles := Roles()
	found := false
	for _, r := range roles {
		perms := effective(roles, r.Name, map[string]bool{})
		for _, verb := range []string{"Create", "Patch"} {
			if !perms["ProjectMCPServers: "+verb] {
				continue
			}
			found = true
			if !perms["Secrets: Create"] && !perms["Secrets: Patch"] {
				t.Errorf("%s may %s MCP servers but cannot write secrets", r.Name, verb)
			}
		}
	}
	if !found {
		t.Fatal("no role can create or patch MCP servers: the test found nothing to check")
	}
}

// TestIntegrationRoleMatrix pins who holds the integration permissions
// (IMM-2996, ADR 0004 7.1), role by role, flattened through inheritance: an
// Organization Admin (and so an Owner) manages organization integrations;
// every project member reads a project's links and a Project Manager (with
// what inherits it) creates and deletes them; nobody else holds any of it,
// and nobody holds a ProjectIntegrations Patch.
func TestIntegrationRoleMatrix(t *testing.T) {
	all := Roles()
	want := map[string][]string{
		"Contributor":          {"ProjectIntegrations: Read"},
		"Project Manager":      {"ProjectIntegrations: Read", "ProjectIntegrations: Create", "ProjectIntegrations: Delete"},
		"Organization Manager": {"ProjectIntegrations: Read", "ProjectIntegrations: Create", "ProjectIntegrations: Delete"},
		"Organization Admin": {
			"ProjectIntegrations: Read", "ProjectIntegrations: Create", "ProjectIntegrations: Delete",
			"OrganizationIntegrations: Read", "OrganizationIntegrations: Create", "OrganizationIntegrations: Patch", "OrganizationIntegrations: Delete",
		},
	}
	want["Organization Owner"] = want["Organization Admin"]
	checked := 0
	for _, r := range all {
		have := effective(all, r.Name, map[string]bool{})
		var got []string
		for p := range have {
			if strings.HasPrefix(p, "OrganizationIntegrations: ") || strings.HasPrefix(p, "ProjectIntegrations: ") {
				got = append(got, p)
			}
		}
		if g, w := sorted(got), sorted(want[r.Name]); len(g)+len(w) > 0 && !reflect.DeepEqual(g, w) {
			t.Errorf("%s holds integration permissions %v, want %v", r.Name, g, w)
		}
		if len(want[r.Name]) > 0 {
			checked++
		}
	}
	if checked != 5 {
		t.Errorf("checked %d roles with integration permissions, want 5; the control is broken", checked)
	}
}

// TestInstallIntegrationsAdminOnly pins the permission matrix of the install
// tier of integration config (IMM-3040): the global Admin holds Read and Patch
// and no other role does, an Organization Owner included, and neither holds
// Create or Delete.
func TestInstallIntegrationsAdminOnly(t *testing.T) {
	all := Roles()
	checked := 0
	for _, r := range all {
		have := effective(all, r.Name, map[string]bool{})
		var got []string
		for p := range have {
			if strings.HasPrefix(p, "InstallIntegrations: ") {
				got = append(got, p)
			}
		}
		want := []string(nil)
		if r.Name == "Admin" {
			want = []string{"InstallIntegrations: Patch", "InstallIntegrations: Read"}
		}
		if g := sorted(got); len(g)+len(want) > 0 && !reflect.DeepEqual(g, want) {
			t.Errorf("%s holds %v, want %v", r.Name, g, want)
		}
		checked++
	}
	if checked < 6 {
		t.Fatalf("only %d roles checked: the control is broken", checked)
	}
}
