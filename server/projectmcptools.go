package server

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/mcpclient"
)

// A project's choice of which of a server's tools its sessions load
// (IMM-2870). The storage, the launch config and the proxy's guards are in
// mcptoolselect.go; these are the two routes the server's settings use.

// ProjectMCPToolsPath is GET (the server's tools and the selection) and PUT
// (replace the selection) of one server of the project.
const ProjectMCPToolsPath = ProjectMCPServerPath + "/tools"

// mcpToolsListTimeout bounds the listing GET makes of the remote server.
const mcpToolsListTimeout = 30 * time.Second

// WithMCPToolLister gives the tools route the registry and client it lists a
// server's tools with, the same pair the session proxy uses. Without it GET
// answers the selection and a tools_error.
func (a *ProjectMCPServerAPI) WithMCPToolLister(servers MCPServers, client MCPClient) *ProjectMCPServerAPI {
	a.toolServers, a.toolClient = servers, client
	return a
}

// MCPToolInfo is one tool of a server as the settings list it.
type MCPToolInfo struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty" doc:"The server's own description, cut to 300 characters."`
}

// ProjectMCPToolsBody is the selection, and on GET the server's tools.
type ProjectMCPToolsBody struct {
	All        bool          `json:"all" doc:"true: every tool of the server, including tools it adds later. This is the default."`
	Selected   []string      `json:"selected" nullable:"false" doc:"When all is false, the tool names the project's sessions load, in the order saved. Empty when all is true. May name a tool the server no longer lists."`
	Tools      []MCPToolInfo `json:"tools,omitempty" doc:"GET only: the tools the server lists now, in its order. Empty when it could not be listed (see tools_error)."`
	ToolsError string        `json:"tools_error,omitempty" doc:"GET only: why the server's tools could not be listed, in fixed words. The selection is still returned."`
}

// ProjectMCPToolsOutput is the response of both routes.
type ProjectMCPToolsOutput struct{ Body ProjectMCPToolsBody }

// PutProjectMCPToolsInput is the request of PUT .../tools.
type PutProjectMCPToolsInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	ServerID  string `path:"serverID" format:"uuid" doc:"The server's id."`
	Body      struct {
		All   bool     `json:"all" doc:"true: every tool of the server (removes the stored selection). false: only the tools in tools."`
		Tools []string `json:"tools,omitempty" doc:"With all false: 1 to 500 tool names, each 1 to 128 bytes with no control character. Repeats are dropped. A name the server does not list is kept (it may be down), and offers nothing until the server lists it."`
	}
}

// effectiveServer is the server as the project's effective list holds it, of
// any tier but personal; 404 for a server the project does not have (another
// project's or organization's, a personal one, one shadowed by a nearer tier).
func (a *ProjectMCPServerAPI) effectiveServer(ctx context.Context, project, srv pgtype.UUID) (sqlc.ProjectMcpServer, error) {
	if _, err := a.store.GetProject(ctx, project); errors.Is(err, pgx.ErrNoRows) {
		return sqlc.ProjectMcpServer{}, errNoSuchProject()
	} else if err != nil {
		return sqlc.ProjectMcpServer{}, a.internal(ctx, "read project", err)
	}
	rows, err := a.store.ListEffectiveProjectMCPServers(ctx, project)
	if err != nil {
		return sqlc.ProjectMcpServer{}, a.internal(ctx, "list project MCP servers", err)
	}
	for _, r := range rows {
		if r.ProjectMcpServer.ID == srv {
			return r.ProjectMcpServer, nil
		}
	}
	return sqlc.ProjectMcpServer{}, errNoSuchMCPServer()
}

func (a *ProjectMCPServerAPI) selectionOf(ctx context.Context, project, srv pgtype.UUID) (ProjectMCPToolsBody, error) {
	rows, err := a.store.ListProjectMCPToolSelections(ctx, project)
	if err != nil {
		return ProjectMCPToolsBody{}, a.internal(ctx, "read the MCP tool selections", err)
	}
	for _, r := range rows {
		if r.ServerID == srv {
			return ProjectMCPToolsBody{Selected: append([]string{}, r.Tools...)}, nil
		}
	}
	return ProjectMCPToolsBody{All: true, Selected: []string{}}, nil
}

