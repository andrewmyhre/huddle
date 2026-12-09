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

// The personal token management API (IMM-2871): a signed-in user mints, lists,
// rotates and revokes the API tokens that act as them (personal.go says what a
// personal token reaches). Every route is Authenticated and lists only the
// caller's own tokens, so another user's id is a 404. A project, organization
// or install token is refused by the guard (these routes are not in
// signedInOrTokenRoutes), and a personal token by signedInPerson, so a token
// can never mint or rotate a token.
//
// Rules, from the owner's decisions on IMM-2871: the scopes are chosen at
// creation from the personal scopes (db.PersonalTokenScopes); expiry is always set, 30 days
// when the request names none and at most 365 days; the secret is in exactly
// one answer; only its hash is stored. Every insert goes through
// db.MintTokenWith, which owns those bounds. Create, rotate and revoke are
// written to the api log under the user, as every use of the token is.

// PersonalTokenStore is what the personal token routes read and write
// (*sqlc.Queries in production). CreateProjectToken is the insert
// db.MintTokenWith makes.
type PersonalTokenStore interface {
	tokenRotateQueries
	ListUserTokens(ctx context.Context, createdBy string) ([]sqlc.ListUserTokensRow, error)
	GetUserToken(ctx context.Context, arg sqlc.GetUserTokenParams) (sqlc.GetUserTokenRow, error)
	RevokeUserToken(ctx context.Context, arg sqlc.RevokeUserTokenParams) (int64, error)
}

var _ PersonalTokenStore = (*sqlc.Queries)(nil)

// PersonalTokenOut is a personal token as the management API shows it: never
// its secret or the secret's hash.
type PersonalTokenOut struct {
	ID         string     `json:"id" format:"uuid"`
	Name       string     `json:"name" doc:"Unique among your tokens, revoked ones included."`
	Scopes     []string   `json:"scopes" nullable:"false" doc:"What the token may do as you: read_sessions, send_messages, manage_workflows, run_workflows. Chosen when it was created and never changed."`
	Status     string     `json:"status" enum:"active,expired,revoked" doc:"revoked once revoked (whatever its expiry), expired once expires_at has passed, active otherwise."`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at" doc:"Its last authenticated request, recorded at most once a minute. Null if never used."`
	ExpiresAt  time.Time  `json:"expires_at" doc:"Always set, at most 365 days after it was minted."`
	RevokedAt  *time.Time `json:"revoked_at" doc:"Null until revoked."`
	RotatedAt  *time.Time `json:"rotated_at" doc:"When the token was rotated (its replacement was minted and it entered its 24 hour grace), null if never. A token is rotated once."`
}

// ListPersonalTokensOutput is the response of GET /api/v1/me/tokens.
type ListPersonalTokensOutput struct {
	Body struct {
		Tokens []PersonalTokenOut `json:"tokens" nullable:"false" doc:"Your tokens, newest first, revoked and expired ones included. Never a secret."`
	}
}

// CreatePersonalTokenInput is the request of POST /api/v1/me/tokens.
type CreatePersonalTokenInput struct {
	Body struct {
		// The name pattern is the migration's CHECK expression.
		Name      string     `json:"name" minLength:"1" maxLength:"64" pattern:"^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$" doc:"1-64 lowercase letters, digits, '.', '_' or '-', starting and ending with a letter or digit. Unique among your tokens, revoked ones included."`
		Scopes    []string   `json:"scopes" minItems:"1" enum:"read_sessions,send_messages,manage_workflows,run_workflows" doc:"read_sessions: the session and activity lists, sessions, events, messages, attachments and the files a session shows. send_messages: post a message or prompt to a session. manage_workflows: list, read, create, change and delete an organization's workflows, their steps, links and inputs. run_workflows: list a project's workflows, start and cancel runs, and list and read them. Each call is still decided by your own role. Either way the token reaches only what you can see, and never an admin, token or settings route."`
		ExpiresAt *time.Time `json:"expires_at,omitempty" required:"false" doc:"When the token stops working. Defaults to 30 days from now; must be in the future and at most 365 days from now (422 otherwise)."`
	}
}

// PersonalTokenCreatedOutput is the response of POST /api/v1/me/tokens.
type PersonalTokenCreatedOutput struct {
	// Status is the success status Register applies (Operation.DefaultStatus).
	Status int
	Body   struct {
		Token  PersonalTokenOut `json:"token"`
		Secret string           `json:"secret" doc:"The token's secret, hgo_ and 43 characters. Shown only in this answer: it is not stored and cannot be read again. Send it as Authorization: Bearer <secret>."`
	}
}

// PersonalTokenInput names one personal token.
type PersonalTokenInput struct {
	TokenID string `path:"tokenID" format:"uuid" doc:"Token id."`
}

