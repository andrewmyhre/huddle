package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/mcpclient"
)

// The MCP proxy (IMM-2675): the hub answers a harness's McpListTools and
// McpCallTool only for servers in the session's launch config that the
// project still has enabled, and never says more than a fixed text per kind.

// The fake marshals as the real stream does, so a result that proto3 refuses
// (invalid UTF-8) fails here too; failOnce makes the first send of an id fail.
func (s *fakeLabSession) RespondMCPListTools(_ context.Context, r *harnessv1.McpListToolsResult) error {
	if _, err := proto.Marshal(r); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failOnce[r.GetRequestId()] {
		delete(s.failOnce, r.GetRequestId())
		return errors.New("send failed")
	}
	s.mcpLists = append(s.mcpLists, r)
	return nil
}

func (s *fakeLabSession) RespondMCPCallTool(_ context.Context, r *harnessv1.McpCallToolResult) error {
	if _, err := proto.Marshal(r); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failOnce[r.GetRequestId()] {
		delete(s.failOnce, r.GetRequestId())
		return errors.New("send failed")
	}
	s.mcpCallResults = append(s.mcpCallResults, r)
	return nil
}

func (s *fakeLabSession) waitMCPList(t *testing.T, id string) *harnessv1.McpListToolsResult {
	t.Helper()
	var out *harnessv1.McpListToolsResult
	waitUntil(t, "the MCP list result "+id, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, r := range s.mcpLists {
			if r.GetRequestId() == id {
				out = r
			}
		}
		return out != nil
	})
	return out
}

func (s *fakeLabSession) waitMCPCall(t *testing.T, id string) *harnessv1.McpCallToolResult {
	t.Helper()
	var out *harnessv1.McpCallToolResult
	waitUntil(t, "the MCP call result "+id, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, r := range s.mcpCallResults {
			if r.GetRequestId() == id {
				out = r
			}
		}
		return out != nil
	})
	return out
}

func (s *fakeLabSession) mcpResultCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.mcpLists) + len(s.mcpCallResults)
}

// fakeMCPServers is the store: servers by name, with a count of lookups.
type fakeMCPServers struct {
	mu      sync.Mutex
	servers map[string]MCPServerConfig
	err     error
	lookups []string
	// notOK names servers whose config is returned (enabled) with ok false.
	notOK    map[string]bool
	statuses []string
	changes  []MCPStatusChange
}

func (f *fakeMCPServers) MCPServer(_ context.Context, project, name string) (MCPServerConfig, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookups = append(f.lookups, name)
	if f.err != nil {
		return MCPServerConfig{}, false, f.err
	}
	c, ok := f.servers[name]
	if f.notOK[name] {
		ok = false
	}
	return c, ok, nil
}

func (f *fakeMCPServers) SetMCPServerStatus(_ context.Context, c MCPStatusChange) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.changes = append(f.changes, c)
	f.statuses = append(f.statuses, c.Name+"|"+c.Status+"|"+c.Kind.Text())
	return nil
}

func (f *fakeMCPServers) statusList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.statuses...)
}

func (f *fakeMCPServers) lookupCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.lookups)
}

// fakeMCPClient records calls and answers by script.
type fakeMCPClient struct {
	mu     sync.Mutex
	lists  []mcpclient.Target
	calls  []string
	keys   []mcpclient.Key
	listFn func(ctx context.Context) (json.RawMessage, error)
	callFn func(ctx context.Context, tool string, args json.RawMessage) (*mcpclient.CallResult, error)
}

func (f *fakeMCPClient) ListTools(ctx context.Context, k mcpclient.Key, t mcpclient.Target) (json.RawMessage, error) {
	f.mu.Lock()
	f.lists = append(f.lists, t)
	f.keys = append(f.keys, k)
	fn := f.listFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx)
	}
	return json.RawMessage(`[{"name":"t1","inputSchema":{"type":"object","x-keep":true}}]`), nil
}

func (f *fakeMCPClient) CallTool(ctx context.Context, k mcpclient.Key, t mcpclient.Target, tool string, args json.RawMessage) (*mcpclient.CallResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, tool+" "+string(args))
	f.keys = append(f.keys, k)
	fn := f.callFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, tool, args)
	}
	return &mcpclient.CallResult{Content: json.RawMessage(`[{"type":"text","text":"ok"}]`)}, nil
}

func (f *fakeMCPClient) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls) + len(f.lists)
}

