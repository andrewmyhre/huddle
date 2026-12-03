package db

import (
	"context"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	coredb "github.com/andrewmyhre/go-web-base/core/db"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// TestConversationImageMigration (IMM-2483): a conversation stored before
// migration 000013 reads no image (NULL, empty), which a launch takes as
// the stock image; a create stores the image id and reference, keyed or
// not; the id has no foreign key, so it outlives the catalog row; and the
// reference is bounded. Runs only where HUDDLE_TEST_DATABASE_URL is set
// (CI).
func TestConversationImageMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := testSchema(t)
	pool := testPool(t, cfg)

	full := AppMigration()
	before := fstest.MapFS{}
	entries, err := fs.ReadDir(full.FS, ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() >= "000013" {
			continue
		}
		b, err := fs.ReadFile(full.FS, e.Name())
		if err != nil {
			t.Fatal(err)
		}
		before[e.Name()] = &fstest.MapFile{Data: b}
	}
	if len(before) != 12 {
		t.Fatalf("%d migrations before 000013, want 12; the control is broken", len(before))
	}
	if err := coredb.MigrateWithConfig(ctx, cfg.ConnConfig, coredb.Migration{Name: full.Name, Table: full.Table, FS: before}); err != nil {
		t.Fatalf("migrate to 000012: %v", err)
	}
	seedDefaultOrganization(t, pool)
	const project, old = "44444444-4444-4444-8444-444444444451", "55555555-5555-4555-8555-555555555551"
	if _, err := pool.Exec(ctx, `INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id)
		VALUES ($1, 'imgs', 'Imgs', 'u1', false, $2)`, project, DefaultOrganization()); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO conversations (id, project_id, created_by, harness_kind, provider_name, model, status)
		VALUES ($1, $2, 'u1', 'claude-agent-sdk', 'p', 'm', 'idle')`, old, project); err != nil {
		t.Fatal(err)
	}
	migrateUp(t, cfg)

	q := sqlc.New(pool)
	uuid := func(s string) pgtype.UUID {
		t.Helper()
		var u pgtype.UUID
		if err := u.Scan(s); err != nil {
			t.Fatal(err)
		}
		return u
	}
	row, err := q.GetSession(ctx, uuid(old))
	if err != nil {
		t.Fatal(err)
	}
	if row.ImageID.Valid || row.ImageReference != "" {
		t.Errorf("a conversation from before 000013 = %v %q, want no image", row.ImageID, row.ImageReference)
	}

	// An image id the catalog never had: no foreign key, so a conversation
	// keeps its image after the catalog row is deleted.
	const gone = "66666666-6666-4666-8666-666666666661"
	ref := "192.168.77.10:30500/huddle-go-harness-python@sha256:" + strings.Repeat("a", 64)
	created, err := q.CreateSession(ctx, sqlc.CreateSessionParams{
		ID: uuid("55555555-5555-4555-8555-555555555552"), ProjectID: uuid(project), CreatedBy: "u1",
		HarnessKind: "claude-agent-sdk", ProviderName: "p", Model: "m", Status: "running",
		ImageID: uuid(gone), ImageReference: ref,
	})
	if err != nil {
		t.Fatalf("create with an image: %v", err)
	}
	if uuidText(created.ImageID) != gone || created.ImageReference != ref {
		t.Errorf("created = %v %q", created.ImageID, created.ImageReference)
	}
	if got, err := q.GetSession(ctx, created.ID); err != nil || uuidText(got.ImageID) != gone || got.ImageReference != ref {
		t.Errorf("read back = %v %q, %v", got.ImageID, got.ImageReference, err)
	}
	keyed, err := q.CreateSessionWithIdempotencyKey(ctx, sqlc.CreateSessionWithIdempotencyKeyParams{
		ID: uuid("55555555-5555-4555-8555-555555555553"), ProjectID: uuid(project), CreatedBy: "u1",
		HarnessKind: "claude-agent-sdk", ProviderName: "p", Model: "m", Status: "running",
		IdempotencyKey: pgtype.Text{String: "k", Valid: true}, RequestHash: make([]byte, 32),
		ImageID: uuid(stockImage), ImageReference: "192.168.77.10:30500/huddle-go-harness-claude:abc",
	})
	if err != nil || uuidText(keyed.ImageID) != stockImage || keyed.ImageReference != "192.168.77.10:30500/huddle-go-harness-claude:abc" {
		t.Errorf("keyed create = %v %q, %v", keyed.ImageID, keyed.ImageReference, err)
	}
	if _, err := q.CreateSession(ctx, sqlc.CreateSessionParams{
		ID: uuid("55555555-5555-4555-8555-555555555554"), ProjectID: uuid(project), CreatedBy: "u1",
		HarnessKind: "claude-agent-sdk", ProviderName: "p", Model: "m", Status: "running",
		ImageReference: strings.Repeat("r", 513),
	}); err == nil || !strings.Contains(err.Error(), "sessions_image_reference_check") {
		t.Errorf("a 513-character reference: %v, want the check", err)
	}
}