// GetTools is GET /api/v1/projects/{projectID}/mcp-servers/{serverID}/tools.
func (a *ProjectMCPServerAPI) GetTools(ctx context.Context, in *ProjectMCPServerInput) (*ProjectMCPToolsOutput, error) {
	project, err := a.project(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	srv, err := parseServerID(in.ServerID)
	if err != nil {
		return nil, err
	}
	row, err := a.effectiveServer(ctx, project, srv)
	if err != nil {
		return nil, err
	}
	out := &ProjectMCPToolsOutput{}
	if out.Body, err = a.selectionOf(ctx, project, srv); err != nil {
		return nil, err
	}
	out.Body.Tools, out.Body.ToolsError = a.listRemoteTools(ctx, project, row.Name)
	return out, nil
}

// Fixed words for a listing that failed: never the remote's text, a url or a credential.
const (
	mcpToolsErrNeedsAuth    = "the server needs to be connected first"
	mcpToolsErrDisabled     = "the server is off for this project"
	mcpToolsErrUnreachable  = "the server could not be reached"
	mcpToolsErrTimeout      = "the server did not answer in time"
	mcpToolsErrTooLarge     = "the server answered with more than the size limit"
	mcpToolsErrUnreadable   = "the server's tool list could not be read"
	mcpToolsErrNotAvailable = "this server cannot list tools now"
)

// listRemoteTools lists the server's tools with the credentials the session
// proxy would use. A failure is words, not an HTTP error: the selection is
// still worth showing.
func (a *ProjectMCPServerAPI) listRemoteTools(ctx context.Context, project pgtype.UUID, name string) ([]MCPToolInfo, string) {
	if a.toolServers == nil || a.toolClient == nil {
		return nil, mcpToolsErrNotAvailable
	}
	ctx, cancel := context.WithTimeout(ctx, mcpToolsListTimeout)
	defer cancel()
	pid := uuidString(project)
	cfg, ok, err := a.toolServers.MCPServer(ctx, pid, name)
	if err != nil || !ok {
		return nil, mcpToolsErrNotAvailable
	}
	if !cfg.Enabled {
		return nil, mcpToolsErrDisabled
	}
	raw, err := a.toolClient.ListTools(ctx, mcpclient.Key{Project: pid, Server: name},
		mcpclient.Target{URL: cfg.URL, Transport: cfg.Transport, Credentials: cfg.Credentials, Fingerprint: cfg.Fingerprint})
	switch {
	case err == nil:
	case errors.Is(err, mcpclient.ErrNeedsAuth), errors.Is(err, mcpclient.ErrCredentialMissing), errors.Is(err, mcpclient.ErrCredentialInvalid):
		return nil, mcpToolsErrNeedsAuth
	case errors.Is(err, mcpclient.ErrTimeout), errors.Is(err, context.DeadlineExceeded):
		return nil, mcpToolsErrTimeout
	case errors.Is(err, mcpclient.ErrTooLarge):
		return nil, mcpToolsErrTooLarge
	default:
		a.log.Warn("list an MCP server's tools failed", zap.String("server", name), zap.Error(err))
		return nil, mcpToolsErrUnreachable
	}
	return parseMCPToolInfos(raw)
}

// parseMCPToolInfos reads a tools/list array into the settings' tool rows, or
// answers the fixed words for an array that cannot be read.
func parseMCPToolInfos(raw json.RawMessage) ([]MCPToolInfo, string) {
	var tools []struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal(raw, &tools); err != nil {
		return nil, mcpToolsErrUnreadable
	}
	out := make([]MCPToolInfo, 0, len(tools))
	for _, t := range tools {
		if t.Name != "" {
			out = append(out, MCPToolInfo{Name: t.Name, Description: cleanText(t.Description, 300)})
		}
	}
	return out, ""
}

// PutTools is PUT /api/v1/projects/{projectID}/mcp-servers/{serverID}/tools.
// all true clears the stored selection (and audits only a change); otherwise
// the names replace it. 422 for names the rules refuse, 404 for a server the
// project does not have. Sessions launched from now on load only those tools,
// and the proxy refuses any other tool at once, in a running session too.
func (a *ProjectMCPServerAPI) PutTools(ctx context.Context, in *PutProjectMCPToolsInput) (*ProjectMCPToolsOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, errMCPCaller()
	}
	project, err := a.project(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	srv, err := parseServerID(in.ServerID)
	if err != nil {
		return nil, err
	}
	row, err := a.effectiveServer(ctx, project, srv)
	if err != nil {
		return nil, err
	}
	var names []string
	if !in.Body.All {
		if names, err = validMCPToolSelection(in.Body.Tools); err != nil {
			return nil, huma.Error422UnprocessableEntity(err.Error())
		}
	}
	err = a.store.inTx(ctx, func(tx projectMCPTx) error {
		if in.Body.All {
			n, err := tx.DeleteProjectMCPToolSelection(ctx, sqlc.DeleteProjectMCPToolSelectionParams{ProjectID: project, ServerID: srv})
			if err != nil {
				return a.internal(ctx, "clear the MCP tool selection", err)
			}
			if n == 0 {
				return nil // nothing was stored, so nothing changed and nothing is audited
			}
			return a.audit(ctx, tx, project, s.UserID, "delete", row.Name+" tools")
		}
		if err := tx.UpsertProjectMCPToolSelection(ctx, sqlc.UpsertProjectMCPToolSelectionParams{ProjectID: project, ServerID: srv, Tools: names, CreatedBy: s.UserID}); err != nil {
			return a.internal(ctx, "store the MCP tool selection", err)
		}
		return a.audit(ctx, tx, project, s.UserID, "set", row.Name+" tools")
	})
	if err != nil {
		return nil, err
	}
	out := &ProjectMCPToolsOutput{}
	if out.Body, err = a.selectionOf(ctx, project, srv); err != nil {
		return nil, err
	}
	return out, nil
}
