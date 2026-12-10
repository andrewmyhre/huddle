package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The workflows API over the real test Postgres (IMM-2028): migration 000079's
// table, its CHECKs and its case-insensitive unique name, the organization
// predicate of every query, the 404s and the cascade. Runs only where
// HUDDLE_TEST_DATABASE_URL is set (CI).
func TestWorkflowsOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	mkOrg := func(slug string) string {
		id, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: id, Slug: slug, Name: slug, CreatedBy: testSub}); err != nil {
			t.Fatal(err)
		}
		return uuidString(id)
	}
	orgA, orgB := mkOrg("wf-a"), mkOrg("wf-b")
	api := NewWorkflowAPI(pool, nil)
	sctx := noteRequestSession(ctx, &Session{UserID: testSub})
	status := func(err error) int {
		var se interface{ GetStatus() int }
		if errors.As(err, &se) {
			return se.GetStatus()
		}
		if err == nil {
			return http.StatusOK
		}
		return -1
	}
	create := func(org, name, desc string) (*WorkflowOutput, error) {
		in := &CreateWorkflowInput{OrgID: org}
		in.Body.Name, in.Body.Description = name, desc
		return api.Create(sctx, in)
	}

	w, err := create(orgA, " Issue flow ", "d")
	if err != nil {
		t.Fatal(err)
	}
	got := w.Body.Workflow
	if got.Name != "Issue flow" || got.Description != "d" || got.OrganizationID != orgA || got.CreatedBy != testSub || got.UpdatedBy != testSub || got.CreatedAt.IsZero() {
		t.Fatalf("created = %+v", got)
	}
	// The same name in another case is a 409; another organization may have it.
	if _, err := create(orgA, "ISSUE FLOW", ""); status(err) != http.StatusConflict {
		t.Errorf("duplicate name: %v, want 409", err)
	}
	if _, err := create(orgB, "Issue flow", ""); err != nil {
		t.Errorf("same name in another organization: %v", err)
	}
	other, err := create(orgA, "alpha", "")
	if err != nil {
		t.Fatal(err)
	}

	list, err := api.List(sctx, &WorkflowsInput{OrgID: orgA})
	if err != nil || len(list.Body.Workflows) != 2 || list.Body.Workflows[0].Name != "alpha" || list.Body.Workflows[1].Name != "Issue flow" {
		t.Fatalf("list = %+v (%v), want alpha then Issue flow and nothing of org B", list, err)
	}

	patch := func(org, id string, name, desc *string) (*WorkflowOutput, error) {
		in := &PatchWorkflowInput{OrgID: org, WorkflowID: id}
		if name != nil {
			in.Body.Name.Sent, in.Body.Name.Value = true, *name
		}
		if desc != nil {
			in.Body.Description.Sent, in.Body.Description.Value = true, *desc
		}
		return api.Patch(sctx, in)
	}
	str := func(s string) *string { return &s }
	p, err := patch(orgA, got.ID, str("Issue pipeline"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.Body.Workflow.Name != "Issue pipeline" || p.Body.Workflow.Description != "d" || !p.Body.Workflow.UpdatedAt.After(got.CreatedAt) {
		t.Errorf("rename = %+v, want the description kept and updated_at moved", p.Body.Workflow)
	}
	if p, err = patch(orgA, got.ID, nil, str("")); err != nil || p.Body.Workflow.Description != "" || p.Body.Workflow.Name != "Issue pipeline" {
		t.Errorf("clear description = %+v (%v)", p, err)
	}
	if _, err := patch(orgA, got.ID, str("Alpha"), nil); status(err) != http.StatusConflict {
		t.Errorf("rename onto another's name (other case): %v, want 409", err)
	}
	if _, err := patch(orgA, got.ID, str("issue PIPELINE"), nil); err != nil {
		t.Errorf("a case-only rename of itself: %v", err)
	}

	// Another organization's route finds none of it.
	if _, err := api.Get(sctx, &WorkflowInput{OrgID: orgB, WorkflowID: got.ID}); status(err) != http.StatusNotFound {
		t.Errorf("get across organizations: %v, want 404", err)
	}
	if _, err := patch(orgB, got.ID, str("stolen"), nil); status(err) != http.StatusNotFound {
		t.Errorf("patch across organizations: %v, want 404", err)
	}
	if _, err := api.Delete(sctx, &WorkflowInput{OrgID: orgB, WorkflowID: got.ID}); status(err) != http.StatusNotFound {
		t.Errorf("delete across organizations: %v, want 404", err)
	}
	if g, err := api.Get(sctx, &WorkflowInput{OrgID: orgA, WorkflowID: got.ID}); err != nil || g.Body.Workflow.Name != "issue PIPELINE" {
		t.Errorf("after the refused cross-organization calls: %+v (%v)", g, err)
	}

	// The SQL's own organization predicate, with no handler precheck in front:
	// UpdateWorkflow for org B naming org A's workflow finds no row and changes none.
	gid, _ := parseUUID(got.ID)
	bid, _ := parseUUID(orgB)
	if _, err := q.UpdateWorkflow(ctx, sqlc.UpdateWorkflowParams{ID: gid, OrganizationID: bid, Name: "hijacked", Description: "x", UpdatedBy: "intruder"}); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("UpdateWorkflow across organizations: %v, want no rows", err)
	}
	if g, err := api.Get(sctx, &WorkflowInput{OrgID: orgA, WorkflowID: got.ID}); err != nil || g.Body.Workflow.Name != "issue PIPELINE" || g.Body.Workflow.UpdatedBy != testSub {
		t.Errorf("org A's workflow after the cross-organization UpdateWorkflow: %+v (%v)", g, err)
	}
	if _, err := api.Delete(sctx, &WorkflowInput{OrgID: orgA, WorkflowID: got.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := api.Get(sctx, &WorkflowInput{OrgID: orgA, WorkflowID: got.ID}); status(err) != http.StatusNotFound {
		t.Errorf("get after delete: %v, want 404", err)
	}
	if _, err := api.Delete(sctx, &WorkflowInput{OrgID: orgA, WorkflowID: got.ID}); status(err) != http.StatusNotFound {
		t.Errorf("second delete: %v, want 404", err)
	}
	if _, err := patch(orgA, got.ID, str("x"), nil); status(err) != http.StatusNotFound {
		t.Errorf("patch after delete: %v, want 404", err)
	}
	// The deleted name is free again; the other workflow is untouched.
	if _, err := create(orgA, "Issue flow", ""); err != nil {
		t.Errorf("reusing a deleted name: %v", err)
	}
	if g, err := api.Get(sctx, &WorkflowInput{OrgID: orgA, WorkflowID: other.Body.Workflow.ID}); err != nil || g.Body.Workflow.Name != "alpha" {
		t.Errorf("the other workflow: %+v (%v)", g, err)
	}

	// An unknown organization and the install organization are 404.
	ghost, _ := newUUID()
	if _, err := api.List(sctx, &WorkflowsInput{OrgID: uuidString(ghost)}); status(err) != http.StatusNotFound {
		t.Errorf("unknown organization: %v, want 404", err)
	}

	// The table's own CHECKs, behind the handler's: the backstop for a writer that skips it.
	ins := func(org, name, desc, by string) error {
		_, err := pool.Exec(ctx, `INSERT INTO workflows (id, organization_id, name, description, created_by, updated_by) VALUES (gen_random_uuid(), $1, $2, $3, $4, $4)`, org, name, desc, by)
		return err
	}
	check := func(err error) string {
		var pg *pgconn.PgError
		if errors.As(err, &pg) {
			return pg.Code
		}
		return ""
	}
	if err := ins(orgB, "control", "", "u"); err != nil {
		t.Fatalf("control insert: %v", err)
	}
	for name, err := range map[string]error{
		"empty name":         ins(orgB, "", "", "u"),
		"padded name":        ins(orgB, " padded", "", "u"),
		"name over 100":      ins(orgB, strings.Repeat("a", 101), "", "u"),
		"description > 2000": ins(orgB, "d", strings.Repeat("d", 2001), "u"),
		"empty creator":      ins(orgB, "e", "", ""),
	} {
		if check(err) != "23514" {
			t.Errorf("%s: %v, want a check violation (23514)", name, err)
		}
	}
	if check(ins(orgB, "CONTROL", "", "u")) != "23505" {
		t.Error("a name differing only by case was not a unique violation")
	}
	if err := ins(orgB, strings.Repeat("é", 100), strings.Repeat("d", 2000), "u"); err != nil {
		t.Errorf("the caps themselves: %v", err)
	}
	if check(ins(uuidString(ghost), "orphan", "", "u")) != "23503" {
		t.Error("a workflow of no organization was accepted")
	}

	// Deleting an organization takes its workflows with it.
	if _, err := pool.Exec(ctx, `DELETE FROM organizations WHERE id = $1`, orgB); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM workflows WHERE organization_id = $1`, orgB).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d workflows survive their organization (%v)", n, err)
	}
}

// Declared outputs over the real Postgres (IMM-3177, migration 000124): the
// column round-trips, an update that sends none keeps them, one that sends a
// list replaces them, a patch through the route clears them, and the CHECK
// refuses a value that is not an array.
func TestWorkflowOutputsOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	org, _ := newUUID()
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: org, Slug: "wf-outputs", Name: "wf-outputs", CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	id, _ := newUUID()
	outs := []WorkflowDeclaredOutput{{Name: "pr_url", Label: "PR", From: "steps.push.output.pr_url", Type: fieldText}}
	w, err := q.InsertWorkflow(ctx, sqlc.InsertWorkflowParams{ID: id, OrganizationID: org, Name: "Out", Outputs: outputsJSON(outs), CreatedBy: testSub})
	if err != nil {
		t.Fatal(err)
	}
	if got := outputsOf(w.Outputs); len(got) != 1 || got[0].From != "steps.push.output.pr_url" || got[0].Type != fieldText {
		t.Fatalf("inserted outputs %s", w.Outputs)
	}
	w, err = q.UpdateWorkflow(ctx, sqlc.UpdateWorkflowParams{ID: id, OrganizationID: org, Name: "Out", Description: "d", UpdatedBy: testSub})
	if err != nil || len(outputsOf(w.Outputs)) != 1 {
		t.Fatalf("an update with no outputs changed them: %s (%v)", w.Outputs, err)
	}
	w, err = q.UpdateWorkflow(ctx, sqlc.UpdateWorkflowParams{ID: id, OrganizationID: org, Name: "Out", Description: "d", Outputs: []byte("[]"), UpdatedBy: testSub})
	if err != nil || len(outputsOf(w.Outputs)) != 0 {
		t.Fatalf("an empty list did not clear them: %s (%v)", w.Outputs, err)
	}
	if _, err := q.UpdateWorkflow(ctx, sqlc.UpdateWorkflowParams{ID: id, OrganizationID: org, Name: "Out", Outputs: []byte(`{"a":1}`), UpdatedBy: testSub}); err == nil {
		t.Fatal("the CHECK accepted outputs that are not an array")
	}
	// Through the route: the empty list needs no steps; one with a source needs it.
	api := NewWorkflowAPI(pool, nil)
	sctx := noteRequestSession(ctx, &Session{UserID: testSub})
	in := &PatchWorkflowInput{OrgID: uuidString(org), WorkflowID: uuidString(id)}
	in.Body.Outputs.Sent = true
	in.Body.Outputs.Value = []WorkflowDeclaredOutputIn{{Name: "x", Label: "X", From: "steps.nope.answer"}}
	if _, err := api.Patch(sctx, in); err == nil || !strings.Contains(err.Error(), "no step") {
		t.Fatalf("an output from a missing step: %v", err)
	}
	in.Body.Outputs.Value = []WorkflowDeclaredOutputIn{}
	if _, err := api.Patch(sctx, in); err != nil {
		t.Fatal(err)
	}
}
