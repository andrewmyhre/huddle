package db

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// Organizations (IMM-2182) sit above projects: every project belongs to
// exactly one (migration 000015).

// DefaultOrganizationID is the id of the organization migration 000015
// creates and moves every existing project into. The migration writes this
// literal; TestOrganizationsMigration pins that the two agree.
const DefaultOrganizationID = "00000000-0000-4000-8000-000000000001"

// InstallOrganizationID is the id of the reserved install organization
// (IMM-2725, docs/personal-organization.md option A), the only row that may
// set organizations.is_install. It owns the providers the Admin registers
// for the whole install. Migration 000037 writes this literal into its
// CHECKs and does not create the row; TestInstallOrganizationMigration pins
// that the two agree.
const InstallOrganizationID = "00000000-0000-4000-8000-0000000000ff"

// InstallOrganizationSlug is the slug of the install organization row, which
// plan item 1b creates. Migration 000037 does not create the row, and the
// slug check on organizations (^[a-z]([a-z0-9-]{0,38}[a-z0-9])?$) accepts
// it, so the guard is the API: OrganizationAPI.Create refuses it with 422
// (IMM-2726). An organization already holding it, made before this, would
// make 1b's insert fail on the unique slug; the dispatcher checks for one
// before 1b.
const InstallOrganizationSlug = "install"

// DefaultProjectLimit is how many projects an organization may hold until the
// install Admin sets its own limit (IMM-2849, migration 000059). A create
// past the limit is refused; an organization already over it keeps what it
// has.
const DefaultProjectLimit = 50

// DefaultOrganization is DefaultOrganizationID as a pgtype.UUID, for
// queries that take an organization_id.
func DefaultOrganization() pgtype.UUID {
	var id pgtype.UUID
	// The constant is a valid uuid; a scan failure is a programming error
	// that every test touching a project would show.
	if err := id.Scan(DefaultOrganizationID); err != nil {
		panic("db: DefaultOrganizationID is not a uuid: " + err.Error())
	}
	return id
}

// OrganizationStore is the organizations API's storage: the sqlc queries,
// plus the one write that needs a transaction.
type OrganizationStore struct {
	*sqlc.Queries
	Pool *pgxpool.Pool
	// RandomHex returns n random hex characters for a personal organization
	// slug. Nil means crypto/rand; tests set it to force a collision.
	RandomHex func(n int) (string, error)
}

// DeleteOrganizationWithBindings deletes organization id and every role
// binding stored in its domain in one transaction, and reports how many
// organizations it deleted (0 or 1). The casbin_rule table is in the same
// database as the organizations table, so either both go or neither does:
// a delete Postgres refuses because the organization still has projects
// (23001) leaves its bindings in place, and a binding delete that fails
// leaves the organization. It writes only the stored policy; the caller
// then updates the enforcer's in-memory copy (RemoveOrganizationBindings,
// which also sweeps a binding a concurrent Bind wrote after this commit).
func (s OrganizationStore) DeleteOrganizationWithBindings(ctx context.Context, id pgtype.UUID) (int64, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }() // a no-op after Commit
	q := s.Queries.WithTx(tx)
	n, err := q.DeleteOrganization(ctx, id)
	if err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, nil
	}
	if _, err := q.DeleteOrganizationBindings(ctx, OrganizationDomain(id)); err != nil {
		return 0, fmt.Errorf("delete organization bindings: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit: %w", err)
	}
	return n, nil
}

