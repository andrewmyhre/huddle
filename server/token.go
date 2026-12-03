package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	coreserver "github.com/andrewmyhre/go-web-base/core/server"
	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Project tokens (IMM-2149) let a non-browser client call the API with
// `Authorization: Bearer hgo_...` instead of the huddle_session cookie. A
// token is a principal of its own, never a Session: it holds the Agent
// Client role in its one project, and the guard refuses it anywhere else
// (checkToken). Handlers that need a signed-in user (SessionFromContext)
// therefore never see a token as one.
//
// CSRF: a request that carries an Authorization header is authenticated by
// that header alone. The session cookie is not resolved for it at all, so
// the header can never add to, or borrow, a browser session's authority,
// and a cross-site page cannot set the header without a CORS preflight,
// which this API does not answer. The secret is read only from the header,
// never from a cookie, a query parameter or a body, so a browser never
// sends it on its own.

// projectTokenTouchEvery is how stale last_used_at may get before a use
// writes it again.
const projectTokenTouchEvery = time.Minute

// TokenStore looks project tokens up by the SHA-256 of their secret and
// records their use. *sqlc.Queries implements it; GetProjectTokenBySecret
// returns pgx.ErrNoRows for a hash no token has.
type TokenStore interface {
	GetProjectTokenBySecret(ctx context.Context, secretSha256 []byte) (sqlc.ProjectToken, error)
	TouchProjectToken(ctx context.Context, id pgtype.UUID) (int64, error)
}

var _ TokenStore = (*sqlc.Queries)(nil)

// RoleAuthorizer decides whether a role itself grants a permission, from
// the role definitions. A project token is authorized through it: the
// token's row is its binding, and the guard checks the project.
type RoleAuthorizer interface {
	AuthorizeRole(role, object, action string) (bool, error)
}

// AuthorizeRole implements RoleAuthorizer with db.AuthorizeRole.
func (a CasbinAuthorizer) AuthorizeRole(role, object, action string) (bool, error) {
	return db.AuthorizeRole(a.Enforcer, role, object, action)
}

// Token is the project token a request authenticated with.
type Token struct {
	ID string
	// Scope is where the token applies (IMM-2837): db.TokenScopeProject is
	// one project (ProjectID), an organization token names OrganizationID and
	// an install token neither. The column is NOT NULL and CHECKed, so any
	// other value is no token and checkToken refuses it (IMM-2838).
	Scope          db.TokenScope
	ProjectID      string
	OrganizationID string
	Name           string
	Role           string
	// CreatedBy is the OIDC subject of the user who made the token. A token
	// whose creator is blocked is refused (IMM-2256).
	CreatedBy string
	// Permissions is a custom token's own set, "Resource: Verb" (IMM-2468);
	// nil for a token holding a fixed role.
	Permissions []string
}

// Allows reports whether the token holds object with action: for a custom
// token (role db.CustomTokenRole) exactly its own stored set and nothing a
// role defines, otherwise its role's p rules through roles. A custom token
// whose set is empty holds nothing (the table's CHECK keeps one from
// existing), and a nil roles refuses a fixed-role token.
func (t *Token) Allows(roles RoleAuthorizer, object, action string) (bool, error) {
	if t.Role == db.CustomTokenRole {
		return slices.Contains(t.Permissions, object+": "+action), nil
	}
	if roles == nil {
		return false, nil
	}
	return roles.AuthorizeRole(t.Role, object, action)
}

// Subject names the token in rbac and access log lines: token:<id>, unique
// across every project.
func (t *Token) Subject() string { return db.TokenSubjectPrefix + t.ID }

// Actor is what the token's sessions and messages record as
// created_by: token:<name> for a project token, unique in its project,
// token:org:<organization id>:<name> for an organization token (two
// organizations may share a name) and token:install:<name> for an install one.
func (t *Token) Actor() string { return db.TokenActor(t.Scope, t.OrganizationID, t.Name) }

type (
	tokenKey         struct{}
	bearerKey        struct{}
	tokenErrorKey    struct{}
	bearerRefusedKey struct{}
)

// TokenFromContext returns the project token the request authenticated
// with, if it presented a valid one.
func TokenFromContext(ctx context.Context) (*Token, bool) {
	t, ok := ctx.Value(tokenKey{}).(*Token)
	return t, ok && t != nil
}

// noteRequestToken puts the token on the request context and records its
// subject for the access log.
func noteRequestToken(ctx context.Context, t *Token) context.Context {
	coreserver.NoteRequestUser(ctx, t.Subject())
	return context.WithValue(ctx, tokenKey{}, t)
}

// readOnlyAuthKey marks a request that only re-checks credentials already in
// use (an open event stream's heartbeat, IMM-2407): it must not record a use.
// Sessions need no such flag: core's session middleware only reads the store
// (redis.Store.Get is a plain GET, with no EXPIRE or sliding expiry). A
// token's expires_at is fixed, and only last_used_at is written, so a stream
// would otherwise show the token as used every minute for as long as it is open.
type readOnlyAuthKey struct{}

func noteReadOnlyAuth(ctx context.Context) context.Context {
	return context.WithValue(ctx, readOnlyAuthKey{}, true)
}

func readOnlyAuth(ctx context.Context) bool {
	v, _ := ctx.Value(readOnlyAuthKey{}).(bool)
	return v
}

// bearerPresented reports whether the request carried an Authorization
// header, valid or not. The guard and SessionFromContext ignore the cookie
// session of such a request.
func bearerPresented(ctx context.Context) bool {
	v, _ := ctx.Value(bearerKey{}).(bool)
	return v
}

