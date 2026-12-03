package server

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The install token management API (IMM-2840, epic IMM-2836): the global
// Admin mints, lists and revokes the API tokens that reach the install-wide
// operator reads (docs/project-tokens.md). Every route needs the InstallTokens
// permission globally, which only the Admin holds: an Organization Owner
// holds it in no domain it can use, and no token can hold it, because it is
// not in the install allow-list (db.GrantableTokenPermissionsFor). The
// handlers also refuse any caller that is not a signed-in user, so a token
// is refused even if a route's permission changed.
//
// What an install token may be (decisions 1 and 4 of the epic): a chosen
// permission set from the six operator reads (never a role, never session or
// file content, which the Admin cannot read either), within what its creator
// holds, with an expiry that is required and at most 365 days away. Every
// insert goes through db.MintTokenWith, which owns those rules, so the
// bounds cannot be skipped by a path that forgot them.
//
// The secret is in exactly one answer, the create's. The list never carries
// it or its hash, and no handler logs a request or response body.

// InstallTokenStore is what the install token routes read and write
// (*sqlc.Queries in production). CreateProjectToken is the insert
// db.MintTokenWith makes.
type InstallTokenStore interface {
	tokenRotateQueries
	ListInstallTokens(ctx context.Context) ([]sqlc.ListInstallTokensRow, error)
	GetInstallToken(ctx context.Context, id pgtype.UUID) (sqlc.GetInstallTokenRow, error)
	RevokeInstallToken(ctx context.Context, id pgtype.UUID) (int64, error)
}

var _ InstallTokenStore = (*sqlc.Queries)(nil)

// InstallTokenAuditEvent is what an install token's create or revoke records:
// who did it, and the token's name and role. Never its permission set, its
// secret or its hash (decision 6 of the epic).
type InstallTokenAuditEvent struct {
	// Action is "create", "revoke" or "rotate".
	Action string
	// Actor is the OIDC subject of the Admin who did it.
	Actor string
	// Name is the token's name.
	Name string
	// Role is the token's role, always db.CustomTokenRole today.
	Role string
	// NewName is a rotation's replacement, empty for create and revoke.
	NewName string
}

// InstallTokenAuditor records an InstallTokenAuditEvent. It is the seam
// IMM-2839 fills: install events go to organization_audit_events under
// db.InstallOrganizationID, with the same table, kind and helper as an
// organization token's. Without one the routes write no audit row, only the
// api log line every create and revoke already writes.
type InstallTokenAuditor interface {
	RecordInstallToken(ctx context.Context, e InstallTokenAuditEvent) error
}

// InstallToken is an install token as the management API shows it: never its
// secret or the secret's hash.
type InstallToken struct {
	ID          string     `json:"id" format:"uuid"`
	Name        string     `json:"name" doc:"Unique across the install, revoked tokens included. What the token creates records created_by token:install:<name>."`
	Role        string     `json:"role" enum:"Custom" doc:"Always Custom: an install token holds exactly the permissions listed, never a role."`
	Permissions []string   `json:"permissions" nullable:"false" doc:"The operator reads the token holds, recorded when it was minted and never changed."`
	Status      string     `json:"status" enum:"active,expired,revoked" doc:"revoked once revoked (whatever its expiry), expired once expires_at has passed, active otherwise."`
	CreatedBy   string     `json:"created_by" doc:"The OIDC subject of the Admin who created it."`
	CreatedAt   time.Time  `json:"created_at"`
	LastUsedAt  *time.Time `json:"last_used_at" doc:"Its last authenticated request, recorded at most once a minute. Null if never used."`
	ExpiresAt   time.Time  `json:"expires_at" doc:"Always set: an install token must expire, at most 365 days after it was minted."`
	RevokedAt   *time.Time `json:"revoked_at" doc:"Null until revoked."`
	RotatedAt   *time.Time `json:"rotated_at" doc:"When the token was rotated (its replacement was minted and it entered its grace), null if never. A token is rotated once."`
}

