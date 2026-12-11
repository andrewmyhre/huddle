package server

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/harness/runtime"
)

// Join rules (IMM-3193, ADR 0005 section 4.3): all_succeed, all_finish and
// first, over the in-memory store so the walk, the cancels and the rebuild
// from rows run without Postgres.

func TestJoinRuleOfDefaultsToAllSucceed(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"": joinAllSucceed, joinAllSucceed: joinAllSucceed, joinAllFinish: joinAllFinish, joinFirst: joinFirst} {
		if got := joinRuleOf(in); got != want {
			t.Errorf("joinRuleOf(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCleanJoinRuleRefusesAnUnknownRule(t *testing.T) {
	t.Parallel()
	for _, ok := range []string{"", joinAllSucceed, joinAllFinish, joinFirst} {
		if _, err := cleanJoinRule(ok); err != nil {
			t.Errorf("cleanJoinRule(%q): %v", ok, err)
		}
	}
	for _, bad := range []string{"any", "First", "all", " first"} {
		_, err := cleanJoinRule(bad)
		var se huma.StatusError
		if err == nil || !errors.As(err, &se) || se.GetStatus() != 422 {
			t.Errorf("cleanJoinRule(%q) = %v, want 422", bad, err)
		}
	}
}

func TestJoinRuleOnlyOnAJoin(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{kindPrompt, kindSubWorkflow, kindForEach, kindApproval} {
		answers := 0
		if kind == kindApproval {
			answers = 1
		}
		err := checkKindFields(kind, "", "", "", runtime.Resources{}, stepKindFields{JoinRule: joinFirst}, answers)
		if err == nil || !strings.Contains(err.Error(), "join_rule") {
			t.Errorf("a %s step with join_rule first: %v", kind, err)
		}
		// all_succeed is every step's stored value, so it is no error anywhere.
		if kind == kindPrompt {
			if err := checkKindFields(kind, "", "", "", runtime.Resources{}, stepKindFields{JoinRule: joinAllSucceed}, 0); err != nil {
				t.Errorf("a prompt step with join_rule all_succeed: %v", err)
			}
		}
	}
	for _, r := range []string{joinAllSucceed, joinAllFinish, joinFirst} {
		if err := checkKindFields(kindJoin, "", "", "", runtime.Resources{}, stepKindFields{JoinRule: r}, 0); err != nil {
			t.Errorf("a join with %s: %v", r, err)
		}
	}
}

// The snapshot carries a join's rule when it is not the default, so a run
// stored before join rules reads the same as one with all_succeed.
func TestJoinRuleInTheRunSnapshot(t *testing.T) {
	t.Parallel()
	id := func() pgtype.UUID { u, _ := newUUID(); return u }
	wf := sqlc.Workflow{ID: id(), Name: "w", Inputs: []byte(`[]`), Outputs: []byte(`[]`)}
	mk := func(name, kind, rule string, pos int32) stepRow {
		return stepRow{WorkflowStep: sqlc.WorkflowStep{ID: id(), WorkflowID: wf.ID, Name: name, Kind: kind, JoinRule: rule, Position: pos, Concurrency: 1}}
	}
	g := workflowGraph{Steps: []stepRow{mk("A", kindPrompt, joinAllSucceed, 0), mk("J1", kindJoin, joinAllSucceed, 1), mk("J2", kindJoin, joinFirst, 2), mk("J3", kindJoin, joinAllFinish, 3)}}
	snap := snapshotOf(wf, g)
	got := map[string]string{}
	for _, s := range snap.Steps {
		got[s.Name] = s.JoinRule
	}
	if got["A"] != "" || got["J1"] != "" || got["J2"] != joinFirst || got["J3"] != joinAllFinish {
		t.Fatalf("snapshot join rules = %v", got)
	}
	b, _ := json.Marshal(snap.Steps[1])
	if strings.Contains(string(b), "join_rule") {
		t.Fatalf("a default join rule is in the snapshot: %s", b)
	}
}

// ruled is the diamond with J's rule set.
func ruled(rule string) flowSpec {
	s := diamond()
	s.joinRules = map[string]string{"J": rule}
	return s
}

type joinOut struct {
	Answer string
	Output struct {
		Branches  []joinBranch
		Winner    string
		Truncated bool
	}
}

// joinRow is the run's join execution and its output.
func (f *noticeFix) joinRow(run pgtype.UUID) (sqlc.WorkflowRunStep, joinOut) {
	f.t.Helper()
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	for _, r := range f.store.steps[run] {
		if r.StepKind == kindJoin {
			var out joinOut
			if err := json.Unmarshal(r.Output, &out); err != nil {
				f.t.Fatalf("join output %s: %v", r.Output, err)
			}
			return r, out
		}
	}
	f.t.Fatalf("no join row in %v", f.store.steps[run])
	return sqlc.WorkflowRunStep{}, joinOut{}
}

// statuses is a join output's branches as "path:status".
func statuses(out joinOut) []string {
	var s []string
	for _, b := range out.Output.Branches {
		s = append(s, b.Branch+":"+b.Status)
	}
	return s
}

// failC fails C; B finishes only after C's failure is stored.
func failC(f **noticeFix) func(string, int) StepResult {
	return func(step string, _ int) StepResult {
		switch step {
		case "C":
			return StepResult{Error: "boom"}
		case "B":
			deadline := time.Now().Add(10 * time.Second)
			for time.Now().Before(deadline) {
				if strings.Contains(strings.Join((*f).rowsOf2(), ","), "C@0.1:failed") {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
		return answerWith("Ok")
	}
}

func failBoth(step string, _ int) StepResult {
	if step == "B" || step == "C" {
		return StepResult{Error: "boom " + step}
	}
	return answerWith("Ok")
}

// all_succeed when every branch fails: nothing reaches the join, the split
// fails the run with both reasons and no join row (unchanged).
func TestJoinAllSucceedEveryBranchFails(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, failBoth)
	id, _ := f.insertRun(ruled(joinAllSucceed), nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFailed || !strings.Contains(r.Error, "boom B") || !strings.Contains(r.Error, "boom C") {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "B@0.0:failed:", "C@0.1:failed:"})
}

func TestJoinAllFinishEveryBranchSucceeds(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	id, _ := f.insertRun(ruled(joinAllFinish), nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "B@0.0:finished:Any", "C@0.1:finished:Any", "J@:finished:Any", "D@:finished:Any"})
	_, out := f.joinRow(id)
	eq(t, statuses(out), []string{"0.0:finished", "0.1:finished"})
	if out.Output.Winner != "" {
		t.Fatalf("an all_finish join has a winner: %q", out.Output.Winner)
	}
}

// all_finish with a failed branch: the sibling finishes, the join finishes with
// both results, and the run carries on from it.
func TestJoinAllFinishCarriesOnPastAFailedBranch(t *testing.T) {
	t.Parallel()
	var f *noticeFix
	f = newNoticeFix(t, failC(&f))
	id, _ := f.insertRun(ruled(joinAllFinish), nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "B@0.0:finished:Any", "C@0.1:failed:", "J@:finished:Any", "D@:finished:Any"})
	row, out := f.joinRow(id)
	eq(t, statuses(out), []string{"0.0:finished", "0.1:failed"})
	if row.Error != "" || out.Answer != anyAnswer {
		t.Fatalf("join error %q answer %q", row.Error, out.Answer)
	}
}

// all_finish when every branch fails: no branch reaches the join, so there is
// nothing to carry on from and the split fails the run, as under all_succeed.
func TestJoinAllFinishEveryBranchFails(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, failBoth)
	id, _ := f.insertRun(ruled(joinAllFinish), nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFailed || !strings.Contains(r.Error, "boom B") || !strings.Contains(r.Error, "boom C") {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "B@0.0:failed:", "C@0.1:failed:"})
}

// sessionOf is the session of the run's execution of step.
func (f *noticeFix) sessionOf(run pgtype.UUID, step string) pgtype.UUID {
	f.t.Helper()
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	for _, r := range f.store.steps[run] {
		if r.StepName == step {
			return r.SessionID
		}
	}
	f.t.Fatalf("no execution of %s", step)
	return pgtype.UUID{}
}

func (f *noticeFix) wasStopped(s pgtype.UUID) bool {
	f.sess.mu.Lock()
	defer f.sess.mu.Unlock()
	for _, x := range f.sess.stopped {
		if x == s {
			return true
		}
	}
	return false
}

// first: B reaches the join while C still runs. The join runs at once with B
// first, C is cancelled (its row and its session), and the run goes on.
func TestJoinFirstReleasesAndCancelsTheOthers(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	f.sess.blocked = map[string]bool{"C": true}
	id, _ := f.insertRun(ruled(joinFirst), nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "B@0.0:finished:Any", "C@0.1:cancelled:", "J@:finished:Any", "D@:finished:Any"})
	_, out := f.joinRow(id)
	eq(t, statuses(out), []string{"0.0:finished", "0.1:cancelled"})
	if out.Output.Winner != "0.0" || out.Output.Branches[0].Step != "B" || out.Output.Branches[1].Step != "C" {
		t.Fatalf("join output %+v", out.Output)
	}
	if !f.wasStopped(f.sessionOf(id, "C")) {
		t.Fatalf("C's session was not stopped: %v", f.sess.stopped)
	}
	if f.wasStopped(f.sessionOf(id, "B")) || f.wasStopped(f.sessionOf(id, "D")) {
		t.Fatalf("a session that ended on its own was stopped: %v", f.sess.stopped)
	}
	// D sees B, never the cancelled C.
	f.sess.mu.Lock()
	d := f.sess.launches[len(f.sess.launches)-1]
	f.sess.mu.Unlock()
	if d.Title != "flow: D" || !strings.Contains(d.Prompt, "### B (") || strings.Contains(d.Prompt, "### C (") {
		t.Fatalf("D's prompt:\n%s", d.Prompt)
	}
}

