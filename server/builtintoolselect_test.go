package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// Tool selection for built-in MCP servers (IMM-3001, ADR 0004 section 7A).

// twoToolBuiltin is a built-in server with two tools.
type twoToolBuiltin struct {
	stubBuiltin
}

func (s *twoToolBuiltin) List(context.Context, pgtype.UUID) (string, error) {
	return `[{"name":"post","description":"Post."},{"name":"reply","description":"Reply."}]`, nil
}

// selectionBox is a mutable selection source.
type selectionBox struct {
	mu      sync.Mutex
	limited bool
	tools   []string
	err     error
}

func (b *selectionBox) set(limited bool, tools ...string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.limited, b.tools, b.err = limited, tools, nil
}

func (b *selectionBox) get(context.Context, pgtype.UUID, string) (bool, []string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.limited, b.tools, b.err
}

func listedNames(t *testing.T, raw string) string {
	t.Helper()
	var tools []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(raw), &tools); err != nil {
		t.Fatalf("tools %q: %v", raw, err)
	}
	var n []string
	for _, x := range tools {
		n = append(n, x.Name)
	}
	return strings.Join(n, ",")
}

// TestBuiltinToolSelectionFiltersListAndCall: the default is every tool; a
// selection removes the others from the list and refuses a call to one the
// model saw earlier, without the server seeing it; a change mid-session applies
// at the next list and call; a selection that cannot be read fails closed.
func TestBuiltinToolSelectionFiltersListAndCall(t *testing.T) {
	rig := newMCPRig(t)
	mail := newMailRig(t)
	stub := &twoToolBuiltin{stubBuiltin{on: true}}
	_, s := rig.mailRun(t, mail, "huddle_slack")
	if err := rig.runner.builtins.register("huddle_slack", stub); err != nil {
		t.Fatal(err)
	}
	box := &selectionBox{}
	rig.runner.builtins.setSelection(box.get)

	// Default: no selection, every tool, and any tool callable.
	s.send(mcpListMsg("l1", "huddle_slack"))
	if got := listedNames(t, s.waitMCPList(t, "l1").GetToolsJson()); got != "post,reply" {
		t.Fatalf("default list = %s", got)
	}
	s.send(mcpCallMsg("c1", "huddle_slack", "reply", `{}`))
	if c := s.waitMCPCall(t, "c1"); c.GetError() != "" || c.GetIsError() {
		t.Fatalf("default call = %+v", c)
	}

	// Selected: only post is listed, and reply (seen above) is refused.
	box.set(true, "post")
	s.send(mcpListMsg("l2", "huddle_slack"))
	if got := listedNames(t, s.waitMCPList(t, "l2").GetToolsJson()); got != "post" {
		t.Fatalf("selected list = %s", got)
	}
	before := len(stub.calls)
	s.send(mcpCallMsg("c2", "huddle_slack", "reply", `{}`))
	c2 := s.waitMCPCall(t, "c2")
	if !strings.Contains(c2.GetError(), "is not selected for this project's sessions") || len(stub.calls) != before {
		t.Fatalf("unselected call = %+v, server calls %d -> %d", c2, before, len(stub.calls))
	}
	s.send(mcpCallMsg("c3", "huddle_slack", "post", `{}`))
	if c3 := s.waitMCPCall(t, "c3"); c3.GetError() != "" || len(stub.calls) != before+1 {
		t.Fatalf("selected call = %+v", c3)
	}

	// A selection naming no listed tool lists nothing.
	box.set(true, "gone")
	s.send(mcpListMsg("l3", "huddle_slack"))
	if got := listedNames(t, s.waitMCPList(t, "l3").GetToolsJson()); got != "" {
		t.Fatalf("list = %q", got)
	}

	// Back to all tools.
	box.set(false)
	s.send(mcpListMsg("l4", "huddle_slack"))
	if got := listedNames(t, s.waitMCPList(t, "l4").GetToolsJson()); got != "post,reply" {
		t.Fatalf("cleared list = %s", got)
	}

	// Unreadable: nothing is listed and nothing is called.
	box.mu.Lock()
	box.err = errors.New("db down")
	box.mu.Unlock()
	before = len(stub.calls)
	s.send(mcpListMsg("l5", "huddle_slack"))
	if l := s.waitMCPList(t, "l5"); l.GetToolsJson() != "" || l.GetErrorKind() != harnessv1.McpErrorKind_MCP_ERROR_KIND_INTERNAL {
		t.Fatalf("unreadable list = %+v", l)
	}
	s.send(mcpCallMsg("c4", "huddle_slack", "post", `{}`))
	if c4 := s.waitMCPCall(t, "c4"); c4.GetError() == "" || len(stub.calls) != before {
		t.Fatalf("unreadable call = %+v", c4)
	}
}

