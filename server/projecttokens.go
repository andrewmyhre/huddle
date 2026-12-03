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

// The project token management API (IMM-2150): a project's admins create,
// list and revoke its tokens (docs/project-tokens.md). Every route is
// registered with the project settings permission (Projects: Patch in the
// project, cmd/huddle-go), which neither token role holds, so a token can
// never manage tokens. The handlers also refuse any caller that is not a
// signed-in user, so that holds even if a route's permission changed.
//
// The secret is in exactly one answer, the create's. The list never carries
// it or its hash (ListProjectTokens does not even select the hash), and no
// handler logs a request or response body.

// The statuses a token can be in, from db.ProjectTokenUsable.
const (
	ProjectTokenActive  = "active"
	ProjectTokenExpired = "expired"
	ProjectTokenRevoked = "revoked"
)

// ProjectToken is a project token as the management API shows it: never
// its secret or the secret's hash.
type ProjectToken struct {
	ID          string     `json:"id" format:"uuid"`
	Name        string     `json:"name" doc:"Unique in the project, revoked tokens included. What the token creates records created_by token:<name>."`
	Role        string     `json:"role" enum:"Agent Client,Project Agent Client,Project Files Writer,Custom" doc:"Agent Client reaches only the conversations the token started; Project Agent Client every conversation of the project; Project Files Writer reads, creates, replaces and moves the project's files, nothing else (it holds no Projects permission; the import tool); Custom holds exactly the permissions listed (IMM-2468)."`
	Permissions []string   `json:"permissions" nullable:"false" doc:"The permissions a Custom token holds, recorded when it was minted and never changed. Empty for a token holding a fixed role." `
	Status      string     `json:"status" enum:"active,expired,revoked" doc:"revoked once revoked (whatever its expiry), expired once expires_at has passed, active otherwise."`
	CreatedBy   string     `json:"created_by" doc:"The OIDC subject of the user who created it."`
	CreatedAt   time.Time  `json:"created_at"`
	LastUsedAt  *time.Time `json:"last_used_at" doc:"Its last authenticated request, recorded at most once a minute. Null if never used."`
	ExpiresAt   *time.Time `json:"expires_at" doc:"Null never expires."`
	RevokedAt   *time.Time `json:"revoked_at" doc:"Null until revoked."`
	RotatedAt   *time.Time `json:"rotated_at" doc:"When the token was rotated (its replacement was minted and it entered its grace), null if never. A token is rotated once."`
}

// ProjectTokensInput names a project's tokens.
type ProjectTokensInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
}

// ListProjectTokensOutput is the response of GET .../tokens.
type ListProjectTokensOutput struct {
	Body struct {
		Tokens []ProjectToken `json:"tokens" nullable:"false" doc:"Newest first, revoked and expired ones included. Never a secret."`
	}
}

// CreateProjectTokenInput is the request of POST .../tokens.
type CreateProjectTokenInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	Body      struct {
		// The name pattern is the migration's CHECK expression.
		Name        string     `json:"name" minLength:"1" maxLength:"64" pattern:"^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$" doc:"1-64 lowercase letters, digits, '.', '_' or '-', starting and ending with a letter or digit. Unique in the project, revoked tokens included."`
		Role        string     `json:"role,omitempty" required:"false" enum:"Agent Client,Project Agent Client,Project Files Writer" doc:"Default Agent Client: starts conversations and reaches only the ones it started. Project Agent Client reaches every conversation of the project; Project Files Writer reads, creates, replaces and moves the project's files, nothing else (it holds no Projects permission; the import tool)."`
		Permissions []string   `json:"permissions,omitempty" required:"false" enum:"AgentConversations: Read,AgentConversations: ReadOwn,AgentConversations: Create,AgentConversations: Patch,AgentConversations: Delete,AgentMessages: Read,AgentMessages: ReadOwn,AgentMessages: Create,AgentMessages: CreateOwn,AgentMessages: Patch,Requests: Read,Requests: ReadOwn,Requests: Patch,Requests: PatchOwn,ProjectFiles: Read,ProjectFiles: Create,ProjectFiles: Patch,ProjectFiles: Delete" doc:"Give the token exactly these permissions instead of a role (send this or role, not both). Each must be one the creator holds in this project (403 otherwise), and none of Secrets, egress, role bindings, Projects or anything organization-wide can be given (422). A later loss of the creator's own rights does not narrow the token." `
		ExpiresAt   *time.Time `json:"expires_at,omitempty" required:"false" doc:"Omit for a token that never expires. Must be in the future."`
	}
}

