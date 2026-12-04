package server

import (
	"context"

	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// ConversationMCPServer is one MCP server a session has, as the session read
// shows it (IMM-2678). It carries a name and a status and nothing else: never
// the server's URL, a header or a credential.
type ConversationMCPServer struct {
	Name   string `json:"name" doc:"The server's name, the mcp__<name>__ prefix of its tools."`
	Status string `json:"status" enum:"connected,needs_auth,error,unavailable,unknown" doc:"The registry's status of the server now: connected, needs_auth (the project has to connect it again), error (its last call failed), unavailable (the project has since disabled or removed it, so the session's calls are refused), or unknown (this server cannot read the registry)."`
}

// sessionMCPServers are the MCP servers a session read lists (IMM-2678): the
// ones its running harness launched with, from the run's launch config, or,
// for a session with no run here, the ones its next launch will list (the
// project's enabled servers). An unattended session has none. Each carries
// the registry's status now, so a server that needs reconnecting shows it
// before a call fails. A failure to read the registry never fails the read: a
// server it cannot read is "unknown".
func (a *SessionAPI) sessionMCPServers(ctx context.Context, row sqlc.Session, r *sessionRun) []ConversationMCPServer {
	if row.Unattended {
		return nil
	}
	var names []string
	if r != nil {
		names = r.mcpAllowedNames()
	} else if a.mcpServers != nil {
		// The next launch's list, personal servers as that launch would have
		// them (IMM-2747): no run here, so nobody is acting by hand.
		var err error
		names, _, _, err = a.launchMCPNames(ctx, row.ProjectID, mcpLaunch{starter: row.CreatedBy, unattended: row.Unattended})
		if err != nil {
			a.log.Warn("session: read the project's MCP servers for a session read failed", zap.Error(err))
			return nil
		}
		names = mcpNames(names)
	}
	out := make([]ConversationMCPServer, 0, len(names))
	for _, n := range names {
		out = append(out, ConversationMCPServer{Name: n, Status: a.mcpStatusOf(ctx, row, n)})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (a *SessionAPI) mcpStatusOf(ctx context.Context, row sqlc.Session, name string) string {
	if isBuiltinMCPName(name) {
		// A built-in server has no registry row: it is available while the
		// project's opt-in stands and the server has it wired.
		srv := a.runner.builtins.get(name)
		if srv == nil {
			return "unavailable"
		}
		on, err := srv.Enabled(ctx, row.ProjectID)
		switch {
		case err != nil:
			return "unknown"
		case !on:
			return "unavailable"
		}
		return MCPStatusConnected
	}
	p := a.runner.mcp
	if p == nil || p.servers == nil {
		return "unknown"
	}
	cfg, ok, err := p.servers.MCPServer(withMCPOwner(ctx, row.CreatedBy), uuidString(row.ProjectID), name)
	switch {
	case err != nil:
		a.log.Warn("session: read an MCP server's status failed", zap.String("server", name), zap.Error(err))
		return "unknown"
	case !ok || !cfg.Enabled:
		return "unavailable"
	}
	switch cfg.Status {
	case MCPStatusConnected, MCPStatusNeedsAuth, MCPStatusError:
		return cfg.Status
	}
	return "unknown"
}
