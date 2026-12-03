package server

import (
	"errors"

	"github.com/andrewmyhre/huddle/mcpclient"
)

// MCP session notices (IMM-2678, epic IMM-2672). When the proxy sees a
// server fail in a way a person can fix, the session gets one notice, so the
// people in it learn why the model's tool failed without reading the tool's
// error. A failing server never blocks a launch or a turn: the model gets
// the fixed tool error of mcpFailure and the run goes on.
//
// Each notice is raised once per server per run, not per call, and the
// auth pair (mcp_needs_auth, mcp_refresh_failed) shares one slot per
// server: the first failed call of a connected server is a failed refresh,
// and the registry then marks it needs_auth, so the next failed call would
// otherwise raise a second notice for the same problem.
//
// The text names the server and says what to do. It is fixed per code: the
// server's name (validated by the registry, so letters, digits and
// underscores) is the only variable part, and nothing the upstream said, an
// error text, a URL or a credential, is ever in it.
const (
	// NoticeMCPNeedsAuth: the server has no usable credential and was never
	// connected, or its secret is not set.
	NoticeMCPNeedsAuth = "mcp_needs_auth"
	// NoticeMCPUnreachable: the server could not be reached, or its address
	// is one the API refuses to dial.
	NoticeMCPUnreachable = "mcp_unreachable"
	// NoticeMCPRefreshFailed: a server that had been connected could not
	// renew its sign-in, so a person has to connect it again.
	NoticeMCPRefreshFailed = "mcp_refresh_failed"
)

// mcpNoticeFor is the notice a failed call earns, if any: its code, its slot
// (what dedupes it) and its text. An error that is no one's to fix from the
// settings (a timeout, a remote JSON-RPC error, a size limit, a cancel)
// earns none.
func mcpNoticeFor(cfg MCPServerConfig, name string, err error) (code, slot, text string, ok bool) {
	switch {
	case errors.Is(err, mcpclient.ErrNeedsAuth):
		if cfg.AuthKind != "oauth" {
			return NoticeMCPNeedsAuth, "auth", "The MCP server " + name + " needs a credential the project does not have. Check the credential for " + name + " in project settings.", true
		}
		if cfg.Status == MCPStatusNeedsAuth {
			return NoticeMCPNeedsAuth, "auth", "The MCP server " + name + " is not connected. Reconnect " + name + " in project settings.", true
		}
		return NoticeMCPRefreshFailed, "auth", "The MCP server " + name + " could not renew its sign-in. Reconnect " + name + " in project settings.", true
	case errors.Is(err, mcpclient.ErrUnreachable), errors.Is(err, mcpclient.ErrForbiddenAddr):
		return NoticeMCPUnreachable, "unreachable", "The MCP server " + name + " could not be reached, so its tools fail. Check its address in project settings, or try again later.", true
	}
	return "", "", "", false
}

// noticeMCPFailure raises the notice a failed call earns, once per server
// and slot in this run. res is nil-safe: a failure with no resolved server
// (none reaches here today) earns the oauth-less wording.
func (r *sessionRun) noticeMCPFailure(res *mcpResolved, name string, err error) {
	var cfg MCPServerConfig
	if res != nil {
		cfg = res.cfg
	}
	code, slot, text, ok := mcpNoticeFor(cfg, name, err)
	if !ok {
		return
	}
	key := name + "/" + slot
	r.mu.Lock()
	if r.mcpNoticed[key] {
		r.mu.Unlock()
		return
	}
	if r.mcpNoticed == nil {
		r.mcpNoticed = map[string]bool{}
	}
	r.mcpNoticed[key] = true
	r.mu.Unlock()
	r.notice(SessionNotice{Code: code, Text: r.scrub.text(text)})
}
