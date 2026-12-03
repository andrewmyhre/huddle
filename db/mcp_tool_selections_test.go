package db

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// Migration 000061 (IMM-2870): project_mcp_tool_selections and its three
// queries. Runs only where HUDDLE_TEST_DATABASE_URL is set (CI).
func TestMCPToolSelections(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := testPool(t, testMigrated(t))
	q := sqlc.New(pool)
	seedDefaultOrganization(t, pool)
	must := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	const (
		projA = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbb1"
		projB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbb2"
		srv   = "cccccccc-cccc-4ccc-8ccc-ccccccccccc1"
	)
	must(`INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id) VALUES ($1, 'pa', 'P', 'u1', false, $3), ($2, 'pb', 'P', 'u1', false, $3)`, projA, projB, DefaultOrganizationID)
	// An install server: no project, no organization, no owner.
	must(`INSERT INTO project_mcp_servers (id, name, url, created_by, updated_by) VALUES ($1, 'todoist', 'https://x.example.com/mcp', 'u1', 'u1')`, srv)
	var pa, pb, sid pgtype.UUID
	for p, s := range map[*pgtype.UUID]string{&pa: projA, &pb: projB, &sid: srv} {
		if err := p.Scan(s); err != nil {
			t.Fatal(err)
		}
	}

	// No row is all tools.
	if rows, err := q.ListProjectMCPToolSelections(ctx, pa); err != nil || len(rows) != 0 {
		t.Fatalf("fresh = %v %v", rows, err)
	}
	up := func(p pgtype.UUID, tools []string) error {
		return q.UpsertProjectMCPToolSelection(ctx, sqlc.UpsertProjectMCPToolSelectionParams{ProjectID: p, ServerID: sid, Tools: tools, CreatedBy: "u1"})
	}
	if err := up(pa, []string{"add_tasks", "find_tasks"}); err != nil {
		t.Fatal(err)
	}
	// The same server, restricted for one project only, and replaced in place.
	if err := up(pa, []string{"find_tasks"}); err != nil {
		t.Fatal(err)
	}
	rows, err := q.ListProjectMCPToolSelections(ctx, pa)
	if err != nil || len(rows) != 1 || strings.Join(rows[0].Tools, ",") != "find_tasks" || rows[0].CreatedBy != "u1" {
		t.Fatalf("project A = %+v %v", rows, err)
	}
	if rows, _ := q.ListProjectMCPToolSelections(ctx, pb); len(rows) != 0 {
		t.Fatalf("project B sees project A's selection: %+v", rows)
	}
	// An empty selection is refused by the table: it would mean no tools, which is a switch, not a list.
	if err := up(pb, []string{}); err == nil {
		t.Error("an empty selection was stored")
	}
	if err := q.UpsertProjectMCPToolSelection(ctx, sqlc.UpsertProjectMCPToolSelectionParams{ProjectID: pb, ServerID: sid, Tools: []string{"a"}}); err == nil {
		t.Error("a selection with no creator was stored")
	}
	if n, err := q.DeleteProjectMCPToolSelection(ctx, sqlc.DeleteProjectMCPToolSelectionParams{ProjectID: pb, ServerID: sid}); err != nil || n != 0 {
		t.Errorf("delete of nothing = %d %v", n, err)
	}
	if n, err := q.DeleteProjectMCPToolSelection(ctx, sqlc.DeleteProjectMCPToolSelectionParams{ProjectID: pa, ServerID: sid}); err != nil || n != 1 {
		t.Errorf("delete = %d %v", n, err)
	}
	// The rows go with the server and with the project.
	if err := up(pa, []string{"a"}); err != nil {
		t.Fatal(err)
	}
	if err := up(pb, []string{"a"}); err != nil {
		t.Fatal(err)
	}
	must(`DELETE FROM projects WHERE id = $1`, projA)
	if rows, _ := q.ListProjectMCPToolSelections(ctx, pa); len(rows) != 0 {
		t.Errorf("a deleted project kept its selection: %+v", rows)
	}
	must(`DELETE FROM project_mcp_servers WHERE id = $1`, srv)
	if rows, _ := q.ListProjectMCPToolSelections(ctx, pb); len(rows) != 0 {
		t.Errorf("a deleted server kept its selection: %+v", rows)
	}
}
