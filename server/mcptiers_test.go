package server

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/mcpclient"
)

// The launch union and the proxy's tier resolution (IMM-2743, plan item 4c):
// the session's launch list and every proxied call read one effective list.

func tierRow(t *testing.T, name, url string, enabled bool) sqlc.ProjectMcpServer {
	t.Helper()
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	return sqlc.ProjectMcpServer{ID: id, Name: name, Url: url, Transport: "http", AuthKind: "none", Enabled: enabled, Status: MCPStatusConnected}
}

// tieredStore is a store over an effective list of: a (project), b
// (organization), c (install), shared (organization, shadowed in the real
// query so absent here), dis (organization, its project override is off) and
// own (install, switched off at its own tier). The other organization's
// server and a personal one are not in the list, as the query leaves them out.
func tieredStore(t *testing.T) (*MCPStore, *fakeMCPQueries) {
	t.Helper()
	q := &fakeMCPQueries{
		rows: map[string]sqlc.ProjectMcpServer{
			"a":   tierRow(t, "a", "https://a.example/mcp", true),
			"b":   tierRow(t, "b", "https://b.example/mcp", true),
			"c":   tierRow(t, "c", "https://c.example/mcp", true),
			"dis": tierRow(t, "dis", "https://dis.example/mcp", true),
			"own": tierRow(t, "own", "https://own.example/mcp", false),
		},
		tiers: map[string]string{"b": MCPTierOrganization, "c": MCPTierInstall, "dis": MCPTierOrganization, "own": MCPTierInstall},
		off:   map[string]bool{"dis": true},
	}
	return NewMCPStore(q, fakeSecretOpener{values: map[string]string{"K": "v"}}, zap.NewNop()), q
}

// The launch lists every effective server that is on, of every tier, once,
// sorted; one switched off by an override or by its own tier is not listed.
func TestMCPLaunchUnionListsEffectiveEnabledServers(t *testing.T) {
	s, _ := tieredStore(t)
	var project pgtype.UUID
	_ = project.Scan(testProject)
	names, err := s.EnabledNames(context.Background(), project)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a", "b", "c"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("launch names = %v, want %v", names, want)
	}
}

func TestMCPLaunchUnionReadError(t *testing.T) {
	s, q := tieredStore(t)
	q.listErr = errors.New("db down")
	var project pgtype.UUID
	_ = project.Scan(testProject)
	if _, err := s.EnabledNames(context.Background(), project); err == nil {
		t.Fatal("a failed read listed servers")
	}
	if _, _, err := s.MCPServer(context.Background(), testProject, "a"); err == nil {
		t.Fatal("a failed read resolved a server")
	}
}

// The proxy resolves a name to the row of its tier, with Enabled the
// server's flag and the project's override together, and a name outside the
// effective list is not found at all.
func TestMCPStoreResolvesEveryTier(t *testing.T) {
	s, _ := tieredStore(t)
	ctx := context.Background()
	for name, url := range map[string]string{"a": "https://a.example/mcp", "b": "https://b.example/mcp", "c": "https://c.example/mcp"} {
		cfg, ok, err := s.MCPServer(ctx, testProject, name)
		if err != nil || !ok || !cfg.Enabled || cfg.URL != url {
			t.Errorf("%s = %+v, %v, %v", name, cfg, ok, err)
		}
	}
	for _, name := range []string{"dis", "own"} {
		cfg, ok, _ := s.MCPServer(ctx, testProject, name)
		if !ok || cfg.Enabled {
			t.Errorf("%s: found %v, enabled %v; a server turned off is found but not enabled", name, ok, cfg.Enabled)
		}
	}
	for _, name := range []string{"theirs", "my_mine", "", "A"} {
		if _, ok, _ := s.MCPServer(ctx, testProject, name); ok {
			t.Errorf("%q resolved, but it is not in the effective list", name)
		}
	}
}