// PersonalTokenRotatedOutput is the response of POST /api/v1/me/tokens/{tokenID}/rotate.
type PersonalTokenRotatedOutput struct {
	// Status is the success status Register applies (Operation.DefaultStatus).
	Status int
	Body   struct {
		Token    PersonalTokenOut `json:"token" doc:"The replacement: the old token's scopes, named <name>-2 (or the first free <name>-N), expiring after the same lifetime (at most 365 days)."`
		Secret   string           `json:"secret" doc:"The replacement's secret. Shown only in this answer."`
		Previous PersonalTokenOut `json:"previous" doc:"The rotated token, with its new expires_at: the earlier of now plus 24 hours and its own expiry. It works until then."`
	}
}

// PersonalTokenAPI serves the personal token management routes.
type PersonalTokenAPI struct {
	store PersonalTokenStore
	log   *zap.Logger
	now   func() time.Time
	// inTx runs fn in one transaction, committed only when fn returns nil:
	// what makes a rotation atomic. Nil (a fake store, or a server wired
	// without a pool) runs fn on the store itself.
	inTx func(ctx context.Context, fn func(PersonalTokenStore) error) error
}

// WithPool makes a rotation a transaction over pool.
func (a *PersonalTokenAPI) WithPool(pool *pgxpool.Pool) *PersonalTokenAPI {
	a.inTx = func(ctx context.Context, fn func(PersonalTokenStore) error) error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return fn(sqlc.New(tx)) })
	}
	return a
}

// NewPersonalTokenAPI returns the personal token handlers. store is used only
// when a handler runs, so the OpenAPI command passes nil.
func NewPersonalTokenAPI(store PersonalTokenStore, log *zap.Logger) *PersonalTokenAPI {
	if log == nil {
		log = zap.NewNop()
	}
	return &PersonalTokenAPI{store: store, log: log, now: time.Now}
}

// errPersonalCaller is the 403 for a caller that is not a person signed in
// with a session: any token, a personal one included.
func errPersonalCaller() error {
	return huma.Error403Forbidden("only a signed-in user can manage personal tokens: a token cannot")
}

// signedInPerson is the signed-in user, never a token acting as one.
func signedInPerson(ctx context.Context) (*Session, error) {
	if _, ok := PersonalTokenFromContext(ctx); ok {
		return nil, errPersonalCaller()
	}
	if _, ok := TokenFromContext(ctx); ok {
		return nil, errPersonalCaller()
	}
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, errPersonalCaller()
	}
	return s, nil
}

