package db

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Bootstrap is the one-time first-sign-in Admin (IMM-2246). It is built
// over the same enforcer and pool the server uses.
type Bootstrap struct {
	Pool     *pgxpool.Pool
	Enforcer *Enforcer
}

// markBootstrapSQL writes the instance_bootstrap row once. A second write
// changes nothing and affects no row, which is how a loser knows it lost.
const markBootstrapSQL = `INSERT INTO instance_bootstrap (admin_subject) VALUES ($1) ON CONFLICT (id) DO NOTHING`

// ClaimFirstAdmin binds sub to the Admin role in the global domain if the
// instance has never had a global Admin, and reports whether it did.
// "Never" is the instance_bootstrap row, not the current bindings: once it
// exists, no later call wins, however many Admin bindings are removed. The
// claim also loses while any global Admin binding exists, row or no row.
//
// The check and both writes run under the binding lock, and the row's
// primary key decides between two callers that do not share this process
// (a second replica): of two inserts exactly one affects a row. The insert
// is a single autocommit statement, not a transaction held open across the
// binding write: the binding goes through the pool too, and losers parked
// on an open transaction could hold every connection the winner needs.
//
// If binding fails the row is deleted again, so an ordinary failure leaves
// the instance claimable. A crash between the two writes leaves the row
// without an Admin; that is the recovery case the design names, fixed by
// HUDDLE_ADMIN_SUB at startup.
func (b Bootstrap) ClaimFirstAdmin(ctx context.Context, sub string) (bool, error) {
	if err := checkAdminSub(sub); err != nil {
		return false, fmt.Errorf("first admin %q: %w", sub, err)
	}
	if sub == "" {
		return false, ErrEmptySubject
	}
	won := false
	err := b.Enforcer.Atomically(func() error {
		// An Admin binding that exists already, whoever wrote it (core's
		// own HUDDLE_ADMIN_SUB bootstrap records no claim row), means the
		// instance has an Admin: refuse, so the order of the two bootstraps
		// does not matter.
		admins, err := b.Enforcer.GetFilteredGroupingPolicy(1, AdminRole, Global)
		if err != nil {
			return fmt.Errorf("read global Admin bindings: %w", err)
		}
		if len(admins) > 0 {
			return nil
		}
		tag, err := b.Pool.Exec(ctx, markBootstrapSQL, sub)
		if err != nil {
			return fmt.Errorf("write instance_bootstrap: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return nil
		}
		if err := bindAdmin(b.Enforcer, sub); err != nil {
			// Undo the claim, with a context that outlives a cancelled request.
			if derr := unclaim(ctx, b.Pool, sub); derr != nil {
				return fmt.Errorf("bind first admin: %w (and clearing the claim: %v)", err, derr)
			}
			return fmt.Errorf("bind first admin: %w", err)
		}
		won = true
		return nil
	})
	return won, err
}

// markBootstrapped records that the instance has had an Admin, if it is not
// recorded already. NewEnforcer calls it after binding HUDDLE_ADMIN_SUB.
func markBootstrapped(ctx context.Context, pool *pgxpool.Pool, adminSub string) error {
	if _, err := pool.Exec(ctx, markBootstrapSQL, adminSub); err != nil {
		return fmt.Errorf("write instance_bootstrap: %w", err)
	}
	return nil
}

// unclaim deletes the row this claim wrote, and only that row: another
// process's HUDDLE_ADMIN_SUB bind may have written the row since. It uses a
// context that outlives a cancelled request.
func unclaim(ctx context.Context, pool *pgxpool.Pool, sub string) error {
	_, err := pool.Exec(context.WithoutCancel(ctx), `DELETE FROM instance_bootstrap WHERE admin_subject = $1`, sub)
	return err
}
