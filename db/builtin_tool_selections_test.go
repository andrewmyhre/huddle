package db

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// Migration 000088 (IMM-3001): project_builtin_tool_selections and its three
// queries. Runs only where HUDDLE_TEST_DATABASE_URL is set (CI).
func TestBuiltinToolSelections(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := testPool(t, testMigrated(t))
	q := sqlc.New(pool)
	seedDefaultOrganization(t, pool)
	const (
		projA = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbc1"
		projB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbc2"
	)
	if _, err := pool.Exec(ctx, `INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id) VALUES ($1, 'pa', 'P', 'u1', false, $3), ($2, 'pb', 'P', 'u1', false, $3)`, projA, projB, DefaultOrganizationID); err != nil {
		t.Fatal(err)
	}
	var pa, pb pgtype.UUID
	_ = pa.Scan(projA)
	_ = pb.Scan(projB)

	if rows, err := q.ListProjectBuiltinToolSelections(ctx, pa); err != nil || len(rows) != 0 {
		t.Fatalf("fresh = %v %v", rows, err)
	}
	up := func(p pgtype.UUID, name string, tools []string) error {
		return q.UpsertProjectBuiltinToolSelection(ctx, sqlc.UpsertProjectBuiltinToolSelectionParams{ProjectID: p, BuiltinName: name, Tools: tools, CreatedBy: "u1"})
	}
	if err := up(pa, "huddle_mail", []string{"send_email", "x"}); err != nil {
		t.Fatal(err)
	}
	if err := up(pa, "huddle_mail", []string{"send_email"}); err != nil { // replaced in place
		t.Fatal(err)
	}
	if err := up(pa, "huddle_slack", []string{"post"}); err != nil {
		t.Fatal(err)
	}
	rows, err := q.ListProjectBuiltinToolSelections(ctx, pa)
	if err != nil || len(rows) != 2 || rows[0].BuiltinName != "huddle_mail" || strings.Join(rows[0].Tools, ",") != "send_email" {
		t.Fatalf("project A = %+v %v", rows, err)
	}
	if rows, _ := q.ListProjectBuiltinToolSelections(ctx, pb); len(rows) != 0 {
		t.Fatalf("project B sees project A's selection: %+v", rows)
	}
	if err := up(pb, "huddle_mail", []string{}); err == nil {
		t.Error("an empty selection was stored")
	}
	if err := up(pb, "", []string{"a"}); err == nil {
		t.Error("a selection with no server name was stored")
	}
	if err := q.UpsertProjectBuiltinToolSelection(ctx, sqlc.UpsertProjectBuiltinToolSelectionParams{ProjectID: pb, BuiltinName: "huddle_mail", Tools: []string{"a"}}); err == nil {
		t.Error("a selection with no creator was stored")
	}
	if n, err := q.DeleteProjectBuiltinToolSelection(ctx, sqlc.DeleteProjectBuiltinToolSelectionParams{ProjectID: pb, BuiltinName: "huddle_mail"}); err != nil || n != 0 {
		t.Errorf("delete of nothing = %d %v", n, err)
	}
	if n, err := q.DeleteProjectBuiltinToolSelection(ctx, sqlc.DeleteProjectBuiltinToolSelectionParams{ProjectID: pa, BuiltinName: "huddle_mail"}); err != nil || n != 1 {
		t.Errorf("delete = %d %v", n, err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM projects WHERE id = $1`, projA); err != nil {
		t.Fatal(err)
	}
	if rows, _ := q.ListProjectBuiltinToolSelections(ctx, pa); len(rows) != 0 {
		t.Errorf("a deleted project kept its selection: %+v", rows)
	}
}