type mcpRig struct {
	*convRig
	servers *fakeMCPServers
	client  *fakeMCPClient
	// tools are the launch's tool selections by server (IMM-2870).
	tools map[string][]string
}

func newMCPRig(t *testing.T) *mcpRig {
	t.Helper()
	rig := &mcpRig{
		convRig: newConvRig(t, &sessionPlan{}),
		servers: &fakeMCPServers{servers: map[string]MCPServerConfig{
			"monarch": {URL: "https://secret-host.example/mcp", Transport: mcpclient.TransportHTTP, Enabled: true},
			"off":     {URL: "https://off.example/mcp", Enabled: false},
			"other":   {URL: "https://other.example/mcp", Enabled: true},
		}},
		client: &fakeMCPClient{},
	}
	rig.runner.mcp = &mcpProxy{servers: rig.servers, client: rig.client}
	return rig
}

// run starts a session whose launch config lists names.
func (rig *mcpRig) run(t *testing.T, unattended bool, names ...string) (*sessionRun, *fakeLabSession) {
	t.Helper()
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	p := labPlan{
		cfg:        LabConfig{Harness: LabHarnessClaude, Model: "claude-test"},
		env:        map[string]string{"ANTHROPIC_API_KEY": convSecret, "HUDDLE_MODEL": "claude-test"},
		secret:     []byte(convSecret),
		harness:    LabHarness{Image: "registry.invalid/harness:1", Command: []string{"node", "main.js"}},
		mcpServers: names,
		mcpTools:   rig.tools,
	}
	r, err := rig.runner.startSession(sqlc.Session{ID: id, ProjectID: rig.project, Status: SessionRunning, Generation: 1, Unattended: unattended}, p, "go", nil)
	if err != nil {
		t.Fatal(err)
	}
	rig.hello(t, r)
	return r, rig.sessionOf(t, r)
}

func mcpListMsg(id, server string) *harnessv1.FromHarness {
	return &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_McpListTools{McpListTools: &harnessv1.McpListTools{RequestId: id, Server: server}}}
}

func mcpCallMsg(id, server, tool, args string) *harnessv1.FromHarness {
	return &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_McpCallTool{McpCallTool: &harnessv1.McpCallTool{RequestId: id, Server: server, Tool: tool, ArgumentsJson: args}}}
}

func TestMCPLaunchConfigIsNamesOnly(t *testing.T) {
	rig := newMCPRig(t)
	_, s := rig.run(t, false, "monarch", "bad name", "monarch", "other")
	got := s.spec.Env[MCPServersEnv]
	if got != "monarch,other" {
		t.Fatalf("%s = %q, want the valid distinct names", MCPServersEnv, got)
	}
	for k, v := range s.spec.Env {
		if strings.Contains(v, "secret-host") {
			t.Fatalf("env %s carries a server URL", k)
		}
	}
}

func TestMCPNoServersNoEnv(t *testing.T) {
	rig := newMCPRig(t)
	_, s := rig.run(t, false)
	if v, ok := s.spec.Env[MCPServersEnv]; ok {
		t.Fatalf("%s = %q with no servers", MCPServersEnv, v)
	}
}

func TestMCPUnattendedHasNoServers(t *testing.T) {
	rig := newMCPRig(t)
	rig.launcher.caps = unattendedCaps()
	_, s := rig.run(t, true, "monarch")
	if v, ok := s.spec.Env[MCPServersEnv]; ok {
		t.Fatalf("an unattended session was given %s = %q", MCPServersEnv, v)
	}
	s.send(mcpListMsg("u1", "monarch"))
	res := s.waitMCPList(t, "u1")
	if res.GetErrorKind() != harnessv1.McpErrorKind_MCP_ERROR_KIND_NOT_CONFIGURED || rig.client.callCount() != 0 {
		t.Fatalf("result = %+v, client calls = %d", res, rig.client.callCount())
	}
}

