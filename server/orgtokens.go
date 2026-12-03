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

// The organization token management API (IMM-2839, epic IMM-2836): the
// admins of an organization create, list and revoke its own API tokens, each
// of which reaches every project of the organization (docs/project-tokens.md).
// Every route is registered with Organizations: Patch in the organization
// (cmd/huddle-go), which an Organization Admin or Owner holds and neither
// token role nor any grantable custom permission does, so a token never
// reaches them; the handlers also refuse any caller that is not a signed-in
// user, so that holds even if a route's permission changed.
//
// The secret is in exactly one answer, the create's. The list never carries
// it or its hash. Every create and revoke writes an organization_audit_events
// row (kind token) in the same transaction, naming the token and its role and
// never the permission set.

// The audit row's vocabulary for a token, shared with the project token API.
const (
	tokenAuditKind   = "token"
	tokenAuditCreate = "create"
	tokenAuditRevoke = "revoke"
	tokenAuditRotate = "rotate"
)

// tokenAuditSubject is the audit row's subject for a token: its name and its
// role. Never the permission set a Custom token holds.
func tokenAuditSubject(name, role string) string { return name + " (" + role + ")" }

// tokenRotateAuditSubject is the audit row's subject for a rotation: the old
// token's name and role, and the replacement's name. Still never the set.
func tokenRotateAuditSubject(name, role, replacement string) string {
	return tokenAuditSubject(name, role) + " -> " + replacement
}

// OrganizationToken is an organization token as the management API shows it:
// never its secret or the secret's hash.
type OrganizationToken struct {
	ID             string     `json:"id" format:"uuid"`
	OrganizationID string     `json:"organization_id" format:"uuid"`
	Name           string     `json:"name" doc:"Unique in the organization, revoked tokens included. What the token creates records created_by token:org:<organization id>:<name>."`
	Role           string     `json:"role" enum:"Agent Client,Project Agent Client,Project Files Writer,Custom" doc:"Agent Client reaches only the conversations the token started; Project Agent Client every conversation; Project Files Writer reads, creates, replaces and moves files only; each in every project of the organization. Custom holds exactly the permissions listed."`
	Permissions    []string   `json:"permissions" nullable:"false" doc:"The permissions a Custom token holds, recorded when it was minted and never changed. Empty for a token holding a fixed role."`
	Status         string     `json:"status" enum:"active,expired,revoked" doc:"revoked once revoked (whatever its expiry), expired once expires_at has passed, active otherwise."`
	CreatedBy      string     `json:"created_by" doc:"The OIDC subject of the user who created it."`
	CreatedAt      time.Time  `json:"created_at"`
	LastUsedAt     *time.Time `json:"last_used_at" doc:"Its last authenticated request, recorded at most once a minute. Null if never used."`
	ExpiresAt      *time.Time `json:"expires_at" doc:"Null never expires."`
	RevokedAt      *time.Time `json:"revoked_at" doc:"Null until revoked."`
	RotatedAt      *time.Time `json:"rotated_at" doc:"When the token was rotated (its replacement was minted and it entered its grace), null if never. A token is rotated once."`
}

// OrganizationTokensInput names an organization's tokens.
type OrganizationTokensInput struct {
	OrgID string `path:"orgID" doc:"The organization's id or its slug."`
}

// ListOrganizationTokensOutput is the response of GET .../tokens.
type ListOrganizationTokensOutput struct {
	Body struct {
		Tokens []OrganizationToken `json:"tokens" nullable:"false" doc:"Newest first, revoked and expired ones included. Never a secret. Only the organization's own tokens: its projects' tokens are listed under each project."`
	}
}