// ProjectTokenCreatedOutput is the response of POST .../tokens.
type ProjectTokenCreatedOutput struct {
	// Status is the success status Register applies (Operation.DefaultStatus).
	Status int
	Body   struct {
		Token  ProjectToken `json:"token"`
		Secret string       `json:"secret" doc:"The token's secret, hgo_ and 43 characters. Shown only in this answer: it is not stored and cannot be read again. Send it as Authorization: Bearer <secret>."`
	}
}

// RevokeProjectTokenInput names one token of a project.
type RevokeProjectTokenInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	TokenID   string `path:"tokenID" format:"uuid" doc:"Token id."`
}

// projectTokenTx is a write's transaction: the token's change and its audit
// row (project_audit_events, kind token, IMM-2839) are written together or
// not at all.
type projectTokenTx interface {
	tokenRotateQueries
	GetProjectTokenInProject(ctx context.Context, arg sqlc.GetProjectTokenInProjectParams) (sqlc.GetProjectTokenInProjectRow, error)
	RevokeProjectToken(ctx context.Context, arg sqlc.RevokeProjectTokenParams) (int64, error)
	InsertProjectAuditEvent(ctx context.Context, arg sqlc.InsertProjectAuditEventParams) error
}

// ProjectTokenAPI serves the project token management routes over Postgres.
type ProjectTokenAPI struct {
	pool *pgxpool.Pool
	log  *zap.Logger
	now  func() time.Time
	// inTx runs fn in one transaction, committed only when fn returns nil.
	// Postgres in production; a test sets a fake.
	inTx func(ctx context.Context, fn func(projectTokenTx) error) error
	// authorizer decides the ceiling of a custom permission set: what the
	// creator holds in the project (IMM-2468). Without one, a custom token
	// is refused (403), so the ceiling fails closed.
	authorizer Authorizer
	// getProject reads a project for the ceiling check; Postgres in
	// production, a test sets a fake.
	getProject func(ctx context.Context, id pgtype.UUID) (sqlc.Project, error)
}

// WithAuthorizer sets the authorizer the ceiling of a custom permission set
// is checked against.
func (a *ProjectTokenAPI) WithAuthorizer(authz Authorizer) *ProjectTokenAPI {
	a.authorizer = authz
	return a
}

// NewProjectTokenAPI returns the token management handlers. pool is used
// only when a handler runs, so the OpenAPI command passes nil.
func NewProjectTokenAPI(pool *pgxpool.Pool, log *zap.Logger) *ProjectTokenAPI {
	if log == nil {
		log = zap.NewNop()
	}
	a := &ProjectTokenAPI{pool: pool, log: log, now: time.Now}
	if pool != nil {
		a.inTx = func(ctx context.Context, fn func(projectTokenTx) error) error {
			return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return fn(sqlc.New(tx)) })
		}
	}
	return a
}

// errTokenCaller refuses a caller that is not a signed-in user. The guard
// already refuses a project token on these routes (neither token role has
// Projects: Patch); this keeps it so if a route's permission ever changes.
func errTokenCaller() error {
	return huma.Error403Forbidden("only a signed-in user can manage project tokens")
}

func errNoSuchToken() error { return huma.Error404NotFound("no such token") }

// signedIn is the caller's session, or the 403 for anyone else. A token is
// never a Session, and a request with an Authorization header never has
// one (bearerMiddleware), so this refuses every token.
func signedIn(ctx context.Context) (*Session, error) {
	// Token management is for people: a personal token (IMM-2871) is its
	// user's session to every other handler, but never to these (the guard
	// refuses it on their routes first; this is the second lock).
	if _, ok := PersonalTokenFromContext(ctx); ok {
		return nil, errTokenCaller()
	}
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, errTokenCaller()
	}
	return s, nil
}

// List is GET /api/v1/projects/{projectID}/tokens. An unknown project is 404.
func (a *ProjectTokenAPI) List(ctx context.Context, in *ProjectTokensInput) (*ListProjectTokensOutput, error) {
	if _, err := signedIn(ctx); err != nil {
		return nil, err
	}
	id, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	q := sqlc.New(a.pool)
	if _, err := q.GetProject(ctx, id); errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchProject()
	} else if err != nil {
		return nil, a.internal(ctx, "read project", err)
	}
	rows, err := q.ListProjectTokens(ctx, id)
	if err != nil {
		return nil, a.internal(ctx, "list project tokens", err)
	}
	now := a.now()
	out := &ListProjectTokensOutput{}
	out.Body.Tokens = make([]ProjectToken, 0, len(rows))
	for _, r := range rows {
		out.Body.Tokens = append(out.Body.Tokens, projectTokenOut(sqlc.ProjectToken{
			ID: r.ID, ProjectID: r.ProjectID, Name: r.Name, Role: r.Role, Permissions: r.Permissions, CreatedBy: r.CreatedBy,
			CreatedAt: r.CreatedAt, LastUsedAt: r.LastUsedAt, ExpiresAt: r.ExpiresAt, RevokedAt: r.RevokedAt, RotatedAt: r.RotatedAt,
		}, now))
	}
	return out, nil
}

