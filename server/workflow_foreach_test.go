package server

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// For-each fan-out (IMM-3167, ADR 0005) over the in-memory store.
// workflow_foreach_db_test.go runs the main scenarios over Postgres.

// idsResult is the answer of a Split step that lists ids.
func idsResult(ids ...string) StepResult {
	if ids == nil {
		ids = []string{}
	}
	b, _ := json.Marshal(map[string]any{"answer": "Ok", "output": map[string]any{"ids": ids}})
	return StepResult{Succeeded: true, Output: b}
}

func itemNames(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("i%d", i)
	}
	return out
}

// forEachFlow is Split, then Each (a for-each over Split's ids that runs the
// one-step workflow W with the item as its input q), then After.
func forEachFlow(concurrency int) (WorkflowRunSnapshot, WorkflowRunSnapshot) {
	child := wf(flowSpec{names: []string{"W"}, prompts: map[string]string{"W": "work on {{q}}"},
		inputs: []WorkflowDeclaredInput{{Name: "q", Label: "Q", Required: true}}})
	top := wf(flowSpec{names: []string{"Split", "Each", "After"}, links: []string{"Split:*>Each", "Each:*>After"}})
	known(&top, child)
	forEach(&top, "Each", child, "steps.split.output.ids", map[string]string{"q": "{{item}}"}, concurrency)
	return top, child
}

// forEach makes the named step of s a for-each step.
func forEach(s *WorkflowRunSnapshot, step string, callee WorkflowRunSnapshot, list string, inputMap map[string]string, concurrency int) {
	for i := range s.Steps {
		if s.Steps[i].Name == step {
			st := &s.Steps[i]
			st.Kind, st.CallWorkflowID, st.CallWorkflowName, st.InputMap, st.ListPath, st.Concurrency = kindForEach, callee.WorkflowID, callee.Name, inputMap, list, concurrency
			return
		}
	}
	panic("no step " + step)
}

func splitWith(ids []string, other func(string, int) StepResult) func(string, int) StepResult {
	return func(step string, n int) StepResult {
		if step == "Split" {
			return idsResult(ids...)
		}
		return other(step, n)
	}
}

func (f *noticeFix) promptsOf(title string) []string {
	f.sess.mu.Lock()
	defer f.sess.mu.Unlock()
	var out []string
	for _, l := range f.sess.launches {
		if l.Title == "flow: "+title {
			out = append(out, l.Prompt)
		}
	}
	return out
}

type eachOut struct {
	Output struct {
		Items []struct {
			Index  int
			RunID  string `json:"run_id"`
			Status string
			Answer string
			Output json.RawMessage
		}
		// Yields are a body's entries (IMM-3222).
		Yields                           []eachYield
		Count, Finished, Failed, Skipped int
		Truncated                        bool
	}
}

// eachYield is one entry of a body for-each's yields (IMM-3222).
type eachYield struct {
	ItemIndex int `json:"item_index"`
	Step      string
	Answer    string
	Output    json.RawMessage
}

func (f *noticeFix) eachOutput(run pgtype.UUID, seq int) eachOut {
	f.t.Helper()
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	var o eachOut
	if err := json.Unmarshal(f.store.steps[run][seq].Output, &o); err != nil {
		f.t.Fatalf("output %s: %v", f.store.steps[run][seq].Output, err)
	}
	return o
}

