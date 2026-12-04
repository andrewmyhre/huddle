package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/integrations"
	"github.com/andrewmyhre/huddle/integrations/github"
)

// The GitHub App install flow (IMM-2981, ADR 0004 section 8.1). An
// installation id is not proof of ownership: ids are small, enumerable integers
// and the App's own key can read every installation, so an id that arrives in a
// query string (or is typed) must never be bound on the strength of GitHub
// saying "that installation exists". What binds the id to the person is GitHub's
// own answer to that person: their user token lists it among the installations
// they can access.
//
//  1. Start (POST .../integrations/github/install): an organization admin
//     (OrganizationIntegrations: Patch) is given the App's install URL with a
//     one-time state. The state is 32 random bytes; only its SHA-256 is stored
//     (integration_install_states), bound to the organization, the user and a
//     10 minute expiry. It is a database nonce, not a signed value: single use
//     needs a row anyway, so there is no key to rotate or leak. It ties the
//     callback to the admin who started it and to this organization; it does
//     not by itself prove that admin may use the installation id.
//  2. Setup (GET /api/v1/integrations/github/setup, the App's Setup URL, with
//     "Request user authorization (OAuth) during installation" on, so GitHub
//     adds ?code=): the state is consumed in one UPDATE that requires the same
//     signed-in user, unused and unexpired (a forged, expired, replayed or
//     someone else's state all look the same: 400). The user must still hold
//     OrganizationIntegrations: Patch in that organization. The code is
//     exchanged for the user's token, GET /user/installations is read with it
//     (paginated, capped), and the installation_id from the query must be in
//     that list and belong to this App (app_id). Only then is the installation
//     looked up with the App's own JWT (it must exist, carry that id and not be
//     suspended) and installation_id, account_login and account_type written
//     under the organization lock with an audit row. An id another
//     organization already holds is refused by the unique index of migration
//  000086. The user token is used for those two calls only: never stored,
//     logged or returned, and every call goes through the public-address client.
//
// After the state is consumed, every outcome is a redirect to the
// organization's Integrations page with ?github=<code>, since the person is in
// a browser, not a script. Before that (no valid state) there is no page to
// send them to, so it is a 400 problem.
const (
	// GitHubInstallPath starts an install; GitHubSetupPath is the App's Setup URL.
	GitHubInstallPath = OrganizationIntegrationsPath + "/github/install"
	GitHubSetupPath   = APIPrefix + "/integrations/github/setup"

	// GitHubInstallStateTTL is how long a state may be used.
	GitHubInstallStateTTL = 10 * time.Minute

	githubStateBytes     = 32
	githubStateMaxLength = 128
	githubInstallTimeout = 20 * time.Second
	githubStateKeepAfter = 24 * time.Hour
)

// The ?github= codes the Integrations page understands.
const (
	GitHubInstalled       = "installed"
	GitHubPendingApproval = "pending_approval"
	GitHubNotFound        = "installation_not_found"
	GitHubSuspended       = "installation_suspended"
	GitHubClaimed         = "installation_claimed"
	GitHubUnavailable     = "github_unavailable"
	GitHubBadInstallation = "installation_invalid"
	GitHubNotYours        = "installation_not_yours"
)

const errInstallState = "this install link is invalid, expired or was already used; start again from the organization's Integrations page"

// GitHubApp is the deployment's App; *github.GitHub is one.
type GitHubApp interface {
	App() (github.AppConfig, bool)
}

// GitHubInstallAPI serves the install flow.
type GitHubInstallAPI struct {
	pool  *pgxpool.Pool
	q     *sqlc.Queries
	app   GitHubApp
	authz Authorizer
	hc    *http.Client
	now   func() time.Time
	log   *zap.Logger
}

