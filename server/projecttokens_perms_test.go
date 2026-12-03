package server

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
)

// These tests cover custom permission sets on project tokens (IMM-2468)
// without Postgres: the real role definitions in a memory enforcer, the real
// guard and router, and tokens minted through db.MintProjectTokenWith into
// an in-memory store. The mint route's own tests (it needs a pool) are in
// projecttokens_test.go.

const (
	permOrg  = "d0000000-0000-4000-8000-0000000000d0"
	permProj = "d1000000-0000-4000-8000-0000000000d1"
	permBack = "d2000000-0000-4000-8000-0000000000d2"
)

type probeIn struct {
	ProjectID string `path:"projectID"`
}

type probeOut struct {
	Body struct {
		OK bool `json:"ok"`
	}
}

func probe(_ context.Context, _ *probeIn) (*probeOut, error) { return &probeOut{}, nil }

// probeRoute is one route a token may or may not reach, declaring perm.
type probeRoute struct {
	method, name string
	perm         Permission
}

func inProj(r Resource, v Verb) Permission { return InProject(Permission{Resource: r, Verb: v}) }

// probes are the routes the cmd/huddle-go table declares for each
// permission a custom token can hold, plus ones it can never hold.
var probes = []probeRoute{
	{http.MethodGet, "conv-read", inProj(AgentConversations, Read)},
	{http.MethodPost, "conv-create", inProj(AgentConversations, Create)},
	{http.MethodPatch, "conv-patch", inProj(AgentConversations, Patch)},
	{http.MethodDelete, "conv-delete", inProj(AgentConversations, Delete)},
	{http.MethodGet, "msg-read", inProj(AgentMessages, Read)},
	{http.MethodPost, "msg-create", inProj(AgentMessages, Create)},
	{http.MethodGet, "req-read", inProj(Requests, Read)},
	{http.MethodPatch, "req-patch", inProj(Requests, Patch)},
	{http.MethodGet, "files-read", inProj(ProjectFiles, Read)},
	{http.MethodPost, "files-create", inProj(ProjectFiles, Create)},
	{http.MethodPatch, "files-patch", inProj(ProjectFiles, Patch)},
	{http.MethodDelete, "files-delete", inProj(ProjectFiles, Delete)},
	{http.MethodPost, "secret-set", inProj(Secrets, Create)},
	{http.MethodPost, "egress-add", inProj(ProjectEgress, Create)},
	{http.MethodGet, "project-read", inProj(Projects, Read)},
	{http.MethodPatch, "tokens-manage", inProj(Projects, Patch)},
}

func probePath(name, project string) string {
	return "/api/v1/projects/" + project + "/probe/" + name
}

func permRig(t *testing.T) (http.Handler, *memTokens, *db.Enforcer) {
	t.Helper()
	e, err := db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	authz := CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}
	tokens := newMemTokens()
	orgs := &projectOrgs{orgOf: map[string]string{permProj: permOrg, permBack: permOrg}}
	r := NewRouter("t", "0").WithAuth(newMemStore(), authz).WithTokens(tokens, authz).WithProjectOrganizations(orgs).WithLog(zap.NewNop())
	for _, p := range probes {
		o := op(p.method, "/api/v1/projects/{projectID}/probe/"+p.name, p.perm)
		if err := Register(r, o, probe); err != nil {
			t.Fatal(err)
		}
	}
	return mustBuild(t, r, zap.NewNop()), tokens, e
}

// mintCustom mints a token holding perms, or a role when role is set.
func mintCustom(t *testing.T, tokens *memTokens, project, name, role string, perms []string) string {
	t.Helper()
	secret, _, err := db.MintProjectTokenWith(context.Background(), tokens, mustUUID(t, project), name, role, perms, "creator", time.Time{}, time.Now())
	if err != nil {
		t.Fatalf("mint %s: %v", name, err)
	}
	return secret
}

func reach(h http.Handler, secret, project string) map[string]int {
	got := map[string]int{}
	for _, p := range probes {
		rec := serveJSON(h, p.method, probePath(p.name, project), "", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+secret) })
		got[p.name] = rec.Code
	}
	return got
}

