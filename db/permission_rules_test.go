package db

import (
	"context"
	"testing"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Migration 000006 and the queries of IMM-2417, against Postgres.

// TestProjectPermissionRuleQueries: a rule is stored once per project, tool
// and content (a second add returns the first, with its creator), the list
// is per project and oldest first, a delete touches the project's own rule
// only, and the table refuses an empty tool or creator.
func TestProjectPermissionRuleQueries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	q := sqlc.New(conversationPool(t))
	a := testUUID(t, "a1000000-0000-4000-8000-0000000000a1")
	b := testUUID(t, "a2000000-0000-4000-8000-0000000000a2")
	for _, p := range []sqlc.CreateProjectParams{
		projectIn(t, DefaultOrganizationID, "a1000000-0000-4000-8000-0000000000a1", "rules-a"),
		projectIn(t, DefaultOrganizationID, "a2000000-0000-4000-8000-0000000000a2", "rules-b"),
	} {
		if _, err := q.CreateProject(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	add := func(project, id, tool, content, by string) sqlc.ProjectPermissionRule {
		t.Helper()
		r, err := q.AddProjectPermissionRule(ctx, sqlc.AddProjectPermissionRuleParams{
			ID: testUUID(t, id), ProjectID: project2(a, b, project), ToolName: tool, RuleContent: content, CreatedBy: by})
		if err != nil {
			t.Fatalf("add %s(%s): %v", tool, content, err)
		}
		return r
	}
	first := add("a", "c1000000-0000-4000-8000-0000000000c1", "Bash", "npm test", "u1")
	again := add("a", "c2000000-0000-4000-8000-0000000000c2", "Bash", "npm test", "u2")
	if again.ID != first.ID || again.CreatedBy != "u1" {
		t.Fatalf("a repeated add = %+v, want the first rule %+v", again, first)
	}
	read := add("a", "c3000000-0000-4000-8000-0000000000c3", "Read", "", "u1")
	other := add("b", "c4000000-0000-4000-8000-0000000000c4", "Bash", "npm test", "u3")
	if other.ID == first.ID {
		t.Fatal("the same rule in another project is the same row")
	}

	rows, err := q.ListProjectPermissionRules(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].ID != first.ID || rows[1].ID != read.ID {
		t.Fatalf("project a rules = %+v, want [Bash(npm test), Read] oldest first", rows)
	}

	// A rule of another project is not touched.
	if n, err := q.DeleteProjectPermissionRule(ctx, sqlc.DeleteProjectPermissionRuleParams{ID: other.ID, ProjectID: a}); err != nil || n != 0 {
		t.Fatalf("delete of b's rule through a = %d, %v, want 0", n, err)
	}
	if n, err := q.DeleteProjectPermissionRule(ctx, sqlc.DeleteProjectPermissionRuleParams{ID: first.ID, ProjectID: a}); err != nil || n != 1 {
		t.Fatalf("delete = %d, %v, want 1", n, err)
	}
	if rows, _ := q.ListProjectPermissionRules(ctx, a); len(rows) != 1 || rows[0].ID != read.ID {
		t.Fatalf("after delete: %+v", rows)
	}
	if rows, _ := q.ListProjectPermissionRules(ctx, b); len(rows) != 1 {
		t.Fatalf("b's rules = %+v, want its one", rows)
	}

	// The table's own checks.
	for _, bad := range []sqlc.AddProjectPermissionRuleParams{
		{ID: testUUID(t, "c5000000-0000-4000-8000-0000000000c5"), ProjectID: a, ToolName: "", CreatedBy: "u1"},
		{ID: testUUID(t, "c6000000-0000-4000-8000-0000000000c6"), ProjectID: a, ToolName: "Bash", CreatedBy: ""},
	} {
		if _, err := q.AddProjectPermissionRule(ctx, bad); err == nil {
			t.Errorf("%+v stored", bad)
		}
	}
}

func project2[T any](a, b T, which string) T {
	if which == "a" {
		return a
	}
	return b
}