func TestMCPListAndCall(t *testing.T) {
	rig := newMCPRig(t)
	cred := mcpclient.CredentialsFunc(func(context.Context, bool) (http.Header, error) { return nil, nil })
	cfg := rig.servers.servers["monarch"]
	cfg.Credentials = cred
	rig.servers.servers["monarch"] = cfg
	r, s := rig.run(t, false, "monarch")

	s.send(mcpListMsg("l1", "monarch"))
	l := s.waitMCPList(t, "l1")
	if l.GetError() != "" || !strings.Contains(l.GetToolsJson(), `"x-keep":true`) {
		t.Fatalf("list = %+v", l)
	}
	if got := rig.client.lists[0]; got.URL != "https://secret-host.example/mcp" || got.Credentials == nil {
		t.Fatalf("target = %+v", got)
	}
	if k := rig.client.keys[0]; k.Project != r.projectID || k.Server != "monarch" {
		t.Fatalf("key = %+v", k)
	}

	rig.client.callFn = func(_ context.Context, tool string, args json.RawMessage) (*mcpclient.CallResult, error) {
		return &mcpclient.CallResult{Content: json.RawMessage(`[{"type":"text","text":"bad"}]`), IsError: true, Structured: json.RawMessage(`{"a":1}`)}, nil
	}
	s.send(mcpCallMsg("c1", "monarch", "get", `{"x":[1,2]}`))
	c := s.waitMCPCall(t, "c1")
	if c.GetError() != "" || !c.GetIsError() || c.GetContentJson() != `[{"type":"text","text":"bad"}]` || c.GetStructuredContentJson() != `{"a":1}` {
		t.Fatalf("call = %+v", c)
	}
	if rig.client.calls[0] != `get {"x":[1,2]}` {
		t.Fatalf("args = %q", rig.client.calls[0])
	}
}

func TestMCPRefusals(t *testing.T) {
	rig := newMCPRig(t)
	// "other" is configured and enabled for the project but is not in this
	// session's launch config; "off" is in it but disabled; "gone" is in it
	// but the project has no such server.
	rig.servers.notOK = map[string]bool{"gone": true}
	rig.servers.servers["gone"] = MCPServerConfig{URL: "https://gone.example", Enabled: true}
	_, s := rig.run(t, false, "monarch", "off", "gone")
	cases := map[string]string{"r-other": "other", "r-off": "off", "r-gone": "gone", "r-none": "nope", "r-case": "Monarch", "r-empty": ""}
	for id, server := range cases {
		s.send(mcpListMsg(id, server))
		res := s.waitMCPList(t, id)
		if res.GetErrorKind() != harnessv1.McpErrorKind_MCP_ERROR_KIND_NOT_CONFIGURED || res.GetError() == "" || res.GetToolsJson() != "" {
			t.Errorf("list %q = %+v, want NOT_CONFIGURED", server, res)
		}
		s.send(mcpCallMsg("c-"+id, server, "t", "{}"))
		cr := s.waitMCPCall(t, "c-"+id)
		if cr.GetErrorKind() != harnessv1.McpErrorKind_MCP_ERROR_KIND_NOT_CONFIGURED || cr.GetContentJson() != "" {
			t.Errorf("call %q = %+v, want NOT_CONFIGURED", server, cr)
		}
	}
	if n := rig.client.callCount(); n != 0 {
		t.Fatalf("the remote client was called %d times for refused servers", n)
	}
	// A name outside the launch config is refused without asking the store.
	rig.servers.mu.Lock()
	for _, n := range rig.servers.lookups {
		if n == "other" || n == "nope" || n == "Monarch" {
			t.Errorf("the store was asked about %q, which is not in the launch config", n)
		}
	}
	rig.servers.mu.Unlock()
}

func TestMCPStoreErrorAndNoProxy(t *testing.T) {
	rig := newMCPRig(t)
	rig.servers.err = errors.New("db down: password=hunter2")
	_, s := rig.run(t, false, "monarch")
	s.send(mcpListMsg("e1", "monarch"))
	res := s.waitMCPList(t, "e1")
	if res.GetErrorKind() != harnessv1.McpErrorKind_MCP_ERROR_KIND_INTERNAL || strings.Contains(res.GetError(), "hunter2") {
		t.Fatalf("result = %+v", res)
	}
	rig.runner.mcp = nil
	s.send(mcpListMsg("e2", "monarch"))
	if res := s.waitMCPList(t, "e2"); res.GetErrorKind() != harnessv1.McpErrorKind_MCP_ERROR_KIND_NOT_CONFIGURED {
		t.Fatalf("with no proxy: %+v", res)
	}
}

