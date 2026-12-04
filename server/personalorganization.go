package server

import (
	"context"
	"errors"
	"sort"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/settings"
)

// The personal organization (IMM-2734, docs/personal-organization.md):
// POST /api/v1/me/personal-organization makes the caller's own organization
// and its General project the first time, and returns the same one after.

// PersonalOrganizationPath is the idempotent ensure route.
const PersonalOrganizationPath = MePath + "/personal-organization"

// PersonalOrganizations is the store behind the ensure route
// (db.OrganizationStore.EnsurePersonalOrganization).
type PersonalOrganizations interface {
	EnsurePersonalOrganization(ctx context.Context, owner string, prov db.PersonalProvisioner) (db.EnsuredPersonalOrganization, error)
}

// WithPersonalOrganizations enables the ensure route; without it the route
// answers 503.
func (o *OrganizationAPI) WithPersonalOrganizations(p PersonalOrganizations) *OrganizationAPI {
	o.personalStore = p
	return o
}

// WithVolumes makes the ensure route provision the new General project's
// claims, as ProjectAPI.create does. Without it General has no storage.
func (o *OrganizationAPI) WithVolumes(v ProjectVolumes) *OrganizationAPI {
	o.volumes = v
	return o
}

// WithExtraVolumes makes the ensure route's rollback remove the General
// project's extra claims too (IMM-3030).
func (o *OrganizationAPI) WithExtraVolumes(v ProjectExtraVolumes) *OrganizationAPI {
	o.extras = v
	return o
}

// requireSignupBinding is the invite-only gate for a write that makes a
// signed-in user an Owner of something new: in any mode but open the caller
// must already hold a binding somewhere, so a user whose last binding was
// removed while their session lived cannot make themselves one. Every error
// reading bindings is a refusal, as at sign-in. msg is the 403 text.
//
// OrganizationAPI.Create and EnsurePersonal both call it, and IMM-2735's
// sign-in rule that a personal binding does not count belongs here too: it
// is the one place a write route decides "bound".
func (o *OrganizationAPI) requireSignupBinding(ctx context.Context, sub, msg string) error {
	if o.signup == settings.SignupOpen {
		return nil
	}
	bound, err := o.bindings.HasBinding(sub)
	if err != nil {
		o.log.Warn("read the caller's bindings failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	}
	if err != nil || !bound {
		return huma.Error403Forbidden(msg)
	}
	return nil
}

// EnsurePersonal is POST /api/v1/me/personal-organization. It answers 200
// with the caller's personal organization, creating it, its Owner binding and
// its General project on the first call. In invite-only mode the caller must
// hold a binding somewhere first (403), before anything is written.
func (o *OrganizationAPI) EnsurePersonal(ctx context.Context, _ *struct{}) (*OrganizationOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("not signed in")
	}
	if o.personalStore == nil {
		return nil, huma.Error503ServiceUnavailable("personal organizations are not available")
	}
	if err := o.requireSignupBinding(ctx, s.UserID, "a personal organization needs an invitation to an organization"); err != nil {
		return nil, err
	}
	var res db.EnsuredPersonalOrganization
	// The binding lock keeps the ensure and the reload from interleaving with
	// a delete or another binding change, as in Create. Provision runs inside
	// the ensure transaction, as ProjectAPI.create does: a failure rolls the
	// organization, its binding and General back, so a retry starts clean.
	err := o.bindings.Atomically(func() error {
		var err error
		res, err = o.personalStore.EnsurePersonalOrganization(ctx, s.UserID, o.generalProvisioner(ctx))
		if errors.Is(err, db.ErrProvision) {
			return errVolumes()
		}
		if err != nil {
			return o.writeError(ctx, "ensure personal organization", err)
		}
		return o.reloadAfterEnsure(ctx, s.UserID, res)
	})
	if err != nil {
		return nil, err
	}
	return &OrganizationOutput{Body: organizationFromRow(res.Organization)}, nil
}

// reloadAfterEnsure loads the Owner row an ensure that wrote one put straight
// into casbin_rule, retrying once, then adding it to the in-memory policy, so
// the owner is never left without a binding the store already holds. Call it
// inside Atomically. It does nothing when the ensure wrote nothing.
func (o *OrganizationAPI) reloadAfterEnsure(ctx context.Context, owner string, res db.EnsuredPersonalOrganization) error {
	if !res.Created && !res.BindingRestored {
		return nil
	}
	if err := o.bindings.Reload(); err != nil {
		o.log.Warn("reload after ensure failed; retrying", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
		if err := o.bindings.Reload(); err != nil {
			if err := o.bindings.AddInMemory(owner, db.OrganizationOwnerRole, db.OrganizationDomain(res.Organization.ID)); err != nil {
				return o.internal(ctx, "load the owner's Owner binding", err)
			}
		}
	}
	return nil
}

// refusePersonalDelete is the Owner's side of deleting a personal
// organization: 409, because the ensure call would recreate it. The global
// Admin (Organizations: Delete globally, as the cascade needs) may delete one,
// for abuse. A missing organization falls through to Delete's own 404.
func (o *OrganizationAPI) refusePersonalDelete(ctx context.Context, id pgtype.UUID) error {
	org, err := o.store.GetOrganization(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return o.internal(ctx, "read organization", err)
	}
	if !org.PersonalOwner.Valid {
		return nil
	}
	if s, ok := SessionFromContext(ctx); ok && o.can(ctx, s.UserID, db.Scope{}, Organizations, Delete) {
		return nil
	}
	return huma.Error409Conflict("a personal organization cannot be deleted by its owner")
}

// generalProvisioner provisions General's claims inside the ensure
// transaction; the zero value (no volume driver) provisions nothing.
func (o *OrganizationAPI) generalProvisioner(ctx context.Context) db.PersonalProvisioner {
	if o.volumes == nil {
		return db.PersonalProvisioner{}
	}
	return db.PersonalProvisioner{
		Provision: func(_ context.Context, id pgtype.UUID) error {
			project := uuidString(id)
			pctx, cancel := context.WithTimeout(ctx, volumeTimeout)
			defer cancel()
			if err := o.volumes.Provision(pctx, project); err != nil {
				o.log.Warn("provision the General project's volumes failed",
					zap.String("request_id", RequestIDFromContext(ctx)), zap.String("project", project), zap.Error(err))
				return err
			}
			return nil
		},
		Remove: func(_ context.Context, id pgtype.UUID) {
			project := uuidString(id)
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), volumeTimeout)
			defer cancel()
			if err := o.volumes.Remove(rctx, project); err != nil {
				o.log.Error("remove volumes of a General project that was not created failed; delete its claims by hand",
					zap.String("request_id", RequestIDFromContext(ctx)), zap.String("project", project),
					zap.String("selector", "huddle-go/project="+project), zap.Error(err))
			}
			removeExtraClaims(ctx, o.log, o.extras, project, "remove the extra volumes of a General project that was not created failed; delete its claims by hand")
		},
	}
}

