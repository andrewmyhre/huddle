package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Claude subscriptions (IMM-2956, epic IMM-2955): a user's own Claude
// subscription, which agent sessions they launch run on instead of an
// organization's API key. This reverses IMM-2046 knowingly (the owner's
// decision of 2026-12-02); the terms risk is the user's and is said in the UI.
//
// Login-only: Huddle never stores a credential. The row is a registry entry
// (name, default, status, the account the login reported), and the credential
// is in the subscription's own volume, claude-auth-<id> (volumes/claudeauth.go),
// written and refreshed only by Claude Code itself. The login relay
// (IMM-2961) moves the status through the Mark methods below.
//
// Private to the user, exactly as personal MCP servers (personalmcpservers.go):
// the routes are Authenticated, which refuses a project token, and every query
// is keyed by the signed-in user's own subject, read from the session and
// never from the request. No role reaches another user's subscription, so an
// Organization Owner and the global Admin get the same 404 as anyone else, for
// an id that exists and for one that does not.

// The subscription routes' paths.
const (
	// MeSubscriptionsPath lists (GET) and registers (POST) the signed-in
	// user's own subscriptions, and MeSubscriptionPath renames, sets the
	// default of (PATCH) and removes (DELETE) one.
	MeSubscriptionsPath = MePath + "/subscriptions"
	MeSubscriptionPath  = MeSubscriptionsPath + "/{subscriptionID}"
)

// A subscription's status.
const (
	SubscriptionPendingLogin = "pending_login"
	SubscriptionActive       = "active"
	SubscriptionSignedOut    = "signed_out"
	SubscriptionError        = "error"

	// subscriptionNameMax is the longest name, in characters.
	subscriptionNameMax = 64

	// MaxClaudeSubscriptions is how many subscriptions one user may have. Each
	// owns a volume, so the count is small.
	MaxClaudeSubscriptions = 5
)

var (
	// ErrNoSubscription is the owner-scoped methods' answer for an id that does
	// not exist or is not the owner's: the same error for both.
	ErrNoSubscription = errors.New("no such subscription")
	// ErrSubscriptionNotActive is OpenSubscription's answer for the owner's own
	// subscription that has no usable login (any status but active).
	ErrSubscriptionNotActive = errors.New("the subscription is not signed in")
)

// ClaudeAuthVolumes provisions and removes a subscription's auth volume
// (volumes.ClaudeAuthProvisioner). Both are idempotent, and the id is always
// the canonical lowercase uuid.
type ClaudeAuthVolumes interface {
	ProvisionClaudeAuth(ctx context.Context, subscriptionID string) error
	RemoveClaudeAuth(ctx context.Context, subscriptionID string) error
}

// ClaudeSubscriptionAPI serves the signed-in user's own subscriptions.
type ClaudeSubscriptionAPI struct {
	pool    *pgxpool.Pool
	q       *sqlc.Queries
	volumes ClaudeAuthVolumes
	log     *zap.Logger
	// volumeName names a subscription's volume; volumes.ClaudeAuthVolumeName
	// in production (set by the wiring), so this package need not import it.
	volumeName func(id string) string
}

// NewClaudeSubscriptionAPI returns the subscription handlers. pool is used
// only when a handler runs, so the OpenAPI command passes nil. volumeName
// is volumes.ClaudeAuthVolumeName.
func NewClaudeSubscriptionAPI(pool *pgxpool.Pool, volumeName func(string) string, log *zap.Logger) *ClaudeSubscriptionAPI {
	if log == nil {
		log = zap.NewNop()
	}
	a := &ClaudeSubscriptionAPI{pool: pool, volumeName: volumeName, log: log.With(zap.String("scope", logging.ScopeAPI))}
	if pool != nil {
		a.q = sqlc.New(pool)
	}
	return a
}

// WithVolumes sets where subscriptions' volumes are made and removed. Without
// it (volumes are not enabled) a subscription cannot be registered.
func (a *ClaudeSubscriptionAPI) WithVolumes(v ClaudeAuthVolumes) *ClaudeSubscriptionAPI {
	a.volumes = v
	return a
}

