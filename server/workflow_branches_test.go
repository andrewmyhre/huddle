package server

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Parallel branches and joins (IMM-3165, ADR 0005) over the in-memory store, so
// the walk, the join rule, the failure rule, cancel and the rebuild from rows
// run without Postgres. The same scenarios run over Postgres in
// workflow_branches_db_test.go.

// rowsOf is the run's executions as "name@branch:status:answer" in seq order.
func (f *noticeFix) rowsOf(run pgtype.UUID) []string {
	f.t.Helper()
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	var out []string
	for _, r := range f.store.steps[run] {
		out = append(out, fmt.Sprintf("%s@%s:%s:%s", r.StepName, r.Branch, r.Status, r.Answer))
	}
	return out
}

// rowsOf2 is the rows of the only run in the store.
func (f *noticeFix) rowsOf2() []string {
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	var out []string
	for _, rows := range f.store.steps {
		for _, r := range rows {
			out = append(out, fmt.Sprintf("%s@%s:%s:%s", r.StepName, r.Branch, r.Status, r.Answer))
		}
	}
	return out
}

func (f *noticeFix) status(run pgtype.UUID) sqlc.WorkflowRun {
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	return *f.store.runs[run]
}

// rendezvous makes n callers wait for each other, so a test can prove that
// branches really ran at the same time.
type rendezvous struct {
	mu   sync.Mutex
	n    int
	have int
	open chan struct{}
}

func newRendezvous(n int) *rendezvous { return &rendezvous{n: n, open: make(chan struct{})} }

func (r *rendezvous) meet(t *testing.T) {
	r.mu.Lock()
	r.have++
	if r.have == r.n {
		close(r.open)
	}
	r.mu.Unlock()
	select {
	case <-r.open:
	case <-time.After(10 * time.Second):
		t.Error("the branches did not run at the same time")
	}
}

// diamond is A splitting into B and C, which meet at J, then D.
func diamond() flowSpec {
	return flowSpec{
		names: []string{"A", "B", "C", "J", "D"},
		kinds: map[string]string{"J": kindJoin},
		links: []string{"A:*>B", "A:*>C", "B:*>J", "C:*>J", "J:*>D", "D:*>END"},
	}
}

func TestParallelBranchesRunTogetherAndJoin(t *testing.T) {
	t.Parallel()
	var both = newRendezvous(2)
	f := newNoticeFix(t, func(step string, _ int) StepResult {
		if step == "B" || step == "C" {
			both.meet(t)
		}
		return answerWith("Ok" + step)
	})
	id, _ := f.insertRun(diamond(), nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{
		"A@:finished:Any", "B@0.0:finished:Any", "C@0.1:finished:Any", "J@:finished:Any", "D@:finished:Any",
	})
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	rows := f.store.steps[id]
	if rows[3].StepKind != kindJoin || rows[3].SessionID.Valid || rows[0].StepKind != kindPrompt {
		t.Fatalf("kinds %q/%q, join session %v", rows[0].StepKind, rows[3].StepKind, rows[3].SessionID.Valid)
	}
	var out struct {
		Answer string
		Output struct {
			Branches  []joinBranch
			Truncated bool
		}
	}
	if err := json.Unmarshal(rows[3].Output, &out); err != nil {
		t.Fatal(err)
	}
	bs := out.Output.Branches
	if out.Answer != "Any" || len(bs) != 2 || bs[0].Branch != "0.0" || bs[0].Step != "B" || bs[0].Status != "finished" || bs[1].Branch != "0.1" || bs[1].Answer != "Any" || len(bs[1].Output) == 0 {
		t.Fatalf("join output = %s", rows[3].Output)
	}
	// D follows the join and sees both branches' outputs, never the join's own.
	d := f.sess.launches[len(f.sess.launches)-1]
	if d.Title != "flow: D" || !strings.Contains(d.Prompt, "### B (") || !strings.Contains(d.Prompt, "### C (") || strings.Contains(d.Prompt, "### J") {
		t.Fatalf("D's prompt:\n%s", d.Prompt)
	}
}