// NewGitHubInstallAPI returns the handlers. The HTTP client every GitHub call
// goes through is the public-address client (newProviderClient with no private
// networks), never http.DefaultClient; WithHTTP replaces it for a test server.
// pool is used only when a handler runs, so the OpenAPI command passes nil.
func NewGitHubInstallAPI(pool *pgxpool.Pool, app GitHubApp, authz Authorizer, log *zap.Logger) *GitHubInstallAPI {
	if log == nil {
		log = zap.NewNop()
	}
	a := &GitHubInstallAPI{pool: pool, app: app, authz: authz, hc: newProviderClient(nil), now: time.Now,
		log: log.With(zap.String("scope", logging.ScopeAPI))}
	if pool != nil {
		a.q = sqlc.New(pool)
	}
	return a
}

// WithHTTP sets the client used for GitHub, for a test server. It must carry a
// timeout.
func (a *GitHubInstallAPI) WithHTTP(hc *http.Client) *GitHubInstallAPI { a.hc = hc; return a }

// WithClock sets the clock, for tests.
func (a *GitHubInstallAPI) WithClock(now func() time.Time) *GitHubInstallAPI { a.now = now; return a }

// GitHubInstallInput names the organization.
type GitHubInstallInput struct {
	OrgID string `path:"orgID" doc:"The organization's id or its slug."`
}

// GitHubInstallOutput is the answer of Start.
type GitHubInstallOutput struct {
	Body struct {
		URL       string    `json:"url" doc:"Where to send the browser: the Huddle GitHub App's install page on github.com, carrying a one-time state."`
		ExpiresAt time.Time `json:"expires_at" doc:"The state works once, until this time (10 minutes)."`
	}
}

func (a *GitHubInstallAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the GitHub install failed; try again")
}

// Start is POST /api/v1/orgs/{orgID}/integrations/github/install.
func (a *GitHubInstallAPI) Start(ctx context.Context, in *GitHubInstallInput) (*GitHubInstallOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error403Forbidden("only a signed-in user can install the GitHub App")
	}
	org, err := routeOrganization(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	app, ok := a.app.App()
	if !ok {
		return nil, huma.Error409Conflict("the GitHub App is not configured on this server; the operator must set it up first (docs/integrations.md)")
	}
	if !app.OAuthConfigured() {
		return nil, huma.Error409Conflict("the GitHub App's OAuth client_id and client_secret are not configured on this server; the install check needs them (docs/integrations.md)")
	}
	raw := make([]byte, githubStateBytes)
	if _, err := rand.Read(raw); err != nil {
		return nil, a.internal(ctx, "mint install state", err)
	}
	state := base64.RawURLEncoding.EncodeToString(raw)
	now := a.now()
	exp := now.Add(GitHubInstallStateTTL)
	// Old states are dropped as new ones are issued, so no sweeper is needed.
	if _, err := a.q.DeleteExpiredIntegrationInstallStates(ctx, pgtype.Timestamptz{Time: now.Add(-githubStateKeepAfter), Valid: true}); err != nil {
		a.log.Warn("expire install states failed", zap.Error(err))
	}
	if err := a.q.CreateIntegrationInstallState(ctx, sqlc.CreateIntegrationInstallStateParams{StateHash: hashState(state), OrganizationID: org,
		UserID: s.UserID, Kind: integrations.KindGitHub, ExpiresAt: pgtype.Timestamptz{Time: exp, Valid: true}}); err != nil {
		return nil, a.internal(ctx, "store install state", err)
	}
	out := &GitHubInstallOutput{}
	out.Body.URL = app.InstallURLWithState(state)
	out.Body.ExpiresAt = exp
	return out, nil
}

func hashState(state string) []byte {
	h := sha256.Sum256([]byte(state))
	return h[:]
}

// GitHubSetupInput is what GitHub appends to the Setup URL.
type GitHubSetupInput struct {
	InstallationID string `query:"installation_id" maxLength:"20" doc:"GitHub's installation id. Never trusted until GitHub confirms it for the App."`
	SetupAction    string `query:"setup_action" maxLength:"20" doc:"install, update or request (the account's owner must approve)."`
	State          string `query:"state" maxLength:"128" doc:"The one-time state issued by Start."`
	Code           string `query:"code" maxLength:"256" doc:"GitHub's OAuth code (the App must request user authorization during installation). Exchanged for the user's token to check they can access the installation."`
}