// A header secret is a project secret, so only a project server reads one: an
// organization or install server's header credential is missing until its
// tiers have a store of their own (plan 4d), and never the session's
// project's secret of the same name.
func TestMCPHeaderSecretOnlyForProjectTier(t *testing.T) {
	s, q := tieredStore(t)
	for _, name := range []string{"a", "b", "c"} {
		r := q.rows[name]
		r.AuthKind = "header"
		r.HeaderName = pgtype.Text{String: "X-Key", Valid: true}
		r.HeaderSecretName = pgtype.Text{String: "K", Valid: true}
		q.rows[name] = r
	}
	ctx := context.Background()
	a, _, _ := s.MCPServer(ctx, testProject, "a")
	h, err := a.Credentials.Headers(ctx, false)
	if err != nil || h.Get("X-Key") != "v" {
		t.Fatalf("project header server: %v, %v", h, err)
	}
	for _, name := range []string{"b", "c"} {
		cfg, _, _ := s.MCPServer(ctx, testProject, name)
		if h, err := cfg.Credentials.Headers(ctx, false); !errors.Is(err, mcpclient.ErrCredentialMissing) || len(h) != 0 {
			t.Errorf("%s header = %v, %v; want the credential missing", name, h, err)
		}
	}
}

// A call's status write reaches a project server. For an organization or
// install server (one row shared by many projects) only a dead grant
// (needs_auth) is written, to the shared row; a per-call error is not. A
// personal server's is skipped (not yet routed). No error either way.
func TestMCPStatusWriteOnlyForProjectTier(t *testing.T) {
	s, q := tieredStore(t)
	ctx := context.Background()
	for name, want := range map[string]int{"a": 1, "b": 0, "c": 0} {
		before := len(q.sets) + len(q.shared)
		cfg, _, _ := s.MCPServer(ctx, testProject, name)
		if cfg.Tier == "" {
			t.Fatalf("%s: the config carries no tier", name)
		}
		err := s.SetMCPServerStatus(ctx, MCPStatusChange{ProjectID: testProject, Name: name, ServerID: cfg.ID, Tier: cfg.Tier, SeenStatus: "connected", Status: MCPStatusError, Kind: MCPDetailUnreachable})
		if err != nil || len(q.sets)+len(q.shared)-before != want {
			t.Errorf("%s (%s): %d writes, %v; want %d", name, cfg.Tier, len(q.sets)+len(q.shared)-before, err, want)
		}
	}
	// A personal server and a change with no tier are skipped as well.
	for _, tier := range []string{MCPTierPersonal, ""} {
		before := len(q.sets)
		if err := s.SetMCPServerStatus(ctx, MCPStatusChange{ProjectID: testProject, Name: "a", ServerID: "x", Tier: tier, Status: MCPStatusError, Kind: MCPDetailUnreachable}); err != nil || len(q.sets) != before {
			t.Errorf("tier %q wrote: %v", tier, err)
		}
	}
	// A dead grant on a shared server is written to the shared row, once.
	for _, name := range []string{"b", "c"} {
		cfg, _, _ := s.MCPServer(ctx, testProject, name)
		before := len(q.shared)
		if err := s.SetMCPServerStatus(ctx, MCPStatusChange{ProjectID: testProject, Name: name, ServerID: cfg.ID, Tier: cfg.Tier, SeenStatus: "connected", Status: MCPStatusNeedsAuth, Kind: MCPDetailRefreshFailed}); err != nil || len(q.shared)-before != 1 {
			t.Fatalf("%s: dead grant wrote %d shared rows, %v; want 1", name, len(q.shared)-before, err)
		}
		if got := q.shared[len(q.shared)-1]; uuidString(got.ID) != cfg.ID || got.Status != MCPStatusNeedsAuth || got.StatusDetail != MCPDetailRefreshFailed.Text() {
			t.Errorf("%s: shared write %+v", name, got)
		}
	}
	if len(q.sets) != 1 {
		t.Errorf("a dead grant on a shared server reached the project-row write: %d sets", len(q.sets))
	}
	if got := q.sets[0]; uuidString(got.ProjectID) != testProject {
		t.Errorf("the project is not passed through: %+v", got)
	}
}

// A failing call through an organization or install server, over the
// proxy, leaves the shared row's status untouched.
func TestMCPFailingSharedServerCallLeavesItsStatus(t *testing.T) {
	s, q := tieredStore(t)
	rig := newMCPRig(t)
	rig.client.callFn = func(context.Context, string, json.RawMessage) (*mcpclient.CallResult, error) {
		return nil, mcpclient.ErrUnreachable
	}
	rig.runner.mcp = &mcpProxy{servers: s, client: rig.client}
	_, sess := rig.run(t, false, "a", "b", "c")
	for _, n := range []string{"b", "c", "a"} {
		sess.send(mcpCallMsg("f-"+n, n, "t", "{}"))
		sess.waitMCPCall(t, "f-"+n)
	}
	waitUntil(t, "the project server's status write", func() bool {
		q.mu.Lock()
		defer q.mu.Unlock()
		return len(q.sets) >= 1
	})
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.sets) != 1 || q.sets[0].ID != q.rows["a"].ID {
		t.Fatalf("status writes = %+v, want only the project server's", q.sets)
	}
}

