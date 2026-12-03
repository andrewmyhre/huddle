package main

import (
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/server"
)

// Every personal MCP route is Authenticated and nothing more (IMM-2746): the
// handlers key by the caller's own subject, so a permission here would be
// both wrong (no role holds it for a user's own servers) and an opening for a
// role to read another user's.
func TestPersonalMCPRoutesNeedOnlyASignIn(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{},
		personalMCP: server.NewPersonalMCPServerAPI(nil, nil), projectMCPOAuth: mustMCPOAuth()})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range router.Routes() {
		if !strings.HasPrefix(r.Path, "/api/v1/me/mcp-servers") {
			continue
		}
		n++
		if r.Permission != server.Authenticated {
			t.Errorf("%s %s needs %v, want Authenticated", r.Method, r.Path, r.Permission)
		}
	}
	if n != 9 {
		t.Errorf("%d personal MCP routes, want 9", n)
	}
}
