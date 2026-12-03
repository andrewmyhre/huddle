package server

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// An organization's agent instructions over the real test Postgres
// (IMM-2567): the table, its byte cap, the audit row and the replaced text
// kept beside it, the longest-project query behind the combined cap, a
// project's launch layering both, and the cascade. Runs only where
// HUDDLE_TEST_DATABASE_URL is set (CI).
func TestOrganizationInstructionsOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	org, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: org, Slug: "instr-org", Name: "instr", CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	project, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: project, Slug: "instr-org-p", Name: "p", CreatedBy: testSub, OrganizationID: org}); err != nil {
		t.Fatal(err)
	}
	// A project of another organization never counts toward this one's cap.
	elsewhere, _ := newUUID()
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: elsewhere, Slug: "instr-org-e", Name: "e", CreatedBy: testSub, OrganizationID: db.DefaultOrganization()}); err != nil {
		t.Fatal(err)
	}
	sctx := noteRequestSession(ctx, &Session{UserID: testSub})
	oa := NewOrganizationInstructionAPI(pool, nil)
	pa := NewProjectInstructionAPI(pool, nil)
	setOrg := func(text string) error {
		in := &SetOrganizationInstructionsInput{OrgID: uuidString(org)}
		in.Body.Body = text
		_, err := oa.Set(sctx, in)
		return err
	}
	setProject := func(id pgtype.UUID, text string) error {
		in := &SetProjectInstructionsInput{ProjectID: uuidString(id)}
		in.Body.Body = text
		_, err := pa.Set(sctx, in)
		return err
	}
	for _, text := range []string{"one", "two", "two", ""} {
		if err := setOrg(text); err != nil {
			t.Fatalf("set %q: %v", text, err)
		}
	}
	if err := setOrg(strings.Repeat("a", maxInstructionsBytes+1)); err == nil {
		t.Error("an over-cap text was stored")
	}
	var rows []struct{ action, actor, previous string }
	r, err := pool.Query(ctx, `SELECT e.action, e.actor, v.previous_body FROM organization_audit_events e
		JOIN organization_instruction_revisions v ON v.audit_event_id = e.id
		WHERE e.organization_id = $1 AND e.kind = 'instructions' ORDER BY e.at DESC, e.id DESC`, org)
	if err != nil {
		t.Fatal(err)
	}
	for r.Next() {
		var x struct{ action, actor, previous string }
		if err := r.Scan(&x.action, &x.actor, &x.previous); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, x)
	}
	r.Close()
	if len(rows) != 3 || rows[0].action != "delete" || rows[0].previous != "two" || rows[1].action != "set" || rows[1].previous != "one" ||
		rows[2].previous != "" || rows[0].actor != testSub {
		t.Fatalf("audit rows = %+v", rows)
	}

	// The combined cap: the longest project of this organization decides.
	if err := setProject(project, strings.Repeat("p", 10000)); err != nil {
		t.Fatal(err)
	}
	if err := setProject(elsewhere, strings.Repeat("p", 30000)); err != nil {
		t.Fatal(err)
	}
	if err := setOrg(strings.Repeat("o", maxCombinedInstructionBytes-10000)); err != nil {
		t.Errorf("an organization text that exactly fits: %v", err)
	}
	if err := setOrg(strings.Repeat("o", maxCombinedInstructionBytes-10000+1)); err == nil {
		t.Error("an organization text over the combined cap was stored")
	}
	if err := setProject(project, strings.Repeat("p", 10001)); err == nil {
		t.Error("a project text over the combined cap was stored")
	}

	// A launch layers both, the organization's first.
	if err := setOrg("ORG TEXT"); err != nil {
		t.Fatal(err)
	}
	if err := setProject(project, "PROJECT TEXT"); err != nil {
		t.Fatal(err)
	}
	got, err := pa.LaunchInstructions(ctx, project, org)
	if err != nil || got != composeAgentInstructions("ORG TEXT", "PROJECT TEXT") {
		t.Errorf("launch = %q, %v", got, err)
	}

	// The table's own cap, beneath the API's.
	if _, err := pool.Exec(ctx, "UPDATE organization_instructions SET body = repeat('€', 10923) WHERE organization_id = $1", org); err == nil {
		t.Error("the table took 32769 bytes")
	}
	if _, err := q.DeleteProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	if _, err := q.DeleteProject(ctx, elsewhere); err != nil {
		t.Fatal(err)
	}
	if _, err := q.DeleteOrganization(ctx, org); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"organization_instructions", "organization_audit_events"} {
		var n int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM "+table+" WHERE organization_id = $1", org).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("%s keeps %d rows of a deleted organization", table, n)
		}
	}
}
