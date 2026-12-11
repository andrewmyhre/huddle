package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Join rules over Postgres (IMM-3193): all_finish and first against the real
// tables, including the single-execution cancel a first join writes.
// workflow_join_rules_test.go runs these and more in memory.

func ruledJoinSpec(rule string) flowSpec {
	s := joinSpec()
	s.joinRules = map[string]string{"J": rule}
	return s
}

func TestJoinAllFinishOverPostgres(t *testing.T) {
	t.Parallel()
	f := newEngineFix(t, func(l StepLaunch) StepResult {
		if strings.HasSuffix(l.Title, "C") {
			return StepResult{Error: "boom"}
		}
		return answerWith("Ok")
	})
	id := f.insertRun(f.snapshot(ruledJoinSpec(joinAllFinish)), nil, RunPending)
	f.run(id)
	okRun(t, f.get(id), RunFinished)
	eq(t, f.placed(id), []string{"A@/prompt:finished", "B@0.0/prompt:finished", "C@0.1/prompt:failed", "J@/join:finished", "D@/prompt:finished"})
}

func TestJoinFirstOverPostgres(t *testing.T) {
	t.Parallel()
	f := newEngineFix(t, always("Ok"))
	f.fake.block["C"] = true
	id := f.insertRun(f.snapshot(ruledJoinSpec(joinFirst)), nil, RunPending)
	f.run(id)
	okRun(t, f.get(id), RunFinished)
	eq(t, f.placed(id), []string{"A@/prompt:finished", "B@0.0/prompt:finished", "C@0.1/prompt:cancelled", "J@/join:finished", "D@/prompt:finished"})
	rows, err := f.q.ListWorkflowRunStepsForEngine(f.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Output struct {
			Branches []joinBranch
			Winner   string
		}
	}
	if err := json.Unmarshal(rows[3].Output, &out); err != nil || out.Output.Winner != "0.0" || len(out.Output.Branches) != 2 || out.Output.Branches[1].Status != RunCancelled {
		t.Fatalf("join output %s (%v)", rows[3].Output, err)
	}
	if !rows[2].FinishedAt.Valid {
		t.Fatalf("the cancelled row has no finished_at: %+v", rows[2])
	}
	f.fake.mu.Lock()
	defer f.fake.mu.Unlock()
	stopped := false
	for _, s := range f.fake.stopped {
		stopped = stopped || s == rows[2].SessionID
	}
	if !stopped {
		t.Fatalf("C's session was not stopped: %v", f.fake.stopped)
	}
}

// ListChildWorkflowRunsOfStep is what a first join cancels a loser's children
// by (IMM-3193): the child runs of that one execution, in item order, and
// none of another execution's.
func TestListChildWorkflowRunsOfStepOverPostgres(t *testing.T) {
	t.Parallel()
	f := newEngineFix(t, always("Ok"))
	top, child := parentAndChild()
	id := f.insertRun(top, nil, RunRunning)
	exec := func(seq int32) pgtype.UUID {
		execID, _ := newUUID()
		if _, err := f.q.InsertWorkflowRunStep(f.ctx, sqlc.InsertWorkflowRunStepParams{ID: execID, RunID: id, Seq: seq, StepID: stepUUID(top.Steps[1].ID), StepName: "S", StepKind: kindForEach}); err != nil {
			t.Fatal(err)
		}
		return execID
	}
	a, b, none := exec(0), exec(1), exec(2)
	spec := subSpec{calleeID: child.WorkflowID, callee: child, inputs: map[string]string{"q": "x"}}
	var want []pgtype.UUID
	for _, at := range []int32{1, 0} {
		c, err := f.eng.childRunAt(f.ctx, f.get(id), &sqlc.WorkflowRunStep{ID: a}, spec, at)
		if err != nil {
			t.Fatal(err)
		}
		want = append([]pgtype.UUID{c.ID}, want...)
	}
	if _, err := f.eng.childRunAt(f.ctx, f.get(id), &sqlc.WorkflowRunStep{ID: b}, spec, 0); err != nil {
		t.Fatal(err)
	}
	got, err := f.q.ListChildWorkflowRunsOfStep(f.ctx, a)
	if err != nil || len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("children of a = %v (%v), want %v", got, err, want)
	}
	if got, err := f.q.ListChildWorkflowRunsOfStep(f.ctx, none); err != nil || len(got) != 0 {
		t.Fatalf("children of an execution with none = %v (%v)", got, err)
	}
	// SetWorkflowJoinOutput rewrites a join's output only.
	if n, err := f.q.SetWorkflowJoinOutput(f.ctx, sqlc.SetWorkflowJoinOutputParams{ID: a, RunID: id, Output: []byte(`{}`)}); err != nil || n != 0 {
		t.Fatalf("set the output of a for_each row: %d rows (%v)", n, err)
	}
	joinID, _ := newUUID()
	if _, err := f.q.InsertSettledWorkflowRunStep(f.ctx, sqlc.InsertSettledWorkflowRunStepParams{ID: joinID, RunID: id, Seq: 3, StepID: stepUUID(top.Steps[1].ID), StepName: "J",
		Status: RunFinished, Answer: anyAnswer, Output: []byte(`{"answer":"Any","output":{"branches":[]}}`), StepKind: kindJoin}); err != nil {
		t.Fatal(err)
	}
	// Nor another run's row (IMM-3193): the run id is part of the match.
	other, _ := newUUID()
	if n, err := f.q.SetWorkflowJoinOutput(f.ctx, sqlc.SetWorkflowJoinOutputParams{ID: joinID, RunID: other, Output: []byte(`{}`)}); err != nil || n != 0 {
		t.Fatalf("set a join's output under another run: %d rows (%v)", n, err)
	}
	if n, err := f.q.SetWorkflowJoinOutput(f.ctx, sqlc.SetWorkflowJoinOutputParams{ID: joinID, RunID: id, Output: []byte(`{"answer":"Any","output":{"winner":"0.0"}}`)}); err != nil || n != 1 {
		t.Fatalf("set a join's output: %d rows (%v)", n, err)
	}
	rows, err := f.q.ListWorkflowRunStepsForEngine(f.ctx, id)
	if err != nil || len(rows) != 4 || !strings.Contains(string(rows[3].Output), "winner") {
		t.Fatalf("rows after the rewrite: %d (%v)", len(rows), err)
	}
}
