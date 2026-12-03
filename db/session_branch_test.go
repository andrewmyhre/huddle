package db

import (
	"context"
	"strings"
	"testing"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/jackc/pgx/v5/pgtype"
)

// TestSessionBranch (IMM-2952): SetSessionBranch is fenced on the session's
// generation, upserts, and stores an empty branch; ListSessionBranches
// returns the non-empty branches of the ids asked for and no others; the row
// goes with the session; the column's length check refuses over 255 bytes.
func TestSessionBranch(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	ctx := context.Background()
	a := f.add(t, 1, f.pa1, "idle", "m", 1)
	b := f.add(t, 2, f.pa1, "idle", "m", 2)
	c := f.add(t, 3, f.pb1, "idle", "m", 3)
	set := func(id pgtype.UUID, gen int64, branch string) int64 {
		t.Helper()
		n, err := f.q.SetSessionBranch(ctx, sqlc.SetSessionBranchParams{SessionID: id, Generation: gen, Branch: branch})
		if err != nil {
			t.Fatalf("SetSessionBranch: %v", err)
		}
		return n
	}
	read := func(ids ...pgtype.UUID) map[pgtype.UUID]string {
		t.Helper()
		rows, err := f.q.ListSessionBranches(ctx, ids)
		if err != nil {
			t.Fatalf("ListSessionBranches: %v", err)
		}
		out := map[pgtype.UUID]string{}
		for _, r := range rows {
			out[r.SessionID] = r.Branch
		}
		return out
	}

	if n := set(a, 1, "feat/x"); n != 1 {
		t.Fatalf("first write stored %d rows", n)
	}
	set(b, 1, "main")
	set(c, 1, "other-org")
	// Only the ids asked for: c is a session of another project and is not returned.
	if got := read(a, b); len(got) != 2 || got[a] != "feat/x" || got[b] != "main" {
		t.Fatalf("read(a, b) = %v", got)
	}
	if got := read(); len(got) != 0 {
		t.Fatalf("read() = %v", got)
	}
	// An upsert replaces the branch.
	set(a, 1, "feat/y")
	if got := read(a); got[a] != "feat/y" {
		t.Fatalf("after the upsert: %v", got)
	}
	// A superseded run's write (an old generation) stores nothing.
	if n := set(a, 2, "stale"); n != 0 {
		t.Fatalf("a write with the wrong generation stored %d rows", n)
	}
	if got := read(a); got[a] != "feat/y" {
		t.Fatalf("a stale write changed the branch: %v", got)
	}
	// An empty branch is stored (the harness has none now) and not listed.
	if n := set(a, 1, ""); n != 1 {
		t.Fatalf("the empty write stored %d rows", n)
	}
	if got := read(a, b); len(got) != 1 || got[b] != "main" {
		t.Fatalf("an empty branch is listed: %v", got)
	}
	// A session that does not exist stores nothing.
	var ghost pgtype.UUID
	ghost.Valid, ghost.Bytes[0] = true, 0xee
	if n := set(ghost, 1, "x"); n != 0 {
		t.Fatalf("a write for a missing session stored %d rows", n)
	}
	// The cap: 255 bytes pass, 256 are refused by the table.
	if _, err := f.q.SetSessionBranch(ctx, sqlc.SetSessionBranchParams{SessionID: b, Generation: 1, Branch: strings.Repeat("z", 255)}); err != nil {
		t.Fatalf("255 bytes: %v", err)
	}
	if _, err := f.q.SetSessionBranch(ctx, sqlc.SetSessionBranchParams{SessionID: b, Generation: 1, Branch: strings.Repeat("z", 256)}); err == nil {
		t.Fatal("256 bytes were stored")
	}
	// The row goes with the session.
	if _, err := f.pool.Exec(ctx, `DELETE FROM sessions WHERE id = $1`, c); err != nil {
		t.Fatalf("delete session: %v", err)
	}
	var left int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM session_branches WHERE session_id = $1`, c).Scan(&left); err != nil || left != 0 {
		t.Fatalf("branch rows left after the session was deleted: %d, %v", left, err)
	}
}
