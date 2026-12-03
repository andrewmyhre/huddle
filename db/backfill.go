package db

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// PersonalOrganizationBackfill is the backfills row name of the one-shot job
// that gives every existing user a personal organization (IMM-2740,
// docs/personal-organization.md, plan item 3h).
const PersonalOrganizationBackfill = "personal_organization"

// backfillLockKey is the advisory lock key of a startup backfill: one pod
// runs it while the others skip it. It is distinct from policyLockKey, which
// the run takes (through Atomically) for every ensure.
const backfillLockKey int64 = 0x6875646c_62666c6c

// Backfills reads and writes the completion records of one-shot startup jobs
// and finds the users such a job covers.
type Backfills struct {
	Pool *pgxpool.Pool
}

// Done reports whether the named backfill has a completion record.
func (b Backfills) Done(ctx context.Context, name string) (bool, error) {
	var done bool
	if err := b.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM backfills WHERE name = $1)`, name).Scan(&done); err != nil {
		return false, fmt.Errorf("read the backfill record: %w", err)
	}
	return done, nil
}

// Complete records the named backfill as done. Recording twice keeps the first
// time.
func (b Backfills) Complete(ctx context.Context, name string) error {
	if _, err := b.Pool.Exec(ctx, `INSERT INTO backfills (name) VALUES ($1) ON CONFLICT (name) DO NOTHING`, name); err != nil {
		return fmt.Errorf("record the backfill: %w", err)
	}
	return nil
}

// UnblockedSubjects lists the subjects of every user who is not blocked, in
// a stable order. A blocked user is skipped by the backfill: blocking strips
// their bindings, and the ensure call restores a personal one only for an
// unblocked owner.
func (b Backfills) UnblockedSubjects(ctx context.Context) ([]string, error) {
	rows, err := b.Pool.Query(ctx, `SELECT subject FROM users WHERE blocked_at IS NULL ORDER BY first_seen, subject`)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// WithLock runs fn while holding the backfill advisory lock on a connection of
// its own, and reports whether it ran. When another pod holds the lock it
// returns false and a nil error without waiting: that pod is doing the work.
// The lock is released when the connection closes, so a crash releases it too.
func (b Backfills) WithLock(ctx context.Context, fn func(context.Context) error) (bool, error) {
	conn, err := b.Pool.Acquire(ctx)
	if err != nil {
		return false, fmt.Errorf("acquire a connection: %w", err)
	}
	// Hijack takes the connection out of the pool, and closing it ends the
	// session, which drops the session-level lock even if an unlock failed.
	raw := conn.Hijack()
	defer func() { _ = raw.Close(context.WithoutCancel(ctx)) }()
	var got bool
	if err := raw.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, backfillLockKey).Scan(&got); err != nil {
		return false, fmt.Errorf("take the backfill lock: %w", err)
	}
	if !got {
		return false, nil
	}
	return true, fn(ctx)
}
