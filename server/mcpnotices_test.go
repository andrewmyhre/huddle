package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/mcpclient"
)

// MCP session notices (IMM-2678): one per server per run, fixed text that
// names the server and how to fix it, and a failing server never blocks.

// mcpNotices are the notice events stored for the rig's sessions, in order.
func (rig *mcpRig) mcpNotices() []SessionNotice {
	rig.store.mu.Lock()
	defer rig.store.mu.Unlock()
	var out []SessionNotice
	for _, e := range rig.store.events {
		if e.Kind != noticeEventKind {
			continue
		}
		var body map[string]SessionNotice
		if json.Unmarshal(e.Event, &body) == nil {
			out = append(out, body["notice"])
		}
	}
	return out
}

// waitMCPNotices waits for at least n notices, then for the run's queue to be
// flushed and a short window, and returns what is stored, so a second notice
// that should not exist has the chance to show.
func (rig *mcpRig) waitMCPNotices(t *testing.T, r *sessionRun, n int) []SessionNotice {
	t.Helper()
	waitUntil(t, fmt.Sprintf("%d notices", n), func() bool { return len(rig.mcpNotices()) >= n })
	waitUntil(t, "the run's queue flushed", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return len(r.pending) == 0
	})
	time.Sleep(40 * time.Millisecond)
	return rig.mcpNotices()
}

func (rig *mcpRig) failWith(err error) {
	rig.client.mu.Lock()
	defer rig.client.mu.Unlock()
	rig.client.listFn = func(context.Context) (json.RawMessage, error) { return nil, err }
	rig.client.callFn = func(context.Context, string, json.RawMessage) (*mcpclient.CallResult, error) { return nil, err }
}

func TestMCPNoticeTextAndCode(t *testing.T) {
	leak := "Bearer sk-live-SECRET https://secret-host.example/mcp"
	cases := []struct {
		name string
		cfg  MCPServerConfig
		err  error
		code string
		text string
	}{
		{"oauth, never connected", MCPServerConfig{AuthKind: "oauth", Status: MCPStatusNeedsAuth}, fmt.Errorf("%w: %s", mcpclient.ErrNeedsAuth, leak),
			NoticeMCPNeedsAuth, "The MCP server monarch is not connected. Reconnect monarch in project settings."},
		{"oauth, refresh failed", MCPServerConfig{AuthKind: "oauth", Status: MCPStatusConnected}, fmt.Errorf("%w: %s", mcpclient.ErrNeedsAuth, leak),
			NoticeMCPRefreshFailed, "The MCP server monarch could not renew its sign-in. Reconnect monarch in project settings."},
		{"oauth, after an error status", MCPServerConfig{AuthKind: "oauth", Status: MCPStatusError}, mcpclient.ErrNeedsAuth,
			NoticeMCPRefreshFailed, "The MCP server monarch could not renew its sign-in. Reconnect monarch in project settings."},
		{"header, secret missing", MCPServerConfig{AuthKind: "header", Status: MCPStatusConnected}, fmt.Errorf("%w: %s", mcpclient.ErrCredentialMissing, leak),
			NoticeMCPNeedsAuth, "The MCP server monarch needs a credential the project does not have. Check the credential for monarch in project settings."},
		{"unreachable", MCPServerConfig{AuthKind: "none"}, fmt.Errorf("%w: %s", mcpclient.ErrUnreachable, leak),
			NoticeMCPUnreachable, "The MCP server monarch could not be reached, so its tools fail. Check its address in project settings, or try again later."},
		{"forbidden address", MCPServerConfig{AuthKind: "none"}, fmt.Errorf("%w: %s", mcpclient.ErrForbiddenAddr, leak),
			NoticeMCPUnreachable, "The MCP server monarch could not be reached, so its tools fail. Check its address in project settings, or try again later."},
	}
	for _, c := range cases {
		code, _, text, ok := mcpNoticeFor(c.cfg, "monarch", c.err)
		if !ok || code != c.code || text != c.text {
			t.Errorf("%s: got %q %q %v, want %q %q", c.name, code, text, ok, c.code, c.text)
		}
		if strings.Contains(text, "SECRET") || strings.Contains(text, "secret-host") {
			t.Errorf("%s: the text carries upstream text: %q", c.name, text)
		}
	}
	// Nothing a person fixes in the settings: no notice.
	for _, err := range []error{mcpclient.ErrTimeout, mcpclient.ErrTooLarge, context.Canceled, &mcpclient.RPCError{Code: -1, Message: "boom"}, errors.New("other")} {
		if code, _, _, ok := mcpNoticeFor(MCPServerConfig{AuthKind: "oauth"}, "monarch", err); ok {
			t.Errorf("%v raised %q", err, code)
		}
	}
}

