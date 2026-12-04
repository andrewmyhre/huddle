package server

import (
	"context"
	"crypto/sha1"
	"encoding/json"
	"errors"
	"time"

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

// A person's own integration connections (IMM-3002, epic IMM-2989, ADR 0004
// section 5.2): the tokens one user holds for an organization's integration,
// their Google account or their Slack user. GET /api/v1/me/integrations lists
// them and DELETE /api/v1/me/integrations/{connectionID} revokes one.
//
// There is deliberately no route that connects. A connection is made by the
// server when a provider's own callback returns (the Google OAuth callback,
// the Slack link flow): that code calls ConnectUser with the tokens it
// received, so a client can never post a token for itself. Everything here is
// private to the person, as personal tokens and subscriptions are: the routes
// are Authenticated, which refuses every token, and every query is keyed by the
// signed-in user's own subject, read from the session and never from the
// request. Another person's connection id is the same 404 as one that does not
// exist, for an Organization Owner and the global Admin too.
//
// The tokens are one JSON object sealed as one secretbox into
// tokens_ciphertext, bound to the connection id and the column by
// userIntegrationAAD, and are never returned: an answer says only the kind,
// the account label, the scopes, the status and the times. Revoking deletes
// the row, and the sealed tokens with it. GAP against ADR 0004 section 5.2,
// which says a delete revokes at the provider (RFC 7009) before deleting the
// row: this does not, because no provider is registered yet. Each provider's
// story adds it (IMM-3009 Slack, IMM-3016 and IMM-3017 Google); until then a
// revoke only forgets the tokens, and the grant stays live at the provider. A person's connections are not written to the
// organization audit log: the ADR audits an organization's own changes, and a
// token is the person's, not the organization's.
//
// The user level of an integration's config (IMM-3025) lives on the same row: a
// kind that lists the user level gives a JSON Schema, and PUT
// /api/v1/me/integrations/{connectionID} saves the person's own public values
// and secrets for it (validated against that schema, secrets sealed as a
// second box under the same user domain string and the column config_secrets,
// never returned, a secret left out keeps its stored value). The answer says
// only which secrets are set. It needs a connection, because the row is the
// connection: a kind whose user level has settings but no provider sign-in
// would need a connection-less row, which this does not add.

// The connection routes' paths.
const (
	// MeIntegrationsPath lists the signed-in user's own connections.
	MeIntegrationsPath = MePath + "/integrations"
	// MeIntegrationPath revokes one of them.
	MeIntegrationPath = MeIntegrationsPath + "/{connectionID}"
)

const (
	// userIntegrationAADVersion versions the additional data of the sealed box.
	userIntegrationAADVersion = "huddle-go/user-integration/v1:"
	// userIntegrationColTokens is the column the tokens box is bound to.
	userIntegrationColTokens = "tokens"

	// ConnectionConnected and ConnectionNeedsReauth are a connection's status.
	ConnectionConnected   = "connected"
	ConnectionNeedsReauth = "needs_reauth"

	maxConnectionToken = 8192
	maxConnectionText  = 512
	maxConnectionScope = 64
)

var (
	// ErrNoConnection is the answer for a connection id that does not exist or
	// is not the caller's: the same error for both.
	ErrNoConnection = errors.New("no such connection")
	// ErrNoUserIntegration is ConnectUser's answer when the organization has not
	// installed the integration, or has disabled it.
	// ErrNotOrganizationMember is ConnectUser's answer for a person who is not
	// bound in the integration's organization.
	ErrNotOrganizationMember = errors.New("the person is not a member of the organization")
	ErrNoUserIntegration     = errors.New("the organization has not enabled that integration")
)

// userIntegrationAAD binds a sealed token box to its connection row and
// column, so a ciphertext copied to another row does not open.
func userIntegrationAAD(id pgtype.UUID, column string) []byte {
	b := make([]byte, 0, len(userIntegrationAADVersion)+16+1+len(column))
	b = append(b, userIntegrationAADVersion...)
	b = append(b, id.Bytes[:]...)
	b = append(b, ':')
	return append(b, column...)
}

// ConnectionTokens is what one connection seals: the provider's access token,
// its refresh token and when the access token expires.
type ConnectionTokens struct {
	Access  string    `json:"access"`
	Refresh string    `json:"refresh,omitempty"`
	Expiry  time.Time `json:"expiry,omitzero"`
}

// UserConnectionInput is what a provider callback hands ConnectUser.
type UserConnectionInput struct {
	// UserID is the signed-in user the tokens belong to.
	UserID string
	// OrganizationID and Kind name the organization's integration.
	OrganizationID pgtype.UUID
	Kind           string
	// ExternalID is the provider's id for the person (a Google subject, a
	// Slack user id) and Label what is shown to them (an email).
	ExternalID string
	Label      string
	Scopes     []string
	Tokens     ConnectionTokens
}

type userIntegrationStore interface {
	ListUserIntegrationConnections(ctx context.Context, userID string) ([]sqlc.ListUserIntegrationConnectionsRow, error)
	GetOrganizationIntegration(ctx context.Context, arg sqlc.GetOrganizationIntegrationParams) (sqlc.OrganizationIntegration, error)
	// inTx runs fn in one transaction, committed only when fn returns nil.
	inTx(ctx context.Context, fn func(userIntegrationTx) error) error
	GetActiveUserIntegrationConnection(ctx context.Context, arg sqlc.GetActiveUserIntegrationConnectionParams) (sqlc.UserIntegrationConnection, error)
	IsUserBoundInOrganization(ctx context.Context, arg sqlc.IsUserBoundInOrganizationParams) (bool, error)
	UpsertUserIntegrationConnection(ctx context.Context, arg sqlc.UpsertUserIntegrationConnectionParams) (sqlc.UserIntegrationConnection, error)
	DeleteUserIntegrationConnection(ctx context.Context, arg sqlc.DeleteUserIntegrationConnectionParams) (int64, error)
}

type userIntegrationTx interface {
	LockUserIntegrationConnectionConfig(ctx context.Context, arg sqlc.LockUserIntegrationConnectionConfigParams) (sqlc.LockUserIntegrationConnectionConfigRow, error)
	UpdateUserIntegrationConfig(ctx context.Context, arg sqlc.UpdateUserIntegrationConfigParams) (int64, error)
	IsUserBoundInOrganization(ctx context.Context, arg sqlc.IsUserBoundInOrganizationParams) (bool, error)
}

type pgUserIntegrationStore struct {
	*sqlc.Queries
	pool *pgxpool.Pool
}

func (s pgUserIntegrationStore) inTx(ctx context.Context, fn func(userIntegrationTx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return fn(sqlc.New(tx)) })
}