func TestBranchThatEndsEarlyDoesNotWaitAtTheJoin(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	id, _ := f.insertRun(flowSpec{
		names: []string{"A", "B", "C", "J", "D"},
		kinds: map[string]string{"J": kindJoin},
		// C has no link: its branch ends, and the join releases with B alone.
		links: []string{"A:*>B", "A:*>C", "B:*>J", "J:*>D"},
	}, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "B@0.0:finished:Any", "C@0.1:finished:Any", "J@:finished:Any", "D@:finished:Any"})
}

func TestSplitWithNoJoinEndsWhenEveryBranchEnds(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	id, _ := f.insertRun(flowSpec{names: []string{"A", "B", "C"}, links: []string{"A:*>B", "A:*>C"}}, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "B@0.0:finished:Any", "C@0.1:finished:Any"})
}

// D3: a failed branch lets its siblings finish, then the join fails the run with
// every branch's result recorded.
func TestFailedBranchLetsSiblingsFinishThenTheJoinFails(t *testing.T) {
	t.Parallel()
	var f *noticeFix
	f = newNoticeFix(t, func(step string, _ int) StepResult {
		switch step {
		case "C":
			return StepResult{Error: "boom"}
		case "B":
			// B finishes only after C's failure is stored.
			deadline := time.Now().Add(10 * time.Second)
			for time.Now().Before(deadline) {
				if strings.Contains(strings.Join(f.rowsOf2(), ","), "C@0.1:failed") {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
		return answerWith("Ok")
	})
	id, _ := f.insertRun(diamond(), nil, RunPending)
	f.run(id)
	r := f.status(id)
	if r.Status != RunFailed || !strings.Contains(r.Error, "branch 0.1") || !strings.Contains(r.Error, "boom") || !strings.Contains(r.Error, `"C"`) {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	// B finished after C failed; the join is recorded failed; D never ran.
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "B@0.0:finished:Any", "C@0.1:failed:", "J@:failed:"})
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	join := f.store.steps[id][3]
	var out struct {
		Output struct{ Branches []joinBranch }
	}
	if err := json.Unmarshal(join.Output, &out); err != nil || len(out.Output.Branches) != 2 || out.Output.Branches[0].Status != "finished" || out.Output.Branches[1].Status != "failed" {
		t.Fatalf("join output %s (%v)", join.Output, err)
	}
	if !strings.Contains(join.Error, "boom") {
		t.Fatalf("join error %q", join.Error)
	}
}

func TestFailedBranchWithNoJoinFailsTheSplit(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, func(step string, _ int) StepResult {
		if step == "C" {
			return StepResult{Error: "boom"}
		}
		return answerWith("Ok")
	})
	id, _ := f.insertRun(flowSpec{names: []string{"A", "B", "C"}, links: []string{"A:*>B", "A:*>C"}}, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFailed || !strings.Contains(r.Error, "branch 0.1") {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "B@0.0:finished:Any", "C@0.1:failed:"})
}

func TestBranchesMeetingAtDifferentJoinsFailTheRun(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	id, _ := f.insertRun(flowSpec{
		names: []string{"A", "B", "C", "J1", "J2"},
		kinds: map[string]string{"J1": kindJoin, "J2": kindJoin},
		links: []string{"A:*>B", "A:*>C", "B:*>J1", "C:*>J2"},
	}, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFailed || !strings.Contains(r.Error, "different joins") {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
}

func TestNestedSplitsJoinInnermostFirst(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	id, _ := f.insertRun(flowSpec{
		names: []string{"A", "B", "C", "E", "F", "J1", "J2", "G"},
		kinds: map[string]string{"J1": kindJoin, "J2": kindJoin},
		links: []string{"A:*>B", "A:*>C", "B:*>E", "B:*>F", "E:*>J1", "F:*>J1", "J1:*>J2", "C:*>J2", "J2:*>G"},
	}, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{
		"A@:finished:Any", "B@0.0:finished:Any", "C@0.1:finished:Any",
		"E@0.0/1.0:finished:Any", "F@0.0/1.1:finished:Any",
		"J1@0.0:finished:Any", "J2@:finished:Any", "G@:finished:Any",
	})
}

// An execution sees its branch, its ancestors and what joined into them, never
// a sibling still running (5.6): each of four branches runs Z once.
func TestBranchesDoNotSeeEachOthersExecutions(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, func(step string, _ int) StepResult { return answerWith("Ok" + step) })
	id, _ := f.insertRun(flowSpec{
		names: []string{"A", "B1", "B2", "B3", "B4", "Z"},
		links: []string{"A:*>B1", "A:*>B2", "A:*>B3", "A:*>B4", "B1:*>Z", "B2:*>Z", "B3:*>Z", "B4:*>Z"},
	}, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	f.sess.mu.Lock()
	defer f.sess.mu.Unlock()
	zs := 0
	for _, l := range f.sess.launches {
		if l.Title != "flow: Z" {
			continue
		}
		zs++
		// A is an ancestor, so every Z sees it; exactly one B, its own.
		if !strings.Contains(l.Prompt, "### A (") || strings.Count(l.Prompt, "### B") != 1 {
			t.Fatalf("a Z saw its siblings:\n%s", l.Prompt)
		}
	}
	if zs != 4 {
		t.Fatalf("Z ran %d times, want once in each of 4 branches", zs)
	}
}

func TestLoopCapCountsOnlyWhatABranchCanSee(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, func(step string, _ int) StepResult {
		if step == "B" {
			return answerWith("Again")
		}
		return answerWith("Ok")
	})
	id, _ := f.insertRun(flowSpec{
		names:   []string{"A", "B", "C"},
		answers: map[string][]string{"B": {"Again"}},
		links:   []string{"A:*>B", "A:*>C", "B:Again>B"},
	}, nil, RunPending)
	f.run(id)
	r := f.status(id)
	if r.Status != RunFailed || !strings.Contains(r.Error, "fourth") || !strings.Contains(r.Error, "branch 0.0") {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	// B ran three times in its branch, C once in its own: C's run did not count.
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "B@0.0:finished:Again", "C@0.1:finished:Any", "B@0.0:finished:Again", "B@0.0:finished:Again"})
}

func TestJoinAsFirstStepPassesThrough(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	id, _ := f.insertRun(flowSpec{names: []string{"J", "A"}, kinds: map[string]string{"J": kindJoin}, links: []string{"J:*>A"}}, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"J@:finished:Any", "A@:finished:Any"})
}