func TestForEachRunsItemsInListOrderAtConcurrencyOne(t *testing.T) {
	t.Parallel()
	ids := []string{"a", "b", "c", "d"}
	f := newNoticeFix(t, splitWith(ids, answers(nil)))
	top, _ := forEachFlow(1)
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"Split@:finished:Any", "Each@:finished:Any", "After@:finished:Any"})
	// Strict list order: item k+1 starts after item k's run ended.
	prompts := f.promptsOf("W")
	if len(prompts) != 4 {
		t.Fatalf("%d launches", len(prompts))
	}
	for i, p := range prompts {
		if !strings.Contains(p, "work on "+ids[i]) {
			t.Errorf("launch %d prompt: %s", i, p)
		}
	}
	kids := f.childrenOf(id)
	if len(kids) != 4 {
		t.Fatalf("%d children", len(kids))
	}
	for _, c := range kids {
		if c.Status != RunFinished || c.Depth != 1 || !c.ItemIndex.Valid {
			t.Fatalf("child = %+v", c)
		}
	}
	f.store.mu.Lock()
	each := f.store.steps[id][1]
	f.store.mu.Unlock()
	if each.StepKind != kindForEach || each.SessionID.Valid {
		t.Fatalf("the step's row = %+v", each)
	}
	o := f.eachOutput(id, 1)
	if o.Output.Count != 4 || o.Output.Finished != 4 || o.Output.Failed != 0 || o.Output.Skipped != 0 || len(o.Output.Items) != 4 {
		t.Fatalf("output = %+v", o)
	}
	for i, it := range o.Output.Items {
		if it.Index != i || it.Status != "finished" || it.RunID == "" || !strings.Contains(string(it.Output), "n-Ok") {
			t.Errorf("item %d = %+v", i, it)
		}
	}
	if got := f.eng.tree.held(id); got != 0 {
		t.Fatalf("%d session slots held", got)
	}
}

func TestForEachBindsItemFieldsAndIndex(t *testing.T) {
	t.Parallel()
	out, _ := json.Marshal(map[string]any{"answer": "Ok", "output": map[string]any{"leaves": []any{
		map[string]any{"id": "x1", "title": "First"}, map[string]any{"id": "x2", "title": "Second"}}}})
	f := newNoticeFix(t, func(step string, n int) StepResult {
		if step == "Split" {
			return StepResult{Succeeded: true, Output: out}
		}
		return answerWith("Ok")
	})
	top, child := forEachFlow(1)
	forEach(&top, "Each", child, "steps.split.output.leaves", map[string]string{"q": "{{item.id}}/{{item.title}}/{{item_index}}"}, 1)
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	p := f.promptsOf("W")
	if len(p) != 2 || !strings.Contains(p[0], "work on x1/First/0") || !strings.Contains(p[1], "work on x2/Second/1") {
		t.Fatalf("prompts %v", p)
	}
}

func TestForEachConcurrencyIsBounded(t *testing.T) {
	t.Parallel()
	for _, conc := range []int{2, 3, 4} {
		t.Run(fmt.Sprint(conc), func(t *testing.T) {
			t.Parallel()
			var cur, peak atomic.Int32
			f := newNoticeFix(t, splitWith(itemNames(9), func(string, int) StepResult {
				n := cur.Add(1)
				for {
					p := peak.Load()
					if n <= p || peak.CompareAndSwap(p, n) {
						break
					}
				}
				time.Sleep(20 * time.Millisecond)
				cur.Add(-1)
				return answerWith("Ok")
			}))
			top, _ := forEachFlow(conc)
			id := f.insertSnap(top, nil, RunPending)
			f.run(id)
			if r := f.status(id); r.Status != RunFinished {
				t.Fatalf("run is %s: %s", r.Status, r.Error)
			}
			if p := int(peak.Load()); p > conc || p < 2 {
				t.Fatalf("peak %d children at once, want 2..%d", p, conc)
			}
			if o := f.eachOutput(id, 1); o.Output.Finished != 9 {
				t.Fatalf("output %+v", o)
			}
		})
	}
}

func TestForEachFailureStopsNewLaunchesAndSkipsTheRest(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, splitWith(itemNames(4), func(step string, n int) StepResult {
		if step == "W" && n == 2 {
			return StepResult{Error: "boom"}
		}
		return answerWith("Ok")
	}))
	top, _ := forEachFlow(1)
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	r := f.status(id)
	if r.Status != RunFailed || !strings.Contains(r.Error, `step "Each" failed`) || !strings.Contains(r.Error, "boom") || !strings.Contains(r.Error, "2 later item(s) were skipped") {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"Split@:finished:Any", "Each@:failed:"})
	if kids := f.childrenOf(id); len(kids) != 2 {
		t.Fatalf("%d children, want 2 (nothing launched after the failure)", len(kids))
	}
	o := f.eachOutput(id, 1)
	if o.Output.Count != 4 || o.Output.Finished != 1 || o.Output.Failed != 1 || o.Output.Skipped != 2 {
		t.Fatalf("output = %+v", o)
	}
	var got []string
	for _, it := range o.Output.Items {
		got = append(got, it.Status)
	}
	eq(t, got, []string{"finished", "failed", "skipped", "skipped"})
}

