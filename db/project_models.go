package db

import (
	"encoding/json"

	"github.com/jackc/pgx/v5/pgtype"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// ProjectAccess is which providers, and which of their models, a project
// may use. The zero value allows nothing: AllProviders is false and no
// provider is listed.
type ProjectAccess struct {
	// AllProviders is the API's allowed_providers null: every provider,
	// each with every model it allows itself.
	AllProviders bool
	// Providers are the providers a project with AllProviders false may
	// use. An empty list allows none.
	Providers []ProjectProviderAccess
}

// ProjectProviderAccess is one provider a project lists. The zero value
// (AllModels false, no Models) allows no model of it.
type ProjectProviderAccess struct {
	ProviderID string
	// AllModels is the API's models null: every model the provider allows.
	AllModels bool
	// Models narrows the provider's own list when AllModels is false.
	Models []string
}

// ProjectAccessFromRows builds a project's access from its stored row and
// its project_providers rows. A models value that is not a JSON array of
// strings allows no model of that provider: it fails closed.
func ProjectAccessFromRows(p sqlc.Project, rows []sqlc.ProjectProvider) ProjectAccess {
	access := ProjectAccess{AllProviders: !p.RestrictProviders}
	for _, r := range rows {
		if r.ProjectID != p.ID {
			continue
		}
		entry := ProjectProviderAccess{ProviderID: uuidText(r.ProviderID)}
		if r.Models == nil {
			entry.AllModels = true
		} else if err := json.Unmarshal(r.Models, &entry.Models); err != nil {
			entry.Models = nil
		}
		access.Providers = append(access.Providers, entry)
	}
	return access
}

// ProjectModelAllowed reports whether a project may use model through
// provider. It is the gate for every use of a model inside a project, and
// it composes both levels: the provider's own allowed_models
// (ProviderModelAllowed) AND the project's narrowing. A project can only
// ever narrow what the provider allows, never widen it.
//
// The provider's level follows ProviderModelAllowed: no allowed_models list
// means every model. The project's narrowing: AllProviders allows every
// provider; otherwise the provider must be listed, and then AllModels allows
// every model the provider allows, or else the model must be in the listed
// Models. The project level fails closed: an unlisted provider, a listed one
// with no Models and not AllModels, or an empty model allows nothing.
func ProjectModelAllowed(project ProjectAccess, provider sqlc.Provider, model string) bool {
	if !ProviderModelAllowed(provider, model) {
		return false
	}
	if project.AllProviders {
		return true
	}
	id := uuidText(provider.ID)
	if id == "" {
		return false
	}
	for _, p := range project.Providers {
		if p.ProviderID != id {
			continue
		}
		if p.AllModels {
			return true
		}
		// Not ModelAllowed's empty-means-all: at the project level an entry
		// with no models (a zero value, or a stored value that did not
		// decode) allows nothing.
		if len(p.Models) == 0 {
			return false
		}
		return ModelAllowed(p.Models, model)
	}
	return false
}

// uuidText is u in its canonical text form, or "" when it is not valid.
func uuidText(u pgtype.UUID) string {
	v, err := u.Value()
	if err != nil || v == nil {
		return ""
	}
	s, _ := v.(string)
	return s
}