func TestBranchNoticesNameTheBranch(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	id, _ := f.insertRun(flowSpec{
		names: []string{"A", "B", "C", "J"}, kinds: map[string]string{"J": kindJoin},
		links: []string{"A:*>B", "A:*>C", "B:*>J", "C:*>J"},
	}, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	a, b, c := f.session(id, 0), f.session(id, 1), f.session(id, 2)
	f.want(a, "run_started", "step_started", "step_answered")
	f.want(b, "step_started", "step_answered")
	// The run ends at the join, which has no session: the end notice goes to the
	// last execution that has one.
	f.want(c, "step_started", "step_answered", "run_finished")
	f.sess.mu.Lock()
	defer f.sess.mu.Unlock()
	if w := f.sess.streams[a][2].Workflow; w.NextStep != "B, C" || w.Branch != "" {
		t.Fatalf("A's answer = %+v", w)
	}
	if n := f.sess.streams[b][0]; n.Workflow.Branch != "0.0" || !strings.Contains(n.Text, "(branch 0.0)") {
		t.Fatalf("B's start = %+v", n)
	}
	if n := f.sess.streams[b][1]; n.Workflow.Branch != "0.0" || n.Workflow.NextStep != "J" || !strings.Contains(n.Text, "(branch 0.0)") {
		t.Fatalf("B's answer = %+v", n)
	}
	if w := f.sess.streams[c][2].Workflow; w.Outcome != "finished" || w.StepsRun != 4 {
		t.Fatalf("end = %+v", w)
	}
}

func awaitCalls(t *testing.T, f *noticeFix, steps ...string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		f.sess.mu.Lock()
		ok := true
		for _, s := range steps {
			ok = ok && f.sess.calls[s] > 0
		}
		f.sess.mu.Unlock()
		if ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("steps %v never all began", steps)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Cancel stops every open execution's session, not only the last one.
func TestCancelStopsEveryOpenBranch(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	f.sess.blocked = map[string]bool{"B": true, "C": true}
	id, _ := f.insertRun(diamond(), nil, RunPending)
	if err := f.eng.Start(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	awaitCalls(t, f, "B", "C")
	if _, err := f.store.CancelWorkflowRunByEngine(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if err := f.eng.Cancel(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	f.eng.Wait()
	b, c := f.session(id, 1), f.session(id, 2)
	f.sess.mu.Lock()
	stopped := map[pgtype.UUID]bool{}
	for _, s := range f.sess.stopped {
		stopped[s] = true
	}
	f.sess.mu.Unlock()
	if !stopped[b] || !stopped[c] || stopped[f.session(id, 0)] {
		t.Fatalf("stopped %v, want the sessions of B and C only", f.sess.stopped)
	}
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "B@0.0:cancelled:", "C@0.1:cancelled:"})
	if r := f.status(id); r.Status != RunCancelled {
		t.Fatalf("run is %s", r.Status)
	}
}

// resumeFix is a run stopped partway: its rows are in the store and its
// started sessions are known to the session layer, as after a restart.
type resumeRow struct {
	step, branch, status, answer string
	kind                         string
}

func (f *noticeFix) seed(run pgtype.UUID, snap WorkflowRunSnapshot, rows []resumeRow) map[string]pgtype.UUID {
	f.t.Helper()
	sessions := map[string]pgtype.UUID{}
	for i, r := range rows {
		var step *RunSnapshotStep
		for j := range snap.Steps {
			if snap.Steps[j].Name == r.step {
				step = &snap.Steps[j]
			}
		}
		eid, _ := newUUID()
		sid, _ := newUUID()
		kind := r.kind
		var row sqlc.WorkflowRunStep
		var err error
		if kind == kindJoin {
			row, err = f.store.InsertSettledWorkflowRunStep(f.ctx, sqlc.InsertSettledWorkflowRunStepParams{ID: eid, RunID: run, Seq: int32(i), StepID: stepUUID(step.ID), StepName: r.step,
				Status: r.status, Answer: r.answer, Output: []byte(`{"answer":"Any","output":{"branches":[]}}`), Branch: r.branch, StepKind: kindJoin})
		} else {
			row, err = f.store.InsertWorkflowRunStep(f.ctx, sqlc.InsertWorkflowRunStepParams{ID: eid, RunID: run, Seq: int32(i), StepID: stepUUID(step.ID), StepName: r.step, SessionID: sid, Branch: r.branch})
			if err == nil {
				f.sess.started[sid] = true
				f.sess.title[sid] = r.step
				sessions[r.step] = sid
				if r.status != RunRunning {
					_, err = f.store.FinishWorkflowRunStep(f.ctx, sqlc.FinishWorkflowRunStepParams{ID: row.ID, Status: r.status, Answer: r.answer, Output: []byte(`{"answer":"` + r.answer + `"}`)})
				}
			}
		}
		if err != nil {
			f.t.Fatal(err)
		}
	}
	return sessions
}

// A restart with a branch in flight and its sibling waiting at the join: the
// in-flight session is awaited, not started again, and the join runs once.
func TestRestartRebuildsBranchesFromRows(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	id, snap := f.insertRun(diamond(), nil, RunRunning)
	sessions := f.seed(id, snap, []resumeRow{
		{step: "A", status: RunFinished, answer: "Any"},
		{step: "B", branch: "0.0", status: RunFinished, answer: "Any"},
		{step: "C", branch: "0.1", status: RunRunning},
	})
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	f.sess.mu.Lock()
	for _, l := range f.sess.launches {
		if l.SessionID == sessions["C"] || l.SessionID == sessions["B"] || l.SessionID == sessions["A"] {
			t.Errorf("a session that existed was started again: %s", l.Title)
		}
	}
	f.sess.mu.Unlock()
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "B@0.0:finished:Any", "C@0.1:finished:Any", "J@:finished:Any", "D@:finished:Any"})
}

// A crash between a split and its branches' first rows: the branches begin.
func TestRestartAfterSplitBeginsEveryBranch(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	id, snap := f.insertRun(diamond(), nil, RunRunning)
	f.seed(id, snap, []resumeRow{{step: "A", status: RunFinished, answer: "Any"}})
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "B@0.0:finished:Any", "C@0.1:finished:Any", "J@:finished:Any", "D@:finished:Any"})
}

