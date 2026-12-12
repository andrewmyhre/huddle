package server

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Sub-workflow steps and child runs (IMM-3166, ADR 0005) over the in-memory
// store, so the walk, the child's lifecycle, the caps, cancel and the rebuild
// after a restart run without Postgres. workflow_childruns_db_test.go runs the
// same scenarios over Postgres.

// The memEngineStore side of the child run queries: the same rules the SQL has
// (an open parent, the unique (execution, item) and the tree cap).

func (m *memEngineStore) InsertChildWorkflowRun(_ context.Context, a sqlc.InsertChildWorkflowRunParams) (sqlc.WorkflowRun, error) {
	if m.beforeChild != nil {
		m.beforeChild(a)
	}
	if m.failChild != nil {
		if err := m.failChild(a); err != nil {
			return sqlc.WorkflowRun{}, err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.runs[a.ParentRunID]
	if p == nil || !isOpen(p.Status) {
		return sqlc.WorkflowRun{}, pgx.ErrNoRows
	}
	root := p.RootRunID
	if !root.Valid {
		root = p.ID
	}
	children := 0
	for _, r := range m.runs {
		if r.ParentStepExecutionID == a.ParentStepExecutionID && r.ItemIndex == a.ItemIndex {
			return sqlc.WorkflowRun{}, pgx.ErrNoRows
		}
		if r.RootRunID == root {
			children++
		}
	}
	if children >= int(a.MaxChildren) {
		return sqlc.WorkflowRun{}, pgx.ErrNoRows
	}
	r := &sqlc.WorkflowRun{ID: a.ID, ProjectID: p.ProjectID, WorkflowID: a.WorkflowID, WorkflowName: a.WorkflowName, Status: RunPending,
		Inputs: a.Inputs, Snapshot: a.Snapshot, StartedBy: p.StartedBy, ParentRunID: p.ID, ParentStepExecutionID: a.ParentStepExecutionID,
		RootRunID: root, Depth: p.Depth + 1, ItemIndex: a.ItemIndex, Item: a.Item, PermissionMode: p.PermissionMode}
	m.runs[a.ID] = r
	return *r, nil
}

func (m *memEngineStore) GetChildWorkflowRun(_ context.Context, a sqlc.GetChildWorkflowRunParams) (sqlc.WorkflowRun, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.runs {
		if r.ParentStepExecutionID == a.ParentStepExecutionID && r.ItemIndex == a.ItemIndex {
			return *r, nil
		}
	}
	return sqlc.WorkflowRun{}, pgx.ErrNoRows
}

func (m *memEngineStore) CountWorkflowRunTreeChildren(_ context.Context, root pgtype.UUID) (int32, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n int32
	for _, r := range m.runs {
		if r.RootRunID == root {
			n++
		}
	}
	return n, nil
}

func (m *memEngineStore) ListWorkflowRunTreeToCancel(_ context.Context, run pgtype.UUID) ([]pgtype.UUID, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []pgtype.UUID
	frontier := []pgtype.UUID{run}
	for len(frontier) > 0 {
		var next []pgtype.UUID
		for _, r := range m.runs {
			for _, p := range frontier {
				if r.ParentRunID == p {
					next = append(next, r.ID)
					if r.Status == RunPending || r.Status == RunRunning || r.Status == RunCancelled {
						out = append(out, r.ID)
					}
				}
			}
		}
		frontier = next
	}
	return out, nil
}

// wf is a workflow's snapshot with an id, so a step can call it.
func wf(spec flowSpec) WorkflowRunSnapshot {
	s := (&engineFix{}).snapshot(spec)
	id, _ := newUUID()
	s.WorkflowID = uuidString(id)
	return s
}

// call makes the named step of s a sub-workflow step that calls callee, and
// records callee in the top snapshot's called map (D6). s may be the top itself.
func call(top *WorkflowRunSnapshot, s *WorkflowRunSnapshot, step string, callee WorkflowRunSnapshot, inputMap map[string]string) {
	for i := range s.Steps {
		if s.Steps[i].Name == step {
			s.Steps[i].Kind, s.Steps[i].CallWorkflowID, s.Steps[i].CallWorkflowName, s.Steps[i].InputMap = kindSubWorkflow, callee.WorkflowID, callee.Name, inputMap
			return
		}
	}
	panic("no step " + step)
}

// known puts workflows into the top snapshot's called map.
func known(top *WorkflowRunSnapshot, ws ...WorkflowRunSnapshot) {
	if top.Called == nil {
		top.Called = map[string]WorkflowRunSnapshot{}
	}
	for _, w := range ws {
		w.Called = nil
		top.Called[w.WorkflowID] = w
	}
}

// insertSnap stores a run of a snapshot built by hand.
func (f *noticeFix) insertSnap(snap WorkflowRunSnapshot, inputs map[string]string, status string) pgtype.UUID {
	id, _ := newUUID()
	raw, _ := json.Marshal(snap)
	in, _ := json.Marshal(inputs)
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	f.store.runs[id] = &sqlc.WorkflowRun{ID: id, Status: status, Snapshot: raw, Inputs: in, StartedBy: testSub, WorkflowName: snap.Name}
	return id
}

// childrenOf are the runs the run's steps started, oldest depth first.
func (f *noticeFix) childrenOf(parent pgtype.UUID) []sqlc.WorkflowRun {
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	var out []sqlc.WorkflowRun
	for _, r := range f.store.runs {
		if r.ParentRunID == parent {
			out = append(out, *r)
		}
	}
	return out
}

func (f *noticeFix) runsInTree() int {
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	return len(f.store.runs)
}

func (f *noticeFix) waitUntil(what string, ok func() bool) {
	f.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			f.t.Fatalf("never happened: %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// parentAndChild is P1 then S (calls a child run of C1 then C2) then P2.
func parentAndChild() (WorkflowRunSnapshot, WorkflowRunSnapshot) {
	child := wf(flowSpec{names: []string{"C1", "C2"}, links: []string{"C1:*>C2"}, prompts: map[string]string{"C1": "work on {{q}}"},
		inputs: []WorkflowDeclaredInput{{Name: "q", Label: "Q", Required: true}}})
	top := wf(flowSpec{names: []string{"P1", "S", "P2"}, links: []string{"P1:*>S", "S:*>P2"}})
	known(&top, child)
	call(&top, &top, "S", child, map[string]string{"q": "{{steps.p1.output.note}}"})
	return top, child
}

func TestSubWorkflowStepRunsAChildRunAndTakesItsResult(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	top, _ := parentAndChild()
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"P1@:finished:Any", "S@:finished:Any", "P2@:finished:Any"})
	kids := f.childrenOf(id)
	if len(kids) != 1 {
		t.Fatalf("%d child runs", len(kids))
	}
	c := kids[0]
	f.store.mu.Lock()
	sRow := f.store.steps[id][1]
	f.store.mu.Unlock()
	if c.Status != RunFinished || c.Depth != 1 || c.RootRunID != id || c.ParentRunID != id || c.ParentStepExecutionID != sRow.ID || !c.ItemIndex.Valid || c.ItemIndex.Int32 != 0 || c.StartedBy != testSub {
		t.Fatalf("child run = %+v", c)
	}
	if sRow.StepKind != kindSubWorkflow || sRow.SessionID.Valid {
		t.Fatalf("the step's row = %+v", sRow)
	}
	// The mapping read the earlier step's output, and the child ran as its own run.
	eq(t, f.rowsOf(c.ID), []string{"C1@:finished:Any", "C2@:finished:Any"})
	var in map[string]string
	if err := json.Unmarshal(c.Inputs, &in); err != nil || in["q"] != "n-Ok" {
		t.Fatalf("child inputs %s: %v", c.Inputs, err)
	}
	f.sess.mu.Lock()
	defer f.sess.mu.Unlock()
	for _, l := range f.sess.launches {
		if l.Title == "flow: C1" && !strings.Contains(l.Prompt, "work on n-Ok") {
			t.Fatalf("C1's prompt:\n%s", l.Prompt)
		}
	}
	// The child's final answer and output became the step's.
	var got struct {
		Answer string
		Output struct{ Note string }
		RunID  string `json:"run_id"`
	}
	if err := json.Unmarshal(sRow.Output, &got); err != nil || got.RunID != uuidString(c.ID) || got.Answer != "Any" || got.Output.Note != "n-Ok" {
		t.Fatalf("the step's output %s: %v", sRow.Output, err)
	}
	var fin struct {
		Answer string
		Output struct{ Note string }
	}
	if err := json.Unmarshal(c.Output, &fin); err != nil || fin.Answer != "Any" || fin.Output.Note != "n-Ok" {
		t.Fatalf("the child's output %s: %v", c.Output, err)
	}
	// P2 sees the step as context.
	for _, l := range f.sess.launches {
		if l.Title == "flow: P2" && !strings.Contains(l.Prompt, "### S (") {
			t.Fatalf("P2's prompt:\n%s", l.Prompt)
		}
	}
}

func TestFailedChildRunFailsTheStepAndTheParent(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, func(step string, _ int) StepResult {
		if step == "C2" {
			return StepResult{Error: "boom"}
		}
		return answerWith("Ok")
	})
	top, _ := parentAndChild()
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	r := f.status(id)
	if r.Status != RunFailed || !strings.Contains(r.Error, `step "S" failed`) || !strings.Contains(r.Error, "boom") {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"P1@:finished:Any", "S@:failed:"})
	kids := f.childrenOf(id)
	if len(kids) != 1 || kids[0].Status != RunFailed {
		t.Fatalf("children = %+v", kids)
	}
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	if s := f.store.steps[id][1]; !strings.Contains(s.Error, uuidString(kids[0].ID)) || !strings.Contains(s.Error, "boom") {
		t.Fatalf("the step's error %q", s.Error)
	}
}

