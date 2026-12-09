package server

import (
	"context"
	"encoding/json"
	"errors"
	"sort"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/integrations"
	"github.com/andrewmyhre/huddle/secretbox"
)

// Shared by the org, project and user levels of an integration's config
// (IMM-3025, ADR 0004 section 3.3 as amended). Every level is the same shape:
// a public JSON object, and the secret properties as one JSON object sealed as
// one secretbox bound to its row id and column under that level's own AAD
// domain string (integrationAAD for org, projectIntegrationAAD for project,
// userIntegrationAAD for user), so a box copied between rows, columns or
// levels does not open. The global level is stored in install_integrations (server/installintegrations.go); integrations.GlobalConfig holds what is in use.

// levelRequest is what a save of one level carries.
type levelRequest struct {
	Config  map[string]any
	Secrets map[string]string
}

// levelResult is the document a save resolved to.
type levelResult struct {
	Public  map[string]any
	Secrets map[string]string
}

// serverSetIn reports whether name is set by the server only for kind: the
// schema marks it readOnly, or the core reserves it for inbound routing.
func serverSetIn(kind string, sc *integrations.Schema, name string) bool {
	return sc.IsServerSet(name) || reservedServerSet[kind][name]
}

// resolveLevel turns a request into the document to store: it refuses names
// the schema does not declare or declares as the other class, keeps what the
// server set and the stored secrets a request left out, checks the whole
// document against the level's schema and then the kind's own rules. old and
// stored are what the row holds now (nil for none). A refusal is a 422 whose
// text carries no secret.
func resolveLevel(ctx context.Context, integ integrations.Integration, level integrations.Level, sc *integrations.Schema, req levelRequest,
	old map[string]any, stored map[string]string) (levelResult, error) {
	kind := integ.Kind()
	for name := range req.Config {
		switch {
		case serverSetIn(kind, sc, name):
			return levelResult{}, errIntegration("config." + name + " is set by the server, not by a request")
		case !sc.Has(name) || sc.IsSecret(name):
			return levelResult{}, errIntegration("config has no field " + quoteKind(name) + ": secret fields go in secrets")
		}
	}
	for name, v := range req.Secrets {
		if !sc.IsSecret(name) {
			return levelResult{}, errIntegration("secrets has no field " + quoteKind(name))
		}
		if v != "" && !validIntegrationSecret(v) {
			return levelResult{}, errIntegration("secrets." + name + " is too long or has a control character")
		}
	}
	// The public config: the request's, with what the server set kept.
	public := map[string]any{}
	for k, v := range req.Config {
		public[k] = v
	}
	for name, v := range old {
		if serverSetIn(kind, sc, name) {
			public[name] = v
		}
	}
	// The secrets: the request's, else the stored ones.
	secrets := map[string]string{}
	for _, name := range sc.SecretNames() {
		switch {
		case req.Secrets[name] != "":
			secrets[name] = req.Secrets[name]
		case stored[name] != "":
			secrets[name] = stored[name]
		}
	}
	// The schema sees the document a request controls: server-set values are
	// not part of it (they are not required of a request and a schema that
	// forbids extra properties must not trip over a reserved one).
	doc := map[string]any{}
	for k, v := range public {
		if !serverSetIn(kind, sc, k) {
			doc[k] = v
		}
	}
	for k, v := range secrets {
		doc[k] = v
	}
	if err := sc.Validate(doc); err != nil {
		return levelResult{}, errIntegration(redactSecrets(err.Error(), secrets))
	}
	raw, err := json.Marshal(public)
	if err != nil || len(raw) > maxIntegrationConfig {
		return levelResult{}, errIntegration("config is not valid JSON or is too large")
	}
	if err := integ.Validate(ctx, level, integrations.Config{Public: public, Secrets: secrets}); err != nil {
		return levelResult{}, errIntegration(redactSecrets(err.Error(), secrets))
	}
	return levelResult{Public: public, Secrets: secrets}, nil
}

// sealMap seals m as one box under aad; an empty map seals nothing.
func sealMap(box *secretbox.Box, aad []byte, m map[string]string) ([]byte, error) {
	if len(m) == 0 {
		return nil, nil
	}
	if box == nil {
		return nil, errors.New("no credentials key")
	}
	plain, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	return box.Seal(plain, aad)
}

// openMap opens a box sealed by sealMap; an empty ciphertext is no secrets.
func openMap(box *secretbox.Box, aad []byte, ct []byte) (map[string]string, error) {
	m := map[string]string{}
	if len(ct) == 0 {
		return m, nil
	}
	if box == nil {
		return nil, errors.New("no credentials key")
	}
	plain, err := box.Open(ct, aad)
	if err != nil {
		return nil, err
	}
	return m, json.Unmarshal(plain, &m)
}

// publicOf decodes a stored public config.
func publicOf(raw []byte) (map[string]any, error) {
	m := map[string]any{}
	if len(raw) == 0 {
		return m, nil
	}
	return m, json.Unmarshal(raw, &m)
}

// setNames are the names of the stored secrets, sorted: the only thing an
// answer says about them.
func setNames(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k, v := range m {
		if v != "" {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// projectIntegrationAADVersion is the domain of the project level's box.
const (
	projectIntegrationAADVersion = "huddle-go/project-integration/v1:"
	projectIntegrationColSecrets = "secrets"
	// userIntegrationColConfigSecrets is the column of the user level's box.
	userIntegrationColConfigSecrets = "config_secrets"
)

// projectIntegrationAAD binds a project-level box to its row and column.
func projectIntegrationAAD(id pgtype.UUID, column string) []byte {
	b := make([]byte, 0, len(projectIntegrationAADVersion)+16+1+len(column))
	b = append(b, projectIntegrationAADVersion...)
	b = append(b, id.Bytes[:]...)
	b = append(b, ':')
	return append(b, column...)
}
