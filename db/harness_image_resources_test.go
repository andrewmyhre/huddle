package db

import (
	"context"
	"strings"
	"testing"
)

// Migration 000025 (IMM-2619), against Postgres: a harness image's three
// resource columns are NULL on every existing row (the driver's defaults),
// take a value, and refuse one longer than 32 characters.
func TestHarnessImageResources(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	var ml, mr, cl *string
	if err := pool.QueryRow(ctx, `SELECT memory_limit, memory_request, cpu_limit FROM harness_images WHERE builtin`).Scan(&ml, &mr, &cl); err != nil {
		t.Fatal(err)
	}
	if ml != nil || mr != nil || cl != nil {
		t.Errorf("the stock image has resources %v %v %v, want all NULL", ml, mr, cl)
	}
	digest := "@sha256:" + strings.Repeat("a", 64)
	if _, err := pool.Exec(ctx, `INSERT INTO harness_images (id, name, reference, created_by, updated_by, memory_limit, memory_request, cpu_limit)
		VALUES ('a3500000-0000-4000-8000-0000000000a1', 'big', 'r/x`+digest+`', 'a', 'a', '4Gi', '1Gi', '3')`); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT memory_limit, memory_request, cpu_limit FROM harness_images WHERE name = 'big'`).Scan(&ml, &mr, &cl); err != nil || *ml != "4Gi" || *mr != "1Gi" || *cl != "3" {
		t.Errorf("stored resources = %v %v %v, %v", ml, mr, cl, err)
	}
	_, err := pool.Exec(ctx, `INSERT INTO harness_images (id, name, reference, created_by, updated_by, memory_limit)
		VALUES ('a3500000-0000-4000-8000-0000000000a2', 'long', 'r/x`+digest+`', 'a', 'a', '`+strings.Repeat("1", 33)+`')`)
	if err == nil || !strings.Contains(err.Error(), "harness_images_resources_check") {
		t.Errorf("a 33-character memory limit: %v, want harness_images_resources_check", err)
	}
}

// Migration 000110 (IMM-3109), against Postgres: the image_type column stays
// for this release; and running the migration over typed rows renames the
// oldest entry of each type to <registry>/huddle-go-harness-<type>:main,
// leaving a name that is taken, a name that is over 64 characters, a second
// entry of a type, an untyped entry and the stock image alone.
func TestMigration110RenamesTypedImages(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := testSchema(t)
	pool := testPool(t, cfg)
	migrateUp(t, cfg)
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name = 'harness_images' AND column_name = 'image_type'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("image_type columns = %d, %v, want 1", n, err)
	}

	// Seed typed rows.
	digest := "@sha256:" + strings.Repeat("a", 64)
	long := strings.Repeat("h", 50)
	for _, r := range []struct{ id, name, ref, typ, at string }{
		{"a3500000-0000-4000-8000-0000000000c1", "Ops", "reg:5000/huddle-go-harness-ops" + digest, "ops", "2026-01-01"},
		{"a3500000-0000-4000-8000-0000000000c2", "Ops again", "reg:5000/huddle-go-harness-ops" + digest, "ops", "2026-01-02"},
		{"a3500000-0000-4000-8000-0000000000c3", "Coding", "reg:5000/huddle-go-harness-coding" + digest, "coding", "2026-01-01"},
		{"a3500000-0000-4000-8000-0000000000c4", "reg:5000/huddle-go-harness-media:main", "reg:5000/huddle-go-harness-media" + digest, "", "2026-01-01"},
		{"a3500000-0000-4000-8000-0000000000c5", "Media", "reg:5000/huddle-go-harness-media" + digest, "media", "2026-01-01"},
		{"a3500000-0000-4000-8000-0000000000c6", "Untyped", "reg:5000/huddle-go-harness-py" + digest, "", "2026-01-01"},
		{"a3500000-0000-4000-8000-0000000000c7", "Long", long + "/huddle-go-harness-long" + digest, "long", "2026-01-01"},
	} {
		if _, err := pool.Exec(ctx, `INSERT INTO harness_images (id, name, reference, created_by, updated_by, image_type, created_at)
			VALUES ($1, $2, $3, 'a', 'a', NULLIF($4, ''), $5::timestamptz)`, r.id, r.name, r.ref, r.typ, r.at); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000110_retire_harness_image_type.sql", true)); err != nil {
		t.Fatal(err)
	}
	rows, err := pool.Query(ctx, `SELECT id::text, name FROM harness_images WHERE NOT builtin`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]string{}
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			t.Fatal(err)
		}
		got[id] = name
	}
	want := map[string]string{
		"a3500000-0000-4000-8000-0000000000c1": "reg:5000/huddle-go-harness-ops:main",
		"a3500000-0000-4000-8000-0000000000c2": "Ops again",
		"a3500000-0000-4000-8000-0000000000c3": "reg:5000/huddle-go-harness-coding:main",
		"a3500000-0000-4000-8000-0000000000c4": "reg:5000/huddle-go-harness-media:main",
		"a3500000-0000-4000-8000-0000000000c5": "Media",
		"a3500000-0000-4000-8000-0000000000c6": "Untyped",
		"a3500000-0000-4000-8000-0000000000c7": "Long",
	}
	for id, name := range want {
		if got[id] != name {
			t.Errorf("%s is named %q, want %q", id, got[id], name)
		}
	}
}

// Migration 000112 (IMM-3091), against Postgres: the four catalog images,
// found by their <registry>/huddle-go-harness-<type>:main name, become toolbox
// images; any other name, and the stock image even under a matching name, stay
// as they are. Down puts the matching rows back.
func TestMigration112CutoverToolboxImages(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := testSchema(t)
	pool := testPool(t, cfg)
	migrateUp(t, cfg)

	// migrateUp ran 000112 over no catalog rows: seed them, then run its Up
	// again, as a deploy over an existing catalog does.
	digest := "@sha256:" + strings.Repeat("a", 64)
	const (
		typed    = "a3500000-0000-4000-8000-0000000000d1"
		other    = "a3500000-0000-4000-8000-0000000000d2"
		otherTag = "a3500000-0000-4000-8000-0000000000d3"
	)
	for _, r := range []struct{ id, name string }{
		{typed, "reg:5000/huddle-go-harness-ops:main"},
		{other, "reg:5000/huddle-go-harness-py:main"},
		{otherTag, "reg:5000/huddle-go-harness-coding:v1"},
	} {
		if _, err := pool.Exec(ctx, `INSERT INTO harness_images (id, name, reference, created_by, updated_by)
			VALUES ($1, $2, 'reg:5000/x`+digest+`', 'a', 'a')`, r.id, r.name); err != nil {
			t.Fatal(err)
		}
	}
	// The stock image, under a name the migration would otherwise match.
	if _, err := pool.Exec(ctx, `UPDATE harness_images SET name = 'reg:5000/huddle-go-harness-coding:main' WHERE builtin`); err != nil {
		t.Fatal(err)
	}

	toolbox := func(step string) map[string]bool {
		t.Helper()
		rows, err := pool.Query(ctx, `SELECT CASE WHEN builtin THEN 'builtin' ELSE id::text END, toolbox FROM harness_images`)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		defer rows.Close()
		got := map[string]bool{}
		for rows.Next() {
			var id string
			var tb bool
			if err := rows.Scan(&id, &tb); err != nil {
				t.Fatalf("%s: %v", step, err)
			}
			got[id] = tb
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		return got
	}
	check := func(step string, want map[string]bool) {
		t.Helper()
		got := toolbox(step)
		for id, w := range want {
			if tb, ok := got[id]; !ok || tb != w {
				t.Errorf("%s: %s toolbox = %v (present %v), want %v", step, id, tb, ok, w)
			}
		}
	}

	if _, err := pool.Exec(ctx, migrationSection(t, "000112_cutover_toolbox_images.sql", true)); err != nil {
		t.Fatalf("up 000112: %v", err)
	}
	check("up", map[string]bool{typed: true, other: false, otherTag: false, "builtin": false})

	if _, err := pool.Exec(ctx, migrationSection(t, "000112_cutover_toolbox_images.sql", false)); err != nil {
		t.Fatalf("down 000112: %v", err)
	}
	check("down", map[string]bool{typed: false, other: false, otherTag: false, "builtin": false})
}