// D9: the step branches on the callee's final answer, by label.
func TestSubWorkflowStepBranchesOnTheCalleesFinalAnswer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		final string
		want  []string
	}{
		{"Ready", []string{"P1@:finished:Any", "S@:finished:Ready", "Implement@:finished:Any"}},
		{"Split", []string{"P1@:finished:Any", "S@:finished:Split", "Each@:finished:Any"}},
		{"Maybe", []string{"P1@:finished:Any", "S@:finished:Any", "Other@:finished:Any"}},
	} {
		t.Run(tc.final, func(t *testing.T) {
			t.Parallel()
			f := newNoticeFix(t, func(step string, _ int) StepResult {
				if step == "C2" {
					return answerWith(tc.final)
				}
				return answerWith("Ok")
			})
			child := wf(flowSpec{names: []string{"C1", "C2"}, answers: map[string][]string{"C2": {"Ready", "Split"}}, links: []string{"C1:*>C2"}})
			top := wf(flowSpec{names: []string{"P1", "S", "Implement", "Each", "Other"}, answers: map[string][]string{"S": {"Ready", "Split"}},
				links: []string{"P1:*>S", "S:Ready>Implement", "S:Split>Each", "S:*>Other"}})
			known(&top, child)
			call(&top, &top, "S", child, nil)
			id := f.insertSnap(top, nil, RunPending)
			f.run(id)
			if r := f.status(id); r.Status != RunFinished {
				t.Fatalf("run is %s: %s", r.Status, r.Error)
			}
			eq(t, f.rowsOf(id), tc.want)
		})
	}
}