// A session cannot reach a server outside its effective list by calling the
// proxy directly, even naming it in its launch config: another organization's
// server, a personal one, a disabled override and a server off at its tier all
// answer NOT_CONFIGURED and nothing is dialled; a tier's server in the list
// is dialled at its own url.
func TestMCPProxyRefusesWhatIsOutsideTheEffectiveList(t *testing.T) {
	s, _ := tieredStore(t)
	rig := newMCPRig(t)
	rig.runner.mcp = &mcpProxy{servers: s, client: rig.client}
	// every name is in the launch config, as a forged or stale one could be.
	_, sess := rig.run(t, false, "a", "b", "c", "dis", "own", "theirs", "my_mine")
	for _, name := range []string{"theirs", "my_mine", "dis", "own"} {
		id := "list-" + name
		sess.send(mcpListMsg(id, name))
		if res := sess.waitMCPList(t, id); res.GetErrorKind() != harnessv1.McpErrorKind_MCP_ERROR_KIND_NOT_CONFIGURED || res.GetToolsJson() != "" {
			t.Errorf("list %s = %+v, want NOT_CONFIGURED", name, res)
		}
		sess.send(mcpCallMsg("call-"+id, name, "t", "{}"))
		if res := sess.waitMCPCall(t, "call-"+id); res.GetErrorKind() != harnessv1.McpErrorKind_MCP_ERROR_KIND_NOT_CONFIGURED || res.GetContentJson() != "" {
			t.Errorf("call %s = %+v, want NOT_CONFIGURED", name, res)
		}
	}
	if n := rig.client.callCount(); n != 0 {
		t.Fatalf("the remote client was reached %d times for servers outside the list", n)
	}
	for _, name := range []string{"a", "b", "c"} {
		id := "ok-" + name
		sess.send(mcpCallMsg(id, name, "t", "{}"))
		if res := sess.waitMCPCall(t, id); res.GetErrorKind() != 0 {
			t.Errorf("call %s = %+v, want an answer", name, res)
		}
	}
	rig.client.mu.Lock()
	defer rig.client.mu.Unlock()
	if len(rig.client.keys) != 3 {
		t.Fatalf("dialled %d servers, want 3", len(rig.client.keys))
	}
}

// The collision rule for the personal tier's my_ names: a personal server
// shadows a shared server of the same my_ name, a shared my_ server with no
// personal twin is listed as before, and a non-my_ name is never shadowed.
func TestPersonalShadow(t *testing.T) {
	row := func(name, tier string) sqlc.ListEffectiveProjectMCPServersRow {
		return sqlc.ListEffectiveProjectMCPServersRow{ProjectMcpServer: sqlc.ProjectMcpServer{Name: name, Enabled: true}, Tier: tier, EffectiveEnabled: true}
	}
	rows := []sqlc.ListEffectiveProjectMCPServersRow{row("my_monarch", MCPTierProject), row("my_other", MCPTierOrganization), row("wiki", MCPTierInstall)}
	if got := personalShadow(rows, nil); !reflect.DeepEqual(got, rows) {
		t.Fatalf("with no personal servers the list changed: %+v", got)
	}
	// "wiki" is not a my_ name, so a personal row of that name (which the
	// table refuses) must not shadow the shared one.
	personal := []sqlc.ProjectMcpServer{{Name: "my_monarch", Enabled: true}, {Name: "wiki", Enabled: true}}
	tiers := map[string]string{}
	for _, r := range personalShadow(rows, personal) {
		if _, dup := tiers[r.ProjectMcpServer.Name]; dup {
			t.Errorf("%s listed twice", r.ProjectMcpServer.Name)
		}
		tiers[r.ProjectMcpServer.Name] = r.Tier
	}
	if tiers["my_monarch"] != MCPTierPersonal || tiers["my_other"] != MCPTierOrganization || len(tiers) != 3 {
		t.Fatalf("tiers = %v", tiers)
	}
	for _, r := range personalShadow(rows, personal) {
		if r.ProjectMcpServer.Name == "wiki" && r.Tier == MCPTierInstall {
			return
		}
	}
	t.Fatal("the shared wiki was shadowed by a name outside my_")
}
