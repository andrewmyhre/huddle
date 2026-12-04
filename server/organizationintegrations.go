package server

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/integrations"
	"github.com/andrewmyhre/huddle/secretbox"
)

// An organization's integrations (IMM-2995, epic IMM-2989, ADR 0004 sections
// 3.3 and 3.4): the routes under /api/v1/orgs/{orgID}/integrations that
// install, change and remove one organization_integrations row per kind. The
// core owns the row, the sealing and the audit; an integrations.Integration
// (looked up by kind in the registry) says which fields it has, which are
// secret, and its own validation.
//
// Reading needs OrganizationIntegrations: Read, replacing one Patch (an
// Organization Admin or Owner holds Create and Delete too; the one PUT route
// installs and changes, so it is guarded by Patch) and removing one Delete.
// No token holds any of them.
//
// Secrets are write-only. All of an integration's secret fields are one JSON
// object sealed as one secretbox into secrets_ciphertext, bound to the row id
// and the column by integrationAAD, and opened only for the integration's own
// use. An answer says only which secret fields are stored (secrets_set). A PUT
// that leaves a secret out keeps the stored one.
//
// A field marked ServerSet (and the GitHub installation id and Slack team id,
// whatever an integration declares) is never taken from a request: the
// binding to a GitHub installation happens only through GitHub's own setup
// callback (ADR 0004 G1), so there is no route where an admin types an id as
// proof of ownership. A save keeps whatever the server stored there.
//
// A GitHub installation or Slack team another organization already holds is
// 409, from the unique indexes of migration 000086. Each save and removal
// writes an organization_audit_events row (kind integration, action set or
// delete, the integration kind as subject), in the same transaction.

const (
	// integrationAADVersion versions the additional data of the sealed box.
	integrationAADVersion = "huddle-go/org-integration/v1:"
	// integrationColSecrets is the column the secrets box is bound to.
	integrationColSecrets = "secrets"
	// integrationSecretsVersion is the sealing scheme of secrets_ciphertext.
	integrationSecretsVersion = 1

	// maxIntegrationSecret bounds one secret value (a PEM private key fits).
	maxIntegrationSecret = 8192
	// maxIntegrationConfig bounds the public config as stored JSON.
	maxIntegrationConfig = 16 << 10
)

// reservedServerSet are the config fields that bind a row to a provider
// account for inbound routing. They are server-set for their kind whatever the
// integration declares.
var reservedServerSet = map[string]map[string]bool{
	integrations.KindGitHub: {"installation_id": true},
	integrations.KindSlack:  {"team_id": true},
}

// integrationAAD binds a sealed value to its integration row and column, so a
// ciphertext copied to another row (another organization's, another kind's) or
// column does not open.
func integrationAAD(id pgtype.UUID, column string) []byte {
	b := make([]byte, 0, len(integrationAADVersion)+16+1+len(column))
	b = append(b, integrationAADVersion...)
	b = append(b, id.Bytes[:]...)
	b = append(b, ':')
	return append(b, column...)
}

type organizationIntegrationStore interface {
	ListOrganizationIntegrations(ctx context.Context, organizationID pgtype.UUID) ([]sqlc.OrganizationIntegration, error)
	GetOrganizationIntegration(ctx context.Context, arg sqlc.GetOrganizationIntegrationParams) (sqlc.OrganizationIntegration, error)
	// inTx runs fn in one transaction, committed only when fn returns nil.
	inTx(ctx context.Context, fn func(organizationIntegrationTx) error) error
}

type organizationIntegrationTx interface {
	LockOrganizationForIntegrations(ctx context.Context, id pgtype.UUID) (pgtype.UUID, error)
	GetOrganizationIntegration(ctx context.Context, arg sqlc.GetOrganizationIntegrationParams) (sqlc.OrganizationIntegration, error)
	UpsertOrganizationIntegration(ctx context.Context, arg sqlc.UpsertOrganizationIntegrationParams) (sqlc.OrganizationIntegration, error)
	DeleteOrganizationIntegration(ctx context.Context, arg sqlc.DeleteOrganizationIntegrationParams) (int64, error)
	InsertOrganizationAuditEvent(ctx context.Context, arg sqlc.InsertOrganizationAuditEventParams) error
}

type pgOrganizationIntegrationStore struct {
	*sqlc.Queries
	pool *pgxpool.Pool
}

