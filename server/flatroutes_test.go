package server

import (
	"context"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
)

// The flat /api/v1/providers routes are gone from the API
// (IMM-2245: the UI moved under /api/v1/orgs/{orgID}). The provider
// tests still drive the handlers through these thin default-organization
// wrappers on their own test routers, so they live here, in test code only,
// and nothing registers them.

const (
	ProvidersPath      = APIPrefix + "/providers"
	ProviderPath       = ProvidersPath + "/{id}"
	ProviderModelsPath = ProviderPath + "/models"
)

// List is GET /api/v1/providers, the organization routes' list for the
// default organization.
func (p *ProviderAPI) List(ctx context.Context, _ *struct{}) (*ListProvidersOutput, error) {
	return p.list(ctx, flatOrganization())
}

// Create is POST /api/v1/providers.
func (p *ProviderAPI) Create(ctx context.Context, in *CreateProviderInput) (*ProviderOutput, error) {
	return p.create(ctx, flatOrganization(), in.Body)
}

// Patch is PATCH /api/v1/providers/{id}. It reads, merges and writes the row in
// one transaction holding the row lock.
func (p *ProviderAPI) Patch(ctx context.Context, in *PatchProviderInput) (*ProviderOutput, error) {
	return p.patch(ctx, flatOrganization(), in.ID, in.Body)
}

// Delete is DELETE /api/v1/providers/{id}. It answers 204, or 404 for an id that
// is not stored. Projects that list the provider lose it and its model
// subset (the foreign key is ON DELETE CASCADE); a project left with no
// provider stays restricted to none and cannot send agent requests.
func (p *ProviderAPI) Delete(ctx context.Context, in *DeleteProviderInput) (*struct{}, error) {
	return p.delete(ctx, flatOrganization(), in.ID)
}

// Models is GET /api/v1/providers/{id}/models. It asks the provider's upstream
// for the models it offers and returns their ids, so the UI can offer the right
// choices for allowed_models. Auth is the provider's own credential: for
// anthropic_api_key as x-api-key with anthropic-version, following the
// paginated list; for the other kinds as a Bearer token. A kind with no stored
// credential sends none. Redirects are never followed. An upstream that cannot
// be reached, does not answer 200, or does not list models is a 502, and no
// 502 quotes the credential or the upstream's body.
func (p *ProviderAPI) Models(ctx context.Context, in *ListProviderModelsInput) (*ListProviderModelsOutput, error) {
	return p.models(ctx, flatOrganization(), in.ID, false)
}

// flatOrganization is the organization the flat provider routes
// (/api/v1/providers) read and write: the default one, until the routes move
// under an organization (IMM-2242).
func flatOrganization() pgtype.UUID { return db.DefaultOrganization() }
