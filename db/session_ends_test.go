package db

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// endedAt is session id's session_ends stamp, false when it has none.
func (f *activityFixture) endedAt(t *testing.T, id pgtype.UUID) (time.Time, bool) {
	t.Helper()
	var at time.Time
	err := f.pool.QueryRow(context.Background(), `SELECT ended_at FROM session_ends WHERE session_id = $1`, id).Scan(&at)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return time.Time{}, false
	case err != nil:
		t.Fatalf("read session_ends: %v", err)
	}
	return at, true
}

// setStatus writes status the way a run does (SetSessionStatus is fenced on
// the generation, which these rows keep at their first).
func (f *activityFixture) setStatus(t *testing.T, id pgtype.UUID, status string) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `UPDATE sessions SET status = $2, updated_at = now() WHERE id = $1`, id, status); err != nil {
		t.Fatalf("set status: %v", err)
	}
}

// TestSessionEndsTriggers (IMM-3115, migration 000114): a child stamps
// session_ends when it moves into stopped or failed, or is created there; a
// write that keeps its status keeps the stamp; leaving those statuses drops it;
// a top-level session never has a row; deleting the child deletes its row.
func TestSessionEndsTriggers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newActivityFixture(t)
	root := f.add(t, 1, f.pa1, "running", "m", 1)
	child, err := f.child(t, 2, f.pa1, root, "running", "t1")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := f.endedAt(t, child.ID); ok {
		t.Error("a running child has a session_ends row")
	}
	f.setStatus(t, child.ID, "stopped")
	first, ok := f.endedAt(t, child.ID)
	if !ok {
		t.Fatal("a stopped child has no session_ends row")
	}
	// A rename and a status write that keeps stopped leave the stamp alone.
	if _, err := f.pool.Exec(ctx, `UPDATE sessions SET title = 'renamed', updated_at = now() WHERE id = $1`, child.ID); err != nil {
		t.Fatal(err)
	}
	f.setStatus(t, child.ID, "stopped")
	if at, _ := f.endedAt(t, child.ID); !at.Equal(first) {
		t.Errorf("ended_at moved from %v to %v on writes that kept the status", first, at)
	}
	for _, status := range []string{"idle", "interrupted", "queued", "running"} {
		f.setStatus(t, child.ID, "failed")
		if _, ok := f.endedAt(t, child.ID); !ok {
			t.Fatal("a failed child has no session_ends row")
		}
		f.setStatus(t, child.ID, status)
		if _, ok := f.endedAt(t, child.ID); ok {
			t.Errorf("a child back in %s keeps its session_ends row", status)
		}
	}
	// Created already failed (a launch that failed at once).
	born, err := f.child(t, 3, f.pa1, root, "failed", "t2")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := f.endedAt(t, born.ID); !ok {
		t.Error("a child created failed has no session_ends row")
	}
	f.setStatus(t, root, "stopped")
	if _, ok := f.endedAt(t, root); ok {
		t.Error("a top-level session has a session_ends row")
	}
	if _, err := f.pool.Exec(ctx, `DELETE FROM sessions WHERE id = $1`, born.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.endedAt(t, born.ID); ok {
		t.Error("a deleted child's session_ends row outlived it")
	}
}

// TestListExpiredChildSessions (IMM-3115): only children stopped or failed
// since before the retention are listed, oldest end first, up to the limit; a
// recent end, a top-level session and a child whose status no longer reads
// ended (a stale stamp) are not.
func TestListExpiredChildSessions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newActivityFixture(t)
	root := f.add(t, 1, f.pa1, "stopped", "m", 1)
	mk := func(n int, status string) pgtype.UUID {
		c, err := f.child(t, n, f.pa1, root, "running", "")
		if err != nil {
			t.Fatal(err)
		}
		f.setStatus(t, c.ID, status)
		return c.ID
	}
	older, old, recent := mk(2, "stopped"), mk(3, "failed"), mk(4, "stopped")
	idle := mk(5, "idle")
	for id, ago := range map[pgtype.UUID]string{older: "3 hours", old: "2 hours", recent: "10 minutes"} {
		if _, err := f.pool.Exec(ctx, `UPDATE session_ends SET ended_at = now() - $2::interval WHERE session_id = $1`, id, ago); err != nil {
			t.Fatal(err)
		}
	}
	// A stale stamp on an idle child (written by hand): its status rules.
	if _, err := f.pool.Exec(ctx, `INSERT INTO session_ends (session_id, ended_at) VALUES ($1, now() - interval '5 hours')`, idle); err != nil {
		t.Fatal(err)
	}
	// And the root, ended long ago, but top-level.
	if _, err := f.pool.Exec(ctx, `UPDATE sessions SET updated_at = now() - interval '5 hours' WHERE id = $1`, root); err != nil {
		t.Fatal(err)
	}
	got, err := f.q.ListExpiredChildSessions(ctx, sqlc.ListExpiredChildSessionsParams{RetentionSeconds: time.Hour.Seconds(), RowLimit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []pgtype.UUID{older, old}) {
		t.Errorf("expired = %v, want the 3-hour then the 2-hour child", got)
	}
	one, err := f.q.ListExpiredChildSessions(ctx, sqlc.ListExpiredChildSessionsParams{RetentionSeconds: time.Hour.Seconds(), RowLimit: 1})
	if err != nil || !slices.Equal(one, []pgtype.UUID{older}) {
		t.Errorf("limit 1 = %v, %v; want the oldest", one, err)
	}
	// The unended count the sweep holds a child for.
	grand, err := f.child(t, 6, f.pa1, older, "idle", "")
	if err != nil {
		t.Fatal(err)
	}
	if n, err := f.q.CountUnendedSessionDescendants(ctx, older); err != nil || n != 1 {
		t.Errorf("unended below = %d, %v; want 1", n, err)
	}
	f.setStatus(t, grand.ID, "stopped")
	if n, err := f.q.CountUnendedSessionDescendants(ctx, older); err != nil || n != 0 {
		t.Errorf("unended below once it stopped = %d, %v; want 0", n, err)
	}
	ends, err := f.q.ListSessionChildEnds(ctx, root)
	if err != nil || len(ends) != 4 {
		t.Errorf("child ends = %d rows, %v; want 4 (three ended children and the stale idle one)", len(ends), err)
	}
}