// ClaudeSubscription is a subscription as the API shows it.
type ClaudeSubscription struct {
	ID             string     `json:"id" format:"uuid"`
	Name           *string    `json:"name" doc:"Your name for it, unique among yours ignoring case. Null if it has none."`
	Status         string     `json:"status" enum:"pending_login,active,signed_out,error" doc:"pending_login: registered and not yet signed in (or a sign-in is under way). active: signed in. signed_out: signed out. error: the last sign-in failed."`
	AccountEmail   *string    `json:"account_email" doc:"The account the sign-in reported, for display. Null before the first sign-in and after a sign-out."`
	AccountOrg     *string    `json:"account_org" doc:"The organization the sign-in reported, for display. Null if none."`
	IsDefault      bool       `json:"is_default" doc:"Whether it is your default subscription. At most one is."`
	CreatedAt      time.Time  `json:"created_at"`
	LastUsedAt     *time.Time `json:"last_used_at" doc:"When a session last launched on it. Null if never."`
	LastLoginAt    *time.Time `json:"last_login_at" doc:"When a sign-in last succeeded. Null if never."`
	LoginStartedAt *time.Time `json:"login_started_at" doc:"Set while a sign-in is in progress, including a re-sign-in of an active subscription, which keeps working meanwhile. Null otherwise."`
	LoginErrorAt   *time.Time `json:"login_error_at" doc:"When the last sign-in attempt failed. Null if the last attempt did not fail, or none was made. An active subscription stays active after a failed re-sign-in."`
}

func claudeSubscriptionOut(r sqlc.UserClaudeSubscription) ClaudeSubscription {
	text := func(t pgtype.Text) *string {
		if !t.Valid {
			return nil
		}
		s := t.String
		return &s
	}
	when := func(t pgtype.Timestamptz) *time.Time {
		if !t.Valid {
			return nil
		}
		v := t.Time
		return &v
	}
	return ClaudeSubscription{ID: uuidString(r.ID), Name: text(r.Name), Status: r.Status, AccountEmail: text(r.AccountEmail),
		AccountOrg: text(r.AccountOrg), IsDefault: r.IsDefault, CreatedAt: r.CreatedAt.Time,
		LastUsedAt: when(r.LastUsedAt), LastLoginAt: when(r.LastLoginAt),
		LoginStartedAt: when(r.LoginStartedAt), LoginErrorAt: when(r.LoginErrorAt)}
}

// ListClaudeSubscriptionsOutput is the response of GET /api/v1/me/subscriptions.
type ListClaudeSubscriptionsOutput struct {
	Body struct {
		Subscriptions []ClaudeSubscription `json:"subscriptions" nullable:"false" doc:"Your subscriptions, oldest first."`
	}
}

// ClaudeSubscriptionOutput is a single subscription's answer.
type ClaudeSubscriptionOutput struct {
	// Status is the success status Register applies (Operation.DefaultStatus).
	Status int
	Body   struct {
		Subscription ClaudeSubscription `json:"subscription"`
	}
}

// CreateClaudeSubscriptionInput is the request of POST /api/v1/me/subscriptions.
type CreateClaudeSubscriptionInput struct {
	Body struct {
		Name    *string `json:"name,omitempty" doc:"An optional name, 1 to 64 characters with no control character, unique among your subscriptions ignoring case (409 otherwise). Empty is no name."`
		Default *bool   `json:"default,omitempty" doc:"Make it your default. Your first subscription is the default whatever this says."`
	}
}

// ClaudeSubscriptionInput names one of the caller's subscriptions.
type ClaudeSubscriptionInput struct {
	SubscriptionID string `path:"subscriptionID" format:"uuid" doc:"The subscription's id."`
}

