package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Yield outputs over Postgres (IMM-3222, ADR 0006 section 3.5): the entries are
// read back from the item runs' rows, the size is measured by pg_column_size,
// and a restart rebuilds them. workflow_yield_test.go runs more cases in memory.

// dbEachOutput is the stored output of the run's execution at seq.
func (f *engineFix) dbEachOutput(run pgtype.UUID, seq int32) eachOut {
	f.t.Helper()
	var raw []byte
	if err := f.pool.QueryRow(f.ctx, `SELECT output FROM workflow_run_steps WHERE run_id = $1 AND seq = $2`, run, seq).Scan(&raw); err != nil {
		f.t.Fatal(err)
	}
	var o eachOut
	if err := json.Unmarshal(raw, &o); err != nil {
		f.t.Fatalf("output %s: %v", raw, err)
	}
	return o
}

func TestYieldOverPostgres(t *testing.T) {
	t.Parallel()
	f := newEngineFix(t, dbIDs("a", "b", "c"))
	id := f.insertRun(yieldFlow(2, "B1", "B2"), nil, RunPending)
	f.run(id)
	okRun(t, f.get(id), RunFinished)
	o := f.dbEachOutput(id, 1).Output
	eq(t, yieldTrail(o.Yields), []string{"0:b1:Any", "0:b2:Any", "1:b1:Any", "1:b2:Any", "2:b1:Any", "2:b2:Any"})
	if o.Count != 3 || o.Finished != 3 || o.Truncated || !strings.Contains(string(o.Yields[0].Output), "n-Ok") {
		t.Fatalf("output = %+v", o)
	}
}

func TestYieldFailedItemOverPostgres(t *testing.T) {
	t.Parallel()
	var b2 atomic.Int32
	script := dbIDs("a", "b", "c", "d")
	f := newEngineFix(t, func(l StepLaunch) StepResult {
		if strings.HasSuffix(l.Title, "B2") && b2.Add(1) == 2 {
			return StepResult{Error: "boom"}
		}
		return script(l)
	})
	id := f.insertRun(yieldFlow(1, "B1", "B2"), nil, RunPending)
	f.run(id)
	okRun(t, f.get(id), RunFailed)
	o := f.dbEachOutput(id, 1).Output
	eq(t, yieldTrail(o.Yields), []string{"0:b1:Any", "0:b2:Any", "1:b1:Any"})
	if o.Finished != 1 || o.Failed != 1 || o.Skipped != 2 {
		t.Fatalf("output = %+v", o)
	}
}

// Over 64 KiB as Postgres measures it, the outputs go and truncated is set.
func TestYieldTruncatedOverPostgres(t *testing.T) {
	t.Parallel()
	big := strings.Repeat("y", 30000)
	script := dbIDs("a", "b", "c")
	f := newEngineFix(t, func(l StepLaunch) StepResult {
		if strings.HasSuffix(l.Title, "B1") {
			b, _ := json.Marshal(map[string]any{"answer": "Ok", "output": map[string]any{"text": big}})
			return StepResult{Succeeded: true, Output: b}
		}
		return script(l)
	})
	id := f.insertRun(yieldFlow(1, "B1"), nil, RunPending)
	f.run(id)
	okRun(t, f.get(id), RunFinished)
	o := f.dbEachOutput(id, 1).Output
	if !o.Truncated || len(o.Yields) != 3 || len(o.Yields[0].Output) != 0 {
		t.Fatalf("output = %+v, want 3 entries without outputs", o)
	}
}