// TestHuddleMailHonoursAToolSelection: a project that selected a tool other
// than send_email gets no send_email in the list and no mail from a call; one
// that selected it keeps both.
func TestHuddleMailHonoursAToolSelection(t *testing.T) {
	rig := newMCPRig(t)
	mail := newMailRig(t)
	_, s := rig.mailRun(t, mail, HuddleMailServer)
	box := &selectionBox{}
	rig.runner.builtins.setSelection(box.get)

	box.set(true, "other_tool")
	s.send(mcpListMsg("l1", HuddleMailServer))
	if got := listedNames(t, s.waitMCPList(t, "l1").GetToolsJson()); got != "" {
		t.Fatalf("list = %q, want none", got)
	}
	s.send(mcpCallMsg("c1", HuddleMailServer, "send_email", goodArgs))
	c := s.waitMCPCall(t, "c1")
	if !strings.Contains(c.GetError(), "is not selected") || len(mail.sender.Sent()) != 0 {
		t.Fatalf("call = %+v, sent %d", c, len(mail.sender.Sent()))
	}

	box.set(true, "send_email")
	s.send(mcpListMsg("l2", HuddleMailServer))
	if got := listedNames(t, s.waitMCPList(t, "l2").GetToolsJson()); got != "send_email" {
		t.Fatalf("list = %q", got)
	}
	s.send(mcpCallMsg("c2", HuddleMailServer, "send_email", goodArgs))
	if c2 := s.waitMCPCall(t, "c2"); c2.GetError() != "" || c2.GetIsError() || len(mail.sender.Sent()) != 1 {
		t.Fatalf("selected call = %+v, sent %d", c2, len(mail.sender.Sent()))
	}
}

// TestMCPStoreBuiltinToolSelection: the store reads a built-in's selection by
// name, the launch's selections carry it, and a read failure is an error.
func TestMCPStoreBuiltinToolSelection(t *testing.T) {
	q := &fakeMCPQueries{builtinSelections: map[string][]string{HuddleMailServer: {"send_email"}}}
	st := NewMCPStore(q, nil, nil)
	var p pgtype.UUID
	_ = p.Scan("11111111-1111-4111-8111-111111111111")
	if lim, tools, err := st.BuiltinToolSelection(context.Background(), p, HuddleMailServer); err != nil || !lim || strings.Join(tools, ",") != "send_email" {
		t.Fatalf("mail = %v %v %v", lim, tools, err)
	}
	if lim, _, err := st.BuiltinToolSelection(context.Background(), p, "huddle_slack"); err != nil || lim {
		t.Fatalf("no row must be every tool: %v %v", lim, err)
	}
	sel, err := st.ToolSelections(context.Background(), p)
	if err != nil || strings.Join(sel[HuddleMailServer], ",") != "send_email" {
		t.Fatalf("launch selections = %v %v", sel, err)
	}
	if got := mcpToolsEnvValue(sel, []string{HuddleMailServer}); got != `{"huddle_mail":["send_email"]}` {
		t.Fatalf("env = %s", got)
	}
	q.selErr = errors.New("down")
	if _, _, err := st.BuiltinToolSelection(context.Background(), p, HuddleMailServer); err == nil {
		t.Error("a failed read was taken as every tool")
	}
}

// memBuiltinToolsStore is an in-memory projectBuiltinToolsStore.
type memBuiltinToolsStore struct {
	mu      sync.Mutex
	project pgtype.UUID
	rows    map[string][]string
	audit   []sqlc.ProjectAuditEvent
}

func (m *memBuiltinToolsStore) GetProject(_ context.Context, id pgtype.UUID) (sqlc.Project, error) {
	if id != m.project {
		return sqlc.Project{}, pgx.ErrNoRows
	}
	return sqlc.Project{ID: id}, nil
}
func (m *memBuiltinToolsStore) ListProjectBuiltinToolSelections(_ context.Context, p pgtype.UUID) ([]sqlc.ProjectBuiltinToolSelection, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []sqlc.ProjectBuiltinToolSelection
	for n, tools := range m.rows {
		out = append(out, sqlc.ProjectBuiltinToolSelection{ProjectID: p, BuiltinName: n, Tools: tools})
	}
	return out, nil
}
func (m *memBuiltinToolsStore) inTx(_ context.Context, fn func(projectBuiltinToolsTx) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return fn((*memBuiltinToolsTx)(m))
}

type memBuiltinToolsTx memBuiltinToolsStore

func (t *memBuiltinToolsTx) UpsertProjectBuiltinToolSelection(_ context.Context, a sqlc.UpsertProjectBuiltinToolSelectionParams) error {
	t.rows[a.BuiltinName] = a.Tools
	return nil
}
func (t *memBuiltinToolsTx) DeleteProjectBuiltinToolSelection(_ context.Context, a sqlc.DeleteProjectBuiltinToolSelectionParams) (int64, error) {
	if _, ok := t.rows[a.BuiltinName]; !ok {
		return 0, nil
	}
	delete(t.rows, a.BuiltinName)
	return 1, nil
}
func (t *memBuiltinToolsTx) InsertProjectAuditEvent(_ context.Context, a sqlc.InsertProjectAuditEventParams) error {
	t.audit = append(t.audit, sqlc.ProjectAuditEvent{ProjectID: a.ProjectID, Actor: a.Actor, Kind: a.Kind, Action: a.Action, Subject: a.Subject})
	return nil
}