// CreateOrganizationTokenInput is the request of POST .../tokens.
type CreateOrganizationTokenInput struct {
	OrgID string `path:"orgID" doc:"The organization's id or its slug."`
	Body  struct {
		// The name pattern is the migration's CHECK expression.
		Name        string     `json:"name" minLength:"1" maxLength:"64" pattern:"^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$" doc:"1-64 lowercase letters, digits, '.', '_' or '-', starting and ending with a letter or digit. Unique in the organization, revoked tokens included."`
		Role        string     `json:"role,omitempty" required:"false" enum:"Agent Client,Project Agent Client,Project Files Writer" doc:"Default Agent Client. The role applies in every project of the organization. No role can create projects."`
		Permissions []string   `json:"permissions,omitempty" required:"false" enum:"AgentConversations: Read,AgentConversations: ReadOwn,AgentConversations: Create,AgentConversations: Patch,AgentConversations: Delete,AgentMessages: Read,AgentMessages: ReadOwn,AgentMessages: Create,AgentMessages: CreateOwn,AgentMessages: Patch,Requests: Read,Requests: ReadOwn,Requests: Patch,Requests: PatchOwn,ProjectFiles: Read,ProjectFiles: Create,ProjectFiles: Patch,ProjectFiles: Delete,Projects: Read,Projects: Create" doc:"Give the token exactly these permissions instead of a role (send this or role, not both); they apply in every project of the organization. Projects: Create lets it create projects in the organization and only a custom token may hold it. Each must be one the creator holds in the organization (403 otherwise), and none of Secrets, egress, role bindings, Projects: Patch or Delete, token management or anything else organization-wide can be given (422). A later loss of the creator's own rights does not narrow the token."`
		ExpiresAt   *time.Time `json:"expires_at,omitempty" required:"false" doc:"Omit for a token that never expires. Must be in the future."`
	}
}

// OrganizationTokenCreatedOutput is the response of POST .../tokens.
type OrganizationTokenCreatedOutput struct {
	// Status is the success status Register applies (Operation.DefaultStatus).
	Status int
	Body   struct {
		Token  OrganizationToken `json:"token"`
		Secret string            `json:"secret" doc:"The token's secret, hgo_ and 43 characters. Shown only in this answer: it is not stored and cannot be read again. Send it as Authorization: Bearer <secret>."`
	}
}

// RevokeOrganizationTokenInput names one token of an organization.
type RevokeOrganizationTokenInput struct {
	OrgID   string `path:"orgID" doc:"The organization's id or its slug."`
	TokenID string `path:"tokenID" format:"uuid" doc:"Token id."`
}

// organizationTokenStore is what the organization token API reads and writes
// through. pgOrganizationTokenStore is Postgres; a test uses a fake.
type organizationTokenStore interface {
	GetOrganization(ctx context.Context, id pgtype.UUID) (sqlc.Organization, error)
	ListOrganizationTokens(ctx context.Context, organizationID pgtype.UUID) ([]sqlc.ListOrganizationTokensRow, error)
	// inTx runs fn in one transaction, committed only when fn returns nil.
	inTx(ctx context.Context, fn func(organizationTokenTx) error) error
}

// organizationTokenTx is a write's transaction: the token and its audit row
// are written together or not at all.
type organizationTokenTx interface {
	tokenRotateQueries
	GetOrganizationToken(ctx context.Context, arg sqlc.GetOrganizationTokenParams) (sqlc.GetOrganizationTokenRow, error)
	RevokeOrganizationToken(ctx context.Context, arg sqlc.RevokeOrganizationTokenParams) (int64, error)
	InsertOrganizationAuditEvent(ctx context.Context, arg sqlc.InsertOrganizationAuditEventParams) error
}

type pgOrganizationTokenStore struct {
	*sqlc.Queries
	pool *pgxpool.Pool
}

func (s pgOrganizationTokenStore) inTx(ctx context.Context, fn func(organizationTokenTx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return fn(sqlc.New(tx)) })
}

// OrganizationTokenAPI serves the organization token management routes.
type OrganizationTokenAPI struct {
	store organizationTokenStore
	log   *zap.Logger
	now   func() time.Time
	// authorizer decides the ceiling of what a token may hold: what the
	// creator holds in the organization. Without one, a token with chosen
	// permissions is refused (403), so the ceiling fails closed.
	authorizer Authorizer
}

// WithAuthorizer sets the authorizer the ceiling of a custom permission set
// is checked against.
func (a *OrganizationTokenAPI) WithAuthorizer(authz Authorizer) *OrganizationTokenAPI {
	a.authorizer = authz
	return a
}

// NewOrganizationTokenAPI returns the token management handlers. pool is used
// only when a handler runs, so the OpenAPI command passes nil.
func NewOrganizationTokenAPI(pool *pgxpool.Pool, log *zap.Logger) *OrganizationTokenAPI {
	if log == nil {
		log = zap.NewNop()
	}
	a := &OrganizationTokenAPI{log: log, now: time.Now}
	if pool != nil {
		a.store = pgOrganizationTokenStore{Queries: sqlc.New(pool), pool: pool}
	}
	return a
}

// signedIn is the caller's session, or the 403 for anyone else. A token is
// never a Session, and a request with an Authorization header never has one
// (bearerMiddleware), so this refuses every token.
func (a *OrganizationTokenAPI) signedIn(ctx context.Context) (*Session, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error403Forbidden("only a signed-in user can manage organization tokens")
	}
	return s, nil
}