// Create is POST /api/v1/projects/{projectID}/tokens, answered 201 with the
// token and its secret, once. A name the project already has is 409, an
// expiry not in the future 422, and an unknown project 404.
func (a *ProjectTokenAPI) Create(ctx context.Context, in *CreateProjectTokenInput) (*ProjectTokenCreatedOutput, error) {
	s, err := signedIn(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	var expires time.Time
	if in.Body.ExpiresAt != nil {
		expires = *in.Body.ExpiresAt
	}
	var perms []string
	if in.Body.Permissions != nil {
		// An empty list is a custom set that is empty, not "no set": it is
		// refused (422), never read as the default role.
		perms = in.Body.Permissions
		if in.Body.Role != "" {
			return nil, huma.Error422UnprocessableEntity(db.ErrProjectTokenRoleAndPermissions.Error())
		}
		if err := a.checkCeiling(ctx, s.UserID, id, perms); err != nil {
			return nil, err
		}
	}
	var secret string
	var row sqlc.ProjectToken
	err = a.inTx(ctx, func(tx projectTokenTx) error {
		var err error
		secret, row, err = db.MintProjectTokenWith(ctx, tx, id, in.Body.Name, in.Body.Role, perms, s.UserID, expires, a.now())
		if err != nil {
			return err
		}
		return a.audit(ctx, tx, id, s.UserID, tokenAuditCreate, row.Name, row.Role)
	})
	switch {
	case errors.Is(err, db.ErrProjectTokenName), errors.Is(err, db.ErrProjectTokenRole), errors.Is(err, db.ErrProjectTokenExpiry),
		errors.Is(err, db.ErrProjectTokenPermission), errors.Is(err, db.ErrProjectTokenRoleAndPermissions):
		return nil, huma.Error422UnprocessableEntity(err.Error())
	case err != nil:
		return nil, a.writeError(ctx, err)
	}
	out := &ProjectTokenCreatedOutput{}
	out.Body.Token = projectTokenOut(row, a.now())
	out.Body.Secret = secret
	a.log.Info("project token created",
		zap.String("request_id", RequestIDFromContext(ctx)), zap.String("project", uuidString(id)),
		zap.String("token", uuidString(row.ID)), zap.String("role", row.Role), zap.Strings("permissions", row.Permissions), zap.String("by", s.UserID))
	return out, nil
}

// checkCeiling refuses a custom permission set that holds more than its
// creator holds in the project (IMM-2468): every permission in perms must be
// one the creator holds there, and an Own variant (ReadOwn, CreateOwn,
// PatchOwn) counts as held when the creator holds the full verb, since no
// user role grants an Own verb. The set is validated first, so a name no
// token may hold is 422 whatever the creator holds. The check is made once,
// at mint: the token keeps its set if the creator later loses a right.
func (a *ProjectTokenAPI) checkCeiling(ctx context.Context, creator string, project pgtype.UUID, perms []string) error {
	if _, err := db.NormalizeTokenPermissions(perms); err != nil {
		return huma.Error422UnprocessableEntity(err.Error())
	}
	getProject := a.getProject
	if getProject == nil {
		getProject = sqlc.New(a.pool).GetProject
	}
	p, err := getProject(ctx, project)
	if errors.Is(err, pgx.ErrNoRows) {
		return errNoSuchProject()
	} else if err != nil {
		return a.internal(ctx, "read project", err)
	}
	missing, err := TokenCeilingMissing(a.authorizer, creator, db.ProjectTokenTarget(project), p.OrganizationID, perms)
	switch {
	case errors.Is(err, errNoCeilingAuthorizer):
		return huma.Error403Forbidden("this server cannot check what you hold, so it will not mint a token with chosen permissions")
	case errors.Is(err, db.ErrProjectTokenPermission):
		return huma.Error422UnprocessableEntity(err.Error())
	case err != nil:
		return a.internal(ctx, "check the creator's permissions", err)
	}
	if missing != "" {
		return huma.Error403Forbidden("you do not hold " + missing + " in this project, so you cannot give it to a token")
	}
	return nil
}

// ceilingMissing is the first of perms ("Resource: Verb", already validated)
// that creator does not hold in scope, or "" when they hold every one. An
// Own verb counts as held when the creator holds the full verb.
func ceilingMissing(authz Authorizer, creator string, scope db.Scope, perms []string) (string, error) {
	for _, perm := range perms {
		resource, verb, _ := db.SplitTokenPermission(perm)
		held, err := authz.Authorize(creator, scope, resource, verb)
		if err == nil && !held && strings.HasSuffix(verb, "Own") {
			held, err = authz.Authorize(creator, scope, resource, strings.TrimSuffix(verb, "Own"))
		}
		if err != nil {
			return "", err
		}
		if !held {
			return perm, nil
		}
	}
	return "", nil
}

// Revoke is DELETE /api/v1/projects/{projectID}/tokens/{tokenID}: it sets
// revoked_at and answers 204. The row is kept, so the name stays taken and
// what the token created still names it. Revoking a revoked token answers
// 204 again and keeps its first revoked_at; a token the project does not
// have, another project's included, is 404.
func (a *ProjectTokenAPI) Revoke(ctx context.Context, in *RevokeProjectTokenInput) (*struct{}, error) {
	s, err := signedIn(ctx)
	if err != nil {
		return nil, err
	}
	project, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	var token pgtype.UUID
	if err := token.Scan(in.TokenID); err != nil || !token.Valid {
		return nil, errNoSuchToken()
	}
	revoked := false
	err = a.inTx(ctx, func(tx projectTokenTx) error {
		t, err := tx.GetProjectTokenInProject(ctx, sqlc.GetProjectTokenInProjectParams{ID: token, ProjectID: project})
		if errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchToken()
		} else if err != nil {
			return a.internal(ctx, "read project token", err)
		}
		n, err := tx.RevokeProjectToken(ctx, sqlc.RevokeProjectTokenParams{ID: token, ProjectID: project})
		if err != nil {
			return a.internal(ctx, "revoke project token", err)
		}
		if n == 0 {
			return nil
		}
		revoked = true
		return a.audit(ctx, tx, project, s.UserID, tokenAuditRevoke, t.Name, t.Role)
	})
	if err != nil {
		return nil, err
	}
	if !revoked {
		return nil, nil
	}
	a.log.Info("project token revoked",
		zap.String("request_id", RequestIDFromContext(ctx)), zap.String("project", uuidString(project)),
		zap.String("token", uuidString(token)), zap.String("by", s.UserID))
	return nil, nil
}

