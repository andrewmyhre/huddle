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

// Migration 000102 (IMM-3053), against Postgres: image_type is NULL on every
// existing row, takes a build type, and refuses a malformed one.
func TestHarnessImageType(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	var typ *string
	if err := pool.QueryRow(ctx, `SELECT image_type FROM harness_images WHERE builtin`).Scan(&typ); err != nil || typ != nil {
		t.Fatalf("the stock image's type = %v, %v, want NULL", typ, err)
	}
	digest := "@sha256:" + strings.Repeat("a", 64)
	if _, err := pool.Exec(ctx, `INSERT INTO harness_images (id, name, reference, created_by, updated_by, image_type)
		VALUES ('a3500000-0000-4000-8000-0000000000b1', 'typed', 'r/x`+digest+`', 'a', 'a', 'my-ops2')`); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT image_type FROM harness_images WHERE name = 'typed'`).Scan(&typ); err != nil || typ == nil || *typ != "my-ops2" {
		t.Errorf("stored type = %v, %v", typ, err)
	}
	for i, bad := range []string{"Ops", "a/b", "-x", "x-", "a b", strings.Repeat("a", 33)} {
		_, err := pool.Exec(ctx, `INSERT INTO harness_images (id, name, reference, created_by, updated_by, image_type)
			VALUES ($1, $2, 'r/x`+digest+`', 'a', 'a', $3)`, "a3500000-0000-4000-8000-0000000001"+string(rune('0'+i))+"0", "bad"+string(rune('0'+i)), bad)
		if err == nil || !strings.Contains(err.Error(), "harness_images_type_check") {
			t.Errorf("type %q: %v, want harness_images_type_check", bad, err)
		}
	}
}