// PatchClaudeSubscriptionInput is the request of PATCH /api/v1/me/subscriptions/{subscriptionID}.
type PatchClaudeSubscriptionInput struct {
	SubscriptionID string `path:"subscriptionID" format:"uuid" doc:"The subscription's id."`
	Body           struct {
		Name      *string `json:"name,omitempty" doc:"A new name, checked as on create. An empty string clears it."`
		IsDefault *bool   `json:"is_default,omitempty" doc:"true makes it your default and clears the previous one; false clears it if it is the default."`
	}
}

func errNoSuchSubscription() error { return huma.Error404NotFound("no such subscription") }

func errSubscriptionCaller() error {
	return huma.Error403Forbidden("only a signed-in user has Claude subscriptions")
}

// internal logs err and returns a generic 500.
func (a *ClaudeSubscriptionAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the subscription store failed; try again")
}

// subscriptionOwner is the caller: the one subject every query below is keyed
// by. A token, a personal one included, is never a caller.
func subscriptionOwner(ctx context.Context) (string, error) {
	s, err := signedInPerson(ctx)
	if err != nil || s.UserID == "" {
		return "", errSubscriptionCaller()
	}
	return s.UserID, nil
}

func parseSubscriptionID(raw string) (pgtype.UUID, error) {
	var u pgtype.UUID
	if err := u.Scan(raw); err != nil || !u.Valid {
		return u, errNoSuchSubscription()
	}
	return u, nil
}

// normalizeSubscriptionName trims a name and returns it as the column value:
// null for none.
func normalizeSubscriptionName(raw *string) (pgtype.Text, error) {
	if raw == nil {
		return pgtype.Text{}, nil
	}
	n := strings.TrimSpace(*raw)
	if n == "" {
		return pgtype.Text{}, nil
	}
	if utf8.RuneCountInString(n) > subscriptionNameMax {
		return pgtype.Text{}, huma.Error422UnprocessableEntity("the name is at most 64 characters")
	}
	for _, r := range n {
		if unicode.IsControl(r) || r == utf8.RuneError {
			return pgtype.Text{}, huma.Error422UnprocessableEntity("the name must not contain a control character")
		}
	}
	return pgtype.Text{String: n, Valid: true}, nil
}

// writeError maps a unique violation to 409 and anything else to a 500.
func (a *ClaudeSubscriptionAPI) writeError(ctx context.Context, what string, err error) error {
	var se huma.StatusError
	if errors.As(err, &se) {
		return err
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		if pgErr.ConstraintName == "user_claude_subscriptions_owner_name_key" {
			return huma.Error409Conflict("you already have a subscription with that name")
		}
		return huma.Error409Conflict("your default subscription changed at the same moment; try again")
	}
	return a.internal(ctx, what, err)
}

// inOwnerTx runs fn in a transaction that holds the owner's user row, which
// serialises the owner's writes (the default flip, the first-is-default rule).
func (a *ClaudeSubscriptionAPI) inOwnerTx(ctx context.Context, owner string, fn func(*sqlc.Queries) error) error {
	return pgx.BeginFunc(ctx, a.pool, func(tx pgx.Tx) error {
		q := sqlc.New(tx)
		if _, err := q.LockMCPOwner(ctx, owner); errors.Is(err, pgx.ErrNoRows) {
			return errSubscriptionCaller()
		} else if err != nil {
			return err
		}
		return fn(q)
	})
}