// first with a failed branch: C fails before B arrives, then B wins and the
// join records C's failure; the run goes on.
func TestJoinFirstAfterABranchFailed(t *testing.T) {
	t.Parallel()
	var f *noticeFix
	f = newNoticeFix(t, failC(&f))
	id, _ := f.insertRun(ruled(joinFirst), nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "B@0.0:finished:Any", "C@0.1:failed:", "J@:finished:Any", "D@:finished:Any"})
	_, out := f.joinRow(id)
	eq(t, statuses(out), []string{"0.0:finished", "0.1:failed"})
	if out.Output.Winner != "0.0" {
		t.Fatalf("winner %q", out.Output.Winner)
	}
}

// first when the second branch wins: it is listed first.
func TestJoinFirstListsTheWinnerFirst(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	f.sess.blocked = map[string]bool{"B": true}
	id, _ := f.insertRun(ruled(joinFirst), nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "B@0.0:cancelled:", "C@0.1:finished:Any", "J@:finished:Any", "D@:finished:Any"})
	_, out := f.joinRow(id)
	eq(t, statuses(out), []string{"0.1:finished", "0.0:cancelled"})
	if out.Output.Winner != "0.1" {
		t.Fatalf("winner %q", out.Output.Winner)
	}
}

// first when every branch fails: no join row, the run fails as it would under
// all_succeed.
func TestJoinFirstEveryBranchFails(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, failBoth)
	id, _ := f.insertRun(ruled(joinFirst), nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFailed || !strings.Contains(r.Error, "boom B") || !strings.Contains(r.Error, "boom C") {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "B@0.0:failed:", "C@0.1:failed:"})
}

