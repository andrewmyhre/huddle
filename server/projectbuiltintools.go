package server

import (
	"context"
	"errors"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// A project's choice of which of a built-in MCP server's tools its sessions
// load (IMM-3001, ADR 0004 section 7A). The sibling of projectmcptools.go for
// the servers the API serves itself, which have no project_mcp_servers row:
// the selection is keyed by the reserved server name
// (project_builtin_tool_selections). The semantics, the body, the permission
// (ProjectMCPServers: Read to read, Patch to write) and the audit (kind
// mcp_server, subject the server's name and "tools") are those of a user
// server's, so the settings treat both alike. The dispatch applies it in
// builtinList and builtinCall (mcpproxy.go).

// ProjectBuiltinMCPToolsPath is GET (the server's tools and the selection) and
// PUT (replace the selection) of one built-in server of the project.
const ProjectBuiltinMCPToolsPath = ProjectPath + "/builtin-mcp-servers/{name}/tools"

// projectBuiltinToolsStore is what the routes read and write through.
type projectBuiltinToolsStore interface {
	GetProject(ctx context.Context, id pgtype.UUID) (sqlc.Project, error)
	ListProjectBuiltinToolSelections(ctx context.Context, projectID pgtype.UUID) ([]sqlc.ProjectBuiltinToolSelection, error)
	inTx(ctx context.Context, fn func(projectBuiltinToolsTx) error) error
}

type projectBuiltinToolsTx interface {
	UpsertProjectBuiltinToolSelection(ctx context.Context, arg sqlc.UpsertProjectBuiltinToolSelectionParams) error
	DeleteProjectBuiltinToolSelection(ctx context.Context, arg sqlc.DeleteProjectBuiltinToolSelectionParams) (int64, error)
	InsertProjectAuditEvent(ctx context.Context, arg sqlc.InsertProjectAuditEventParams) error
}

type pgProjectBuiltinToolsStore struct {
	*sqlc.Queries
	pool *pgxpool.Pool
}

func (s pgProjectBuiltinToolsStore) inTx(ctx context.Context, fn func(projectBuiltinToolsTx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return fn(sqlc.New(tx)) })
}

// ProjectBuiltinMCPToolsInput names a project and a built-in server.
type ProjectBuiltinMCPToolsInput struct {
	ProjectID string `path:"projectID" format:"uuid" doc:"The project's id."`
	Name      string `path:"name" doc:"The built-in server's name, such as huddle_mail."`
}

// PutProjectBuiltinMCPToolsInput is the request of PUT .../tools.
type PutProjectBuiltinMCPToolsInput struct {
	ProjectID string `path:"projectID" format:"uuid" doc:"The project's id."`
	Name      string `path:"name" doc:"The built-in server's name, such as huddle_mail."`
	Body      struct {
		All   bool     `json:"all" doc:"true: every tool of the server (removes the stored selection). false: only the tools in tools."`
		Tools []string `json:"tools,omitempty" doc:"With all false: 1 to 500 tool names, each 1 to 128 bytes with no control character. Repeats are dropped. A name the server does not list is kept and offers nothing until the server lists it."`
	}
}

// ProjectBuiltinMCPToolsAPI serves the built-in server tool selection routes.
type ProjectBuiltinMCPToolsAPI struct {
	store projectBuiltinToolsStore
	log   *zap.Logger
	// lister lists a built-in server's tools for GET (SessionAPI.BuiltinMCPTools);
	// nil answers a list with tools_error.
	lister func(ctx context.Context, project pgtype.UUID, name string) ([]MCPToolInfo, string)
}

// NewProjectBuiltinMCPToolsAPI returns the handlers. pool is used only when a
// handler runs, so the OpenAPI command passes nil.
func NewProjectBuiltinMCPToolsAPI(pool *pgxpool.Pool, log *zap.Logger) *ProjectBuiltinMCPToolsAPI {
	if log == nil {
		log = zap.NewNop()
	}
	a := &ProjectBuiltinMCPToolsAPI{log: log.With(zap.String("scope", logging.ScopeAPI))}
	if pool != nil {
		a.store = pgProjectBuiltinToolsStore{Queries: sqlc.New(pool), pool: pool}
	}
	return a
}

// WithToolLister gives GET the function that lists a built-in server's tools.
func (a *ProjectBuiltinMCPToolsAPI) WithToolLister(f func(ctx context.Context, project pgtype.UUID, name string) ([]MCPToolInfo, string)) *ProjectBuiltinMCPToolsAPI {
	a.lister = f
	return a
}

func (a *ProjectBuiltinMCPToolsAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the MCP tool selection store failed; try again")
}