// A crash with one branch begun and the other not.
func TestRestartWithOneBranchBegun(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	id, snap := f.insertRun(diamond(), nil, RunRunning)
	f.seed(id, snap, []resumeRow{
		{step: "A", status: RunFinished, answer: "Any"},
		{step: "B", branch: "0.0", status: RunFinished, answer: "Any"},
	})
	f.run(id)
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "B@0.0:finished:Any", "C@0.1:finished:Any", "J@:finished:Any", "D@:finished:Any"})
}

// A crash after the join ran and before the step after it began.
func TestRestartAfterTheJoinContinuesFromIt(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	id, snap := f.insertRun(diamond(), nil, RunRunning)
	f.seed(id, snap, []resumeRow{
		{step: "A", status: RunFinished, answer: "Any"},
		{step: "B", branch: "0.0", status: RunFinished, answer: "Any"},
		{step: "C", branch: "0.1", status: RunFinished, answer: "Any"},
		{step: "J", status: RunFinished, answer: "Any", kind: kindJoin},
	})
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "B@0.0:finished:Any", "C@0.1:finished:Any", "J@:finished:Any", "D@:finished:Any"})
}

// A crash after every branch settled and before the join row: the join runs.
func TestRestartBeforeTheJoinRunsIt(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	id, snap := f.insertRun(diamond(), nil, RunRunning)
	f.seed(id, snap, []resumeRow{
		{step: "A", status: RunFinished, answer: "Any"},
		{step: "B", branch: "0.0", status: RunFinished, answer: "Any"},
		{step: "C", branch: "0.1", status: RunFinished, answer: "Any"},
	})
	f.run(id)
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "B@0.0:finished:Any", "C@0.1:finished:Any", "J@:finished:Any", "D@:finished:Any"})
}