// List is GET /api/v1/me/subscriptions: the caller's own subscriptions.
func (a *ClaudeSubscriptionAPI) List(ctx context.Context, _ *struct{}) (*ListClaudeSubscriptionsOutput, error) {
	owner, err := subscriptionOwner(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := a.q.ListClaudeSubscriptions(ctx, owner)
	if err != nil {
		return nil, a.internal(ctx, "list subscriptions", err)
	}
	out := &ListClaudeSubscriptionsOutput{}
	out.Body.Subscriptions = make([]ClaudeSubscription, 0, len(rows))
	for _, r := range rows {
		out.Body.Subscriptions = append(out.Body.Subscriptions, claudeSubscriptionOut(r))
	}
	return out, nil
}

// Create is POST /api/v1/me/subscriptions: under the user's lock it checks the
// per-user cap, stores the row (status pending_login; a duplicate name stops
// here) and only then provisions the subscription's volume, in the same
// transaction, so a refused create provisions nothing and a volume that cannot
// be made leaves no row. 422 for a name the rules refuse, 409 for a name the
// user already uses and for the cap, 503 when volumes are not enabled. A
// create that fails after the volume was asked for removes the volume.
func (a *ClaudeSubscriptionAPI) Create(ctx context.Context, in *CreateClaudeSubscriptionInput) (*ClaudeSubscriptionOutput, error) {
	owner, err := subscriptionOwner(ctx)
	if err != nil {
		return nil, err
	}
	b := in.Body
	name, err := normalizeSubscriptionName(b.Name)
	if err != nil {
		return nil, err
	}
	if a.volumes == nil {
		return nil, huma.Error503ServiceUnavailable("Claude subscriptions need volumes, which are not enabled on this server")
	}
	id, err := newUUID()
	if err != nil {
		return nil, a.internal(ctx, "mint subscription id", err)
	}
	sid := uuidString(id)
	var row sqlc.UserClaudeSubscription
	asked := false
	err = a.inOwnerTx(ctx, owner, func(q *sqlc.Queries) error {
		n, err := q.CountClaudeSubscriptions(ctx, owner)
		if err != nil {
			return err
		}
		if n >= MaxClaudeSubscriptions {
			return huma.Error409Conflict("you already have the most Claude subscriptions allowed (5); remove one first")
		}
		isDefault := n == 0 || (b.Default != nil && *b.Default)
		if isDefault {
			if _, err := q.ClearClaudeSubscriptionDefault(ctx, owner); err != nil {
				return err
			}
		}
		row, err = q.InsertClaudeSubscription(ctx, sqlc.InsertClaudeSubscriptionParams{ID: id, OwnerUserID: owner, Name: name, IsDefault: isDefault})
		if err != nil {
			return err
		}
		asked = true
		if err := a.volumes.ProvisionClaudeAuth(ctx, sid); err != nil {
			return fmt.Errorf("provision subscription volume: %w", err)
		}
		return nil
	})
	if err != nil {
		if asked {
			a.removeVolume(ctx, sid)
		}
		return nil, a.writeError(ctx, "store subscription", err)
	}
	a.log.Info("subscription registered", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("subscription", sid), zap.String("by", owner))
	out := &ClaudeSubscriptionOutput{}
	out.Body.Subscription = claudeSubscriptionOut(row)
	return out, nil
}

// removeVolume removes a volume a failed create made, best effort and not
// cancelled with the request.
func (a *ClaudeSubscriptionAPI) removeVolume(ctx context.Context, id string) {
	if err := a.volumes.RemoveClaudeAuth(context.WithoutCancel(ctx), id); err != nil {
		a.log.Warn("remove a subscription volume failed", zap.String("subscription", id), zap.Error(err))
	}
}

// Patch is PATCH /api/v1/me/subscriptions/{subscriptionID}: rename it, make it
// the default, or both.
func (a *ClaudeSubscriptionAPI) Patch(ctx context.Context, in *PatchClaudeSubscriptionInput) (*ClaudeSubscriptionOutput, error) {
	owner, err := subscriptionOwner(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parseSubscriptionID(in.SubscriptionID)
	if err != nil {
		return nil, err
	}
	b := in.Body
	if b.Name == nil && b.IsDefault == nil {
		return nil, huma.Error422UnprocessableEntity("send name, is_default or both")
	}
	name, err := normalizeSubscriptionName(b.Name)
	if err != nil {
		return nil, err
	}
	var row sqlc.UserClaudeSubscription
	err = a.inOwnerTx(ctx, owner, func(q *sqlc.Queries) error {
		if _, err := q.GetClaudeSubscription(ctx, sqlc.GetClaudeSubscriptionParams{OwnerUserID: owner, ID: id}); errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchSubscription()
		} else if err != nil {
			return err
		}
		if b.Name != nil {
			if _, err := q.RenameClaudeSubscription(ctx, sqlc.RenameClaudeSubscriptionParams{OwnerUserID: owner, ID: id, Name: name}); err != nil {
				return err
			}
		}
		if b.IsDefault != nil {
			if *b.IsDefault {
				if _, err := q.ClearClaudeSubscriptionDefault(ctx, owner); err != nil {
					return err
				}
			}
			if _, err := q.SetClaudeSubscriptionDefault(ctx, sqlc.SetClaudeSubscriptionDefaultParams{OwnerUserID: owner, ID: id, IsDefault: *b.IsDefault}); err != nil {
				return err
			}
		}
		var err error
		row, err = q.GetClaudeSubscription(ctx, sqlc.GetClaudeSubscriptionParams{OwnerUserID: owner, ID: id})
		return err
	})
	if err != nil {
		return nil, a.writeError(ctx, "update subscription", err)
	}
	a.log.Info("subscription changed", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("subscription", uuidString(id)), zap.String("by", owner))
	out := &ClaudeSubscriptionOutput{}
	out.Body.Subscription = claudeSubscriptionOut(row)
	return out, nil
}

// Delete is DELETE /api/v1/me/subscriptions/{subscriptionID}: it removes the
// subscription's volume (whose class deletes the credential with it), then the
// row. Ownership is checked before the volume is touched, a volume that cannot
// be removed leaves the row so the delete can be retried, and a server without
// volumes refuses (503). Deleting the default leaves no default.
func (a *ClaudeSubscriptionAPI) Delete(ctx context.Context, in *ClaudeSubscriptionInput) (*struct{}, error) {
	owner, err := subscriptionOwner(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parseSubscriptionID(in.SubscriptionID)
	if err != nil {
		return nil, err
	}
	if _, err := a.q.GetClaudeSubscription(ctx, sqlc.GetClaudeSubscriptionParams{OwnerUserID: owner, ID: id}); errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchSubscription()
	} else if err != nil {
		return nil, a.internal(ctx, "read subscription", err)
	}
	// Without volumes the credential's volume cannot be removed, and dropping
	// the row would orphan it: refuse.
	if a.volumes == nil {
		return nil, huma.Error503ServiceUnavailable("Claude subscriptions need volumes, which are not enabled on this server")
	}
	if err := a.volumes.RemoveClaudeAuth(ctx, uuidString(id)); err != nil {
		return nil, a.internal(ctx, "remove subscription volume", err)
	}
	n, err := a.q.DeleteClaudeSubscription(ctx, sqlc.DeleteClaudeSubscriptionParams{OwnerUserID: owner, ID: id})
	if err != nil {
		return nil, a.internal(ctx, "delete subscription", err)
	}
	if n == 0 {
		return nil, errNoSuchSubscription()
	}
	a.log.Info("subscription deleted", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("subscription", uuidString(id)), zap.String("by", owner))
	return nil, nil
}

// OpenSubscription returns the name of the volume holding the credential of
// subscription id, which must be ownerSubject's and signed in (status active),
// and records the use. It is for the launch planner (IMM-2958), not a route.
// The ownership check is here, not only in the routes: an id that is another
// user's or does not exist is ErrNoSubscription, and the owner's own
// subscription in any other status is ErrSubscriptionNotActive. The credential
// itself is never read by Huddle: the planner mounts the volume.
func (a *ClaudeSubscriptionAPI) OpenSubscription(ctx context.Context, ownerSubject, id string) (string, error) {
	uid, err := parseSubscriptionID(id)
	if err != nil {
		return "", ErrNoSubscription
	}
	row, err := a.q.GetClaudeSubscription(ctx, sqlc.GetClaudeSubscriptionParams{OwnerUserID: ownerSubject, ID: uid})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNoSubscription
	} else if err != nil {
		return "", err
	}
	if row.Status != SubscriptionActive {
		return "", ErrSubscriptionNotActive
	}
	n, err := a.q.TouchClaudeSubscription(ctx, sqlc.TouchClaudeSubscriptionParams{OwnerUserID: ownerSubject, ID: uid})
	if err != nil {
		return "", err
	}
	if n == 0 {
		return "", ErrNoSubscription
	}
	return a.volumeName(uuidString(uid)), nil
}

