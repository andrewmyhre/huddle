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
// (looked up by kind in the registry) gives the JSON Schema of its org level,
// which properties are secret (writeOnly) or server-set (readOnly), and its
// own validation. A kind lists the levels it needs (global, org, project,
// user, IMM-3025); this file is the org level, integrationlevel.go holds what
// the levels share, and the project and user levels are in
// projectintegrationconfig.go and userintegrations.go.
//
// Kinds can depend on each other (integrations.Integration.Requires): a kind
// is not installed or enabled while one it requires is not installed and
// enabled in the same organization, and a kind is not disabled or removed
// while an enabled kind requires it. Both checks run inside the organization
// lock below, so two saves cannot cross.
//
// Reading needs OrganizationIntegrations: Read, replacing one Patch (an
// Organization Admin or Owner holds Create and Delete too; the one PUT route
// installs and changes, so it is guarded by Patch) and removing one Delete.
// No token holds any of them.
//
// Secrets are write-only. All of an integration's secret properties are one JSON
// object sealed as one secretbox into secrets_ciphertext, bound to the row id
// and the column by integrationAAD, and opened only for the integration's own
// use. An answer says only which secret properties are stored (secrets_set). A PUT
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
	ListProjectConfigsOfIntegration(ctx context.Context, integrationID pgtype.UUID) ([]sqlc.ListProjectConfigsOfIntegrationRow, error)
}

type pgOrganizationIntegrationStore struct {
	*sqlc.Queries
	pool *pgxpool.Pool
}

func (s pgOrganizationIntegrationStore) inTx(ctx context.Context, fn func(organizationIntegrationTx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return fn(sqlc.New(tx)) })
}

// OrganizationIntegration is one installed integration as read. No secret is
// in it: secrets_set names the secret properties that have a stored value.
type OrganizationIntegration struct {
	ID         string         `json:"id"`
	Kind       string         `json:"kind"`
	Enabled    bool           `json:"enabled"`
	Config     map[string]any `json:"config" doc:"The public properties of the org-level schema."`
	SecretsSet []string       `json:"secrets_set" doc:"The names of the secret properties that have a stored value. A secret is never returned."`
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
		Enabled *bool             `json:"enabled,omitempty" doc:"Default true. A disabled integration is kept and acts for no one. Enabling or installing is refused while a kind it requires is not installed and enabled; disabling is refused while an enabled kind requires it."`
		Config  map[string]any    `json:"config,omitempty" doc:"The public properties of the kind's org-level schema, by name. Replaces the stored config, except the properties the server sets (readOnly)."`
		Secrets map[string]string `json:"secrets,omitempty" doc:"The secret (writeOnly) properties of the org-level schema, by name. Write-only. A property left out or empty keeps its stored value."`
	}
}

// OrganizationIntegrationsAPI serves the organization integration routes.
type OrganizationIntegrationsAPI struct {
	store organizationIntegrationStore
	box   *secretbox.Box
	reg   *integrations.Registry
	log   *zap.Logger
	// global is the deploy config loaded at startup; only its status is ever
	// shown. Nil means none.
	global *integrations.GlobalConfig
}

// WithGlobal sets the loaded global config, whose presence and validity the
// kinds route reports (never its values).
func (a *OrganizationIntegrationsAPI) WithGlobal(g *integrations.GlobalConfig) *OrganizationIntegrationsAPI {
	a.global = g
	return a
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
	return sealMap(a.box, integrationAAD(id, integrationColSecrets), m)
}

func (a *OrganizationIntegrationsAPI) openSecrets(r sqlc.OrganizationIntegration) (map[string]string, error) {
	return openMap(a.box, integrationAAD(r.ID, integrationColSecrets), r.SecretsCiphertext)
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
	// A kind whose state lives in its own store (email, IMM-3005) is listed
	// when the organization has configured it.
	for _, kind := range a.reg.Kinds() {
		ans, ok, err := a.externalState(ctx, org, kind)
		if err != nil {
			return nil, a.internal(ctx, "read an organization integration", err)
		}
		if ok {
			out.Body.Integrations = append(out.Body.Integrations, ans)
		}
	}
	sort.SliceStable(out.Body.Integrations, func(i, j int) bool { return out.Body.Integrations[i].Kind < out.Body.Integrations[j].Kind })
	return out, nil
}

