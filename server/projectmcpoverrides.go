package server

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// A project's choice about an inherited MCP server (IMM-2745). An
// organization or install server is shared by every project it reaches, and
// the project routes cannot change it (404, IMM-2742), so the one thing a
// Project Manager may do with it is turn it off for this project, and back
// on. The override can only turn a server off: the server's own enabled flag
// and the override must both allow it (project_mcp_overrides, IMM-2741).

// ProjectMCPOverridePath is PUT (switch the server off for the project) and
// DELETE (back to inheriting it as its tier set it) of one inherited server.
const ProjectMCPOverridePath = ProjectMCPServerPath + "/override"

// ProjectMCPOverrideInput is the request of PUT .../override.
type ProjectMCPOverrideInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	ServerID  string `path:"serverID" format:"uuid" doc:"The server's id."`
	Body      struct {
		Enabled bool `json:"enabled" doc:"false: the project's sessions launched from now on are not offered the server. true: the same as DELETE, the project uses the server as its tier set it."`
	}
}

// inherited is the server as the project's effective list shows it, only when
// the project inherits it: a project's own server, a server shadowed by a
// nearer tier, another organization's server and a personal one are all 404.
func (a *ProjectMCPServerAPI) inherited(ctx context.Context, project, srv pgtype.UUID) (*ProjectMCPServer, error) {
	if _, err := a.store.GetProject(ctx, project); errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchProject()
	} else if err != nil {
		return nil, a.internal(ctx, "read project", err)
	}
	rows, err := a.store.ListEffectiveProjectMCPServers(ctx, project)
	if err != nil {
		return nil, a.internal(ctx, "list project MCP servers", err)
	}
	for _, r := range rows {
		if r.ProjectMcpServer.ID != srv || r.Tier == MCPTierProject {
			continue
		}
		out := mcpServerOut(r.ProjectMcpServer, r.OauthConnected, r.ClientSecretSet)
		eff := r.EffectiveEnabled
		out.EffectiveEnabled = &eff
		if r.OverrideEnabled.Valid {
			ov := r.OverrideEnabled.Bool
			out.OverrideEnabled = &ov
		}
		return &out, nil
	}
	return nil, errNoSuchMCPServer()
}

// PutOverride is PUT /api/v1/projects/{projectID}/mcp-servers/{serverID}/override.
// enabled true clears the override rather than storing a row that changes
// nothing.
func (a *ProjectMCPServerAPI) PutOverride(ctx context.Context, in *ProjectMCPOverrideInput) (*ProjectMCPServerOutput, error) {
	return a.setOverride(ctx, in.ProjectID, in.ServerID, !in.Body.Enabled)
}

// DeleteOverride is DELETE .../override: the project inherits the server again.
func (a *ProjectMCPServerAPI) DeleteOverride(ctx context.Context, in *ProjectMCPServerInput) (*ProjectMCPServerOutput, error) {
	return a.setOverride(ctx, in.ProjectID, in.ServerID, false)
}

// The audit actions are the existing disable and enable (the table's CHECK
// lists them), kind mcp_server, the server's name as subject.

// setOverride switches the server off (off) or clears the override (not off).
func (a *ProjectMCPServerAPI) setOverride(ctx context.Context, rawProject, rawServer string, off bool) (*ProjectMCPServerOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, errMCPCaller()
	}
	project, err := parseProjectID(rawProject)
	if err != nil {
		return nil, err
	}
	srv, err := parseServerID(rawServer)
	if err != nil {
		return nil, err
	}
	cur, err := a.inherited(ctx, project, srv)
	if err != nil {
		return nil, err
	}
	err = a.store.inTx(ctx, func(tx projectMCPTx) error {
		action := "disable"
		if off {
			if err := tx.UpsertProjectMCPOverride(ctx, sqlc.UpsertProjectMCPOverrideParams{ProjectID: project, ServerID: srv, Enabled: false, CreatedBy: s.UserID}); err != nil {
				return a.internal(ctx, "store the MCP server override", err)
			}
		} else {
			n, err := tx.DeleteProjectMCPOverride(ctx, sqlc.DeleteProjectMCPOverrideParams{ProjectID: project, ServerID: srv})
			if err != nil {
				return a.internal(ctx, "clear the MCP server override", err)
			}
			if n == 0 {
				return nil // nothing was set, so nothing changed and nothing is audited
			}
			action = "enable"
		}
		return a.audit(ctx, tx, project, s.UserID, action, cur.Name)
	})
	if err != nil {
		return nil, err
	}
	out := &ProjectMCPServerOutput{}
	fresh, err := a.inherited(ctx, project, srv)
	if err != nil {
		return nil, err
	}
	out.Body.Server = *fresh
	return out, nil
}
