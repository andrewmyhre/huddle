package server

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

const threeTools = `[{"name":"add_tasks","description":"a","inputSchema":{"type":"object","x-keep":true}},{"name":"find_tasks"},{"name":"delete_object"}]`

func TestFilterMCPTools(t *testing.T) {
	got, err := filterMCPTools(json.RawMessage(threeTools), []string{"delete_object", "add_tasks", "gone"})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	var all []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(got, &all); err != nil {
		t.Fatal(err)
	}
	for _, x := range all {
		names = append(names, x.Name)
	}
	// The server's order, never the selection's; a name it does not list adds nothing.
	if strings.Join(names, ",") != "add_tasks,delete_object" {
		t.Fatalf("kept %v", names)
	}
	if !strings.Contains(string(got), `"x-keep":true`) {
		t.Fatalf("a kept tool was rewritten: %s", got)
	}
	// An empty keep list is a valid empty array, never null.
	if got, _ := filterMCPTools(json.RawMessage(threeTools), []string{"zzz"}); string(got) != "[]" {
		t.Fatalf("nothing kept = %s, want []", got)
	}
	for _, bad := range []string{`{"tools":[]}`, `[1]`, `nope`} {
		if _, err := filterMCPTools(json.RawMessage(bad), []string{"a"}); err == nil {
			t.Errorf("filterMCPTools(%s) did not fail", bad)
		}
	}
}

