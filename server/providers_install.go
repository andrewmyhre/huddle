package server

import (
	"context"
	"errors"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// The install-provider routes (IMM-2727, plan item 1b of
// docs/personal-organization.md): the global Admin's create, read, patch and
// delete of the providers that belong to the whole install. They are thin
// wrappers over ProviderAPI's create, list, patch, delete and models, called
// with the id of the reserved install organization (db.InstallOrganizationID),
// so validation, credential sealing and the write-only credential are the
// ones an organization's provider has.
//
// They live at /api/v1/admin/providers, outside /orgs/{orgID}: the guard
// answers 404 for the install organization on every /orgs/{orgID} route
// (IMM-2726), so these routes are the only way to reach its providers. They
// take the install row from db.GetInstallOrganizationInternal and never from
// a caller's id or slug.

// InstallProviderRef is the {providerID} of an install provider's patch,
// delete or model listing.
type InstallProviderRef struct {
	ProviderID string `path:"providerID" format:"uuid" doc:"Provider id. A provider of an organization is 404 here."`
}

// InstallProviderModelsRef is InstallProviderRef with the switch for
// detecting what the models take.
type InstallProviderModelsRef struct {
	InstallProviderRef
	Detect bool `query:"detect" doc:"true asks the provider what each model takes as input (images, PDFs; IMM-2718) and stores the answers it can give, then returns them; it never loads a llama-swap model that is not running. Left out, the capabilities are what is already stored and nothing but the model list is asked of the upstream."`
}

// InstallCreateProviderInput is the request of POST /api/v1/admin/providers.
type InstallCreateProviderInput struct {
	Body CreateProviderBody
}

// InstallPatchProviderInput is the request of
// PATCH /api/v1/admin/providers/{providerID}. Fields are as for
// PatchProviderBody.
type InstallPatchProviderInput struct {
	InstallProviderRef
	Body PatchProviderBody
}

// installOrganization is the id of the install organization row, or false
// when no install provider has been created yet and the row does not exist.
func (p *ProviderAPI) installOrganization(ctx context.Context) (pgtype.UUID, bool, error) {
	row, err := sqlc.New(p.pool).GetInstallOrganizationInternal(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return pgtype.UUID{}, false, nil
	}
	if err != nil {
		return pgtype.UUID{}, false, p.internal(ctx, "read the install organization", err)
	}
	return row.ID, true, nil
}

// ensureInstallOrganization creates the install organization row if it is
// missing and returns its id. Migration 000037 deliberately does not create
// it, so the first install provider does. It is idempotent on the id; an
// organization that already holds the slug "install" makes the insert fail
// on the slug and the create is a 500 (the guard against that is
// OrganizationAPI.Create refusing the slug).
func (p *ProviderAPI) ensureInstallOrganization(ctx context.Context) (pgtype.UUID, error) {
	q := sqlc.New(p.pool)
	if err := q.EnsureInstallOrganizationInternal(ctx, sqlc.EnsureInstallOrganizationInternalParams{
		ID: mustInstallID(), Slug: db.InstallOrganizationSlug,
	}); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "organizations_slug_key" {
			return pgtype.UUID{}, huma.Error409Conflict("an organization already holds the reserved slug install; rename or delete it before adding install providers")
		}
		return pgtype.UUID{}, p.internal(ctx, "create the install organization", err)
	}
	row, err := q.GetInstallOrganizationInternal(ctx)
	if err != nil {
		return pgtype.UUID{}, p.internal(ctx, "read the install organization", err)
	}
	return row.ID, nil
}

func mustInstallID() pgtype.UUID {
	var id pgtype.UUID
	if err := id.Scan(db.InstallOrganizationID); err != nil {
		panic("server: InstallOrganizationID is not a uuid: " + err.Error())
	}
	return id
}

// InstallList is GET /api/v1/admin/providers: the install's providers, as an
// organization's list shows its own. Empty before the first one is created.
func (p *ProviderAPI) InstallList(ctx context.Context, _ *struct{}) (*ListProvidersOutput, error) {
	org, ok, err := p.installOrganization(ctx)
	if err != nil {
		return nil, err
	}
	if !ok {
		out := &ListProvidersOutput{}
		out.Body.Providers = []Provider{}
		return out, nil
	}
	return p.list(ctx, org)
}

// InstallCreate is POST /api/v1/admin/providers.
func (p *ProviderAPI) InstallCreate(ctx context.Context, in *InstallCreateProviderInput) (*ProviderOutput, error) {
	// A refused first request still leaves the (hidden) row behind; it is
	// harmless and the next create reuses it.
	org, err := p.ensureInstallOrganization(ctx)
	if err != nil {
		return nil, err
	}
	return p.create(ctx, org, in.Body)
}

// InstallPatch is PATCH /api/v1/admin/providers/{providerID}. A provider of
// an organization is 404.
func (p *ProviderAPI) InstallPatch(ctx context.Context, in *InstallPatchProviderInput) (*ProviderOutput, error) {
	org, ok, err := p.installOrganization(ctx)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, huma.Error404NotFound("no such provider")
	}
	return p.patch(ctx, org, in.ProviderID, in.Body)
}

// InstallDelete is DELETE /api/v1/admin/providers/{providerID}. A provider
// of an organization is 404.
func (p *ProviderAPI) InstallDelete(ctx context.Context, in *InstallProviderRef) (*struct{}, error) {
	org, ok, err := p.installOrganization(ctx)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, huma.Error404NotFound("no such provider")
	}
	return p.delete(ctx, org, in.ProviderID)
}