func tokenLookupFailed(ctx context.Context) bool {
	v, _ := ctx.Value(tokenErrorKey{}).(bool)
	return v
}

func bearerRefused(ctx context.Context) bool {
	v, _ := ctx.Value(bearerRefusedKey{}).(bool)
	return v
}

// actorFromContext is who a request acts as, for a created_by: a signed-in
// user's OIDC subject, or token:<name> for a project token.
func actorFromContext(ctx context.Context) (string, bool) {
	if t, ok := TokenFromContext(ctx); ok {
		return t.Actor(), true
	}
	if s, ok := SessionFromContext(ctx); ok {
		return s.UserID, true
	}
	return "", false
}

// refuseToken is the 403 a handler gives a token caller of a route that is
// for people: the guard may let a token of a wide scope through to it (an
// organization token holding Projects: Read passes every project read of its
// organization), so the handler says no itself, in the words of the other
// project-token refusals. It returns nil for anyone else.
func refuseToken(ctx context.Context, what string) error {
	if t, ok := TokenFromContext(ctx); ok {
		return huma.Error403Forbidden(tokenArticle(t) + " cannot " + what)
	}
	return nil
}

// bearerSecret returns the secret of an `Authorization: Bearer <secret>`
// header, or "" for anything else: no header, two headers, another scheme
// or no secret. The scheme is case-insensitive (RFC 9110).
func bearerSecret(h http.Header) string {
	values := h.Values("Authorization")
	if len(values) != 1 {
		return ""
	}
	scheme, secret, ok := strings.Cut(values[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return secret
}

// bearerMiddleware resolves `Authorization: Bearer hgo_...` to a Token on
// the request context. It is core's Middleware, which runs after core's
// session middleware, so the cookie of a request that carries an
// Authorization header may already have been resolved. The request is
// marked, and the guard and SessionFromContext then ignore that session (and
// a failure to read it): the header is the request's only credential. A
// malformed, unknown, revoked or expired token marks the request refused,
// and the guard answers 401 on every route that is not Public; a store
// failure marks it so the guard answers 503. A nil store refuses every
// token. The secret is never logged.
//
// A token used more than projectTokenTouchEvery after its last recorded
// use has last_used_at written; a failure there is logged, not fatal.
func bearerMiddleware(tokens TokenStore, now func() time.Time, log *zap.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, ok := r.Header["Authorization"]; !ok {
				next.ServeHTTP(w, r)
				return
			}
			if r.Method == http.MethodPost && r.URL.Path == LogoutPath {
				// A request with an Authorization header (a project token,
				// IMM-2149) is authenticated by that header alone, so its
				// cookie is ignored here too: it answers 204 and neither
				// deletes the session nor touches the cookie. Core's
				// logout acts on the session cookie whatever else the
				// request carries, and under app.Options core registers it,
				// so this is where the request is stopped.
				w.WriteHeader(http.StatusNoContent)
				return
			}
			ctx := context.WithValue(r.Context(), bearerKey{}, true)
			// Core's session middleware has already logged the cookie's
			// user as this request's user_sub. The header is the only
			// credential here, so a refused or failed bearer must not be
			// logged under the cookie user: clear it, and a valid token
			// sets its own subject below.
			coreserver.NoteRequestUser(ctx, "")
			refuse := func(reason string, fields ...zap.Field) {
				log.Info("bearer token refused", append([]zap.Field{
					zap.String("reason", reason),
					zap.String("request_id", RequestIDFromContext(ctx)),
				}, fields...)...)
				next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, bearerRefusedKey{}, true)))
			}
			secret := bearerSecret(r.Header)
			if !db.ValidProjectTokenShape(secret) {
				refuse("not a project token")
				return
			}
			if tokens == nil {
				refuse("this server has no project tokens")
				return
			}
			row, err := tokens.GetProjectTokenBySecret(ctx, db.HashProjectToken(secret))
			if errors.Is(err, pgx.ErrNoRows) {
				refuse("unknown token")
				return
			}
			if err != nil {
				log.Error("resolve project token", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
				next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, tokenErrorKey{}, true)))
				return
			}
			t := &Token{ID: uuidString(row.ID), Scope: db.TokenScope(row.Scope), ProjectID: uuidString(row.ProjectID), OrganizationID: uuidString(row.OrganizationID), Name: row.Name, Role: row.Role, CreatedBy: row.CreatedBy, Permissions: row.Permissions}
			at := now()
			if ok, why := db.ProjectTokenUsable(row, at); !ok {
				refuse(why, zap.String("token_id", t.ID))
				return
			}
			// A token never used has a zero last_used_at, ages before at.
			if at.Sub(row.LastUsedAt.Time) >= projectTokenTouchEvery && !readOnlyAuth(ctx) {
				if _, err := tokens.TouchProjectToken(ctx, row.ID); err != nil {
					log.Warn("record project token use", zap.String("request_id", RequestIDFromContext(ctx)),
						zap.String("token_id", t.ID), zap.Error(err))
				}
			}
			if t.Scope == db.TokenScopeUser {
				// A personal token (IMM-2871) is its user for the rest of the
				// request, narrowed by its scopes in the guard (personal.go).
				// It is never a Token, so no handler that treats a token as a
				// non-person ever sees it.
				next.ServeHTTP(w, r.WithContext(notePersonalToken(ctx, &PersonalToken{ID: t.ID, Name: t.Name, User: t.CreatedBy, Scopes: slices.Clone(t.Permissions)})))
				return
			}
			next.ServeHTTP(w, r.WithContext(noteRequestToken(ctx, t)))
		})
	}
}
