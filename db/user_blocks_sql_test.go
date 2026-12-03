package db

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Migration 000033 and the queries of IMM-2256, against Postgres.

// TestUsersBlockedPairConstraint: the pair CHECK refuses a half-set block.
func TestUsersBlockedPairConstraint(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	if _, err := pool.Exec(ctx, `INSERT INTO users (subject) VALUES ('u1'), ('u2')`); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		`UPDATE users SET blocked_at = now() WHERE subject = 'u1'`,                  // no blocker
		`UPDATE users SET blocked_by = 'admin' WHERE subject = 'u1'`,                // no time
		`UPDATE users SET blocked_at = now(), blocked_by = '' WHERE subject = 'u1'`, // empty blocker
	} {
		_, err := pool.Exec(ctx, bad)
		if err == nil || !strings.Contains(err.Error(), "users_blocked_pair") {
			t.Errorf("%s: err %v, want users_blocked_pair", bad, err)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE users SET blocked_at = now(), blocked_by = 'admin' WHERE subject = 'u1'`); err != nil {
		t.Fatalf("a complete block: %v", err)
	}
}

// TestUserBlockQueries pins each query of IMM-2256: BlockUser keeps the
// first block's time and blocker and finds no row for an unknown subject,
// UnblockUser clears both, IsSubjectBlocked and ListBlockedSubjects agree, a
// sign-in (UpsertUser) does not clear a block, ListUsersPage pages by
// subject, and DeleteInvitationsByInviter deletes that inviter's rows only.
func TestUserBlockQueries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := testPool(t, testMigrated(t))
	q := sqlc.New(pool)
	subs := []string{"a1", "a2", "a3", "a4", "a5"}
	for _, s := range subs {
		if err := q.UpsertUser(ctx, sqlc.UpsertUserParams{Subject: s, Name: "N " + s, Email: s + "@example.com"}); err != nil {
			t.Fatal(err)
		}
	}
	by := func(s string) pgtype.Text { return pgtype.Text{String: s, Valid: true} }

	if blocked, err := q.IsSubjectBlocked(ctx, "a2"); err != nil || blocked {
		t.Fatalf("a fresh user is blocked: %v, %v", blocked, err)
	}
	if blocked, err := q.IsSubjectBlocked(ctx, "nobody"); err != nil || blocked {
		t.Fatalf("a subject with no row is blocked: %v, %v", blocked, err)
	}
	first, err := q.BlockUser(ctx, sqlc.BlockUserParams{Subject: "a2", BlockedBy: by("admin1")})
	if err != nil {
		t.Fatal(err)
	}
	if !first.BlockedAt.Valid || first.BlockedBy.String != "admin1" || first.Name != "N a2" {
		t.Fatalf("block row %+v", first)
	}
	time.Sleep(20 * time.Millisecond)
	again, err := q.BlockUser(ctx, sqlc.BlockUserParams{Subject: "a2", BlockedBy: by("admin2")})
	if err != nil {
		t.Fatal(err)
	}
	if !again.BlockedAt.Time.Equal(first.BlockedAt.Time) || again.BlockedBy.String != "admin1" {
		t.Fatalf("a second block replaced the first: %+v vs %+v", again, first)
	}
	if _, err := q.BlockUser(ctx, sqlc.BlockUserParams{Subject: "nobody", BlockedBy: by("admin1")}); err == nil {
		t.Fatal("blocking a subject with no row succeeded")
	}
	if _, err := q.BlockUser(ctx, sqlc.BlockUserParams{Subject: "a4", BlockedBy: by("admin1")}); err != nil {
		t.Fatal(err)
	}
	if blocked, _ := q.IsSubjectBlocked(ctx, "a2"); !blocked {
		t.Fatal("IsSubjectBlocked false for a blocked user")
	}
	if blocked, _ := q.IsSubjectBlocked(ctx, "a3"); blocked {
		t.Fatal("IsSubjectBlocked true for someone else")
	}
	list, err := q.ListBlockedSubjects(ctx)
	if err != nil || !slices.Equal(list, []string{"a2", "a4"}) {
		t.Fatalf("blocked list %v, %v; want [a2 a4]", list, err)
	}

	// Sign-in records the user again and must not lift the block.
	if err := q.UpsertUser(ctx, sqlc.UpsertUserParams{Subject: "a2", Name: "Renamed"}); err != nil {
		t.Fatal(err)
	}
	if blocked, _ := q.IsSubjectBlocked(ctx, "a2"); !blocked {
		t.Fatal("UpsertUser cleared the block")
	}

	cleared, err := q.UnblockUser(ctx, "a2")
	if err != nil || cleared.BlockedAt.Valid || cleared.BlockedBy.Valid {
		t.Fatalf("unblock %+v, %v; want both cleared", cleared, err)
	}
	if _, err := q.UnblockUser(ctx, "nobody"); err == nil {
		t.Fatal("unblocking a subject with no row succeeded")
	}
	if list, _ := q.ListBlockedSubjects(ctx); !slices.Equal(list, []string{"a4"}) {
		t.Fatalf("blocked list after unblock %v, want [a4]", list)
	}

	// Paging: two at a time, by subject, from "" and after the last.
	page, err := q.ListUsersPage(ctx, sqlc.ListUsersPageParams{After: "", PageSize: 2})
	if err != nil || len(page) != 2 || page[0].Subject != "a1" || page[1].Subject != "a2" {
		t.Fatalf("first page %+v, %v", page, err)
	}
	page, err = q.ListUsersPage(ctx, sqlc.ListUsersPageParams{After: "a2", PageSize: 2})
	if err != nil || len(page) != 2 || page[0].Subject != "a3" || page[1].Subject != "a4" || !page[1].BlockedAt.Valid {
		t.Fatalf("second page %+v, %v; want a3 and a4 (blocked)", page, err)
	}
	page, err = q.ListUsersPage(ctx, sqlc.ListUsersPageParams{After: "a4", PageSize: 2})
	if err != nil || len(page) != 1 || page[0].Subject != "a5" {
		t.Fatalf("last page %+v, %v", page, err)
	}

	// Invitations: only the blocked user's, pending or expired.
	const orgID = "55555555-5555-4555-8555-555555555555"
	if _, err := pool.Exec(ctx, `INSERT INTO organizations (id, slug, name, created_by) VALUES ($1, 'alpha', 'Alpha', 'u1')`, orgID); err != nil {
		t.Fatal(err)
	}
	for i, row := range [][2]string{{"x1@example.com", "a4"}, {"x2@example.com", "a4"}, {"x3@example.com", "a3"}} {
		exp := "now() + interval '14 days'"
		if i == 1 {
			exp = "now() + interval '1 second'"
		}
		if _, err := pool.Exec(ctx, `INSERT INTO organization_invitations (id, organization_id, email, role, invited_by, created_at, expires_at)
			VALUES (gen_random_uuid(), $1, $2, 'Contributor', $3, now() - interval '1 minute', `+exp+`)`, orgID, row[0], row[1]); err != nil {
			t.Fatal(err)
		}
	}
	n, err := q.DeleteInvitationsByInviter(ctx, "a4")
	if err != nil || n != 2 {
		t.Fatalf("deleted %d invitations (%v), want a4's 2", n, err)
	}
	var left []string
	rows, err := pool.Query(ctx, `SELECT invited_by FROM organization_invitations`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		left = append(left, s)
	}
	rows.Close()
	if !slices.Equal(left, []string{"a3"}) {
		t.Fatalf("invitations left from %v, want only a3's", left)
	}
}
