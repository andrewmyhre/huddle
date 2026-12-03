package db

import (
	"context"
	"testing"
	"time"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// TestUserDirectory pins migration 000019 and db/query/users.sql (IMM-2202)
// against Postgres: the first sign-in inserts, a later one replaces each
// claim (an empty one too) and moves last_seen while first_seen stays, the
// lookup returns only subjects with a row, and the CHECK refuses an empty
// subject and any token:<name>. Every value is made up.
func TestUserDirectory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := testPool(t, testMigrated(t))
	q := sqlc.New(pool)
	const ada, bob = "700000000000000000001", "700000000000000000002"
	if err := q.UpsertUser(ctx, sqlc.UpsertUserParams{Subject: ada, Name: "Ada Example", Email: "ada@example.com", Picture: "https://example.com/a.png"}); err != nil {
		t.Fatal(err)
	}
	if err := q.UpsertUser(ctx, sqlc.UpsertUserParams{Subject: bob, Name: "Bob Example", Email: "bob@example.com"}); err != nil {
		t.Fatal(err)
	}
	rows, err := q.GetUsersBySubject(ctx, []string{ada})
	if err != nil || len(rows) != 1 {
		t.Fatalf("lookup = %v, %v", rows, err)
	}
	first := rows[0]
	if first.Name != "Ada Example" || first.Email != "ada@example.com" || first.Picture != "https://example.com/a.png" ||
		!first.FirstSeen.Valid || first.LastSeen.Time.Before(first.FirstSeen.Time) {
		t.Fatalf("first row %+v", first)
	}

	// The second sign-in, a moment later: every claim replaced, each on its
	// own (a SET term left out keeps the old value and fails one check).
	time.Sleep(20 * time.Millisecond)
	if err := q.UpsertUser(ctx, sqlc.UpsertUserParams{Subject: ada, Name: "Ada Lovelace-Example", Email: "", Picture: "https://example.com/a2.png"}); err != nil {
		t.Fatal(err)
	}
	rows, err = q.GetUsersBySubject(ctx, []string{ada, bob, "700000000000000000003", "token:ci"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Subject != ada || rows[1].Subject != bob {
		t.Fatalf("lookup of four = %+v, want ada and bob only", rows)
	}
	got := rows[0]
	if got.Name != "Ada Lovelace-Example" {
		t.Errorf("name %q, want replaced", got.Name)
	}
	if got.Email != "" {
		t.Errorf("email %q, want cleared (no longer verified)", got.Email)
	}
	if got.Picture != "https://example.com/a2.png" {
		t.Errorf("picture %q, want replaced", got.Picture)
	}
	if !got.FirstSeen.Time.Equal(first.FirstSeen.Time) {
		t.Errorf("first_seen moved: %v to %v", first.FirstSeen.Time, got.FirstSeen.Time)
	}
	if !got.LastSeen.Time.After(first.LastSeen.Time) {
		t.Errorf("last_seen %v not after %v", got.LastSeen.Time, first.LastSeen.Time)
	}
	if rows[1].Name != "Bob Example" || rows[1].Email != "bob@example.com" {
		t.Errorf("bob changed: %+v", rows[1])
	}

	for _, bad := range []string{"", "token:ci-agent"} {
		if err := q.UpsertUser(ctx, sqlc.UpsertUserParams{Subject: bad, Name: "x"}); err == nil {
			t.Errorf("subject %q stored, want the CHECK to refuse it", bad)
		}
	}
}