// Running children finish when a sibling fails (D7): only new launches stop.
func TestForEachFailureLetsRunningItemsFinish(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, splitWith(itemNames(5), func(step string, n int) StepResult {
		if step == "W" && n == 1 {
			return StepResult{Error: "boom"}
		}
		time.Sleep(40 * time.Millisecond)
		return answerWith("Ok")
	}))
	top, _ := forEachFlow(2)
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFailed {
		t.Fatalf("run is %s", r.Status)
	}
	o := f.eachOutput(id, 1)
	if o.Output.Failed != 1 || o.Output.Finished < 1 || o.Output.Skipped < 1 || o.Output.Finished+o.Output.Failed+o.Output.Skipped != 5 {
		t.Fatalf("output = %+v", o)
	}
	for _, c := range f.childrenOf(id) {
		if isOpenRun(c.Status) {
			t.Fatalf("a child is still %s", c.Status)
		}
	}
}

func TestForEachEmptyListFinishesAtOnce(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, splitWith(nil, answers(nil)))
	top, _ := forEachFlow(1)
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"Split@:finished:Any", "Each@:finished:Any", "After@:finished:Any"})
	if len(f.childrenOf(id)) != 0 {
		t.Fatal("a child run was made")
	}
	if o := f.eachOutput(id, 1); o.Output.Count != 0 || len(o.Output.Items) != 0 {
		t.Fatalf("output = %+v", o)
	}
}

func TestForEachItemCap(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, splitWith(itemNames(maxForEachItems+1), answers(nil)))
	top, _ := forEachFlow(4)
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	r := f.status(id)
	if r.Status != RunFailed || !strings.Contains(r.Error, "51 items") || !strings.Contains(r.Error, "at most 50") {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	if len(f.childrenOf(id)) != 0 {
		t.Fatal("a child started before the cap was checked")
	}
	// Exactly 50 is fine.
	f2 := newNoticeFix(t, splitWith(itemNames(maxForEachItems), answers(nil)))
	id2 := f2.insertSnap(top, nil, RunPending)
	f2.run(id2)
	if r := f2.status(id2); r.Status != RunFinished {
		t.Fatalf("50 items: run is %s: %q", r.Status, r.Error)
	}
	if o := f2.eachOutput(id2, 1); o.Output.Finished != 50 {
		t.Fatalf("output finished = %d", o.Output.Finished)
	}
}

func TestForEachRespectsTheTreeCap(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, splitWith(itemNames(4), answers(nil)))
	f.eng.maxChildren = 3
	top, _ := forEachFlow(1)
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	r := f.status(id)
	if r.Status != RunFailed || !strings.Contains(r.Error, "has started 3 workflows, the most one run may") {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	if len(f.childrenOf(id)) != 0 {
		t.Fatal("a child started although the list does not fit the tree")
	}
}

func TestForEachNotAListFailsTheStep(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, splitWith(nil, answers(nil)))
	top, child := forEachFlow(1)
	forEach(&top, "Each", child, "steps.split.output.nope", map[string]string{"q": "{{item}}"}, 1)
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	r := f.status(id)
	if r.Status != RunFailed || !strings.Contains(r.Error, "steps.split.output.nope is not a list") {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"Split@:finished:Any", "Each@:failed:"})
}

