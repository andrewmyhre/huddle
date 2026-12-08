package db

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// IMM-3136 against Postgres: the released mark of a session's repository
// workspace (migration 000114). It needs the test Postgres, like the rest of
// this package.

// TestSessionReposReleased: an idle or stopped session is marked and the mark
// reads back; a repeat is fine; running and queued sessions and unknown ids get
// none; clearing removes it; deleting the session deletes it.
func TestSessionReposReleased(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	ctx := context.Background()
	idle := f.add(t, 1, f.pa1, "idle", "m", 1)
	stopped := f.add(t, 2, f.pa1, "stopped", "m", 2)
	for _, id := range []pgtype.UUID{idle, stopped, idle} {
		if err := f.q.MarkSessionReposReleased(ctx, id); err != nil {
			t.Fatal(err)
		}
		if ts, err := f.q.GetSessionReposReleased(ctx, id); err != nil || !ts.Valid {
			t.Fatalf("read back = %v, %v; want a time", ts, err)
		}
	}
	for i, s := range []string{"running", "queued"} {
		id := f.add(t, 10+i, f.pa1, s, "m", 3)
		if err := f.q.MarkSessionReposReleased(ctx, id); err != nil {
			t.Fatal(err)
		}
		if _, err := f.q.GetSessionReposReleased(ctx, id); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("a %s session was marked released: %v", s, err)
		}
	}
	var unknown pgtype.UUID
	unknown.Valid = true
	if err := f.q.MarkSessionReposReleased(ctx, unknown); err != nil {
		t.Errorf("mark of an unknown id = %v, want nothing", err)
	}
	if err := f.q.ClearSessionReposReleased(ctx, idle); err != nil {
		t.Fatal(err)
	}
	if _, err := f.q.GetSessionReposReleased(ctx, idle); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("a cleared mark still reads: %v", err)
	}
	if _, err := f.pool.Exec(ctx, `DELETE FROM sessions WHERE id = $1`, stopped); err != nil {
		t.Fatal(err)
	}
	if _, err := f.q.GetSessionReposReleased(ctx, stopped); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("the mark outlived its session: %v", err)
	}
}