// A restart reads the entries an item yielded before the stop from its rows.
func TestYieldRestartOverPostgres(t *testing.T) {
	t.Parallel()
	f := newEngineFix(t, dbIDs())
	top := yieldFlow(1, "B1")
	id := f.insertRun(top, nil, RunRunning)
	split, _ := newUUID()
	if _, err := f.q.InsertWorkflowRunStep(f.ctx, sqlc.InsertWorkflowRunStepParams{ID: split, RunID: id, Seq: 0, StepID: stepUUID(top.Steps[0].ID), StepName: "Split", StepKind: kindPrompt}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.q.FinishWorkflowRunStep(f.ctx, sqlc.FinishWorkflowRunStepParams{ID: split, Status: RunFinished, Answer: anyAnswer, Output: []byte(`{"answer":"Ok","output":{"ids":["i0","i1"]}}`)}); err != nil {
		t.Fatal(err)
	}
	each, _ := newUUID()
	if _, err := f.q.InsertWorkflowRunStep(f.ctx, sqlc.InsertWorkflowRunStepParams{ID: each, RunID: id, Seq: 1, StepID: stepUUID(top.Steps[1].ID), StepName: "Each", StepKind: kindForEach, Scope: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	// Item 0 finished before the stop, B1 having yielded.
	body := WorkflowRunSnapshot{WorkflowID: top.WorkflowID, Name: top.Name, Steps: top.Steps[1].Body.Steps, Links: top.Steps[1].Body.Links}
	snap, _ := json.Marshal(body)
	cid, _ := newUUID()
	run := f.get(id)
	if _, err := f.q.InsertChildWorkflowRun(f.ctx, sqlc.InsertChildWorkflowRunParams{ID: cid, WorkflowID: run.WorkflowID, WorkflowName: "flow › Each", Inputs: []byte(`{}`), Snapshot: snap,
		ParentStepExecutionID: each, ItemIndex: pgtype.Int4{Int32: 0, Valid: true}, ParentRunID: run.ID, MaxChildren: maxTreeChildren, Item: []byte(`"i0"`)}); err != nil {
		t.Fatal(err)
	}
	for seq, s := range []struct{ name, answer, out string }{{"B1", "Before", `{"answer":"Before","output":{"note":"before"}}`}, {"B2", "Any", `{}`}} {
		x, _ := newUUID()
		if _, err := f.q.InsertWorkflowRunStep(f.ctx, sqlc.InsertWorkflowRunStepParams{ID: x, RunID: cid, Seq: int32(seq), StepID: stepUUID(body.Steps[seq].ID), StepName: s.name, StepKind: kindPrompt}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.q.FinishWorkflowRunStep(f.ctx, sqlc.FinishWorkflowRunStepParams{ID: x, Status: RunFinished, Answer: s.answer, Output: []byte(s.out)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.pool.Exec(f.ctx, `UPDATE workflow_runs SET status = 'finished', finished_at = now() WHERE id = $1`, cid); err != nil {
		t.Fatal(err)
	}
	f.eng.base = nil
	if err := f.eng.Begin(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.wait(id)
	okRun(t, f.get(id), RunFinished)
	ys := f.dbEachOutput(id, 1).Output.Yields
	eq(t, yieldTrail(ys), []string{"0:b1:Before", "1:b1:Any"})
	if !strings.Contains(string(ys[0].Output), "before") {
		t.Fatalf("item 0's entry = %s", ys[0].Output)
	}
}

// The yield rules over Postgres (IMM-3222): the routes under the workflow's
// lock, the column and its CHECK.
func TestWorkflowStepYieldOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	org, _ := newUUID()
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: org, Slug: "wfy-a", Name: "wfy-a", CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	sctx := noteRequestSession(ctx, &Session{UserID: testSub})
	wfAPI, api := NewWorkflowAPI(pool, nil), NewWorkflowStepAPI(pool, nil)
	in := &CreateWorkflowInput{OrgID: uuidString(org)}
	in.Body.Name = "yields"
	w, err := wfAPI.Create(sctx, in)
	if err != nil {
		t.Fatal(err)
	}
	flow := w.Body.Workflow.ID
	create := func(name, kind, parent string, yield bool) (WorkflowStep, error) {
		in := &CreateWorkflowStepInput{OrgID: uuidString(org), WorkflowID: flow}
		in.Body.Name, in.Body.Kind, in.Body.ParentStepID, in.Body.Yield = name, kind, parent, yield
		out, err := api.Create(sctx, in)
		if err != nil {
			return WorkflowStep{}, err
		}
		return out.Body.Step, nil
	}
	patch := func(id string, set func(*PatchWorkflowStepInput)) (WorkflowStep, error) {
		in := &PatchWorkflowStepInput{OrgID: uuidString(org), WorkflowID: flow, StepID: id}
		set(in)
		out, err := api.Patch(sctx, in)
		if err != nil {
			return WorkflowStep{}, err
		}
		return out.Body.Step, nil
	}
	is422 := func(what string, err error) {
		t.Helper()
		var se interface{ GetStatus() int }
		if !errors.As(err, &se) || se.GetStatus() != http.StatusUnprocessableEntity || !strings.Contains(err.Error(), "only a step inside a for-each body can yield") {
			t.Fatalf("%s: %v, want the yield 422", what, err)
		}
	}
	_, err = create("Top", "", "", true)
	is422("yield at the top", err)
	each, err := create("Each", kindForEach, "", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"", kindForEach, kindJoin} {
		s, err := create("Body "+k, k, each.ID, true)
		if err != nil || !s.Yield || parentOf(s) != each.ID {
			t.Fatalf("a yielding %q body step: %+v %v", k, s, err)
		}
	}
	plan, err := create("Plan", "", each.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if s, err := patch(plan.ID, func(in *PatchWorkflowStepInput) { in.Body.Yield.Sent, in.Body.Yield.Value = true, true }); err != nil || !s.Yield {
		t.Fatalf("patch yield: %+v %v", s, err)
	}
	toTop := func(in *PatchWorkflowStepInput) { in.Body.ParentStepID.Sent, in.Body.ParentStepID.Null = true, true }
	_, err = patch(plan.ID, toTop)
	is422("a yielding step moved to the top", err)
	if s, err := patch(plan.ID, func(in *PatchWorkflowStepInput) {
		toTop(in)
		in.Body.Yield.Sent, in.Body.Yield.Value = true, false
	}); err != nil || s.Yield || s.ParentStepID != nil {
		t.Fatalf("a move to the top with yield false: %+v %v", s, err)
	}
	_, err = patch(plan.ID, func(in *PatchWorkflowStepInput) { in.Body.Yield.Sent, in.Body.Yield.Value = true, true })
	is422("yield on a top-level step", err)
	// The CHECK holds the rule for any other writer.
	if _, err := pool.Exec(ctx, `UPDATE workflow_steps SET yield = true WHERE id = $1`, plan.ID); sqlState(err) != "23514" {
		t.Fatalf("yield on a top-level row: %v, want a check violation", err)
	}
}