// Each notice is raised once per server, however many calls fail, and the
// text is what the person is to read. A second server has its own.
func TestMCPNoticeOncePerServer(t *testing.T) {
	rig := newMCPRig(t)
	rig.servers.servers["monarch"] = MCPServerConfig{URL: "https://secret-host.example/mcp", Enabled: true, AuthKind: "oauth", Status: MCPStatusNeedsAuth}
	rig.servers.servers["other"] = MCPServerConfig{URL: "https://other.example/mcp", Enabled: true, AuthKind: "none", Status: MCPStatusConnected}
	rig.failWith(fmt.Errorf("%w: Bearer sk-live-SECRET", mcpclient.ErrNeedsAuth))
	r, s := rig.run(t, false, "monarch", "other")
	for i := 0; i < 4; i++ {
		s.send(mcpListMsg(fmt.Sprintf("l%d", i), "monarch"), mcpCallMsg(fmt.Sprintf("c%d", i), "monarch", "t", ""))
	}
	for i := 0; i < 4; i++ {
		s.waitMCPList(t, fmt.Sprintf("l%d", i))
		s.waitMCPCall(t, fmt.Sprintf("c%d", i))
	}
	got := rig.waitMCPNotices(t, r, 1)
	if len(got) != 1 || got[0].Code != NoticeMCPNeedsAuth || got[0].Text != "The MCP server monarch is not connected. Reconnect monarch in project settings." {
		t.Fatalf("notices after 8 failed requests = %+v, want exactly one mcp_needs_auth", got)
	}

	// Another server failing the same way gets its own notice: the slot is per server.
	rig.servers.mu.Lock()
	rig.servers.servers["other"] = MCPServerConfig{URL: "https://other.example/mcp", Enabled: true, AuthKind: "oauth", Status: MCPStatusNeedsAuth}
	rig.servers.mu.Unlock()
	s.send(mcpCallMsg("o-auth", "other", "t", ""))
	s.waitMCPCall(t, "o-auth")
	got = rig.waitMCPNotices(t, r, 2)
	if len(got) != 2 || got[1].Code != NoticeMCPNeedsAuth || !strings.Contains(got[1].Text, "MCP server other ") {
		t.Fatalf("notices = %+v, want a second mcp_needs_auth naming other", got)
	}
	rig.servers.mu.Lock()
	rig.servers.servers["other"] = MCPServerConfig{URL: "https://other.example/mcp", Enabled: true, AuthKind: "none", Status: MCPStatusConnected}
	rig.servers.mu.Unlock()

	// The second server fails in another way: its own notice, once.
	rig.failWith(fmt.Errorf("%w: https://secret-host.example", mcpclient.ErrUnreachable))
	for i := 0; i < 3; i++ {
		s.send(mcpCallMsg(fmt.Sprintf("o%d", i), "other", "t", ""))
	}
	for i := 0; i < 3; i++ {
		s.waitMCPCall(t, fmt.Sprintf("o%d", i))
	}
	got = rig.waitMCPNotices(t, r, 3)
	if len(got) != 3 || got[2].Code != NoticeMCPUnreachable || !strings.Contains(got[2].Text, "MCP server other ") {
		t.Fatalf("notices = %+v, want mcp_needs_auth, mcp_needs_auth for other, then one mcp_unreachable for other", got)
	}
}