func reached(got map[string]int) []string {
	var out []string
	for _, p := range probes {
		if got[p.name] == http.StatusOK {
			out = append(out, p.name)
		}
	}
	return out
}

// A token minted with a chosen set reaches exactly the routes those
// permissions declare and is refused every other, in its own project; and
// the same token is refused everywhere in another project.
func TestCustomTokenReachesExactlyItsSet(t *testing.T) {
	t.Parallel()
	h, tokens, _ := permRig(t)
	for _, c := range []struct {
		name  string
		perms []string
		want  []string
	}{
		{"one", []string{"ProjectFiles: Read"}, []string{"files-read"}},
		{"two", []string{"AgentConversations: Read", "AgentConversations: Create"}, []string{"conv-read", "conv-create"}},
		{"destructive", []string{"ProjectFiles: Delete", "AgentConversations: Delete"}, []string{"conv-delete", "files-delete"}},
		{"patch", []string{"ProjectFiles: Patch", "Requests: Patch", "AgentConversations: Patch"}, []string{"conv-patch", "req-patch", "files-patch"}},
		// An Own verb answers the route that declares the full verb (the
		// guard's ownVariant fallback), and nothing else.
		{"own", []string{"AgentMessages: ReadOwn", "AgentMessages: CreateOwn"}, []string{"msg-read", "msg-create"}},
		{"dups", []string{"ProjectFiles: Create", "ProjectFiles: Read", "ProjectFiles: Create"}, []string{"files-read", "files-create"}},
	} {
		secret := mintCustom(t, tokens, permProj, c.name, "", c.perms)
		got := reach(h, secret, permProj)
		if have := reached(got); !reflect.DeepEqual(have, c.want) {
			t.Errorf("%s: reaches %v, want %v (all: %v)", c.name, have, c.want, got)
		}
		for _, p := range probes {
			if got[p.name] != http.StatusOK && got[p.name] != http.StatusForbidden {
				t.Errorf("%s: %s = %d, want 200 or 403", c.name, p.name, got[p.name])
			}
		}
		if other := reached(reach(h, secret, permBack)); len(other) != 0 {
			t.Errorf("%s: reaches %v in another project, want nothing", c.name, other)
		}
	}
}

// The fixed roles keep working as they did, and a custom token holding a
// preset's permissions reaches what that role reaches.
func TestPresetsStillWork(t *testing.T) {
	t.Parallel()
	h, tokens, _ := permRig(t)
	for _, c := range []struct {
		role string
		want []string
	}{
		{"", []string{"conv-create", "conv-read", "msg-read", "msg-create", "req-read", "req-patch"}},
		{db.AgentClientRole, []string{"conv-create", "conv-read", "msg-read", "msg-create", "req-read", "req-patch"}},
		{db.ProjectAgentClientRole, []string{"conv-read", "conv-create", "msg-read", "msg-create"}},
		{db.ProjectFilesWriterRole, []string{"files-read", "files-create", "files-patch"}},
	} {
		name := "r-" + strings.ToLower(strings.ReplaceAll(c.role, " ", "-"))
		if c.role == "" {
			name = "r-default"
		}
		got := reached(reach(h, mintCustom(t, tokens, permProj, name, c.role, nil), permProj))
		if !sameSet(got, c.want) {
			t.Errorf("role %q reaches %v, want %v", c.role, got, c.want)
		}
	}
	// The same permissions as a custom set reach the same routes.
	for _, role := range []string{db.AgentClientRole, db.ProjectAgentClientRole, db.ProjectFilesWriterRole} {
		byRole := reached(reach(h, mintCustom(t, tokens, permProj, "role-"+strings.ReplaceAll(strings.ToLower(role), " ", "-"), role, nil), permProj))
		custom := reached(reach(h, mintCustom(t, tokens, permProj, "set-"+strings.ReplaceAll(strings.ToLower(role), " ", "-"), "", db.RolePermissions()[role]), permProj))
		if !sameSet(byRole, custom) {
			t.Errorf("%s as a role reaches %v, as a custom set %v", role, byRole, custom)
		}
	}
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	m := map[string]bool{}
	for _, x := range a {
		m[x] = true
	}
	for _, x := range b {
		if !m[x] {
			return false
		}
	}
	return true
}

