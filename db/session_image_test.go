package db

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// TestChangeSessionImage (IMM-2780): the image, its reference and its audit
// row are one statement, fenced on the generation and the image read, only
// for a session with no harness, and updated_at stays. The audit kind is the
// one migration 000054 allows.
func TestChangeSessionImage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	project := testUUID(t, "99999999-9999-4999-8999-999999999999")
	newProject(t, pool, project, "test")
	image := testUUID(t, "11111111-1111-4111-8111-111111111111")
	id := testUUID(t, "22222222-2222-4222-8222-222222222222")
	createConversation(t, q, pool, id, project, "stopped")
	before, err := q.GetSession(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	args := func(audit string) sqlc.ChangeSessionImageParams {
		return sqlc.ChangeSessionImageParams{ImageID: image, ImageReference: "registry.invalid/python@sha256:1", ID: id,
			Generation: before.Generation, OldImageID: before.ImageID, OldImageReference: before.ImageReference,
			AuditID: testUUID(t, audit), ChangedBy: "u2", OldLabel: "stock", NewLabel: "python"}
	}
	audits := func() (n int, subject, actor string) {
		if err := pool.QueryRow(ctx, `SELECT count(*), coalesce(max(subject), ''), coalesce(max(actor), '') FROM project_audit_events WHERE kind = 'session_image'`).Scan(&n, &subject, &actor); err != nil {
			t.Fatal(err)
		}
		return
	}

	// A stale generation and a moved image are no row, and write nothing.
	stale := args("33333333-3333-4333-8333-333333333341")
	stale.Generation++
	if _, err := q.ChangeSessionImage(ctx, stale); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("stale generation = %v, want no rows", err)
	}
	moved := args("33333333-3333-4333-8333-333333333342")
	moved.OldImageReference = "other"
	if _, err := q.ChangeSessionImage(ctx, moved); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("moved image = %v, want no rows", err)
	}
	if n, _, _ := audits(); n != 0 {
		t.Fatalf("a fenced write left %d audit rows", n)
	}

	got, err := q.ChangeSessionImage(ctx, args("33333333-3333-4333-8333-333333333343"))
	if err != nil {
		t.Fatalf("ChangeSessionImage: %v", err)
	}
	if got.ImageID != image || got.ImageReference != "registry.invalid/python@sha256:1" || !got.UpdatedAt.Time.Equal(before.UpdatedAt.Time) {
		t.Fatalf("answered %+v, want the python image with updated_at unmoved", got)
	}
	if n, subject, actor := audits(); n != 1 || subject != "session "+id.String()+": stock to python" || actor != "u2" {
		t.Fatalf("audit = %d %q by %q", n, subject, actor)
	}

	// A session with a harness (running) is not touched.
	running := testUUID(t, "22222222-2222-4222-8222-222222222223")
	createConversation(t, q, pool, running, project, "running")
	r, err := q.GetSession(ctx, running)
	if err != nil {
		t.Fatal(err)
	}
	p := args("33333333-3333-4333-8333-333333333344")
	p.ID, p.Generation, p.OldImageID, p.OldImageReference = running, r.Generation, r.ImageID, r.ImageReference
	if _, err := q.ChangeSessionImage(ctx, p); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("running session = %v, want no rows", err)
	}
	if n, _, _ := audits(); n != 1 {
		t.Fatalf("a refused change wrote an audit row: %d", n)
	}
}