func TestMCPFailureKindsAndNoLeak(t *testing.T) {
	rig := newMCPRig(t)
	_, s := rig.run(t, false, "monarch")
	leak := "Bearer sk-live-SECRET"
	cases := []struct {
		err  error
		kind harnessv1.McpErrorKind
	}{
		{fmt.Errorf("%w: %s", mcpclient.ErrNeedsAuth, leak), harnessv1.McpErrorKind_MCP_ERROR_KIND_NEEDS_AUTH},
		{fmt.Errorf("%w: %s", mcpclient.ErrTimeout, leak), harnessv1.McpErrorKind_MCP_ERROR_KIND_TIMEOUT},
		{fmt.Errorf("%w: %s", mcpclient.ErrTooLarge, leak), harnessv1.McpErrorKind_MCP_ERROR_KIND_TOO_LARGE},
		{fmt.Errorf("%w: %s", mcpclient.ErrUnreachable, leak), harnessv1.McpErrorKind_MCP_ERROR_KIND_UNREACHABLE},
		{fmt.Errorf("%w: %s", mcpclient.ErrForbiddenAddr, leak), harnessv1.McpErrorKind_MCP_ERROR_KIND_UNREACHABLE},
		{errors.New(leak), harnessv1.McpErrorKind_MCP_ERROR_KIND_INTERNAL},
	}
	for i, c := range cases {
		c := c
		rig.client.mu.Lock()
		rig.client.listFn = func(context.Context) (json.RawMessage, error) { return nil, c.err }
		rig.client.callFn = func(context.Context, string, json.RawMessage) (*mcpclient.CallResult, error) { return nil, c.err }
		rig.client.mu.Unlock()
		id := fmt.Sprintf("f%d", i)
		s.send(mcpListMsg(id, "monarch"), mcpCallMsg("c"+id, "monarch", "t", ""))
		l, cr := s.waitMCPList(t, id), s.waitMCPCall(t, "c"+id)
		for _, got := range []struct {
			k harnessv1.McpErrorKind
			e string
		}{{l.GetErrorKind(), l.GetError()}, {cr.GetErrorKind(), cr.GetError()}} {
			if got.k != c.kind || got.e == "" || strings.Contains(got.e, "SECRET") {
				t.Errorf("case %d: kind %v text %q, want %v and no secret", i, got.k, got.e, c.kind)
			}
		}
	}
	// A remote JSON-RPC error's own message is passed on, bounded.
	rig.client.callFn = func(context.Context, string, json.RawMessage) (*mcpclient.CallResult, error) {
		return nil, &mcpclient.RPCError{Code: -32602, Message: strings.Repeat("m", 2000)}
	}
	s.send(mcpCallMsg("rpc", "monarch", "t", ""))
	cr := s.waitMCPCall(t, "rpc")
	if len(cr.GetError()) > 700 || !strings.Contains(cr.GetError(), "mmm") {
		t.Fatalf("rpc error text = %d bytes: %q", len(cr.GetError()), cr.GetError())
	}
}

func TestMCPBadArguments(t *testing.T) {
	rig := newMCPRig(t)
	_, s := rig.run(t, false, "monarch")
	s.send(mcpCallMsg("a1", "monarch", "t", "{not json"), mcpCallMsg("a2", "monarch", "", "{}"))
	for _, id := range []string{"a1", "a2"} {
		if cr := s.waitMCPCall(t, id); cr.GetError() == "" {
			t.Errorf("%s: %+v", id, cr)
		}
	}
	if n := rig.client.callCount(); n != 0 {
		t.Fatalf("remote called %d times", n)
	}
}

func TestMCPCancelStopsTheRemoteCallAndSendsNothing(t *testing.T) {
	rig := newMCPRig(t)
	started := make(chan struct{})
	ended := make(chan error, 1)
	rig.client.callFn = func(ctx context.Context, _ string, _ json.RawMessage) (*mcpclient.CallResult, error) {
		close(started)
		<-ctx.Done()
		ended <- ctx.Err()
		return nil, ctx.Err()
	}
	r, s := rig.run(t, false, "monarch")
	s.send(mcpCallMsg("x1", "monarch", "slow", ""))
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the remote call never started")
	}
	s.send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_McpCancel{McpCancel: &harnessv1.McpCancel{RequestId: "x1"}}})
	select {
	case err := <-ended:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("remote call ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the remote call was never cancelled")
	}
	waitUntil(t, "the request to leave the table", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return len(r.mcpCalls) == 0
	})
	if n := s.mcpResultCount(); n != 0 {
		t.Fatalf("a withdrawn request was answered (%d results)", n)
	}
	// A cancel for an unknown id does nothing.
	s.send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_McpCancel{McpCancel: &harnessv1.McpCancel{RequestId: "nope"}}})
}