// externalState is kind's state when it is an integrations.ExternalOrganizationState
// the organization has configured. ok is false for any other kind, and for one
// the organization has not configured.
func (a *OrganizationIntegrationsAPI) externalState(ctx context.Context, org pgtype.UUID, kind string) (OrganizationIntegration, bool, error) {
	ext, isExt := a.regKind(kind).(integrations.ExternalOrganizationState)
	if !isExt {
		return OrganizationIntegration{}, false, nil
	}
	st, ok, err := ext.OrganizationState(ctx, uuidString(org))
	if err != nil || !ok {
		return OrganizationIntegration{}, false, err
	}
	cfg, set := st.Config, st.SecretsSet
	if cfg == nil {
		cfg = map[string]any{}
	}
	if set == nil {
		set = []string{}
	}
	return OrganizationIntegration{ID: st.ID, Kind: kind, Enabled: st.Enabled, Config: cfg, SecretsSet: set,
		UpdatedBy: st.UpdatedBy, CreatedAt: st.CreatedAt, UpdatedAt: st.UpdatedAt}, true, nil
}

// refuseExternal is the 409 for a write through the generic routes to a kind
// whose state lives elsewhere: the write would store a copy nothing reads.
func (a *OrganizationIntegrationsAPI) refuseExternal(kind string) error {
	if ext, ok := a.regKind(kind).(integrations.ExternalOrganizationState); ok {
		return huma.Error409Conflict(quoteKind(kind) + " is configured at " + ext.ManagedPath() + ", not here")
	}
	return nil
}

