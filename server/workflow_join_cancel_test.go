package server

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The costly cancel paths of a first join (IMM-3193), in memory: a losing
// branch at a sub_workflow, a for_each or an approval gate; a child inserted
// after the release; a loser that ended as it was cancelled; and the winner
// after a restart. Each flow is A, then B and the loser in parallel, both into
// the first join J, then D.

// firstWith is that flow with the loser step L of the kind.
func firstWith(kind string) flowSpec {
	return flowSpec{
		names:     []string{"A", "B", "L", "J", "D"},
		kinds:     map[string]string{"L": kind, "J": kindJoin},
		joinRules: map[string]string{"J": joinFirst},
		links:     []string{"A:*>B", "A:*>L", "B:*>J", "L:*>J", "J:*>D"},
	}
}

// topWith is firstWith as a snapshot with an id, so L can call workflows.
func topWith(kind string) WorkflowRunSnapshot {
	return wf(firstWith(kind))
}

// treeSettled says whether every run but top has ended cancelled with no open
// step, and gives what is not.
func (f *noticeFix) treeSettled(top pgtype.UUID) (bool, string) {
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	for id, r := range f.store.runs {
		if id == top {
			continue
		}
		if r.Status != RunCancelled {
			return false, fmt.Sprintf("a child run at depth %d is %s", r.Depth, r.Status)
		}
		for _, s := range f.store.steps[id] {
			if isOpen(s.Status) {
				return false, "a step of a child run is still " + s.Status
			}
		}
	}
	return true, ""
}

func (f *noticeFix) checkTreeCancelled(top pgtype.UUID, children int) {
	f.t.Helper()
	if n := f.runsInTree() - 1; n != children {
		f.t.Fatalf("%d child runs, want %d", n, children)
	}
	if ok, why := f.treeSettled(top); !ok {
		f.t.Fatal(why)
	}
}

// The loser is a sub_workflow step whose child calls a grandchild: the step's
// row ends cancelled, the child and the grandchild are cancelled, and the
// grandchild's session is stopped.
func TestJoinFirstCancelsASubWorkflowLoser(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	f.sess.blocked = map[string]bool{"Deep": true}
	deep := wf(flowSpec{names: []string{"Deep"}})
	mid := wf(flowSpec{names: []string{"Mid", "CallDeep"}, links: []string{"Mid:*>CallDeep"}})
	top := topWith(kindSubWorkflow)
	known(&top, mid, deep)
	call(&top, &mid, "CallDeep", deep, nil)
	known(&top, mid)
	call(&top, &top, "L", mid, nil)
	f.sess.script = func(step string, _ int) StepResult {
		if step == "B" {
			awaitCalls(t, f, "Deep")
		}
		return answerWith("Ok")
	}
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "B@0.0:finished:Any", "L@0.1:cancelled:", "J@:finished:Any", "D@:finished:Any"})
	f.checkTreeCancelled(id, 2)
	var deepSession pgtype.UUID
	f.store.mu.Lock()
	for rid := range f.store.runs {
		for _, s := range f.store.steps[rid] {
			if s.StepName == "Deep" {
				deepSession = s.SessionID
			}
		}
	}
	f.store.mu.Unlock()
	if !f.wasStopped(deepSession) {
		t.Fatalf("the grandchild's session was not stopped: %v", f.sess.stopped)
	}
}

// The loser is a for_each step with two items in flight: the step's row ends
// cancelled, both item runs are cancelled and their sessions stopped.
func TestJoinFirstCancelsAForEachLoser(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, nil)
	f.sess.blocked = map[string]bool{"W": true}
	child := wf(flowSpec{names: []string{"W"}, inputs: []WorkflowDeclaredInput{{Name: "q", Label: "Q", Required: true}}})
	top := topWith(kindForEach)
	known(&top, child)
	forEach(&top, "L", child, "steps.a.output.ids", map[string]string{"q": "{{item}}"}, 2)
	f.sess.script = func(step string, _ int) StepResult {
		switch step {
		case "A":
			return idsResult("i0", "i1")
		case "B":
			waitUntil(t, "both items began", func() bool {
				f.sess.mu.Lock()
				defer f.sess.mu.Unlock()
				return f.sess.calls["W"] >= 2
			})
		}
		return answerWith("Ok")
	}
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "B@0.0:finished:Any", "L@0.1:cancelled:", "J@:finished:Any", "D@:finished:Any"})
	f.checkTreeCancelled(id, 2)
	f.store.mu.Lock()
	var sessions []pgtype.UUID
	for rid := range f.store.runs {
		for _, s := range f.store.steps[rid] {
			if s.StepName == "W" {
				sessions = append(sessions, s.SessionID)
			}
		}
	}
	f.store.mu.Unlock()
	for _, s := range sessions {
		if !f.wasStopped(s) {
			t.Fatalf("an item's session was not stopped: %v", f.sess.stopped)
		}
	}
}

