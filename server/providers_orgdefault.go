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

// The organization default (IMM-2730, plan item 2a of
// docs/personal-organization.md): the provider and model a create falls back
// to when neither it nor its project names one, before the install's. It is
// one pair, set together or cleared together, and its provider is one of the
// organization or of the install, never of another organization.

// OrganizationDefault is an organization's default provider and model.
type OrganizationDefault struct {
	ProviderID *string `json:"provider_id" format:"uuid" doc:"The default provider's id; null when there is no default or its provider has been deleted (then model is still set, and a create that reaches this tier is refused as such)."`
	Model      *string `json:"model" doc:"The default model; null when there is no default."`
	// InstallDefault is the install-wide default this organization inherits
	// when it has none of its own (IMM-2789). Read-only: the Admin sets it.
	InstallDefault InstallDefault `json:"install_default" doc:"The install-wide default provider and model, which applies when this organization has no default of its own. Read-only here; both null when the install has none."`
}

// OrganizationDefaultOutput is the response of the organization default routes.
type OrganizationDefaultOutput struct {
	Body OrganizationDefault
}

// OrganizationDefaultRef is the {orgID} of GET .../provider-default.
type OrganizationDefaultRef struct {
	OrgID string `path:"orgID" doc:"The organization's id or its slug."`
}

// SetOrganizationDefaultInput is the request of
// PUT /api/v1/orgs/{orgID}/provider-default.
type SetOrganizationDefaultInput struct {
	OrgID string `path:"orgID" doc:"The organization's id or its slug."`
	Body  struct {
		ProviderID *string `json:"provider_id" format:"uuid" doc:"The id of a provider of this organization or of the install. Send null with a null model to clear the default." required:"false"`
		Model      *string `json:"model" doc:"A model the provider allows. A provider needs a model and a model needs a provider." required:"false"`
	}
}

// organizationDefaultOutput is the organization's pair with the install's
// beside it, so a client can tell an inherited default from an override.
func (p *ProviderAPI) organizationDefaultOutput(ctx context.Context, provider pgtype.UUID, model pgtype.Text) (*OrganizationDefaultOutput, error) {
	out := &OrganizationDefaultOutput{}
	inst, err := sqlc.New(p.pool).GetInstallSettings(ctx)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, p.internal(ctx, "read the install default", err)
	}
	if err == nil {
		out.Body.InstallDefault = installDefaultOutput(inst).Body
	}
	if provider.Valid {
		id := uuidString(provider)
		out.Body.ProviderID = &id
	}
	if model.Valid {
		m := model.String
		out.Body.Model = &m
	}
	return out, nil
}