// ListInstallTokensOutput is the response of GET /api/v1/admin/tokens.
type ListInstallTokensOutput struct {
	Body struct {
		Tokens []InstallToken `json:"tokens" nullable:"false" doc:"Newest first, revoked and expired ones included. Never a secret."`
	}
}

// CreateInstallTokenInput is the request of POST /api/v1/admin/tokens.
type CreateInstallTokenInput struct {
	Body struct {
		// The name pattern is the migration's CHECK expression.
		Name        string    `json:"name" minLength:"1" maxLength:"64" pattern:"^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$" doc:"1-64 lowercase letters, digits, '.', '_' or '-', starting and ending with a letter or digit. Unique across the install, revoked tokens included."`
		Permissions []string  `json:"permissions" minItems:"1" enum:"Organizations: Read,ActivityCounts: Read,Users: Read,InstallProviders: Read,InstallMCPServers: Read,HarnessImages: Read" doc:"The operator reads the token holds: exactly these, never a role. Each must be one you hold (403 otherwise). No session or file content, no write, and nothing that manages tokens can be given (422)."`
		ExpiresAt   time.Time `json:"expires_at" doc:"Required. Must be in the future and no more than 365 days from now (422 otherwise)."`
	}
}

// InstallTokenCreatedOutput is the response of POST /api/v1/admin/tokens.
type InstallTokenCreatedOutput struct {
	// Status is the success status Register applies (Operation.DefaultStatus).
	Status int
	Body   struct {
		Token  InstallToken `json:"token"`
		Secret string       `json:"secret" doc:"The token's secret, hgo_ and 43 characters. Shown only in this answer: it is not stored and cannot be read again. Send it as Authorization: Bearer <secret>."`
	}
}

// RevokeInstallTokenInput names one install token.
type RevokeInstallTokenInput struct {
	TokenID string `path:"tokenID" format:"uuid" doc:"Token id."`
}

// InstallTokenAPI serves the install token management routes.
type InstallTokenAPI struct {
	store InstallTokenStore
	log   *zap.Logger
	now   func() time.Time
	// authorizer decides the ceiling: what the creating Admin holds. Without
	// one a mint is refused (403), so the ceiling fails closed.
	authorizer Authorizer
	audit      InstallTokenAuditor
	// inTx runs fn in one transaction, committed only when fn returns nil:
	// what makes a rotation atomic. Nil (a fake store, or a server wired
	// without a pool) runs fn on the store itself.
	inTx func(ctx context.Context, fn func(InstallTokenStore) error) error
}

// WithPool makes a rotation a transaction over pool.
func (a *InstallTokenAPI) WithPool(pool *pgxpool.Pool) *InstallTokenAPI {
	a.inTx = func(ctx context.Context, fn func(InstallTokenStore) error) error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return fn(sqlc.New(tx)) })
	}
	return a
}

// NewInstallTokenAPI returns the install token handlers. store is used only
// when a handler runs, so the OpenAPI command passes nil.
func NewInstallTokenAPI(store InstallTokenStore, log *zap.Logger) *InstallTokenAPI {
	if log == nil {
		log = zap.NewNop()
	}
	return &InstallTokenAPI{store: store, log: log, now: time.Now}
}

// WithAuthorizer sets the authorizer the ceiling is checked against.
func (a *InstallTokenAPI) WithAuthorizer(authz Authorizer) *InstallTokenAPI {
	a.authorizer = authz
	return a
}

// WithAudit sets the recorder of install token create and revoke events.
func (a *InstallTokenAPI) WithAudit(au InstallTokenAuditor) *InstallTokenAPI {
	a.audit = au
	return a
}

