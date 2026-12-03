package db

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// IMM-2618 against Postgres: the dismissal row, its comparison with the
// conversation's updated_at, and ListActivity's dismissed filter.

// TestDismissConversation: a failed or interrupted conversation is
// dismissed and a repeat is fine; any other status, and an unknown id, get
// no row.
func TestDismissConversation(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	ctx := context.Background()
	failed := f.add(t, 1, f.pa1, "failed", "m", 1)
	interrupted := f.add(t, 2, f.pa1, "interrupted", "m", 2)
	for _, id := range []pgtype.UUID{failed, interrupted, failed} {
		if got, err := f.q.DismissSession(ctx, id); err != nil || got != id {
			t.Fatalf("dismiss %v = %v, %v; want the id", id, got, err)
		}
	}
	for i, s := range []string{"running", "queued", "idle", "stopped"} {
		id := f.add(t, 10+i, f.pa1, s, "m", 3)
		if _, err := f.q.DismissSession(ctx, id); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("dismiss of %s = %v, want no rows", s, err)
		}
	}
	var unknown pgtype.UUID
	unknown.Valid = true
	if _, err := f.q.DismissSession(ctx, unknown); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("dismiss of an unknown id = %v, want no rows", err)
	}
}

// TestListDismissedConversationIDs: a dismissal holds until updated_at moves
// past it, and only the ids asked for are read.
func TestListDismissedConversationIDs(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	ctx := context.Background()
	a := f.add(t, 1, f.pa1, "failed", "m", 1)
	b := f.add(t, 2, f.pa1, "failed", "m", 2)
	c := f.add(t, 3, f.pa1, "failed", "m", 3)
	for _, id := range []pgtype.UUID{a, b} {
		if _, err := f.q.DismissSession(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	got, err := f.q.ListDismissedSessionIDs(ctx, []pgtype.UUID{a, b, c})
	if err != nil {
		t.Fatal(err)
	}
	wantSet(t, got, a, b)
	// b's status changes after its dismissal: the dismissal no longer holds.
	if _, err := f.pool.Exec(ctx, `UPDATE sessions SET updated_at = now() + interval '1 minute' WHERE id = $1`, b); err != nil {
		t.Fatal(err)
	}
	got, err = f.q.ListDismissedSessionIDs(ctx, []pgtype.UUID{a, b, c})
	if err != nil {
		t.Fatal(err)
	}
	wantSet(t, got, a)
	// Only the ids asked for.
	got, err = f.q.ListDismissedSessionIDs(ctx, []pgtype.UUID{c})
	if err != nil || len(got) != 0 {
		t.Errorf("read of only c = %v, %v; want none", got, err)
	}
}

func wantSet(t *testing.T, got []pgtype.UUID, want ...pgtype.UUID) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("ids = %v, want %v", got, want)
	}
	for _, w := range want {
		found := false
		for _, g := range got {
			found = found || g == w
		}
		if !found {
			t.Fatalf("ids = %v, want %v", got, want)
		}
	}
}

// TestListActivityDismissed: false lists the open and the not dismissed
// ended rows, true only the dismissed, null both.
func TestListActivityDismissed(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	ctx := context.Background()
	running := f.add(t, 1, f.pa1, "running", "m", 1)
	failedKept := f.add(t, 2, f.pa1, "failed", "m", 2)
	failedGone := f.add(t, 3, f.pa1, "failed", "m", 3)
	interruptedGone := f.add(t, 4, f.pa1, "interrupted", "m", 4)
	for _, id := range []pgtype.UUID{failedGone, interruptedGone} {
		if _, err := f.q.DismissSession(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	st := []string{"running", "queued", "idle", "failed", "interrupted"}
	no, yes := pgtype.Bool{Bool: false, Valid: true}, pgtype.Bool{Bool: true, Valid: true}
	wantIDs(t, f.list(t, sqlc.ListActivityParams{Statuses: st, Dismissed: no}), failedKept, running)
	wantIDs(t, f.list(t, sqlc.ListActivityParams{Statuses: st, Dismissed: yes}), interruptedGone, failedGone)
	wantIDs(t, f.list(t, sqlc.ListActivityParams{Statuses: st}), interruptedGone, failedGone, failedKept, running)
}
