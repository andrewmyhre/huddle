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
	"github.com/andrewmyhre/huddle/integrations"
)

// A project's Huddle Mail opt-in (IMM-2755, epic IMM-2752). The built-in
// Huddle Mail server (huddlemail.go) is offered only to a project with a row
// in project_huddle_mail; these routes read and write that row from the
// project's MCP tab. They sit under the project MCP routes and take the
// permissions that manage a project's MCP servers: ProjectMCPServers: Read
// to read (every member), Patch to switch it on or off.
//
// Turning it on needs an enabled email backend on the project's
// organization; turning it off never does, so a project can always opt out.

// Huddle Mail backend states, as the API shows them.
const (
	// HuddleMailBackendReady: the organization has an enabled backend.
	HuddleMailBackendReady = "ready"
	// HuddleMailBackendNone: the organization has no email backend.
	HuddleMailBackendNone = "none"
	// HuddleMailBackendOff: the organization's backend is switched off.
	HuddleMailBackendOff = "off"
)

// projectHuddleMailStore is what the routes read and write through.
type projectHuddleMailStore interface {
	GetProject(ctx context.Context, id pgtype.UUID) (sqlc.Project, error)
	GetOrganization(ctx context.Context, id pgtype.UUID) (sqlc.Organization, error)
	GetOrganizationIntegration(ctx context.Context, arg sqlc.GetOrganizationIntegrationParams) (sqlc.OrganizationIntegration, error)
	IsProjectHuddleMailEnabled(ctx context.Context, projectID pgtype.UUID) (bool, error)
	inTx(ctx context.Context, fn func(projectHuddleMailTx) error) error
}

// projectHuddleMailTx is a write's transaction.
type projectHuddleMailTx interface {
	LockProjectForSecrets(ctx context.Context, id pgtype.UUID) (pgtype.UUID, error)
	EnableProjectHuddleMail(ctx context.Context, arg sqlc.EnableProjectHuddleMailParams) error
	DisableProjectHuddleMail(ctx context.Context, projectID pgtype.UUID) (int64, error)
	GetOrganizationIntegration(ctx context.Context, arg sqlc.GetOrganizationIntegrationParams) (sqlc.OrganizationIntegration, error)
	DeleteProjectPermissionRulesByToolPrefix(ctx context.Context, arg sqlc.DeleteProjectPermissionRulesByToolPrefixParams) (int64, error)
	InsertProjectAuditEvent(ctx context.Context, arg sqlc.InsertProjectAuditEventParams) error
}

type pgProjectHuddleMailStore struct {
	*sqlc.Queries
	pool *pgxpool.Pool
}

func (s pgProjectHuddleMailStore) inTx(ctx context.Context, fn func(projectHuddleMailTx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return fn(sqlc.New(tx)) })
}

// ProjectHuddleMail is a project's Huddle Mail opt-in as the API shows it.
type ProjectHuddleMail struct {
	Enabled          bool   `json:"enabled" doc:"Whether the project has opted in: its sessions launched from now on are offered the Huddle Mail tools. Off until a project manager turns it on."`
	Backend          string `json:"backend" enum:"ready,none,off" doc:"The project's organization's email backend: ready (an enabled one), none (not set up) or off (set up and switched off). Huddle Mail can be turned on only while it is ready."`
	OrganizationID   string `json:"organization_id" format:"uuid" doc:"The organization whose email backend sends the mail."`
	OrganizationSlug string `json:"organization_slug" doc:"That organization's slug, for a link to its Email settings."`
}

// ProjectHuddleMailInput names a project.
type ProjectHuddleMailInput struct {
	ProjectID string `path:"projectID" format:"uuid"`
}

// ProjectHuddleMailOutput is the answer of GET and PUT.
type ProjectHuddleMailOutput struct {
	Body ProjectHuddleMail
}

// SetProjectHuddleMailInput is the request of PUT .../huddle-mail.
type SetProjectHuddleMailInput struct {
	ProjectID string `path:"projectID" format:"uuid"`
	Body      struct {
		Enabled bool `json:"enabled" doc:"true opts the project in, false opts it out. Either is idempotent."`
	}
}

// ProjectHuddleMailAPI serves the project Huddle Mail routes.
type ProjectHuddleMailAPI struct {
	store        projectHuddleMailStore
	log          *zap.Logger
	rulesChanged func(ctx context.Context, project pgtype.UUID)
}

// NewProjectHuddleMailAPI returns the handlers. pool is used only when a
// handler runs, so the OpenAPI command passes nil.
func NewProjectHuddleMailAPI(pool *pgxpool.Pool, log *zap.Logger) *ProjectHuddleMailAPI {
	if log == nil {
		log = zap.NewNop()
	}
	a := &ProjectHuddleMailAPI{log: log.With(zap.String("scope", logging.ScopeAPI))}
	if pool != nil {
		a.store = pgProjectHuddleMailStore{Queries: sqlc.New(pool), pool: pool}
	}
	return a
}

// WithRulesChanged sets the hook run after opting out dropped always-allow
// rules, as on the project MCP server routes, and returns a.
func (a *ProjectHuddleMailAPI) WithRulesChanged(fn func(ctx context.Context, project pgtype.UUID)) *ProjectHuddleMailAPI {
	a.rulesChanged = fn
	return a
}

func (a *ProjectHuddleMailAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the Huddle Mail store failed; try again")
}

func (a *ProjectHuddleMailAPI) project(ctx context.Context, raw string) (sqlc.Project, error) {
	id, err := parseProjectID(raw)
	if err != nil {
		return sqlc.Project{}, err
	}
	p, err := a.store.GetProject(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, errNoSuchProject()
	} else if err != nil {
		return p, a.internal(ctx, "read project", err)
	}
	return p, nil
}