// Get is GET /api/v1/orgs/{orgID}/integrations/{kind}.
func (a *OrganizationIntegrationsAPI) Get(ctx context.Context, in *OrganizationIntegrationInput) (*OrganizationIntegrationOutput, error) {
	org, err := routeOrganization(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	if ans, ok, err := a.externalState(ctx, org, in.Kind); err != nil {
		return nil, a.internal(ctx, "read the organization integration", err)
	} else if ok {
		return &OrganizationIntegrationOutput{Body: ans}, nil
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
	if err := a.refuseExternal(in.Kind); err != nil {
		return nil, err
	}
	// A kind that does not list the org level is still installed and enabled
	// per organization (a project-only kind), with no config: its schema is the
	// empty object, so any property is refused.
	sc, ok := a.reg.Schema(in.Kind, integrations.LevelOrg)
	if !ok {
		sc = noConfigSchema
	}
	b := &in.Body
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
		var old map[string]any
		var stored map[string]string
		if had {
			if old, err = publicOf(prev.Config); err != nil {
				return a.internal(ctx, "read the stored config", err)
			}
			if stored, err = a.openSecrets(prev); err != nil {
				return a.internal(ctx, "open the stored integration secrets", err)
			}
		}
		if err := a.checkRequires(ctx, tx, org, in.Kind, integ, had && prev.Enabled, enabled); err != nil {
			return err
		}
		doc, err := resolveLevel(ctx, integ, integrations.LevelOrg, sc, levelRequest{Config: b.Config, Secrets: b.Secrets}, old, stored)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(doc.Public)
		if err != nil {
			return a.internal(ctx, "encode the config", err)
		}
		secrets := doc.Secrets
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
	if err := a.refuseExternal(in.Kind); err != nil {
		return nil, err
	}
	err = a.store.inTx(ctx, func(tx organizationIntegrationTx) error {
		if _, err := tx.LockOrganizationForIntegrations(ctx, org); errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchOrganization()
		} else if err != nil {
			return a.internal(ctx, "lock organization", err)
		}
		if err := a.refuseWhileRequired(ctx, tx, org, in.Kind); err != nil {
			return err
		}
		// Removal cascades the project configs. A kind that keeps state
		// outside the row (volumes kept for their data) may refuse. Disabling
		// is not guarded: it keeps the row and every project config.
		if g, ok := a.regKind(in.Kind).(integrations.OrganizationRemoveGuard); ok {
			if cur, err := tx.GetOrganizationIntegration(ctx, sqlc.GetOrganizationIntegrationParams{OrganizationID: org, Kind: in.Kind}); err == nil {
				rows, err := tx.ListProjectConfigsOfIntegration(ctx, cur.ID)
				if err != nil {
					return a.internal(ctx, "list the project configs", err)
				}
				rm := integrations.OrganizationRemove{OrganizationID: uuidString(org)}
				for _, r := range rows {
					pub, err := publicOf(r.Config)
					if err != nil {
						return a.internal(ctx, "read a stored config", err)
					}
					rm.Projects = append(rm.Projects, integrations.StoredProjectConfig{ProjectID: uuidString(r.ProjectID), Public: pub})
				}
				if err := g.GuardOrganizationRemove(ctx, rm); err != nil {
					var ref integrations.Refusal
					if errors.As(err, &ref) {
						return errIntegration(string(ref))
					}
					return a.internal(ctx, "check the integration can be removed", err)
				}
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return a.internal(ctx, "read the organization integration", err)
			}
		}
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

// noConfigSchema is the schema of a level a kind does not list: an object with
// no properties.
var noConfigSchema = func() *integrations.Schema {
	sc, err := integrations.CompileSchema(json.RawMessage(`{"type":"object","properties":{}}`))
	if err != nil {
		panic(err)
	}
	return sc
}()

// checkRequires refuses installing or enabling a kind whose required kinds are
// not all installed and enabled in the organization. It runs inside the
// organization lock, and only on the transition into enabled (a new row, or a
// disabled one turned on) and the transition out of it.
func (a *OrganizationIntegrationsAPI) checkRequires(ctx context.Context, tx organizationIntegrationTx, org pgtype.UUID, kind string,
	integ integrations.Integration, wasEnabled, enabled bool) error {
	switch {
	case enabled && !wasEnabled:
		for _, req := range integ.Requires() {
			row, err := tx.GetOrganizationIntegration(ctx, sqlc.GetOrganizationIntegrationParams{OrganizationID: org, Kind: req})
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && !row.Enabled) {
				return errIntegration(quoteKind(kind) + " requires " + quoteKind(req) + ", which is not installed and enabled in this organization")
			} else if err != nil {
				return a.internal(ctx, "read the organization integration", err)
			}
		}
	case !enabled && wasEnabled:
		return a.refuseWhileRequired(ctx, tx, org, kind)
	}
	return nil
}

// refuseWhileRequired is a 422 while an enabled integration of the
// organization requires kind: kind cannot be disabled or removed from under it.
func (a *OrganizationIntegrationsAPI) refuseWhileRequired(ctx context.Context, tx organizationIntegrationTx, org pgtype.UUID, kind string) error {
	for _, dep := range a.reg.Dependants(kind) {
		row, err := tx.GetOrganizationIntegration(ctx, sqlc.GetOrganizationIntegrationParams{OrganizationID: org, Kind: dep})
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		} else if err != nil {
			return a.internal(ctx, "read the organization integration", err)
		}
		if row.Enabled {
			return errIntegration(quoteKind(kind) + " is required by " + quoteKind(dep) + ", which is enabled: disable " + quoteKind(dep) + " first")
		}
	}
	return nil
}

// IntegrationLevel is one level a kind is configured at.
type IntegrationLevel struct {
	Level  string         `json:"level" enum:"global,org,project,user" doc:"global is deploy config (never stored or returned); org, project and user are stored per organization, project and person."`
	Schema map[string]any `json:"schema" doc:"A JSON Schema (draft 2020-12) object for the level's config. A property with writeOnly true is a secret: send it in secrets, it is stored sealed and never returned. A property with readOnly true is set by the server only."`
}

// IntegrationGlobalStatus is all the API says about a kind's global config.
type IntegrationGlobalStatus struct {
	Present bool   `json:"present" doc:"Whether any global config or secrets were supplied for the kind (by the deployment or on the install Integrations page)."`
	Valid   bool   `json:"valid" doc:"Whether what was supplied passed the kind's global schema and rules. The values are never returned."`
	Source  string `json:"source,omitempty" enum:"env,stored," doc:"Where the config in use (or refused) came from: env (the deployment, which always wins) or stored (the Admin's Integrations page)."`
	Reason  string `json:"reason,omitempty" doc:"Why a supplied global config was refused: each property and the keyword it failed on, such as /app_id: pattern, or the kind's own message. Never a value."`
}

// IntegrationKind is one kind this build can install.
type IntegrationKind struct {
	Kind             string                   `json:"kind"`
	Name             string                   `json:"name"`
	Description      string                   `json:"description"`
	Icon             string                   `json:"icon,omitempty"`
	DocsURL          string                   `json:"docs_url,omitempty"`
	AuthModel        string                   `json:"auth_model" doc:"keys, app_install, org_oauth or user_oauth."`
	Levels           []IntegrationLevel       `json:"levels" doc:"The levels the kind is configured at, widest first, each with its schema. A level not listed shows nothing."`
	Requires         []string                 `json:"requires" doc:"Kinds that must be installed and enabled in the organization before this one can be installed or enabled."`
	Global           *IntegrationGlobalStatus `json:"global,omitempty" doc:"Present only when the kind lists the global level."`
	ManagedElsewhere bool                     `json:"managed_elsewhere,omitempty" doc:"True when the kind is configured through its own route (email, at /orgs/{orgID}/email) and the generic PUT and DELETE refuse it with 409. It is listed as installed once configured."`
	Linkable         bool                     `json:"linkable" doc:"Whether a project can link resources of this kind (a repository, a channel)."`
}

// IntegrationKindsOutput is the answer of GET .../integrations/kinds.
type IntegrationKindsOutput struct {
	Body struct {
		Kinds []IntegrationKind `json:"kinds" doc:"The registered kinds, sorted by kind. Empty while no integration is compiled in."`
	}
}

// Kinds is GET /api/v1/orgs/{orgID}/integrations/kinds: the kinds this build
// can install, the levels each is configured at with that level's JSON Schema,
// and what each requires, so a settings screen knows which inputs to draw and
// which are secret or server-set.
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
			AuthModel: string(i.AuthModel()), Levels: []IntegrationLevel{}, Requires: append([]string{}, i.Requires()...)}
		if k.Name == "" {
			k.Name = kind
		}
		for _, l := range integrations.AllLevels {
			sc, ok := a.reg.Schema(kind, l)
			if !ok {
				continue
			}
			var doc map[string]any
			if err := json.Unmarshal(sc.Raw(), &doc); err != nil {
				return nil, a.internal(ctx, "read an integration schema", err)
			}
			k.Levels = append(k.Levels, IntegrationLevel{Level: string(l), Schema: doc})
			if l == integrations.LevelGlobal {
				st := a.global.Status(kind)
				k.Global = &IntegrationGlobalStatus{Present: st.Present, Valid: st.Valid, Source: st.Source, Reason: st.Reason}
			}
		}
		_, k.Linkable = i.(integrations.Linker)
		_, k.ManagedElsewhere = i.(integrations.ExternalOrganizationState)
		out.Body.Kinds = append(out.Body.Kinds, k)
	}
	return out, nil
}

// regKind is the registered integration of kind, or nil.
func (a *OrganizationIntegrationsAPI) regKind(kind string) integrations.Integration {
	i, err := a.reg.Get(kind)
	if err != nil {
		return nil
	}
	return i
}
