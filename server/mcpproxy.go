package server

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/andrewmyhre/huddle/integrations"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/harness/hub"
	"github.com/andrewmyhre/huddle/mcpclient"
)

// MCP proxy (IMM-2675, epic IMM-2672). A harness never holds an MCP server's
// URL or credential. It sends McpListTools and McpCallTool on the hub stream,
// and the server, which holds both, calls the remote server and answers with
// the remote server's JSON verbatim.
//
// Which servers a session may use is fixed when it launches: launchSession
// puts the names in MCPServersEnv (names only: no URL, no header, no token),
// and the run keeps the same set. A request is answered only for a name that
// is in that set AND that the store still reports as configured and enabled
// for the session's project, so a server disabled or deleted mid-session
// stops working at once. Any other name is refused with
// MCP_ERROR_KIND_NOT_CONFIGURED and nothing is dialled. An unattended
// session is launched with no servers and is refused here as well.
//
// A harness that advertises live_mcp_servers is pushed a different list when
// a server is created, enabled, disabled or deleted (IMM-2773, IMM-2774,
// mcppush.go), and the run's set follows the push. A harness without it keeps
// its launch set for the tools it lists, and a removal still takes the name
// out of the set at once.
//
// Launch config: an env var rather than a hub message, because the harness
// registers its in-process SDK MCP servers (one per name) when it builds its
// options at start, before any hub message need have arrived, exactly as it
// reads HUDDLE_HARNESS_ALLOWED_TOOLS. A hub message would add a startup
// ordering the harness does not otherwise have. The env var is also what
// makes the compatibility story one line: an old server never sets it, so a
// new harness registers nothing; an old harness never reads it. Deploy the
// api first, so the new harness's messages meet a server that understands
// them.

// MCPServersEnv is the harness env var naming the MCP servers the session may
// use, comma separated.
const MCPServersEnv = "HUDDLE_MCP_SERVERS"

// mcpMaxInFlight bounds one run's pending MCP requests, so a runaway agent
// cannot open unbounded connections to a remote server.
const mcpMaxInFlight = 8

// mcpMaxResultBytes bounds one answer (the content and structured content of
// a call together, or a whole tool list) sent to the harness. The wire has no
// tighter limit that matters: the hub is a stock grpc-go server (send limit
// math.MaxInt32) and the harness's connect-node client reads up to
// readMaxBytes 0xffffffff (4 GiB, the connect default; harnesses/claude
// hub.ts sets none), so 4 MiB is a memory bound chosen to match both the
// mcpclient default response size and grpc-go's own 4 MiB default receive
// limit, should one ever be set. An answer over it is TOO_LARGE.
const mcpMaxResultBytes = 4 << 20

// Fixed texts for answers the server could not send as they came.
const (
	mcpBadUTF8Text       = "the MCP server answered with text that is not valid UTF-8"
	mcpUndeliverableText = "the MCP answer could not be delivered"
)

// mcpErrTextMax bounds a remote JSON-RPC error message passed to the model.
const mcpErrTextMax = 500

// MCPServerConfig is one server as the proxy needs it.
type MCPServerConfig struct {
	URL       string
	Transport mcpclient.Transport
	// Enabled is the project's switch for the server.
	Enabled bool
	// AuthKind and Status are the registry's (oauth, header or none;
	// needs_auth, connected or error).
	AuthKind, Status string
	// Tier is the tier the server is at (MCPTierProject and so on). Only a
	// project server's status is written by a call (MCPStore.SetMCPServerStatus).
	Tier string
	// ID is the server's id and StatusDetail the detail the call saw: what a
	// status write is compared against.
	ID, StatusDetail string
	// Fingerprint names what Credentials is made from, with no secret value
	// in it (mcpclient.Target.Fingerprint).
	Fingerprint string
	// Credentials authorizes calls (an OAuth token, a project secret header,
	// or nil for none). It never leaves the server.
	Credentials mcpclient.Credentials
	// ToolsLimited is true when the project chose which of the server's tools
	// its sessions load (IMM-2870), and Tools are those: a list answers only
	// them and a call to any other is refused. False is every tool.
	ToolsLimited bool
	Tools        []string
}

