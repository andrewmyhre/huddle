package server

import (
	"context"
	"errors"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The default permission mode above the project (IMM-2928). A new session
// starts in the nearest tier that is set: its project's own default
// (permissionmode.go), then its organization's, then the install's, then ask.
//
//   - The organization's is under /orgs/{orgID}/permission-mode and needs
//     what the tier already needs to store an always-allow rule,
//     OrganizationPermissionRules (Read to see it, Create to change it): an
//     Organization Admin. Turning Auto on for every project is that kind of
//     decision, so it is not Organizations: Patch.
//   - The install's is under /admin/permission-mode and needs
//     InstallPermissionRules the same way: the global Admin.
//   - Every write, including going back to inherit, needs Create: an
//     organization that inherits an install Auto is as wide as setting it.
//   - No token holds either, and every handler refuses one.
//   - A change is audited as kind permission_mode, in the organization's audit
//     or the instance's, with the mode it replaced.
//
// The default is copied into a session at create and nowhere else (see
// SessionAPI.inheritDefaultPermissionMode): changing it never moves a running
// session, resume does not read it, and a dispatched sub-agent copies its
// parent's mode.

const (
	// OrganizationPermissionModePath reads and sets an organization's default.
	OrganizationPermissionModePath = OrganizationPath + "/permission-mode"
	// AdminPermissionModePath reads and sets the install's default.
	AdminPermissionModePath = APIPrefix + "/admin/permission-mode"
)

// tierModeStore is what the API reads through; *pgTierModeStore is Postgres
// and a test uses a fake.
type tierModeStore interface {
	GetOrganization(ctx context.Context, id pgtype.UUID) (sqlc.Organization, error)
	GetOrganizationPermissionMode(ctx context.Context, organizationID pgtype.UUID) (pgtype.Text, error)
	GetInstallPermissionMode(ctx context.Context) (pgtype.Text, error)
	// inTx runs fn in one transaction, committed only when fn returns nil.
	inTx(ctx context.Context, fn func(tierModeTx) error) error
}

// tierModeTx is a write's transaction: the lock, the read of the mode it
// replaces, the write and its audit.
type tierModeTx interface {
	LockOrganizationForInstructions(ctx context.Context, id pgtype.UUID) (pgtype.UUID, error)
	LockInstallPermissionMode(ctx context.Context) error
	GetOrganizationPermissionMode(ctx context.Context, organizationID pgtype.UUID) (pgtype.Text, error)
	SetOrganizationPermissionMode(ctx context.Context, arg sqlc.SetOrganizationPermissionModeParams) error
	GetInstallPermissionMode(ctx context.Context) (pgtype.Text, error)
	SetInstallPermissionMode(ctx context.Context, mode pgtype.Text) error
	InsertOrganizationAuditEvent(ctx context.Context, arg sqlc.InsertOrganizationAuditEventParams) error
	InsertInstanceAuditEvent(ctx context.Context, arg sqlc.InsertInstanceAuditEventParams) error
}

type pgTierModeStore struct {
	*sqlc.Queries
	pool *pgxpool.Pool
}

func (s pgTierModeStore) inTx(ctx context.Context, fn func(tierModeTx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return fn(sqlc.New(tx)) })
}

// TierPermissionModeAPI serves the organization and install default
// permission mode routes.
type TierPermissionModeAPI struct {
	store tierModeStore
	log   *zap.Logger
}

// NewTierPermissionModeAPI returns the handlers. pool is used only when a
// handler runs, so the OpenAPI command passes nil.
func NewTierPermissionModeAPI(pool *pgxpool.Pool, log *zap.Logger) *TierPermissionModeAPI {
	if log == nil {
		log = zap.NewNop()
	}
	a := &TierPermissionModeAPI{log: log.With(zap.String("scope", logging.ScopeAPI))}
	if pool != nil {
		a.store = pgTierModeStore{Queries: sqlc.New(pool), pool: pool}
	}
	return a
}