func TestMCPInFlightCap(t *testing.T) {
	rig := newMCPRig(t)
	release := make(chan struct{})
	var started atomic.Int32
	rig.client.callFn = func(ctx context.Context, _ string, _ json.RawMessage) (*mcpclient.CallResult, error) {
		started.Add(1)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return &mcpclient.CallResult{Content: json.RawMessage(`[]`)}, nil
	}
	_, s := rig.run(t, false, "monarch")
	for i := 0; i < mcpMaxInFlight; i++ {
		s.send(mcpCallMsg(fmt.Sprintf("p%d", i), "monarch", "t", ""))
	}
	waitUntil(t, "the first requests to start", func() bool { return int(started.Load()) == mcpMaxInFlight })
	s.send(mcpCallMsg("over", "monarch", "t", ""))
	over := s.waitMCPCall(t, "over")
	if over.GetErrorKind() != harnessv1.McpErrorKind_MCP_ERROR_KIND_INTERNAL || over.GetError() != mcpBusyText {
		t.Fatalf("over = %+v", over)
	}
	if int(started.Load()) != mcpMaxInFlight {
		t.Fatalf("the remote saw %d calls", started.Load())
	}
	close(release)
	s.waitMCPCall(t, "p0")
}

// A real mcpclient against a small MCP server over httptest, through the
// proxy: list and call work, and a 401 on the first request is refreshed
// once and then carries on (IMM-2675's done-when).
func TestMCPThroughHubWithRealClient(t *testing.T) {
	var forced atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fresh" {
			w.WriteHeader(401)
			return
		}
		b, _ := io.ReadAll(r.Body)
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.Unmarshal(b, &req)
		if len(req.ID) == 0 {
			w.WriteHeader(202)
			return
		}
		result := `{}`
		switch req.Method {
		case "tools/list":
			result = `{"tools":[{"name":"echo","inputSchema":{"type":"object"}}]}`
		case "tools/call":
			result = `{"content":[{"type":"text","text":"pong"}]}`
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, req.ID, result)
	}))
	defer srv.Close()
	rig := newMCPRig(t)
	cur := "stale"
	rig.servers.servers["fake"] = MCPServerConfig{URL: srv.URL, Transport: mcpclient.TransportHTTP, Enabled: true,
		Credentials: mcpclient.CredentialsFunc(func(_ context.Context, force bool) (http.Header, error) {
			if force {
				forced.Add(1)
				cur = "fresh"
			}
			return http.Header{"Authorization": {"Bearer " + cur}}, nil
		})}
	client := mcpclient.New(mcpclient.Options{CheckAddr: mcpclient.AllowAll})
	defer client.Close()
	rig.runner.mcp = &mcpProxy{servers: rig.servers, client: client}
	_, s := rig.run(t, false, "fake")
	s.send(mcpListMsg("h1", "fake"), mcpCallMsg("h2", "fake", "echo", `{}`))
	l, c := s.waitMCPList(t, "h1"), s.waitMCPCall(t, "h2")
	if l.GetError() != "" || !strings.Contains(l.GetToolsJson(), `"echo"`) {
		t.Fatalf("list = %+v", l)
	}
	if c.GetError() != "" || !strings.Contains(c.GetContentJson(), "pong") {
		t.Fatalf("call = %+v", c)
	}
	if forced.Load() < 1 {
		t.Fatal("the 401 did not trigger a refresh")
	}
}

