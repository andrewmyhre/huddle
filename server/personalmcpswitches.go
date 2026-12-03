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

// The allow_personal_mcp switches (IMM-2749, plan item 4g3 of
// docs/personal-organization.md, epic IMM-2724).
//
// A personal MCP server is the owner's own account, so a project that reads
// files and a server that can post as the owner can carry project data out
// (an agent reads a file and sends it through the owner's Gmail). The
// organization and the project each have a switch, and a launch attaches
// personal servers only when BOTH allow: the narrower wins. The server
// enforces it where the launch is made (personalMCPAllowed), so a client that
// ignores the toggles gains nothing.
//
// The default is the organization's kind: off in a team organization and its
// projects, on in a personal one and its projects (the personal default rests
// on the solo-owner rule of IMM-2747 and the owner-only approval of IMM-2748).
// A stored row is an explicit choice, and no row is the default, so a personal
// organization needs no backfill. A server's allow_write does not change it.
//
// The switch is read at each launch and again whenever an MCP server changes
// or a switch is set (IMM-2774): setting one recomputes every affected running
// session's servers, so turning a switch off takes the owner's personal servers
// out of running sessions at once.

// The routes of the switches.
const (
	OrganizationPersonalMCPPath = OrganizationPath + "/personal-mcp"
	ProjectPersonalMCPPath      = ProjectPath + "/personal-mcp"
)

// personalMCPSwitchOn is one switch: the stored choice, else the default of
// the organization's kind.
func personalMCPSwitchOn(explicit pgtype.Bool, isPersonal bool) bool {
	if explicit.Valid {
		return explicit.Bool
	}
	return isPersonal
}

// personalMCPAllowed is whether the organization and the project of a launch
// both allow personal servers. A read that fails allows none and logs: a switch
// that cannot be read is not a yes.
func (a *SessionAPI) personalMCPAllowed(ctx context.Context, project pgtype.UUID) bool {
	row, err := a.q.GetProjectPersonalMCPSwitches(ctx, project)
	if err != nil {
		a.log.Warn("session: read the allow_personal_mcp switches failed", zap.String("request_id", RequestIDFromContext(ctx)),
			zap.String("project_id", uuidString(project)), zap.Error(err))
		return false
	}
	return personalMCPSwitchOn(row.OrganizationExplicit, row.IsPersonal) && personalMCPSwitchOn(row.ProjectExplicit, row.IsPersonal)
}

// personalMCPSwitchStore is what the routes read and write through.
type personalMCPSwitchStore interface {
	GetOrganizationPersonalMCPSwitch(ctx context.Context, organizationID pgtype.UUID) (sqlc.GetOrganizationPersonalMCPSwitchRow, error)
	GetProjectPersonalMCPSwitches(ctx context.Context, projectID pgtype.UUID) (sqlc.GetProjectPersonalMCPSwitchesRow, error)
	SetOrganizationPersonalMCPSwitch(ctx context.Context, arg sqlc.SetOrganizationPersonalMCPSwitchParams) error
	SetProjectPersonalMCPSwitch(ctx context.Context, arg sqlc.SetProjectPersonalMCPSwitchParams) error
}

// PersonalMCPSwitchAPI serves the switch routes of organizations and projects.
type PersonalMCPSwitchAPI struct {
	store personalMCPSwitchStore
	log   *zap.Logger
	// mcpChanged tells running sessions a switch was set (SessionAPI.MCPChanged):
	// the project's id for a project's switch, the zero UUID for an
	// organization's.
	mcpChanged func(ctx context.Context, project pgtype.UUID)
}

// WithMCPChanged sets the hook run after a switch is set (IMM-2774).
func (a *PersonalMCPSwitchAPI) WithMCPChanged(fn func(ctx context.Context, project pgtype.UUID)) *PersonalMCPSwitchAPI {
	a.mcpChanged = fn
	return a
}

// NewPersonalMCPSwitchAPI returns the handlers. pool is used only when a
// handler runs, so the OpenAPI command passes nil.
func NewPersonalMCPSwitchAPI(pool *pgxpool.Pool, log *zap.Logger) *PersonalMCPSwitchAPI {
	if log == nil {
		log = zap.NewNop()
	}
	a := &PersonalMCPSwitchAPI{log: log.With(zap.String("scope", logging.ScopeAPI))}
	if pool != nil {
		a.store = sqlc.New(pool)
	}
	return a
}