// MCPServers is the store of a project's MCP servers. Implemented over the
// registry (IMM-2673) and the credential sources (IMM-2674, IMM-2679).
type MCPServers interface {
	// MCPServer returns the server named name of the project, or false when
	// the project has none of that name.
	MCPServer(ctx context.Context, projectID, name string) (MCPServerConfig, bool, error)
	// SetMCPServerStatus records what a call found. The detail text is the
	// fixed text of Kind (MCPDetailKind.Text) and nothing else, and the write
	// applies only if the server still has the status the call saw.
	SetMCPServerStatus(ctx context.Context, c MCPStatusChange) error
}

// MCPStatusChange is one status write: the new status and detail kind, and
// the server and status it was decided against (compare-and-set).
type MCPStatusChange struct {
	ProjectID, Name, ServerID string
	// Tier is the server's tier (MCPServerConfig.Tier).
	Tier                   string
	SeenStatus, SeenDetail string
	Status                 string
	Kind                   MCPDetailKind
}

// MCPClient is the remote side; *mcpclient.Client is one.
type MCPClient interface {
	ListTools(ctx context.Context, key mcpclient.Key, t mcpclient.Target) (json.RawMessage, error)
	CallTool(ctx context.Context, key mcpclient.Key, t mcpclient.Target, tool string, args json.RawMessage) (*mcpclient.CallResult, error)
}

// SetHuddleMail makes the API serve the built-in Huddle Mail server (IMM-2754)
// to sessions that were launched with it. Without it the built-in server is
// refused as not configured. A nil h is a no-op (Huddle Mail stays unwired); a
// second call is an error, because the name is taken.
func (a *SessionAPI) SetHuddleMail(h *HuddleMail) error {
	if h == nil {
		return nil
	}
	return a.builtinRegistry().register(HuddleMailServer, h.builtinMCP())
}

// WithBuiltinMCPServers has every session launch list the project's stored
// servers (base) plus every built-in server the project has on. A stored
// server named for a built-in is skipped: the name belongs to the registry.
func (a *SessionAPI) WithBuiltinMCPServers(base func(ctx context.Context, project pgtype.UUID) ([]string, error)) *SessionAPI {
	return a.WithMCPServers(a.builtinRegistry().Names(base, a.log))
}

// builtinRegistry returns the run's built-in server table, making it first.
func (a *SessionAPI) builtinRegistry() *builtinMCPRegistry {
	if a.runner.builtins == nil {
		a.runner.builtins = newBuiltinMCPRegistry()
	}
	return a.runner.builtins
}

// WithBuiltinToolSelection has the built-in dispatch apply a project's choice
// of each built-in server's tools (IMM-3001): the list omits unselected tools
// and a call to one is refused. Without it every tool is offered.
func (a *SessionAPI) WithBuiltinToolSelection(f BuiltinToolSelectionFunc) *SessionAPI {
	a.builtinRegistry().setSelection(f)
	return a
}

// BuiltinMCPTools lists a built-in server's tools as the selection screen
// shows them, unfiltered, or the reason it cannot (fixed words).
func (a *SessionAPI) BuiltinMCPTools(ctx context.Context, project pgtype.UUID, name string) ([]MCPToolInfo, string) {
	srv := a.builtinRegistry().get(name)
	if srv == nil {
		return nil, mcpToolsErrNotAvailable
	}
	on, err := srv.Enabled(ctx, project)
	if err != nil {
		return nil, mcpToolsErrNotAvailable
	}
	if !on {
		return nil, mcpToolsErrDisabled
	}
	raw, err := srv.List(ctx, project)
	if err != nil {
		return nil, mcpToolsErrNotAvailable
	}
	return parseMCPToolInfos(json.RawMessage(raw))
}