// List is GET /api/v1/admin/tokens.
func (a *InstallTokenAPI) List(ctx context.Context, _ *struct{}) (*ListInstallTokensOutput, error) {
	if _, err := signedIn(ctx); err != nil {
		return nil, err
	}
	rows, err := a.store.ListInstallTokens(ctx)
	if err != nil {
		return nil, a.internal(ctx, "list install tokens", err)
	}
	now := a.now()
	out := &ListInstallTokensOutput{}
	out.Body.Tokens = make([]InstallToken, 0, len(rows))
	for _, r := range rows {
		out.Body.Tokens = append(out.Body.Tokens, installTokenOut(sqlc.ProjectToken{
			ID: r.ID, Scope: string(db.TokenScopeInstall), Name: r.Name, Role: r.Role, Permissions: r.Permissions, CreatedBy: r.CreatedBy,
			CreatedAt: r.CreatedAt, LastUsedAt: r.LastUsedAt, ExpiresAt: r.ExpiresAt, RevokedAt: r.RevokedAt, RotatedAt: r.RotatedAt,
		}, now))
	}
	return out, nil
}

// Create is POST /api/v1/admin/tokens, answered 201 with the token and its
// secret, once. The set must be within what the caller holds (403), and an
// expiry that is missing, not in the future or more than 365 days away, a
// role, an empty set or a permission outside the install allow-list is 422.
// A name the install already has is 409.
func (a *InstallTokenAPI) Create(ctx context.Context, in *CreateInstallTokenInput) (*InstallTokenCreatedOutput, error) {
	s, err := signedIn(ctx)
	if err != nil {
		return nil, err
	}
	return a.create(ctx, s.UserID, in)
}

// create is Create for a creator already known to be a signed-in user.
func (a *InstallTokenAPI) create(ctx context.Context, creator string, in *CreateInstallTokenInput) (*InstallTokenCreatedOutput, error) {
	perms := in.Body.Permissions
	if err := a.checkCeiling(creator, perms); err != nil {
		return nil, err
	}
	now := a.now()
	// The role is always empty: db.MintTokenWith makes the token Custom, and
	// an install token takes no role.
	secret, row, err := db.MintTokenWith(ctx, a.store, db.InstallTokenTarget(), in.Body.Name, "", perms, creator, in.Body.ExpiresAt, now)
	switch {
	case errors.Is(err, db.ErrProjectTokenName), errors.Is(err, db.ErrProjectTokenExpiry), errors.Is(err, db.ErrTokenExpiryRequired),
		errors.Is(err, db.ErrTokenExpiryTooFar), errors.Is(err, db.ErrProjectTokenPermission), errors.Is(err, db.ErrInstallTokenRole):
		return nil, huma.Error422UnprocessableEntity(err.Error())
	case err != nil:
		return nil, a.writeError(ctx, err)
	}
	a.record(ctx, InstallTokenAuditEvent{Action: "create", Actor: creator, Name: row.Name, Role: row.Role})
	out := &InstallTokenCreatedOutput{}
	out.Body.Token = installTokenOut(row, now)
	out.Body.Secret = secret
	a.log.Info("install token created",
		zap.String("request_id", RequestIDFromContext(ctx)), zap.String("token", uuidString(row.ID)),
		zap.String("role", row.Role), zap.Strings("permissions", row.Permissions), zap.String("by", creator))
	return out, nil
}

// checkCeiling refuses a set that holds more than its creator does, globally
// (the install scope's own domain). The set is validated first, so a name no
// install token may hold is 422 whatever the creator holds. It is made once,
// at mint: the token keeps its set if the creator later loses a right.
func (a *InstallTokenAPI) checkCeiling(creator string, perms []string) error {
	missing, err := TokenCeilingMissing(a.authorizer, creator, db.InstallTokenTarget(), pgtype.UUID{}, perms)
	switch {
	case errors.Is(err, errNoCeilingAuthorizer):
		return huma.Error403Forbidden("this server cannot check what you hold, so it will not mint an install token")
	case errors.Is(err, db.ErrProjectTokenPermission):
		return huma.Error422UnprocessableEntity(err.Error())
	case err != nil:
		return huma.Error500InternalServerError("the permission check failed; try again")
	}
	if missing != "" {
		return huma.Error403Forbidden("you do not hold " + missing + ", so you cannot give it to a token")
	}
	return nil
}

