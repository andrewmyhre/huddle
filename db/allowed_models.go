package db

import (
	"encoding/json"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// ModelAllowed reports whether model may be used through a provider whose
// allowed_models list is allowed. It is THE gate: every part of Huddle that
// sends a request to a provider, or offers a provider's models as a choice,
// must call it (or ProviderModelAllowed) rather than test the list itself,
// so the rule lives in one place.
//
// A nil or empty list allows every model: a provider whose models nobody
// has chosen serves all of them. A non-empty list allows only its ids, and
// the match is exact and case-sensitive, as model ids are. An empty model id
// is never allowed.
func ModelAllowed(allowed []string, model string) bool {
	if model == "" {
		return false
	}
	if len(allowed) == 0 {
		return true
	}
	for _, m := range allowed {
		if m == model {
			return true
		}
	}
	return false
}

// ProviderModelAllowed is ModelAllowed over a stored provider row, whose
// allowed_models column is a JSON array of ids or NULL. NULL (and an empty
// array) allows every model. A value that is not a JSON array of strings
// allows nothing: a corrupt list fails closed rather than opening up.
func ProviderModelAllowed(p sqlc.Provider, model string) bool {
	var allowed []string
	if p.AllowedModels != nil {
		if err := json.Unmarshal(p.AllowedModels, &allowed); err != nil {
			return false
		}
	}
	return ModelAllowed(allowed, model)
}
