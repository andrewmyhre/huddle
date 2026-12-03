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