func (a *TierPermissionModeAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Error(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("could not " + what)
}

// TierPermissionModeOutput is the response of the organization and install routes.
type TierPermissionModeOutput struct {
	Body struct {
		PermissionDefaultBody
		PreviousMode string `json:"previous_mode,omitempty" required:"false" enum:"ask,accept_edits,auto,inherit" doc:"On a write: this tier's own default before it (inherit when it had none)."`
	}
}

// OrganizationPermissionModeInput names an organization.
type OrganizationPermissionModeInput struct {
	OrgID string `path:"orgID" doc:"The organization's id or its slug."`
}

// SetOrganizationPermissionModeInput is the request of PUT /api/v1/orgs/{orgID}/permission-mode.
type SetOrganizationPermissionModeInput struct {
	OrgID string `path:"orgID" doc:"The organization's id or its slug."`
	Body  TierPermissionModeFields
}

// SetInstallPermissionModeInput is the request of PUT /api/v1/admin/permission-mode.
type SetInstallPermissionModeInput struct {
	Body TierPermissionModeFields
}

// TierPermissionModeFields is the body of a write at either tier.
type TierPermissionModeFields struct {
	Mode *string `json:"mode" required:"false" nullable:"true" doc:"ask, accept_edits or auto. Null (or absent) clears this tier's own default, so it inherits."`
}

// resolveOrg is the organization a route names, 404 for the install
// organization (the guard answers 404 for its id on every /orgs/{orgID}
// route, IMM-2726) and for one that does not exist.
func (a *TierPermissionModeAPI) resolveOrg(ctx context.Context, raw string) (pgtype.UUID, error) {
	id, err := routeOrganization(ctx, raw)
	if err != nil {
		return pgtype.UUID{}, err
	}
	if uuidString(id) == db.InstallOrganizationID {
		return pgtype.UUID{}, errNoSuchOrganization()
	}
	if _, err := a.store.GetOrganization(ctx, id); errors.Is(err, pgx.ErrNoRows) {
		return pgtype.UUID{}, errNoSuchOrganization()
	} else if err != nil {
		return pgtype.UUID{}, a.internal(ctx, "read organization", err)
	}
	return id, nil
}

func (a *TierPermissionModeAPI) installMode(ctx context.Context) (pgtype.Text, error) {
	m, err := a.store.GetInstallPermissionMode(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return pgtype.Text{}, nil
	} else if err != nil {
		return pgtype.Text{}, a.internal(ctx, "read the install permission mode", err)
	}
	return m, nil
}

func (a *TierPermissionModeAPI) orgMode(ctx context.Context, org pgtype.UUID) (pgtype.Text, error) {
	m, err := a.store.GetOrganizationPermissionMode(ctx, org)
	if errors.Is(err, pgx.ErrNoRows) {
		return pgtype.Text{}, nil
	} else if err != nil {
		return pgtype.Text{}, a.internal(ctx, "read the organization permission mode", err)
	}
	return m, nil
}

// GetOrganization is GET /api/v1/orgs/{orgID}/permission-mode.
func (a *TierPermissionModeAPI) GetOrganization(ctx context.Context, in *OrganizationPermissionModeInput) (*TierPermissionModeOutput, error) {
	if err := refuseToken(ctx, "read an organization's default permission mode"); err != nil {
		return nil, err
	}
	org, err := a.resolveOrg(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	return a.orgOutput(ctx, org)
}

func (a *TierPermissionModeAPI) orgOutput(ctx context.Context, org pgtype.UUID) (*TierPermissionModeOutput, error) {
	own, err := a.orgMode(ctx, org)
	if err != nil {
		return nil, err
	}
	inst, err := a.installMode(ctx)
	if err != nil {
		return nil, err
	}
	out := &TierPermissionModeOutput{}
	out.Body.PermissionDefaultBody = permissionDefaultBody(own, pgtype.Text{}, own, inst, PermissionDefaultOrganization)
	return out, nil
}

// GetInstall is GET /api/v1/admin/permission-mode.
func (a *TierPermissionModeAPI) GetInstall(ctx context.Context, _ *struct{}) (*TierPermissionModeOutput, error) {
	if err := refuseToken(ctx, "read the install's default permission mode"); err != nil {
		return nil, err
	}
	return a.installOutput(ctx)
}

func (a *TierPermissionModeAPI) installOutput(ctx context.Context) (*TierPermissionModeOutput, error) {
	own, err := a.installMode(ctx)
	if err != nil {
		return nil, err
	}
	out := &TierPermissionModeOutput{}
	out.Body.PermissionDefaultBody = permissionDefaultBody(own, pgtype.Text{}, pgtype.Text{}, own, PermissionDefaultInstall)
	return out, nil
}

// parseTierMode is the mode a body names: null is inherit, anything else must
// be one of the three.
func parseTierMode(f TierPermissionModeFields) (pgtype.Text, error) {
	if f.Mode == nil {
		return pgtype.Text{}, nil
	}
	if !validPermissionMode(*f.Mode) {
		return pgtype.Text{}, huma.Error422UnprocessableEntity("mode must be ask, accept_edits or auto, or null to inherit")
	}
	return pgtype.Text{String: *f.Mode, Valid: true}, nil
}

func modeLabel(t pgtype.Text) string {
	if !t.Valid {
		return "inherit"
	}
	return t.String
}

// SetOrganization is PUT /api/v1/orgs/{orgID}/permission-mode.
func (a *TierPermissionModeAPI) SetOrganization(ctx context.Context, in *SetOrganizationPermissionModeInput) (*TierPermissionModeOutput, error) {
	by, err := ruleActor(ctx, "set an organization's default permission mode")
	if err != nil {
		return nil, err
	}
	mode, err := parseTierMode(in.Body)
	if err != nil {
		return nil, err
	}
	org, err := a.resolveOrg(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	var prev pgtype.Text
	err = a.store.inTx(ctx, func(tx tierModeTx) error {
		// The row lock makes two changes run one after the other, so each
		// audit row names the mode its own change replaced.
		if _, err := tx.LockOrganizationForInstructions(ctx, org); errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchOrganization()
		} else if err != nil {
			return a.internal(ctx, "lock organization", err)
		}
		cur, err := tx.GetOrganizationPermissionMode(ctx, org)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return a.internal(ctx, "read the organization permission mode", err)
		}
		prev = cur
		if err := tx.SetOrganizationPermissionMode(ctx, sqlc.SetOrganizationPermissionModeParams{OrganizationID: org, Mode: mode}); err != nil {
			return a.internal(ctx, "set the organization permission mode", err)
		}
		if prev == mode {
			return nil // a repeat changes nothing and is not audited
		}
		id, err := newUUID()
		if err != nil {
			return a.internal(ctx, "mint audit id", err)
		}
		if err := tx.InsertOrganizationAuditEvent(ctx, sqlc.InsertOrganizationAuditEventParams{ID: id, OrganizationID: org, Actor: by,
			Kind: "permission_mode", Action: tierModeAction(mode), Subject: "organization default: " + modeLabel(prev) + " -> " + modeLabel(mode)}); err != nil {
			return a.internal(ctx, "write organization audit event", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	a.log.Info("organization permission mode set", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("organization", uuidString(org)), zap.String("from", modeLabel(prev)), zap.String("to", modeLabel(mode)), zap.String("by", by))
	out, err := a.orgOutput(ctx, org)
	if err != nil {
		return nil, err
	}
	out.Body.PreviousMode = modeLabel(prev)
	return out, nil
}

// tierModeAction is the audit action of a write: set for a mode, delete for
// back to inherit (the install's audit calls them patch and delete).
func tierModeAction(mode pgtype.Text) string {
	if mode.Valid {
		return "set"
	}
	return "delete"
}

// SetInstall is PUT /api/v1/admin/permission-mode.
func (a *TierPermissionModeAPI) SetInstall(ctx context.Context, in *SetInstallPermissionModeInput) (*TierPermissionModeOutput, error) {
	by, err := ruleActor(ctx, "set the install's default permission mode")
	if err != nil {
		return nil, err
	}
	mode, err := parseTierMode(in.Body)
	if err != nil {
		return nil, err
	}
	var prev pgtype.Text
	err = a.store.inTx(ctx, func(tx tierModeTx) error {
		if err := tx.LockInstallPermissionMode(ctx); err != nil {
			return a.internal(ctx, "lock the install permission mode", err)
		}
		cur, err := tx.GetInstallPermissionMode(ctx)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return a.internal(ctx, "read the install permission mode", err)
		}
		prev = cur
		if err := tx.SetInstallPermissionMode(ctx, mode); err != nil {
			return a.internal(ctx, "set the install permission mode", err)
		}
		if prev == mode {
			return nil
		}
		id, err := newUUID()
		if err != nil {
			return a.internal(ctx, "mint audit id", err)
		}
		action := "patch"
		if !mode.Valid {
			action = "delete"
		}
		if err := tx.InsertInstanceAuditEvent(ctx, sqlc.InsertInstanceAuditEventParams{ID: id, Actor: by,
			Kind: "permission_mode", Action: action, Subject: "install default: " + modeLabel(prev) + " -> " + modeLabel(mode)}); err != nil {
			return a.internal(ctx, "write instance audit event", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	a.log.Info("install permission mode set", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("from", modeLabel(prev)), zap.String("to", modeLabel(mode)), zap.String("by", by))
	out, err := a.installOutput(ctx)
	if err != nil {
		return nil, err
	}
	out.Body.PreviousMode = modeLabel(prev)
	return out, nil
}