// The methods below are the login relay's (IMM-2961). Each is keyed by the
// owner and returns ErrNoSubscription for an id that is not theirs.

func (a *ClaudeSubscriptionAPI) mark(ctx context.Context, n int64, err error) error {
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNoSubscription
	}
	return nil
}

// MarkLoginStarted records that a sign-in is under way (login_started_at). A
// subscription that is active stays active and keeps working; any other
// becomes pending_login.
func (a *ClaudeSubscriptionAPI) MarkLoginStarted(ctx context.Context, ownerSubject, id string) error {
	uid, err := parseSubscriptionID(id)
	if err != nil {
		return ErrNoSubscription
	}
	n, err := a.q.MarkClaudeSubscriptionLoginStarted(ctx, sqlc.MarkClaudeSubscriptionLoginStartedParams{OwnerUserID: ownerSubject, ID: uid})
	return a.mark(ctx, n, err)
}

// MarkActive sets the status active with the account the login reported, and
// last_login_at, and ends the attempt (clears login_started_at and login_error_at). An empty email or org is stored as none.
func (a *ClaudeSubscriptionAPI) MarkActive(ctx context.Context, ownerSubject, id, accountEmail, accountOrg string) error {
	uid, err := parseSubscriptionID(id)
	if err != nil {
		return ErrNoSubscription
	}
	text := func(s string) pgtype.Text { return pgtype.Text{String: s, Valid: s != ""} }
	n, err := a.q.MarkClaudeSubscriptionActive(ctx, sqlc.MarkClaudeSubscriptionActiveParams{
		OwnerUserID: ownerSubject, ID: uid, AccountEmail: text(accountEmail), AccountOrg: text(accountOrg)})
	return a.mark(ctx, n, err)
}