// RotateProjectTokenInput names one token of a project to rotate.
type RotateProjectTokenInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	TokenID   string `path:"tokenID" format:"uuid" doc:"Token id."`
}

// ProjectTokenRotatedOutput is the response of POST .../tokens/{tokenID}/rotate.
type ProjectTokenRotatedOutput struct {
	// Status is the success status Register applies (Operation.DefaultStatus).
	Status int
	Body   struct {
		Token    ProjectToken `json:"token" doc:"The replacement: the old token's role and permissions, named <name>-2 (or the first free <name>-N)."`
		Secret   string       `json:"secret" doc:"The replacement's secret, hgo_ and 43 characters. Shown only in this answer: it is not stored and cannot be read again."`
		Previous ProjectToken `json:"previous" doc:"The rotated token, with its new expires_at: the earlier of now plus 24 hours and its own expiry. It works until then."`
	}
}

// Rotate is POST /api/v1/projects/{projectID}/tokens/{tokenID}/rotate
// (IMM-2842, tokenrotate.go): it mints the replacement, sets the old token's
// expiry to the earlier of now plus 24 hours and its own, and writes the audit
// row (action rotate), in one transaction. A token the project does not have
// is 404, a revoked one 409. A custom token is checked against the rotator's
// own rights like a mint, so rotating cannot hand a person a credential
// holding more than they hold.
func (a *ProjectTokenAPI) Rotate(ctx context.Context, in *RotateProjectTokenInput) (*ProjectTokenRotatedOutput, error) {
	s, err := signedIn(ctx)
	if err != nil {
		return nil, err
	}
	project, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	var token pgtype.UUID
	if err := token.Scan(in.TokenID); err != nil || !token.Valid {
		return nil, errNoSuchToken()
	}
	var r *rotation
	err = a.inTx(ctx, func(tx projectTokenTx) error {
		var err error
		r, err = rotateToken(ctx, tx, db.ProjectTokenTarget(project), token, s.UserID, a.now(), func(old sqlc.GetTokenForRotationRow) error {
			if old.Role != db.CustomTokenRole {
				return nil
			}
			return a.checkCeiling(ctx, s.UserID, project, old.Permissions)
		})
		if err != nil {
			return err
		}
		return a.auditSubject(ctx, tx, project, s.UserID, tokenAuditRotate, tokenRotateAuditSubject(r.Old.Name, r.Old.Role, r.New.Name))
	})
	switch {
	case errors.Is(err, db.ErrProjectTokenName):
		return nil, huma.Error422UnprocessableEntity("the replacement's name would be too long: " + err.Error())
	case errors.Is(err, db.ErrProjectTokenRole), errors.Is(err, db.ErrProjectTokenExpiry),
		errors.Is(err, db.ErrProjectTokenPermission), errors.Is(err, db.ErrProjectTokenRoleAndPermissions):
		return nil, huma.Error422UnprocessableEntity(err.Error())
	case err != nil:
		return nil, a.writeError(ctx, err)
	}
	now := a.now()
	out := &ProjectTokenRotatedOutput{}
	out.Body.Token = projectTokenOut(r.New, now)
	out.Body.Secret = r.Secret
	out.Body.Previous = projectTokenOut(r.Old, now)
	a.log.Info("project token rotated",
		zap.String("request_id", RequestIDFromContext(ctx)), zap.String("project", uuidString(project)),
		zap.String("token", uuidString(token)), zap.String("replacement", uuidString(r.New.ID)), zap.String("by", s.UserID))
	return out, nil
}