// InstallModels is GET /api/v1/admin/providers/{providerID}/models. A
// provider of an organization is 404.
func (p *ProviderAPI) InstallModels(ctx context.Context, in *InstallProviderModelsRef) (*ListProviderModelsOutput, error) {
	org, ok, err := p.installOrganization(ctx)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, huma.Error404NotFound("no such provider")
	}
	return p.models(ctx, org, in.ProviderID, in.Detect)
}

// providerIDByName is the id of the provider a project of organization org
// names by name (IMM-2179): the organization's own, else the install's
// (IMM-2728), so a name both have means the organization's. pgx.ErrNoRows
// when neither has it.
func providerIDByName(ctx context.Context, q interface {
	GetProviderIDByName(ctx context.Context, arg sqlc.GetProviderIDByNameParams) (pgtype.UUID, error)
}, org pgtype.UUID, name string) (pgtype.UUID, error) {
	id, err := q.GetProviderIDByName(ctx, sqlc.GetProviderIDByNameParams{OrganizationID: org, Name: name})
	if !errors.Is(err, pgx.ErrNoRows) {
		return id, err
	}
	return q.GetProviderIDByName(ctx, sqlc.GetProviderIDByNameParams{OrganizationID: mustInstallID(), Name: name})
}

// InstallDefault is the install-wide default provider and model, the last
// tier a create without provider_id and model falls back to (IMM-2728).
type InstallDefault struct {
	ProviderID *string `json:"provider_id" format:"uuid" doc:"The default install provider's id; null when there is no default or its provider has been deleted (then model is still set, and a create that reaches this tier is refused as such)."`
	Model      *string `json:"model" doc:"The default model; null when there is no default."`
}

// InstallDefaultOutput is the response of the install default routes.
type InstallDefaultOutput struct {
	Body InstallDefault
}

// SetInstallDefaultInput is the request of PUT /api/v1/admin/provider-default.
type SetInstallDefaultInput struct {
	Body struct {
		ProviderID *string `json:"provider_id" format:"uuid" doc:"An install provider's id. Send null with a null model to clear the default." required:"false"`
		Model      *string `json:"model" doc:"A model the provider allows. A provider needs a model and a model needs a provider." required:"false"`
	}
}

func installDefaultOutput(row sqlc.GetInstallSettingsRow) *InstallDefaultOutput {
	out := &InstallDefaultOutput{}
	if row.DefaultProviderID.Valid {
		id := uuidString(row.DefaultProviderID)
		out.Body.ProviderID = &id
	}
	if row.DefaultModel.Valid {
		m := row.DefaultModel.String
		out.Body.Model = &m
	}
	return out
}

// InstallGetDefault is GET /api/v1/admin/provider-default.
func (p *ProviderAPI) InstallGetDefault(ctx context.Context, _ *struct{}) (*InstallDefaultOutput, error) {
	row, err := sqlc.New(p.pool).GetInstallSettings(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return &InstallDefaultOutput{}, nil
	}
	if err != nil {
		return nil, p.internal(ctx, "read the install default", err)
	}
	return installDefaultOutput(row), nil
}

// InstallSetDefault is PUT /api/v1/admin/provider-default. The default is a
// pair: an install provider and a model it allows, or neither (which clears
// it). A provider of an organization is 422, as it is no install provider.
func (p *ProviderAPI) InstallSetDefault(ctx context.Context, in *SetInstallDefaultInput) (*InstallDefaultOutput, error) {
	var model string
	if in.Body.Model != nil {
		model = strings.TrimSpace(*in.Body.Model)
	}
	hasProvider := in.Body.ProviderID != nil && strings.TrimSpace(*in.Body.ProviderID) != ""
	if hasProvider != (model != "") {
		return nil, huma.Error422UnprocessableEntity("provider_id and model are set together: send both, or send neither to clear the install default")
	}
	q := sqlc.New(p.pool)
	arg := sqlc.SetInstallDefaultParams{}
	if hasProvider {
		id, err := parseUUID(strings.TrimSpace(*in.Body.ProviderID))
		if err != nil {
			return nil, huma.Error422UnprocessableEntity("provider_id is not a uuid")
		}
		org, ok, err := p.installOrganization(ctx)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, huma.Error422UnprocessableEntity("no such install provider")
		}
		row, err := q.GetProvider(ctx, sqlc.GetProviderParams{ID: id, OrganizationID: org})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, huma.Error422UnprocessableEntity("no such install provider")
		}
		if err != nil {
			return nil, p.internal(ctx, "read provider", err)
		}
		if !db.ProviderModelAllowed(row, model) {
			return nil, huma.Error422UnprocessableEntity("the provider does not allow model " + model)
		}
		arg = sqlc.SetInstallDefaultParams{DefaultProviderID: id, DefaultModel: pgtype.Text{String: model, Valid: true}}
	}
	saved, err := q.SetInstallDefault(ctx, arg)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23503" {
			// The provider was deleted between the read and the write.
			return nil, huma.Error422UnprocessableEntity("no such install provider")
		}
		return nil, p.internal(ctx, "set the install default", err)
	}
	return installDefaultOutput(sqlc.GetInstallSettingsRow(saved)), nil
}