// A custom token's role is not a casbin role, so a token whose row somehow
// has no set holds nothing (the table's CHECK keeps one from existing), and
// a fixed-role token never reads a stray set.
func TestTokenAllows(t *testing.T) {
	t.Parallel()
	roles := roleTable{}
	custom := &Token{Role: db.CustomTokenRole, Permissions: []string{"ProjectFiles: Read"}}
	if ok, err := custom.Allows(nil, "ProjectFiles", "Read"); err != nil || !ok {
		t.Errorf("custom Allows its own permission = %v, %v; nothing wired for roles must not matter", ok, err)
	}
	for _, c := range [][2]string{{"ProjectFiles", "Create"}, {"AgentConversations", "Read"}, {"ProjectFiles", "Read "}, {"projectfiles", "read"}} {
		if ok, err := custom.Allows(roles, c[0], c[1]); err != nil || ok {
			t.Errorf("custom Allows %s: %s = %v, %v, want false", c[0], c[1], ok, err)
		}
	}
	empty := &Token{Role: db.CustomTokenRole}
	if ok, _ := empty.Allows(roles, "ProjectFiles", "Read"); ok {
		t.Error("a custom token with no set holds a permission")
	}
	stray := &Token{Role: db.AgentClientRole, Permissions: []string{"ProjectFiles: Delete"}}
	if ok, _ := stray.Allows(roles, "ProjectFiles", "Delete"); ok {
		t.Error("a fixed-role token read a stray permission set")
	}
	if ok, err := stray.Allows(roles, "AgentConversations", "Create"); err != nil || !ok {
		t.Errorf("a fixed-role token no longer holds its role's permission = %v, %v", ok, err)
	}
	if ok, err := stray.Allows(nil, "AgentConversations", "Create"); err != nil || ok {
		t.Errorf("a fixed-role token with no role table = %v, %v, want false", ok, err)
	}
}

// What a token may never hold is refused when the set is validated, whatever
// the creator holds, and the allow-list names none of it.
func TestNeverGrantableToAToken(t *testing.T) {
	t.Parallel()
	never := []string{
		"Secrets: Create", "Secrets: Patch", "Secrets: Delete", "Secrets: Read",
		"ProjectEgress: Read", "ProjectEgress: Create", "ProjectEgress: Delete",
		"RoleBindings: Create", "RoleBindings: Read", "RoleBindings: Delete",
		"Projects: Patch", "Projects: Read", "Projects: Delete", "Projects: Create",
		"UserInvitation: Create", "Organizations: Read", "Organizations: Delete", "Users: Read",
		"Providers: Read", "PermissionRules: Create", "PermissionPrompts: Answer", "Workflows: Run",
		"ProjectImages: Create", "HarnessImages: Read", "AccessReviews: Create",
		"Secrets: Create ", "secrets: create", "AgentConversations:Read", "AgentConversations", "",
	}
	for _, p := range never {
		if _, err := db.NormalizeTokenPermissions([]string{"ProjectFiles: Read", p}); err == nil {
			t.Errorf("%q was accepted for a token", p)
		}
		_, _, err := db.MintProjectTokenWith(context.Background(), newMemTokens(), mustUUID(t, permProj), "n", "", []string{p}, "creator", time.Time{}, time.Now())
		if err == nil {
			t.Errorf("%q was minted", p)
		}
	}
	for _, p := range db.GrantableTokenPermissions() {
		res, _, ok := db.SplitTokenPermission(p)
		if !ok {
			t.Errorf("grantable %q is not Resource: Verb", p)
		}
		switch res {
		case "Secrets", "ProjectEgress", "RoleBindings", "Projects", "Organizations", "Users", "Providers", "UserInvitation":
			t.Errorf("grantable %q is a resource a token may never hold", p)
		}
	}
}

// Every grantable permission is one the role graph or the Own variants know,
// so a typo in the allow-list cannot make a permission nothing declares.
func TestGrantableAreRealPermissions(t *testing.T) {
	t.Parallel()
	known := map[string]bool{}
	for _, perms := range db.RolePermissions() {
		for _, p := range perms {
			known[p] = true
		}
	}
	for _, p := range db.GrantableTokenPermissions() {
		res, verb, _ := db.SplitTokenPermission(p)
		if known[p] || (strings.HasSuffix(verb, "Own") && known[res+": "+strings.TrimSuffix(verb, "Own")]) {
			continue
		}
		t.Errorf("grantable %q is in no role and is not the Own form of one", p)
	}
}