// The loser is an approval gate: its row is closed (cancelled), the run goes
// on from the join, and a later answer to the gate is refused.
func TestJoinFirstCancelsAGateLoser(t *testing.T) {
	t.Parallel()
	f := newGateFix(t)
	spec := firstWith(kindApproval)
	spec.answers = map[string][]string{"L": {"Approve"}}
	spec.links = []string{"A:*>B", "A:*>L", "B:*>J", "L:Approve>J", "J:*>D"}
	id, snap := f.insertRun(spec, nil, RunPending)
	f.sess.script = func(step string, _ int) StepResult {
		if step == "B" {
			waitUntil(t, "the gate waits", func() bool {
				return strings.Contains(strings.Join(f.rowsOf(id), ","), "L@0.1:waiting:")
			})
		}
		return answerWith("Ok")
	}
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "B@0.0:finished:Any", "L@0.1:cancelled:", "J@:finished:Any", "D@:finished:Any"})
	if f.answerGate(id, snap, "L", "Approve", "", nil) {
		t.Fatal("an answer to the cancelled gate was taken")
	}
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "B@0.0:finished:Any", "L@0.1:cancelled:", "J@:finished:Any", "D@:finished:Any"})
}

// holdChildUntilDone holds the loser's child insert until the top run's walk
// has gone past D, so the child is inserted after the release listed the
// step's children and after the walk stopped reading results: only the
// helper's own post-check can cancel it.
func holdChildUntilDone(f *noticeFix, top *pgtype.UUID) {
	f.store.beforeChild = func(sqlc.InsertChildWorkflowRunParams) {
		waitUntil(f.t, "D finished", func() bool {
			return strings.Contains(strings.Join(f.rowsOf(*top), ","), "D@:finished:Any")
		})
		time.Sleep(100 * time.Millisecond)
	}
}

// The orphan window of a sub_workflow loser: its child is inserted after the
// release. The helper cancels it once the child exists.
func TestJoinFirstCancelsASubWorkflowChildInsertedLate(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	f.sess.blocked = map[string]bool{"Mid": true}
	mid := wf(flowSpec{names: []string{"Mid"}})
	top := topWith(kindSubWorkflow)
	known(&top, mid)
	call(&top, &top, "L", mid, nil)
	var id pgtype.UUID
	holdChildUntilDone(f, &id)
	id = f.insertSnap(top, nil, RunPending)
	if err := f.eng.Start(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	f.waitUntil("the run finished and its late child was cancelled", func() bool {
		ok, _ := f.treeSettled(id)
		return f.status(id).Status == RunFinished && f.runsInTree() == 2 && ok
	})
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "B@0.0:finished:Any", "L@0.1:cancelled:", "J@:finished:Any", "D@:finished:Any"})
}

// The orphan window of a for_each loser: its first item's child is inserted
// after the release. The helper cancels it once it exists.
func TestJoinFirstCancelsAForEachChildInsertedLate(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, nil)
	f.sess.blocked = map[string]bool{"W": true}
	child := wf(flowSpec{names: []string{"W"}, inputs: []WorkflowDeclaredInput{{Name: "q", Label: "Q", Required: true}}})
	top := topWith(kindForEach)
	known(&top, child)
	forEach(&top, "L", child, "steps.a.output.ids", map[string]string{"q": "{{item}}"}, 1)
	f.sess.script = func(step string, _ int) StepResult {
		if step == "A" {
			return idsResult("i0", "i1")
		}
		return answerWith("Ok")
	}
	var id pgtype.UUID
	holdChildUntilDone(f, &id)
	id = f.insertSnap(top, nil, RunPending)
	if err := f.eng.Start(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	f.waitUntil("the run finished and its late child was cancelled", func() bool {
		ok, _ := f.treeSettled(id)
		return f.status(id).Status == RunFinished && f.runsInTree() >= 2 && ok
	})
}