func TestValidMCPToolSelection(t *testing.T) {
	got, err := validMCPToolSelection([]string{"b", "a", "b"})
	if err != nil || strings.Join(got, ",") != "b,a" {
		t.Fatalf("got %v, %v; want b,a (repeats dropped, order kept)", got, err)
	}
	many := make([]string, 501)
	for i := range many {
		many[i] = "t" + strings.Repeat("x", i%50) + string(rune('a'+i%26)) + strings.Repeat("y", i/26)
	}
	for name, in := range map[string][]string{
		"none":     nil,
		"empty":    {""},
		"long":     {strings.Repeat("a", 129)},
		"control":  {"a\nb"},
		"del":      {"a\x7fb"},
		"bad utf8": {"a\xffb"},
		"too many": many,
	} {
		if _, err := validMCPToolSelection(in); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, err := validMCPToolSelection([]string{strings.Repeat("a", 128)}); err != nil {
		t.Errorf("a 128 byte name was refused: %v", err)
	}
}

func TestMCPServerConfigToolAllowed(t *testing.T) {
	if !(MCPServerConfig{}).toolAllowed("anything") {
		t.Fatal("an unrestricted server refused a tool")
	}
	c := MCPServerConfig{ToolsLimited: true, Tools: []string{"a"}}
	if !c.toolAllowed("a") || c.toolAllowed("b") || c.toolAllowed("A") || c.toolAllowed("") {
		t.Fatal("a restricted server allows only the exact names")
	}
	// Restricted with nothing selected offers nothing, not everything.
	if (MCPServerConfig{ToolsLimited: true}).toolAllowed("a") {
		t.Fatal("a restricted server with no tools allowed a tool")
	}
}

func TestMCPToolsEnvValue(t *testing.T) {
	sel := map[string][]string{"todoist": {"add_tasks", "find_tasks"}, "other": {"x"}, "gone": {"y"}}
	got := mcpToolsEnvValue(sel, []string{"todoist", "plain", "other"})
	var m map[string][]string
	if err := json.Unmarshal([]byte(got), &m); err != nil {
		t.Fatal(err)
	}
	if len(m) != 2 || strings.Join(m["todoist"], ",") != "add_tasks,find_tasks" || m["other"][0] != "x" || m["gone"] != nil {
		t.Fatalf("env = %s: want only launched, restricted servers", got)
	}
	if v := mcpToolsEnvValue(sel, []string{"plain"}); v != "" {
		t.Fatalf("no restricted server launched but env = %q", v)
	}
	if v := mcpToolsEnvValue(nil, []string{"todoist"}); v != "" {
		t.Fatalf("no selections but env = %q", v)
	}
}

func TestMCPLaunchCarriesToolSelection(t *testing.T) {
	rig := newMCPRig(t)
	rig.tools = map[string][]string{"monarch": {"get"}, "unlaunched": {"z"}}
	_, s := rig.run(t, false, "monarch", "other")
	var m map[string][]string
	if err := json.Unmarshal([]byte(s.spec.Env[MCPToolsEnv]), &m); err != nil || len(m) != 1 || m["monarch"][0] != "get" {
		t.Fatalf("%s = %q (%v)", MCPToolsEnv, s.spec.Env[MCPToolsEnv], err)
	}
	// No selection, no variable: a harness of the old launch config sees nothing new.
	rig2 := newMCPRig(t)
	_, s2 := rig2.run(t, false, "monarch")
	if v, ok := s2.spec.Env[MCPToolsEnv]; ok {
		t.Fatalf("%s = %q with no selection", MCPToolsEnv, v)
	}
	// An unattended session has no servers and so no selection.
	rig3 := newMCPRig(t)
	rig3.launcher.caps = unattendedCaps()
	rig3.tools = map[string][]string{"monarch": {"get"}}
	_, s3 := rig3.run(t, true, "monarch")
	if v, ok := s3.spec.Env[MCPToolsEnv]; ok {
		t.Fatalf("an unattended session was given %s = %q", MCPToolsEnv, v)
	}
}

func TestMCPProxyFiltersListAndRefusesUnselectedCalls(t *testing.T) {
	rig := newMCPRig(t)
	rig.client.listFn = func(context.Context) (json.RawMessage, error) { return json.RawMessage(threeTools), nil }
	cfg := rig.servers.servers["monarch"]
	cfg.ToolsLimited, cfg.Tools = true, []string{"find_tasks"}
	rig.servers.servers["monarch"] = cfg
	_, s := rig.run(t, false, "monarch", "other")

	s.send(mcpListMsg("l1", "monarch"))
	l := s.waitMCPList(t, "l1")
	if l.GetError() != "" || strings.Contains(l.GetToolsJson(), "add_tasks") || strings.Contains(l.GetToolsJson(), "delete_object") || !strings.Contains(l.GetToolsJson(), "find_tasks") {
		t.Fatalf("list = %+v, want only find_tasks", l)
	}

	// A call to an unselected tool is refused and nothing is dialled.
	before := rig.client.callCount()
	s.send(mcpCallMsg("c1", "monarch", "delete_object", `{}`))
	c := s.waitMCPCall(t, "c1")
	if c.GetError() == "" || c.GetErrorKind() != harnessv1.McpErrorKind_MCP_ERROR_KIND_INTERNAL || c.GetContentJson() != "" || !strings.Contains(c.GetError(), "not selected") {
		t.Fatalf("call = %+v, want a refusal", c)
	}
	if rig.client.callCount() != before {
		t.Fatal("the remote server was dialled for an unselected tool")
	}
	// The selected tool goes through.
	s.send(mcpCallMsg("c2", "monarch", "find_tasks", `{}`))
	if c := s.waitMCPCall(t, "c2"); c.GetError() != "" || c.GetContentJson() == "" {
		t.Fatalf("selected call = %+v", c)
	}
	// A server with no selection is untouched.
	s.send(mcpCallMsg("c3", "other", "anything", `{}`))
	if c := s.waitMCPCall(t, "c3"); c.GetError() != "" {
		t.Fatalf("unrestricted call = %+v", c)
	}
}

func TestMCPProxyListWithAnUnreadableAnswerIsAnErrorNotAPassThrough(t *testing.T) {
	rig := newMCPRig(t)
	rig.client.listFn = func(context.Context) (json.RawMessage, error) { return json.RawMessage(`{"tools":[]}`), nil }
	cfg := rig.servers.servers["monarch"]
	cfg.ToolsLimited, cfg.Tools = true, []string{"x"}
	rig.servers.servers["monarch"] = cfg
	_, s := rig.run(t, false, "monarch")
	s.send(mcpListMsg("l1", "monarch"))
	l := s.waitMCPList(t, "l1")
	if l.GetError() == "" || l.GetToolsJson() != "" {
		t.Fatalf("list = %+v: a selection must never be applied by passing an unreadable list through", l)
	}
}

func toolSelectionStore(t *testing.T) (*MCPStore, *fakeMCPQueries, sqlc.ProjectMcpServer, sqlc.ProjectMcpServer) {
	t.Helper()
	a, _ := newUUID()
	b, _ := newUUID()
	todoist := sqlc.ProjectMcpServer{ID: a, Name: "todoist", Url: "https://t.example/mcp", Transport: "http", AuthKind: "none", Enabled: true, Status: "connected"}
	plain := sqlc.ProjectMcpServer{ID: b, Name: "plain", Url: "https://p.example/mcp", Transport: "http", AuthKind: "none", Enabled: true, Status: "connected"}
	q := &fakeMCPQueries{rows: map[string]sqlc.ProjectMcpServer{"todoist": todoist, "plain": plain}}
	return NewMCPStore(q, fakeSecretOpener{}, nil), q, todoist, plain
}

func TestMCPStoreCarriesTheToolSelection(t *testing.T) {
	s, q, todoist, _ := toolSelectionStore(t)
	ctx := context.Background()
	q.selections = map[pgtype.UUID][]string{todoist.ID: {"add_tasks"}}
	got, ok, err := s.MCPServer(ctx, testProject, "todoist")
	if err != nil || !ok || !got.ToolsLimited || len(got.Tools) != 1 || got.Tools[0] != "add_tasks" {
		t.Fatalf("todoist = %+v %v %v", got, ok, err)
	}
	plain, _, _ := s.MCPServer(ctx, testProject, "plain")
	if plain.ToolsLimited || plain.Tools != nil {
		t.Fatalf("a server with no row was restricted: %+v", plain)
	}
	// A selection that cannot be read fails the lookup: the proxy never falls back to every tool.
	q.selErr = errors.New("db down")
	if _, ok, err := s.MCPServer(ctx, testProject, "todoist"); err == nil || ok {
		t.Fatalf("lookup with an unreadable selection = %v %v, want an error", ok, err)
	}
}

func TestMCPStoreToolSelectionsForALaunch(t *testing.T) {
	s, q, todoist, plain := toolSelectionStore(t)
	ctx := context.Background()
	var pid pgtype.UUID
	_ = pid.Scan(testProject)
	q.selections = map[pgtype.UUID][]string{todoist.ID: {"add_tasks", "find_tasks"}}
	got, err := s.ToolSelections(ctx, pid)
	if err != nil || len(got) != 1 || strings.Join(got["todoist"], ",") != "add_tasks,find_tasks" {
		t.Fatalf("selections = %v %v", got, err)
	}
	// A server the project turned off is not offered, so it has no entry.
	q.off = map[string]bool{"todoist": true}
	if got, _ := s.ToolSelections(ctx, pid); len(got) != 0 {
		t.Fatalf("a turned-off server has a selection: %v", got)
	}
	q.off = nil
	// A personal server never carries one, even if a row names its id.
	q.tiers = map[string]string{"plain": MCPTierPersonal}
	q.selections[plain.ID] = []string{"x"}
	if got, _ := s.ToolSelections(ctx, pid); got["plain"] != nil {
		t.Fatalf("a personal server has a selection: %v", got)
	}
	q.selErr = errors.New("db down")
	if _, err := s.ToolSelections(ctx, pid); err == nil {
		t.Fatal("an unreadable selection was reported as none")
	}
}

func TestWithMCPServersCarriesTheToolSelections(t *testing.T) {
	var project pgtype.UUID
	_ = project.Scan(testProject)
	a := &SessionAPI{log: zap.NewNop()}
	a.WithMCPServers(func(context.Context, pgtype.UUID) ([]string, error) { return []string{"todoist"}, nil })
	if p := a.withMCPServers(context.Background(), project, mcpLaunch{}, labPlan{}); p.mcpTools != nil {
		t.Fatalf("selections with none wired: %v", p.mcpTools)
	}
	a.WithMCPToolSelections(func(_ context.Context, got pgtype.UUID) (map[string][]string, error) {
		if got != project {
			t.Errorf("selections read for project %v, want %v", got, project)
		}
		return map[string][]string{"todoist": {"add_tasks"}}, nil
	})
	if p := a.withMCPServers(context.Background(), project, mcpLaunch{}, labPlan{}); strings.Join(p.mcpTools["todoist"], ",") != "add_tasks" {
		t.Fatalf("plan selections = %v", p.mcpTools)
	}
	// A selection that cannot be read launches without one, and never blocks the launch: the proxy still enforces the stored choice.
	a.WithMCPToolSelections(func(context.Context, pgtype.UUID) (map[string][]string, error) { return nil, errors.New("db down") })
	p := a.withMCPServers(context.Background(), project, mcpLaunch{}, labPlan{})
	if len(p.mcpTools) != 0 || strings.Join(p.mcpServers, ",") != "todoist" {
		t.Fatalf("a failed selection read gave %v with servers %v", p.mcpTools, p.mcpServers)
	}
}

func TestMCPStoreGivesAPersonalServerNoSelection(t *testing.T) {
	pid := mustUUID(t, "00000000-0000-4000-8000-0000000000b6")
	q := &fakeMCPQueries{
		rows:       map[string]sqlc.ProjectMcpServer{},
		personal:   map[string][]sqlc.ProjectMcpServer{"alice": {{ID: pid, Name: "my_gmail", Url: "https://mail.example/mcp", Transport: "http", AuthKind: "none", Enabled: true}}},
		selections: map[pgtype.UUID][]string{pid: {"only_this"}},
	}
	s := NewMCPStore(q, fakeSecretOpener{}, nil)
	got, ok, err := s.MCPServer(withMCPOwner(context.Background(), "alice"), testProject, "my_gmail")
	if err != nil || !ok || got.Tier != MCPTierPersonal {
		t.Fatalf("my_gmail = %+v %v %v", got, ok, err)
	}
	if got.ToolsLimited || got.Tools != nil {
		t.Fatalf("a personal server was restricted by a selection row: %+v", got)
	}
}
