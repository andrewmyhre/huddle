package main

import (
	"context"
	"encoding/hex"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/app"
	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/server"
)

var updateTokenReach = flag.Bool("update-token-reach", false, "rewrite testdata/token-reach.golden")

// tokenRows is an in-memory token store for the reach table, keyed by the
// secret's SHA-256 as project_tokens is.
type tokenRows struct {
	mu   sync.Mutex
	rows map[string]sqlc.ProjectToken
}

func (m *tokenRows) CreateProjectToken(_ context.Context, a sqlc.CreateProjectTokenParams) (sqlc.ProjectToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row := sqlc.ProjectToken{
		ID: a.ID, Scope: a.Scope, ProjectID: a.ProjectID, OrganizationID: a.OrganizationID, Name: a.Name, SecretSha256: a.SecretSha256,
		Role: a.Role, CreatedBy: a.CreatedBy, CreatedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true}, ExpiresAt: a.ExpiresAt, Permissions: a.Permissions,
	}
	m.rows[hex.EncodeToString(a.SecretSha256)] = row
	return row, nil
}

func (m *tokenRows) GetProjectTokenBySecret(_ context.Context, sum []byte) (sqlc.ProjectToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if row, ok := m.rows[hex.EncodeToString(sum)]; ok {
		return row, nil
	}
	return sqlc.ProjectToken{}, pgx.ErrNoRows
}

func (m *tokenRows) TouchProjectToken(context.Context, pgtype.UUID) (int64, error) { return 1, nil }

// projectOrgsOf maps each project to its organization.
type projectOrgsOf map[string]string

func (p projectOrgsOf) GetProjectOrganizationID(_ context.Context, id pgtype.UUID) (pgtype.UUID, error) {
	var u pgtype.UUID
	org, ok := p[id.String()]
	if !ok {
		return u, pgx.ErrNoRows
	}
	return u, u.Scan(org)
}