// Revoke is DELETE /api/v1/admin/tokens/{tokenID}: it sets revoked_at and
// answers 204. The row is kept, so the name stays taken and what the token
// created still names it. Revoking a revoked token answers 204 again, keeps
// its first revoked_at and writes no second audit row; a token the install
// does not have, one of a project or an organization included, is 404.
func (a *InstallTokenAPI) Revoke(ctx context.Context, in *RevokeInstallTokenInput) (*struct{}, error) {
	s, err := signedIn(ctx)
	if err != nil {
		return nil, err
	}
	var id pgtype.UUID
	if err := id.Scan(in.TokenID); err != nil || !id.Valid {
		return nil, errNoSuchToken()
	}
	tok, err := a.store.GetInstallToken(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchToken()
	} else if err != nil {
		return nil, a.internal(ctx, "read install token", err)
	}
	n, err := a.store.RevokeInstallToken(ctx, id)
	if err != nil {
		return nil, a.internal(ctx, "revoke install token", err)
	}
	if n == 0 {
		// Already revoked, or revoked a moment ago by someone else.
		return nil, nil
	}
	a.record(ctx, InstallTokenAuditEvent{Action: "revoke", Actor: s.UserID, Name: tok.Name, Role: tok.Role})
	a.log.Info("install token revoked",
		zap.String("request_id", RequestIDFromContext(ctx)), zap.String("token", uuidString(id)), zap.String("by", s.UserID))
	return nil, nil
}

// RotateInstallTokenInput names one install token to rotate.
type RotateInstallTokenInput struct {
	TokenID string `path:"tokenID" format:"uuid" doc:"Token id."`
}

// InstallTokenRotatedOutput is the response of POST /api/v1/admin/tokens/{tokenID}/rotate.
type InstallTokenRotatedOutput struct {
	// Status is the success status Register applies (Operation.DefaultStatus).
	Status int
	Body   struct {
		Token    InstallToken `json:"token" doc:"The replacement: the old token's permissions, named <name>-2 (or the first free <name>-N), expiring after the same lifetime (at most 365 days)."`
		Secret   string       `json:"secret" doc:"The replacement's secret, hgo_ and 43 characters. Shown only in this answer: it is not stored and cannot be read again."`
		Previous InstallToken `json:"previous" doc:"The rotated token, with its new expires_at: the earlier of now plus 24 hours and its own expiry. It works until then."`
	}
}

// Rotate is POST /api/v1/admin/tokens/{tokenID}/rotate (IMM-2842,
// tokenrotate.go). The replacement and the old token's grace expiry are one
// transaction (with WithPool); the audit row (action rotate) is recorded after
// it, like a create's and a revoke's. A token that is not an install token is
// 404, a revoked one 409. The set is checked against what the rotating Admin
// holds, like a mint.
func (a *InstallTokenAPI) Rotate(ctx context.Context, in *RotateInstallTokenInput) (*InstallTokenRotatedOutput, error) {
	s, err := signedIn(ctx)
	if err != nil {
		return nil, err
	}
	// Rotating mints one token and ends another, so it needs the right to
	// create and the right to delete. The route's guard asks for Create; this
	// asks for both, so a route whose permission changed still holds.
	for _, verb := range []Verb{Create, Delete} {
		if held, err := a.holds(s.UserID, verb); err != nil {
			return nil, huma.Error500InternalServerError("the permission check failed; try again")
		} else if !held {
			return nil, huma.Error403Forbidden("rotating an install token needs InstallTokens: Create and InstallTokens: Delete")
		}
	}
	var id pgtype.UUID
	if err := id.Scan(in.TokenID); err != nil || !id.Valid {
		return nil, errNoSuchToken()
	}
	inTx := a.inTx
	if inTx == nil {
		inTx = func(ctx context.Context, fn func(InstallTokenStore) error) error { return fn(a.store) }
	}
	var r *rotation
	err = inTx(ctx, func(q InstallTokenStore) error {
		var err error
		r, err = rotateToken(ctx, q, db.InstallTokenTarget(), id, s.UserID, a.now(), func(old sqlc.GetTokenForRotationRow) error {
			return a.checkCeiling(s.UserID, old.Permissions)
		})
		return err
	})
	switch {
	case errors.Is(err, db.ErrProjectTokenName):
		return nil, huma.Error422UnprocessableEntity("the replacement's name would be too long: " + err.Error())
	case errors.Is(err, db.ErrProjectTokenExpiry), errors.Is(err, db.ErrTokenExpiryRequired), errors.Is(err, db.ErrTokenExpiryTooFar),
		errors.Is(err, db.ErrProjectTokenPermission), errors.Is(err, db.ErrInstallTokenRole):
		return nil, huma.Error422UnprocessableEntity(err.Error())
	case err != nil:
		var he huma.StatusError
		if errors.As(err, &he) {
			return nil, err
		}
		return nil, a.writeError(ctx, err)
	}
	a.record(ctx, InstallTokenAuditEvent{Action: "rotate", Actor: s.UserID, Name: r.Old.Name, Role: r.Old.Role, NewName: r.New.Name})
	now := a.now()
	out := &InstallTokenRotatedOutput{}
	out.Body.Token = installTokenOut(r.New, now)
	out.Body.Secret = r.Secret
	out.Body.Previous = installTokenOut(r.Old, now)
	a.log.Info("install token rotated",
		zap.String("request_id", RequestIDFromContext(ctx)), zap.String("token", uuidString(id)),
		zap.String("replacement", uuidString(r.New.ID)), zap.String("by", s.UserID))
	return out, nil
}

