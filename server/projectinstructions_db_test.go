package server

import (
	"context"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// A project's agent instructions over the real test Postgres (IMM-2566):
// the table, its byte cap, the audit row and the replaced text kept beside
// it, and the cascade. Runs only where HUDDLE_TEST_DATABASE_URL is set (CI).
func TestProjectInstructionsOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	project, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: project, Slug: "instr-pg", Name: "instr", CreatedBy: testSub, OrganizationID: db.DefaultOrganization()}); err != nil {
		t.Fatal(err)
	}
	a := NewProjectInstructionAPI(pool, nil)
	sctx := noteRequestSession(ctx, &Session{UserID: testSub})
	pid := uuidString(project)
	set := func(text string) error {
		in := &SetProjectInstructionsInput{ProjectID: pid}
		in.Body.Body = text
		_, err := a.Set(sctx, in)
		return err
	}
	for _, text := range []string{"one", "two", "two", ""} {
		if err := set(text); err != nil {
			t.Fatalf("set %q: %v", text, err)
		}
	}
	if err := set(strings.Repeat("a", maxInstructionsBytes+1)); err == nil {
		t.Error("an over-cap text was stored")
	}
	rows, err := q.ListProjectAuditEvents(ctx, sqlc.ListProjectAuditEventsParams{ProjectID: project, Kind: "instructions", RowLimit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || rows[0].Action != "delete" || rows[1].Action != "set" || rows[2].Action != "set" || rows[0].Actor != testSub {
		t.Fatalf("audit rows = %+v", rows)
	}
	for i, want := range []string{"two", "one", ""} {
		var prev string
		if err := pool.QueryRow(ctx, "SELECT previous_body FROM project_instruction_revisions WHERE audit_event_id = $1", rows[i].ID).Scan(&prev); err != nil || prev != want {
			t.Errorf("revision of row %d = %q (%v), want %q", i, prev, err, want)
		}
	}
	// The table's own cap, beneath the API's: bytes, not characters.
	if _, err := pool.Exec(ctx, "INSERT INTO project_instructions (project_id, body, updated_by) VALUES ($1, repeat('€', 10923), 'x')", project); err == nil {
		t.Error("the table took 32769 bytes")
	}
	if _, err := pool.Exec(ctx, "INSERT INTO project_instructions (project_id, body, updated_by) VALUES ($1, repeat('€', 10922), 'x')", project); err != nil {
		t.Errorf("the table refused 32766 bytes: %v", err)
	}
	if _, err := q.DeleteProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"project_instructions", "project_audit_events"} {
		var n int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM "+table+" WHERE project_id = $1", project).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("%s keeps %d rows of a deleted project", table, n)
		}
	}
}
