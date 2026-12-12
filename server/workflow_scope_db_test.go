package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Per-scope validation and its run refusals over the real test Postgres
// (IMM-3218, ADR 0006 section 3.8), with the PR #181 review's cases: deleting
// a for-each whose workflow has run history keeps the history readable, and
// a workflow two levels of callees, or a for_each callee, above a body starts
// (the "not runnable yet" refusal is gone since IMM-3220). Runs only where HUDDLE_TEST_DATABASE_URL is set
// (CI).
func TestWorkflowScopesOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	newID := func() pgtype.UUID {
		u, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	org := newID()
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: org, Slug: "wfs-a", Name: "wfs-a", CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	project := newID()
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: project, Slug: "wfs-p", Name: "wfs-p", CreatedBy: testSub, OrganizationID: org}); err != nil {
		t.Fatal(err)
	}
	sctx := noteRequestSession(ctx, &Session{UserID: testSub})
	wfAPI, api := NewWorkflowAPI(pool, nil), NewWorkflowStepAPI(pool, nil)
	runs := NewWorkflowRunAPI(pool, nil).WithRunner(&recordingRunner{})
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
	want := func(what string, err error, code int, detail string) {
		t.Helper()
		if status(err) != code || (err != nil && !strings.Contains(err.Error(), detail)) {
			t.Fatalf("%s: %v (status %d), want %d with %q", what, err, status(err), code, detail)
		}
	}
	mkFlow := func(name string) string {
		in := &CreateWorkflowInput{OrgID: uuidString(org)}
		in.Body.Name = name
		out, err := wfAPI.Create(sctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return out.Body.Workflow.ID
	}
	type stepSpec struct{ name, kind, parent, callee, list string }
	mk := func(wf string, s stepSpec) WorkflowStep {
		t.Helper()
		in := &CreateWorkflowStepInput{OrgID: uuidString(org), WorkflowID: wf}
		in.Body.Name, in.Body.Kind, in.Body.ParentStepID = s.name, s.kind, s.parent
		in.Body.CallWorkflowID, in.Body.ListPath = s.callee, s.list
		if s.kind == "" {
			in.Body.Prompt = "do " + s.name
		}
		out, err := api.Create(sctx, in)
		if err != nil {
			t.Fatalf("create %s: %v", s.name, err)
		}
		return out.Body.Step
	}
	link := func(wf, from, to string) {
		t.Helper()
		in := &CreateWorkflowLinkInput{OrgID: uuidString(org), WorkflowID: wf}
		in.Body.FromStepID, in.Body.ToStepID = from, to
		if _, err := api.CreateLink(sctx, in); err != nil {
			t.Fatalf("link: %v", err)
		}
	}
	warnings := func(wf string) map[string]bool {
		out, err := api.ListLinks(sctx, &WorkflowStepsInput{OrgID: uuidString(org), WorkflowID: wf})
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]bool{}
		for _, w := range out.Body.Validation.Warnings {
			got[w.Kind+"/"+w.StepID] = true
		}
		return got
	}
	start := func(wf string) (WorkflowRunDetail, error) {
		in := &StartWorkflowRunInput{ProjectID: uuidString(project)}
		in.Body.WorkflowID = wf
		out, err := runs.Start(sctx, in)
		if err != nil {
			return WorkflowRunDetail{}, err
		}
		return out.Body.Run, nil
	}

	leaf := mkFlow("leaf")
	mk(leaf, stepSpec{name: "Leaf"})

	// A body is checked as its own scope: its first step is its start, so
	// body steps are not unreachable from the top level, and one body step
	// that nothing links to is.
	bodies := mkFlow("with a body")
	top := mk(bodies, stepSpec{name: "Top"})
	each := mk(bodies, stepSpec{name: "Each", kind: kindForEach, list: "steps.top.output.items"})
	plan := mk(bodies, stepSpec{name: "Plan", parent: each.ID})
	build := mk(bodies, stepSpec{name: "Build", parent: each.ID})
	stray := mk(bodies, stepSpec{name: "Stray", parent: each.ID})
	link(bodies, top.ID, each.ID)
	link(bodies, plan.ID, build.ID)
	got := warnings(bodies)
	for _, id := range []string{plan.ID, build.ID} {
		if got["unreachable/"+id] {
			t.Errorf("body step %s is unreachable: %v", id, got)
		}
	}
	if !got["unreachable/"+stray.ID] || got["empty_body/"+each.ID] || got["missing_workflow/"+each.ID] {
		t.Errorf("warnings = %v, want only Stray unreachable in the body", got)
	}

	// A for-each with neither body nor callee refuses a start with empty_body.
	empty := mkFlow("empty for-each")
	et := mk(empty, stepSpec{name: "Top"})
	ee := mk(empty, stepSpec{name: "Each", kind: kindForEach, list: "steps.top.output.items"})
	link(empty, et.ID, ee.ID)
	_, err := start(empty)
	want("start with an empty for-each", err, http.StatusUnprocessableEntity, "empty_body")

	// A top-level for-each over item.<path> saves (item is valid in a body),
	// but there is no item to read, so it refuses a start with no_list_path
	// (PR #185 review).
	itemTop := mkFlow("item at the top")
	it := mk(itemTop, stepSpec{name: "Top"})
	ie := mk(itemTop, stepSpec{name: "Each", kind: kindForEach, callee: leaf, list: "item.tags"})
	link(itemTop, it.ID, ie.ID)
	if got := warnings(itemTop); !got["no_list_path/"+ie.ID] || got["item_outside_body/"+ie.ID] {
		t.Errorf("warnings = %v, want no_list_path on Each", got)
	}
	_, err = start(itemTop)
	want("start with a top-level for-each over item", err, http.StatusUnprocessableEntity, "no_list_path")

	// A body is runnable (IMM-3220): a start two levels of callees above it
	// (outer, mid, then the workflow with a body) and through a for_each
	// callee is not refused, and the body is in the called map's snapshot.
	mid := mkFlow("mid")
	mk(mid, stepSpec{name: "Call bodies", kind: kindSubWorkflow, callee: bodies})
	outer := mkFlow("outer")
	mk(outer, stepSpec{name: "Call mid", kind: kindSubWorkflow, callee: mid})
	ran, err := start(outer)
	want("start two levels above a body", err, http.StatusOK, "")
	if c, ok := ran.Snapshot.Called[bodies]; !ok || len(c.Steps) != 2 || c.Steps[1].Body == nil || len(c.Steps[1].Body.Steps) != 3 {
		t.Errorf("the called map's body workflow = %+v", ran.Snapshot.Called[bodies])
	}
	loop := mkFlow("loops over bodies")
	lt := mk(loop, stepSpec{name: "Top"})
	le := mk(loop, stepSpec{name: "Each", kind: kindForEach, callee: bodies, list: "steps.top.output.items"})
	link(loop, lt.ID, le.ID)
	_, err = start(loop)
	want("start with a for_each calling a body", err, http.StatusOK, "")

	// Deleting a for-each, and its body, keeps the run history of its
	// workflow: workflow_run_steps name step ids but hold no foreign key to
	// them, and the run reads as before.
	hist := mkFlow("history")
	ht := mk(hist, stepSpec{name: "Top"})
	he := mk(hist, stepSpec{name: "Each", kind: kindForEach, callee: leaf, list: "steps.top.output.items"})
	link(hist, ht.ID, he.ID)
	run, err := start(hist)
	if err != nil {
		t.Fatalf("start the call form: %v", err)
	}
	runID := stepUUID(run.ID)
	for i, s := range []WorkflowStep{ht, he} {
		kind := kindPrompt
		if s.Kind != "" {
			kind = s.Kind
		}
		if _, err := q.InsertWorkflowRunStep(ctx, sqlc.InsertWorkflowRunStepParams{ID: newID(), RunID: runID, Seq: int32(i), StepID: stepUUID(s.ID), StepName: s.Name, StepKind: kind}); err != nil {
			t.Fatal(err)
		}
	}
	// Turn the call form into a body (clear the callee, add body steps, one
	// nested), then delete the for-each.
	if _, err := api.Patch(sctx, func() *PatchWorkflowStepInput {
		in := &PatchWorkflowStepInput{OrgID: uuidString(org), WorkflowID: hist, StepID: he.ID}
		in.Body.CallWorkflowID.Sent, in.Body.CallWorkflowID.Null = true, true
		return in
	}()); err != nil {
		t.Fatal(err)
	}
	mk(hist, stepSpec{name: "Inner", kind: kindForEach, parent: he.ID, callee: leaf, list: "steps.top.output.items"})
	mk(hist, stepSpec{name: "Body step", parent: he.ID})
	if _, err := api.Delete(sctx, &WorkflowStepInput{OrgID: uuidString(org), WorkflowID: hist, StepID: he.ID}); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM workflow_steps WHERE workflow_id = $1`, stepUUID(hist)).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 1 {
		t.Errorf("%d steps left after deleting the for-each, want Top only", left)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM workflow_run_steps WHERE run_id = $1`, runID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("%d run steps after the delete, want 2", n)
	}
	read, err := runs.Get(sctx, &WorkflowRunInput{ProjectID: uuidString(project), RunID: run.ID})
	if err != nil {
		t.Fatalf("read the run after the delete: %v", err)
	}
	var names []string
	for _, s := range read.Body.Run.Steps {
		names = append(names, s.StepName)
	}
	if strings.Join(names, ",") != "Top,Each" {
		t.Errorf("run steps = %v, want Top,Each", names)
	}
}
