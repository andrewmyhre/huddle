package server

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Step kinds over the real test Postgres (IMM-3164, migration 000118): the
// kind and its fields round-trip through the routes, the table's CHECKs refuse
// a field the kind does not have, the start route snapshots every called
// workflow once (a workflow that calls itself too) and refuses a workflow the
// engine cannot run yet, and a deleted callee is set to null. Runs only where
// HUDDLE_TEST_DATABASE_URL is set (CI).
func TestWorkflowStepKindsOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	id := func() pgtype.UUID {
		u, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	org, project := id(), id()
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: org, Slug: "wfk-a", Name: "wfk-a", CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: project, Slug: "wfk-p", Name: "wfk-p", CreatedBy: testSub, OrganizationID: org}); err != nil {
		t.Fatal(err)
	}
	sctx := noteRequestSession(ctx, &Session{UserID: testSub})
	wfAPI, stepAPI, runAPI := NewWorkflowAPI(pool, nil), NewWorkflowStepAPI(pool, nil), NewWorkflowRunAPI(pool, nil)
	mkFlow := func(name string, inputs ...WorkflowDeclaredInputIn) string {
		in := &CreateWorkflowInput{OrgID: uuidString(org)}
		in.Body.Name, in.Body.Inputs = name, inputs
		out, err := wfAPI.Create(sctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return out.Body.Workflow.ID
	}
	create := func(wf string, f func(in *CreateWorkflowStepInput)) (WorkflowStep, error) {
		in := &CreateWorkflowStepInput{OrgID: uuidString(org), WorkflowID: wf}
		f(in)
		out, err := stepAPI.Create(sctx, in)
		if err != nil {
			return WorkflowStep{}, err
		}
		return out.Body.Step, nil
	}
	top := mkFlow("top")
	child := mkFlow("child", WorkflowDeclaredInputIn{Name: "issue", Label: "Issue", Required: true})

	plan, err := create(top, func(in *CreateWorkflowStepInput) { in.Body.Name = "Plan" })
	if err != nil || plan.Kind != kindPrompt || plan.Concurrency != 1 {
		t.Fatalf("a default step = %+v (%v)", plan, err)
	}
	each, err := create(top, func(in *CreateWorkflowStepInput) {
		in.Body.Name, in.Body.Kind = "Each", kindForEach
		in.Body.CallWorkflowID, in.Body.ListPath, in.Body.Concurrency = top, "steps.plan.output.ids", 2
		in.Body.InputMap = map[string]string{"issue": "{{item}}"}
	})
	if err != nil {
		t.Fatalf("a for-each that calls its own workflow: %v", err)
	}
	if each.Kind != kindForEach || each.CallWorkflowID == nil || *each.CallWorkflowID != top || each.Concurrency != 2 || each.InputMap["issue"] != "{{item}}" || each.ListPath != "steps.plan.output.ids" {
		t.Errorf("for-each = %+v", each)
	}
	sub, err := create(top, func(in *CreateWorkflowStepInput) {
		in.Body.Name, in.Body.Kind, in.Body.CallWorkflowID = "Call", kindSubWorkflow, child
		in.Body.InputMap = map[string]string{"issue": "{{issue}}"}
	})
	if err != nil {
		t.Fatal(err)
	}

	// The table's CHECKs, bypassing the handler.
	for name, c := range map[string]struct{ sql, id string }{
		"a join with a prompt":              {`UPDATE workflow_steps SET kind = 'join', prompt = 'x' WHERE id = $1`, plan.ID},
		"a prompt step with a callee":       {`UPDATE workflow_steps SET call_workflow_id = workflow_id WHERE id = $1`, plan.ID},
		"a prompt step with a list":         {`UPDATE workflow_steps SET list_path = 'steps.a.b' WHERE id = $1`, plan.ID},
		"a sub-workflow with a list":        {`UPDATE workflow_steps SET list_path = 'steps.a.b' WHERE id = $1`, sub.ID},
		"a sub-workflow with concurrency 2": {`UPDATE workflow_steps SET concurrency = 2 WHERE id = $1`, sub.ID},
		"an unknown kind":                   {`UPDATE workflow_steps SET kind = 'approval' WHERE id = $1`, plan.ID},
		"concurrency 5":                     {`UPDATE workflow_steps SET concurrency = 5 WHERE id = $1`, each.ID},
		"a mapping that is not an object":   {`UPDATE workflow_steps SET input_map = '[]' WHERE id = $1`, each.ID},
	} {
		sid, err := parseUUID(c.id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, c.sql, sid); sqlState(err) != "23514" {
			t.Errorf("%s: %v, want a CHECK violation", name, err)
		}
	}

	// The start route snapshots the callees once each, and the engine cannot run
	// a for-each yet.
	in := &StartWorkflowRunInput{ProjectID: uuidString(project)}
	in.Body.WorkflowID = top
	if _, err := runAPI.Start(sctx, in); statusOf(err) != 422 {
		t.Errorf("starting a workflow with a for-each: %v, want 422", err)
	}
	topID, _ := parseUUID(top)
	snap, err := pgWorkflowRunStore{pool: pool, Queries: q}.Snapshot(ctx, project, topID)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Called) != 2 || snap.Called[top].Name != "top" || snap.Called[child].Name != "child" {
		t.Errorf("called = %d entries, want top (it calls itself) and child, once each", len(snap.Called))
	}
	if len(snap.Called[top].Called) != 0 {
		t.Error("a called entry carries no called map of its own")
	}
	for _, st := range snap.Steps {
		if st.Kind == kindSubWorkflow && (st.CallWorkflowID != child || st.CallWorkflowName != "child") {
			t.Errorf("the sub-workflow step in the snapshot = %+v", st)
		}
	}

	// Deleting the callee sets the step's callee to null; the step stays.
	if _, err := pool.Exec(ctx, `DELETE FROM workflows WHERE id = $1`, child); err != nil {
		t.Fatal(err)
	}
	got, err := stepAPI.Get(sctx, &WorkflowStepInput{OrgID: uuidString(org), WorkflowID: top, StepID: sub.ID})
	if err != nil || got.Body.Step.CallWorkflowID != nil || got.Body.Step.Kind != kindSubWorkflow {
		t.Errorf("after the callee is deleted: %+v (%v)", got.Body.Step, err)
	}
}