// A connected oauth server whose refresh fails raises mcp_refresh_failed; the
// registry then marks it needs_auth, and the next failed call does not raise
// a second notice for the same problem.
func TestMCPRefreshFailedThenNeedsAuthIsOneNotice(t *testing.T) {
	rig := newMCPRig(t)
	rig.servers.servers["monarch"] = MCPServerConfig{URL: "https://secret-host.example/mcp", Enabled: true, AuthKind: "oauth", Status: MCPStatusConnected}
	rig.failWith(mcpclient.ErrNeedsAuth)
	r, s := rig.run(t, false, "monarch")
	s.send(mcpCallMsg("a", "monarch", "t", ""))
	s.waitMCPCall(t, "a")
	if got := rig.waitMCPNotices(t, r, 1); len(got) != 1 || got[0].Code != NoticeMCPRefreshFailed {
		t.Fatalf("notices = %+v, want mcp_refresh_failed", got)
	}
	rig.servers.mu.Lock()
	cfg := rig.servers.servers["monarch"]
	cfg.Status = MCPStatusNeedsAuth
	rig.servers.servers["monarch"] = cfg
	rig.servers.mu.Unlock()
	s.send(mcpCallMsg("b", "monarch", "t", ""), mcpListMsg("l", "monarch"))
	s.waitMCPCall(t, "b")
	s.waitMCPList(t, "l")
	if got := rig.waitMCPNotices(t, r, 1); len(got) != 1 {
		t.Fatalf("notices = %+v, want still the one", got)
	}
}

// A failure no one fixes in the settings, or a call that works, raises none.
func TestMCPNoNoticeForTimeoutsRemoteErrorsAndSuccess(t *testing.T) {
	rig := newMCPRig(t)
	r, s := rig.run(t, false, "monarch")
	s.send(mcpCallMsg("ok", "monarch", "t", ""))
	s.waitMCPCall(t, "ok")
	for i, err := range []error{mcpclient.ErrTimeout, mcpclient.ErrTooLarge, &mcpclient.RPCError{Code: -32602, Message: "bad args"}, errors.New("odd")} {
		rig.failWith(err)
		id := fmt.Sprintf("f%d", i)
		s.send(mcpCallMsg(id, "monarch", "t", ""))
		s.waitMCPCall(t, id)
	}
	waitUntil(t, "the run's queue flushed", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return len(r.pending) == 0
	})
	time.Sleep(40 * time.Millisecond)
	if got := rig.mcpNotices(); len(got) != 0 {
		t.Fatalf("notices = %+v, want none", got)
	}
}

// A server that fails never blocks the session: the run launched (rig.run
// waits for the harness's Hello), the model gets a fixed tool error naming the
// problem, and a healthy server in the same session still answers.
func TestMCPFailingServerNeverBlocksTheSession(t *testing.T) {
	rig := newMCPRig(t)
	rig.servers.servers["monarch"] = MCPServerConfig{URL: "https://secret-host.example/mcp", Enabled: true, AuthKind: "oauth", Status: MCPStatusNeedsAuth}
	rig.client.mu.Lock()
	rig.client.listFn = func(context.Context) (json.RawMessage, error) {
		return nil, fmt.Errorf("%w: Bearer sk-live-SECRET", mcpclient.ErrNeedsAuth)
	}
	rig.client.callFn = func(_ context.Context, tool string, _ json.RawMessage) (*mcpclient.CallResult, error) {
		if tool == "bad" {
			return nil, fmt.Errorf("%w: Bearer sk-live-SECRET", mcpclient.ErrNeedsAuth)
		}
		return &mcpclient.CallResult{Content: json.RawMessage(`[{"type":"text","text":"fine"}]`)}, nil
	}
	rig.client.mu.Unlock()
	r, s := rig.run(t, false, "monarch", "other")
	s.send(mcpListMsg("l", "monarch"), mcpCallMsg("bad", "monarch", "bad", ""), mcpCallMsg("good", "other", "t", ""))
	l, bad, good := s.waitMCPList(t, "l"), s.waitMCPCall(t, "bad"), s.waitMCPCall(t, "good")
	for _, e := range []struct {
		kind harnessv1.McpErrorKind
		text string
	}{{l.GetErrorKind(), l.GetError()}, {bad.GetErrorKind(), bad.GetError()}} {
		if e.kind != harnessv1.McpErrorKind_MCP_ERROR_KIND_NEEDS_AUTH || !strings.Contains(e.text, "connected again in the project's settings") || strings.Contains(e.text, "SECRET") {
			t.Errorf("tool error = %v %q, want a fixed NEEDS_AUTH text with no upstream text", e.kind, e.text)
		}
	}
	if good.GetError() != "" || !strings.Contains(good.GetContentJson(), "fine") {
		t.Fatalf("the healthy server's call = %+v", good)
	}
	rig.waitMCPNotices(t, r, 1)
	r.mu.Lock()
	ended := r.closing
	r.mu.Unlock()
	if ended {
		t.Fatal("the run is closing after an MCP failure")
	}
}