func (a *PersonalMCPSwitchAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the personal MCP switch store failed; try again")
}

// OrganizationPersonalMCPInput names an organization's switch.
type OrganizationPersonalMCPInput struct {
	OrgID string `path:"orgID" doc:"The organization's id or its slug."`
}

// SetOrganizationPersonalMCPInput is the request of PUT /orgs/{orgID}/personal-mcp.
type SetOrganizationPersonalMCPInput struct {
	OrgID string `path:"orgID" doc:"The organization's id or its slug."`
	Body  struct {
		Allow bool `json:"allow_personal_mcp" doc:"true: sessions in the organization's projects may attach their starter's personal MCP servers, where the project allows it too. false: none may."`
	}
}

// OrganizationPersonalMCPOutput is an organization's switch.
type OrganizationPersonalMCPOutput struct {
	Body struct {
		Allow    bool `json:"allow_personal_mcp" doc:"The organization's switch as it stands: the stored choice, else the default."`
		Default  bool `json:"default_allow_personal_mcp" doc:"What the switch is when nobody has chosen: on in a personal organization, off in a team one."`
		Explicit bool `json:"explicit" doc:"true when someone chose the value; false when it is the default."`
	}
}

func organizationSwitchAnswer(r sqlc.GetOrganizationPersonalMCPSwitchRow) *OrganizationPersonalMCPOutput {
	out := &OrganizationPersonalMCPOutput{}
	out.Body.Allow = personalMCPSwitchOn(r.Explicit, r.IsPersonal)
	out.Body.Default = r.IsPersonal
	out.Body.Explicit = r.Explicit.Valid
	return out
}

// GetOrganization is GET /api/v1/orgs/{orgID}/personal-mcp.
func (a *PersonalMCPSwitchAPI) GetOrganization(ctx context.Context, in *OrganizationPersonalMCPInput) (*OrganizationPersonalMCPOutput, error) {
	id, err := parseUUID(in.OrgID)
	if err != nil {
		return nil, errNoSuchOrganization()
	}
	row, err := a.store.GetOrganizationPersonalMCPSwitch(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchOrganization()
	} else if err != nil {
		return nil, a.internal(ctx, "read the organization's personal MCP switch", err)
	}
	return organizationSwitchAnswer(row), nil
}

// switchActor is who is changing a switch: a signed-in person with a session, never a bearer caller (a project token has no session here),
// and an error, not a nil session, when there is none.
func switchActor(ctx context.Context, whose string) (string, error) {
	if s, ok := SessionFromContext(ctx); ok && s != nil {
		return s.UserID, nil
	}
	return "", huma.Error403Forbidden("only a signed-in user can change " + whose + " personal MCP switch")
}

// SetOrganization is PUT /api/v1/orgs/{orgID}/personal-mcp. Only a signed-in
// person sets it, never a project token: the switch decides whether people's
// accounts reach project data.
func (a *PersonalMCPSwitchAPI) SetOrganization(ctx context.Context, in *SetOrganizationPersonalMCPInput) (*OrganizationPersonalMCPOutput, error) {
	actor, err := switchActor(ctx, "an organization's")
	if err != nil {
		return nil, err
	}
	id, err := parseUUID(in.OrgID)
	if err != nil {
		return nil, errNoSuchOrganization()
	}
	row, err := a.store.GetOrganizationPersonalMCPSwitch(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchOrganization()
	} else if err != nil {
		return nil, a.internal(ctx, "read the organization's personal MCP switch", err)
	}
	if err := a.store.SetOrganizationPersonalMCPSwitch(ctx, sqlc.SetOrganizationPersonalMCPSwitchParams{OrganizationID: id, AllowPersonalMcp: in.Body.Allow, UpdatedBy: actor}); err != nil {
		return nil, a.internal(ctx, "store the organization's personal MCP switch", err)
	}
	a.log.Info("organization allow_personal_mcp set", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("organization", uuidString(id)), zap.Bool("allow", in.Body.Allow), zap.String("by", actor))
	row.Explicit = pgtype.Bool{Bool: in.Body.Allow, Valid: true}
	if a.mcpChanged != nil {
		a.mcpChanged(ctx, pgtype.UUID{})
	}
	return organizationSwitchAnswer(row), nil
}