// SetIntegrationTools registers a built-in MCP server for every integration in
// reg that implements integrations.ToolProvider (IMM-3000). enabled says
// whether a project has that integration's tools on; nil means none does.
func (a *SessionAPI) SetIntegrationTools(reg *integrations.Registry, host integrations.Host, enabled func(ctx context.Context, kind string, project pgtype.UUID) (bool, error)) error {
	return a.builtinRegistry().addIntegrations(reg, host, enabled)
}

// mcpProxy is what a sessionRunner needs to answer MCP requests.
type mcpProxy struct {
	servers MCPServers
	client  MCPClient
}

// SetMCPProxy makes the API answer its harnesses' MCP requests from servers,
// calling the remote servers through client. Call it before Start. Without
// it every MCP request is refused.
func (a *SessionAPI) SetMCPProxy(servers MCPServers, client MCPClient) {
	a.runner.mcp = &mcpProxy{servers: servers, client: client}
}

// mcpNames returns the valid, distinct, ordered names of names. The built-in
// servers are valid here though no project server may take their names.
func mcpNames(names []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, n := range names {
		if (isBuiltinMCPName(n) || validateMCPName(n) == nil) && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

func mcpSet(names []string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}

// mcpCall is one MCP request of this run's harness being served.
type mcpCall struct{ cancel context.CancelFunc }

// mcpResponder is a session that can answer MCP requests; the hub's Session
// does.
type mcpResponder interface {
	RespondMCPListTools(ctx context.Context, result *harnessv1.McpListToolsResult) error
	RespondMCPCallTool(ctx context.Context, result *harnessv1.McpCallToolResult) error
}

// mcpReply sends one answer on the harness session.
type mcpReply func(ctx context.Context, rs mcpResponder) error

// serveMCP handles an MCP message of the run's harness, reporting whether m
// was one. Requests are served on their own goroutines so the drive loop
// keeps running while a remote server answers.
func (r *sessionRun) serveMCP(sess LabSession, m *harnessv1.FromHarness) bool {
	switch {
	case m.GetMcpListTools() != nil:
		q := m.GetMcpListTools()
		id := q.GetRequestId()
		turn := r.captureTurn()
		r.startMCP(sess, id, func(ctx context.Context) mcpReply {
			ctx = withMCPTurn(ctx, turn)
			tools, kind, msg := r.mcpList(ctx, q.GetServer())
			res := &harnessv1.McpListToolsResult{RequestId: id, ToolsJson: tools, Error: msg, ErrorKind: kind}
			return func(ctx context.Context, rs mcpResponder) error { return rs.RespondMCPListTools(ctx, res) }
		}, func(msg string) mcpReply {
			return func(ctx context.Context, rs mcpResponder) error {
				return rs.RespondMCPListTools(ctx, &harnessv1.McpListToolsResult{RequestId: id, Error: msg, ErrorKind: harnessv1.McpErrorKind_MCP_ERROR_KIND_INTERNAL})
			}
		})
	case m.GetMcpCallTool() != nil:
		q := m.GetMcpCallTool()
		id := q.GetRequestId()
		turn := r.captureTurn()
		r.startMCP(sess, id, func(ctx context.Context) mcpReply {
			ctx = withMCPTurn(ctx, turn)
			res := r.mcpCallTool(ctx, q)
			return func(ctx context.Context, rs mcpResponder) error { return rs.RespondMCPCallTool(ctx, res) }
		}, func(msg string) mcpReply {
			return func(ctx context.Context, rs mcpResponder) error {
				return rs.RespondMCPCallTool(ctx, &harnessv1.McpCallToolResult{RequestId: id, Error: msg, ErrorKind: harnessv1.McpErrorKind_MCP_ERROR_KIND_INTERNAL})
			}
		})
	case m.GetMcpCancel() != nil:
		r.cancelMCP(m.GetMcpCancel().GetRequestId())
	default:
		return false
	}
	return true
}

const mcpBusyText = "too many MCP requests are in flight; try again when one finishes"

// startMCP runs work for request id on its own goroutine and sends the reply
// it returns, unless the request was withdrawn. A request id already in
// flight is ignored; one over the in-flight cap is answered with busy.
func (r *sessionRun) startMCP(sess LabSession, id string, work func(ctx context.Context) mcpReply, fixed func(msg string) mcpReply) {
	if id == "" {
		r.log.Warn("session: an MCP request with no request id was ignored")
		return
	}
	r.mu.Lock()
	if r.mcpCalls[id] != nil {
		r.mu.Unlock()
		return
	}
	full := len(r.mcpCalls) >= mcpMaxInFlight
	var ctx context.Context
	var cancel context.CancelFunc
	if !full {
		ctx, cancel = context.WithCancel(r.ctx)
		if r.mcpCalls == nil {
			r.mcpCalls = map[string]*mcpCall{}
		}
		r.mcpCalls[id] = &mcpCall{cancel: cancel}
	}
	r.mu.Unlock()
	deliver := func(send mcpReply) {
		rs, ok := sess.(mcpResponder)
		if !ok {
			r.log.Warn("session: the harness session cannot be sent an MCP result", zap.String("request_id", id))
			return
		}
		sctx, scancel := context.WithTimeout(context.WithoutCancel(r.ctx), labWriteTimeout)
		defer scancel()
		if err := send(sctx, rs); err != nil {
			r.log.Warn("session: an MCP result was not delivered", zap.String("request_id", id), zap.Error(err))
			// A marshal or send failure must not leave the harness waiting:
			// try once more with a fixed INTERNAL error. When the stream is
			// gone this fails too, and the harness's call died with it.
			if errors.Is(err, hub.ErrNotConnected) {
				return
			}
			if err := fixed(mcpUndeliverableText)(sctx, rs); err != nil {
				r.log.Warn("session: the fixed MCP error was not delivered either", zap.String("request_id", id), zap.Error(err))
			}
		}
	}
	if full {
		r.log.Warn("session: too many MCP requests in flight", zap.String("request_id", id))
		deliver(fixed(mcpBusyText))
		return
	}
	r.c.wg.Add(1)
	go func() {
		defer r.c.wg.Done()
		defer cancel()
		send := work(ctx)
		r.mu.Lock()
		delete(r.mcpCalls, id)
		r.mu.Unlock()
		// A withdrawn request has no answer: the harness settled the call.
		if ctx.Err() != nil {
			return
		}
		deliver(send)
	}()
}

// cancelMCP is the harness withdrawing request id. An unknown or finished
// id does nothing.
func (r *sessionRun) cancelMCP(id string) {
	r.mu.Lock()
	call := r.mcpCalls[id]
	r.mu.Unlock()
	if call != nil {
		call.cancel()
	}
}

// mcpResolved is the server a request is about, after every guard.
type mcpResolved struct {
	key    mcpclient.Key
	target mcpclient.Target
	cfg    MCPServerConfig
}

// mcpCheck applies the guards, in order: the server is in this session's
// launch config (which an unattended session never has), a proxy exists, the project has the
// server and it is enabled. On a refusal it returns the kind and the words
// for the model, and nothing has been dialled.
func (r *sessionRun) mcpCheck(ctx context.Context, name string) (*mcpResolved, harnessv1.McpErrorKind, string) {
	return r.mcpResolve(ctx, name, true)
}

// mcpResolve is mcpCheck with the requester check optional. A list passes
// false: it names tools, never the owner's data, and the harness keeps the
// answer for the life of its server, so refusing it in one person's turn would
// leave the owner's later turns without the tools (IMM-2782).
func (r *sessionRun) mcpResolve(ctx context.Context, name string, checkRequester bool) (*mcpResolved, harnessv1.McpErrorKind, string) {
	notConfigured := func() (*mcpResolved, harnessv1.McpErrorKind, string) {
		return nil, harnessv1.McpErrorKind_MCP_ERROR_KIND_NOT_CONFIGURED,
			"the MCP server " + quoteName(name) + " is not available to this session"
	}
	if !r.mcpAllows(name) {
		return notConfigured()
	}
	p := r.c.mcp
	if p == nil || p.servers == nil || p.client == nil {
		return notConfigured()
	}
	// The session's starter's personal servers are in the lookup, the
	// starter's and nobody else's (IMM-2747).
	cfg, ok, err := p.servers.MCPServer(withMCPOwner(ctx, r.mcpOwnerNow()), r.projectID, name)
	if err != nil {
		r.log.Warn("session: reading an MCP server failed", zap.String("server", name), zap.Error(err))
		return nil, harnessv1.McpErrorKind_MCP_ERROR_KIND_INTERNAL, "the MCP server " + quoteName(name) + " could not be looked up"
	}
	if !ok || !cfg.Enabled {
		return notConfigured()
	}
	if cfg.Tier == MCPTierPersonal && checkRequester {
		// A personal server is its owner's account: the call goes through
		// only when the person who asked for this turn is the owner (IMM-2782).
		if kind, msg, refused := r.personalNotConfigured(ctx, name); refused {
			return nil, kind, msg
		}
	}
	key := mcpclient.Key{Project: r.projectID, Server: name}
	if cfg.Tier == MCPTierPersonal {
		// Two people's personal servers may share a name in one project, and
		// a cached connection holds one account's credential: the row's id
		// keeps each account its own.
		key.Server = cfg.ID
	}
	return &mcpResolved{
		key:    key,
		target: mcpclient.Target{URL: cfg.URL, Transport: cfg.Transport, Credentials: cfg.Credentials, Fingerprint: cfg.Fingerprint},
		cfg:    cfg,
	}, 0, ""
}

// cleanText makes s valid UTF-8 and at most max bytes, cutting on a rune
// boundary.
func cleanText(s string, max int) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	if len(s) <= max {
		return s
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max]
}

func quoteName(s string) string {
	if len(s) > 64 {
		s = s[:64]
	}
	return `"` + strings.Map(func(r rune) rune {
		if r < 0x20 || r == '"' || r == '\\' {
			return '?'
		}
		return r
	}, s) + `"`
}

func (r *sessionRun) mcpList(ctx context.Context, name string) (string, harnessv1.McpErrorKind, string) {
	if isBuiltinMCPName(name) {
		return r.builtinList(ctx, name)
	}
	res, kind, msg := r.mcpResolve(ctx, name, false)
	if res == nil {
		return "", kind, msg
	}
	tools, err := r.c.mcp.client.ListTools(ctx, res.key, res.target)
	if err != nil {
		kind, msg := r.mcpFailure(res, name, err)
		return "", kind, msg
	}
	r.noteMCPOK(res)
	if len(tools) > mcpMaxResultBytes {
		return "", harnessv1.McpErrorKind_MCP_ERROR_KIND_TOO_LARGE, "the MCP server " + quoteName(name) + " answered with more than the size limit"
	}
	if !utf8.Valid(tools) {
		return "", harnessv1.McpErrorKind_MCP_ERROR_KIND_INTERNAL, mcpBadUTF8Text
	}
	if res.cfg.ToolsLimited {
		// Read again at every list, so a selection saved mid-session takes
		// effect at the next one (IMM-2870).
		kept, err := filterMCPTools(tools, res.cfg.Tools)
		if err != nil {
			r.log.Warn("session: an MCP server's tool list could not be filtered", zap.String("server", name), zap.Error(err))
			return "", harnessv1.McpErrorKind_MCP_ERROR_KIND_INTERNAL, "the MCP server " + quoteName(name) + " answered with a tool list that could not be read"
		}
		tools = kept
	}
	return string(tools), 0, ""
}

func (r *sessionRun) mcpCallTool(ctx context.Context, q *harnessv1.McpCallTool) *harnessv1.McpCallToolResult {
	out := &harnessv1.McpCallToolResult{RequestId: q.GetRequestId()}
	if isBuiltinMCPName(q.GetServer()) {
		return r.builtinCall(ctx, q, out)
	}
	res, kind, msg := r.mcpCheck(ctx, q.GetServer())
	if res == nil {
		out.ErrorKind, out.Error = kind, msg
		return out
	}
	if q.GetTool() == "" {
		out.ErrorKind, out.Error = harnessv1.McpErrorKind_MCP_ERROR_KIND_INTERNAL, "the tool name is empty"
		return out
	}
	if !res.cfg.toolAllowed(q.GetTool()) {
		// IMM-2870: the project did not select this tool, so nothing is dialled.
		out.ErrorKind, out.Error = harnessv1.McpErrorKind_MCP_ERROR_KIND_INTERNAL, mcpToolNotSelectedText(q.GetServer(), q.GetTool())
		return out
	}
	var args json.RawMessage
	if a := q.GetArgumentsJson(); a != "" {
		if !json.Valid([]byte(a)) {
			out.ErrorKind, out.Error = harnessv1.McpErrorKind_MCP_ERROR_KIND_INTERNAL, "the tool arguments are not valid JSON"
			return out
		}
		args = json.RawMessage(a)
	}
	cr, err := r.c.mcp.client.CallTool(ctx, res.key, res.target, q.GetTool(), args)
	if err != nil {
		out.ErrorKind, out.Error = r.mcpFailure(res, q.GetServer(), err)
		return out
	}
	r.noteMCPOK(res)
	if len(cr.Content)+len(cr.Structured) > mcpMaxResultBytes {
		out.ErrorKind, out.Error = harnessv1.McpErrorKind_MCP_ERROR_KIND_TOO_LARGE, "the MCP server "+quoteName(q.GetServer())+" answered with more than the size limit"
		return out
	}
	// proto3 strings must be valid UTF-8; a marshal failure would leave the
	// harness waiting.
	if !utf8.Valid(cr.Content) || !utf8.Valid(cr.Structured) {
		out.ErrorKind, out.Error = harnessv1.McpErrorKind_MCP_ERROR_KIND_INTERNAL, mcpBadUTF8Text
		return out
	}
	out.ContentJson, out.IsError, out.StructuredContentJson = string(cr.Content), cr.IsError, string(cr.Structured)
	return out
}

// mcpFailure turns a client error into a kind and words for the model. The
// words are fixed per kind, so nothing the credential provider or a
// transport error carried reaches the model; the one remote text passed on
// is a JSON-RPC error's own message, bounded.
func (r *sessionRun) mcpFailure(res *mcpResolved, name string, err error) (harnessv1.McpErrorKind, string) {
	r.noteMCPFailure(res, err)
	r.noticeMCPFailure(res, name, err)
	n := quoteName(name)
	var rpc *mcpclient.RPCError
	switch {
	case errors.Is(err, mcpclient.ErrNeedsAuth):
		return harnessv1.McpErrorKind_MCP_ERROR_KIND_NEEDS_AUTH, "the MCP server " + n + " needs to be connected again in the project's settings"
	case errors.Is(err, mcpclient.ErrTimeout):
		return harnessv1.McpErrorKind_MCP_ERROR_KIND_TIMEOUT, "the MCP server " + n + " did not answer in time"
	case errors.Is(err, mcpclient.ErrTooLarge):
		return harnessv1.McpErrorKind_MCP_ERROR_KIND_TOO_LARGE, "the MCP server " + n + " answered with more than the size limit"
	case errors.As(err, &rpc):
		m := cleanText(rpc.Message, mcpErrTextMax)
		return harnessv1.McpErrorKind_MCP_ERROR_KIND_INTERNAL, "the MCP server " + n + " refused the request: " + m
	case errors.Is(err, mcpclient.ErrUnreachable), errors.Is(err, mcpclient.ErrForbiddenAddr):
		r.log.Warn("session: an MCP server is unreachable", zap.String("server", name), zap.Error(err))
		return harnessv1.McpErrorKind_MCP_ERROR_KIND_UNREACHABLE, "the MCP server " + n + " could not be reached"
	case errors.Is(err, context.Canceled):
		return harnessv1.McpErrorKind_MCP_ERROR_KIND_CANCELLED, "the request was cancelled"
	}
	r.log.Warn("session: an MCP request failed", zap.String("server", name), zap.Error(err))
	return harnessv1.McpErrorKind_MCP_ERROR_KIND_INTERNAL, "the MCP request failed"
}

// noteMCPOK clears an error status once a call works.
func (r *sessionRun) noteMCPOK(res *mcpResolved) {
	if res.cfg.Status == MCPStatusError {
		r.setMCPStatus(res, MCPStatusConnected, MCPDetailNone)
	}
}

// noteMCPFailure records on the server's row what a failed call says about
// it, as the fixed text of a MCPDetailKind only. A call that merely ran long
// (a timeout), was cancelled, or was refused by the remote server's own
// JSON-RPC error says nothing about the connection and changes nothing. An
// oauth server already waiting for a connection keeps that status.
func (r *sessionRun) noteMCPFailure(res *mcpResolved, err error) {
	switch {
	case errors.Is(err, mcpclient.ErrCredentialInvalid):
		r.setMCPStatus(res, MCPStatusError, MCPDetailSecretInvalid)
	case errors.Is(err, mcpclient.ErrCredentialMissing):
		r.setMCPStatus(res, MCPStatusError, MCPDetailSecretMissing)
	case errors.Is(err, mcpclient.ErrNeedsAuth):
		if res.cfg.AuthKind == "oauth" {
			if res.cfg.Status != MCPStatusNeedsAuth {
				r.setMCPStatus(res, MCPStatusNeedsAuth, MCPDetailRefreshFailed)
			}
			return
		}
		r.setMCPStatus(res, MCPStatusError, MCPDetailRejected)
	case errors.Is(err, mcpclient.ErrUnreachable), errors.Is(err, mcpclient.ErrForbiddenAddr):
		if res.cfg.Status != MCPStatusNeedsAuth {
			r.setMCPStatus(res, MCPStatusError, MCPDetailUnreachable)
		}
	}
}

func (r *sessionRun) setMCPStatus(res *mcpResolved, status string, kind MCPDetailKind) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), labWriteTimeout)
	defer cancel()
	if err := r.c.mcp.servers.SetMCPServerStatus(ctx, MCPStatusChange{
		ProjectID: r.projectID, Name: res.key.Server, ServerID: res.cfg.ID, Tier: res.cfg.Tier,
		SeenStatus: res.cfg.Status, SeenDetail: res.cfg.StatusDetail, Status: status, Kind: kind}); err != nil {
		r.log.Warn("session: recording an MCP server's status failed", zap.String("server", res.key.Server), zap.Error(err))
	}
}