func (s pgOrganizationIntegrationStore) inTx(ctx context.Context, fn func(organizationIntegrationTx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return fn(sqlc.New(tx)) })
}

// OrganizationIntegration is one installed integration as read. No secret is
// in it: secrets_set names the secret fields that have a stored value.
type OrganizationIntegration struct {
	ID         string         `json:"id"`
	Kind       string         `json:"kind"`
	Enabled    bool           `json:"enabled"`
	Config     map[string]any `json:"config" doc:"The public fields."`
	SecretsSet []string       `json:"secrets_set" doc:"The names of the secret fields that have a stored value. A secret is never returned."`
	UpdatedBy  string         `json:"updated_by"`
	CreatedAt  time.Time      `json:"created_at"`
	UpdatedAt  time.Time      `json:"updated_at"`
}

// OrganizationIntegrationOutput is the answer of GET and PUT.
type OrganizationIntegrationOutput struct {
	Body OrganizationIntegration
}

// OrganizationIntegrationsOutput is the answer of the list.
type OrganizationIntegrationsOutput struct {
	Body struct {
		Integrations []OrganizationIntegration `json:"integrations"`
	}
}

// OrganizationIntegrationsInput names an organization's integrations.
type OrganizationIntegrationsInput struct {
	OrgID string `path:"orgID" doc:"The organization's id or its slug."`
}

// OrganizationIntegrationInput names one of them.
type OrganizationIntegrationInput struct {
	OrgID string `path:"orgID" doc:"The organization's id or its slug."`
	Kind  string `path:"kind" doc:"The integration kind: github, email, slack or google."`
}

// SetOrganizationIntegrationInput is the request of PUT .../integrations/{kind}.
type SetOrganizationIntegrationInput struct {
	OrgID string `path:"orgID" doc:"The organization's id or its slug."`
	Kind  string `path:"kind" doc:"The integration kind: github, email, slack or google."`
	Body  struct {
		Enabled *bool             `json:"enabled,omitempty" doc:"Default true. A disabled integration is kept and acts for no one."`
		Config  map[string]any    `json:"config,omitempty" doc:"The integration's public fields, by name. Replaces the stored config, except the fields the server sets."`
		Secrets map[string]string `json:"secrets,omitempty" doc:"The integration's secret fields, by name. Write-only. A field left out keeps its stored value."`
	}
}

// OrganizationIntegrationsAPI serves the organization integration routes.
type OrganizationIntegrationsAPI struct {
	store organizationIntegrationStore
	box   *secretbox.Box
	reg   *integrations.Registry
	log   *zap.Logger
}

// NewOrganizationIntegrationsAPI returns the handlers. pool is used only when
// a handler runs, so the OpenAPI command passes nil.
func NewOrganizationIntegrationsAPI(pool *pgxpool.Pool, box *secretbox.Box, reg *integrations.Registry, log *zap.Logger) *OrganizationIntegrationsAPI {
	if log == nil {
		log = zap.NewNop()
	}
	if reg == nil {
		reg = integrations.NewRegistry()
	}
	a := &OrganizationIntegrationsAPI{box: box, reg: reg, log: log.With(zap.String("scope", logging.ScopeAPI))}
	if pool != nil {
		a.store = pgOrganizationIntegrationStore{Queries: sqlc.New(pool), pool: pool}
	}
	return a
}

func (a *OrganizationIntegrationsAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the organization integration store failed; try again")
}

func (a *OrganizationIntegrationsAPI) answer(r sqlc.OrganizationIntegration) (OrganizationIntegration, error) {
	cfg := map[string]any{}
	if len(r.Config) > 0 {
		if err := json.Unmarshal(r.Config, &cfg); err != nil {
			return OrganizationIntegration{}, err
		}
	}
	set := []string{}
	if len(r.SecretsCiphertext) > 0 {
		m, err := a.openSecrets(r)
		if err != nil {
			return OrganizationIntegration{}, err
		}
		for k := range m {
			set = append(set, k)
		}
		sort.Strings(set)
	}
	return OrganizationIntegration{ID: uuidString(r.ID), Kind: r.Kind, Enabled: r.Enabled, Config: cfg, SecretsSet: set,
		UpdatedBy: r.UpdatedBy, CreatedAt: r.CreatedAt.Time, UpdatedAt: r.UpdatedAt.Time}, nil
}

