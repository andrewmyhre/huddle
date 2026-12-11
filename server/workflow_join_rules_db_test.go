package server

import (
	"encoding/json"
	"strings"
	"testing"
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
