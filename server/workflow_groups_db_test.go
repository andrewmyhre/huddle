package server

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The workflow groups over the real test Postgres (IMM-3170): migration
// 000120's table, the composite foreign key that keeps a step out of another
// workflow's group, and ON DELETE SET NULL (group_id), which keeps the steps
// when their group goes. Runs only where HUDDLE_TEST_DATABASE_URL is set (CI).
func TestWorkflowGroupsOverPostgres(t *testing.T) {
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
	org := id()
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: org, Slug: "wfg-a", Name: "wfg-a", CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	flowA, flowB := id(), id()
	for i, f := range []pgtype.UUID{flowA, flowB} {
		if _, err := q.InsertWorkflow(ctx, sqlc.InsertWorkflowParams{ID: f, OrganizationID: org, Name: []string{"one", "two"}[i], CreatedBy: testSub}); err != nil {
			t.Fatal(err)
		}
	}
	api := NewWorkflowStepAPI(pool, nil)
	sctx := noteRequestSession(ctx, &Session{UserID: testSub})
	in := func(wf pgtype.UUID) WorkflowStepsInput {
		return WorkflowStepsInput{OrgID: uuidString(org), WorkflowID: uuidString(wf)}
	}
	mkGroup := func(wf pgtype.UUID, label string) WorkflowGroup {
		c := &CreateWorkflowGroupInput{OrgID: uuidString(org), WorkflowID: uuidString(wf)}
		c.Body.Label, c.Body.Color = label, "amber"
		out, err := api.CreateGroup(sctx, c)
		if err != nil {
			t.Fatal(err)
		}
		return out.Body.Group
	}
	gA, gB := mkGroup(flowA, "Plan"), mkGroup(flowB, "Other")
	c := &CreateWorkflowStepInput{OrgID: uuidString(org), WorkflowID: uuidString(flowA)}
	c.Body.Name = "Code"
	st, err := api.Create(sctx, c)
	if err != nil {
		t.Fatal(err)
	}
	patch := func(group any) (*WorkflowStepOutput, error) {
		p := &PatchWorkflowStepInput{OrgID: uuidString(org), WorkflowID: uuidString(flowA), StepID: st.Body.Step.ID}
		p.Body.GroupID.Sent = true
		switch g := group.(type) {
		case nil:
			p.Body.GroupID.Null = true
		case string:
			p.Body.GroupID.Value = g
		}
		return api.Patch(sctx, p)
	}
	// A step joins its own workflow's group but not another workflow's.
	if out, err := patch(gA.ID); err != nil || out.Body.Step.GroupID == nil || *out.Body.Step.GroupID != gA.ID {
		t.Fatalf("join own group: %v %+v", err, out)
	}
	if _, err := patch(gB.ID); err == nil {
		t.Fatal("a step joined another workflow's group")
	}
	// The direct write is refused by the composite foreign key too.
	if _, err := pool.Exec(ctx, `UPDATE workflow_steps SET group_id = $1 WHERE id = $2`, gB.ID, st.Body.Step.ID); err == nil {
		t.Error("the composite foreign key let a step into another workflow's group")
	}
	// Renaming and recolouring.
	pg := &PatchWorkflowGroupInput{OrgID: uuidString(org), WorkflowID: uuidString(flowA), GroupID: gA.ID}
	pg.Body.Label.Sent, pg.Body.Label.Value = true, "Build"
	if out, err := api.PatchGroup(sctx, pg); err != nil || out.Body.Group.Label != "Build" || out.Body.Group.Color != "amber" {
		t.Fatalf("rename: %v %+v", err, out)
	}
	// Deleting the group keeps the step, now in no group.
	if _, err := api.DeleteGroup(sctx, &WorkflowGroupInput{OrgID: uuidString(org), WorkflowID: uuidString(flowA), GroupID: gA.ID}); err != nil {
		t.Fatal(err)
	}
	steps, err := api.List(sctx, &WorkflowStepsInput{OrgID: uuidString(org), WorkflowID: uuidString(flowA)})
	if err != nil || len(steps.Body.Steps) != 1 || steps.Body.Steps[0].GroupID != nil {
		t.Fatalf("after the group's delete: %v %+v", err, steps)
	}
	gl := in(flowB)
	if out, err := api.ListGroups(sctx, &gl); err != nil || len(out.Body.Groups) != 1 {
		t.Fatalf("flow B's groups: %v %+v", err, out)
	}
	// A workflow's delete takes its groups.
	if _, err := q.DeleteWorkflow(ctx, sqlc.DeleteWorkflowParams{ID: flowB, OrganizationID: org}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM workflow_step_groups WHERE workflow_id = $1`, flowB).Scan(&n); err != nil || n != 0 {
		t.Errorf("groups left after the workflow's delete: %d %v", n, err)
	}
	// The label CHECK.
	if _, err := pool.Exec(ctx, `INSERT INTO workflow_step_groups (id, workflow_id, label, created_by, updated_by) VALUES ($1, $2, ' padded ', 'x', 'x')`, id(), flowA); err == nil {
		t.Error("the label CHECK accepted padding")
	}
}