// UserIntegrationsAPI serves the signed-in user's own connections.
type UserIntegrationsAPI struct {
	store userIntegrationStore
	box   *secretbox.Box
	reg   *integrations.Registry
	log   *zap.Logger
}

// NewUserIntegrationsAPI returns the handlers. pool is used only when a
// handler runs, so the OpenAPI command passes nil.
func NewUserIntegrationsAPI(pool *pgxpool.Pool, box *secretbox.Box, reg *integrations.Registry, log *zap.Logger) *UserIntegrationsAPI {
	if log == nil {
		log = zap.NewNop()
	}
	if reg == nil {
		reg = integrations.NewRegistry()
	}
	a := &UserIntegrationsAPI{box: box, reg: reg, log: log.With(zap.String("scope", logging.ScopeAPI))}
	if pool != nil {
		a.store = pgUserIntegrationStore{Queries: sqlc.New(pool), pool: pool}
	}
	return a
}

// UserIntegrationConnection is one connection as the API shows it. No token is
// in it.
type UserIntegrationConnection struct {
	ID             string    `json:"id" format:"uuid"`
	IntegrationID  string    `json:"integration_id" format:"uuid" doc:"The organization's integration this connection belongs to."`
	OrganizationID string    `json:"organization_id" format:"uuid"`
	Kind           string    `json:"kind" doc:"The integration kind, such as google or slack."`
	Label          string    `json:"label" doc:"The account as the provider names it, such as an email address."`
	Scopes         []string  `json:"scopes"`
	Status         string    `json:"status" enum:"connected,needs_reauth" doc:"needs_reauth: the provider refused the stored token, so connect again."`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	// The person's own config for the kind (IMM-3025).
	ConfigSchema map[string]any `json:"config_schema,omitempty" doc:"The kind's user-level JSON Schema; absent when the kind does not list the user level. writeOnly properties are secrets, readOnly ones are set by the server."`
	Config       map[string]any `json:"config" doc:"The person's public values for that schema."`
	SecretsSet   []string       `json:"secrets_set" doc:"The names of the person's secret properties that have a stored value. A secret is never returned."`
	SecretsError bool           `json:"secrets_error,omitempty" doc:"True when the stored secrets could not be opened (for example after a key change): secrets_set is then empty and the secrets must be entered again."`
}