// The OpenAPI enum on the create's permissions is the allow-list itself, so
// the UI's generated type cannot drift from what the server accepts.
func TestCreateEnumIsTheAllowList(t *testing.T) {
	t.Parallel()
	f, ok := reflect.TypeOf(CreateProjectTokenInput{}.Body).FieldByName("Permissions")
	if !ok {
		t.Fatal("no Permissions field")
	}
	if got := strings.Split(f.Tag.Get("enum"), ","); !reflect.DeepEqual(got, db.GrantableTokenPermissions()) {
		t.Errorf("enum tag = %v, allow-list = %v", got, db.GrantableTokenPermissions())
	}
}

// The ceiling: a creator can give a token only what they hold in the
// project, an Own verb counting as held with the full verb.
func TestCeilingMissing(t *testing.T) {
	t.Parallel()
	e, err := db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	authz := CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}
	scope := db.Scope{Project: permProj, Organization: db.OrganizationDomain(mustUUID(t, permOrg))}
	for _, b := range [][3]string{
		{"contrib", "Contributor", permProj},
		{"pm", "Project Manager", permProj},
		{"orgmgr", db.OrganizationManagerRole, scope.Organization},
		{"other-project", "Project Manager", permBack},
		{"global", db.AdminRole, db.Global},
	} {
		if _, err := e.AddGroupingPolicy(b[0], b[1], b[2]); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		who     string
		perms   []string
		missing string
	}{
		{"contrib", []string{"ProjectFiles: Read", "ProjectFiles: Create", "AgentConversations: Create"}, ""},
		{"contrib", []string{"AgentConversations: ReadOwn", "AgentMessages: CreateOwn", "Requests: PatchOwn"}, ""},
		{"contrib", []string{"ProjectFiles: Read", "AgentConversations: Delete"}, "AgentConversations: Delete"},
		{"contrib", []string{"ProjectFiles: Delete"}, ""},
		{"pm", []string{"AgentConversations: Delete", "ProjectFiles: Delete"}, ""},
		{"orgmgr", []string{"AgentConversations: Delete"}, ""},
		{"other-project", []string{"ProjectFiles: Read"}, "ProjectFiles: Read"},
		{"global", []string{"ProjectFiles: Read"}, "ProjectFiles: Read"},
		{"nobody", []string{"AgentConversations: ReadOwn"}, "AgentConversations: ReadOwn"},
	} {
		got, err := ceilingMissing(authz, c.who, scope, c.perms)
		if err != nil || got != c.missing {
			t.Errorf("%s giving %v: missing %q, %v; want %q", c.who, c.perms, got, err, c.missing)
		}
	}
}

// An empty permissions list in the create's body arrives non-nil, so the
// handler can tell "a set with nothing in it" (422) from "no set" (a role).
func TestCreateInputDistinguishesEmptyFromAbsent(t *testing.T) {
	t.Parallel()
	got := map[string]bool{}
	r := NewRouter("t", "0").WithAuth(newMemStore(), allowAll{})
	err := Register(r, Operation{OperationID: "create-probe", Method: http.MethodPost, Path: "/api/v1/projects/{projectID}/tokens-probe", Permission: inProj(Projects, Read)},
		func(_ context.Context, in *CreateProjectTokenInput) (*probeOut, error) {
			got[in.Body.Name] = in.Body.Permissions != nil
			return &probeOut{}, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	h := mustBuild(t, r, zap.NewNop())
	for _, body := range []string{`{"name":"empty","permissions":[]}`, `{"name":"absent"}`, `{"name":"some","permissions":["ProjectFiles: Read"]}`} {
		rec := serveJSON(h, http.MethodPost, "/api/v1/projects/p/tokens-probe", body, func(req *http.Request) {
			req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = %d: %s", body, rec.Code, rec.Body)
		}
	}
	if !got["empty"] || got["absent"] || !got["some"] {
		t.Errorf("non-nil by body = %v, want empty and some true, absent false", got)
	}
}