// first cancels a losing branch that has split itself: every branch under it.
func TestJoinFirstCancelsANestedSplit(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	f.sess.blocked = map[string]bool{"E": true, "F": true}
	id, _ := f.insertRun(flowSpec{
		names:     []string{"A", "B", "C", "E", "F", "J2", "J", "D"},
		kinds:     map[string]string{"J": kindJoin, "J2": kindJoin},
		joinRules: map[string]string{"J": joinFirst},
		links:     []string{"A:*>B", "A:*>C", "B:*>J", "C:*>E", "C:*>F", "E:*>J2", "F:*>J2", "J2:*>J", "J:*>D"},
	}, nil, RunPending)
	// B waits until E and F are both in flight, so the cancel has work to do.
	f.sess.script = func(step string, _ int) StepResult {
		if step == "B" {
			awaitCalls(t, f, "E", "F")
		}
		return answerWith("Ok")
	}
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	rows := strings.Join(f.rowsOf(id), ",")
	for _, want := range []string{"E@0.1/2.0:cancelled:", "F@0.1/2.1:cancelled:", "J@:finished:Any", "D@:finished:Any"} {
		if !strings.Contains(rows, want) {
			t.Fatalf("rows %s lack %s", rows, want)
		}
	}
	if strings.Contains(rows, "J2@") {
		t.Fatalf("the inner join ran: %s", rows)
	}
	if !f.wasStopped(f.sessionOf(id, "E")) || !f.wasStopped(f.sessionOf(id, "F")) {
		t.Fatalf("E and F not both stopped: %v", f.sess.stopped)
	}
}