// UserIntegrationConfigOutput is the answer of PUT /me/integrations/{connectionID}.
type UserIntegrationConfigOutput struct {
	Body struct {
		ID         string         `json:"id" format:"uuid"`
		Kind       string         `json:"kind"`
		Config     map[string]any `json:"config" doc:"The person's public values."`
		SecretsSet []string       `json:"secrets_set" doc:"The names of the secret properties that have a stored value. A secret is never returned."`
	}
}

// SetUserIntegrationConfigInput is the request of PUT /me/integrations/{connectionID}.
type SetUserIntegrationConfigInput struct {
	ConnectionID string `path:"connectionID" doc:"The connection's id."`
	Body         struct {
		Config  map[string]any    `json:"config,omitempty" doc:"The public properties of the kind's user-level schema, by name. Replaces the stored config, except the properties the server sets (readOnly)."`
		Secrets map[string]string `json:"secrets,omitempty" doc:"The secret (writeOnly) properties of the user-level schema, by name. Write-only. A property left out or empty keeps its stored value."`
	}
}

// UserIntegrationConnectionsOutput is the answer of the list.
type UserIntegrationConnectionsOutput struct {
	Body struct {
		Connections []UserIntegrationConnection `json:"connections"`
	}
}

// RevokeUserIntegrationInput names one connection.
type RevokeUserIntegrationInput struct {
	ConnectionID string `path:"connectionID" doc:"The connection's id."`
}

func (a *UserIntegrationsAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the integration connection store failed; try again")
}