// Restart in the middle of a fan-out: the item that has a run is not made
// again, the rest are, and the finished one is not run twice.
func TestForEachRestartLaunchesOnlyMissingItems(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, splitWith(itemNames(3), answers(nil)))
	top, child := forEachFlow(1)
	id := f.insertSnap(top, nil, RunRunning)
	p := f.begun(id, top, "Split", kindPrompt, 0, pgtype.UUID{})
	f.ended(p, "Any", `{"answer":"Ok","output":{"ids":["i0","i1","i2"]}}`)
	exec := f.begun(id, top, "Each", kindForEach, 1, pgtype.UUID{})
	cid, _ := newUUID()
	snap, _ := json.Marshal(child)
	if _, err := f.store.InsertChildWorkflowRun(f.ctx, sqlc.InsertChildWorkflowRunParams{ID: cid, WorkflowName: child.Name, Inputs: []byte(`{"q":"i0"}`), Snapshot: snap,
		ParentStepExecutionID: exec, ItemIndex: pgtype.Int4{Int32: 0, Valid: true}, ParentRunID: id, MaxChildren: maxTreeChildren}); err != nil {
		t.Fatal(err)
	}
	f.store.runs[cid].Status = RunFinished
	f.store.runs[cid].Output = []byte(`{"answer":"Any","output":{"note":"n-Ok"}}`)
	if err := f.eng.Begin(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.eng.Wait()
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"Split@:finished:Any", "Each@:finished:Any", "After@:finished:Any"})
	if kids := f.childrenOf(id); len(kids) != 3 {
		t.Fatalf("%d children, want 3", len(kids))
	}
	p2 := f.promptsOf("W")
	if len(p2) != 2 || !strings.Contains(p2[0], "work on i1") || !strings.Contains(p2[1], "work on i2") {
		t.Fatalf("launches after the restart: %v", p2)
	}
	if o := f.eachOutput(id, 1); o.Output.Finished != 3 {
		t.Fatalf("output %+v", o)
	}
}

func TestForEachCancelCascades(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, splitWith(itemNames(3), answers(nil)))
	f.sess.block = "W"
	top, _ := forEachFlow(2)
	id := f.insertSnap(top, nil, RunPending)
	if err := f.eng.Start(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	f.waitUntil("two items began", func() bool {
		f.sess.mu.Lock()
		defer f.sess.mu.Unlock()
		return f.sess.calls["W"] >= 2
	})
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
		t.Fatalf("%d runs, want the top and 2 children (concurrency 2)", len(f.store.runs))
	}
	for _, r := range f.store.runs {
		if r.Status != RunCancelled {
			t.Errorf("the run at depth %d is %s", r.Depth, r.Status)
		}
		for _, s := range f.store.steps[r.ID] {
			if isOpen(s.Status) {
				t.Errorf("a step of the run at depth %d is still %s", r.Depth, s.Status)
			}
		}
	}
}

// Recursion: a workflow whose for-each calls the workflow itself, so each
// level fans out over the next. The first Split lists two items, the rest none.
func TestForEachInsideACalleeRecurses(t *testing.T) {
	t.Parallel()
	var splits atomic.Int32
	f := newNoticeFix(t, func(step string, n int) StepResult {
		if step == "Split" {
			if splits.Add(1) == 1 {
				return idsResult("a", "b")
			}
			return idsResult()
		}
		return answerWith("Ok")
	})
	top := wf(flowSpec{names: []string{"Split", "Each"}, links: []string{"Split:*>Each"}, inputs: []WorkflowDeclaredInput{{Name: "q", Label: "Q"}}})
	known(&top, top)
	forEach(&top, "Each", top, "steps.split.output.ids", map[string]string{"q": "{{item}}"}, 1)
	known(&top, top)
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	if n := f.runsInTree(); n != 3 {
		t.Fatalf("%d runs, want the top and its 2 items", n)
	}
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	for _, r := range f.store.runs {
		if r.Status != RunFinished {
			t.Errorf("the run at depth %d is %s", r.Depth, r.Status)
		}
	}
}

// A for-each at the depth cap fails its branch rather than going deeper.
func TestForEachStopsAtTheDepthCap(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, func(step string, n int) StepResult {
		if step == "Split" {
			return idsResult("a")
		}
		return answerWith("Ok")
	})
	top := wf(flowSpec{names: []string{"Split", "Each"}, links: []string{"Split:*>Each"}, inputs: []WorkflowDeclaredInput{{Name: "q", Label: "Q"}}})
	known(&top, top)
	forEach(&top, "Each", top, "steps.split.output.ids", map[string]string{"q": "{{item}}"}, 1)
	known(&top, top)
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	r := f.status(id)
	if r.Status != RunFailed || !strings.Contains(r.Error, "would run 6 levels deep") {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	if n := f.runsInTree(); n != 6 {
		t.Fatalf("%d runs", n)
	}
}