// personalFirst moves the caller's own personal organization to the front of
// orgs, keeping the rest in their order (slug). Another user's personal
// organization, which the Admin lists, stays among the rest.
func personalFirst(orgs []Organization, sub string, rows []sqlc.Organization) {
	own := map[string]bool{}
	for _, r := range rows {
		if r.PersonalOwner.Valid && r.PersonalOwner.String == sub {
			own[uuidString(r.ID)] = true
		}
	}
	if len(own) == 0 {
		return
	}
	sort.SliceStable(orgs, func(i, j int) bool { return own[orgs[i].ID] && !own[orgs[j].ID] })
}

// errPersonalNoMembers is the 409 for an organization-level binding or
// invitation in a personal organization, which is its owner's alone.
func errPersonalNoMembers() error {
	return huma.Error409Conflict("a personal organization has no members besides its owner")
}

// refusePersonalOrgLevelBinding refuses a binding or an invitation made in a
// personal organization itself (scope names no project). Members join its
// projects, not the organization (docs/personal-organization.md, 3b and 3g).
func refusePersonalOrgLevelBinding(org sqlc.Organization, scope db.Scope) error {
	if org.PersonalOwner.Valid && scope.Project == "" {
		return errPersonalNoMembers()
	}
	return nil
}

// refusePersonalOwnerUnbind refuses removing the owner's Organization Owner
// binding from their own personal organization, whoever the caller is: only a
// block strips it (AdminUserAPI.Block, through RemoveBindingsOf, not Unbind),
// and the ensure call puts it back for an unblocked owner.
func refusePersonalOwnerUnbind(org sqlc.Organization, scope db.Scope, subject, role string) error {
	if org.PersonalOwner.Valid && scope.Project == "" && subject == org.PersonalOwner.String && role == db.OrganizationOwnerRole {
		return huma.Error409Conflict("the owner's Owner binding in their own personal organization cannot be removed")
	}
	return nil
}
