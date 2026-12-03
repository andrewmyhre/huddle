package server

import (
	"context"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The Admin's routes (IMM-2255, design 2.5). The global Admin operates but
// does not read, so these show counts and metadata only: no project,
// provider, session or file content.

// AdminOrganizationStore is what the Admin's organization list reads
// (sqlc's Queries.ListOrganizationCounts over the pool in production).
type AdminOrganizationStore interface {
	ListOrganizationCounts(ctx context.Context) ([]sqlc.ListOrganizationCountsRow, error)
}

// AdminAPI serves the Admin's routes.
type AdminAPI struct {
	store AdminOrganizationStore
	log   *zap.Logger
}

// NewAdminAPI returns the Admin handlers. store is used only when a handler
// runs, so the OpenAPI command passes nil.
func NewAdminAPI(store AdminOrganizationStore, log *zap.Logger) *AdminAPI {
	if log == nil {
		log = zap.NewNop()
	}
	return &AdminAPI{store: store, log: log}
}

// AdminOrganization is one organization in the Admin's list: metadata and
// counts, and nothing the organization's members wrote.
type AdminOrganization struct {
	ID            string    `json:"id" format:"uuid" doc:"Organization id."`
	Slug          string    `json:"slug" doc:"DNS label, unique across the instance."`
	Name          string    `json:"name" doc:"Display name."`
	CreatedBy     string    `json:"created_by" doc:"The Google account id (sub) of whoever created the organization, or system for the default organization."`
	CreatedAt     time.Time `json:"created_at"`
	ProjectCount  int64     `json:"project_count" doc:"How many projects the organization has."`
	ProviderCount int64     `json:"provider_count" doc:"How many providers the organization has. A count only: never a name, URL or credential."`
	ProjectLimit  int32     `json:"project_limit" doc:"How many projects the organization may hold: the install Admin's override or the default of 50 (IMM-2849)."`
	LimitCustom   bool      `json:"project_limit_custom" doc:"True when the Admin set project_limit, false when it is the install default."`
	MemberCount   int64     `json:"member_count" doc:"How many distinct users hold a role binding in the organization or in one of its projects. Includes the Admin if it is bound there."`
}

// ListAdminOrganizationsOutput is the response of GET /api/v1/admin/organizations.
type ListAdminOrganizationsOutput struct {
	Body struct {
		Organizations []AdminOrganization `json:"organizations" nullable:"false" doc:"Every organization on the instance, sorted by slug, with counts."`
	}
}

// ListOrganizations is GET /api/v1/admin/organizations. Its route needs
// Organizations: Read globally, which only the Admin holds: an Organization
// Admin or Owner holds it in its own organization, never globally.
func (a *AdminAPI) ListOrganizations(ctx context.Context, _ *struct{}) (*ListAdminOrganizationsOutput, error) {
	rows, err := a.store.ListOrganizationCounts(ctx)
	if err != nil {
		a.log.Warn("list organization counts failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
		return nil, huma.Error500InternalServerError("the organization store failed; try again")
	}
	out := &ListAdminOrganizationsOutput{}
	out.Body.Organizations = make([]AdminOrganization, 0, len(rows))
	for _, r := range rows {
		limit := int32(db.DefaultProjectLimit)
		if r.ProjectLimit.Valid {
			limit = r.ProjectLimit.Int32
		}
		out.Body.Organizations = append(out.Body.Organizations, AdminOrganization{
			ID: uuidString(r.ID), Slug: r.Slug, Name: r.Name, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt.Time,
			ProjectLimit: limit, LimitCustom: r.ProjectLimit.Valid,
			ProjectCount: r.ProjectCount, ProviderCount: r.ProviderCount, MemberCount: r.MemberCount,
		})
	}
	return out, nil
}