// target is the project and the built-in server, 404 for either that does not
// exist (a name that is not a reserved built-in one included).
func (a *ProjectBuiltinMCPToolsAPI) target(ctx context.Context, rawProject, name string) (pgtype.UUID, error) {
	id, err := parseProjectID(rawProject)
	if err != nil {
		return id, err
	}
	if !isBuiltinMCPName(name) {
		return id, errNoSuchMCPServer()
	}
	if _, err := a.store.GetProject(ctx, id); errors.Is(err, pgx.ErrNoRows) {
		return id, errNoSuchProject()
	} else if err != nil {
		return id, a.internal(ctx, "read project", err)
	}
	return id, nil
}

func (a *ProjectBuiltinMCPToolsAPI) selectionOf(ctx context.Context, project pgtype.UUID, name string) (ProjectMCPToolsBody, error) {
	rows, err := a.store.ListProjectBuiltinToolSelections(ctx, project)
	if err != nil {
		return ProjectMCPToolsBody{}, a.internal(ctx, "read the built-in MCP tool selections", err)
	}
	for _, r := range rows {
		if r.BuiltinName == name {
			return ProjectMCPToolsBody{Selected: append([]string{}, r.Tools...)}, nil
		}
	}
	return ProjectMCPToolsBody{All: true, Selected: []string{}}, nil
}

// Get is GET /api/v1/projects/{projectID}/builtin-mcp-servers/{name}/tools.
func (a *ProjectBuiltinMCPToolsAPI) Get(ctx context.Context, in *ProjectBuiltinMCPToolsInput) (*ProjectMCPToolsOutput, error) {
	project, err := a.target(ctx, in.ProjectID, in.Name)
	if err != nil {
		return nil, err
	}
	out := &ProjectMCPToolsOutput{}
	if out.Body, err = a.selectionOf(ctx, project, in.Name); err != nil {
		return nil, err
	}
	if a.lister == nil {
		out.Body.ToolsError = mcpToolsErrNotAvailable
	} else {
		out.Body.Tools, out.Body.ToolsError = a.lister(ctx, project, in.Name)
	}
	return out, nil
}

// Put is PUT /api/v1/projects/{projectID}/builtin-mcp-servers/{name}/tools.
// all true clears the stored selection (and audits only a change); otherwise
// the names replace it. 422 for names the rules refuse, 404 for a name that is
// not a built-in server. Sessions launched from now on load only those tools,
// and the dispatch refuses any other tool at once, in a running session too.
func (a *ProjectBuiltinMCPToolsAPI) Put(ctx context.Context, in *PutProjectBuiltinMCPToolsInput) (*ProjectMCPToolsOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, errMCPCaller()
	}
	project, err := a.target(ctx, in.ProjectID, in.Name)
	if err != nil {
		return nil, err
	}
	var names []string
	if !in.Body.All {
		if names, err = validMCPToolSelection(in.Body.Tools); err != nil {
			return nil, huma.Error422UnprocessableEntity(err.Error())
		}
	}
	audit := func(tx projectBuiltinToolsTx, action string) error {
		id, err := newUUID()
		if err != nil {
			return a.internal(ctx, "mint audit id", err)
		}
		if err := tx.InsertProjectAuditEvent(ctx, sqlc.InsertProjectAuditEventParams{ID: id, ProjectID: project, Actor: s.UserID,
			Kind: "mcp_server", Action: action, Subject: in.Name + " tools"}); err != nil {
			return a.internal(ctx, "write project audit event", err)
		}
		return nil
	}
	err = a.store.inTx(ctx, func(tx projectBuiltinToolsTx) error {
		if in.Body.All {
			n, err := tx.DeleteProjectBuiltinToolSelection(ctx, sqlc.DeleteProjectBuiltinToolSelectionParams{ProjectID: project, BuiltinName: in.Name})
			if err != nil {
				return a.internal(ctx, "clear the built-in MCP tool selection", err)
			}
			if n == 0 {
				return nil // nothing was stored, so nothing changed and nothing is audited
			}
			return audit(tx, "delete")
		}
		if err := tx.UpsertProjectBuiltinToolSelection(ctx, sqlc.UpsertProjectBuiltinToolSelectionParams{ProjectID: project, BuiltinName: in.Name, Tools: names, CreatedBy: s.UserID}); err != nil {
			return a.internal(ctx, "store the built-in MCP tool selection", err)
		}
		return audit(tx, "set")
	})
	if err != nil {
		return nil, err
	}
	out := &ProjectMCPToolsOutput{}
	if out.Body, err = a.selectionOf(ctx, project, in.Name); err != nil {
		return nil, err
	}
	return out, nil
}