// MarkSignedOutSince is MarkSignedOut for a run whose login failed (IMM-2958):
// it marks an active subscription signed out unless it was signed in again
// after since (the run's start), and says whether it did. A subscription that
// is not active already, or that is not the owner's, is false with no error.
func (a *ClaudeSubscriptionAPI) MarkSignedOutSince(ctx context.Context, ownerSubject, id string, since time.Time) (bool, error) {
	uid, err := parseSubscriptionID(id)
	if err != nil {
		return false, ErrNoSubscription
	}
	n, err := a.q.MarkClaudeSubscriptionSignedOutSince(ctx, sqlc.MarkClaudeSubscriptionSignedOutSinceParams{OwnerUserID: ownerSubject, ID: uid, Since: pgtype.Timestamptz{Time: since, Valid: true}})
	return n > 0, err
}

// MarkSignedOut sets the status signed_out from any status, forgets the
// account and ends any attempt.
func (a *ClaudeSubscriptionAPI) MarkSignedOut(ctx context.Context, ownerSubject, id string) error {
	uid, err := parseSubscriptionID(id)
	if err != nil {
		return ErrNoSubscription
	}
	n, err := a.q.MarkClaudeSubscriptionSignedOut(ctx, sqlc.MarkClaudeSubscriptionSignedOutParams{OwnerUserID: ownerSubject, ID: uid})
	return a.mark(ctx, n, err)
}

// MarkError records that the sign-in failed (login_error_at) and ends the
// attempt. An active subscription stays active; any other becomes error.
func (a *ClaudeSubscriptionAPI) MarkError(ctx context.Context, ownerSubject, id string) error {
	uid, err := parseSubscriptionID(id)
	if err != nil {
		return ErrNoSubscription
	}
	n, err := a.q.MarkClaudeSubscriptionError(ctx, sqlc.MarkClaudeSubscriptionErrorParams{OwnerUserID: ownerSubject, ID: uid})
	return a.mark(ctx, n, err)
}