// GitHubSetupOutput redirects the browser to the Integrations page.
type GitHubSetupOutput struct {
	Status       int    `status:"303"`
	Location     string `header:"Location"`
	CacheControl string `header:"Cache-Control"`
}

// Setup is GET /api/v1/integrations/github/setup, the App's Setup URL.
func (a *GitHubInstallAPI) Setup(ctx context.Context, in *GitHubSetupInput) (*GitHubSetupOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error403Forbidden("only a signed-in user can finish installing the GitHub App")
	}
	app, ok := a.app.App()
	if !ok {
		return nil, huma.Error409Conflict("the GitHub App is not configured on this server")
	}
	if in.State == "" || len(in.State) > githubStateMaxLength {
		return nil, huma.Error400BadRequest(errInstallState)
	}
	// Consumed first and in one statement: a replay, a forgery, an expired state
	// and another user's state are all no rows, and another user's is not burnt.
	org, err := a.q.ConsumeIntegrationInstallState(ctx, sqlc.ConsumeIntegrationInstallStateParams{StateHash: hashState(in.State),
		UserID: s.UserID, Kind: integrations.KindGitHub, Now: pgtype.Timestamptz{Time: a.now(), Valid: true}})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, huma.Error400BadRequest(errInstallState)
	} else if err != nil {
		return nil, a.internal(ctx, "consume install state", err)
	}
	if !a.mayInstall(s.UserID, org) {
		return nil, huma.Error403Forbidden("you no longer manage this organization's integrations")
	}
	code, err := a.finish(ctx, app, s.UserID, org, in)
	if err != nil {
		return nil, err
	}
	return a.redirect(ctx, org, code), nil
}

// mayInstall reports whether user still holds OrganizationIntegrations: Patch
// in the organization, by the authorizer the guard uses. It fails closed.
func (a *GitHubInstallAPI) mayInstall(user string, org pgtype.UUID) bool {
	if a.authz == nil {
		return false
	}
	scope := db.Scope{Organization: db.OrganizationDomain(org)}
	ok, err := a.authz.Authorize(user, scope, string(OrganizationIntegrations), string(Patch))
	return err == nil && ok
}

func (a *GitHubInstallAPI) redirect(ctx context.Context, org pgtype.UUID, code string) *GitHubSetupOutput {
	who := uuidString(org)
	if o, err := a.q.GetOrganization(ctx, org); err == nil && o.Slug != "" {
		who = o.Slug
	}
	return &GitHubSetupOutput{Status: http.StatusSeeOther, Location: "/orgs/" + url.PathEscape(who) + "/integrations?github=" + url.QueryEscape(code),
		CacheControl: "no-store"}
}