// builtinServer returns the built-in server when it is in this session's
// launch config (which an unattended session never has) and wired, else nil.
// The project's opt-in is checked by the server itself on every request.
func (r *sessionRun) builtinServer(name string) BuiltinMCPServer {
	if !r.mcpAllows(name) {
		return nil
	}
	return r.c.builtins.get(name)
}

func (r *sessionRun) builtinList(ctx context.Context, name string) (string, harnessv1.McpErrorKind, string) {
	srv := r.builtinServer(name)
	if srv == nil {
		return "", harnessv1.McpErrorKind_MCP_ERROR_KIND_NOT_CONFIGURED, "the MCP server " + quoteName(name) + " is not available to this session"
	}
	var pid pgtype.UUID
	if err := pid.Scan(r.projectID); err != nil {
		return "", harnessv1.McpErrorKind_MCP_ERROR_KIND_INTERNAL, "the MCP request failed"
	}
	tools, err := srv.List(ctx, pid)
	if err != nil {
		return "", harnessv1.McpErrorKind_MCP_ERROR_KIND_NOT_CONFIGURED, cleanText(err.Error(), mcpErrTextMax)
	}
	// IMM-3001: read at every list, so a selection saved mid-session takes
	// effect at the next one. A selection that cannot be read lists nothing.
	limited, keep, err := r.c.builtins.toolSelection(ctx, pid, name)
	if err != nil {
		r.log.Warn("session: reading a built-in server's tool selection failed", zap.String("server", name), zap.Error(err))
		return "", harnessv1.McpErrorKind_MCP_ERROR_KIND_INTERNAL, "the MCP server " + quoteName(name) + " could not be looked up"
	}
	if limited {
		kept, err := filterMCPTools(json.RawMessage(tools), keep)
		if err != nil {
			r.log.Warn("session: a built-in server's tool list could not be filtered", zap.String("server", name), zap.Error(err))
			return "", harnessv1.McpErrorKind_MCP_ERROR_KIND_INTERNAL, "the MCP server " + quoteName(name) + " answered with a tool list that could not be read"
		}
		tools = string(kept)
	}
	return tools, 0, ""
}