// The session read lists the servers the session has, with the registry's
// status now: the run's launch config while it runs here, the next launch's
// (the project's enabled servers) when it does not. It never carries a URL.
func TestSessionReadListsItsMCPServers(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	servers := &fakeMCPServers{servers: map[string]MCPServerConfig{
		"monarch": {URL: "https://secret-host.example/mcp", Enabled: true, Status: MCPStatusNeedsAuth},
		"docs":    {URL: "https://docs.example/mcp", Enabled: true, Status: MCPStatusConnected},
		"gone":    {URL: "https://gone.example/mcp", Enabled: false, Status: MCPStatusConnected},
		"fresh":   {URL: "https://fresh.example/mcp", Enabled: true},
	}}
	rig.api.runner.mcp = &mcpProxy{servers: servers, client: &fakeMCPClient{}}
	names := []string{"monarch", "gone", "docs", "Bad Name", "docs"}
	rig.api.WithMCPServers(func(context.Context, pgtype.UUID) ([]string, error) { return names, nil })

	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	got := rig.get(t, c.ID).Body.Conversation.MCPServers
	want := []ConversationMCPServer{{"docs", "connected"}, {"gone", "unavailable"}, {"monarch", "needs_auth"}}
	// Only the names a launch would list: the invalid one and the repeat are not.
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("mcp_servers of a running session = %+v, want %+v", got, want)
	}
	if b, _ := json.Marshal(got); strings.Contains(string(b), "example") {
		t.Fatalf("mcp_servers carries a URL: %s", b)
	}

	// Stopped, it has no run: the next launch's list, as the project has it now.
	if code := rig.do(t, http.MethodPost, convPath(ConversationStopPath, rig.project, c.ID), "").Code; code != http.StatusOK {
		t.Fatalf("stop = %d", code)
	}
	names = []string{"docs", "Bad Name", "fresh", "docs"}
	wantNext := []ConversationMCPServer{{"docs", "connected"}, {"fresh", "unknown"}}
	waitUntil(t, "the stopped session to list the next launch's servers", func() bool {
		return reflect.DeepEqual(rig.get(t, c.ID).Body.Conversation.MCPServers, wantNext)
	})

	// A registry that cannot be read does not fail the read.
	servers.mu.Lock()
	servers.err = errors.New("db down")
	servers.mu.Unlock()
	if got := rig.get(t, c.ID).Body.Conversation.MCPServers; !reflect.DeepEqual(got, []ConversationMCPServer{{"docs", "unknown"}, {"fresh", "unknown"}}) {
		t.Fatalf("with an unreadable registry = %+v, want both unknown", got)
	}
	// An unattended session never has any, whatever the project lists.
	if got := rig.api.sessionMCPServers(t.Context(), sqlc.Session{Unattended: true}, nil); got != nil {
		t.Fatalf("unattended = %+v, want none", got)
	}
	names = nil
	if got := rig.get(t, c.ID).Body.Conversation.MCPServers; got != nil {
		t.Fatalf("no servers = %+v, want none", got)
	}
}
