package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/integrations"
)

// Built-in MCP servers (IMM-3000, ADR 0004 sections 3.2 and 7A): servers the
// API's MCP proxy serves itself, with no URL, no credential and no pod.
// huddle_mail is the first; an integration that implements
// integrations.ToolProvider adds another. The proxy reaches every one through
// the one dispatch path in mcpproxy.go, keyed by the server's name.

// builtinMCPNames are the names no project server may take: the built-in
// servers of ADR 0004 section 3.2. The list is exact, not a huddle_ prefix, so
// a name such as huddle_mails stays a fair project name.
var builtinMCPNames = []string{HuddleMailServer, "huddle_github", "huddle_slack", "huddle_google"}

func isBuiltinMCPName(name string) bool {
	for _, n := range builtinMCPNames {
		if n == name {
			return true
		}
	}
	return false
}

// BuiltinMCPCall is one tools/call of a session on a built-in server.
type BuiltinMCPCall struct {
	Organization string
	Project      pgtype.UUID
	Session      pgtype.UUID
	// StartedBy is the subject of the person who started the session.
	StartedBy string
	Tool      string
	// Args is the call's arguments, JSON.
	Args string
}

// BuiltinMCPResult is what the model is told, plus the session notice when
// the call earned one.
type BuiltinMCPResult struct {
	Text    string
	IsError bool
	// Notice is the session notice text, empty for none; NoticeCode is its code.
	Notice     string
	NoticeCode string
}

// BuiltinMCPServer is a built-in MCP server.
type BuiltinMCPServer interface {
	// Enabled reports whether the project has the server on.
	Enabled(ctx context.Context, project pgtype.UUID) (bool, error)
	// List is the tools/list answer, a JSON array of tool objects, or a
	// refusal text.
	List(ctx context.Context, project pgtype.UUID) (string, error)
	// Call runs one tool. A refusal is a result with IsError, not an error.
	Call(ctx context.Context, c BuiltinMCPCall) BuiltinMCPResult
}

// builtinMCPRegistry holds the built-in servers by name.
type builtinMCPRegistry struct {
	mu sync.RWMutex
	by map[string]BuiltinMCPServer
}

func newBuiltinMCPRegistry() *builtinMCPRegistry {
	return &builtinMCPRegistry{by: map[string]BuiltinMCPServer{}}
}

// register adds a server. The name must be reserved (so no project server can
// shadow it) and unused.
func (b *builtinMCPRegistry) register(name string, s BuiltinMCPServer) error {
	if s == nil {
		return fmt.Errorf("built-in MCP server %q is nil", name)
	}
	if !isBuiltinMCPName(name) {
		return fmt.Errorf("built-in MCP server name %q is not a reserved name", name)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, dup := b.by[name]; dup {
		return fmt.Errorf("built-in MCP server %q is already registered", name)
	}
	b.by[name] = s
	return nil
}

func (b *builtinMCPRegistry) get(name string) BuiltinMCPServer {
	if b == nil {
		return nil
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.by[name]
}

// names returns the registered names, sorted.
func (b *builtinMCPRegistry) names() []string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]string, 0, len(b.by))
	for n := range b.by {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// addIntegrations registers a built-in server for every integration in reg
// that implements integrations.ToolProvider, enabled per project by enabled
// (nil: never enabled, so the server is listed nowhere until a story wires
// the per-project switch). host is what the provider is handed.
func (b *builtinMCPRegistry) addIntegrations(reg *integrations.Registry, host integrations.Host, enabled func(ctx context.Context, kind string, project pgtype.UUID) (bool, error)) error {
	for _, kind := range reg.Kinds() {
		i, err := reg.Get(kind)
		if err != nil {
			return err
		}
		tp, ok := i.(integrations.ToolProvider)
		if !ok {
			continue
		}
		k := kind
		var en func(context.Context, pgtype.UUID) (bool, error)
		if enabled != nil {
			en = func(ctx context.Context, p pgtype.UUID) (bool, error) { return enabled(ctx, k, p) }
		}
		if err := b.register(tp.ServerName(), &providerMCPServer{p: tp, host: host, enabled: en}); err != nil {
			return err
		}
	}
	return nil
}

// providerMCPServer adapts an integrations.ToolProvider.
type providerMCPServer struct {
	p       integrations.ToolProvider
	host    integrations.Host
	enabled func(ctx context.Context, project pgtype.UUID) (bool, error)
}

func (s *providerMCPServer) Enabled(ctx context.Context, project pgtype.UUID) (bool, error) {
	if s.enabled == nil {
		return false, nil
	}
	return s.enabled(ctx, project)
}

func (s *providerMCPServer) List(ctx context.Context, project pgtype.UUID) (string, error) {
	on, err := s.Enabled(ctx, project)
	if err != nil {
		return "", errors.New("the server could not be checked; try again")
	}
	if !on {
		return "", errors.New("the server is not enabled for this project")
	}
	tools, err := s.p.Tools(ctx, s.host, integrations.Call{ProjectID: uuidString(project)})
	if err != nil {
		return "", err
	}
	type wire struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		InputSchema json.RawMessage `json:"inputSchema"`
	}
	out := make([]wire, 0, len(tools))
	for _, t := range tools {
		out = append(out, wire{t.Name, t.Description, json.RawMessage(t.InputSchema)})
	}
	b, err := json.Marshal(out)
	return string(b), err
}

func (s *providerMCPServer) Call(ctx context.Context, c BuiltinMCPCall) BuiltinMCPResult {
	on, err := s.Enabled(ctx, c.Project)
	if err != nil {
		return BuiltinMCPResult{Text: "the server could not be checked; try again", IsError: true}
	}
	if !on {
		return BuiltinMCPResult{Text: "the server is not enabled for this project", IsError: true}
	}
	call := integrations.Call{OrganizationID: c.Organization, ProjectID: uuidString(c.Project), SessionID: uuidString(c.Session), Requester: c.StartedBy}
	res, err := s.p.CallTool(ctx, s.host, call, c.Tool, []byte(c.Args))
	if err != nil {
		return BuiltinMCPResult{Text: "the tool failed: " + err.Error(), IsError: true}
	}
	return BuiltinMCPResult{Text: string(res.Content), IsError: res.IsError}
}
