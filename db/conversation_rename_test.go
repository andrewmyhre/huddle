package db

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// TestRenameConversation (IMM-2610): the title and its audit row are one
// statement, a repeat audits nothing, updated_at stays, and another project's
// conversation is no row.
func TestRenameConversation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	project := testUUID(t, "99999999-9999-4999-8999-999999999999")
	other := testUUID(t, "99999999-9999-4999-8999-999999999998")
	newProject(t, pool, project, "test")
	newProject(t, pool, other, "other")
	id := testUUID(t, "22222222-2222-4222-8222-222222222222")
	createConversation(t, q, pool, id, project, "idle")
	before, err := q.GetSession(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	audit := func(n string) sqlc.RenameSessionParams {
		return sqlc.RenameSessionParams{ID: id, ProjectID: project, Title: n,
			AuditID: testUUID(t, "33333333-3333-4333-8333-33333333333"+n[len(n)-1:]), RenamedBy: "u2"}
	}

	got, err := q.RenameSession(ctx, audit("Fix1"))
	if err != nil {
		t.Fatalf("RenameConversation: %v", err)
	}
	if got.Title != "Fix1" || got.PreviousTitle != before.Title {
		t.Fatalf("rename = %+v, want Fix1 replacing %q", got, before.Title)
	}
	after, err := q.GetSession(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if after.Title != "Fix1" || !after.UpdatedAt.Time.Equal(before.UpdatedAt.Time) {
		t.Fatalf("stored title %q, updated_at %v -> %v; want Fix1 and no move", after.Title, before.UpdatedAt, after.UpdatedAt)
	}
	count := func() (n int, subject, actor string) {
		if err := pool.QueryRow(ctx, `SELECT count(*), coalesce(max(subject), ''), coalesce(max(actor), '') FROM project_audit_events WHERE kind = 'conversation_title'`).Scan(&n, &subject, &actor); err != nil {
			t.Fatal(err)
		}
		return
	}
	if n, subject, actor := count(); n != 1 || subject != "conversation "+id.String()+": renamed to Fix1" || actor != "u2" {
		t.Fatalf("audit = %d %q by %q", n, subject, actor)
	}

	// A repeat changes nothing and writes no audit row.
	if _, err := q.RenameSession(ctx, audit("Fix1")); err != nil {
		t.Fatal(err)
	}
	if n, _, _ := count(); n != 1 {
		t.Fatalf("a repeat wrote an audit row: %d", n)
	}

	// Another project's id is no row, and nothing is written.
	_, err = q.RenameSession(ctx, sqlc.RenameSessionParams{ID: id, ProjectID: other, Title: "Hijack", AuditID: testUUID(t, "33333333-3333-4333-8333-333333333339"), RenamedBy: "u2"})
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("rename through another project = %v, want no rows", err)
	}
	if now, _ := q.GetSession(ctx, id); now.Title != "Fix1" {
		t.Fatalf("title = %q after a refused rename", now.Title)
	}
	if n, _, _ := count(); n != 1 {
		t.Fatalf("a refused rename wrote an audit row: %d", n)
	}
}