// List is GET /api/v1/me/integrations: the caller's own connections.
func (a *UserIntegrationsAPI) List(ctx context.Context, _ *struct{}) (*UserIntegrationConnectionsOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	rows, err := a.store.ListUserIntegrationConnections(ctx, s.UserID)
	if err != nil {
		return nil, a.internal(ctx, "list the integration connections", err)
	}
	out := &UserIntegrationConnectionsOutput{}
	out.Body.Connections = make([]UserIntegrationConnection, 0, len(rows))
	for _, r := range rows {
		scopes := r.Scopes
		if scopes == nil {
			scopes = []string{}
		}
		c := UserIntegrationConnection{
			ID: uuidString(r.ID), IntegrationID: uuidString(r.IntegrationID), OrganizationID: uuidString(r.OrganizationID),
			Kind: r.Kind, Label: r.ExternalLabel, Scopes: scopes, Status: r.Status,
			CreatedAt: r.CreatedAt.Time, UpdatedAt: r.UpdatedAt.Time, Config: map[string]any{}, SecretsSet: []string{},
		}
		if sc, ok := a.reg.Schema(r.Kind, integrations.LevelUser); ok {
			if err := json.Unmarshal(sc.Raw(), &c.ConfigSchema); err != nil {
				return nil, a.internal(ctx, "read an integration schema", err)
			}
		}
		cfg, err := publicOf(r.Config)
		if err != nil {
			return nil, a.internal(ctx, "read the stored config", err)
		}
		c.Config = cfg
		// One row whose box does not open (a rotated key) must not hide the
		// rest: report it on the row, with no secret named.
		if secrets, err := openMap(a.box, userIntegrationAAD(r.ID, userIntegrationColConfigSecrets), r.ConfigSecretsCiphertext); err != nil {
			a.log.Warn("open the stored config secrets failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("connection", uuidString(r.ID)), zap.Error(err))
			c.SecretsError = true
		} else {
			c.SecretsSet = setNames(secrets)
		}
		out.Body.Connections = append(out.Body.Connections, c)
	}
	return out, nil
}

// Revoke is DELETE /api/v1/me/integrations/{connectionID}. It deletes the
// caller's own connection and its sealed tokens and answers 204; an id that is
// not theirs is 404, the same as one that does not exist.
func (a *UserIntegrationsAPI) Revoke(ctx context.Context, in *RevokeUserIntegrationInput) (*struct{}, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	id, err := parseUUID(in.ConnectionID)
	if err != nil {
		return nil, huma.Error404NotFound("no such connection")
	}
	n, err := a.store.DeleteUserIntegrationConnection(ctx, sqlc.DeleteUserIntegrationConnectionParams{ID: id, UserID: s.UserID})
	if err != nil {
		return nil, a.internal(ctx, "revoke the integration connection", err)
	}
	if n == 0 {
		return nil, huma.Error404NotFound("no such connection")
	}
	a.log.Info("integration connection revoked", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("connection", uuidString(id)), zap.String("by", s.UserID))
	return &struct{}{}, nil
}

// SetConfig is PUT /api/v1/me/integrations/{connectionID}: it saves the
// caller's own user-level config for the connection's integration. A
// connection that is not theirs is 404, the same as one that does not exist,
// and a person no longer bound in the connection's organization is 403. Like
// the connections themselves, a person's own config is not written to the
// organization audit log (by design: it is theirs, not the organization's).
func (a *UserIntegrationsAPI) SetConfig(ctx context.Context, in *SetUserIntegrationConfigInput) (*UserIntegrationConfigOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	id, err := parseUUID(in.ConnectionID)
	if err != nil {
		return nil, huma.Error404NotFound("no such connection")
	}
	out := &UserIntegrationConfigOutput{}
	err = a.store.inTx(ctx, func(tx userIntegrationTx) error {
		row, err := tx.LockUserIntegrationConnectionConfig(ctx, sqlc.LockUserIntegrationConnectionConfigParams{ID: id, UserID: s.UserID})
		if errors.Is(err, pgx.ErrNoRows) {
			return huma.Error404NotFound("no such connection")
		} else if err != nil {
			return a.internal(ctx, "read the integration connection", err)
		}
		integ, err := a.reg.Get(row.Kind)
		sc, hasLevel := a.reg.Schema(row.Kind, integrations.LevelUser)
		switch {
		case err != nil || !hasLevel:
			return errIntegration(quoteKind(row.Kind) + " has no user-level config")
		case !row.Enabled:
			return errIntegration(quoteKind(row.Kind) + " is turned off for this organization")
		}
		// Like OpenTokens, config is for a person still bound in the
		// organization; a removed member's row stays only so they can revoke it.
		if bound, err := tx.IsUserBoundInOrganization(ctx, sqlc.IsUserBoundInOrganizationParams{UserID: s.UserID, OrganizationID: row.OrganizationID}); err != nil {
			return a.internal(ctx, "check the organization membership", err)
		} else if !bound {
			return huma.Error403Forbidden("you are no longer a member of that organization")
		}
		old, err := publicOf(row.Config)
		if err != nil {
			return a.internal(ctx, "read the stored config", err)
		}
		aad := userIntegrationAAD(row.ID, userIntegrationColConfigSecrets)
		stored, err := openMap(a.box, aad, row.ConfigSecretsCiphertext)
		if err != nil {
			return a.internal(ctx, "open the stored config secrets", err)
		}
		doc, err := resolveLevel(ctx, integ, integrations.LevelUser, sc, levelRequest{Config: in.Body.Config, Secrets: in.Body.Secrets}, old, stored)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(doc.Public)
		if err != nil {
			return a.internal(ctx, "encode the config", err)
		}
		sealed, err := sealMap(a.box, aad, doc.Secrets)
		if err != nil {
			return a.internal(ctx, "seal the config secrets", err)
		}
		if n, err := tx.UpdateUserIntegrationConfig(ctx, sqlc.UpdateUserIntegrationConfigParams{ID: id, UserID: s.UserID, Config: raw, ConfigSecretsCiphertext: sealed}); err != nil {
			return a.internal(ctx, "store the integration config", err)
		} else if n == 0 {
			return huma.Error404NotFound("no such connection")
		}
		out.Body.ID, out.Body.Kind, out.Body.Config, out.Body.SecretsSet = uuidString(row.ID), row.Kind, doc.Public, setNames(doc.Secrets)
		return nil
	})
	if err != nil {
		return nil, err
	}
	a.log.Info("integration config changed", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("connection", uuidString(id)), zap.String("by", s.UserID))
	return out, nil
}

// ConnectUser stores a person's tokens for an organization's integration,
// sealed, and returns the connection (without them). It is the one way a
// connection is made, called by the server-side code of a provider's callback
// after the provider vouched for the person; there is no route for it. A
// second call for the same person and integration replaces the first and keeps
// its id.
func (a *UserIntegrationsAPI) ConnectUser(ctx context.Context, in UserConnectionInput) (UserIntegrationConnection, error) {
	if a.box == nil {
		return UserIntegrationConnection{}, errors.New("no credentials key")
	}
	if in.UserID == "" || in.ExternalID == "" || in.Tokens.Access == "" ||
		len(in.ExternalID) > maxConnectionText || len(in.Label) > maxConnectionText || len(in.Tokens.Access) > maxConnectionToken || len(in.Tokens.Refresh) > maxConnectionToken {
		return UserIntegrationConnection{}, errors.New("a connection needs a user, an external id and an access token, within their limits")
	}
	for _, sc := range in.Scopes {
		if sc == "" || len(sc) > maxConnectionScope {
			return UserIntegrationConnection{}, errors.New("a scope is empty or too long")
		}
	}
	integ, err := a.store.GetOrganizationIntegration(ctx, sqlc.GetOrganizationIntegrationParams{OrganizationID: in.OrganizationID, Kind: in.Kind})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !integ.Enabled) {
		return UserIntegrationConnection{}, ErrNoUserIntegration
	} else if err != nil {
		return UserIntegrationConnection{}, err
	}
	bound, err := a.store.IsUserBoundInOrganization(ctx, sqlc.IsUserBoundInOrganizationParams{UserID: in.UserID, OrganizationID: in.OrganizationID})
	if err != nil {
		return UserIntegrationConnection{}, err
	}
	if !bound {
		return UserIntegrationConnection{}, ErrNotOrganizationMember
	}
	// The row id is derived from the person and the integration, so two
	// connects that race all seal under the id the stored row will have; a
	// random id would let the loser overwrite the winner's box with one sealed
	// under an id that is not stored, which never opens.
	id := userConnectionID(in.UserID, integ.ID)
	plain, err := json.Marshal(in.Tokens)
	if err != nil {
		return UserIntegrationConnection{}, err
	}
	sealed, err := a.box.Seal(plain, userIntegrationAAD(id, userIntegrationColTokens))
	if err != nil {
		return UserIntegrationConnection{}, err
	}
	scopes := in.Scopes
	if scopes == nil {
		scopes = []string{}
	}
	row, err := a.store.UpsertUserIntegrationConnection(ctx, sqlc.UpsertUserIntegrationConnectionParams{ID: id, UserID: in.UserID,
		IntegrationID: integ.ID, ExternalID: in.ExternalID, ExternalLabel: in.Label, Scopes: scopes, TokensCiphertext: sealed})
	if err != nil {
		return UserIntegrationConnection{}, err
	}
	return UserIntegrationConnection{ID: uuidString(row.ID), IntegrationID: uuidString(row.IntegrationID), OrganizationID: uuidString(integ.OrganizationID),
		Kind: integ.Kind, Label: row.ExternalLabel, Scopes: row.Scopes, Status: row.Status, CreatedAt: row.CreatedAt.Time, UpdatedAt: row.UpdatedAt.Time}, nil
}

