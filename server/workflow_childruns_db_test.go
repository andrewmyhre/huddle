package server

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Child runs over Postgres (IMM-3166, ADR 0005): migration 000122's columns and
// CHECKs, the unique (execution, item) that makes creation idempotent, the
// tree cap in the insert, the cascade of cancel and the API's rules for child
// runs. workflow_childruns_test.go runs the walk scenarios in memory.

func TestSubWorkflowOverPostgres(t *testing.T) {
	t.Parallel()
	f := newEngineFix(t, always("Ok"))
	top, child := parentAndChild()
	id := f.insertRun(top, nil, RunPending)
	f.run(id)
	okRun(t, f.get(id), RunFinished)
	eq(t, f.trail(id), []string{"P1:finished:Any", "S:finished:Any", "P2:finished:Any"})
	var cid pgtype.UUID
	if err := f.pool.QueryRow(f.ctx, `SELECT id FROM workflow_runs WHERE parent_run_id = $1`, id).Scan(&cid); err != nil {
		t.Fatal(err)
	}
	c := f.get(cid)
	okRun(t, c, RunFinished)
	if c.Depth != 1 || c.RootRunID != id || !c.ItemIndex.Valid || len(c.Output) == 0 || c.StartedBy != testSub || c.ProjectID != f.project {
		t.Fatalf("child run = %+v", c)
	}
	eq(t, f.trail(cid), []string{"C1:finished:Any", "C2:finished:Any"})
	_ = child
}

func TestFailedChildFailsParentOverPostgres(t *testing.T) {
	t.Parallel()
	f := newEngineFix(t, func(l StepLaunch) StepResult {
		if strings.HasSuffix(l.Title, "C2") {
			return StepResult{Error: "boom"}
		}
		return answerWith("Ok")
	})
	top, _ := parentAndChild()
	id := f.insertRun(top, nil, RunPending)
	f.run(id)
	r := f.get(id)
	okRun(t, r, RunFailed)
	if !strings.Contains(r.Error, "boom") {
		t.Fatalf("error %q", r.Error)
	}
	eq(t, f.trail(id), []string{"P1:finished:Any", "S:failed:"})
}

func TestRecursionDepthCapOverPostgres(t *testing.T) {
	t.Parallel()
	f := newEngineFix(t, always("Ok"))
	top := wf(flowSpec{names: []string{"Work", "Call"}, links: []string{"Work:*>Call"}})
	top.Name = "recur"
	call(&top, &top, "Call", top, nil)
	known(&top, top)
	id := f.insertRun(top, nil, RunPending)
	f.run(id)
	r := f.get(id)
	okRun(t, r, RunFailed)
	if !strings.Contains(r.Error, "would run 6 levels deep") {
		t.Fatalf("error %q", r.Error)
	}
	var n, deepest int
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*), max(depth) FROM workflow_runs WHERE id = $1 OR root_run_id = $1`, id).Scan(&n, &deepest); err != nil || n != 6 || deepest != 5 {
		t.Fatalf("%d runs, deepest %d: %v", n, deepest, err)
	}
}

func TestChildRunInsertRulesOverPostgres(t *testing.T) {
	t.Parallel()
	f := newEngineFix(t, always("Ok"))
	top, child := parentAndChild()
	id := f.insertRun(top, nil, RunRunning)
	execID, _ := newUUID()
	if _, err := f.q.InsertWorkflowRunStep(f.ctx, sqlc.InsertWorkflowRunStepParams{ID: execID, RunID: id, Seq: 0, StepID: stepUUID(top.Steps[1].ID), StepName: "S", StepKind: kindSubWorkflow}); err != nil {
		t.Fatal(err)
	}
	run := f.get(id)
	x := &sqlc.WorkflowRunStep{ID: execID}
	spec := subSpec{calleeID: child.WorkflowID, callee: child, inputs: map[string]string{"q": "x"}}
	a, err := f.eng.childRun(f.ctx, run, x, spec)
	if err != nil {
		t.Fatal(err)
	}
	// Idempotent on (execution, item), and a repeat is the same row.
	b, err := f.eng.childRun(f.ctx, run, x, spec)
	if err != nil || a.ID != b.ID {
		t.Fatalf("second call: %v %v", b.ID, err)
	}
	var n int
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM workflow_runs WHERE parent_run_id = $1`, id).Scan(&n); err != nil || n != 1 {
		t.Fatalf("%d children: %v", n, err)
	}
	// The tree cap is in the insert: no row, no error.
	other, _ := newUUID()
	_, err = f.q.InsertChildWorkflowRun(f.ctx, sqlc.InsertChildWorkflowRunParams{ID: other, WorkflowName: "x", Inputs: []byte(`{}`), Snapshot: []byte(`{}`),
		ParentStepExecutionID: execID, ItemIndex: pgtype.Int4{Int32: 1, Valid: true}, ParentRunID: id, MaxChildren: 1})
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("an insert over the cap: %v", err)
	}
	// The table's own rules: depth at most 5, all tree columns or none.
	if _, err := f.pool.Exec(f.ctx, `UPDATE workflow_runs SET depth = 6 WHERE id = $1`, a.ID); err == nil {
		t.Fatal("depth 6 was accepted")
	}
	if _, err := f.pool.Exec(f.ctx, `UPDATE workflow_runs SET root_run_id = NULL WHERE id = $1`, a.ID); err == nil {
		t.Fatal("a child without its root was accepted")
	}
}