// ProjectPersonalMCPInput names a project's switch.
type ProjectPersonalMCPInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
}

// SetProjectPersonalMCPInput is the request of PUT /projects/{projectID}/personal-mcp.
type SetProjectPersonalMCPInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	Body      struct {
		Allow bool `json:"allow_personal_mcp" doc:"true: sessions in the project may attach their starter's personal MCP servers, where the organization allows it too. false: none may."`
	}
}

// ProjectPersonalMCPOutput is a project's switch and the organization's.
type ProjectPersonalMCPOutput struct {
	Body struct {
		Allow             bool `json:"allow_personal_mcp" doc:"The project's own switch as it stands: the stored choice, else the default."`
		Default           bool `json:"default_allow_personal_mcp" doc:"What the switch is when nobody has chosen: on in a personal organization's projects, off in a team organization's."`
		Explicit          bool `json:"explicit" doc:"true when someone chose the value; false when it is the default."`
		OrganizationAllow bool `json:"organization_allows_personal_mcp" doc:"The organization's switch. The narrower of the two wins."`
		Effective         bool `json:"effective" doc:"true when both allow, which is when a launch attaches personal servers."`
	}
}

func projectSwitchAnswer(r sqlc.GetProjectPersonalMCPSwitchesRow) *ProjectPersonalMCPOutput {
	out := &ProjectPersonalMCPOutput{}
	out.Body.Allow = personalMCPSwitchOn(r.ProjectExplicit, r.IsPersonal)
	out.Body.Default = r.IsPersonal
	out.Body.Explicit = r.ProjectExplicit.Valid
	out.Body.OrganizationAllow = personalMCPSwitchOn(r.OrganizationExplicit, r.IsPersonal)
	out.Body.Effective = out.Body.Allow && out.Body.OrganizationAllow
	return out
}

// GetProject is GET /api/v1/projects/{projectID}/personal-mcp.
func (a *PersonalMCPSwitchAPI) GetProject(ctx context.Context, in *ProjectPersonalMCPInput) (*ProjectPersonalMCPOutput, error) {
	if err := refuseToken(ctx, "read a project's personal MCP switch"); err != nil {
		return nil, err
	}
	id, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	row, err := a.store.GetProjectPersonalMCPSwitches(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchProject()
	} else if err != nil {
		return nil, a.internal(ctx, "read the project's personal MCP switch", err)
	}
	return projectSwitchAnswer(row), nil
}

// SetProject is PUT /api/v1/projects/{projectID}/personal-mcp, signed-in
// people only, like the organization's.
func (a *PersonalMCPSwitchAPI) SetProject(ctx context.Context, in *SetProjectPersonalMCPInput) (*ProjectPersonalMCPOutput, error) {
	actor, err := switchActor(ctx, "a project's")
	if err != nil {
		return nil, err
	}
	id, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	row, err := a.store.GetProjectPersonalMCPSwitches(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchProject()
	} else if err != nil {
		return nil, a.internal(ctx, "read the project's personal MCP switch", err)
	}
	if err := a.store.SetProjectPersonalMCPSwitch(ctx, sqlc.SetProjectPersonalMCPSwitchParams{ProjectID: id, AllowPersonalMcp: in.Body.Allow, UpdatedBy: actor}); err != nil {
		return nil, a.internal(ctx, "store the project's personal MCP switch", err)
	}
	a.log.Info("project allow_personal_mcp set", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("project_id", uuidString(id)), zap.Bool("allow", in.Body.Allow), zap.String("by", actor))
	row.ProjectExplicit = pgtype.Bool{Bool: in.Body.Allow, Valid: true}
	if a.mcpChanged != nil {
		a.mcpChanged(ctx, id)
	}
	return projectSwitchAnswer(row), nil
}