// A failed branch before a restart still fails the join after it.
func TestRestartKeepsAFailedBranchFailed(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	id, snap := f.insertRun(diamond(), nil, RunRunning)
	f.seed(id, snap, []resumeRow{
		{step: "A", status: RunFinished, answer: "Any"},
		{step: "B", branch: "0.0", status: RunFinished, answer: "Any"},
		{step: "C", branch: "0.1", status: RunFailed},
	})
	f.run(id)
	if r := f.status(id); r.Status != RunFailed || !strings.Contains(r.Error, "branch 0.1") {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "B@0.0:finished:Any", "C@0.1:failed:", "J@:failed:"})
}

// An insert that loses on (run, seq) to another engine does not end the run:
// the engine rebuilds from the rows and awaits the step the other one began.
func TestLostSeqRebuildsFromTheRows(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	id, snap := f.insertRun(flowSpec{names: []string{"A", "B"}, links: []string{"A:*>B"}}, nil, RunPending)
	other, _ := newUUID()
	f.store.beforeInsert = func(a sqlc.InsertWorkflowRunStepParams) {
		// Another engine began A's step first, with its own session.
		f.store.beforeInsert = nil
		f.store.steps[a.RunID] = append(f.store.steps[a.RunID], sqlc.WorkflowRunStep{ID: other, RunID: a.RunID, Seq: a.Seq, StepID: a.StepID, StepName: a.StepName,
			SessionID: other, Status: RunRunning, StepKind: kindPrompt})
		f.sess.mu.Lock()
		f.sess.started[other] = true
		f.sess.title[other] = "A"
		f.sess.mu.Unlock()
	}
	_ = snap
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "B@:finished:Any"})
	f.sess.mu.Lock()
	defer f.sess.mu.Unlock()
	for _, l := range f.sess.launches {
		if l.Title == "flow: A" {
			t.Errorf("A was started by the engine that lost the seq")
		}
	}
}