// holds reports whether user holds InstallTokens: verb globally. Without an
// authorizer it is false, so it fails closed.
func (a *InstallTokenAPI) holds(user string, verb Verb) (bool, error) {
	if a.authorizer == nil {
		return false, nil
	}
	return a.authorizer.Authorize(user, db.Scope{}, string(InstallTokens), string(verb))
}

// record writes an audit event if an auditor is set. The change has already
// been made, so a failure is logged, not turned into an error that would hide
// a minted secret nobody received.
func (a *InstallTokenAPI) record(ctx context.Context, e InstallTokenAuditEvent) {
	if a.audit == nil {
		return
	}
	if err := a.audit.RecordInstallToken(ctx, e); err != nil {
		a.log.Error("install token audit row not written",
			zap.String("request_id", RequestIDFromContext(ctx)), zap.String("action", e.Action), zap.String("name", e.Name), zap.Error(err))
	}
}

// installTokenOut renders a stored token, with its status at now. The
// secret's hash is never copied out.
func installTokenOut(t sqlc.ProjectToken, now time.Time) InstallToken {
	out := InstallToken{
		ID:          uuidString(t.ID),
		Name:        t.Name,
		Role:        t.Role,
		Permissions: append([]string{}, t.Permissions...),
		Status:      ProjectTokenActive,
		CreatedBy:   t.CreatedBy,
		CreatedAt:   t.CreatedAt.Time,
		LastUsedAt:  timePtr(t.LastUsedAt),
		RevokedAt:   timePtr(t.RevokedAt),
		RotatedAt:   timePtr(t.RotatedAt),
	}
	if t.ExpiresAt.Valid {
		out.ExpiresAt = t.ExpiresAt.Time
	}
	if ok, reason := db.ProjectTokenUsable(t, now); !ok {
		out.Status = reason
	}
	return out
}

// writeError maps a name the install already has to 409 and anything else to
// internal.
func (a *InstallTokenAPI) writeError(ctx context.Context, err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch {
		case pgErr.Code == "23505" && strings.Contains(pgErr.ConstraintName, "name"):
			return huma.Error409Conflict("the install already has a token with that name, revoked tokens included")
		case pgErr.Code == "23514":
			return huma.Error422UnprocessableEntity("name, permissions or expiry is not valid")
		}
	}
	return a.internal(ctx, "create install token", err)
}

// internal logs err and returns a generic 500. A token write's error never
// quotes the secret: only its hash was sent.
func (a *InstallTokenAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the token store failed; try again")
}