type builtinToolsRig struct {
	store   *memBuiltinToolsStore
	h       http.Handler
	project string
	authz   *domainGrants
}

func newBuiltinToolsRig(t *testing.T) *builtinToolsRig {
	t.Helper()
	pid, _ := newUUID()
	rig := &builtinToolsRig{authz: &domainGrants{}, project: uuidString(pid), store: &memBuiltinToolsStore{project: pid, rows: map[string][]string{}}}
	log := zap.NewNop()
	api := &ProjectBuiltinMCPToolsAPI{store: rig.store, log: log, lister: func(context.Context, pgtype.UUID, string) ([]MCPToolInfo, string) {
		return []MCPToolInfo{{Name: "post"}, {Name: "reply"}}, ""
	}}
	rig.authz.set(grantsIn(rig.project, mcpRead, mcpPatch))
	r := NewRouter("t", "0").WithAuth(newMemStore(), rig.authz).WithLog(log)
	for _, err := range []error{
		Register(r, Operation{OperationID: "get-builtin-tools", Method: http.MethodGet, Path: ProjectBuiltinMCPToolsPath, Permission: InProject(mcpRead)}, api.Get),
		Register(r, Operation{OperationID: "put-builtin-tools", Method: http.MethodPut, Path: ProjectBuiltinMCPToolsPath, Permission: InProject(mcpPatch)}, api.Put),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	rig.h = mustBuild(t, r, log)
	return rig
}

func (rig *builtinToolsRig) do(method, name, body string) *httptest.ResponseRecorder {
	path := strings.NewReplacer("{"+ProjectIDParam+"}", rig.project, "{name}", name).Replace(ProjectBuiltinMCPToolsPath)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	rig.h.ServeHTTP(rec, req)
	return rec
}

func TestBuiltinToolsRoutes(t *testing.T) {
	rig := newBuiltinToolsRig(t)
	read := func(rec *httptest.ResponseRecorder) ProjectMCPToolsBody {
		t.Helper()
		var b ProjectMCPToolsBody
		if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil {
			t.Fatalf("decode %q: %v", rec.Body.String(), err)
		}
		return b
	}

	// The default: every tool, and the server's tools listed.
	rec := rig.do(http.MethodGet, HuddleMailServer, "")
	if b := read(rec); rec.Code != 200 || !b.All || len(b.Selected) != 0 || len(b.Tools) != 2 {
		t.Fatalf("default = %d %s", rec.Code, rec.Body.String())
	}
	// Select, audited like a user server's.
	rec = rig.do(http.MethodPut, HuddleMailServer, `{"all":false,"tools":["post","post"]}`)
	if b := read(rec); rec.Code != 200 || b.All || strings.Join(b.Selected, ",") != "post" {
		t.Fatalf("put = %d %s", rec.Code, rec.Body.String())
	}
	if len(rig.store.audit) != 1 || rig.store.audit[0].Kind != "mcp_server" || rig.store.audit[0].Action != "set" || rig.store.audit[0].Subject != "huddle_mail tools" || rig.store.audit[0].Actor == "" {
		t.Fatalf("audit = %+v", rig.store.audit)
	}
	if b := read(rig.do(http.MethodGet, HuddleMailServer, "")); b.All || strings.Join(b.Selected, ",") != "post" {
		t.Fatalf("get after put = %+v", b)
	}
	// Another built-in is untouched.
	if b := read(rig.do(http.MethodGet, "huddle_slack", "")); !b.All {
		t.Fatalf("other built-in = %+v", b)
	}
	// Clearing audits a change, and clearing nothing audits nothing.
	rig.do(http.MethodPut, HuddleMailServer, `{"all":true}`)
	rig.do(http.MethodPut, HuddleMailServer, `{"all":true}`)
	if len(rig.store.audit) != 2 || rig.store.audit[1].Action != "delete" {
		t.Fatalf("audit after clear = %+v", rig.store.audit)
	}
	// Refusals: an empty selection, and names that are not built-in servers.
	if rec := rig.do(http.MethodPut, HuddleMailServer, `{"all":false,"tools":[]}`); rec.Code != 422 {
		t.Errorf("empty selection = %d", rec.Code)
	}
	if rec := rig.do(http.MethodPut, "monarch", `{"all":true}`); rec.Code != 404 {
		t.Errorf("project server name = %d", rec.Code)
	}
	if rec := rig.do(http.MethodGet, "huddle_mails", ""); rec.Code != 404 {
		t.Errorf("near name = %d", rec.Code)
	}
	// Read alone cannot write.
	rig.authz.set(grantsIn(rig.project, mcpRead))
	if rec := rig.do(http.MethodPut, HuddleMailServer, `{"all":true}`); rec.Code != 403 {
		t.Errorf("put without Patch = %d", rec.Code)
	}
	if rec := rig.do(http.MethodGet, HuddleMailServer, ""); rec.Code != 200 {
		t.Errorf("get with Read = %d", rec.Code)
	}
}