// The late-result race: C ends on its own just before the first join's cancel
// reaches its row, so the cancel changes nothing. The walk keeps C as its row
// says: the join lists C finished (stored again), and D sees C's output, as
// replay of the same rows would.
func TestJoinFirstKeepsALoserThatEndedAsItWasCancelled(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	f.sess.blocked = map[string]bool{"C": true}
	id, _ := f.insertRun(ruled(joinFirst), nil, RunPending)
	f.store.beforeCancelStep = func(x pgtype.UUID) {
		for i := range f.store.steps[id] {
			if s := &f.store.steps[id][i]; s.ID == x && s.StepName == "C" && isOpen(s.Status) {
				s.Status, s.Answer, s.Output, s.FinishedAt = RunFinished, "Any", []byte(`{"answer":"Any","output":{"note":"late"}}`), memNow()
			}
		}
	}
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "B@0.0:finished:Any", "C@0.1:finished:Any", "J@:finished:Any", "D@:finished:Any"})
	_, out := f.joinRow(id)
	eq(t, statuses(out), []string{"0.0:finished", "0.1:finished"})
	if out.Output.Winner != "0.0" || out.Output.Branches[1].Step != "C" || out.Output.Branches[1].Answer != "Any" ||
		!strings.Contains(string(out.Output.Branches[1].Output), "late") {
		t.Fatalf("join output %+v", out.Output)
	}
	f.sess.mu.Lock()
	d := f.sess.launches[len(f.sess.launches)-1]
	f.sess.mu.Unlock()
	if d.Title != "flow: D" || !strings.Contains(d.Prompt, "### C (") {
		t.Fatalf("D's prompt:\n%s", d.Prompt)
	}
}

// The same rows after a restart: C finished before the first join's row, so
// replay keeps it and D sees it, as the live walk above does.
func TestRestartAfterAFirstJoinWithALateLoser(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	id, snap := f.insertRun(ruled(joinFirst), nil, RunRunning)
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
	f.sess.mu.Lock()
	d := f.sess.launches[len(f.sess.launches)-1]
	f.sess.mu.Unlock()
	if d.Title != "flow: D" || !strings.Contains(d.Prompt, "### C (") {
		t.Fatalf("D's prompt:\n%s", d.Prompt)
	}
}

// A restart that finds both branches waiting at a first join with no join
// row: the winner is the branch whose row finished first, here C, though B
// comes first in branch order and in seq.
func TestRestartWithTwoBranchesAtAFirstJoinPicksTheEarliest(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	id, snap := f.insertRun(ruled(joinFirst), nil, RunRunning)
	f.seed(id, snap, []resumeRow{
		{step: "A", status: RunFinished, answer: "Any"},
		{step: "B", branch: "0.0", status: RunFinished, answer: "Any"},
		{step: "C", branch: "0.1", status: RunFinished, answer: "Any"},
	})
	f.store.mu.Lock()
	base := time.Now().Add(-time.Minute)
	for i := range f.store.steps[id] {
		s := &f.store.steps[id][i]
		switch s.StepName {
		case "B":
			s.FinishedAt = pgtype.Timestamptz{Time: base.Add(2 * time.Second), Valid: true}
		case "C":
			s.FinishedAt = pgtype.Timestamptz{Time: base.Add(time.Second), Valid: true}
		}
	}
	f.store.mu.Unlock()
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	_, out := f.joinRow(id)
	if out.Output.Winner != "0.1" {
		t.Fatalf("winner %q, want 0.1 (C finished first)", out.Output.Winner)
	}
	eq(t, statuses(out), []string{"0.1:finished", "0.0:finished"})
}