func (a *OrganizationIntegrationsAPI) sealSecrets(id pgtype.UUID, m map[string]string) ([]byte, error) {
	if a.box == nil {
		return nil, errors.New("no credentials key")
	}
	plain, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	return a.box.Seal(plain, integrationAAD(id, integrationColSecrets))
}

func (a *OrganizationIntegrationsAPI) openSecrets(r sqlc.OrganizationIntegration) (map[string]string, error) {
	if a.box == nil {
		return nil, errors.New("no credentials key")
	}
	plain, err := a.box.Open(r.SecretsCiphertext, integrationAAD(r.ID, integrationColSecrets))
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	return m, json.Unmarshal(plain, &m)
}

// integrationFor is the registered integration for kind, or a 404.
func (a *OrganizationIntegrationsAPI) integrationFor(kind string) (integrations.Integration, error) {
	i, err := a.reg.Get(kind)
	if err != nil {
		return nil, huma.Error404NotFound("there is no integration of kind " + quoteKind(kind))
	}
	return i, nil
}

func quoteKind(k string) string {
	if len(k) > 32 || !utf8.ValidString(k) {
		return "that name"
	}
	return `"` + k + `"`
}

func serverSetField(kind string, f integrations.Field) bool {
	return f.ServerSet || reservedServerSet[kind][f.Name]
}

func validIntegrationSecret(s string) bool {
	if s == "" || len(s) > maxIntegrationSecret || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if (r < 0x20 && r != '\n' && r != '\r' && r != '\t') || r == 0x7f {
			return false
		}
	}
	return true
}

