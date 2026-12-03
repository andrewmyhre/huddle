package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/mcpclient"
)

// The tools routes (IMM-2870): a project chooses which of a server's tools
// its sessions load.

func toolsPath(project, id string) string { return mcpPath(project, id) + "/tools" }

func (rig *mcpRegistryRig) addServer(r sqlc.ProjectMcpServer) string {
	id, _ := newUUID()
	r.ID, r.Url, r.Transport, r.AuthKind, r.Enabled = id, "https://api.example.com/mcp", "http", "none", true
	rig.store.rows = append(rig.store.rows, r)
	return uuidString(id)
}

func decodeTools(t *testing.T, rec *httptest.ResponseRecorder) ProjectMCPToolsBody {
	t.Helper()
	var out ProjectMCPToolsBody
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("%v: %s", err, rec.Body)
	}
	return out
}

func TestProjectToolsSelectionRoundTrip(t *testing.T) {
	rig := newMCPRegistryRig(t)
	pid := mustUUID(t, rig.project)
	own := rig.addServer(sqlc.ProjectMcpServer{ProjectID: pid, Name: "todoist"})
	inherited := rig.addServer(sqlc.ProjectMcpServer{Name: "wiki"})
	for _, id := range []string{own, inherited} {
		// Default: all tools.
		rec := rig.do(http.MethodGet, toolsPath(rig.project, id), "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET = %d: %s", rec.Code, rec.Body)
		}
		if b := decodeTools(t, rec); !b.All || len(b.Selected) != 0 || b.Selected == nil {
			t.Fatalf("default = %+v, want all with an empty non-null selected", b)
		}
		rec = rig.do(http.MethodPut, toolsPath(rig.project, id), `{"all":false,"tools":["b","a","b"]}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("PUT = %d: %s", rec.Code, rec.Body)
		}
		if b := decodeTools(t, rec); b.All || strings.Join(b.Selected, ",") != "b,a" {
			t.Fatalf("saved = %+v", b)
		}
		if b := decodeTools(t, rig.do(http.MethodGet, toolsPath(rig.project, id), "")); b.All || strings.Join(b.Selected, ",") != "b,a" {
			t.Fatalf("read back = %+v", b)
		}
	}
	// Replacing is a replacement, not a merge.
	rec := rig.do(http.MethodPut, toolsPath(rig.project, own), `{"all":false,"tools":["c"]}`)
	if b := decodeTools(t, rec); strings.Join(b.Selected, ",") != "c" {
		t.Fatalf("replace = %+v", b)
	}
	// All tools removes the row.
	rec = rig.do(http.MethodPut, toolsPath(rig.project, own), `{"all":true,"tools":["ignored"]}`)
	if b := decodeTools(t, rec); !b.All || len(b.Selected) != 0 {
		t.Fatalf("all = %+v", b)
	}
	if _, ok := rig.store.selections[mustUUID(t, own)]; ok {
		t.Fatal("All tools left a stored selection")
	}
	// Only the changes are audited: two saves and a replace, then one clear, and a no-op clear is silent.
	rig.do(http.MethodPut, toolsPath(rig.project, own), `{"all":true}`)
	a := strings.Join(rig.audits(t), "|")
	if strings.Count(a, "mcp_server set todoist tools") != 2 || strings.Count(a, "mcp_server delete todoist tools") != 1 || strings.Count(a, "wiki tools") != 1 {
		t.Fatalf("audit = %s", a)
	}
}

func TestProjectToolsRefusals(t *testing.T) {
	rig := newMCPRegistryRig(t)
	pid := mustUUID(t, rig.project)
	org := rig.store.projects[pid].OrganizationID
	otherOrg, _ := newUUID()
	own := rig.addServer(sqlc.ProjectMcpServer{ProjectID: pid, Name: "own"})
	elsewhere := rig.addServer(sqlc.ProjectMcpServer{OrganizationID: otherOrg, Name: "elsewhere"})
	personal := rig.addServer(sqlc.ProjectMcpServer{OwnerUserID: pgtype.Text{String: testSub, Valid: true}, Name: "my_x"})
	shadowed := rig.addServer(sqlc.ProjectMcpServer{OrganizationID: org, Name: "dup"})
	rig.addServer(sqlc.ProjectMcpServer{ProjectID: pid, Name: "dup"})
	unknown, _ := newUUID()
	for name, id := range map[string]string{"another organization": elsewhere, "personal": personal, "shadowed": shadowed, "unknown": uuidString(unknown)} {
		if rec := rig.do(http.MethodGet, toolsPath(rig.project, id), ""); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", name, rec.Code)
		}
		if rec := rig.do(http.MethodPut, toolsPath(rig.project, id), `{"all":false,"tools":["a"]}`); rec.Code != http.StatusNotFound {
			t.Errorf("PUT %s = %d, want 404", name, rec.Code)
		}
	}
	for name, body := range map[string]string{
		"none":    `{"all":false}`,
		"empty":   `{"all":false,"tools":[]}`,
		"blank":   `{"all":false,"tools":[""]}`,
		"control": `{"all":false,"tools":["a\nb"]}`,
		"long":    `{"all":false,"tools":["` + strings.Repeat("a", 129) + `"]}`,
	} {
		if rec := rig.do(http.MethodPut, toolsPath(rig.project, own), body); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("PUT %s = %d, want 422: %s", name, rec.Code, rec.Body)
		}
	}
	if len(rig.store.selections) != 0 {
		t.Errorf("a refused write stored a selection: %v", rig.store.selections)
	}
	if a := rig.audits(t); len(a) != 0 {
		t.Errorf("a refused write was audited: %v", a)
	}
}

func TestProjectToolsPermissions(t *testing.T) {
	rig := newMCPRegistryRig(t)
	id := rig.addServer(sqlc.ProjectMcpServer{ProjectID: mustUUID(t, rig.project), Name: "own"})
	rig.grant(mcpRead, projectsRead)
	if rec := rig.do(http.MethodGet, toolsPath(rig.project, id), ""); rec.Code != http.StatusOK {
		t.Errorf("a reader GET = %d, want 200", rec.Code)
	}
	if rec := rig.do(http.MethodPut, toolsPath(rig.project, id), `{"all":true}`); rec.Code != http.StatusForbidden {
		t.Errorf("a reader PUT = %d, want 403", rec.Code)
	}
	rig.grant(mcpPatch, projectsRead)
	if rec := rig.do(http.MethodGet, toolsPath(rig.project, id), ""); rec.Code != http.StatusForbidden {
		t.Errorf("GET without Read = %d, want 403", rec.Code)
	}
}

type toolListServers struct{ cfg MCPServerConfig }

func (f toolListServers) MCPServer(context.Context, string, string) (MCPServerConfig, bool, error) {
	return f.cfg, true, nil
}
func (f toolListServers) SetMCPServerStatus(context.Context, MCPStatusChange) error { return nil }

func TestProjectToolsListsTheServersTools(t *testing.T) {
	rig := newMCPRegistryRig(t)
	id := rig.addServer(sqlc.ProjectMcpServer{ProjectID: mustUUID(t, rig.project), Name: "todoist"})
	client := &fakeMCPClient{listFn: func(context.Context) (json.RawMessage, error) {
		return json.RawMessage(`[{"name":"add_tasks","description":"` + strings.Repeat("d", 400) + `"},{"name":"find_tasks"},{"name":""}]`), nil
	}}
	rig.api.WithMCPToolLister(toolListServers{MCPServerConfig{URL: "https://t.example/mcp", Enabled: true}}, client)
	rig.do(http.MethodPut, toolsPath(rig.project, id), `{"all":false,"tools":["gone_tool"]}`)
	b := decodeTools(t, rig.do(http.MethodGet, toolsPath(rig.project, id), ""))
	if b.ToolsError != "" || len(b.Tools) != 2 || b.Tools[0].Name != "add_tasks" || b.Tools[1].Name != "find_tasks" {
		t.Fatalf("tools = %+v", b)
	}
	if len(b.Tools[0].Description) != 300 {
		t.Errorf("description is %d bytes, want it cut to 300", len(b.Tools[0].Description))
	}
	// A saved name the server no longer lists stays selected.
	if strings.Join(b.Selected, ",") != "gone_tool" {
		t.Errorf("selected = %v", b.Selected)
	}
	if k := client.keys[0]; k.Project != rig.project || k.Server != "todoist" {
		t.Errorf("listed with key %+v", k)
	}
}

func TestProjectToolsListFailuresAreFixedWords(t *testing.T) {
	rig := newMCPRegistryRig(t)
	id := rig.addServer(sqlc.ProjectMcpServer{ProjectID: mustUUID(t, rig.project), Name: "todoist"})
	rig.do(http.MethodPut, toolsPath(rig.project, id), `{"all":false,"tools":["a"]}`)
	secret := "https://leak.example/?token=SECRETVALUE"
	cases := map[string]struct {
		err  error
		cfg  MCPServerConfig
		want string
	}{
		"needs auth":  {mcpclient.ErrNeedsAuth, MCPServerConfig{Enabled: true}, mcpToolsErrNeedsAuth},
		"timeout":     {mcpclient.ErrTimeout, MCPServerConfig{Enabled: true}, mcpToolsErrTimeout},
		"too large":   {mcpclient.ErrTooLarge, MCPServerConfig{Enabled: true}, mcpToolsErrTooLarge},
		"unreachable": {errors.New(secret), MCPServerConfig{Enabled: true}, mcpToolsErrUnreachable},
		"disabled":    {nil, MCPServerConfig{Enabled: false}, mcpToolsErrDisabled},
	}
	for name, c := range cases {
		err := c.err
		rig.api.WithMCPToolLister(toolListServers{c.cfg}, &fakeMCPClient{listFn: func(context.Context) (json.RawMessage, error) { return nil, err }})
		rec := rig.do(http.MethodGet, toolsPath(rig.project, id), "")
		b := decodeTools(t, rec)
		if rec.Code != http.StatusOK || b.ToolsError != c.want || len(b.Tools) != 0 || strings.Join(b.Selected, ",") != "a" {
			t.Errorf("%s: %d %+v, want 200 with %q and the selection kept", name, rec.Code, b, c.want)
		}
		if strings.Contains(rec.Body.String(), "SECRETVALUE") {
			t.Errorf("%s: the error text reached the answer", name)
		}
	}
	// Not wired: the same answer shape, in words.
	rig.api.toolServers, rig.api.toolClient = nil, nil
	if b := decodeTools(t, rig.do(http.MethodGet, toolsPath(rig.project, id), "")); b.ToolsError != mcpToolsErrNotAvailable {
		t.Errorf("unwired = %+v", b)
	}
	// A list that is not an array is unreadable, not an empty list.
	rig.api.WithMCPToolLister(toolListServers{MCPServerConfig{Enabled: true}}, &fakeMCPClient{listFn: func(context.Context) (json.RawMessage, error) { return json.RawMessage(`{"tools":[]}`), nil }})
	if b := decodeTools(t, rig.do(http.MethodGet, toolsPath(rig.project, id), "")); b.ToolsError != mcpToolsErrUnreadable {
		t.Errorf("object list = %+v", b)
	}
}