var _ = pgx.ErrNoRows

// wide is A splitting into n branches B1..Bn, which end.
func wide(n int) flowSpec {
	names := []string{"A"}
	var links []string
	for i := 1; i <= n; i++ {
		b := fmt.Sprintf("B%d", i)
		names = append(names, b)
		links = append(links, "A:*>"+b)
	}
	return flowSpec{names: names, links: links}
}

func peakSessions(t *testing.T, limit, branches int) (*noticeFix, pgtype.UUID, int32) {
	t.Helper()
	var cur, peak, started atomic.Int32
	var reached atomic.Bool
	want := int32(limit)
	if want == 0 {
		want = maxRunSessions
	}
	want = min(want, int32(branches))
	f := newNoticeFix(t, func(step string, _ int) StepResult {
		if step != "A" {
			n := cur.Add(1)
			started.Add(1)
			for {
				p := peak.Load()
				if n <= p || peak.CompareAndSwap(p, n) {
					break
				}
			}
			if n >= want {
				reached.Store(true)
			}
			// Hold every branch until the most the cap allows are in flight
			// (or none is left to start), so the overlap does not depend on timing.
			for deadline := time.Now().Add(2 * time.Second); !reached.Load() && started.Load() < int32(branches) && time.Now().Before(deadline); {
				time.Sleep(time.Millisecond)
			}
			cur.Add(-1)
		}
		return answerWith("Ok")
	})
	f.eng.maxSessions = limit
	id, _ := f.insertRun(wide(branches), nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	return f, id, peak.Load()
}

// A split that would pass the session cap queues the extra branches and starts
// them as slots free: every branch still runs.
func TestSplitQueuesBranchesBeyondTheSessionCap(t *testing.T) {
	t.Parallel()
	f, id, peak := peakSessions(t, 3, 10)
	if peak != 3 {
		t.Fatalf("peak concurrent sessions = %d, want 3 (the cap)", peak)
	}
	if got := len(f.rowsOf(id)); got != 11 {
		t.Fatalf("%d executions, want 11", got)
	}
	// Every branch ran once in its own branch path. Branches that start together
	// may be stored in either order, so only the pairing is checked.
	have := map[string]bool{}
	for _, r := range f.rowsOf(id)[1:] {
		have[r] = true
	}
	for i := 1; i <= 10; i++ {
		if want := fmt.Sprintf("B%d@0.%d:finished:Any", i, i-1); !have[want] {
			t.Fatalf("no row %s in %v", want, f.rowsOf(id))
		}
	}
}

func TestDefaultSessionCapIsEight(t *testing.T) {
	t.Parallel()
	if _, _, peak := peakSessions(t, 0, 10); peak > maxRunSessions {
		t.Fatalf("peak %d over the cap %d", peak, maxRunSessions)
	}
}

func TestSplitOverTheBranchCapFailsItsBranch(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	f.eng.maxBranches = 4
	id, _ := f.insertRun(wide(4), nil, RunPending)
	f.run(id)
	r := f.status(id)
	if r.Status != RunFailed || !strings.Contains(r.Error, "at most 4") || !strings.Contains(r.Error, `"A"`) {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"A@:finished:Any"})
	// Within the cap it runs (the root and 3 children are 4 branches).
	f2 := newNoticeFix(t, answers(nil))
	f2.eng.maxBranches = 4
	id2, _ := f2.insertRun(wide(3), nil, RunPending)
	f2.run(id2)
	if r := f2.status(id2); r.Status != RunFinished {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
}

// Losing the seq again and again with no row appearing means another engine is
// walking the run: this one leaves the run and its sessions alone.
func TestLostSeqCapLeavesTheRunToTheOtherEngine(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	f.eng.retryDelay = time.Millisecond
	id, _ := f.insertRun(flowSpec{names: []string{"A", "B"}, links: []string{"A:*>B"}}, nil, RunRunning)
	// A is in flight (the other engine's session); every insert after it loses.
	f.seed(id, f.snapshotOf(id), []resumeRow{{step: "A", status: RunRunning}})
	f.store.rejectInserts = true
	f.run(id)
	if r := f.status(id); r.Status != RunRunning || r.Error != "" {
		t.Fatalf("run is %s: %q, want it left running", r.Status, r.Error)
	}
	if rows := f.rowsOf(id); len(rows) != 1 || strings.HasSuffix(rows[0], ":cancelled:") {
		t.Fatalf("rows %v, want the one row, not cancelled", rows)
	}
	f.sess.mu.Lock()
	defer f.sess.mu.Unlock()
	if len(f.sess.stopped) != 0 || len(f.sess.launches) != 0 {
		t.Fatalf("stopped %d sessions, launched %d", len(f.sess.stopped), len(f.sess.launches))
	}
}

// The cap counts losses in a row: a run that loses a seq at every step of a
// long chain, each time to a row that has appeared, still finishes.
func TestLostSeqCapResetsWhenRowsAppear(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	f.eng.retryDelay = time.Millisecond
	names := []string{"A", "B", "C", "D", "E", "F", "G", "H"}
	var links []string
	for i := 0; i+1 < len(names); i++ {
		links = append(links, names[i]+":*>"+names[i+1])
	}
	id, _ := f.insertRun(flowSpec{names: names, links: links}, nil, RunPending)
	// At every insert the other engine got there first and finished the step.
	f.store.beforeInsert = func(a sqlc.InsertWorkflowRunStepParams) {
		sid, _ := newUUID()
		f.store.steps[a.RunID] = append(f.store.steps[a.RunID], sqlc.WorkflowRunStep{ID: a.ID, RunID: a.RunID, Seq: a.Seq, StepID: a.StepID, StepName: a.StepName,
			SessionID: sid, Status: RunFinished, Answer: anyAnswer, Branch: a.Branch, StepKind: kindPrompt})
	}
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	if got := len(f.rowsOf(id)); got != len(names) {
		t.Fatalf("%d executions, want %d", got, len(names))
	}
}

// The notice names a link target that is not in the snapshot, and the branch
// fails there, so the notice and the outcome agree.
func TestMissingTargetIsInTheNoticeAndFailsTheBranch(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	spec := flowSpec{names: []string{"A", "B"}, links: []string{"A:*>B"}}
	id, snap := f.insertRun(spec, nil, RunPending)
	// Drop B from the stored snapshot but keep the link.
	snap.Steps = snap.Steps[:1]
	raw, _ := json.Marshal(snap)
	f.store.runs[id].Snapshot = raw
	f.run(id)
	r := f.status(id)
	if r.Status != RunFailed || !strings.Contains(r.Error, "not in the run's snapshot") {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	f.sess.mu.Lock()
	defer f.sess.mu.Unlock()
	var next string
	for _, st := range f.sess.streams {
		for _, n := range st {
			if n.Code == NoticeWorkflowStepAnswered {
				next = n.Workflow.NextStep
			}
		}
	}
	if !strings.Contains(next, "not in the run's snapshot") {
		t.Fatalf("next step in the notice = %q", next)
	}
}

// A branch that ended before the join is not in its output (4.3).
func TestJoinOutputListsOnlyBranchesThatWaitedOrFailed(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	id, _ := f.insertRun(flowSpec{
		names: []string{"A", "B", "C", "J"}, kinds: map[string]string{"J": kindJoin},
		links: []string{"A:*>B", "A:*>C", "B:*>J"},
	}, nil, RunPending)
	f.run(id)
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	var out struct {
		Output struct{ Branches []joinBranch }
	}
	if err := json.Unmarshal(f.store.steps[id][3].Output, &out); err != nil || len(out.Output.Branches) != 1 || out.Output.Branches[0].Branch != "0.0" {
		t.Fatalf("join output %s (%v)", f.store.steps[id][3].Output, err)
	}
}

func (f *noticeFix) snapshotOf(run pgtype.UUID) WorkflowRunSnapshot {
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	var s WorkflowRunSnapshot
	_ = json.Unmarshal(f.store.runs[run].Snapshot, &s)
	return s
}
