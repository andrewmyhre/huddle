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

// stockImage is the builtin catalog entry migration 000012 seeds
// (server.StockImageID).
const stockImage = "00000000-0000-4000-8000-000000000001"

// TestImageCatalogMigration (IMM-2482): a project that exists before
// migration 000012 allows the stock image as its default after it, a project
// CreateProject makes afterwards does too, and the tables' constraints hold:
// one builtin row, one default per project, a non-builtin reference must be
// a digest, a catalog image a project allows cannot be deleted, and the
// audit tables take kind image. Runs only where HUDDLE_TEST_DATABASE_URL is
// set (CI).
func TestImageCatalogMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := testSchema(t)
	pool := testPool(t, cfg)

	// Migrate to 000011 only, with one project, then the rest.
	full := AppMigration()
	before := fstest.MapFS{}
	entries, err := fs.ReadDir(full.FS, ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() >= "000012" {
			continue
		}
		b, err := fs.ReadFile(full.FS, e.Name())
		if err != nil {
			t.Fatal(err)
		}
		before[e.Name()] = &fstest.MapFile{Data: b}
	}
	if len(before) != 11 {
		t.Fatalf("%d migrations before 000012, want 11; the control is broken", len(before))
	}
	if err := coredb.MigrateWithConfig(ctx, cfg.ConnConfig, coredb.Migration{Name: full.Name, Table: full.Table, FS: before}); err != nil {
		t.Fatalf("migrate to 000011: %v", err)
	}
	if tableExists(t, pool, schemaName(cfg), "harness_images") {
		t.Fatal("harness_images exists before 000012; the control is broken")
	}
	seedDefaultOrganization(t, pool)
	const old = "44444444-4444-4444-8444-444444444441"
	if _, err := pool.Exec(ctx, `INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id)
		VALUES ($1, 'old', 'Old', 'u1', false, $2)`, old, DefaultOrganization()); err != nil {
		t.Fatal(err)
	}
	migrateUp(t, cfg)

	q := sqlc.New(pool)
	defaults := func(project string) []string {
		t.Helper()
		var id pgtype.UUID
		if err := id.Scan(project); err != nil {
			t.Fatal(err)
		}
		rows, err := q.ListProjectImages(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range rows {
			s := uuidText(r.ID)
			if r.IsDefault {
				s += " default"
			}
			if r.Builtin {
				s += " builtin"
			}
			out = append(out, s)
		}
		return out
	}
	want := stockImage + " default builtin"
	if got := defaults(old); len(got) != 1 || got[0] != want {
		t.Errorf("the existing project's images = %v, want [%s]", got, want)
	}

	var fresh pgtype.UUID
	if err := fresh.Scan("44444444-4444-4444-8444-444444444442"); err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: fresh, Slug: "fresh", Name: "Fresh", CreatedBy: "u2", OrganizationID: DefaultOrganization()}); err != nil {
		t.Fatal(err)
	}
	if got := defaults(uuidText(fresh)); len(got) != 1 || got[0] != want {
		t.Errorf("a new project's images = %v, want [%s]", got, want)
	}
	var by string
	if err := pool.QueryRow(ctx, `SELECT created_by FROM project_images WHERE project_id = $1`, fresh).Scan(&by); err != nil || by != "u2" {
		t.Errorf("the new project's stock row was allowed by %q (%v), want its creator u2", by, err)
	}

	const digest = "@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	const custom = "55555555-5555-4555-8555-555555555551"
	for _, c := range []struct {
		name, sql, constraint string
	}{
		{"a second builtin row", `INSERT INTO harness_images (id, name, builtin, created_by, updated_by) VALUES ('55555555-5555-4555-8555-555555555559', 'two', true, 'a', 'a')`, "harness_images_one_builtin"},
		{"a tag reference", `INSERT INTO harness_images (id, name, reference, created_by, updated_by) VALUES ('55555555-5555-4555-8555-555555555558', 'tag', 'r/x:latest', 'a', 'a')`, "harness_images_reference_check"},
		{"an empty reference", `INSERT INTO harness_images (id, name, created_by, updated_by) VALUES ('55555555-5555-4555-8555-555555555557', 'empty', 'a', 'a')`, "harness_images_reference_check"},
		{"the stock name again", `INSERT INTO harness_images (id, name, reference, created_by, updated_by) VALUES ('55555555-5555-4555-8555-555555555556', 'stock', 'r/x` + digest + `', 'a', 'a')`, "harness_images_name_unique"},
	} {
		if _, err := pool.Exec(ctx, c.sql); err == nil || !strings.Contains(err.Error(), c.constraint) {
			t.Errorf("%s: %v, want %s", c.name, err, c.constraint)
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO harness_images (id, name, reference, created_by, updated_by) VALUES ($1, 'custom', 'r/x`+digest+`', 'a', 'a')`, custom); err != nil {
		t.Fatalf("a digest reference: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO project_images (project_id, image_id, is_default, created_by) VALUES ($1, $2, true, 'a')`, old, custom); err == nil || !strings.Contains(err.Error(), "project_images_one_default") {
		t.Errorf("a second default: %v, want project_images_one_default", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO project_images (project_id, image_id, created_by) VALUES ($1, $2, 'a')`, old, custom); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM harness_images WHERE id = $1`, custom); err == nil || !strings.Contains(err.Error(), "project_images_image_fkey") {
		t.Errorf("deleting an allowed image: %v, want project_images_image_fkey", err)
	}
	var stock pgtype.UUID
	if err := stock.Scan(stockImage); err != nil {
		t.Fatal(err)
	}
	if n, err := q.DeleteHarnessImage(ctx, stock); err != nil || n != 0 {
		t.Errorf("DeleteHarnessImage(stock) = %d, %v; want 0 rows", n, err)
	}
	for _, sql := range []string{
		`INSERT INTO project_audit_events (id, project_id, actor, kind, action, subject) VALUES ('66666666-6666-4666-8666-666666666661', '` + old + `', 'a', 'image', 'default', 'stock')`,
		`INSERT INTO instance_audit_events (id, actor, kind, action, subject) VALUES ('66666666-6666-4666-8666-666666666662', 'a', 'image', 'patch', 'stock')`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Errorf("%s: %v", sql, err)
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO instance_audit_events (id, actor, kind, action, subject) VALUES ('66666666-6666-4666-8666-666666666663', 'a', 'secret', 'patch', 'x')`); err == nil || !strings.Contains(err.Error(), "instance_audit_events_kind_check") {
		t.Errorf("an instance audit row of kind secret: %v, want instance_audit_events_kind_check", err)
	}
	// Deleting the project takes its rows with it.
	if _, err := pool.Exec(ctx, `DELETE FROM projects WHERE id = $1`, old); err != nil {
		t.Fatal(err)
	}
	if got := defaults(old); len(got) != 0 {
		t.Errorf("a deleted project's images = %v, want none", got)
	}
}
