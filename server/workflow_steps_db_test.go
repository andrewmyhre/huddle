package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The workflow steps API over the real test Postgres (IMM-2029): migration
// 000081's table and CHECKs, the unique name, the renumbering reorder and
// delete, the organization and workflow predicate of every query called
// directly (no handler precheck in front), and the cascade. Runs only where
// HUDDLE_TEST_DATABASE_URL is set (CI).
func TestWorkflowStepsOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	mkOrg := func(slug string) pgtype.UUID {
		id, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: id, Slug: slug, Name: slug, CreatedBy: testSub}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	mkFlow := func(org pgtype.UUID, name string) pgtype.UUID {
		id, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := q.InsertWorkflow(ctx, sqlc.InsertWorkflowParams{ID: id, OrganizationID: org, Name: name, CreatedBy: testSub}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	orgA, orgB := mkOrg("wfs-a"), mkOrg("wfs-b")
	flowA, flowA2, flowB := mkFlow(orgA, "one"), mkFlow(orgA, "two"), mkFlow(orgB, "three")
	api := NewWorkflowStepAPI(pool, nil)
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
	create := func(org, wf pgtype.UUID, name string, answers []string, skill string) (*WorkflowStepOutput, error) {
		var ai []AnswerInput
		for _, l := range answers {
			ai = append(ai, AnswerInput{Label: l})
		}
		in := &CreateWorkflowStepInput{OrgID: uuidString(org), WorkflowID: uuidString(wf)}
		in.Body.Name, in.Body.Answers, in.Body.Skill = name, ai, skill
		return api.Create(sctx, in)
	}
	order := func(org, wf pgtype.UUID) string {
		out, err := api.List(sctx, &WorkflowStepsInput{OrgID: uuidString(org), WorkflowID: uuidString(wf)})
		if err != nil {
			t.Fatal(err)
		}
		var n []string
		for i, s := range out.Body.Steps {
			if s.Position != i {
				t.Errorf("%s has position %d at index %d", s.Name, s.Position, i)
			}
			n = append(n, s.Name)
		}
		return strings.Join(n, ",")
	}

	a, err := create(orgA, flowA, " Code ", []string{"done", "stuck"}, "issue-flow")
	if err != nil {
		t.Fatal(err)
	}
	got := a.Body.Step
	if got.Name != "Code" || labels(got.Answers) != "done|stuck" || got.Skill != "issue-flow" || got.Position != 0 || got.CreatedBy != testSub || got.CreatedAt.IsZero() {
		t.Fatalf("created = %+v", got)
	}
	b, _ := create(orgA, flowA, "Check", nil, "")
	if b.Body.Step.Answers == nil || len(b.Body.Step.Answers) != 0 || b.Body.Step.Position != 1 {
		t.Errorf("a step with no answers = %+v, want an empty list at position 1", b.Body.Step)
	}
	c, _ := create(orgA, flowA, "Ship", nil, "")
	d, _ := create(orgA, flowA, "Fix", nil, "")
	if _, err := create(orgA, flowA, "CODE", nil, ""); status(err) != http.StatusConflict {
		t.Errorf("duplicate name: %v, want 409", err)
	}
	if _, err := create(orgA, flowA2, "Code", nil, ""); err != nil {
		t.Errorf("the same name in another workflow: %v", err)
	}
	if _, err := create(orgB, flowB, "Code", nil, ""); err != nil {
		t.Errorf("the same name in another organization: %v", err)
	}
	// A workflow of another organization takes no step through this one's route.
	if _, err := create(orgB, flowA, "intruder", nil, ""); status(err) != http.StatusNotFound {
		t.Errorf("create in another organization's workflow: %v, want 404", err)
	}
	if got := order(orgA, flowA); got != "Code,Check,Ship,Fix" {
		t.Fatalf("order = %s", got)
	}

	// Move: the others shift by one, in one transaction with the field change.
	patch := func(org, wf pgtype.UUID, id string, f func(in *PatchWorkflowStepInput)) (*WorkflowStepOutput, error) {
		in := &PatchWorkflowStepInput{OrgID: uuidString(org), WorkflowID: uuidString(wf), StepID: id}
		f(in)
		return api.Patch(sctx, in)
	}
	p, err := patch(orgA, flowA, d.Body.Step.ID, func(in *PatchWorkflowStepInput) {
		in.Body.Position.Sent, in.Body.Position.Value = true, 1
		in.Body.Name.Sent, in.Body.Name.Value = true, "Fix it"
	})
	if err != nil || p.Body.Step.Position != 1 || p.Body.Step.Name != "Fix it" {
		t.Fatalf("move and rename = %+v (%v)", p, err)
	}
	if got := order(orgA, flowA); got != "Code,Fix it,Check,Ship" {
		t.Errorf("after the move = %s", got)
	}
	if _, err := patch(orgA, flowA, c.Body.Step.ID, func(in *PatchWorkflowStepInput) { in.Body.Position.Sent, in.Body.Position.Value = true, 0 }); err != nil {
		t.Fatal(err)
	}
	if got := order(orgA, flowA); got != "Ship,Code,Fix it,Check" {
		t.Errorf("after the second move = %s", got)
	}
	// A rename onto another step's name (other case) is a 409 and the move that came with it did not happen.
	if _, err := patch(orgA, flowA, c.Body.Step.ID, func(in *PatchWorkflowStepInput) {
		in.Body.Name.Sent, in.Body.Name.Value = true, "check"
		in.Body.Position.Sent, in.Body.Position.Value = true, 3
	}); status(err) != http.StatusConflict {
		t.Errorf("rename onto another step: %v, want 409", err)
	}
	if got := order(orgA, flowA); got != "Ship,Code,Fix it,Check" {
		t.Errorf("a refused patch moved the step: %s", got)
	}

	// Delete closes the gap.
	if _, err := api.Delete(sctx, &WorkflowStepInput{OrgID: uuidString(orgA), WorkflowID: uuidString(flowA), StepID: a.Body.Step.ID}); err != nil {
		t.Fatal(err)
	}
	if got := order(orgA, flowA); got != "Ship,Fix it,Check" {
		t.Errorf("after delete = %s", got)
	}
	if _, err := api.Delete(sctx, &WorkflowStepInput{OrgID: uuidString(orgA), WorkflowID: uuidString(flowA), StepID: a.Body.Step.ID}); status(err) != http.StatusNotFound {
		t.Errorf("second delete: %v, want 404", err)
	}
	// The deleted name is free again.
	if _, err := create(orgA, flowA, "Code", nil, ""); err != nil {
		t.Errorf("reusing a deleted name: %v", err)
	}

	// The SQL's own predicates, with no handler precheck in front. Org B and
	// workflow B name org A's workflow or step: no row is found, changed or removed.
	stepID := b.Body.Step.ID
	sid, _ := parseUUID(stepID)
	for name, c := range map[string]struct{ org, wf pgtype.UUID }{
		"another organization, the workflow's own id": {orgB, flowA},
		"the organization's other workflow":           {orgA, flowA2},
		"another organization's workflow":             {orgB, flowB},
	} {
		if _, err := q.GetWorkflowStep(ctx, sqlc.GetWorkflowStepParams{ID: sid, WorkflowID: c.wf, OrganizationID: c.org}); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("GetWorkflowStep via %s: %v, want no rows", name, err)
		}
		if _, err := q.UpdateWorkflowStep(ctx, sqlc.UpdateWorkflowStepParams{ID: sid, WorkflowID: c.wf, OrganizationID: c.org, Name: "hijacked", UpdatedBy: "intruder"}); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("UpdateWorkflowStep via %s: %v, want no rows", name, err)
		}
		if n, err := q.DeleteWorkflowStep(ctx, sqlc.DeleteWorkflowStepParams{ID: sid, WorkflowID: c.wf, OrganizationID: c.org}); err != nil || n != 0 {
			t.Errorf("DeleteWorkflowStep via %s: %d rows (%v), want none", name, n, err)
		}
	}
	// A list of org A's workflow through org B finds nothing; so does a mismatched pair.
	if rows, err := q.ListWorkflowSteps(ctx, sqlc.ListWorkflowStepsParams{WorkflowID: flowA, OrganizationID: orgB}); err != nil || len(rows) != 0 {
		t.Errorf("ListWorkflowSteps across organizations: %d rows (%v)", len(rows), err)
	}
	if _, err := q.InsertWorkflowStep(ctx, sqlc.InsertWorkflowStepParams{ID: sid, WorkflowID: flowA, OrganizationID: orgB, Name: "x", CreatedBy: "intruder"}); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("InsertWorkflowStep across organizations: %v, want no rows", err)
	}
	// Reordering through the wrong organization or workflow renumbers nothing.
	ids := []pgtype.UUID{}
	rows, _ := q.ListWorkflowSteps(ctx, sqlc.ListWorkflowStepsParams{WorkflowID: flowA, OrganizationID: orgA})
	for i := len(rows) - 1; i >= 0; i-- {
		ids = append(ids, rows[i].ID)
	}
	for name, c := range map[string]struct{ org, wf pgtype.UUID }{"organization": {orgB, flowA}, "workflow": {orgA, flowA2}} {
		if n, err := q.ReorderWorkflowSteps(ctx, sqlc.ReorderWorkflowStepsParams{Ids: ids, WorkflowID: c.wf, OrganizationID: c.org}); err != nil || n != 0 {
			t.Errorf("ReorderWorkflowSteps via the wrong %s: %d rows (%v), want none", name, n, err)
		}
		if err := q.CompactWorkflowSteps(ctx, sqlc.CompactWorkflowStepsParams{WorkflowID: c.wf, OrganizationID: c.org}); err != nil {
			t.Fatal(err)
		}
	}
	if got := order(orgA, flowA); got != "Ship,Fix it,Check,Code" {
		t.Errorf("after the refused reorders = %s", got)
	}
	if g, err := api.Get(sctx, &WorkflowStepInput{OrgID: uuidString(orgA), WorkflowID: uuidString(flowA), StepID: stepID}); err != nil || g.Body.Step.Name != "Check" || g.Body.Step.UpdatedBy != testSub {
		t.Errorf("org A's step after the cross-organization calls: %+v (%v)", g, err)
	}
	// Compact closes a gap, and a right-scoped reorder renumbers in the listed order.
	if _, err := pool.Exec(ctx, `UPDATE workflow_steps SET position = position * 2 + 5 WHERE workflow_id = $1`, flowA); err != nil {
		t.Fatal(err)
	}
	if err := q.CompactWorkflowSteps(ctx, sqlc.CompactWorkflowStepsParams{WorkflowID: flowA, OrganizationID: orgA}); err != nil {
		t.Fatal(err)
	}
	if got := order(orgA, flowA); got != "Ship,Fix it,Check,Code" {
		t.Errorf("after compacting a gappy list = %s", got)
	}
	if n, err := q.ReorderWorkflowSteps(ctx, sqlc.ReorderWorkflowStepsParams{Ids: ids, WorkflowID: flowA, OrganizationID: orgA}); err != nil || n != int64(len(ids)) {
		t.Errorf("ReorderWorkflowSteps: %d rows (%v), want %d", n, err, len(ids))
	}
	if got := order(orgA, flowA); got != "Code,Check,Fix it,Ship" {
		t.Errorf("after the reorder = %s", got)
	}

	// The table's own CHECKs and constraints, behind the handler's.
	ins := func(wf pgtype.UUID, name, prompt, skill, by string, pos int) error {
		_, err := pool.Exec(ctx, `INSERT INTO workflow_steps (id, workflow_id, name, prompt, skill_name, position, created_by, updated_by) VALUES (gen_random_uuid(), $1, $2, $3, $4, $5, $6, $6)`,
			wf, name, prompt, skill, pos, by)
		return err
	}
	code := func(err error) string {
		var pg *pgconn.PgError
		if errors.As(err, &pg) {
			return pg.Code
		}
		return ""
	}
	if err := ins(flowA2, "control", "", "", "u", 50); err != nil {
		t.Fatalf("control insert: %v", err)
	}
	for name, err := range map[string]error{
		"empty name":     ins(flowA2, "", "", "", "u", 51),
		"padded name":    ins(flowA2, " padded", "", "", "u", 52),
		"name over 100":  ins(flowA2, strings.Repeat("a", 101), "", "", "u", 53),
		"prompt > 20000": ins(flowA2, "p", strings.Repeat("p", 20001), "", "u", 54),
		"bad skill":      ins(flowA2, "sk", "", "Not A Skill", "u", 58),
		"skill over 64":  ins(flowA2, "sk2", "", strings.Repeat("a", 65), "u", 59),
		"negative":       ins(flowA2, "neg", "", "", "u", -1),
		"empty creator":  ins(flowA2, "cr", "", "", "", 60),
	} {
		if code(err) != "23514" {
			t.Errorf("%s: %v, want a check violation (23514)", name, err)
		}
	}
	if code(ins(flowA2, "CONTROL", "", "", "u", 61)) != "23505" {
		t.Error("a name differing only by case was not a unique violation")
	}
	if code(ins(flowA2, "other", "", "", "u", 50)) != "23505" {
		t.Error("two steps at one position were accepted")
	}
	if err := ins(flowA2, strings.Repeat("é", 100), strings.Repeat("p", 20000), strings.Repeat("a", 64), "u", 62); err != nil {
		t.Errorf("the caps themselves: %v", err)
	}
	ghost, _ := newUUID()
	if code(ins(ghost, "orphan", "", "", "u", 0)) != "23503" {
		t.Error("a step of no workflow was accepted")
	}
	// The answers table's own CHECKs: a label is trimmed, 1 to 50 characters and never Any.
	var control string
	if err := pool.QueryRow(ctx, `SELECT id FROM workflow_steps WHERE workflow_id = $1 AND name = 'control'`, flowA2).Scan(&control); err != nil {
		t.Fatal(err)
	}
	insAns := func(label string, pos int) error {
		_, err := pool.Exec(ctx, `INSERT INTO workflow_step_answers (id, step_id, label, position) VALUES (gen_random_uuid(), $1, $2, $3)`, control, label, pos)
		return err
	}
	if err := insAns("ok", 0); err != nil {
		t.Fatalf("control answer: %v", err)
	}
	for name, err := range map[string]error{
		"Any": insAns("Any", 1), "any lower": insAns("any", 2), "ANY": insAns("ANY", 3), "empty": insAns("", 4),
		"padded": insAns(" x", 5), "over 50": insAns(strings.Repeat("a", 51), 6), "negative position": insAns("neg", -1),
	} {
		if code(err) != "23514" {
			t.Errorf("answer %s: %v, want a check violation (23514)", name, err)
		}
	}
	if code(insAns("OK", 7)) != "23505" {
		t.Error("an answer label differing only by case was not a unique violation")
	}
	if code(insAns("other", 0)) != "23505" {
		t.Error("two answers at one position were accepted")
	}
	for _, l := range []string{"Anyone", "any thing", strings.Repeat("é", 50)} {
		if err := insAns(l, 10+len(l)); err != nil {
			t.Errorf("answer %q: %v", l, err)
		}
	}

	// Deleting a workflow takes its steps with it.
	if _, err := pool.Exec(ctx, `DELETE FROM workflows WHERE id = $1`, flowA2); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM workflow_steps WHERE workflow_id = $1`, flowA2).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d steps survive their workflow (%v)", n, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM workflow_step_answers WHERE step_id = $1`, control).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d answers survive their step (%v)", n, err)
	}
}