// backendState is the organization's email backend as ready, none or off.
func backendState(q interface {
	GetOrganizationIntegration(ctx context.Context, arg sqlc.GetOrganizationIntegrationParams) (sqlc.OrganizationIntegration, error)
}, ctx context.Context, org pgtype.UUID) (string, error) {
	row, err := q.GetOrganizationIntegration(ctx, sqlc.GetOrganizationIntegrationParams{OrganizationID: org, Kind: integrations.KindEmail})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return HuddleMailBackendNone, nil
	case err != nil:
		return "", err
	case !row.Enabled:
		return HuddleMailBackendOff, nil
	}
	return HuddleMailBackendReady, nil
}

// huddleMailBackendRefusal is the 422 of an opt-in the backend cannot serve, or nil.
func huddleMailBackendRefusal(state string) error {
	switch state {
	case HuddleMailBackendNone:
		return huma.Error422UnprocessableEntity("this organization has no email backend: an organization administrator sets one up in the organization's Email settings first")
	case HuddleMailBackendOff:
		return huma.Error422UnprocessableEntity("this organization's email backend is switched off: an organization administrator switches it on in the organization's Email settings first")
	}
	return nil
}

// answer is the project's opt-in with its organization's backend state.
func (a *ProjectHuddleMailAPI) answer(ctx context.Context, p sqlc.Project) (ProjectHuddleMail, error) {
	org, err := a.store.GetOrganization(ctx, p.OrganizationID)
	if err != nil {
		return ProjectHuddleMail{}, a.internal(ctx, "read organization", err)
	}
	out := ProjectHuddleMail{OrganizationID: uuidString(p.OrganizationID), OrganizationSlug: org.Slug}
	if out.Enabled, err = a.store.IsProjectHuddleMailEnabled(ctx, p.ID); err != nil {
		return out, a.internal(ctx, "read the project's Huddle Mail opt-in", err)
	}
	out.Backend, err = backendState(a.store, ctx, p.OrganizationID)
	if err != nil {
		return out, a.internal(ctx, "read the organization email backend", err)
	}
	return out, nil
}

// Get is GET /api/v1/projects/{projectID}/mcp-servers/huddle-mail.
func (a *ProjectHuddleMailAPI) Get(ctx context.Context, in *ProjectHuddleMailInput) (*ProjectHuddleMailOutput, error) {
	p, err := a.project(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	body, err := a.answer(ctx, p)
	if err != nil {
		return nil, err
	}
	return &ProjectHuddleMailOutput{Body: body}, nil
}

// Set is PUT /api/v1/projects/{projectID}/mcp-servers/huddle-mail. Opting in
// is 422 while the organization's email backend is not ready; opting out
// always works, drops the always-allow rules for the server's tools (a rule
// must not outlive the opt-in it was stored under) and writes an audit event.
func (a *ProjectHuddleMailAPI) Set(ctx context.Context, in *SetProjectHuddleMailInput) (*ProjectHuddleMailOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, errMCPCaller()
	}
	p, err := a.project(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	if in.Body.Enabled {
		cur, err := a.answer(ctx, p)
		if err != nil {
			return nil, err
		}
		if err := huddleMailBackendRefusal(cur.Backend); err != nil {
			return nil, err
		}
	}
	var dropped int64
	err = a.store.inTx(ctx, func(tx projectHuddleMailTx) error {
		dropped = 0
		if _, err := tx.LockProjectForSecrets(ctx, p.ID); errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchProject()
		} else if err != nil {
			return a.internal(ctx, "lock project", err)
		}
		action := "set"
		if in.Body.Enabled {
			// Read again under the lock: the backend can change between the
			// check above and this write.
			state, err := backendState(tx, ctx, p.OrganizationID)
			if err != nil {
				return a.internal(ctx, "read the organization email backend", err)
			}
			if err := huddleMailBackendRefusal(state); err != nil {
				return err
			}
			if err := tx.EnableProjectHuddleMail(ctx, sqlc.EnableProjectHuddleMailParams{ProjectID: p.ID, EnabledBy: s.UserID}); err != nil {
				return a.internal(ctx, "opt the project in to Huddle Mail", err)
			}
		} else {
			action = "delete"
			n, err := tx.DisableProjectHuddleMail(ctx, p.ID)
			if err != nil {
				return a.internal(ctx, "opt the project out of Huddle Mail", err)
			}
			if n == 0 {
				// Already off: nothing changed, nothing to audit.
				return nil
			}
			if dropped, err = tx.DeleteProjectPermissionRulesByToolPrefix(ctx, sqlc.DeleteProjectPermissionRulesByToolPrefixParams{
				ProjectID: p.ID, Prefix: mcpToolPrefix + HuddleMailServer + "__"}); err != nil {
				return a.internal(ctx, "drop Huddle Mail's always-allow rules", err)
			}
		}
		id, err := newUUID()
		if err != nil {
			return a.internal(ctx, "mint audit id", err)
		}
		if err := tx.InsertProjectAuditEvent(ctx, sqlc.InsertProjectAuditEventParams{ID: id, ProjectID: p.ID, Actor: s.UserID,
			Kind: "mcp_server", Action: action, Subject: droppedSubject(HuddleMailServer, dropped)}); err != nil {
			return a.internal(ctx, "write project audit event", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if dropped > 0 && a.rulesChanged != nil {
		a.rulesChanged(ctx, p.ID)
	}
	a.log.Info("project Huddle Mail set", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("project", uuidString(p.ID)), zap.Bool("enabled", in.Body.Enabled), zap.String("by", s.UserID))
	body, err := a.answer(ctx, p)
	if err != nil {
		return nil, err
	}
	return &ProjectHuddleMailOutput{Body: body}, nil
}