func errNoSuchOrganizationToken() error { return errNoSuchToken() }

func (a *OrganizationTokenAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the token store failed; try again")
}

// organization is the id of an existing organization, or the 404.
func (a *OrganizationTokenAPI) organization(ctx context.Context, raw string) (pgtype.UUID, error) {
	id, err := parseUUID(raw)
	if err != nil {
		return id, errNoSuchOrganization()
	}
	if _, err := a.store.GetOrganization(ctx, id); errors.Is(err, pgx.ErrNoRows) {
		return id, errNoSuchOrganization()
	} else if err != nil {
		return id, a.internal(ctx, "read organization", err)
	}
	return id, nil
}

// List is GET /api/v1/orgs/{orgID}/tokens. An unknown organization is 404.
func (a *OrganizationTokenAPI) List(ctx context.Context, in *OrganizationTokensInput) (*ListOrganizationTokensOutput, error) {
	if _, err := a.signedIn(ctx); err != nil {
		return nil, err
	}
	org, err := a.organization(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	rows, err := a.store.ListOrganizationTokens(ctx, org)
	if err != nil {
		return nil, a.internal(ctx, "list organization tokens", err)
	}
	now := a.now()
	out := &ListOrganizationTokensOutput{}
	out.Body.Tokens = make([]OrganizationToken, 0, len(rows))
	for _, r := range rows {
		out.Body.Tokens = append(out.Body.Tokens, organizationTokenOut(sqlc.ProjectToken{
			ID: r.ID, Scope: string(db.TokenScopeOrganization), OrganizationID: r.OrganizationID, Name: r.Name, Role: r.Role,
			Permissions: r.Permissions, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt, LastUsedAt: r.LastUsedAt,
			ExpiresAt: r.ExpiresAt, RevokedAt: r.RevokedAt, RotatedAt: r.RotatedAt,
		}, now))
	}
	return out, nil
}

// Create is POST /api/v1/orgs/{orgID}/tokens, answered 201 with the token and
// its secret, once. A name the organization already has is 409, an expiry not
// in the future 422, an unknown organization 404, and a permission the
// creator does not hold in the organization 403.
func (a *OrganizationTokenAPI) Create(ctx context.Context, in *CreateOrganizationTokenInput) (*OrganizationTokenCreatedOutput, error) {
	s, err := a.signedIn(ctx)
	if err != nil {
		return nil, err
	}
	org, err := a.organization(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	var expires time.Time
	if in.Body.ExpiresAt != nil {
		expires = *in.Body.ExpiresAt
	}
	target := db.OrganizationTokenTarget(org)
	var perms []string
	if in.Body.Permissions != nil {
		// An empty list is a custom set that is empty, not "no set": it is
		// refused (422), never read as the default role.
		perms = in.Body.Permissions
		if in.Body.Role != "" {
			return nil, huma.Error422UnprocessableEntity(db.ErrProjectTokenRoleAndPermissions.Error())
		}
		if err := a.checkCeiling(ctx, s.UserID, target, perms); err != nil {
			return nil, err
		}
	}
	var secret string
	var row sqlc.ProjectToken
	err = a.store.inTx(ctx, func(tx organizationTokenTx) error {
		var err error
		secret, row, err = db.MintTokenWith(ctx, tx, target, in.Body.Name, in.Body.Role, perms, s.UserID, expires, a.now())
		if err != nil {
			return err
		}
		return a.audit(ctx, tx, org, s.UserID, tokenAuditCreate, row.Name, row.Role)
	})
	switch {
	case errors.Is(err, db.ErrProjectTokenName), errors.Is(err, db.ErrProjectTokenRole), errors.Is(err, db.ErrProjectTokenExpiry),
		errors.Is(err, db.ErrProjectTokenPermission), errors.Is(err, db.ErrProjectTokenRoleAndPermissions):
		return nil, huma.Error422UnprocessableEntity(err.Error())
	case err != nil:
		return nil, a.writeError(ctx, err)
	}
	out := &OrganizationTokenCreatedOutput{}
	out.Body.Token = organizationTokenOut(row, a.now())
	out.Body.Secret = secret
	a.log.Info("organization token created",
		zap.String("request_id", RequestIDFromContext(ctx)), zap.String("organization", uuidString(org)),
		zap.String("token", uuidString(row.ID)), zap.String("role", row.Role), zap.Strings("permissions", row.Permissions), zap.String("by", s.UserID))
	return out, nil
}

// checkCeiling refuses a custom permission set that holds more than its
// creator holds in the organization (IMM-2837): every permission in perms must
// be one the creator holds in the organization's domain. The set is validated
// against the organization allow-list first, so a name no organization token
// may hold is 422 whatever the creator holds. The check is made once, at mint:
// the token keeps its set if the creator later loses a right.
func (a *OrganizationTokenAPI) checkCeiling(ctx context.Context, creator string, target db.TokenTarget, perms []string) error {
	missing, err := TokenCeilingMissing(a.authorizer, creator, target, pgtype.UUID{}, perms)
	switch {
	case errors.Is(err, errNoCeilingAuthorizer):
		return huma.Error403Forbidden("this server cannot check what you hold, so it will not mint a token with chosen permissions")
	case errors.Is(err, db.ErrProjectTokenPermission):
		return huma.Error422UnprocessableEntity(err.Error())
	case err != nil:
		return a.internal(ctx, "check the creator's permissions", err)
	}
	if missing != "" {
		return huma.Error403Forbidden("you do not hold " + missing + " in this organization, so you cannot give it to a token")
	}
	return nil
}

// Revoke is DELETE /api/v1/orgs/{orgID}/tokens/{tokenID}: it sets revoked_at
// and answers 204, and writes the audit row in the same transaction. The row
// is kept, so the name stays taken and what the token created still names it.
// Revoking a revoked token answers 204 again, keeps its first revoked_at and
// writes no second audit row. A token the organization does not have, another
// organization's or a project's included, is 404.
func (a *OrganizationTokenAPI) Revoke(ctx context.Context, in *RevokeOrganizationTokenInput) (*struct{}, error) {
	s, err := a.signedIn(ctx)
	if err != nil {
		return nil, err
	}
	org, err := a.organization(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	var token pgtype.UUID
	if err := token.Scan(in.TokenID); err != nil || !token.Valid {
		return nil, errNoSuchOrganizationToken()
	}
	revoked := false
	var name string
	err = a.store.inTx(ctx, func(tx organizationTokenTx) error {
		t, err := tx.GetOrganizationToken(ctx, sqlc.GetOrganizationTokenParams{ID: token, OrganizationID: org})
		if errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchOrganizationToken()
		} else if err != nil {
			return a.internal(ctx, "read organization token", err)
		}
		n, err := tx.RevokeOrganizationToken(ctx, sqlc.RevokeOrganizationTokenParams{ID: token, OrganizationID: org})
		if err != nil {
			return a.internal(ctx, "revoke organization token", err)
		}
		if n == 0 {
			return nil
		}
		revoked, name = true, t.Name
		return a.audit(ctx, tx, org, s.UserID, tokenAuditRevoke, t.Name, t.Role)
	})
	if err != nil {
		return nil, err
	}
	if revoked {
		a.log.Info("organization token revoked",
			zap.String("request_id", RequestIDFromContext(ctx)), zap.String("organization", uuidString(org)),
			zap.String("token", uuidString(token)), zap.String("name", name), zap.String("by", s.UserID))
	}
	return nil, nil
}

// RotateOrganizationTokenInput names one token of an organization to rotate.
type RotateOrganizationTokenInput struct {
	OrgID   string `path:"orgID" doc:"The organization's id or its slug."`
	TokenID string `path:"tokenID" format:"uuid" doc:"Token id."`
}

// OrganizationTokenRotatedOutput is the response of POST .../tokens/{tokenID}/rotate.
type OrganizationTokenRotatedOutput struct {
	// Status is the success status Register applies (Operation.DefaultStatus).
	Status int
	Body   struct {
		Token    OrganizationToken `json:"token" doc:"The replacement: the old token's role and permissions, named <name>-2 (or the first free <name>-N)."`
		Secret   string            `json:"secret" doc:"The replacement's secret, hgo_ and 43 characters. Shown only in this answer: it is not stored and cannot be read again."`
		Previous OrganizationToken `json:"previous" doc:"The rotated token, with its new expires_at: the earlier of now plus 24 hours and its own expiry. It works until then."`
	}
}

// Rotate is POST /api/v1/orgs/{orgID}/tokens/{tokenID}/rotate (IMM-2842,
// tokenrotate.go): the replacement, the old token's grace expiry and the audit
// row (action rotate) are one transaction. A token the organization does not
// have, another organization's or a project's included, is 404; a revoked
// one 409. A custom token is checked against the rotator's own rights in the
// organization like a mint.
func (a *OrganizationTokenAPI) Rotate(ctx context.Context, in *RotateOrganizationTokenInput) (*OrganizationTokenRotatedOutput, error) {
	s, err := a.signedIn(ctx)
	if err != nil {
		return nil, err
	}
	org, err := a.organization(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	var token pgtype.UUID
	if err := token.Scan(in.TokenID); err != nil || !token.Valid {
		return nil, errNoSuchOrganizationToken()
	}
	target := db.OrganizationTokenTarget(org)
	var r *rotation
	err = a.store.inTx(ctx, func(tx organizationTokenTx) error {
		var err error
		r, err = rotateToken(ctx, tx, target, token, s.UserID, a.now(), func(old sqlc.GetTokenForRotationRow) error {
			if old.Role != db.CustomTokenRole {
				return nil
			}
			return a.checkCeiling(ctx, s.UserID, target, old.Permissions)
		})
		if err != nil {
			return err
		}
		return a.auditSubject(ctx, tx, org, s.UserID, tokenAuditRotate, tokenRotateAuditSubject(r.Old.Name, r.Old.Role, r.New.Name))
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
	out := &OrganizationTokenRotatedOutput{}
	out.Body.Token = organizationTokenOut(r.New, now)
	out.Body.Secret = r.Secret
	out.Body.Previous = organizationTokenOut(r.Old, now)
	a.log.Info("organization token rotated",
		zap.String("request_id", RequestIDFromContext(ctx)), zap.String("organization", uuidString(org)),
		zap.String("token", uuidString(token)), zap.String("replacement", uuidString(r.New.ID)), zap.String("by", s.UserID))
	return out, nil
}

// audit writes the organization's audit row for a token: the name and the
// role, never its set.
func (a *OrganizationTokenAPI) audit(ctx context.Context, tx organizationTokenTx, org pgtype.UUID, actor, action, name, role string) error {
	return a.auditSubject(ctx, tx, org, actor, action, tokenAuditSubject(name, role))
}

// auditSubject writes the audit row with subject as given.
func (a *OrganizationTokenAPI) auditSubject(ctx context.Context, tx organizationTokenTx, org pgtype.UUID, actor, action, subject string) error {
	id, err := newUUID()
	if err != nil {
		return a.internal(ctx, "mint audit id", err)
	}
	if err := tx.InsertOrganizationAuditEvent(ctx, sqlc.InsertOrganizationAuditEventParams{ID: id, OrganizationID: org, Actor: actor,
		Kind: tokenAuditKind, Action: action, Subject: subject}); err != nil {
		return a.internal(ctx, "write organization audit event", err)
	}
	return nil
}

// organizationTokenOut renders a stored token, with its status at now. The
// secret's hash is never copied out.
func organizationTokenOut(t sqlc.ProjectToken, now time.Time) OrganizationToken {
	out := OrganizationToken{
		ID:             uuidString(t.ID),
		OrganizationID: uuidString(t.OrganizationID),
		Name:           t.Name,
		Role:           t.Role,
		Permissions:    append([]string{}, t.Permissions...),
		Status:         ProjectTokenActive,
		CreatedBy:      t.CreatedBy,
		CreatedAt:      t.CreatedAt.Time,
		LastUsedAt:     timePtr(t.LastUsedAt),
		ExpiresAt:      timePtr(t.ExpiresAt),
		RevokedAt:      timePtr(t.RevokedAt),
		RotatedAt:      timePtr(t.RotatedAt),
	}
	if ok, reason := db.ProjectTokenUsable(t, now); !ok {
		out.Status = reason
	}
	return out
}

// writeError maps a name the organization already has to 409, an unknown
// organization to 404, and anything else to internal. An error already
// shaped for the caller (a handler's own) passes through.
func (a *OrganizationTokenAPI) writeError(ctx context.Context, err error) error {
	var he huma.StatusError
	if errors.As(err, &he) {
		return err
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch {
		case pgErr.Code == "23505" && strings.Contains(pgErr.ConstraintName, "name"):
			return huma.Error409Conflict("the organization already has a token with that name, revoked tokens included")
		case pgErr.Code == "23503":
			return errNoSuchOrganization()
		case pgErr.Code == "23514":
			return huma.Error422UnprocessableEntity("name, role or permissions are not valid")
		}
	}
	return a.internal(ctx, "create organization token", err)
}
