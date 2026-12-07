package db

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// IMM-2652 against Postgres: the parent link of a conversation another one
// started (IMM-2650), its constraints, the cascade on delete and the restart
// sweep. They run in CI; there is no Postgres on the agent host.

// child inserts a conversation that parent started, with status, through
// CreateChildConversation. n fixes the id.
func (f *activityFixture) child(t *testing.T, n int, project, parent pgtype.UUID, status, toolCall string) (sqlc.Session, error) {
	t.Helper()
	var id pgtype.UUID
	id.Bytes[15] = byte(n)
	id.Bytes[6], id.Bytes[8] = 0x40, 0x80
	id.Valid = true
	arg := sqlc.CreateChildSessionParams{
		ID: id, ProjectID: project, CreatedBy: "u1", HarnessKind: "h", ProviderName: "p", Model: "m", Status: status,
		ParentID: parent,
	}
	if toolCall != "" {
		arg.ParentToolCallID = pgtype.Text{String: toolCall, Valid: true}
	}
	row, err := f.q.CreateChildSession(context.Background(), arg)
	return sqlc.Session(row), err
}

// TestCreateChildConversation: a root has no parent and depth 0, as every row
// stored before the migration; a child takes its parent's depth plus one, in
// the statement, so a grandchild is at 2; a parent of another project, or
// none, gives no rows and stores nothing.
func TestCreateChildConversation(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	ctx := context.Background()
	root := f.add(t, 1, f.pa1, "running", "m", 1)
	got, err := f.q.GetSession(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	if got.ParentSessionID.Valid || got.ParentToolCallID.Valid || got.Depth != 0 {
		t.Fatalf("root = parent %v tool call %v depth %d, want NULL, NULL, 0", got.ParentSessionID, got.ParentToolCallID, got.Depth)
	}
	c, err := f.child(t, 2, f.pa1, root, "running", "toolu_1")
	if err != nil {
		t.Fatal(err)
	}
	if c.ParentSessionID != root || c.ParentToolCallID.String != "toolu_1" || c.Depth != 1 {
		t.Errorf("child = parent %v tool call %v depth %d, want %v, toolu_1, 1", c.ParentSessionID, c.ParentToolCallID, c.Depth, root)
	}
	g, err := f.child(t, 3, f.pa1, c.ID, "running", "")
	if err != nil {
		t.Fatal(err)
	}
	if g.Depth != 2 || g.ParentToolCallID.Valid {
		t.Errorf("grandchild = depth %d tool call %v, want 2 and none", g.Depth, g.ParentToolCallID)
	}
	if _, err := f.child(t, 4, f.pa2, root, "running", ""); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("child in another project than its parent = %v, want no rows", err)
	}
	var unknown pgtype.UUID
	unknown.Valid = true
	unknown.Bytes[0] = 0xee
	if _, err := f.child(t, 5, f.pa1, unknown, "running", ""); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("child of an unknown parent = %v, want no rows", err)
	}
	var n int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM sessions`).Scan(&n); err != nil || n != 3 {
		t.Errorf("%d conversations stored (%v), want 3: a refused child stores nothing", n, err)
	}
}

// TestConversationParentConstraints: the table refuses what the query cannot
// produce, each term of each check on its own: a depth with no parent, a
// parent at depth 0, a tool call with no parent, and a conversation that is
// its own parent.
func TestConversationParentConstraints(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	ctx := context.Background()
	root := f.add(t, 1, f.pa1, "running", "m", 1)
	other := f.add(t, 2, f.pa1, "running", "m", 2)
	for name, set := range map[string]string{
		"depth without a parent":   `depth = 1`,
		"parent at depth zero":     `parent_session_id = $2`,
		"tool call without parent": `parent_tool_call_id = 'toolu_x'`,
		"its own parent":           `parent_session_id = id, depth = 1`,
	} {
		args := []any{other}
		if name == "parent at depth zero" {
			args = append(args, root)
		}
		_, err := f.pool.Exec(ctx, `UPDATE sessions SET `+set+` WHERE id = $1`, args...)
		if sqlState(err) != "23514" {
			t.Errorf("%s: error %v (state %q), want a check violation 23514", name, err, sqlState(err))
		}
	}
	// A child at depth -1: it has a parent, so only the depth check can refuse it.
	if _, err := f.pool.Exec(ctx, `UPDATE sessions SET parent_session_id = $2, depth = -1 WHERE id = $1`, other, root); sqlState(err) != "23514" {
		t.Errorf("a child at depth -1: %v, want 23514", err)
	}
	var missing pgtype.UUID
	missing.Valid = true
	missing.Bytes[0] = 0xee
	if _, err := f.pool.Exec(ctx, `UPDATE sessions SET parent_session_id = $2, depth = 1 WHERE id = $1`, other, missing); sqlState(err) != "23503" {
		t.Errorf("a parent that does not exist: %v, want a foreign key violation 23503", err)
	}
}

// TestDeletingAParentDeletesItsChildren: a child goes with its parent, to any
// depth, and a sibling tree is untouched. Through DeleteConversation, the
// query the API uses, once the parent is no longer running.
func TestDeletingAParentDeletesItsChildren(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	ctx := context.Background()
	root := f.add(t, 1, f.pa1, "idle", "m", 1)
	c, err := f.child(t, 2, f.pa1, root, "stopped", "")
	if err != nil {
		t.Fatal(err)
	}
	g, err := f.child(t, 3, f.pa1, c.ID, "stopped", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []pgtype.UUID{c.ID, g.ID} {
		if _, err := f.pool.Exec(ctx, `INSERT INTO session_messages (session_id, n, prompt_id, prompt, sent_at, created_by) VALUES ($1, 1, 'p1', 'x', now(), 'u1')`, id); err != nil {
			t.Fatal(err)
		}
		if _, err := f.pool.Exec(ctx, `INSERT INTO session_events (session_id, seq, received_at, kind, event) VALUES ($1, 1, now(), 'message', '{}')`, id); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := f.q.CountSessionDescendants(ctx, root); err != nil || n != 2 {
		t.Fatalf("descendants of the root = %d, %v; want 2 (the child and the grandchild)", n, err)
	}
	keep := f.add(t, 4, f.pa1, "idle", "m", 2)
	keepChild, err := f.child(t, 5, f.pa1, keep, "stopped", "")
	if err != nil {
		t.Fatal(err)
	}
	if n, err := f.q.DeleteSession(ctx, sqlc.DeleteSessionParams{ID: root, ProjectID: f.pa1}); err != nil || n != 1 {
		t.Fatalf("delete = %d, %v; want 1 row", n, err)
	}
	for name, id := range map[string]pgtype.UUID{"child": c.ID, "grandchild": g.ID} {
		if _, err := f.q.GetSession(ctx, id); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("%s after its parent's delete = %v, want gone", name, err)
		}
	}
	var rows int
	if err := f.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM session_messages WHERE session_id = ANY ($1)) + (SELECT count(*) FROM session_events WHERE session_id = ANY ($1))`,
		[]pgtype.UUID{c.ID, g.ID}).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("%d messages and events of the deleted children remain (%v), want 0", rows, err)
	}
	for name, id := range map[string]pgtype.UUID{"sibling root": keep, "sibling's child": keepChild.ID} {
		if _, err := f.q.GetSession(ctx, id); err != nil {
			t.Errorf("%s: %v, want kept", name, err)
		}
	}
}