// CreateOrganizationWithOwner inserts the organization in arg and binds
// owner Organization Owner in its domain, in one transaction: the casbin_rule
// table is in the same database, so either both rows exist or neither does.
// A binding that cannot be written (including owner being refused by
// CheckGrantee) leaves no organization. It writes only the stored policy;
// the caller then reloads the enforcer's in-memory copy (ReloadBindings).
// It does not ask CanGrant: the creator holds nothing in an organization
// that did not exist a moment ago.
func (s OrganizationStore) CreateOrganizationWithOwner(ctx context.Context, arg sqlc.CreateOrganizationParams, owner string) (sqlc.Organization, error) {
	if err := CheckGrantee(owner); err != nil {
		return sqlc.Organization{}, err
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return sqlc.Organization{}, fmt.Errorf("begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }() // a no-op after Commit
	q := s.Queries.WithTx(tx)
	row, err := q.CreateOrganization(ctx, arg)
	if err != nil {
		return sqlc.Organization{}, err
	}
	err = q.InsertCasbinRule(ctx, sqlc.InsertCasbinRuleParams{
		Ptype: "g",
		V0:    pgtype.Text{String: owner, Valid: true},
		V1:    pgtype.Text{String: OrganizationOwnerRole, Valid: true},
		V2:    pgtype.Text{String: OrganizationDomain(row.ID), Valid: true},
	})
	if err != nil {
		return sqlc.Organization{}, fmt.Errorf("bind the creator Organization Owner: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return sqlc.Organization{}, fmt.Errorf("commit: %w", err)
	}
	return row, nil
}

// Personal organizations (IMM-2733, docs/personal-organization.md).
const (
	// PersonalOrganizationName is the name every personal organization gets.
	PersonalOrganizationName = "Personal"
	// PersonalOrganizationSlugPrefix starts every personal organization slug,
	// so none can collide with a page name in reservedSlugs.
	PersonalOrganizationSlugPrefix = "u-"
	// GeneralProjectName and GeneralProjectSlug name the project a personal
	// organization starts with.
	GeneralProjectName = "General"
	GeneralProjectSlug = "general"
)

// personalSlugHexLengths are the numbers of random hex characters the slug
// takes, shortest first. The first is the design's 12 (48 bits); a slug
// collision moves to the next. The slug is random and not derived from the
// subject: a hash of an email would let anyone confirm a guessed address
// offline, and the unique personal_owner column already makes the call
// idempotent. The longest fills the slug
// check's 40 characters with the prefix ("u-" and 36 hex).
var personalSlugHexLengths = []int{12, 16, 20, 24, 28, 32, 36}

// randomPersonalHex returns n random hex characters from crypto/rand.
func randomPersonalHex(n int) (string, error) {
	b := make([]byte, (n+1)/2)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b)[:n], nil
}

// EnsuredPersonalOrganization is what EnsurePersonalOrganization reports.
type EnsuredPersonalOrganization struct {
	Organization sqlc.Organization
	// Created is true when this call inserted the organization and wrote the
	// owner's Organization Owner binding. The caller then reloads the
	// enforcer's in-memory copy of the policy (ReloadBindings), as after
	// CreateOrganizationWithOwner.
	Created bool
	// BindingRestored is true when the organization already existed but its
	// owner no longer held the Organization Owner binding (blocking a user
	// strips their bindings, and unblocking does not restore them), and this
	// call wrote it again. The caller reloads the enforcer's bindings, as for
	// Created.
	BindingRestored bool
	// GeneralID is the id of the General project this call created, valid
	// only then (a fresh organization, or one left with no project). The
	// caller provisions its volumes, as ProjectAPI.create does.
	GeneralID pgtype.UUID
}

// PersonalProvisioner provisions General's storage inside the ensure
// transaction, the way ProjectAPI.create does. The store has no volume driver,
// so the caller supplies one; nil (Provision unset) provisions nothing.
type PersonalProvisioner struct {
	// Provision runs after General's row is inserted and before the commit.
	// An error rolls back the whole ensure (the organization, its Owner
	// binding and General), and EnsurePersonalOrganization returns it wrapped
	// in ErrProvision.
	Provision func(ctx context.Context, project pgtype.UUID) error
	// Remove undoes a Provision whose commit then failed. Optional.
	Remove func(ctx context.Context, project pgtype.UUID)
}

// ErrProvision wraps an error from PersonalProvisioner.Provision.
var ErrProvision = errors.New("provision the General project's volumes")

// EnsurePersonalOrganization returns owner's personal organization, creating
// it when owner has none. It is idempotent and safe under concurrent callers
// for one owner: the unique personal_owner column decides which insert wins,
// and the losers read the winner's row.
//
// A fresh insert, in the one transaction, also writes owner's Organization
// Owner binding (directly, not through Bind: the personal-organization guards
// refuse an organization-level binding there) and the General project. A
// later call creates General again only when the organization has no project
// at all, under a row lock (SELECT ... FOR UPDATE) so two callers cannot both
// create it. It does not check the sign-up mode: the caller refuses an
// unbound user in invite-only mode first, like OrganizationAPI.Create.
//
// The slug is "u-" plus random hex, so it reveals nothing about the subject.
// A slug collision (48 bits against another organization's slug) retries the
// whole transaction with more characters. It writes only the stored policy:
// call inside OrganizationBindings.Atomically, then reload bindings when
// Created, matching CreateOrganizationWithOwner.
func (s OrganizationStore) EnsurePersonalOrganization(ctx context.Context, owner string, prov PersonalProvisioner) (EnsuredPersonalOrganization, error) {
	if err := CheckGrantee(owner); err != nil {
		return EnsuredPersonalOrganization{}, err
	}
	for _, n := range personalSlugHexLengths {
		gen := s.RandomHex
		if gen == nil {
			gen = randomPersonalHex
		}
		suffix, err := gen(n)
		if err != nil {
			return EnsuredPersonalOrganization{}, fmt.Errorf("mint slug: %w", err)
		}
		res, err := s.ensurePersonalOrganization(ctx, owner, PersonalOrganizationSlugPrefix+suffix, prov)
		if err == nil {
			return res, nil
		}
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "organizations_slug_key" {
			continue
		}
		return EnsuredPersonalOrganization{}, err
	}
	return EnsuredPersonalOrganization{}, fmt.Errorf("no free personal organization slug for the subject after %d tries", len(personalSlugHexLengths))
}

func (s OrganizationStore) ensurePersonalOrganization(ctx context.Context, owner, slug string, prov PersonalProvisioner) (EnsuredPersonalOrganization, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return EnsuredPersonalOrganization{}, fmt.Errorf("begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }() // a no-op after Commit
	q := s.Queries.WithTx(tx)

	orgID, err := newUUID()
	if err != nil {
		return EnsuredPersonalOrganization{}, fmt.Errorf("mint organization id: %w", err)
	}
	var res EnsuredPersonalOrganization
	res.Organization, err = q.InsertPersonalOrganization(ctx, sqlc.InsertPersonalOrganizationParams{
		ID: orgID, Slug: slug, Name: PersonalOrganizationName, Owner: owner,
	})
	switch {
	case err == nil:
		res.Created = true
		err = q.InsertCasbinRule(ctx, sqlc.InsertCasbinRuleParams{
			Ptype: "g",
			V0:    pgtype.Text{String: owner, Valid: true},
			V1:    pgtype.Text{String: OrganizationOwnerRole, Valid: true},
			V2:    pgtype.Text{String: OrganizationDomain(res.Organization.ID), Valid: true},
		})
		if err != nil {
			return EnsuredPersonalOrganization{}, fmt.Errorf("bind the owner Organization Owner: %w", err)
		}
	case errors.Is(err, pgx.ErrNoRows):
		// The owner has one already (or a concurrent caller just made it,
		// and the insert waited for that transaction to finish).
		res.Organization, err = q.LockPersonalOrganization(ctx, pgtype.Text{String: owner, Valid: true})
		if err != nil {
			return EnsuredPersonalOrganization{}, fmt.Errorf("read the personal organization: %w", err)
		}
		// Under the row lock LockPersonalOrganization took: put back an Owner
		// binding that a block stripped, so the owner can read the organization.
		domain := OrganizationDomain(res.Organization.ID)
		var held bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM casbin_rule WHERE ptype = 'g' AND v0 = $1 AND v1 = $2 AND v2 = $3)`,
			owner, OrganizationOwnerRole, domain).Scan(&held); err != nil {
			return EnsuredPersonalOrganization{}, fmt.Errorf("read the owner's binding: %w", err)
		}
		if !held {
			err = q.InsertCasbinRule(ctx, sqlc.InsertCasbinRuleParams{
				Ptype: "g",
				V0:    pgtype.Text{String: owner, Valid: true},
				V1:    pgtype.Text{String: OrganizationOwnerRole, Valid: true},
				V2:    pgtype.Text{String: domain, Valid: true},
			})
			if err != nil {
				return EnsuredPersonalOrganization{}, fmt.Errorf("restore the owner's Organization Owner binding: %w", err)
			}
			res.BindingRestored = true
		}
	default:
		return EnsuredPersonalOrganization{}, err
	}

	n, err := q.CountOrganizationProjects(ctx, res.Organization.ID)
	if err != nil {
		return EnsuredPersonalOrganization{}, fmt.Errorf("count projects: %w", err)
	}
	if n == 0 {
		projectID, err := newUUID()
		if err != nil {
			return EnsuredPersonalOrganization{}, fmt.Errorf("mint project id: %w", err)
		}
		if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{
			ID: projectID, Slug: GeneralProjectSlug, Name: GeneralProjectName, CreatedBy: owner, OrganizationID: res.Organization.ID,
		}); err != nil {
			return EnsuredPersonalOrganization{}, fmt.Errorf("create the General project: %w", err)
		}
		res.GeneralID = projectID
		if prov.Provision != nil {
			if err := prov.Provision(ctx, projectID); err != nil {
				// The deferred Rollback removes the organization, the
				// binding and General, so a retry starts clean.
				if prov.Remove != nil {
					prov.Remove(ctx, projectID)
				}
				return EnsuredPersonalOrganization{}, fmt.Errorf("%w: %w", ErrProvision, err)
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		// Residual risk, the same trade-off as ProjectAPI.create makes: a
		// commit that returns an error after the server actually committed
		// (a connection lost on the reply) would have Remove delete the
		// volumes of a committed General, which a retry would then find
		// (it has a project, so nothing is provisioned again). That is rarer
		// than leaving orphaned volumes after every failed commit.
		if res.GeneralID.Valid && prov.Remove != nil {
			prov.Remove(ctx, res.GeneralID)
		}
		return EnsuredPersonalOrganization{}, fmt.Errorf("commit: %w", err)
	}
	return res, nil
}

// newUUID mints a random (version 4) UUID from crypto/rand.
func newUUID() (pgtype.UUID, error) {
	var u pgtype.UUID
	if _, err := rand.Read(u.Bytes[:]); err != nil {
		return u, err
	}
	u.Bytes[6] = u.Bytes[6]&0x0f | 0x40
	u.Bytes[8] = u.Bytes[8]&0x3f | 0x80
	u.Valid = true
	return u, nil
}
