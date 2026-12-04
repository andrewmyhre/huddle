package server

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgtype"
)

// Which of an MCP server's tools a project's sessions load (IMM-2870).
//
// The Claude harness runs without tool search off the Anthropic provider
// (IMM-2788), so every tool definition of every enabled server is part of a
// session's fixed starting context. A project may therefore store, per
// server, the names of the tools it wants (project_mcp_tool_selections); no
// row is every tool. The selection is carried three ways, each its own guard:
//
//   - the launch config: MCPToolsEnv, so the harness registers only those
//     tools (harnesses/claude/src/mcp.ts);
//   - the proxy's list: the remote tool list is cut to the selection, read
//     from the store on every list;
//   - the proxy's call: a tool outside the selection is refused and nothing
//     is dialled, whatever a harness sends.
//
// It narrows what the existing always-allow rules (IMM-2678) and per-call
// asks apply to; it never grants anything.

// MCPToolsEnv is the harness env var carrying the selections of the launch's
// servers: a JSON object of server name to tool names, only for a server the
// project restricted. Absent when none is.
const MCPToolsEnv = "HUDDLE_MCP_TOOLS"

// Bounds on one stored selection.
const (
	mcpToolsMax    = 500
	mcpToolNameMax = 128
)

// toolAllowed is whether the project's selection offers tool.
func (c MCPServerConfig) toolAllowed(tool string) bool {
	if !c.ToolsLimited {
		return true
	}
	for _, t := range c.Tools {
		if t == tool {
			return true
		}
	}
	return false
}

func mcpToolNotSelectedText(server, tool string) string {
	return "the tool " + quoteName(tool) + " of the MCP server " + quoteName(server) + " is not selected for this project's sessions"
}

// filterMCPTools keeps the tools of a tools/list array whose name is in keep,
// in the server's order. Anything not an array of objects is an error: a
// selection is never applied by passing a list through unread.
func filterMCPTools(raw json.RawMessage, keep []string) (json.RawMessage, error) {
	var tools []json.RawMessage
	if err := json.Unmarshal(raw, &tools); err != nil {
		return nil, err
	}
	want := make(map[string]bool, len(keep))
	for _, k := range keep {
		want[k] = true
	}
	out := make([]json.RawMessage, 0, len(tools))
	for _, t := range tools {
		var head struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(t, &head); err != nil {
			return nil, err
		}
		if want[head.Name] {
			out = append(out, t)
		}
	}
	return json.Marshal(out)
}

// validMCPToolSelection normalizes names: each 1 to 128 valid UTF-8 characters
// with no control character, repeats dropped, order kept, 1 to 500 of them.
func validMCPToolSelection(names []string) ([]string, error) {
	if len(names) == 0 {
		return nil, errors.New("select at least one tool, or all tools")
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(names))
	for _, n := range names {
		if n == "" || len(n) > mcpToolNameMax || !utf8.ValidString(n) || strings.IndexFunc(n, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
			return nil, errors.New("a tool name is empty, longer than 128 bytes or holds a control character")
		}
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	if len(out) > mcpToolsMax {
		return nil, errors.New("select at most 500 tools")
	}
	return out, nil
}

// toolSelectionOf is the selection of one server of the project's effective
// list. A personal server never has one (it is not the project's to restrict).
func (s *MCPStore) toolSelectionOf(ctx context.Context, project, server pgtype.UUID, tier string) (bool, []string, error) {
	if tier == MCPTierPersonal {
		return false, nil, nil
	}
	rows, err := s.q.ListProjectMCPToolSelections(ctx, project)
	if err != nil {
		return false, nil, err
	}
	for _, r := range rows {
		if r.ServerID == server {
			return true, r.Tools, nil
		}
	}
	return false, nil, nil
}

// ToolSelections is the launch's selections by server name, for the servers
// the project restricts and offers (SessionAPI.WithMCPToolSelections). A
// server with no row, or one the project does not offer, has no entry.
func (s *MCPStore) ToolSelections(ctx context.Context, project pgtype.UUID) (map[string][]string, error) {
	rows, err := s.effectiveMCPServers(ctx, project)
	if err != nil {
		return nil, err
	}
	sel, err := s.q.ListProjectMCPToolSelections(ctx, project)
	if err != nil {
		return nil, err
	}
	byServer := make(map[pgtype.UUID][]string, len(sel))
	for _, r := range sel {
		byServer[r.ServerID] = r.Tools
	}
	out := map[string][]string{}
	for _, r := range rows {
		if !r.EffectiveEnabled || r.Tier == MCPTierPersonal {
			continue
		}
		if tools, ok := byServer[r.ProjectMcpServer.ID]; ok {
			out[r.ProjectMcpServer.Name] = tools
		}
	}
	// A built-in server has no row above; its selection is keyed by its
	// reserved name (IMM-3001). Names not launched are dropped by
	// mcpToolsEnvValue, and a stored project server never has a built-in's name.
	bsel, err := s.q.ListProjectBuiltinToolSelections(ctx, project)
	if err != nil {
		return nil, err
	}
	for _, r := range bsel {
		out[r.BuiltinName] = r.Tools
	}
	return out, nil
}

// BuiltinToolSelection is the project's selection of one built-in server's
// tools (IMM-3001): limited false is every tool, the default, and what a
// built-in with no stored row has.
func (s *MCPStore) BuiltinToolSelection(ctx context.Context, project pgtype.UUID, name string) (bool, []string, error) {
	rows, err := s.q.ListProjectBuiltinToolSelections(ctx, project)
	if err != nil {
		return false, nil, err
	}
	for _, r := range rows {
		if r.BuiltinName == name {
			return true, r.Tools, nil
		}
	}
	return false, nil, nil
}

// mcpToolsEnvValue is the MCPToolsEnv value for the launch's servers: names
// not launched are dropped, and "" means no server is restricted.
func mcpToolsEnvValue(sel map[string][]string, launched []string) string {
	keep := map[string][]string{}
	for _, n := range launched {
		if t, ok := sel[n]; ok {
			keep[n] = t
		}
	}
	if len(keep) == 0 {
		return ""
	}
	b, err := json.Marshal(keep)
	if err != nil {
		return ""
	}
	return string(b)
}