// Restart after a first join's row was stored and before the cancel reached
// the losing branch: replay cancels it (row and session, never awaited) and
// the run goes on from the join.
func TestRestartAfterAFirstJoinCancelsTheOpenBranch(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	id, snap := f.insertRun(ruled(joinFirst), nil, RunRunning)
	sessions := f.seed(id, snap, []resumeRow{
		{step: "A", status: RunFinished, answer: "Any"},
		{step: "B", branch: "0.0", status: RunFinished, answer: "Any"},
		{step: "C", branch: "0.1", status: RunRunning},
		{step: "J", status: RunFinished, answer: "Any", kind: kindJoin},
	})
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "B@0.0:finished:Any", "C@0.1:cancelled:", "J@:finished:Any", "D@:finished:Any"})
	if !f.wasStopped(sessions["C"]) {
		t.Fatalf("C's session was not stopped: %v", f.sess.stopped)
	}
	f.sess.mu.Lock()
	defer f.sess.mu.Unlock()
	if f.sess.calls["C"] != 0 {
		t.Fatalf("C was awaited %d times after the join released without it", f.sess.calls["C"])
	}
}

// Restart after the cancel was stored: the branch stays cancelled and the run
// goes on from the join.
func TestRestartAfterAFirstJoinKeepsTheBranchCancelled(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	id, snap := f.insertRun(ruled(joinFirst), nil, RunRunning)
	f.seed(id, snap, []resumeRow{
		{step: "A", status: RunFinished, answer: "Any"},
		{step: "B", branch: "0.0", status: RunFinished, answer: "Any"},
		{step: "C", branch: "0.1", status: RunCancelled},
		{step: "J", status: RunFinished, answer: "Any", kind: kindJoin},
	})
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "B@0.0:finished:Any", "C@0.1:cancelled:", "J@:finished:Any", "D@:finished:Any"})
}

// Restart after the winner finished and before the join's row: the join
// releases on the rebuilt state and cancels the branch still running.
func TestRestartBeforeAFirstJoinReleasesIt(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	f.sess.blocked = map[string]bool{"C": true}
	id, snap := f.insertRun(ruled(joinFirst), nil, RunRunning)
	sessions := f.seed(id, snap, []resumeRow{
		{step: "A", status: RunFinished, answer: "Any"},
		{step: "B", branch: "0.0", status: RunFinished, answer: "Any"},
		{step: "C", branch: "0.1", status: RunRunning},
	})
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "B@0.0:finished:Any", "C@0.1:cancelled:", "J@:finished:Any", "D@:finished:Any"})
	if !f.wasStopped(sessions["C"]) {
		t.Fatalf("C's session was not stopped: %v", f.sess.stopped)
	}
}