// TestRestartSweepFailsOrphanedChildren: the sweep of the previous server's
// running conversations fails a running or queued child (its parent died with
// the server and nothing can resume it) while it is single-reply, as a
// dispatched child is, keeps its summary, and still takes the next
// generation; a running root is interrupted with the rollout reason; a child
// that already ended is left as it is. Kills: a sweep that treats a child as
// a root interrupts it.
func TestRestartSweepFailsOrphanedChildren(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	ctx := context.Background()
	root := f.add(t, 1, f.pa1, "running", "m", 1)
	running, err := f.child(t, 2, f.pa1, root, "running", "toolu_1")
	if err != nil {
		t.Fatal(err)
	}
	queued, err := f.child(t, 3, f.pa1, root, "queued", "toolu_2")
	if err != nil {
		t.Fatal(err)
	}
	idle, err := f.child(t, 4, f.pa1, root, "idle", "toolu_3")
	if err != nil {
		t.Fatal(err)
	}
	// A dispatched child is single-reply (CreateChildSession).
	if _, err := f.pool.Exec(ctx, `UPDATE sessions SET single_reply = true WHERE id = ANY ($1)`, []pgtype.UUID{running.ID, queued.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE sessions SET summary = '{"messages":2}' WHERE id = $1`, running.ID); err != nil {
		t.Fatal(err)
	}
	single := f.add(t, 9, f.pa1, "running", "m", 1)
	if _, err := f.pool.Exec(ctx, `UPDATE sessions SET single_reply = true WHERE id = $1`, single); err != nil {
		t.Fatal(err)
	}
	if n, err := f.q.MarkRunningSessionsInterrupted(ctx); err != nil || n != 4 {
		t.Fatalf("sweep = %d, %v; want 5 rows (the root, the single-reply root, the running child and the queued one)", n, err)
	}
	read := func(id pgtype.UUID) sqlc.Session {
		c, err := f.q.GetSession(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	if c := read(root); c.Status != "interrupted" || c.Generation != 2 || !strings.Contains(string(c.Summary), `"end_reason": "rollout"`) {
		t.Errorf("root = %s at generation %d summary %s, want interrupted at 2 with end_reason rollout", c.Status, c.Generation, c.Summary)
	}
	if c := read(single); c.Status != "failed" || c.Generation != 2 || strings.Contains(string(c.Summary), "rollout") {
		t.Errorf("single-reply root = %s at generation %d summary %s, want failed at 2 with no rollout reason", c.Status, c.Generation, c.Summary)
	}
	for name, id := range map[string]pgtype.UUID{"running child": running.ID, "queued child": queued.ID} {
		if c := read(id); c.Status != "failed" || c.Generation != 2 {
			t.Errorf("%s = %s at generation %d, want failed at 2", name, c.Status, c.Generation)
		}
	}
	if c := read(running.ID); string(c.Summary) != `{"messages": 2}` {
		t.Errorf("failed child's summary = %s, want it kept (no rollout reason: it cannot be resumed)", c.Summary)
	}
	if c := read(idle.ID); c.Status != "idle" || c.Generation != 1 {
		t.Errorf("idle child = %s at generation %d, want untouched", c.Status, c.Generation)
	}
}

// TestDeleteSessionRefusedWhileADescendantRuns: the delete guard of
// IMM-3101. A parent with a running child, at any depth, deletes 0 rows and
// keeps the whole tree; once the child has stopped the delete removes it.
func TestDeleteSessionRefusedWhileADescendantRuns(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	ctx := context.Background()
	root := f.add(t, 1, f.pa1, "idle", "m", 1)
	c, err := f.child(t, 2, f.pa1, root, "stopped", "")
	if err != nil {
		t.Fatal(err)
	}
	g, err := f.child(t, 3, f.pa1, c.ID, "running", "")
	if err != nil {
		t.Fatal(err)
	}
	if n, err := f.q.DeleteSession(ctx, sqlc.DeleteSessionParams{ID: root, ProjectID: f.pa1}); err != nil || n != 0 {
		t.Fatalf("delete with a running grandchild = %d, %v; want 0 rows", n, err)
	}
	for name, id := range map[string]pgtype.UUID{"parent": root, "child": c.ID, "grandchild": g.ID} {
		if _, err := f.q.GetSession(ctx, id); err != nil {
			t.Errorf("%s after the refused delete: %v, want kept", name, err)
		}
	}
	if _, err := f.pool.Exec(ctx, `UPDATE sessions SET status = 'stopped' WHERE id = $1`, g.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := f.q.DeleteSession(ctx, sqlc.DeleteSessionParams{ID: root, ProjectID: f.pa1}); err != nil || n != 1 {
		t.Fatalf("delete once the grandchild stopped = %d, %v; want 1 row", n, err)
	}
	if _, err := f.q.GetSession(ctx, g.ID); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("grandchild after the delete = %v, want gone", err)
	}
}

// TestListConversationParentLinks: only the children among the ids asked
// for come back, with their parent, tool call and depth.
func TestListConversationParentLinks(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	ctx := context.Background()
	root := f.add(t, 1, f.pa1, "running", "m", 1)
	c, err := f.child(t, 2, f.pa1, root, "running", "toolu_1")
	if err != nil {
		t.Fatal(err)
	}
	g, err := f.child(t, 3, f.pa1, c.ID, "running", "")
	if err != nil {
		t.Fatal(err)
	}
	notAsked, err := f.child(t, 4, f.pa1, root, "running", "")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := f.q.ListSessionParentLinks(ctx, []pgtype.UUID{root, c.ID, g.ID})
	if err != nil {
		t.Fatal(err)
	}
	got := map[pgtype.UUID]sqlc.ListSessionParentLinksRow{}
	for _, r := range rows {
		got[r.ID] = r
	}
	if len(got) != 2 {
		t.Fatalf("links for %d conversations, want the 2 children among the 3 asked for (not the root, not %v)", len(got), notAsked.ID)
	}
	if r := got[c.ID]; r.ParentSessionID != root || r.ParentToolCallID.String != "toolu_1" || r.Depth != 1 {
		t.Errorf("child link = %+v", r)
	}
	if r := got[g.ID]; r.ParentSessionID != c.ID || r.ParentToolCallID.Valid || r.Depth != 2 {
		t.Errorf("grandchild link = %+v", r)
	}
}

// TestCreateChildSessionStoresItsProfileWithTheRow: the launch profile of a
// child (IMM-2883) is written by the same statement as its row, so a child
// never exists without it; a child with no profile has no row; a refused
// create (a parent of another project) stores neither.
func TestCreateChildSessionStoresItsProfileWithTheRow(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	ctx := context.Background()
	root := f.add(t, 1, f.pa1, "running", "m", 1)
	mk := func(n int, project pgtype.UUID, profile string) (sqlc.CreateChildSessionRow, error) {
		var id pgtype.UUID
		id.Bytes[15] = byte(n)
		id.Bytes[6], id.Bytes[8] = 0x40, 0x80
		id.Valid = true
		return f.q.CreateChildSession(ctx, sqlc.CreateChildSessionParams{
			ID: id, ProjectID: project, CreatedBy: "u1", HarnessKind: "h", ProviderName: "p", Model: "m", Status: "running",
			ParentID: root, Profile: profile, ProfileTier: "organization",
			ProfileAllowedTools: []string{"Read", "Bash"}, ProfileSystemPrompt: "lean",
		})
	}
	with, err := mk(2, f.pa1, "coder")
	if err != nil {
		t.Fatal(err)
	}
	// The profile as resolved at dispatch (IMM-2892): name, tier, tools and
	// prompt are all stored, for a resume to reapply.
	if got, err := f.q.GetSessionProfile(ctx, with.ID); err != nil || got.Profile != "coder" || got.Tier != "organization" ||
		len(got.AllowedTools) != 2 || got.AllowedTools[0] != "Read" || got.AllowedTools[1] != "Bash" || got.SystemPrompt != "lean" {
		t.Errorf("profile of the coder child = %+v, %v; want coder / organization / Read,Bash / lean", got, err)
	}
	without, err := mk(3, f.pa1, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.q.GetSessionProfile(ctx, without.ID); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("profile of a child with none: err = %v, want no rows", err)
	}
	if _, err := mk(4, f.pb1, "coder"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("create under a parent of another project: err = %v, want no rows", err)
	}
	var id pgtype.UUID
	id.Bytes[15] = 4
	id.Bytes[6], id.Bytes[8] = 0x40, 0x80
	id.Valid = true
	if _, err := f.q.GetSessionProfile(ctx, id); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("a refused create left a profile row: err = %v", err)
	}
}

// TestMigration107RestoresSingleReplyOnChildren: a child IMM-3101 reopened
// (single_reply false) goes back to single-reply, a root and a child already
// single-reply are untouched, and running it again changes nothing.
func TestMigration107RestoresSingleReplyOnChildren(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	ctx := context.Background()
	root := f.add(t, 1, f.pa1, "idle", "m", 1)
	reopened, err := f.child(t, 2, f.pa1, root, "stopped", "toolu_1")
	if err != nil {
		t.Fatal(err)
	}
	kept, err := f.child(t, 3, f.pa1, root, "stopped", "toolu_2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE sessions SET single_reply = false WHERE id = ANY ($1)`, []pgtype.UUID{reopened.ID, kept.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE sessions SET single_reply = true WHERE id = $1`, kept.ID); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile("migrations/000107_children_single_reply.sql")
	if err != nil {
		t.Fatal(err)
	}
	up := strings.SplitN(strings.SplitN(string(body), "-- +goose Up", 2)[1], "-- +goose Down", 2)[0]
	for i := 0; i < 2; i++ {
		if _, err := f.pool.Exec(ctx, up); err != nil {
			t.Fatalf("run %d: %v", i+1, err)
		}
		for name, id := range map[string]pgtype.UUID{"reopened child": reopened.ID, "kept child": kept.ID} {
			if c, err := f.q.GetSession(ctx, id); err != nil || !c.SingleReply {
				t.Errorf("run %d: %s single_reply = %v (%v), want true", i+1, name, c.SingleReply, err)
			}
		}
		if c, err := f.q.GetSession(ctx, root); err != nil || c.SingleReply {
			t.Errorf("run %d: root single_reply = %v (%v), want false", i+1, c.SingleReply, err)
		}
	}
}
