package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Parallel branches over Postgres (IMM-3165, ADR 0005): the join, the failure
// rule, cancel and the rebuild after a restart, against the real tables and
// CHECKs. workflow_branches_test.go runs the same scenarios in memory, plus the
// shapes that need no database (nesting, visibility, loop cap, notices).

// placed is the executions as "name@branch/kind:status".
func (f *engineFix) placed(id pgtype.UUID) []string {
	f.t.Helper()
	rows, err := f.q.ListWorkflowRunStepsForEngine(f.ctx, id)
	if err != nil {
		f.t.Fatal(err)
	}
	var out []string
	for _, r := range rows {
		out = append(out, r.StepName+"@"+r.Branch+"/"+r.StepKind+":"+r.Status)
	}
	return out
}

func joinSpec() flowSpec {
	return flowSpec{
		names: []string{"A", "B", "C", "J", "D"},
		kinds: map[string]string{"J": kindJoin},
		links: []string{"A:*>B", "A:*>C", "B:*>J", "C:*>J", "J:*>D"},
	}
}

func TestParallelBranchesJoinOverPostgres(t *testing.T) {
	t.Parallel()
	f := newEngineFix(t, always("Ok"))
	id := f.insertRun(f.snapshot(joinSpec()), nil, RunPending)
	f.run(id)
	okRun(t, f.get(id), RunFinished)
	eq(t, f.placed(id), []string{
		"A@/prompt:finished", "B@0.0/prompt:finished", "C@0.1/prompt:finished", "J@/join:finished", "D@/prompt:finished",
	})
	rows, err := f.q.ListWorkflowRunStepsForEngine(f.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	join := rows[3]
	if join.SessionID.Valid || join.Answer != anyAnswer || !join.FinishedAt.Valid {
		t.Fatalf("the join row = %+v", join)
	}
	var out struct {
		Output struct{ Branches []joinBranch }
	}
	if err := json.Unmarshal(join.Output, &out); err != nil || len(out.Output.Branches) != 2 || out.Output.Branches[0].Branch != "0.0" || out.Output.Branches[1].Branch != "0.1" {
		t.Fatalf("join output %s: %v", join.Output, err)
	}
	// D sees both branches' results and not the join's.
	f.fake.mu.Lock()
	defer f.fake.mu.Unlock()
	d := f.fake.launches[len(f.fake.launches)-1]
	if !strings.HasSuffix(d.Title, "D") || !strings.Contains(d.Prompt, "### B (") || !strings.Contains(d.Prompt, "### C (") || strings.Contains(d.Prompt, "### J") {
		t.Fatalf("D's prompt:\n%s", d.Prompt)
	}
}

// D3: the failed branch's sibling finishes, then the join fails the run with
// every branch's result recorded.
func TestParallelFailureRuleOverPostgres(t *testing.T) {
	t.Parallel()
	f := newEngineFix(t, func(l StepLaunch) StepResult {
		if strings.HasSuffix(l.Title, "C") {
			return StepResult{Error: "boom"}
		}
		return answerWith("Ok")
	})
	id := f.insertRun(f.snapshot(joinSpec()), nil, RunPending)
	f.run(id)
	r := f.get(id)
	okRun(t, r, RunFailed)
	if !strings.Contains(r.Error, "branch 0.1") || !strings.Contains(r.Error, "boom") {
		t.Fatalf("error %q", r.Error)
	}
	eq(t, f.placed(id), []string{"A@/prompt:finished", "B@0.0/prompt:finished", "C@0.1/prompt:failed", "J@/join:failed"})
	rows, _ := f.q.ListWorkflowRunStepsForEngine(f.ctx, id)
	var out struct {
		Output struct{ Branches []joinBranch }
	}
	if err := json.Unmarshal(rows[3].Output, &out); err != nil || len(out.Output.Branches) != 2 || out.Output.Branches[1].Status != "failed" || !strings.Contains(rows[3].Error, "boom") {
		t.Fatalf("join %+v (%v)", rows[3], err)
	}
}

// Cancel stops the session of every branch in flight and closes their rows.
func TestParallelCancelOverPostgres(t *testing.T) {
	t.Parallel()
	f := newEngineFix(t, always("Ok"))
	f.fake.block["B"], f.fake.block["C"] = true, true
	id := f.insertRun(f.snapshot(joinSpec()), nil, RunPending)
	if err := f.eng.Start(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	launched := map[string]pgtype.UUID{}
	for len(launched) < 3 {
		l := <-f.fake.begun
		launched[l.Title[strings.LastIndex(l.Title, " ")+1:]] = l.SessionID
	}
	if err := f.eng.Cancel(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	f.wait(id)
	f.eng.Wait()
	okRun(t, f.get(id), RunCancelled)
	eq(t, f.placed(id), []string{"A@/prompt:finished", "B@0.0/prompt:cancelled", "C@0.1/prompt:cancelled"})
	f.fake.mu.Lock()
	defer f.fake.mu.Unlock()
	got := map[pgtype.UUID]bool{}
	for _, s := range f.fake.stopped {
		got[s] = true
	}
	if !got[launched["B"]] || !got[launched["C"]] || got[launched["A"]] || len(f.fake.launches) != 3 {
		t.Fatalf("stopped %v, launches %d", f.fake.stopped, len(f.fake.launches))
	}
}

// A restart with one branch waiting at the join and the other in flight: Begin
// rebuilds the branches from the rows, awaits the session that exists and runs
// the join once.
func TestParallelRestartRecoveryOverPostgres(t *testing.T) {
	t.Parallel()
	f := newEngineFix(t, always("Ok"))
	snap := f.snapshot(joinSpec())
	id := f.insertRun(snap, nil, RunRunning)
	insert := func(seq int32, step, branch string, finish bool) pgtype.UUID {
		eid, _ := newUUID()
		sid, _ := newUUID()
		var stepID pgtype.UUID
		for _, s := range snap.Steps {
			if s.Name == step {
				_ = stepID.Scan(s.ID)
			}
		}
		if _, err := f.q.InsertWorkflowRunStep(f.ctx, sqlc.InsertWorkflowRunStepParams{ID: eid, RunID: id, Seq: seq, StepID: stepID, StepName: step, SessionID: sid, Branch: branch, StepKind: kindPrompt}); err != nil {
			t.Fatal(err)
		}
		if finish {
			if _, err := f.q.FinishWorkflowRunStep(f.ctx, sqlc.FinishWorkflowRunStepParams{ID: eid, Status: RunFinished, Answer: anyAnswer, Output: []byte(`{"answer":"Any"}`)}); err != nil {
				t.Fatal(err)
			}
		}
		return sid
	}
	insert(0, "A", "", true)
	insert(1, "B", "0.0", true)
	insert(2, "C", "0.1", false)
	f.eng.base = nil
	if err := f.eng.Begin(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.wait(id)
	okRun(t, f.get(id), RunFinished)
	eq(t, f.placed(id), []string{
		"A@/prompt:finished", "B@0.0/prompt:finished", "C@0.1/prompt:finished", "J@/join:finished", "D@/prompt:finished",
	})
	f.fake.mu.Lock()
	defer f.fake.mu.Unlock()
	// A and B were never started again; C went through its idempotent start
	// (the fake does not know the session, so it records one launch) and D ran.
	n := map[string]int{}
	for _, l := range f.fake.launches {
		n[l.Title[strings.LastIndex(l.Title, " ")+1:]]++
	}
	if n["A"] != 0 || n["B"] != 0 || n["C"] != 1 || n["D"] != 1 || n["J"] != 0 {
		t.Fatalf("launches by step: %v", n)
	}
}