// userConnectionNamespace is the fixed namespace of userConnectionID.
var userConnectionNamespace = [16]byte{0x8a, 0x3c, 0x61, 0x0e, 0x5d, 0x2b, 0x4f, 0x77, 0x9e, 0x14, 0xc0, 0x6b, 0x33, 0xa5, 0x71, 0xd2}

// userConnectionID is the id of the one connection a person can have to an
// integration: a version 5 UUID (SHA-1 over a fixed namespace, the user id, a
// zero byte and the integration id).
func userConnectionID(userID string, integrationID pgtype.UUID) pgtype.UUID {
	h := sha1.New()
	h.Write(userConnectionNamespace[:])
	h.Write([]byte(userID))
	h.Write([]byte{0})
	h.Write(integrationID.Bytes[:])
	var u pgtype.UUID
	copy(u.Bytes[:], h.Sum(nil)[:16])
	u.Bytes[6] = u.Bytes[6]&0x0f | 0x50
	u.Bytes[8] = u.Bytes[8]&0x3f | 0x80
	u.Valid = true
	return u
}

// OpenTokens returns the person's tokens for one integration, opened, for the
// server-side code that acts on them. They never reach a response. It answers
// ErrNoConnection when the person has none, when the organization has disabled
// the integration, and when the person is no longer bound in its organization,
// so a removed member's stored tokens stop working at once (List still shows
// the row, so they can revoke it).
func (a *UserIntegrationsAPI) OpenTokens(ctx context.Context, userID string, integrationID pgtype.UUID) (ConnectionTokens, error) {
	if a.box == nil {
		return ConnectionTokens{}, errors.New("no credentials key")
	}
	row, err := a.store.GetActiveUserIntegrationConnection(ctx, sqlc.GetActiveUserIntegrationConnectionParams{UserID: userID, IntegrationID: integrationID})
	if errors.Is(err, pgx.ErrNoRows) {
		return ConnectionTokens{}, ErrNoConnection
	} else if err != nil {
		return ConnectionTokens{}, err
	}
	plain, err := a.box.Open(row.TokensCiphertext, userIntegrationAAD(row.ID, userIntegrationColTokens))
	if err != nil {
		return ConnectionTokens{}, err
	}
	var t ConnectionTokens
	return t, json.Unmarshal(plain, &t)
}