// List is GET /api/v1/orgs/{orgID}/integrations.
func (a *OrganizationIntegrationsAPI) List(ctx context.Context, in *OrganizationIntegrationsInput) (*OrganizationIntegrationsOutput, error) {
	org, err := routeOrganization(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	rows, err := a.store.ListOrganizationIntegrations(ctx, org)
	if err != nil {
		return nil, a.internal(ctx, "list the organization integrations", err)
	}
	out := &OrganizationIntegrationsOutput{}
	out.Body.Integrations = make([]OrganizationIntegration, 0, len(rows))
	for _, r := range rows {
		ans, err := a.answer(r)
		if err != nil {
			return nil, a.internal(ctx, "read an organization integration", err)
		}
		out.Body.Integrations = append(out.Body.Integrations, ans)
	}
	return out, nil
}

// Get is GET /api/v1/orgs/{orgID}/integrations/{kind}.
func (a *OrganizationIntegrationsAPI) Get(ctx context.Context, in *OrganizationIntegrationInput) (*OrganizationIntegrationOutput, error) {
	org, err := routeOrganization(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	row, err := a.store.GetOrganizationIntegration(ctx, sqlc.GetOrganizationIntegrationParams{OrganizationID: org, Kind: in.Kind})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, huma.Error404NotFound("this organization has not installed " + quoteKind(in.Kind))
	} else if err != nil {
		return nil, a.internal(ctx, "read the organization integration", err)
	}
	ans, err := a.answer(row)
	if err != nil {
		return nil, a.internal(ctx, "read the organization integration", err)
	}
	return &OrganizationIntegrationOutput{Body: ans}, nil
}

// Set is PUT /api/v1/orgs/{orgID}/integrations/{kind}. It installs or replaces
// the integration, sealing the secrets it was given and keeping the stored
// ones it was not, and writes the audit row in the same transaction.
func (a *OrganizationIntegrationsAPI) Set(ctx context.Context, in *SetOrganizationIntegrationInput) (*OrganizationIntegrationOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error403Forbidden("only a signed-in user can change an organization's integrations")
	}
	org, err := routeOrganization(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	integ, err := a.integrationFor(in.Kind)
	if err != nil {
		return nil, err
	}
	fields := map[string]integrations.Field{}
	for _, f := range integ.Config().Fields {
		fields[f.Name] = f
	}
	b := &in.Body
	for name := range b.Config {
		f, known := fields[name]
		switch {
		case !known && reservedServerSet[in.Kind][name]:
			return nil, errIntegration("config." + name + " is set by the server, not by a request")
		case !known || f.Secret:
			return nil, errIntegration("config has no field " + quoteKind(name) + ": secret fields go in secrets")
		case serverSetField(in.Kind, f):
			return nil, errIntegration("config." + name + " is set by the server, not by a request")
		}
	}
	for name, v := range b.Secrets {
		if f, known := fields[name]; !known || !f.Secret {
			return nil, errIntegration("secrets has no field " + quoteKind(name))
		}
		if !validIntegrationSecret(v) && v != "" {
			return nil, errIntegration("secrets." + name + " is too long or has a control character")
		}
	}
	enabled := b.Enabled == nil || *b.Enabled

	var out *OrganizationIntegrationOutput
	err = a.store.inTx(ctx, func(tx organizationIntegrationTx) error {
		if _, err := tx.LockOrganizationForIntegrations(ctx, org); errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchOrganization()
		} else if err != nil {
			return a.internal(ctx, "lock organization", err)
		}
		prev, err := tx.GetOrganizationIntegration(ctx, sqlc.GetOrganizationIntegrationParams{OrganizationID: org, Kind: in.Kind})
		had := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return a.internal(ctx, "read the organization integration", err)
		}
		id := prev.ID
		if !had {
			if id, err = newUUID(); err != nil {
				return a.internal(ctx, "mint integration id", err)
			}
		}
		// The public config: the request's, with what the server set kept.
		cfg := map[string]any{}
		for k, v := range b.Config {
			cfg[k] = v
		}
		if had {
			var old map[string]any
			if err := json.Unmarshal(prev.Config, &old); err != nil {
				return a.internal(ctx, "read the stored config", err)
			}
			for name, f := range fields {
				if v, ok := old[name]; ok && serverSetField(in.Kind, f) {
					cfg[name] = v
				}
			}
			for name := range reservedServerSet[in.Kind] {
				if v, ok := old[name]; ok {
					cfg[name] = v
				}
			}
		}
		// The secrets: the request's, else the stored ones.
		var stored map[string]string
		if had && len(prev.SecretsCiphertext) > 0 {
			if stored, err = a.openSecrets(prev); err != nil {
				return a.internal(ctx, "open the stored integration secrets", err)
			}
		}
		secrets := map[string]string{}
		for name, f := range fields {
			if !f.Secret {
				if f.Required && !serverSetField(in.Kind, f) {
					if _, ok := cfg[name]; !ok {
						return errIntegration("config." + name + " is required")
					}
				}
				continue
			}
			switch {
			case b.Secrets[name] != "":
				secrets[name] = b.Secrets[name]
			case stored[name] != "":
				secrets[name] = stored[name]
			case f.Required:
				return errIntegration("secrets." + name + " is required: none is stored")
			}
		}
		raw, err := json.Marshal(cfg)
		if err != nil || len(raw) > maxIntegrationConfig {
			return errIntegration("config is not valid JSON or is too large")
		}
		if err := integ.Validate(ctx, integrations.Config{Public: cfg, Secrets: secrets}); err != nil {
			return errIntegration(redactSecrets(err.Error(), secrets))
		}
		arg := sqlc.UpsertOrganizationIntegrationParams{ID: id, OrganizationID: org, Kind: in.Kind, Enabled: enabled, Config: raw,
			SecretsVersion: integrationSecretsVersion, UpdatedBy: s.UserID}
		if len(secrets) > 0 {
			if arg.SecretsCiphertext, err = a.sealSecrets(id, secrets); err != nil {
				return a.internal(ctx, "seal the integration secrets", err)
			}
		}
		row, err := tx.UpsertOrganizationIntegration(ctx, arg)
		if isUniqueViolation(err) {
			return huma.Error409Conflict("that account is already connected to another organization")
		} else if err != nil {
			return a.internal(ctx, "store the organization integration", err)
		}
		if err := a.audit(ctx, tx, org, s.UserID, "set", in.Kind); err != nil {
			return err
		}
		ans, err := a.answer(row)
		if err != nil {
			return a.internal(ctx, "read the organization integration", err)
		}
		out = &OrganizationIntegrationOutput{Body: ans}
		return nil
	})
	if err != nil {
		return nil, err
	}
	a.log.Info("organization integration changed", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("organization", uuidString(org)), zap.String("kind", in.Kind), zap.Bool("enabled", enabled), zap.String("by", s.UserID))
	return out, nil
}