// projectTokenOut renders a stored token, with its status at now. The
// secret's hash is never copied out.
func projectTokenOut(t sqlc.ProjectToken, now time.Time) ProjectToken {
	out := ProjectToken{
		ID:          uuidString(t.ID),
		Name:        t.Name,
		Role:        t.Role,
		Permissions: append([]string{}, t.Permissions...),
		Status:      ProjectTokenActive,
		CreatedBy:   t.CreatedBy,
		CreatedAt:   t.CreatedAt.Time,
		LastUsedAt:  timePtr(t.LastUsedAt),
		ExpiresAt:   timePtr(t.ExpiresAt),
		RevokedAt:   timePtr(t.RevokedAt),
		RotatedAt:   timePtr(t.RotatedAt),
	}
	if ok, reason := db.ProjectTokenUsable(t, now); !ok {
		out.Status = reason
	}
	return out
}

func timePtr(t pgtype.Timestamptz) *time.Time {
	if !t.Valid {
		return nil
	}
	v := t.Time
	return &v
}

// writeError maps a name the project already has to 409, an unknown
// project to 404, and anything else to internal.
func (a *ProjectTokenAPI) writeError(ctx context.Context, err error) error {
	var he huma.StatusError
	if errors.As(err, &he) {
		return err
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch {
		case pgErr.Code == "23505" && strings.Contains(pgErr.ConstraintName, "name"):
			return huma.Error409Conflict("the project already has a token with that name, revoked tokens included")
		case pgErr.Code == "23503":
			return errNoSuchProject()
		case pgErr.Code == "23514":
			return huma.Error422UnprocessableEntity("name or role is not valid")
		}
	}
	return a.internal(ctx, "create project token", err)
}

// audit writes the project's audit row for a token: the name and the role,
// never the permission set a Custom token holds.
func (a *ProjectTokenAPI) audit(ctx context.Context, tx projectTokenTx, project pgtype.UUID, actor, action, name, role string) error {
	return a.auditSubject(ctx, tx, project, actor, action, tokenAuditSubject(name, role))
}

// auditSubject writes the audit row with subject as given.
func (a *ProjectTokenAPI) auditSubject(ctx context.Context, tx projectTokenTx, project pgtype.UUID, actor, action, subject string) error {
	id, err := newUUID()
	if err != nil {
		return a.internal(ctx, "mint audit id", err)
	}
	if err := tx.InsertProjectAuditEvent(ctx, sqlc.InsertProjectAuditEventParams{ID: id, ProjectID: project, Actor: actor,
		Kind: tokenAuditKind, Action: action, Subject: subject}); err != nil {
		return a.internal(ctx, "write project audit event", err)
	}
	return nil
}

// internal logs err and returns a generic 500. A token write's error never
// quotes the secret: only its hash was sent.
func (a *ProjectTokenAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the token store failed; try again")
}