// A child cannot be cancelled alone (409); cancelling the top run cancels the
// whole tree in one transaction, and the list shows top runs only.
func TestCancelAndListOfChildRunsOverPostgres(t *testing.T) {
	t.Parallel()
	f := newEngineFix(t, always("Ok"))
	top, child := parentAndChild()
	id := f.insertRun(top, nil, RunRunning)
	execID, _ := newUUID()
	if _, err := f.q.InsertWorkflowRunStep(f.ctx, sqlc.InsertWorkflowRunStepParams{ID: execID, RunID: id, Seq: 0, StepID: stepUUID(top.Steps[1].ID), StepName: "S", StepKind: kindSubWorkflow}); err != nil {
		t.Fatal(err)
	}
	c, err := f.eng.childRun(f.ctx, f.get(id), &sqlc.WorkflowRunStep{ID: execID}, subSpec{calleeID: child.WorkflowID, callee: child, inputs: map[string]string{"q": "x"}})
	if err != nil {
		t.Fatal(err)
	}
	store := pgWorkflowRunStore{pool: f.pool, Queries: f.q}
	if _, err := store.Cancel(f.ctx, f.project, c.ID, testSub); !errors.Is(err, errRunIsChild) {
		t.Fatalf("cancel a child: %v", err)
	}
	rows, err := store.List(f.ctx, sqlc.ListWorkflowRunsParams{ProjectID: f.project, RowLimit: 10})
	if err != nil || len(rows) != 1 || rows[0].ID != id {
		t.Fatalf("list = %d rows, %v", len(rows), err)
	}
	got, err := store.Get(f.ctx, f.project, id)
	if err != nil || len(got.Children) != 1 || got.Children[0].ID != c.ID {
		t.Fatalf("children = %+v, %v", got.Children, err)
	}
	if d := runDetailOut(got); len(d.Children) != 1 || d.Children[0].ItemIndex != 0 || d.Children[0].ParentStepExecutionID != uuidString(execID) {
		t.Fatalf("detail children = %+v", d.Children)
	}
	if _, err := store.Cancel(f.ctx, f.project, id, testSub); err != nil {
		t.Fatal(err)
	}
	if r := f.get(c.ID); r.Status != RunCancelled || r.CancelledBy != testSub {
		t.Fatalf("child after cancel = %s by %q", r.Status, r.CancelledBy)
	}
	_ = context.Background
}