// Delete is DELETE /api/v1/orgs/{orgID}/integrations/{kind}.
func (a *OrganizationIntegrationsAPI) Delete(ctx context.Context, in *OrganizationIntegrationInput) (*struct{}, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error403Forbidden("only a signed-in user can remove an organization's integration")
	}
	org, err := routeOrganization(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	err = a.store.inTx(ctx, func(tx organizationIntegrationTx) error {
		n, err := tx.DeleteOrganizationIntegration(ctx, sqlc.DeleteOrganizationIntegrationParams{OrganizationID: org, Kind: in.Kind})
		if err != nil {
			return a.internal(ctx, "delete the organization integration", err)
		}
		if n == 0 {
			return huma.Error404NotFound("this organization has not installed " + quoteKind(in.Kind))
		}
		return a.audit(ctx, tx, org, s.UserID, "delete", in.Kind)
	})
	if err != nil {
		return nil, err
	}
	a.log.Info("organization integration removed", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("organization", uuidString(org)), zap.String("kind", in.Kind), zap.String("by", s.UserID))
	return &struct{}{}, nil
}

func (a *OrganizationIntegrationsAPI) audit(ctx context.Context, tx organizationIntegrationTx, org pgtype.UUID, actor, action, kind string) error {
	auditID, err := newUUID()
	if err != nil {
		return a.internal(ctx, "mint audit id", err)
	}
	if err := tx.InsertOrganizationAuditEvent(ctx, sqlc.InsertOrganizationAuditEventParams{ID: auditID, OrganizationID: org, Actor: actor,
		Kind: "integration", Action: action, Subject: kind}); err != nil {
		return a.internal(ctx, "write organization audit event", err)
	}
	return nil
}

func errIntegration(msg string) error { return huma.Error422UnprocessableEntity(msg) }

// redactSecrets removes every secret value from text an integration's
// Validate returned, so an error never carries one.
func redactSecrets(text string, secrets map[string]string) string {
	for _, v := range secrets {
		if v != "" {
			text = strings.ReplaceAll(text, v, "[redacted]")
		}
	}
	return text
}

// IntegrationField is one field of an integration kind's schema, as the
// settings screen draws it.
type IntegrationField struct {
	Name      string `json:"name"`
	Label     string `json:"label"`
	Secret    bool   `json:"secret" doc:"Write-only: the server stores it sealed and never returns it."`
	Required  bool   `json:"required"`
	ServerSet bool   `json:"server_set" doc:"Set by the server (a provider account bound through the provider's own callback), never by a request. Shown read-only."`
}

// IntegrationKind is one kind this build can install.
type IntegrationKind struct {
	Kind        string             `json:"kind"`
	Name        string             `json:"name"`
	Description string             `json:"description"`
	Icon        string             `json:"icon,omitempty"`
	DocsURL     string             `json:"docs_url,omitempty"`
	AuthModel   string             `json:"auth_model" doc:"keys, app_install, org_oauth or user_oauth."`
	Fields      []IntegrationField `json:"fields"`
	Linkable    bool               `json:"linkable" doc:"Whether a project can link resources of this kind (a repository, a channel)."`
}

// IntegrationKindsOutput is the answer of GET .../integrations/kinds.
type IntegrationKindsOutput struct {
	Body struct {
		Kinds []IntegrationKind `json:"kinds" doc:"The registered kinds, sorted by kind. Empty while no integration is compiled in."`
	}
}

// Kinds is GET /api/v1/orgs/{orgID}/integrations/kinds: the kinds this build
// can install and each one's field schema, so a settings screen knows which
// inputs to draw and which are secret or server-set.
func (a *OrganizationIntegrationsAPI) Kinds(ctx context.Context, in *OrganizationIntegrationsInput) (*IntegrationKindsOutput, error) {
	if _, err := routeOrganization(ctx, in.OrgID); err != nil {
		return nil, err
	}
	out := &IntegrationKindsOutput{}
	out.Body.Kinds = []IntegrationKind{}
	for _, kind := range a.reg.Kinds() {
		i, err := a.reg.Get(kind)
		if err != nil {
			return nil, a.internal(ctx, "read an integration kind", err)
		}
		d := i.Display()
		k := IntegrationKind{Kind: kind, Name: d.Name, Description: d.Description, Icon: d.Icon, DocsURL: d.DocsURL,
			AuthModel: string(i.AuthModel()), Fields: []IntegrationField{}}
		if k.Name == "" {
			k.Name = kind
		}
		for _, f := range i.Config().Fields {
			k.Fields = append(k.Fields, IntegrationField{Name: f.Name, Label: f.Label, Secret: f.Secret, Required: f.Required,
				ServerSet: serverSetField(kind, f)})
		}
		_, k.Linkable = i.(integrations.Linker)
		out.Body.Kinds = append(out.Body.Kinds, k)
	}
	return out, nil
}