// D14: a workflow may call itself; the depth cap fails the branch that would go
// deeper, naming the workflow, and the failure climbs to the top run.
func TestRecursionStopsAtTheDepthCap(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	top := wf(flowSpec{names: []string{"Work", "Call"}, links: []string{"Work:*>Call"}})
	top.Name = "recur"
	call(&top, &top, "Call", top, nil)
	known(&top, top)
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	r := f.status(id)
	if r.Status != RunFailed || !strings.Contains(r.Error, "would run 6 levels deep") || !strings.Contains(r.Error, `"recur"`) {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	// Depth 0 to 5: six runs, each failed.
	if n := f.runsInTree(); n != 6 {
		t.Fatalf("%d runs", n)
	}
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	deepest := 0
	for _, run := range f.store.runs {
		if run.Status != RunFailed {
			t.Fatalf("a run of depth %d is %s", run.Depth, run.Status)
		}
		if int(run.Depth) > deepest {
			deepest = int(run.Depth)
		}
		if run.Depth == maxRunDepth {
			rows := f.store.steps[run.ID]
			if len(rows) != 2 || rows[1].Status != RunFailed || rows[1].StepKind != kindSubWorkflow || !strings.Contains(rows[1].Error, "would run 6 levels deep") {
				t.Fatalf("the deepest run's steps = %+v", rows)
			}
		}
	}
	if deepest != maxRunDepth {
		t.Fatalf("deepest run is at depth %d", deepest)
	}
}

// The tree starts at most maxChildren child runs, at every depth.
func TestTreeStopsAtTheChildRunCap(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	f.eng.maxChildren = 3
	top := wf(flowSpec{names: []string{"Work", "Call"}, links: []string{"Work:*>Call"}})
	call(&top, &top, "Call", top, nil)
	known(&top, top)
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	r := f.status(id)
	if r.Status != RunFailed || !strings.Contains(r.Error, "has started 3 workflows, the most one run may") {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	if n := f.runsInTree(); n != 4 {
		t.Fatalf("%d runs, want the top and 3 children", n)
	}
}

// The 8 prompt sessions of the cap are the whole tree's, not each run's.
func TestSessionCapIsPerRunTree(t *testing.T) {
	t.Parallel()
	var cur, peak atomic.Int32
	f := newNoticeFix(t, func(step string, _ int) StepResult {
		if strings.HasPrefix(step, "X") && step != "X0" {
			n := cur.Add(1)
			for {
				p := peak.Load()
				if n <= p || peak.CompareAndSwap(p, n) {
					break
				}
			}
			time.Sleep(15 * time.Millisecond)
			cur.Add(-1)
		}
		return answerWith("Ok")
	})
	f.eng.maxSessions = 3
	child := wf(flowSpec{names: []string{"X0", "X1", "X2", "X3", "X4"}, links: []string{"X0:*>X1", "X0:*>X2", "X0:*>X3", "X0:*>X4"}})
	top := wf(flowSpec{names: []string{"P0", "S1", "S2"}, links: []string{"P0:*>S1", "P0:*>S2"}})
	known(&top, child)
	call(&top, &top, "S1", child, nil)
	call(&top, &top, "S2", child, nil)
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	if got := len(f.childrenOf(id)); got != 2 {
		t.Fatalf("%d child runs", got)
	}
	// Two child runs of 4 parallel steps each, under a cap of 3 for the tree.
	if p := peak.Load(); p > 3 || p < 2 {
		t.Fatalf("peak concurrent sessions = %d, want 2 or 3", p)
	}
	if n := f.eng.tree.held(id); n != 0 {
		t.Fatalf("%d session slots still held", n)
	}
}

// A waiting sub-workflow step holds no session slot: with one slot in all, the
// child's steps can still run.
func TestWaitingSubWorkflowStepHoldsNoSessionSlot(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	f.eng.maxSessions = 1
	top, _ := parentAndChild()
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
}

// Cancelling the top run cancels every run under it, at every depth, and stops
// the session of the step in flight.
func TestCancelCascadesToChildRuns(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	f.sess.block = "Deep"
	deep := wf(flowSpec{names: []string{"Deep"}})
	mid := wf(flowSpec{names: []string{"Mid", "CallDeep"}, links: []string{"Mid:*>CallDeep"}})
	top := wf(flowSpec{names: []string{"Top", "CallMid"}, links: []string{"Top:*>CallMid"}})
	known(&top, mid, deep)
	call(&top, &mid, "CallDeep", deep, nil)
	known(&top, mid)
	call(&top, &top, "CallMid", mid, nil)
	id := f.insertSnap(top, nil, RunPending)
	if err := f.eng.Start(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	f.waitUntil("the deepest step began", func() bool {
		f.sess.mu.Lock()
		defer f.sess.mu.Unlock()
		return f.sess.calls["Deep"] > 0
	})
	// The API cancels the top run's row, then tells the engine.
	if _, err := f.store.CancelWorkflowRunByEngine(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if err := f.eng.Cancel(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	f.eng.Wait()
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	if len(f.store.runs) != 3 {
		t.Fatalf("%d runs", len(f.store.runs))
	}
	for _, r := range f.store.runs {
		if r.Status != RunCancelled {
			t.Errorf("the run at depth %d is %s: %q", r.Depth, r.Status, r.Error)
		}
		for _, s := range f.store.steps[r.ID] {
			if isOpen(s.Status) {
				t.Errorf("a step of the run at depth %d is still %s", r.Depth, s.Status)
			}
		}
	}
	f.sess.mu.Lock()
	defer f.sess.mu.Unlock()
	if len(f.sess.stopped) == 0 {
		t.Fatal("the session in flight was not stopped")
	}
}

// begun adds the rows a run had when the engine stopped.
func (f *noticeFix) begun(run pgtype.UUID, snap WorkflowRunSnapshot, step, kind string, seq int32, session pgtype.UUID) pgtype.UUID {
	f.t.Helper()
	var st *RunSnapshotStep
	for i := range snap.Steps {
		if snap.Steps[i].Name == step {
			st = &snap.Steps[i]
		}
	}
	eid, _ := newUUID()
	row, err := f.store.InsertWorkflowRunStep(f.ctx, sqlc.InsertWorkflowRunStepParams{ID: eid, RunID: run, Seq: seq, StepID: stepUUID(st.ID), StepName: step, SessionID: session, StepKind: kind})
	if err != nil {
		f.t.Fatal(err)
	}
	return row.ID
}

func (f *noticeFix) ended(id pgtype.UUID, answer string, output string) {
	f.t.Helper()
	if n, err := f.store.FinishWorkflowRunStep(f.ctx, sqlc.FinishWorkflowRunStepParams{ID: id, Status: RunFinished, Answer: answer, Output: []byte(output)}); err != nil || n != 1 {
		f.t.Fatalf("finish: %d %v", n, err)
	}
}

// Restart with the child in flight: Begin resumes the child run and the parent
// that waits for it, and the child is neither made twice nor its step started twice.
func TestRestartWithAChildInFlight(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	top, child := parentAndChild()
	id := f.insertSnap(top, nil, RunRunning)
	p1 := f.begun(id, top, "P1", kindPrompt, 0, pgtype.UUID{})
	f.ended(p1, "Any", `{"answer":"Ok","output":{"note":"n-Ok"}}`)
	sExec := f.begun(id, top, "S", kindSubWorkflow, 1, pgtype.UUID{})
	// The child exists, with C1 started in a session before the restart.
	index := pgtype.Int4{Int32: 0, Valid: true}
	cid, _ := newUUID()
	snap, _ := json.Marshal(child)
	if _, err := f.store.InsertChildWorkflowRun(f.ctx, sqlc.InsertChildWorkflowRunParams{ID: cid, WorkflowName: child.Name, Inputs: []byte(`{"q":"n-Ok"}`), Snapshot: snap,
		ParentStepExecutionID: sExec, ItemIndex: index, ParentRunID: id, MaxChildren: maxTreeChildren}); err != nil {
		t.Fatal(err)
	}
	f.store.runs[cid].Status = RunRunning
	sid, _ := newUUID()
	f.begun(cid, child, "C1", kindPrompt, 0, sid)
	f.sess.started[sid] = true
	if err := f.eng.Begin(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.eng.Wait()
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"P1@:finished:Any", "S@:finished:Any", "P2@:finished:Any"})
	eq(t, f.rowsOf(cid), []string{"C1@:finished:Any", "C2@:finished:Any"})
	if n := f.runsInTree(); n != 2 {
		t.Fatalf("%d runs: the child was made twice", n)
	}
	f.sess.mu.Lock()
	defer f.sess.mu.Unlock()
	for _, l := range f.sess.launches {
		if l.Title == "flow: C1" {
			t.Errorf("C1 was started again")
		}
	}
}

// Restart when the crash came before the child was made: the parent creates it
// once, from the same snapshot and mapping.
func TestRestartBeforeTheChildWasCreated(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	top, _ := parentAndChild()
	id := f.insertSnap(top, nil, RunRunning)
	p1 := f.begun(id, top, "P1", kindPrompt, 0, pgtype.UUID{})
	f.ended(p1, "Any", `{"answer":"Ok","output":{"note":"n-Ok"}}`)
	f.begun(id, top, "S", kindSubWorkflow, 1, pgtype.UUID{})
	if err := f.eng.Begin(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.eng.Wait()
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	kids := f.childrenOf(id)
	if len(kids) != 1 || kids[0].Status != RunFinished {
		t.Fatalf("children = %+v", kids)
	}
	var in map[string]string
	if err := json.Unmarshal(kids[0].Inputs, &in); err != nil || in["q"] != "n-Ok" {
		t.Fatalf("child inputs %s: %v", kids[0].Inputs, err)
	}
}

// Creating the child is idempotent on the execution: asking twice is one run.
func TestChildCreationIsIdempotent(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	top, child := parentAndChild()
	id := f.insertSnap(top, nil, RunRunning)
	exec := f.begun(id, top, "S", kindSubWorkflow, 0, pgtype.UUID{})
	run, _ := f.store.GetWorkflowRunForEngine(f.ctx, id)
	spec := subSpec{calleeID: child.WorkflowID, callee: child, inputs: map[string]string{"q": "x"}}
	x := &sqlc.WorkflowRunStep{ID: exec}
	a, err := f.eng.childRun(f.ctx, run, x, spec)
	if err != nil {
		t.Fatal(err)
	}
	b, err := f.eng.childRun(f.ctx, run, x, spec)
	if err != nil || a.ID != b.ID || f.runsInTree() != 2 {
		t.Fatalf("a %v, b %v, %d runs, %v", a.ID, b.ID, f.runsInTree(), err)
	}
}

// The permission is checked again for the sub-workflow step and for every step
// of the child run.
func TestPermissionIsCheckedAgainForSubWorkflowAndChild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		allowed int32
		want    []string
		reason  string
	}{
		// P1 takes 3 checks, S 3, the child's C1 1 more.
		{"the sub-workflow step", 3, []string{"P1@:finished:Any", "S@:failed:"}, `no longer holds`},
		{"a step of the child run", 6, []string{"P1@:finished:Any", "S@:failed:"}, `no longer holds`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newNoticeFix(t, answers(nil))
			var calls atomic.Int32
			f.eng.may = func(context.Context, string, pgtype.UUID, Permission) bool { return calls.Add(1) <= tc.allowed }
			top, _ := parentAndChild()
			id := f.insertSnap(top, nil, RunPending)
			f.run(id)
			r := f.status(id)
			if r.Status != RunFailed || !strings.Contains(r.Error, tc.reason) {
				t.Fatalf("run is %s: %q", r.Status, r.Error)
			}
			kids := f.childrenOf(id)
			if tc.allowed == 3 {
				eq(t, f.rowsOf(id), []string{"P1@:finished:Any", "S@:failed:"})
				if len(kids) != 0 {
					t.Fatalf("a child run was made without permission")
				}
				return
			}
			if len(kids) != 1 || kids[0].Status != RunFailed || !strings.Contains(kids[0].Error, "no longer holds") {
				t.Fatalf("children = %+v", kids)
			}
			eq(t, f.rowsOf(id), tc.want)
		})
	}
}

// A mapping that does not fit the callee fails the step, not the engine.
func TestBadMappingFailsTheStep(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	top, child := parentAndChild()
	// q is required and now has nothing to map from.
	call(&top, &top, "S", child, map[string]string{})
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	r := f.status(id)
	if r.Status != RunFailed || !strings.Contains(r.Error, "required inputs are missing") {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"P1@:finished:Any", "S@:failed:"})
	if len(f.childrenOf(id)) != 0 {
		t.Fatal("a child run was made")
	}
}

// A parent that is awaiting a child waits for the end signal, and the poll is a
// backstop for an end no signal announced.
func TestParentFindsAChildThatEndedWithoutASignal(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	f.eng.childPoll = 5 * time.Millisecond
	id, _ := newUUID()
	f.store.runs[id] = &sqlc.WorkflowRun{ID: id, Status: RunRunning}
	done := make(chan sqlc.WorkflowRun, 1)
	go func() {
		r, err := f.eng.awaitRun(context.Background(), id)
		if err != nil {
			t.Error(err)
		}
		done <- r
	}()
	time.Sleep(30 * time.Millisecond)
	// Ended by "another server": the row changes, nothing is signalled.
	f.store.mu.Lock()
	f.store.runs[id].Status = RunFinished
	f.store.mu.Unlock()
	select {
	case r := <-done:
		if r.Status != RunFinished {
			t.Fatalf("status %s", r.Status)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the poll did not see the end")
	}
}