// builtinCall answers a call of a built-in server. A refusal is a tool
// error the model reads (is_error with a text), not a protocol error.
func (r *sessionRun) builtinCall(ctx context.Context, q *harnessv1.McpCallTool, out *harnessv1.McpCallToolResult) *harnessv1.McpCallToolResult {
	srv := r.builtinServer(q.GetServer())
	if srv == nil {
		out.ErrorKind, out.Error = harnessv1.McpErrorKind_MCP_ERROR_KIND_NOT_CONFIGURED, "the MCP server "+quoteName(q.GetServer())+" is not available to this session"
		return out
	}
	var pid pgtype.UUID
	if err := pid.Scan(r.projectID); err != nil {
		out.ErrorKind, out.Error = harnessv1.McpErrorKind_MCP_ERROR_KIND_INTERNAL, "the MCP request failed"
		return out
	}
	args := q.GetArgumentsJson()
	if args == "" {
		args = "{}"
	}
	if !json.Valid([]byte(args)) {
		out.ErrorKind, out.Error = harnessv1.McpErrorKind_MCP_ERROR_KIND_INTERNAL, "the tool arguments are not valid JSON"
		return out
	}
	// IMM-3001: a tool the project did not select is refused before the server
	// sees it, whatever name the model saw in an earlier list.
	limited, keep, err := r.c.builtins.toolSelection(ctx, pid, q.GetServer())
	if err != nil {
		r.log.Warn("session: reading a built-in server's tool selection failed", zap.String("server", q.GetServer()), zap.Error(err))
		out.ErrorKind, out.Error = harnessv1.McpErrorKind_MCP_ERROR_KIND_INTERNAL, "the MCP server "+quoteName(q.GetServer())+" could not be looked up"
		return out
	}
	if limited && !(MCPServerConfig{ToolsLimited: true, Tools: keep}).toolAllowed(q.GetTool()) {
		out.ErrorKind, out.Error = harnessv1.McpErrorKind_MCP_ERROR_KIND_INTERNAL, mcpToolNotSelectedText(q.GetServer(), q.GetTool())
		return out
	}
	res := srv.Call(ctx, BuiltinMCPCall{Project: pid, Session: r.id, StartedBy: r.firstBy, Tool: q.GetTool(), Args: args})
	body, err := json.Marshal([]map[string]string{{"type": "text", "text": cleanText(res.Text, mcpMaxResultBytes)}})
	if err != nil {
		out.ErrorKind, out.Error = harnessv1.McpErrorKind_MCP_ERROR_KIND_INTERNAL, mcpUndeliverableText
		return out
	}
	out.ContentJson, out.IsError = string(body), res.IsError
	if res.Notice != "" {
		r.notice(SessionNotice{Code: res.NoticeCode, Text: r.scrub.text(res.Notice)})
	}
	return out
}