// TestTokenReachOverTheRealRouter (IMM-2841): every route huddle-go registers,
// asked of every kind and preset of token, over the real guard and the real
// role definitions. A route is "reached" when the guard lets the request on to
// its handler (the handlers here hold no store, so a handler that runs
// panics, which is what the harness reads as reached). The golden file lists
// what each token reaches; a change to what a token reaches is a diff to
// review, and `go test ./cmd/huddle-go -run TestTokenReach -update-token-reach`
// rewrites it. The invariants below are asserted on top, so the file cannot be
// regenerated into a wider reach unnoticed.
func TestTokenReachOverTheRealRouter(t *testing.T) {
	const (
		orgA  = "a0000000-0000-4000-8000-0000000000a0"
		orgB  = "b0000000-0000-4000-8000-0000000000b0"
		projA = "a1000000-0000-4000-8000-0000000000a1"
		other = "00000000-0000-4000-8000-000000000001"
	)
	e, err := db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	authz := server.CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}
	store := &tokenRows{rows: map[string]sqlc.ProjectToken{}}
	d := specDeps(app.Deps{Sessions: specOnlyStore{}})
	d.tokens, d.tokenRoles, d.log = store, authz, zap.NewNop()
	// A personal token (IMM-2871) is decided as its user, by the user's own
	// roles: this one is the install Admin and an Owner of organization A,
	// the most a personal token could borrow, so what a column below lacks is
	// the token's narrowing and not the user's missing role.
	const personalUser = "personal-user"
	d.authorizer = authz
	var orgAID pgtype.UUID
	if err := orgAID.Scan(orgA); err != nil {
		t.Fatal(err)
	}
	for _, b := range [][2]string{{db.AdminRole, db.Global}, {db.OrganizationOwnerRole, db.OrganizationDomain(orgAID)}} {
		if _, err := e.AddGroupingPolicy(personalUser, b[0], b[1]); err != nil {
			t.Fatal(err)
		}
	}
	d.projectOrgs = projectOrgsOf{projA: orgA}
	router, err := newRouter(d)
	if err != nil {
		t.Fatal(err)
	}
	h, err := router.Build(zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	mint := func(target db.TokenTarget, name, role string, perms []string) string {
		t.Helper()
		var exp time.Time
		if target.Scope == db.TokenScopeInstall {
			exp = time.Now().Add(time.Hour)
		}
		secret, _, err := db.MintTokenWith(context.Background(), store, target, name, role, perms, "creator", exp, time.Now())
		if err != nil {
			t.Fatalf("mint %s: %v", name, err)
		}
		return secret
	}
	uid := func(s string) pgtype.UUID {
		var u pgtype.UUID
		if err := u.Scan(s); err != nil {
			t.Fatal(err)
		}
		return u
	}
	mintPersonal := func(name string, scopes ...string) string {
		t.Helper()
		secret, _, err := db.MintTokenWith(context.Background(), store, db.UserTokenTarget(personalUser), name, "", scopes, personalUser, time.Now().Add(time.Hour), time.Now())
		if err != nil {
			t.Fatalf("mint %s: %v", name, err)
		}
		return secret
	}
	six := []string{"Organizations: Read", "ActivityCounts: Read", "Users: Read", "InstallProviders: Read", "InstallMCPServers: Read", "HarnessImages: Read"}
	tokens := []struct{ name, secret string }{
		{"project agent-client", mint(db.ProjectTokenTarget(uid(projA)), "p-ac", db.AgentClientRole, nil)},
		{"project project-agent-client", mint(db.ProjectTokenTarget(uid(projA)), "p-pac", db.ProjectAgentClientRole, nil)},
		{"project project-files-writer", mint(db.ProjectTokenTarget(uid(projA)), "p-fw", db.ProjectFilesWriterRole, nil)},
		{"organization agent-client", mint(db.OrganizationTokenTarget(uid(orgA)), "o-ac", db.AgentClientRole, nil)},
		{"organization project-agent-client", mint(db.OrganizationTokenTarget(uid(orgA)), "o-pac", db.ProjectAgentClientRole, nil)},
		{"organization project-files-writer", mint(db.OrganizationTokenTarget(uid(orgA)), "o-fw", db.ProjectFilesWriterRole, nil)},
		{"organization custom (Projects: Create+Read, AgentConversations: Read)", mint(db.OrganizationTokenTarget(uid(orgA)), "o-cu", "", []string{"Projects: Create", "Projects: Read", "AgentConversations: Read"})},
		{"other organization project-agent-client", mint(db.OrganizationTokenTarget(uid(orgB)), "b-pac", db.ProjectAgentClientRole, nil)},
		{"install (the six operator reads)", mint(db.InstallTokenTarget(), "i-six", "", six)},
		{"personal read_sessions", mintPersonal("u-read", db.PersonalScopeReadSessions)},
		{"personal send_messages", mintPersonal("u-send", db.PersonalScopeSendMessages)},
		{"personal read_sessions and send_messages", mintPersonal("u-both", db.PersonalScopeReadSessions, db.PersonalScopeSendMessages)},
		{"personal manage_workflows", mintPersonal("u-manage", db.PersonalScopeManageWorkflows)},
		{"personal run_workflows", mintPersonal("u-run", db.PersonalScopeRunWorkflows)},
	}
	routes := router.Routes()
	pathOf := func(p string) string {
		for _, r := range []struct{ param, value string }{{"{" + server.ProjectIDParam + "}", projA}, {"{" + server.OrganizationIDParam + "}", orgA}} {
			p = strings.ReplaceAll(p, r.param, r.value)
		}
		for strings.Contains(p, "{") {
			i, j := strings.Index(p, "{"), strings.Index(p, "}")
			p = p[:i] + other + p[j+1:]
		}
		return p
	}
	reaches := func(secret string, r server.RouteInfo) bool {
		t.Helper()
		if r.Permission.IsPublic() {
			return false
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(r.Method, pathOf(r.Path), nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		var panicked bool
		func() {
			defer func() {
				if recover() != nil {
					panicked = true
				}
			}()
			h.ServeHTTP(rec, req)
		}()
		if panicked {
			return true
		}
		// The guard's own refusals all read "... does not have <permission> here".
		// A personal token passes the guard's narrowing and is then decided as
		// its user, whose refusal reads "you do not have <permission>".
		guard := rec.Code == http.StatusForbidden && (strings.Contains(rec.Body.String(), " does not have ") || strings.Contains(rec.Body.String(), "you do not have "))
		return !guard && rec.Code != http.StatusUnauthorized
	}
	var golden strings.Builder
	golden.WriteString("# Routes the guard lets a token on to its handler (a handler that answers 401 for a token counts as not reached).\n# Some handlers then refuse a token themselves (project secret names, audit list, instructions, personal MCP, members, participants).\n# Regenerate with: go test ./cmd/huddle-go -run TestTokenReach -update-token-reach\n\n")
	reached := map[string]map[string]bool{}
	for _, tok := range tokens {
		var lines []string
		reached[tok.name] = map[string]bool{}
		for _, r := range routes {
			if reaches(tok.secret, r) {
				lines = append(lines, r.Method+" "+r.Path)
				reached[tok.name][r.OperationID] = true
			}
		}
		sort.Strings(lines)
		golden.WriteString("## " + tok.name + " (" + strconv.Itoa(len(lines)) + ")\n")
		for _, l := range lines {
			golden.WriteString(l + "\n")
		}
		golden.WriteString("\n")
	}
	const file = "testdata/token-reach.golden"
	if *updateTokenReach {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(golden.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read %s: %v (run with -update-token-reach)", file, err)
	}
	if string(want) != golden.String() {
		t.Errorf("what tokens reach changed. Review the diff, then rewrite the file with -update-token-reach.\n--- golden\n%s\n--- now\n%s", want, golden.String())
	}

	// Invariants the golden file must never contradict.
	must := func(tok, op string, want bool) {
		t.Helper()
		if _, known := byOperation(routes)[op]; !known {
			t.Fatalf("no route %q is registered", op)
		}
		if reached[tok][op] != want {
			t.Errorf("%s reaching %s = %v, want %v", tok, op, reached[tok][op], want)
		}
	}
	const orgTok, installTok = "organization custom (Projects: Create+Read, AgentConversations: Read)", "install (the six operator reads)"
	must(orgTok, "create-organization-project", true)
	must(orgTok, "list-organizations", true)
	must(orgTok, "list-activity", true)
	must(orgTok, "list-projects", true)
	must("organization project-agent-client", "create-organization-project", false)
	must("organization project-agent-client", "list-activity", true)
	must("organization agent-client", "list-activity", false)
	must("organization project-files-writer", "list-activity", false)
	must("other organization project-agent-client", "create-organization-project", false)
	must("other organization project-agent-client", "list-activity", true) // its own organization's, which is empty of ours
	must("project project-agent-client", "list-activity", false)
	must("project project-agent-client", "list-organizations", false)
	must("project project-agent-client", "create-organization-project", false)
	must("project project-agent-client", "list-projects", true)
	// Workflows (IMM-3079): only a personal token with the scope reaches them;
	// no project, organization or install token does.
	for _, tok := range tokens {
		isManage, isRun := tok.name == "personal manage_workflows", tok.name == "personal run_workflows"
		for _, op := range []string{"list-workflows", "create-workflow", "get-workflow", "patch-workflow", "delete-workflow", "export-workflow", "import-workflow", "list-workflow-steps", "list-workflow-step-options", "create-workflow-step", "get-workflow-step", "patch-workflow-step", "set-workflow-layout", "delete-workflow-step", "list-workflow-links", "create-workflow-link", "delete-workflow-link", "list-workflow-groups", "create-workflow-group", "patch-workflow-group", "delete-workflow-group"} {
			must(tok.name, op, isManage)
		}
		for _, op := range []string{"list-project-workflows", "list-workflow-runs", "start-workflow-run", "get-workflow-run", "cancel-workflow-run", "answer-workflow-gate"} {
			must(tok.name, op, isRun)
		}
	}
	must(installTok, "list-projects", false)
	must(installTok, "list-organizations", false)
	must(installTok, "list-activity", false)
	must(installTok, "create-organization-project", false)
	must(installTok, "list-admin-organizations", true)
	must(installTok, "get-activity-counts", true)
	must(installTok, "list-admin-users", true)
	must(installTok, "list-install-providers", true)
	must(installTok, "list-install-mcp-servers", true)
	must(installTok, "list-harness-images", true)
	// No token of any kind reaches a skills route (IMM-2877): none of the
	// three skills resources is in an allow-list, so a token can neither read,
	// upload nor delete a skill, whatever role or custom set it holds.
	skillRoutes := 0
	for _, r := range routes {
		if !strings.Contains(r.Path, "/skills") {
			continue
		}
		skillRoutes++
		for _, tok := range tokens {
			if reached[tok.name][r.OperationID] {
				t.Errorf("%s reaches the skills route %s %s", tok.name, r.Method, r.Path)
			}
		}
	}
	if skillRoutes != 18 {
		t.Errorf("%d skills routes registered, want 18: the control is broken", skillRoutes)
	}
	// No token reaches a profile route either (IMM-2891).
	profileRoutes := 0
	for _, r := range routes {
		if !strings.Contains(r.Path, "profiles") {
			continue
		}
		profileRoutes++
		for _, tok := range tokens {
			if reached[tok.name][r.OperationID] {
				t.Errorf("%s reaches the profiles route %s %s", tok.name, r.Method, r.Path)
			}
		}
	}
	if profileRoutes != 18 {
		t.Errorf("%d profile routes registered, want 18: the control is broken", profileRoutes)
	}
	// No install token reaches anything that is not a plain global operator read.
	for _, r := range routes {
		if reached[installTok][r.OperationID] && (r.Permission.IsAuthenticated() || server.IsProjectScoped(r.Permission) || server.IsOrganizationScoped(r.Permission)) {
			t.Errorf("the install token reaches %s %s (%v)", r.Method, r.Path, r.Permission)
		}
	}
	// No token reaches a write on the global domain, nor any route a token's allow-list can never hold.
	for _, tok := range tokens {
		for _, r := range routes {
			if reached[tok.name][r.OperationID] && !r.Permission.IsAuthenticated() && !server.IsProjectScoped(r.Permission) && !server.IsOrganizationScoped(r.Permission) &&
				r.Method != http.MethodGet {
				t.Errorf("%s reaches the global write %s %s", tok.name, r.Method, r.Path)
			}
		}
	}
}

// TestPersonalRoutesAreRegisteredRoutes (IMM-2871): every route server.PersonalRoutes
// opens is a route the router registers, so a renamed or removed route cannot
// leave a dead entry that a new route of the same name would silently inherit
// (a personal token's default is deny, and this is the list that is not).
func TestPersonalRoutesAreRegisteredRoutes(t *testing.T) {
	d := specDeps(app.Deps{Sessions: specOnlyStore{}})
	router, err := newRouter(d)
	if err != nil {
		t.Fatal(err)
	}
	registered := map[string]server.RouteInfo{}
	for _, r := range router.Routes() {
		registered[r.Method+" "+r.Path] = r
	}
	routes := server.PersonalRoutes()
	if len(routes) < 10 {
		t.Fatalf("%d personal routes, want at least 10: the control is broken", len(routes))
	}
	for key, scope := range routes {
		r, ok := registered[key]
		if !ok {
			t.Errorf("personal route %q (%s) is not registered", key, scope)
			continue
		}
		// A personal token reads and sends messages: never a route of the
		// global domain, an organization, or the token and settings routes.
		// The one exception is manage_workflows (IMM-3079): the organization's
		// workflow routes, which are organization-scoped and write.
		orgWorkflow := scope == db.PersonalScopeManageWorkflows && server.IsOrganizationScoped(r.Permission)
		if !r.Permission.IsAuthenticated() && !server.IsProjectScoped(r.Permission) && !orgWorkflow && r.Method != http.MethodGet {
			t.Errorf("personal route %q opens a %v route", key, r.Permission)
		}
		if scope == db.PersonalScopeManageWorkflows && !strings.Contains(r.Path, "/workflow") {
			t.Errorf("manage_workflows opens %q, which is not a workflow route", key)
		}
		if scope == db.PersonalScopeRunWorkflows && !strings.Contains(r.Path, "/workflow") {
			t.Errorf("run_workflows opens %q, which is not a workflow route", key)
		}
		if scope == db.PersonalScopeReadSessions && r.Method != http.MethodGet {
			t.Errorf("read_sessions opens the write %q", key)
		}
		if strings.Contains(r.Path, "/tokens") || strings.Contains(r.Path, "/admin/") || strings.HasPrefix(r.Path, server.MePath+"/") || r.Path == server.MePath {
			t.Errorf("personal route %q is an admin, token or account route", key)
		}
	}
}

func byOperation(routes []server.RouteInfo) map[string]server.RouteInfo {
	out := map[string]server.RouteInfo{}
	for _, r := range routes {
		out[r.OperationID] = r
	}
	return out
}