// OrgGetDefault is GET /api/v1/orgs/{orgID}/provider-default.
func (p *ProviderAPI) OrgGetDefault(ctx context.Context, in *OrganizationDefaultRef) (*OrganizationDefaultOutput, error) {
	org, err := routeOrganization(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	row, err := sqlc.New(p.pool).GetOrganizationSettings(ctx, org)
	if errors.Is(err, pgx.ErrNoRows) {
		return p.organizationDefaultOutput(ctx, pgtype.UUID{}, pgtype.Text{})
	}
	if err != nil {
		return nil, p.internal(ctx, "read the organization default", err)
	}
	return p.organizationDefaultOutput(ctx, row.DefaultProviderID, row.DefaultModel)
}

// OrgSetDefault is PUT /api/v1/orgs/{orgID}/provider-default. The default is
// a pair: a provider of the organization or of the install and a model it
// allows, or neither (which clears it). A provider of another organization
// is 422, the same answer as one that does not exist.
func (p *ProviderAPI) OrgSetDefault(ctx context.Context, in *SetOrganizationDefaultInput) (*OrganizationDefaultOutput, error) {
	org, err := routeOrganization(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	var model string
	if in.Body.Model != nil {
		model = strings.TrimSpace(*in.Body.Model)
	}
	hasProvider := in.Body.ProviderID != nil && strings.TrimSpace(*in.Body.ProviderID) != ""
	if hasProvider != (model != "") {
		return nil, huma.Error422UnprocessableEntity("provider_id and model are set together: send both, or send neither to clear the organization default")
	}
	q := sqlc.New(p.pool)
	arg := sqlc.SetOrganizationDefaultParams{OrganizationID: org}
	if hasProvider {
		id, err := parseUUID(strings.TrimSpace(*in.Body.ProviderID))
		if err != nil {
			return nil, huma.Error422UnprocessableEntity("provider_id is not a uuid")
		}
		row, err := q.GetProviderForProject(ctx, sqlc.GetProviderForProjectParams{ID: id, OrganizationID: org})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, errOrganizationDefaultProvider()
		}
		if err != nil {
			return nil, p.internal(ctx, "read provider", err)
		}
		if !db.ProviderModelAllowed(row, model) {
			return nil, huma.Error422UnprocessableEntity("the provider does not allow model " + model)
		}
		arg.DefaultProviderID, arg.DefaultModel = id, pgtype.Text{String: model, Valid: true}
	}
	saved, err := q.SetOrganizationDefault(ctx, arg)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23503" {
			// The provider was deleted between the read and the write.
			return nil, errOrganizationDefaultProvider()
		}
		return nil, p.internal(ctx, "set the organization default", err)
	}
	return p.organizationDefaultOutput(ctx, saved.DefaultProviderID, saved.DefaultModel)
}

func errOrganizationDefaultProvider() error {
	return huma.Error422UnprocessableEntity("provider_id names no provider of this organization or of the install")
}

// InheritedProvider is an install provider as an organization sees it
// (IMM-2731): enough to show it and pick it as the organization's default,
// and nothing that is the Admin's. No kind, base URL or credential.
type InheritedProvider struct {
	ID               string   `json:"id" format:"uuid" doc:"Provider id."`
	Name             string   `json:"name" doc:"Provider name."`
	AllowedModels    []string `json:"allowed_models" nullable:"false" doc:"The model ids the provider may serve; empty means every model it offers."`
	ConcurrencyLimit *int32   `json:"concurrency_limit" doc:"The most requests in flight to the provider at once, across the install; null means unlimited."`
	RunCapSeconds    *int32   `json:"run_cap_seconds" doc:"The longest one conversation turn may run on it, in seconds; null means no cap."`
}

// ListInheritedProvidersOutput is the response of GET .../inherited-providers.
type ListInheritedProvidersOutput struct {
	Body struct {
		Providers []InheritedProvider `json:"providers" nullable:"false" doc:"The install's providers, sorted by name. Empty when the Admin has registered none."`
	}
}

// OrgInherited is GET /api/v1/orgs/{orgID}/inherited-providers: the install
// providers every organization inherits, which GET .../providers does not
// list because it is the organization's own. It names the organization only
// to be gated by Providers: Read in it; the install row is not routed by id.
func (p *ProviderAPI) OrgInherited(ctx context.Context, in *OrganizationProvidersRef) (*ListInheritedProvidersOutput, error) {
	if _, err := routeOrganization(ctx, in.OrgID); err != nil {
		return nil, err
	}
	out := &ListInheritedProvidersOutput{}
	out.Body.Providers = []InheritedProvider{}
	install, ok, err := p.installOrganization(ctx)
	if err != nil || !ok {
		return out, err
	}
	rows, err := sqlc.New(p.pool).ListProviders(ctx, install)
	if err != nil {
		return nil, p.internal(ctx, "list inherited providers", err)
	}
	for _, r := range rows {
		out.Body.Providers = append(out.Body.Providers, InheritedProvider{
			ID: uuidString(r.ID), Name: r.Name, AllowedModels: decodeAllowedModels(r.AllowedModels),
			ConcurrencyLimit: r.ConcurrencyLimit, RunCapSeconds: r.RunCapSeconds,
		})
	}
	return out, nil
}