// List is GET /api/v1/me/tokens.
func (a *PersonalTokenAPI) List(ctx context.Context, _ *struct{}) (*ListPersonalTokensOutput, error) {
	s, err := signedInPerson(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := a.store.ListUserTokens(ctx, s.UserID)
	if err != nil {
		return nil, a.internal(ctx, "list personal tokens", err)
	}
	now := a.now()
	out := &ListPersonalTokensOutput{}
	out.Body.Tokens = make([]PersonalTokenOut, 0, len(rows))
	for _, r := range rows {
		out.Body.Tokens = append(out.Body.Tokens, personalTokenOut(sqlc.ProjectToken{
			ID: r.ID, Scope: string(db.TokenScopeUser), Name: r.Name, Role: r.Role, Permissions: r.Permissions, CreatedBy: r.CreatedBy,
			CreatedAt: r.CreatedAt, LastUsedAt: r.LastUsedAt, ExpiresAt: r.ExpiresAt, RevokedAt: r.RevokedAt, RotatedAt: r.RotatedAt,
		}, now))
	}
	return out, nil
}

// Create is POST /api/v1/me/tokens, answered 201 with the token and its
// secret, once. A scope outside the two, an empty set, or an expiry that is
// not in the future or is more than 365 days away is 422; a name the user
// already has is 409.
func (a *PersonalTokenAPI) Create(ctx context.Context, in *CreatePersonalTokenInput) (*PersonalTokenCreatedOutput, error) {
	s, err := signedInPerson(ctx)
	if err != nil {
		return nil, err
	}
	now := a.now()
	expires := now.Add(db.PersonalTokenDefaultLifetime)
	if in.Body.ExpiresAt != nil {
		expires = *in.Body.ExpiresAt
	}
	// The role is always empty: db.MintTokenWith makes the token Custom, and
	// a personal token takes no role.
	secret, row, err := db.MintTokenWith(ctx, a.store, db.UserTokenTarget(s.UserID), in.Body.Name, "", in.Body.Scopes, s.UserID, expires, now)
	if err != nil {
		return nil, a.mintError(ctx, err)
	}
	out := &PersonalTokenCreatedOutput{}
	out.Body.Token = personalTokenOut(row, now)
	out.Body.Secret = secret
	a.log.Info("personal token created",
		zap.String("request_id", RequestIDFromContext(ctx)), zap.String("token", uuidString(row.ID)), zap.String("token_name", row.Name),
		zap.Strings("scopes", row.Permissions), zap.Time("expires_at", row.ExpiresAt.Time), zap.String("user", s.UserID))
	return out, nil
}

// Revoke is DELETE /api/v1/me/tokens/{tokenID}: it sets revoked_at and
// answers 204. The row is kept, so the name stays taken. Revoking a revoked
// token answers 204 again and keeps its first revoked_at; a token that is not
// the caller's (another user's, or one of another scope) is 404.
func (a *PersonalTokenAPI) Revoke(ctx context.Context, in *PersonalTokenInput) (*struct{}, error) {
	s, err := signedInPerson(ctx)
	if err != nil {
		return nil, err
	}
	var id pgtype.UUID
	if err := id.Scan(in.TokenID); err != nil || !id.Valid {
		return nil, errNoSuchToken()
	}
	tok, err := a.store.GetUserToken(ctx, sqlc.GetUserTokenParams{ID: id, CreatedBy: s.UserID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchToken()
	} else if err != nil {
		return nil, a.internal(ctx, "read personal token", err)
	}
	n, err := a.store.RevokeUserToken(ctx, sqlc.RevokeUserTokenParams{ID: id, CreatedBy: s.UserID})
	if err != nil {
		return nil, a.internal(ctx, "revoke personal token", err)
	}
	if n == 0 {
		return nil, nil
	}
	a.log.Info("personal token revoked",
		zap.String("request_id", RequestIDFromContext(ctx)), zap.String("token", uuidString(id)), zap.String("token_name", tok.Name), zap.String("user", s.UserID))
	return nil, nil
}

// Rotate is POST /api/v1/me/tokens/{tokenID}/rotate (IMM-2842, tokenrotate.go):
// the replacement and the old token's 24 hour grace are one transaction (with
// WithPool). A token that is not the caller's is 404, a revoked or already
// rotated one 409.
func (a *PersonalTokenAPI) Rotate(ctx context.Context, in *PersonalTokenInput) (*PersonalTokenRotatedOutput, error) {
	s, err := signedInPerson(ctx)
	if err != nil {
		return nil, err
	}
	var id pgtype.UUID
	if err := id.Scan(in.TokenID); err != nil || !id.Valid {
		return nil, errNoSuchToken()
	}
	inTx := a.inTx
	if inTx == nil {
		inTx = func(ctx context.Context, fn func(PersonalTokenStore) error) error { return fn(a.store) }
	}
	var r *rotation
	err = inTx(ctx, func(q PersonalTokenStore) error {
		var err error
		r, err = rotateToken(ctx, q, db.UserTokenTarget(s.UserID), id, s.UserID, a.now(), nil)
		return err
	})
	if err != nil {
		var he huma.StatusError
		if errors.As(err, &he) {
			return nil, err
		}
		return nil, a.mintError(ctx, err)
	}
	now := a.now()
	out := &PersonalTokenRotatedOutput{}
	out.Body.Token = personalTokenOut(r.New, now)
	out.Body.Secret = r.Secret
	out.Body.Previous = personalTokenOut(r.Old, now)
	a.log.Info("personal token rotated",
		zap.String("request_id", RequestIDFromContext(ctx)), zap.String("token", uuidString(id)), zap.String("token_name", r.Old.Name),
		zap.String("replacement", uuidString(r.New.ID)), zap.String("user", s.UserID))
	return out, nil
}

// personalTokenOut renders a stored token, with its status at now. The
// secret's hash is never copied out.
func personalTokenOut(t sqlc.ProjectToken, now time.Time) PersonalTokenOut {
	out := PersonalTokenOut{
		ID:         uuidString(t.ID),
		Name:       t.Name,
		Scopes:     append([]string{}, t.Permissions...),
		Status:     ProjectTokenActive,
		CreatedAt:  t.CreatedAt.Time,
		LastUsedAt: timePtr(t.LastUsedAt),
		RevokedAt:  timePtr(t.RevokedAt),
		RotatedAt:  timePtr(t.RotatedAt),
	}
	if t.ExpiresAt.Valid {
		out.ExpiresAt = t.ExpiresAt.Time
	}
	if ok, reason := db.ProjectTokenUsable(t, now); !ok {
		out.Status = reason
	}
	return out
}

// mintError maps what db.MintTokenWith and a rotation refuse to a status: a
// name, expiry or scope it does not accept is 422, a name the user already has
// 409, anything else internal.
func (a *PersonalTokenAPI) mintError(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, db.ErrProjectTokenName), errors.Is(err, db.ErrProjectTokenExpiry), errors.Is(err, db.ErrPersonalTokenExpiryRequired),
		errors.Is(err, db.ErrPersonalTokenExpiryTooFar), errors.Is(err, db.ErrProjectTokenPermission):
		return huma.Error422UnprocessableEntity(err.Error())
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch {
		case pgErr.Code == "23505" && strings.Contains(pgErr.ConstraintName, "name"):
			return huma.Error409Conflict("you already have a token with that name, revoked tokens included")
		case pgErr.Code == "23514":
			return huma.Error422UnprocessableEntity("name, scopes or expiry is not valid")
		}
	}
	return a.internal(ctx, "write personal token", err)
}

// internal logs err and returns a generic 500. A token write's error never
// quotes the secret: only its hash was sent.
func (a *PersonalTokenAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the token store failed; try again")
}
