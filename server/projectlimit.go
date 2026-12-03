package server

import (
	"context"
	"errors"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The per-organization project limit (IMM-2849). The enforcement is in
// ProjectAPI.create (checkProjectLimit); this file is its two routes: any
// reader of an organization sees the count and the limit, and only the
// install Admin changes the limit.

// AdminOrganizationProjectLimitPath is the Admin's route to set one
// organization's project limit. It names the organization by id in
// {organizationID}, not {orgID}: a route with {orgID} must be organization
// scoped (permission.go), and this one is checked globally so that only the
// Admin holds it.
const AdminOrganizationProjectLimitPath = AdminOrganizationsPath + "/{organizationID}/project-limit"

// OrganizationProjectLimitPath reads the count and the limit of one
// organization's projects.
const OrganizationProjectLimitPath = OrganizationPath + "/project-limit"

// ProjectLimit is an organization's project count against its limit.
type ProjectLimit struct {
	ProjectCount int64 `json:"project_count" doc:"How many projects the organization has, all of them whether or not the caller can read them."`
	ProjectLimit int32 `json:"project_limit" doc:"How many projects the organization may hold. A create at or over it is 409 and provisions nothing. An organization already over it, after the Admin lowered it, keeps what it has; nothing is deleted."`
	Custom       bool  `json:"custom" doc:"True when the install Admin set this organization's limit, false when it has the install default (50)."`
}

// OrganizationProjectLimitInput names an organization.
type OrganizationProjectLimitInput struct {
	OrgID string `path:"orgID" doc:"The organization's id or its slug."`
}

// ProjectLimitOutput is a response carrying a ProjectLimit.
type ProjectLimitOutput struct {
	Body ProjectLimit
}

// SetProjectLimitInput is the request of the Admin's PUT.
type SetProjectLimitInput struct {
	OrganizationID string `path:"organizationID" format:"uuid" doc:"The organization's id."`
	Body           struct {
		ProjectLimit *int32 `json:"project_limit" minimum:"0" maximum:"100000" doc:"The new limit, 0 to 100000 (0 refuses every create), or null to go back to the install default (50)."`
	}
}

// GetProjectLimit is GET /api/v1/orgs/{orgID}/project-limit. It needs
// Organizations: Read in the organization, as the organization's own read.
func (p *ProjectAPI) GetProjectLimit(ctx context.Context, in *OrganizationProjectLimitInput) (*ProjectLimitOutput, error) {
	id, err := parseUUID(in.OrgID)
	if err != nil {
		return nil, errNoSuchOrganization()
	}
	return p.readProjectLimit(ctx, id)
}

func (p *ProjectAPI) readProjectLimit(ctx context.Context, id pgtype.UUID) (*ProjectLimitOutput, error) {
	row, err := sqlc.New(p.pool).GetOrganizationProjectLimit(ctx, sqlc.GetOrganizationProjectLimitParams{ID: id, DefaultLimit: db.DefaultProjectLimit})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchOrganization()
	}
	if err != nil {
		return nil, p.internal(ctx, "read organization project limit", err)
	}
	return &ProjectLimitOutput{Body: ProjectLimit{ProjectCount: row.ProjectCount, ProjectLimit: row.ProjectLimit, Custom: row.Custom}}, nil
}

// SetProjectLimit is PUT /api/v1/admin/organizations/{organizationID}/project-limit.
// Its route needs OrganizationLimits: Patch, which only the Admin holds (an
// Organization Owner holds Organizations: Patch in its own organization, which
// is not this), and the handler refuses a token as well, so an organization
// cannot raise its own limit by any route. The change takes effect for the
// next create. Lowering the limit below the count deletes nothing.
func (p *ProjectAPI) SetProjectLimit(ctx context.Context, in *SetProjectLimitInput) (*ProjectLimitOutput, error) {
	if _, viaToken := TokenFromContext(ctx); viaToken {
		return nil, huma.Error403Forbidden("a token cannot change an organization's project limit")
	}
	id, err := parseUUID(in.OrganizationID)
	if err != nil {
		return nil, errNoSuchOrganization()
	}
	q := sqlc.New(p.pool)
	// SetOrganizationProjectLimit would insert a settings row for an
	// organization that does not exist and fail on its foreign key, so the
	// organization is read first. The install organization is not one.
	if _, err := q.GetOrganization(ctx, id); errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchOrganization()
	} else if err != nil {
		return nil, p.internal(ctx, "read organization", err)
	}
	arg := sqlc.SetOrganizationProjectLimitParams{OrganizationID: id}
	if in.Body.ProjectLimit != nil {
		arg.ProjectLimit = pgtype.Int4{Int32: *in.Body.ProjectLimit, Valid: true}
	}
	if _, err := q.SetOrganizationProjectLimit(ctx, arg); err != nil {
		return nil, p.internal(ctx, "set organization project limit", err)
	}
	return p.readProjectLimit(ctx, id)
}