func TestMCPInvalidUTF8NeverStrandsTheHarness(t *testing.T) {
	rig := newMCPRig(t)
	_, s := rig.run(t, false, "monarch")
	bad := "ab\xffcd"
	rig.client.listFn = func(context.Context) (json.RawMessage, error) {
		return json.RawMessage(`[{"name":"` + bad + `"}]`), nil
	}
	s.send(mcpListMsg("u1", "monarch"))
	l := s.waitMCPList(t, "u1")
	if l.GetErrorKind() != harnessv1.McpErrorKind_MCP_ERROR_KIND_INTERNAL || l.GetToolsJson() != "" || l.GetError() != mcpBadUTF8Text {
		t.Fatalf("list = %+v", l)
	}
	for i, res := range []*mcpclient.CallResult{
		{Content: json.RawMessage(`[{"text":"` + bad + `"}]`)},
		{Content: json.RawMessage(`[]`), Structured: json.RawMessage(`{"a":"` + bad + `"}`)},
	} {
		res := res
		rig.client.callFn = func(context.Context, string, json.RawMessage) (*mcpclient.CallResult, error) { return res, nil }
		id := fmt.Sprintf("uc%d", i)
		s.send(mcpCallMsg(id, "monarch", "t", ""))
		c := s.waitMCPCall(t, id)
		if c.GetErrorKind() != harnessv1.McpErrorKind_MCP_ERROR_KIND_INTERNAL || c.GetContentJson() != "" || c.GetStructuredContentJson() != "" || c.GetError() != mcpBadUTF8Text {
			t.Fatalf("call %d = %+v", i, c)
		}
	}
	// A remote error message with bad bytes, cut mid-rune: still valid UTF-8.
	rig.client.callFn = func(context.Context, string, json.RawMessage) (*mcpclient.CallResult, error) {
		return nil, &mcpclient.RPCError{Code: -1, Message: "\xff" + strings.Repeat("\u00e9", 400)}
	}
	s.send(mcpCallMsg("ue", "monarch", "t", ""))
	e := s.waitMCPCall(t, "ue")
	if !utf8.ValidString(e.GetError()) || !strings.Contains(e.GetError(), "\u00e9") {
		t.Fatalf("error text = %q", e.GetError())
	}
}

func TestMCPCleanText(t *testing.T) {
	got := cleanText("a\xffb\u00e9\u00e9\u00e9", 5) // a, U+FFFD (3), b = 5 bytes
	if got != "a\uFFFDb" || !utf8.ValidString(got) {
		t.Fatalf("got %q", got)
	}
	if got := cleanText("\u00e9\u00e9", 3); got != "\u00e9" {
		t.Fatalf("cut mid-rune: %q", got)
	}
}

func TestMCPOversizeAnswerIsTooLarge(t *testing.T) {
	rig := newMCPRig(t)
	_, s := rig.run(t, false, "monarch")
	big := json.RawMessage(`"` + strings.Repeat("x", mcpMaxResultBytes) + `"`)
	rig.client.listFn = func(context.Context) (json.RawMessage, error) { return big, nil }
	// Content and structured each under the cap, together over it.
	half := json.RawMessage(`"` + strings.Repeat("x", mcpMaxResultBytes/2) + `"`)
	rig.client.callFn = func(context.Context, string, json.RawMessage) (*mcpclient.CallResult, error) {
		return &mcpclient.CallResult{Content: half, Structured: half}, nil
	}
	s.send(mcpListMsg("o1", "monarch"), mcpCallMsg("o2", "monarch", "t", ""))
	l, c := s.waitMCPList(t, "o1"), s.waitMCPCall(t, "o2")
	if l.GetErrorKind() != harnessv1.McpErrorKind_MCP_ERROR_KIND_TOO_LARGE || l.GetToolsJson() != "" {
		t.Fatalf("list = %d bytes kind %v", len(l.GetToolsJson()), l.GetErrorKind())
	}
	if c.GetErrorKind() != harnessv1.McpErrorKind_MCP_ERROR_KIND_TOO_LARGE || c.GetContentJson() != "" {
		t.Fatalf("call kind %v", c.GetErrorKind())
	}
}

// A result whose send fails is followed by a fixed INTERNAL error, so the
// harness never waits for ever.
func TestMCPSendFailureStillAnswers(t *testing.T) {
	rig := newMCPRig(t)
	_, s := rig.run(t, false, "monarch")
	s.mu.Lock()
	s.failOnce = map[string]bool{"sf1": true, "sf2": true}
	s.mu.Unlock()
	s.send(mcpListMsg("sf1", "monarch"), mcpCallMsg("sf2", "monarch", "t", ""))
	l, c := s.waitMCPList(t, "sf1"), s.waitMCPCall(t, "sf2")
	for _, got := range []struct {
		k harnessv1.McpErrorKind
		e string
	}{{l.GetErrorKind(), l.GetError()}, {c.GetErrorKind(), c.GetError()}} {
		if got.k != harnessv1.McpErrorKind_MCP_ERROR_KIND_INTERNAL || got.e != mcpUndeliverableText {
			t.Fatalf("fallback = %v %q", got.k, got.e)
		}
	}
	if l.GetToolsJson() != "" || c.GetContentJson() != "" {
		t.Fatal("the fallback carried the result")
	}
}
