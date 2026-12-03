package server

import (
	"net/http"
	"strings"
	"testing"
)

// The oauth_callback setting of the registry (IMM-2708).

// TestMCPServerOAuthCallbackSetting: web by default, loopback on request, the
// value is validated, loopback is for oauth servers only, and changing it
// drops the connection (the registered client was made for the other redirect
// address) without taking the server's always-allow rules.
func TestMCPServerOAuthCallbackSetting(t *testing.T) {
	t.Parallel()
	rig := newMCPRegistryRig(t)
	s := rig.created(t, "monarch")
	if s.OAuthCallback != MCPCallbackWeb {
		t.Fatalf("default oauth_callback = %q, want web", s.OAuthCallback)
	}
	p := mcpPath(rig.project, s.ID)

	// An invalid value is refused by the schema.
	if rec := rig.do(http.MethodPatch, p, `{"oauth_callback":"popup"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("an unknown oauth_callback = %d: %s", rec.Code, rec.Body)
	}
	// Created as loopback.
	rec := rig.create(mcpBody("lb", "https://api.example.com/mcp", `"oauth_callback":"loopback"`))
	if g := decodeMCP(t, rec); rec.Code != http.StatusCreated || g.OAuthCallback != MCPCallbackLoopback {
		t.Errorf("create loopback = %d %+v", rec.Code, g)
	}
	// Loopback is for oauth servers only.
	rec = rig.create(mcpBody("nolb", "https://api.example.com/mcp", `"auth_kind":"none"`, `"oauth_callback":"loopback"`))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("loopback on a none server = %d: %s", rec.Code, rec.Body)
	}

	// An edit that leaves it alone keeps the connection; naming the same value too.
	rig.connect(t, s.ID)
	for _, body := range []string{`{"enabled":false}`, `{"oauth_callback":"web"}`} {
		if rec := rig.do(http.MethodPatch, p, body); rec.Code != http.StatusOK || !decodeMCP(t, rec).OAuthConnected {
			t.Errorf("%s dropped the connection: %d %s", body, rec.Code, rec.Body)
		}
	}
	if len(rig.revoked) != 0 {
		t.Errorf("revoker ran %d times for edits that keep the callback", len(rig.revoked))
	}

	// A change drops the connection, runs the revoker, and leaves the rules.
	rig.store.seedRules(rig.serverID(t, rig.project), "mcp__monarch__list")
	rec = rig.do(http.MethodPatch, p, `{"oauth_callback":"loopback"}`)
	if g := decodeMCP(t, rec); rec.Code != http.StatusOK || g.OAuthCallback != MCPCallbackLoopback || g.OAuthConnected || g.ClientSecretSet || g.Status != MCPStatusNeedsAuth {
		t.Fatalf("to loopback = %d %+v, want the connection dropped and needs_auth", rec.Code, g)
	}
	if len(rig.revoked) != 1 {
		t.Errorf("revoker ran %d times for a new callback, want 1", len(rig.revoked))
	}
	if got := strings.Join(rig.store.ruleTools(), ","); got != "mcp__monarch__list" {
		t.Errorf("rules after a callback change = %q, want them kept", got)
	}
	// And back again.
	rig.connect(t, s.ID)
	if g := decodeMCP(t, rig.do(http.MethodPatch, p, `{"oauth_callback":"web"}`)); g.OAuthCallback != MCPCallbackWeb || g.OAuthConnected {
		t.Errorf("back to web = %+v", g)
	}

	// Leaving oauth leaves the choice behind; loopback cannot move to header auth.
	rig.do(http.MethodPatch, p, `{"oauth_callback":"loopback"}`)
	if rec := rig.do(http.MethodPatch, p, `{"auth_kind":"none","oauth_callback":"loopback"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("none + loopback = %d: %s", rec.Code, rec.Body)
	}
	if g := decodeMCP(t, rig.do(http.MethodPatch, p, `{"auth_kind":"none"}`)); g.OAuthCallback != MCPCallbackWeb {
		t.Errorf("leaving oauth kept the loopback choice: %+v", g)
	}
}