// ownsInstallation checks, with the user's own GitHub token, that installation
// id is one of the installations they can access and belongs to this App. The
// token lives only in this function. When it returns false the string is the
// code to show.
func (a *GitHubInstallAPI) ownsInstallation(ctx context.Context, client *github.Client, app github.AppConfig, id int64, code string, org pgtype.UUID) (string, bool) {
	if code == "" {
		return GitHubNotYours, false
	}
	tok, err := client.ExchangeCode(ctx, code)
	switch {
	case errors.Is(err, github.ErrOAuthRefused):
		return GitHubNotYours, false
	case err != nil:
		a.log.Warn("github install: code exchange failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
		return GitHubUnavailable, false
	}
	list, err := client.UserInstallations(ctx, tok)
	switch {
	case errors.Is(err, github.ErrOAuthRefused):
		return GitHubNotYours, false
	case err != nil:
		a.log.Warn("github install: listing the user's installations failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
		return GitHubUnavailable, false
	}
	appID, _ := app.AppIDNumber()
	for _, inst := range list {
		if inst.ID == id && inst.AppID == appID {
			return "", true
		}
	}
	a.log.Info("github install: installation is not the user's", zap.String("organization", uuidString(org)), zap.Int64("installation", id))
	return GitHubNotYours, false
}

// finish does everything after the state and the admin are known good and
// returns the code to show. An error is a failure of Huddle's own store.
func (a *GitHubInstallAPI) finish(ctx context.Context, app github.AppConfig, user string, org pgtype.UUID, in *GitHubSetupInput) (string, error) {
	if in.SetupAction == "request" {
		// The account's owner has to approve; nothing is installed yet.
		return GitHubPendingApproval, nil
	}
	id, err := strconv.ParseInt(in.InstallationID, 10, 64)
	if err != nil || id < 1 {
		return GitHubBadInstallation, nil
	}
	cctx, cancel := context.WithTimeout(ctx, githubInstallTimeout)
	defer cancel()
	client := github.NewClient(app, a.hc)
	// The person must be able to see this installation themselves.
	if code, ok := a.ownsInstallation(cctx, client, app, id, in.Code, org); !ok {
		return code, nil
	}
	inst, err := client.Installation(cctx, id)
	var apiErr *github.APIError
	switch {
	case errors.As(err, &apiErr) && apiErr.Status >= 400 && apiErr.Status < 500:
		a.log.Info("github install: lookup denied", zap.Int("status", apiErr.Status), zap.String("organization", uuidString(org)))
		return GitHubNotFound, nil
	case err != nil:
		a.log.Warn("github install: lookup failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
		return GitHubUnavailable, nil
	case inst.ID != id || inst.AccountLogin == "":
		return GitHubNotFound, nil
	case inst.Suspended:
		return GitHubSuspended, nil
	}
	code := GitHubInstalled
	err = pgx.BeginFunc(ctx, a.pool, func(tx pgx.Tx) error {
		q := sqlc.New(tx)
		if _, err := q.LockOrganizationForIntegrations(ctx, org); err != nil {
			return err
		}
		prev, err := q.GetOrganizationIntegration(ctx, sqlc.GetOrganizationIntegrationParams{OrganizationID: org, Kind: integrations.KindGitHub})
		had := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		cfg := map[string]any{}
		arg := sqlc.UpsertOrganizationIntegrationParams{OrganizationID: org, Kind: integrations.KindGitHub, Enabled: true,
			SecretsVersion: integrationSecretsVersion, UpdatedBy: user}
		if had {
			// The row keeps its id, enabled flag, public settings and sealed
			// box: the box is bound to the id and is carried over untouched, so
			// it still opens. Only the installation fields change.
			if cfg, err = publicOf(prev.Config); err != nil {
				return err
			}
			arg.ID, arg.Enabled = prev.ID, prev.Enabled
			arg.SecretsCiphertext, arg.SecretsVersion = prev.SecretsCiphertext, prev.SecretsVersion
		} else if arg.ID, err = newUUID(); err != nil {
			return err
		}
		cfg["installation_id"] = id
		cfg["account_login"] = inst.AccountLogin
		// GitHub just reported it not suspended; clear a flag a webhook left behind.
		cfg["suspended"] = false
		if inst.AccountType != "" {
			cfg["account_type"] = inst.AccountType
		}
		if arg.Config, err = json.Marshal(cfg); err != nil {
			return err
		}
		if _, err := q.UpsertOrganizationIntegration(ctx, arg); err != nil {
			return err
		}
		auditID, err := newUUID()
		if err != nil {
			return err
		}
		return q.InsertOrganizationAuditEvent(ctx, sqlc.InsertOrganizationAuditEventParams{ID: auditID, OrganizationID: org, Actor: user,
			Kind: "integration", Action: "set", Subject: integrations.KindGitHub})
	})
	switch {
	case isUniqueViolation(err):
		return GitHubClaimed, nil
	case errors.Is(err, pgx.ErrNoRows):
		return "", errNoSuchOrganization()
	case err != nil:
		return "", a.internal(ctx, "bind the installation", err)
	}
	a.log.Info("github installation bound", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("organization", uuidString(org)),
		zap.Int64("installation", id), zap.String("by", user))
	return code, nil
}
