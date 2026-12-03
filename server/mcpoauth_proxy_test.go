package server

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/mcpclient"
)

// proxyOAuthRig is a signed-in OAuth server reached through the real proxy:
// the real MCPStore (credentials from MCPOAuthAPI), the real mcpclient, a
// fake authorization server and a fake MCP server (fakeOAuthHost is both).
func proxyOAuthRig(t *testing.T) (*oauthRig, *mcpRig, *fakeMCPQueries, *fakeLabSession) {
	t.Helper()
	o := newOAuthRig(t, "oauth")
	if o.signIn(`{}`).Query().Get("mcp_result") != "connected" {
		t.Fatal("not connected")
	}
	q := &fakeMCPQueries{rows: map[string]sqlc.ProjectMcpServer{
		"fake": {ID: o.srv, ProjectID: o.pid, Name: "fake", Url: o.host.URL + "/mcp", Transport: "http", AuthKind: "oauth", Enabled: true, Status: MCPStatusConnected},
	}}
	store := NewMCPStore(q, nil, zap.NewNop())
	store.SetOAuth(o.api)
	rig := newMCPRig(t)
	client := mcpclient.New(mcpclient.Options{CheckAddr: mcpclient.AllowAll})
	t.Cleanup(client.Close)
	rig.runner.mcp = &mcpProxy{servers: store, client: client}
	_, s := rig.run(t, false, "fake")
	return o, rig, q, s
}

// TestMCPOAuthToolCallCarriesTheBearerToken: a tool call from a session
// reaches the fake MCP server with the token the sign-in stored, and neither
// the token nor the url is in what the harness gets back.
func TestMCPOAuthToolCallCarriesTheBearerToken(t *testing.T) {
	o, _, _, s := proxyOAuthRig(t)
	s.send(mcpListMsg("l1", "fake"), mcpCallMsg("c1", "fake", "echo", `{}`))
	l, c := s.waitMCPList(t, "l1"), s.waitMCPCall(t, "c1")
	if l.GetError() != "" || !strings.Contains(l.GetToolsJson(), `"echo"`) {
		t.Fatalf("list %+v", l)
	}
	if c.GetError() != "" || !strings.Contains(c.GetContentJson(), "pong") {
		t.Fatalf("call %+v", c)
	}
	stored, err := o.api.AccessToken(t.Context(), uuidString(o.srv))
	if err != nil || len(o.host.seenTokens) == 0 {
		t.Fatalf("token %q %v seen %v", stored, err, o.host.seenTokens)
	}
	for _, tok := range o.host.seenTokens {
		if tok != stored {
			t.Fatalf("the MCP server saw %q, the sign-in stored %q", tok, stored)
		}
	}
	for _, out := range []string{l.GetToolsJson(), l.GetError(), c.GetContentJson(), c.GetError()} {
		if strings.Contains(out, fakeAccessPrefix) || strings.Contains(out, o.host.URL) {
			t.Fatalf("a token or url reached the harness: %s", out)
		}
	}
}

// TestMCPOAuth401RefreshesThroughTheSamePath: the MCP server stops honouring
// the token, the proxy's retry refreshes it through MCPOAuthAPI (one lock, one
// path), and the call succeeds with the new one.
func TestMCPOAuth401RefreshesThroughTheSamePath(t *testing.T) {
	o, _, _, s := proxyOAuthRig(t)
	old, _ := o.api.AccessToken(t.Context(), uuidString(o.srv))
	o.host.mu.Lock()
	o.host.accepted = map[string]bool{}
	o.host.mu.Unlock()
	s.send(mcpCallMsg("c1", "fake", "echo", `{}`))
	c := s.waitMCPCall(t, "c1")
	if c.GetError() != "" || !strings.Contains(c.GetContentJson(), "pong") {
		t.Fatalf("call after a 401: %+v", c)
	}
	fresh, _ := o.api.AccessToken(t.Context(), uuidString(o.srv))
	if fresh == old || o.host.seenTokens[len(o.host.seenTokens)-1] != fresh {
		t.Fatalf("old %q fresh %q seen %v", old, fresh, o.host.seenTokens)
	}
}

// TestMCPOAuthDeadGrantSetsNeedsAuthThroughTheProxy: a grant the authorization
// server refuses is needs_auth with refresh_failed, written by the proxy's
// compare-and-set from the status the call saw; a passing failure writes
// nothing.
func TestMCPOAuthDeadGrantSetsNeedsAuthThroughTheProxy(t *testing.T) {
	o, _, q, s := proxyOAuthRig(t)
	o.host.mu.Lock()
	o.host.accepted = map[string]bool{}
	o.host.failRefresh = 503
	o.host.mu.Unlock()
	s.send(mcpCallMsg("c1", "fake", "echo", `{}`))
	c := s.waitMCPCall(t, "c1")
	if c.GetError() == "" || strings.Contains(c.GetError(), fakeAccessPrefix) {
		t.Fatalf("call %+v", c)
	}
	q.mu.Lock()
	n := len(q.sets)
	q.mu.Unlock()
	if n != 0 {
		t.Fatalf("a passing failure wrote a status: %+v", q.sets)
	}
	o.host.mu.Lock()
	o.host.failRefresh = 400
	o.host.mu.Unlock()
	s.send(mcpCallMsg("c2", "fake", "echo", `{}`))
	c = s.waitMCPCall(t, "c2")
	if c.GetError() == "" {
		t.Fatalf("call %+v", c)
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.sets) != 1 {
		t.Fatalf("sets %+v", q.sets)
	}
	w := q.sets[0]
	if w.Status != MCPStatusNeedsAuth || w.StatusDetail != MCPDetailRefreshFailed.Text() || w.SeenStatus != MCPStatusConnected || w.ID != o.srv {
		t.Fatalf("write %+v", w)
	}
	_ = pgtype.UUID{}
}
