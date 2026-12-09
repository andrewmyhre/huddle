package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/integrations"
	"github.com/andrewmyhre/huddle/integrations/github"
	"github.com/andrewmyhre/huddle/secretbox"
)

// The install tier of an integration's config (IMM-3040, epic IMM-2989, ADR
// 0004 section 3.3). A kind that lists the global level was configured from
// the environment only (IMM-3025). The global Admin can now set it from the
// UI: the public values and the sealed secrets are stored in install_integrations
// (migration 000100), one row per kind, and handed to integrations.GlobalConfig
// at startup and on every save, so a save takes effect without a restart.
//
// The stored row wins (IMM-3150, ADR 0004 amendment A). The environment only
// seeds the first value: at startup a kind with an environment value and no
// row gets a row (source seed); once a row exists the environment is ignored
// and says so in the log and in env_ignored. DELETE removes the row and, when
// the environment supplied a value at startup, seeds it again at once.
//
// Secrets are write-only, as at every level: they are sealed as one secretbox
// under the install-integration AAD domain, bound to the kind and the column,
// so a box moved to another kind (or another level) does not open. An answer
// says only which secrets are set.
//
// For GitHub the Admin need not type anything: POST .../github/manifest returns
// the form that creates the App on GitHub from this deployment's address (the
// App manifest flow), and the callback exchanges GitHub's one-time code for the
// App's id, keys and secrets and stores them as the install-level config. The
// state binding the callback to the Admin who started it is a database nonce
// (integration_manifest_states), consumed once.
const (
	// AdminIntegrationsPath lists the kinds with an install-level config.
	AdminIntegrationsPath = APIPrefix + "/admin/integrations"
	// AdminIntegrationPath is one kind's.
	AdminIntegrationPath = AdminIntegrationsPath + "/{kind}"
	// GitHubManifestPath starts the manifest flow.
	GitHubManifestPath = AdminIntegrationsPath + "/github/manifest"
	// GitHubManifestCallbackPath is the manifest's redirect_url.
	GitHubManifestCallbackPath = GitHubManifestPath + "/callback"

	installIntegrationAADVersion = "huddle-go/install-integration/v1:"
	installIntegrationColSecrets = "secrets"

	githubManifestStateTTL = 30 * time.Minute
	githubManifestTimeout  = 20 * time.Second
	maxManifestResponse    = 1 << 20

	// installIntegrationsPage is where the browser lands after the callback.
	installIntegrationsPage = "/settings/integrations"
)

// The ?github= codes the Integrations page understands after the manifest
// callback.
const (
	GitHubManifestCreated     = "created"
	GitHubManifestUnavailable = "github_unavailable"
	GitHubManifestInvalid     = "app_invalid"
	// GitHubManifestNotConfirmed: an App was stored since the flow began and the
	// Admin had not confirmed replacing it.
	GitHubManifestNotConfirmed = "replace_not_confirmed"
)

const (
	manifestStateBytes           = 32
	manifestStateMaxLength       = 128
	manifestCodeMaxLength        = 256
	githubManifestAuditDetail    = "created through GitHub's App manifest flow"
	installIntegrationUIDetail   = "set from the Integrations page"
	installIntegrationSeedDetail = "seeded from the deployment's environment"

	// The source column: who wrote the row.
	installSourceSeed = "seed"
	installSourceUI   = "ui"
	// installSourceLegacy marks a row that existed before IMM-3150, when the
	// environment still won over it (migration 000116). Load settles each once.
	installSourceLegacy = "legacy"
	// systemSeedActor is the actor of a seed: nobody signed in.
	systemSeedActor = "system:seed"
)

var manifestCodeRe = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

var githubOrgLoginRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}$`)

// installIntegrationAAD binds a sealed install-tier box to its kind and
// column, under a domain of its own.
func installIntegrationAAD(kind, column string) []byte {
	b := make([]byte, 0, len(installIntegrationAADVersion)+len(kind)+1+len(column))
	b = append(b, installIntegrationAADVersion...)
	b = append(b, kind...)
	b = append(b, ':')
	return append(b, column...)
}

// githubManifestPermissions are the permissions the manifest asks for: exactly
// ADR 0004 section 8.2's set. Never workflows.
var githubManifestPermissions = map[string]string{
	"metadata":       "read",
	"contents":       "write",
	"pull_requests":  "write",
	"checks":         "read",
	"statuses":       "read",
	"issues":         "write",
	"administration": "read",
}

// githubManifestEvents are the webhook events the manifest subscribes to.
var githubManifestEvents = []string{"pull_request", "check_suite", "check_run", "repository"}

// InstallIntegrationsAPI serves the install tier of integration config.
type InstallIntegrationsAPI struct {
	pool   *pgxpool.Pool
	q      *sqlc.Queries
	box    *secretbox.Box
	reg    *integrations.Registry
	global *integrations.GlobalConfig
	log    *zap.Logger
	// mu serialises every write of the install tier together with applying it
	// to the live config, so two saves cannot leave the live config differing
	// from the row the last commit wrote.
	mu sync.Mutex
	// publicURL is the deployment's address (HUDDLE_PUBLIC_URL).
	publicURL string
	hc        *http.Client
	// apiBase is GitHub's REST API, replaced in tests.
	apiBase string
	now     func() time.Time
}

// NewInstallIntegrationsAPI returns the handlers. pool is used only when a
// handler runs, so the OpenAPI command passes nil. Every GitHub call goes
// through the public-address client, never http.DefaultClient.
func NewInstallIntegrationsAPI(pool *pgxpool.Pool, box *secretbox.Box, reg *integrations.Registry, global *integrations.GlobalConfig, publicURL string, log *zap.Logger) *InstallIntegrationsAPI {
	if log == nil {
		log = zap.NewNop()
	}
	if reg == nil {
		reg = integrations.NewRegistry()
	}
	a := &InstallIntegrationsAPI{pool: pool, box: box, reg: reg, global: global, publicURL: strings.TrimRight(strings.TrimSpace(publicURL), "/"),
		hc: newProviderClient(nil), apiBase: github.DefaultAPIBase, now: time.Now, log: log.With(zap.String("scope", logging.ScopeAPI))}
	if pool != nil {
		a.q = sqlc.New(pool)
	}
	return a
}

// WithHTTP sets the client and the API base used to reach GitHub, for a test
// server.
func (a *InstallIntegrationsAPI) WithHTTP(hc *http.Client, apiBase string) *InstallIntegrationsAPI {
	a.hc, a.apiBase = hc, strings.TrimRight(apiBase, "/")
	return a
}

// WithClock sets the clock, for tests.
func (a *InstallIntegrationsAPI) WithClock(now func() time.Time) *InstallIntegrationsAPI {
	a.now = now
	return a
}

func (a *InstallIntegrationsAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the install integration store failed; try again")
}

// Load makes the database the source of every kind's global config, once at
// startup after migrations. A kind with a row uses the row, whatever the
// environment says (a differing environment is logged, never merged). A kind
// without a row and with a valid environment value gets that value stored as
// a seed row. A row that cannot be opened or is refused leaves its kind
// invalid, logged without any value; it never stops the server.
func (a *InstallIntegrationsAPI) Load(ctx context.Context) {
	if a.q == nil || a.global == nil {
		return
	}
	rows, err := a.q.ListInstallIntegrations(ctx)
	if err != nil {
		a.log.Warn("install integration config could not be read", zap.Error(err))
		return
	}
	byKind := map[string]sqlc.InstallIntegration{}
	for _, r := range rows {
		byKind[r.Kind] = r
	}
	kinds := a.reg.Kinds()
	sort.Strings(kinds)
	for _, kind := range kinds {
		if !a.reg.HasLevel(kind, integrations.LevelGlobal) {
			continue
		}
		if r, ok := byKind[kind]; ok {
			if r.Source == installSourceLegacy {
				if r, ok = a.settleLegacy(ctx, r); !ok {
					continue
				}
			}
			a.loadRow(ctx, r)
			continue
		}
		a.seed(ctx, kind, installSourceSeed, systemSeedActor, "seed", installIntegrationSeedDetail)
	}
}

// settleLegacy resolves a row from before the environment became a seed. Until
// then a row for a kind the environment also supplied was ignored, so if the
// environment still supplies a valid value, that value is what was in use and
// replaces the row as a seed; otherwise the row is what was in use and is kept
// as an ordinary stored row. It runs under the kind's advisory lock and
// re-reads the row, so two pods starting together settle it once. It returns
// the row to apply, and false when it could not be read back.
func (a *InstallIntegrationsAPI) settleLegacy(ctx context.Context, r sqlc.InstallIntegration) (sqlc.InstallIntegration, bool) {
	cfg, haveEnv := a.global.EnvSeed(r.Kind)
	var out sqlc.InstallIntegration
	err := pgx.BeginFunc(ctx, a.pool, func(tx pgx.Tx) error {
		q := sqlc.New(tx)
		if _, err := q.LockInstallIntegration(ctx, r.Kind); err != nil {
			return err
		}
		cur, err := q.GetInstallIntegration(ctx, r.Kind)
		if err != nil {
			return err
		}
		out = cur
		if cur.Source != installSourceLegacy {
			return nil
		}
		if !haveEnv {
			if _, err := q.SettleLegacyInstallIntegration(ctx, r.Kind); err != nil {
				return err
			}
			out.Source = installSourceUI
			return nil
		}
		raw, err := json.Marshal(cfg.Public)
		if err != nil {
			return err
		}
		arg := sqlc.UpsertInstallIntegrationParams{Kind: r.Kind, Config: raw, SecretsVersion: integrationSecretsVersion, UpdatedBy: systemSeedActor, Source: installSourceSeed}
		if len(cfg.Secrets) > 0 {
			if arg.SecretsCiphertext, err = sealMap(a.box, installIntegrationAAD(r.Kind, installIntegrationColSecrets), cfg.Secrets); err != nil {
				return err
			}
		}
		if out, err = q.UpsertInstallIntegration(ctx, arg); err != nil {
			return err
		}
		id, err := newUUID()
		if err != nil {
			return err
		}
		return q.InsertInstanceAuditEvent(ctx, sqlc.InsertInstanceAuditEventParams{ID: id, Actor: systemSeedActor, Kind: "integration", Action: "seed", Subject: r.Kind,
			Detail: "replaced a row saved before the environment became a seed with the deployment's value, which was the one in use" + secretNamesNote(cfg.Secrets)})
	})
	if err != nil {
		a.log.Warn("install integration legacy row could not be settled", zap.String("kind", r.Kind), zap.Error(err))
		a.global.MarkUnreadable(r.Kind, "the stored config could not be settled after the upgrade")
		return r, false
	}
	return out, true
}

// loadRow applies one stored row and logs a differing environment.
func (a *InstallIntegrationsAPI) loadRow(ctx context.Context, r sqlc.InstallIntegration) {
	public, err := publicOf(r.Config)
	if err != nil {
		a.log.Warn("install integration config is unreadable", zap.String("kind", r.Kind))
		a.global.MarkUnreadable(r.Kind, "the stored config could not be read")
		return
	}
	secrets, err := openMap(a.box, installIntegrationAAD(r.Kind, installIntegrationColSecrets), r.SecretsCiphertext)
	if err != nil {
		a.log.Warn("install integration secrets did not open (wrong credentials key?)", zap.String("kind", r.Kind))
		a.global.MarkUnreadable(r.Kind, "the stored secrets could not be opened (wrong credentials key?)")
		return
	}
	defer a.global.Stamp(r.Kind, r.UpdatedBy, r.UpdatedAt.Time)
	apply := a.global.SetStored
	if r.Source == installSourceSeed {
		apply = a.global.SetSeeded
	}
	if err := apply(ctx, a.reg, r.Kind, public, secrets); err != nil {
		a.log.Warn("install integration config not applied", zap.String("kind", r.Kind), zap.Error(err))
		return
	}
	if st := a.global.Status(r.Kind); !st.Valid {
		a.log.Warn("install integration config refused", zap.String("kind", r.Kind), zap.String("reason", st.Reason))
	}
	if st := a.global.Status(r.Kind); st.EnvIgnored {
		msg := "integration global config for " + r.Kind + ": the stored value (source " + r.Source + ", updated " +
			r.UpdatedAt.Time.UTC().Format(time.RFC3339) + ") wins; the environment also supplies a value for this kind and it is ignored"
		if d := a.global.EnvDiffers(r.Kind, public, setNames(secrets)); d != "" {
			msg += " (differs: " + d + ")"
		}
		a.log.Info(msg, zap.String("kind", r.Kind))
	}
}

// seed stores the environment's value for kind as its row, only when no row
// exists (INSERT ... ON CONFLICT DO NOTHING, in one transaction with the audit
// row). Nothing is written when the environment supplies nothing or a value
// that did not pass the checks; the kind then stays as LoadGlobal held it.
func (a *InstallIntegrationsAPI) seed(ctx context.Context, kind, source, actor, action, detail string) bool {
	cfg, ok := a.global.EnvSeed(kind)
	if !ok {
		return false
	}
	raw, err := json.Marshal(cfg.Public)
	if err != nil {
		a.log.Warn("install integration seed could not be encoded", zap.String("kind", kind))
		return false
	}
	arg := sqlc.SeedInstallIntegrationParams{Kind: kind, Config: raw, SecretsVersion: integrationSecretsVersion, UpdatedBy: actor}
	if len(cfg.Secrets) > 0 {
		if arg.SecretsCiphertext, err = sealMap(a.box, installIntegrationAAD(kind, installIntegrationColSecrets), cfg.Secrets); err != nil {
			a.log.Warn("install integration seed could not be sealed", zap.String("kind", kind))
			return false
		}
	}
	var wrote bool
	err = pgx.BeginFunc(ctx, a.pool, func(tx pgx.Tx) error {
		q := sqlc.New(tx)
		if _, err := q.LockInstallIntegration(ctx, kind); err != nil {
			return err
		}
		n, err := q.SeedInstallIntegration(ctx, arg)
		if err != nil || n == 0 {
			return err
		}
		wrote = true
		id, err := newUUID()
		if err != nil {
			return err
		}
		return q.InsertInstanceAuditEvent(ctx, sqlc.InsertInstanceAuditEventParams{ID: id, Actor: actor, Kind: "integration", Action: action, Subject: kind, Detail: detail + secretNamesNote(cfg.Secrets)})
	})
	if err != nil {
		a.log.Warn("install integration seed was not stored", zap.String("kind", kind), zap.Error(err))
		return false
	}
	if wrote {
		a.log.Info("integration global config seeded from the environment", zap.String("kind", kind), zap.String("source", source))
		if err := a.global.SetSeeded(ctx, a.reg, kind, cfg.Public, cfg.Secrets); err != nil {
			a.log.Warn("install integration seed not applied", zap.String("kind", kind), zap.Error(err))
		}
		a.global.Stamp(kind, actor, a.now())
	}
	return wrote
}

// --- answers --------------------------------------------------------------

// InstallIntegrationStatus is what the install tier says about a kind.
type InstallIntegrationStatus struct {
	State      string `json:"state" enum:"not_configured,configured,invalid" doc:"not_configured: nothing supplied. configured: a valid config is in use. invalid: what was supplied was refused; see reason."`
	Source     string `json:"source,omitempty" enum:"seed,stored," doc:"Where the config in use (or refused) came from: seed (the deployment's environment, stored on the first start) or stored (set on this page)."`
	Reason     string `json:"reason,omitempty" doc:"Why a supplied config was refused: the properties and keywords it failed on, such as /app_id: pattern. Never a value."`
	EnvIgnored bool   `json:"env_ignored" doc:"True when the deployment also supplies a value for this kind and it is not used, because the stored value wins. Deleting the stored value returns to the deployment's."`
}

// InstallIntegration is one kind's install tier as read. No secret is in it.
type InstallIntegration struct {
	Kind         string                   `json:"kind"`
	Name         string                   `json:"name"`
	Description  string                   `json:"description"`
	DocsURL      string                   `json:"docs_url,omitempty"`
	Schema       map[string]any           `json:"schema" doc:"The JSON Schema of the kind's global level. A property with writeOnly true is a secret: send it in secrets; it is stored sealed and never returned."`
	Status       InstallIntegrationStatus `json:"status"`
	Config       map[string]any           `json:"config" doc:"The stored public values."`
	SecretsSet   []string                 `json:"secrets_set" doc:"The names of the secret properties that have a stored value. A secret is never returned."`
	UpdatedBy    string                   `json:"updated_by,omitempty"`
	UpdatedAt    *time.Time               `json:"updated_at,omitempty"`
	CanCreateApp bool                     `json:"can_create_app" doc:"True for github: POST .../github/manifest starts creating the App on GitHub."`
}

// InstallIntegrationOutput is the answer of GET and PUT one kind.
type InstallIntegrationOutput struct {
	Body InstallIntegration
}

// InstallIntegrationsOutput is the answer of the list.
type InstallIntegrationsOutput struct {
	Body struct {
		Integrations []InstallIntegration `json:"integrations" doc:"The registered kinds that list the global level, sorted by kind."`
	}
}

// InstallIntegrationInput names a kind.
type InstallIntegrationInput struct {
	Kind string `path:"kind" doc:"The integration kind: github, email, slack, google or volumes (those that list the global level)."`
}

// SetInstallIntegrationInput is the request of PUT .../integrations/{kind}.
type SetInstallIntegrationInput struct {
	Kind string `path:"kind" doc:"The integration kind (one that lists the global level)."`
	Body struct {
		Config  map[string]any    `json:"config,omitempty" doc:"The public properties of the kind's global schema, by name. Replaces the stored config."`
		Secrets map[string]string `json:"secrets,omitempty" doc:"The secret (writeOnly) properties of the global schema, by name. Write-only. A property left out or empty keeps its stored value."`
	}
}

// globalKind is the registered integration of kind when it lists the global
// level, else a 404.
func (a *InstallIntegrationsAPI) globalKind(kind string) (integrations.Integration, *integrations.Schema, error) {
	i, err := a.reg.Get(kind)
	sc, ok := a.reg.Schema(kind, integrations.LevelGlobal)
	if err != nil || !ok {
		return nil, nil, huma.Error404NotFound("there is no integration of kind " + quoteKind(kind) + " with an install-level config")
	}
	return i, sc, nil
}

func (a *InstallIntegrationsAPI) answer(kind string, row *sqlc.InstallIntegration) (InstallIntegration, error) {
	i, sc, err := a.globalKind(kind)
	if err != nil {
		return InstallIntegration{}, err
	}
	d := i.Display()
	out := InstallIntegration{Kind: kind, Name: d.Name, Description: d.Description, DocsURL: d.DocsURL, Config: map[string]any{}, SecretsSet: []string{},
		CanCreateApp: kind == integrations.KindGitHub}
	if out.Name == "" {
		out.Name = kind
	}
	if err := json.Unmarshal(sc.Raw(), &out.Schema); err != nil {
		return InstallIntegration{}, err
	}
	st := a.global.Status(kind)
	out.Status = InstallIntegrationStatus{State: "not_configured", Source: st.Source, Reason: st.Reason, EnvIgnored: st.EnvIgnored}
	switch {
	case st.Present && !st.Valid:
		out.Status.State = "invalid"
	case st.Present:
		out.Status.State = "configured"
	}
	if row != nil {
		pub, err := publicOf(row.Config)
		if err != nil {
			return InstallIntegration{}, err
		}
		out.Config = pub
		secrets, err := openMap(a.box, installIntegrationAAD(kind, installIntegrationColSecrets), row.SecretsCiphertext)
		if err != nil {
			return InstallIntegration{}, err
		}
		out.SecretsSet = setNames(secrets)
		out.UpdatedBy = row.UpdatedBy
		t := row.UpdatedAt.Time
		out.UpdatedAt = &t
	}
	return out, nil
}

// List is GET /api/v1/admin/integrations.
func (a *InstallIntegrationsAPI) List(ctx context.Context, _ *struct{}) (*InstallIntegrationsOutput, error) {
	rows, err := a.q.ListInstallIntegrations(ctx)
	if err != nil {
		return nil, a.internal(ctx, "list the install integrations", err)
	}
	byKind := map[string]sqlc.InstallIntegration{}
	for _, r := range rows {
		byKind[r.Kind] = r
	}
	out := &InstallIntegrationsOutput{}
	out.Body.Integrations = []InstallIntegration{}
	kinds := a.reg.Kinds()
	sort.Strings(kinds)
	for _, kind := range kinds {
		if !a.reg.HasLevel(kind, integrations.LevelGlobal) {
			continue
		}
		var row *sqlc.InstallIntegration
		if r, ok := byKind[kind]; ok {
			row = &r
		}
		ans, err := a.answer(kind, row)
		if err != nil {
			return nil, a.internal(ctx, "read an install integration", err)
		}
		out.Body.Integrations = append(out.Body.Integrations, ans)
	}
	return out, nil
}

// Get is GET /api/v1/admin/integrations/{kind}.
func (a *InstallIntegrationsAPI) Get(ctx context.Context, in *InstallIntegrationInput) (*InstallIntegrationOutput, error) {
	if _, _, err := a.globalKind(in.Kind); err != nil {
		return nil, err
	}
	var row *sqlc.InstallIntegration
	r, err := a.q.GetInstallIntegration(ctx, in.Kind)
	switch {
	case err == nil:
		row = &r
	case !errors.Is(err, pgx.ErrNoRows):
		return nil, a.internal(ctx, "read the install integration", err)
	}
	ans, err := a.answer(in.Kind, row)
	if err != nil {
		return nil, a.internal(ctx, "read the install integration", err)
	}
	return &InstallIntegrationOutput{Body: ans}, nil
}

// Set is PUT /api/v1/admin/integrations/{kind}: validates, seals, stores and
// audits the config, then makes it the one in use, live.
func (a *InstallIntegrationsAPI) Set(ctx context.Context, in *SetInstallIntegrationInput) (*InstallIntegrationOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error403Forbidden("only a signed-in Admin can change an integration's install-level config")
	}
	if err := a.save(ctx, s.UserID, in.Kind, levelRequest{Config: in.Body.Config, Secrets: in.Body.Secrets}, true, installIntegrationUIDetail); err != nil {
		return nil, err
	}
	return a.Get(ctx, &InstallIntegrationInput{Kind: in.Kind})
}

// save is every write of the install tier: the UI's save (keepStored: a secret
// left out keeps its stored value) and the manifest conversion (a whole new
// document). It refuses while the deployment supplies the kind, resolves the
// document through the level machinery (a 422 names properties and keywords,
// never a value), stores it with its audit row in one transaction and then
// hands it to the live config.
func (a *InstallIntegrationsAPI) save(ctx context.Context, actor, kind string, req levelRequest, keepStored bool, detail string) error {
	ctx = integrations.WithAdmissionCheck(ctx)
	integ, sc, err := a.globalKind(kind)
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	var doc levelResult
	err = pgx.BeginFunc(ctx, a.pool, func(tx pgx.Tx) error {
		q := sqlc.New(tx)
		if _, err := q.LockInstallIntegration(ctx, kind); err != nil {
			return a.internal(ctx, "lock the install integration", err)
		}
		var old, prevPublic map[string]any
		var stored map[string]string
		prev, err := q.GetInstallIntegration(ctx, kind)
		switch {
		case err == nil:
			if prevPublic, err = publicOf(prev.Config); err != nil {
				return a.internal(ctx, "read the stored config", err)
			}
			if keepStored {
				old = prevPublic
				if stored, err = openMap(a.box, installIntegrationAAD(kind, installIntegrationColSecrets), prev.SecretsCiphertext); err != nil {
					return a.internal(ctx, "open the stored install secrets", err)
				}
			}
		case !errors.Is(err, pgx.ErrNoRows):
			return a.internal(ctx, "read the install integration", err)
		}
		if doc, err = resolveLevel(ctx, integ, integrations.LevelGlobal, sc, req, old, stored); err != nil {
			return err
		}
		raw, err := json.Marshal(doc.Public)
		if err != nil {
			return a.internal(ctx, "encode the config", err)
		}
		arg := sqlc.UpsertInstallIntegrationParams{Kind: kind, Config: raw, SecretsVersion: integrationSecretsVersion, UpdatedBy: actor, Source: installSourceUI}
		if len(doc.Secrets) > 0 {
			if arg.SecretsCiphertext, err = sealMap(a.box, installIntegrationAAD(kind, installIntegrationColSecrets), doc.Secrets); err != nil {
				return a.internal(ctx, "seal the install secrets", err)
			}
		}
		if _, err := q.UpsertInstallIntegration(ctx, arg); err != nil {
			return a.internal(ctx, "store the install integration", err)
		}
		return a.audit(ctx, q, actor, "patch", kind, detail+changedKeysNote(prevPublic, doc.Public)+secretNamesNote(doc.Secrets))
	})
	if err != nil {
		return err
	}
	// The row is committed. A failure to apply it (the environment took the
	// kind over meanwhile) is not "nothing was stored": log it and succeed;
	// the status the caller reads next says what is in use.
	if err := a.global.SetStored(ctx, a.reg, kind, doc.Public, doc.Secrets); err != nil {
		a.log.Warn("install integration stored but not applied", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("kind", kind), zap.Error(err))
	}
	a.global.Stamp(kind, actor, a.now())
	a.log.Info("install integration changed", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("kind", kind), zap.String("by", actor))
	return nil
}

// changedKeysNote names the public keys whose value differs between two
// documents (never a value), for the audit detail of a patch.
func changedKeysNote(before, after map[string]any) string {
	seen := map[string]bool{}
	var keys []string
	for _, m := range []map[string]any{before, after} {
		for k := range m {
			if seen[k] {
				continue
			}
			seen[k] = true
			x, inBefore := before[k]
			y, inAfter := after[k]
			xb, _ := json.Marshal(x)
			yb, _ := json.Marshal(y)
			if inBefore != inAfter || string(xb) != string(yb) {
				keys = append(keys, k)
			}
		}
	}
	if len(keys) == 0 {
		return ""
	}
	sort.Strings(keys)
	return "; changed: " + strings.Join(keys, ", ")
}

// secretNamesNote names the secrets the document holds (never a value), for
// the audit detail.
func secretNamesNote(secrets map[string]string) string {
	if names := setNames(secrets); len(names) > 0 {
		return "; secrets set: " + strings.Join(names, ", ")
	}
	return ""
}

func (a *InstallIntegrationsAPI) audit(ctx context.Context, q *sqlc.Queries, actor, action, kind, detail string) error {
	id, err := newUUID()
	if err != nil {
		return a.internal(ctx, "mint audit id", err)
	}
	if err := q.InsertInstanceAuditEvent(ctx, sqlc.InsertInstanceAuditEventParams{ID: id, Actor: actor, Kind: "integration", Action: action, Subject: kind, Detail: detail}); err != nil {
		return a.internal(ctx, "write instance audit event", err)
	}
	return nil
}

// Delete is DELETE /api/v1/admin/integrations/{kind}: removes the stored
// config, so the kind reads as not configured.
func (a *InstallIntegrationsAPI) Delete(ctx context.Context, in *InstallIntegrationInput) (*InstallIntegrationOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error403Forbidden("only a signed-in Admin can remove an integration's install-level config")
	}
	if _, _, err := a.globalKind(in.Kind); err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	// A valid environment value for the kind is stored again at once, as the
	// seed (audit action reset): the explicit way back to the deployment's.
	envSeed, reseed := a.global.EnvSeed(in.Kind)
	err := pgx.BeginFunc(ctx, a.pool, func(tx pgx.Tx) error {
		q := sqlc.New(tx)
		if _, err := q.LockInstallIntegration(ctx, in.Kind); err != nil {
			return a.internal(ctx, "lock the install integration", err)
		}
		n, err := q.DeleteInstallIntegration(ctx, in.Kind)
		if err != nil {
			return a.internal(ctx, "delete the install integration", err)
		}
		if n == 0 {
			return huma.Error404NotFound("nothing is stored for " + quoteKind(in.Kind) + " on this page")
		}
		if !reseed {
			return a.audit(ctx, q, s.UserID, "delete", in.Kind, "removed from the Integrations page")
		}
		raw, err := json.Marshal(envSeed.Public)
		if err != nil {
			return a.internal(ctx, "encode the seed", err)
		}
		arg := sqlc.SeedInstallIntegrationParams{Kind: in.Kind, Config: raw, SecretsVersion: integrationSecretsVersion, UpdatedBy: systemSeedActor}
		if len(envSeed.Secrets) > 0 {
			if arg.SecretsCiphertext, err = sealMap(a.box, installIntegrationAAD(in.Kind, installIntegrationColSecrets), envSeed.Secrets); err != nil {
				return a.internal(ctx, "seal the seed", err)
			}
		}
		if _, err := q.SeedInstallIntegration(ctx, arg); err != nil {
			return a.internal(ctx, "store the seed", err)
		}
		return a.audit(ctx, q, s.UserID, "reset", in.Kind, "removed from the Integrations page; "+installIntegrationSeedDetail+secretNamesNote(envSeed.Secrets))
	})
	if err != nil {
		return nil, err
	}
	if err := a.global.ClearStored(a.reg, in.Kind); err != nil {
		a.log.Warn("install integration removed but not applied", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("kind", in.Kind), zap.Error(err))
	}
	if reseed {
		a.global.Stamp(in.Kind, systemSeedActor, a.now())
	}
	return a.Get(ctx, &InstallIntegrationInput{Kind: in.Kind})
}

// --- the GitHub App manifest flow ----------------------------------------

// GitHubManifestInput is the request of POST .../github/manifest.
type GitHubManifestInput struct {
	Body struct {
		Organization string `json:"organization,omitempty" doc:"A GitHub organization login that should own the App. Omit to create it under the signed-in GitHub user's own account."`
		Replace      bool   `json:"replace,omitempty" doc:"Must be true to create a new App while a valid one is already stored: the old App's installations stop working. Otherwise 409 naming the stored App."`
		Name         string `json:"name,omitempty" maxLength:"34" doc:"The App's name on GitHub (at most 34 characters, unique across GitHub). Default: Huddle and this deployment's host name."`
	}
}

// GitHubManifestOutput is what the browser needs to start creating the App.
type GitHubManifestOutput struct {
	Body struct {
		URL       string            `json:"url" doc:"Where to POST the form: GitHub's new-App page, carrying the one-time state."`
		Method    string            `json:"method" doc:"Always POST."`
		Fields    map[string]string `json:"fields" doc:"The form's fields: manifest is the App manifest as JSON."`
		State     string            `json:"state" doc:"The one-time state, also in url. GitHub hands it back to the callback, which consumes it once, for this Admin only."`
		ExpiresAt time.Time         `json:"expires_at"`
	}
}

// githubManifest is the App manifest GitHub reads (field order is stable).
type githubManifest struct {
	Name                  string            `json:"name"`
	URL                   string            `json:"url"`
	HookAttributes        manifestHook      `json:"hook_attributes"`
	RedirectURL           string            `json:"redirect_url"`
	CallbackURLs          []string          `json:"callback_urls"`
	SetupURL              string            `json:"setup_url"`
	RequestOAuthOnInstall bool              `json:"request_oauth_on_install"`
	SetupOnUpdate         bool              `json:"setup_on_update"`
	Public                bool              `json:"public"`
	DefaultPermissions    map[string]string `json:"default_permissions"`
	DefaultEvents         []string          `json:"default_events"`
}

type manifestHook struct {
	URL    string `json:"url"`
	Active bool   `json:"active"`
}

// buildManifest is the manifest of this deployment: every URL is built from
// its public address.
func (a *InstallIntegrationsAPI) buildManifest(name string) githubManifest {
	base := a.publicURL
	setup := base + GitHubSetupPath
	return githubManifest{
		Name:                  name,
		URL:                   base,
		HookAttributes:        manifestHook{URL: base + APIPrefix + "/integrations/" + integrations.KindGitHub + "/events", Active: true},
		RedirectURL:           base + GitHubManifestCallbackPath,
		CallbackURLs:          []string{setup},
		SetupURL:              setup,
		RequestOAuthOnInstall: true,
		SetupOnUpdate:         true,
		Public:                true,
		DefaultPermissions:    githubManifestPermissions,
		DefaultEvents:         githubManifestEvents,
	}
}

// manifestPublicURLOK: an https URL, or http for localhost only (GitHub posts
// secrets to the webhook and redirect addresses built from it).
func manifestPublicURLOK(raw string) bool {
	u, err := url.Parse(raw)
	if raw == "" || err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	switch u.Scheme {
	case "https":
		return true
	case "http":
		h := u.Hostname()
		return h == "localhost" || h == "127.0.0.1"
	}
	return false
}

// storedApp describes the valid stored GitHub App ("slug, id N"), when one is
// in use from this page.
func (a *InstallIntegrationsAPI) storedApp() (string, bool) {
	st := a.global.Status(integrations.KindGitHub)
	if !st.Valid {
		return "", false
	}
	c, ok := a.global.Config(integrations.KindGitHub)
	if !ok {
		return "", false
	}
	slug, _ := c.Public["app_slug"].(string)
	id, _ := c.Public["app_id"].(string)
	return slug + ", id " + id, true
}

func (a *InstallIntegrationsAPI) defaultAppName() string {
	host := a.publicURL
	if u, err := url.Parse(a.publicURL); err == nil && u.Host != "" {
		host = u.Host
	}
	name := "Huddle " + host
	if len(name) > 34 {
		name = name[:34]
	}
	return strings.TrimRight(name, " .-")
}

// ManifestStart is POST /api/v1/admin/integrations/github/manifest.
func (a *InstallIntegrationsAPI) ManifestStart(ctx context.Context, in *GitHubManifestInput) (*GitHubManifestOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error403Forbidden("only a signed-in Admin can create the GitHub App")
	}
	if _, _, err := a.globalKind(integrations.KindGitHub); err != nil {
		return nil, err
	}
	if !manifestPublicURLOK(a.publicURL) {
		return nil, huma.Error409Conflict("this deployment's public address (HUDDLE_PUBLIC_URL) is not set or is not an https URL (http is allowed only for localhost), so the GitHub App's URLs cannot be built")
	}
	if existing, ok := a.storedApp(); ok && !in.Body.Replace {
		return nil, huma.Error409Conflict("a GitHub App is already stored (" + existing + "); creating another replaces it and every installation of the old App stops working. Send replace: true to confirm")
	}
	b := in.Body
	if b.Organization != "" && !githubOrgLoginRe.MatchString(b.Organization) {
		return nil, huma.Error422UnprocessableEntity("organization is not a GitHub organization login")
	}
	name := strings.TrimSpace(b.Name)
	if name == "" {
		name = a.defaultAppName()
	}
	if len(name) > 34 || strings.ContainsAny(name, "\r\n") {
		return nil, huma.Error422UnprocessableEntity("name is at most 34 characters on one line")
	}
	raw := make([]byte, manifestStateBytes)
	if _, err := rand.Read(raw); err != nil {
		return nil, a.internal(ctx, "mint manifest state", err)
	}
	state := base64.RawURLEncoding.EncodeToString(raw)
	now := a.now()
	exp := now.Add(githubManifestStateTTL)
	if _, err := a.q.DeleteExpiredIntegrationManifestStates(ctx, pgtype.Timestamptz{Time: now.Add(-githubStateKeepAfter), Valid: true}); err != nil {
		a.log.Warn("expire manifest states failed", zap.Error(err))
	}
	if err := a.q.CreateIntegrationManifestState(ctx, sqlc.CreateIntegrationManifestStateParams{StateHash: hashState(state), UserID: s.UserID,
		Kind: integrations.KindGitHub, ExpiresAt: pgtype.Timestamptz{Time: exp, Valid: true}, ReplaceConfirmed: in.Body.Replace}); err != nil {
		return nil, a.internal(ctx, "store manifest state", err)
	}
	manifest, err := json.Marshal(a.buildManifest(name))
	if err != nil {
		return nil, a.internal(ctx, "encode the manifest", err)
	}
	target := "https://github.com/settings/apps/new"
	if b.Organization != "" {
		target = "https://github.com/organizations/" + url.PathEscape(b.Organization) + "/settings/apps/new"
	}
	out := &GitHubManifestOutput{}
	out.Body.URL = target + "?state=" + url.QueryEscape(state)
	out.Body.Method = http.MethodPost
	out.Body.Fields = map[string]string{"manifest": string(manifest)}
	out.Body.State = state
	out.Body.ExpiresAt = exp
	return out, nil
}

// GitHubManifestCallbackInput is what GitHub appends to the manifest's
// redirect_url.
type GitHubManifestCallbackInput struct {
	Code  string `query:"code" maxLength:"256" doc:"GitHub's one-time code, exchanged for the App's credentials."`
	State string `query:"state" maxLength:"128" doc:"The one-time state ManifestStart issued."`
}

// GitHubManifestCallbackOutput redirects the browser to the Integrations page.
type GitHubManifestCallbackOutput struct {
	Status       int    `status:"303"`
	Location     string `header:"Location"`
	CacheControl string `header:"Cache-Control"`
}

func manifestRedirect(code string) *GitHubManifestCallbackOutput {
	return &GitHubManifestCallbackOutput{Status: http.StatusSeeOther, Location: installIntegrationsPage + "?github=" + url.QueryEscape(code), CacheControl: "no-store"}
}

// manifestApp is GitHub's answer to the conversion.
type manifestApp struct {
	ID            json.Number `json:"id"`
	Slug          string      `json:"slug"`
	ClientID      string      `json:"client_id"`
	ClientSecret  string      `json:"client_secret"`
	WebhookSecret string      `json:"webhook_secret"`
	PEM           string      `json:"pem"`
}

// convert is POST /app-manifests/{code}/conversions. The error carries
// nothing GitHub said.
func (a *InstallIntegrationsAPI) convert(ctx context.Context, code string) (manifestApp, error) {
	ctx, cancel := context.WithTimeout(ctx, githubManifestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.apiBase+"/app-manifests/"+url.PathEscape(code)+"/conversions", bytes.NewReader(nil))
	if err != nil {
		return manifestApp{}, errors.New("bad request")
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "huddle-go")
	resp, err := a.hc.Do(req)
	if err != nil {
		return manifestApp{}, errors.New("request failed")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxManifestResponse+1))
	if resp.StatusCode != http.StatusCreated || len(raw) > maxManifestResponse {
		return manifestApp{}, errors.New("GitHub answered " + http.StatusText(resp.StatusCode))
	}
	var app manifestApp
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&app); err != nil {
		return manifestApp{}, errors.New("unreadable answer")
	}
	return app, nil
}

// ManifestCallback is GET /api/v1/admin/integrations/github/manifest/callback,
// the manifest's redirect_url. The state is consumed first, in one statement,
// for the Admin it was issued to; only then is GitHub's code exchanged and the
// App's credentials stored as the install-level config. Every outcome after
// the state is a 303 to the Integrations page.
func (a *InstallIntegrationsAPI) ManifestCallback(ctx context.Context, in *GitHubManifestCallbackInput) (*GitHubManifestCallbackOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error403Forbidden("only a signed-in Admin can finish creating the GitHub App")
	}
	if in.State == "" || len(in.State) > manifestStateMaxLength {
		return nil, huma.Error400BadRequest(errManifestState)
	}
	replaceOK, err := a.q.ConsumeIntegrationManifestState(ctx, sqlc.ConsumeIntegrationManifestStateParams{StateHash: hashState(in.State), UserID: s.UserID,
		Kind: integrations.KindGitHub, Now: pgtype.Timestamptz{Time: a.now(), Valid: true}})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, huma.Error400BadRequest(errManifestState)
	} else if err != nil {
		return nil, a.internal(ctx, "consume manifest state", err)
	}
	if _, stored := a.storedApp(); stored && !replaceOK {
		return manifestRedirect(GitHubManifestNotConfirmed), nil
	}
	if in.Code == "" || len(in.Code) > manifestCodeMaxLength || !manifestCodeRe.MatchString(in.Code) {
		return manifestRedirect(GitHubManifestUnavailable), nil
	}
	app, err := a.convert(ctx, in.Code)
	if err != nil {
		a.log.Warn("github manifest conversion failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
		return manifestRedirect(GitHubManifestUnavailable), nil
	}
	// The App's id is a string of digits in the global schema.
	req := levelRequest{
		Config:  a.keepInstallSettings(ctx, map[string]any{"app_id": app.ID.String(), "app_slug": app.Slug, "client_id": app.ClientID}),
		Secrets: map[string]string{"private_key": app.PEM, "webhook_secret": app.WebhookSecret, "client_secret": app.ClientSecret},
	}
	if err := a.save(ctx, s.UserID, integrations.KindGitHub, req, false, githubManifestAuditDetail); err != nil {
		var he huma.StatusError
		if errors.As(err, &he) && he.GetStatus() == http.StatusUnprocessableEntity {
			// GitHub made the App but its answer did not pass the schema.
			a.log.Warn("github manifest answer refused", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("reason", he.Error()))
			return manifestRedirect(GitHubManifestInvalid), nil
		}
		return nil, err
	}
	return manifestRedirect(GitHubManifestCreated), nil
}

// installSettingNames are the GitHub global properties that belong to the
// installation, not to one App (IMM-3041: how a session's repository workspace
// is sized): a new App replaces the App's own values and keeps these.
var installSettingNames = []string{"repo_workspace_size", "repo_workspace_class"}

// keepInstallSettings adds to cfg the installation's own settings from the
// stored config, so replacing the App does not reset them. A stored config
// that cannot be read keeps nothing (the save then stands as it was).
func (a *InstallIntegrationsAPI) keepInstallSettings(ctx context.Context, cfg map[string]any) map[string]any {
	row, err := a.q.GetInstallIntegration(ctx, integrations.KindGitHub)
	if err != nil {
		return cfg
	}
	var old map[string]any
	if json.Unmarshal(row.Config, &old) != nil {
		return cfg
	}
	for _, k := range installSettingNames {
		if v, ok := old[k]; ok {
			cfg[k] = v
		}
	}
	return cfg
}

const errManifestState = "this link is invalid, expired or was already used; start again from the Integrations page"
