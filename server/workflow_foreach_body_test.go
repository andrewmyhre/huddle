package server

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// For-each bodies (IMM-3220, ADR 0006 section 3.3) over the in-memory store:
// each item runs the body as a child run of the same workflow, with the call
// form's fan-out, D7, cancel, restart and caps. workflow_foreach_body_db_test.go
// runs the main scenarios over Postgres.

// withBody makes the named step of s a for-each over list whose body is the
// steps and links of body.
func withBody(s *WorkflowRunSnapshot, step string, body WorkflowRunSnapshot, list string, concurrency int) {
	for i := range s.Steps {
		if s.Steps[i].Name == step {
			st := &s.Steps[i]
			st.Kind, st.ListPath, st.Concurrency = kindForEach, list, concurrency
			st.Body = &RunSnapshotBody{Steps: body.Steps, Links: body.Links}
			return
		}
	}
	panic("no step " + step)
}

// bodyFlow is Split, then Each (a for-each over Split's ids whose body is B1
// then B2), then After. The workflow declares the input repo.
func bodyFlow(concurrency int) WorkflowRunSnapshot {
	top := wf(flowSpec{names: []string{"Split", "Each", "After"}, links: []string{"Split:*>Each", "Each:*>After"},
		inputs: []WorkflowDeclaredInput{{Name: "repo", Label: "Repo"}}})
	withBody(&top, "Each", wf(flowSpec{names: []string{"B1", "B2"}, links: []string{"B1:*>B2"}}), "steps.split.output.ids", concurrency)
	return top
}

// itemsOf are the run's children by item index.
func (f *noticeFix) itemsOf(parent pgtype.UUID) []sqlc.WorkflowRun {
	kids := f.childrenOf(parent)
	sort.Slice(kids, func(i, j int) bool { return kids[i].ItemIndex.Int32 < kids[j].ItemIndex.Int32 })
	return kids
}

// peakOf counts how many sessions of step run at once.
func peakOf(step string, cur, peak *atomic.Int32, then func(string, int) StepResult) func(string, int) StepResult {
	return func(s string, n int) StepResult {
		if s != step {
			return then(s, n)
		}
		c := cur.Add(1)
		for {
			p := peak.Load()
			if c <= p || peak.CompareAndSwap(p, c) {
				break
			}
		}
		time.Sleep(30 * time.Millisecond)
		cur.Add(-1)
		return then(s, n)
	}
}

func TestForEachBodyRunsAChildRunPerItem(t *testing.T) {
	t.Parallel()
	for _, conc := range []int{1, 2} {
		t.Run(fmt.Sprint(conc), func(t *testing.T) {
			t.Parallel()
			var cur, peak atomic.Int32
			f := newNoticeFix(t, splitWith([]string{"a", "b", "c"}, peakOf("B1", &cur, &peak, answers(nil))))
			top := bodyFlow(conc)
			id := f.insertSnap(top, map[string]string{"repo": "huddle"}, RunPending)
			f.run(id)
			if r := f.status(id); r.Status != RunFinished {
				t.Fatalf("run is %s: %s", r.Status, r.Error)
			}
			eq(t, f.rowsOf(id), []string{"Split@:finished:Any", "Each@:finished:Any", "After@:finished:Any"})
			if p := int(peak.Load()); p != conc {
				t.Errorf("peak %d items at once, want %d", p, conc)
			}
			kids := f.itemsOf(id)
			if len(kids) != 3 {
				t.Fatalf("%d children, want 3", len(kids))
			}
			for i, c := range kids {
				if c.Status != RunFinished || c.Depth != 1 || int(c.ItemIndex.Int32) != i {
					t.Errorf("child %d = %+v", i, c)
				}
				if want := fmt.Sprintf("%q", []string{"a", "b", "c"}[i]); string(c.Item) != want {
					t.Errorf("child %d item = %s, want %s", i, c.Item, want)
				}
				if c.WorkflowName != "flow › Each" || uuidString(c.WorkflowID) != uuidString(stepUUID(top.WorkflowID)) {
					t.Errorf("child %d workflow = %s %q", i, uuidString(c.WorkflowID), c.WorkflowName)
				}
				if got := runInputsOf(c.Inputs); got["repo"] != "huddle" || len(got) != 1 {
					t.Errorf("child %d inputs = %v, want the parent's", i, got)
				}
				var snap WorkflowRunSnapshot
				if err := json.Unmarshal(c.Snapshot, &snap); err != nil {
					t.Fatal(err)
				}
				if snap.Name != "flow" || snap.WorkflowID != top.WorkflowID || len(snap.Inputs) != 1 || len(snap.Steps) != 2 || snap.Steps[0].Name != "B1" || len(snap.Links) != 1 || snap.Called != nil {
					t.Errorf("child %d snapshot = %+v", i, snap)
				}
				eq(t, f.rowsOf(c.ID), []string{"B1@:finished:Any", "B2@:finished:Any"})
			}
			// A body's result is its yields, not items (IMM-3222): with no
			// yielding step there are none, which is allowed.
			o := f.eachOutput(id, 1)
			if o.Output.Count != 3 || o.Output.Finished != 3 || len(o.Output.Items) != 0 || o.Output.Yields == nil || len(o.Output.Yields) != 0 {
				t.Fatalf("output = %+v", o)
			}
			if got := f.eng.tree.held(id); got != 0 {
				t.Fatalf("%d session slots held", got)
			}
		})
	}
}

// D7: a failed item stops new launches, the rest are skipped, and the step
// fails with every item's result.
func TestForEachBodyFailureSkipsTheRest(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, splitWith(itemNames(4), func(step string, n int) StepResult {
		if step == "B2" && n == 2 {
			return StepResult{Error: "boom"}
		}
		return answerWith("Ok")
	}))
	id := f.insertSnap(bodyFlow(1), nil, RunPending)
	f.run(id)
	r := f.status(id)
	if r.Status != RunFailed || !strings.Contains(r.Error, `step "Each" failed`) || !strings.Contains(r.Error, "boom") || !strings.Contains(r.Error, "2 later item(s) were skipped") {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"Split@:finished:Any", "Each@:failed:"})
	kids := f.itemsOf(id)
	if len(kids) != 2 || kids[0].Status != RunFinished || kids[1].Status != RunFailed {
		t.Fatalf("children = %+v, want item 0 finished and item 1 failed only", kids)
	}
	eq(t, f.rowsOf(kids[1].ID), []string{"B1@:finished:Any", "B2@:failed:"})
	// The counts are over items, as the call form's (IMM-3222).
	if o := f.eachOutput(id, 1).Output; o.Count != 4 || o.Finished != 1 || o.Failed != 1 || o.Skipped != 2 {
		t.Fatalf("output = %+v", o)
	}
}

func TestForEachBodyCancelCascades(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, splitWith(itemNames(3), answers(nil)))
	f.sess.block = "B1"
	id := f.insertSnap(bodyFlow(2), nil, RunPending)
	if err := f.eng.Start(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	f.waitUntil("two items began", func() bool {
		f.sess.mu.Lock()
		defer f.sess.mu.Unlock()
		return f.sess.calls["B1"] >= 2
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
		t.Fatalf("%d runs, want the top and 2 items (concurrency 2)", len(f.store.runs))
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

// A restart mid fan-out: a finished item is not run again, an item whose run
// was made but never walked is walked, and the missing one is made.
func TestForEachBodyRestartResumes(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, splitWith(itemNames(3), answers(nil)))
	top := bodyFlow(1)
	id := f.insertSnap(top, map[string]string{"repo": "huddle"}, RunRunning)
	p := f.begun(id, top, "Split", kindPrompt, 0, pgtype.UUID{})
	f.ended(p, "Any", `{"answer":"Ok","output":{"ids":["i0","i1","i2"]}}`)
	exec := f.begun(id, top, "Each", kindForEach, 1, pgtype.UUID{})
	body := WorkflowRunSnapshot{WorkflowID: top.WorkflowID, Name: top.Name, Inputs: top.Inputs, Steps: top.Steps[1].Body.Steps, Links: top.Steps[1].Body.Links}
	snap, _ := json.Marshal(body)
	for i, status := range []string{RunFinished, RunPending} {
		cid, _ := newUUID()
		if _, err := f.store.InsertChildWorkflowRun(f.ctx, sqlc.InsertChildWorkflowRunParams{ID: cid, WorkflowName: "flow › Each", Inputs: []byte(`{"repo":"huddle"}`), Snapshot: snap,
			ParentStepExecutionID: exec, ItemIndex: pgtype.Int4{Int32: int32(i), Valid: true}, ParentRunID: id, MaxChildren: maxTreeChildren, Item: []byte(fmt.Sprintf(`"i%d"`, i))}); err != nil {
			t.Fatal(err)
		}
		f.store.runs[cid].Status = status
		if status == RunFinished {
			f.store.runs[cid].Output = []byte(`{"answer":"Any","output":{"note":"n-Ok"}}`)
		}
	}
	if err := f.eng.Begin(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.eng.Wait()
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"Split@:finished:Any", "Each@:finished:Any", "After@:finished:Any"})
	kids := f.itemsOf(id)
	if len(kids) != 3 || string(kids[2].Item) != `"i2"` {
		t.Fatalf("children = %+v, want 3 with the last item i2", kids)
	}
	if n := len(f.promptsOf("B1")); n != 2 {
		t.Fatalf("B1 ran %d times after the restart, want 2 (items 1 and 2)", n)
	}
	if o := f.eachOutput(id, 1); o.Output.Finished != 3 {
		t.Fatalf("output %+v", o)
	}
}

// A body holding a for-each with a body: each outer item's run fans out again,
// one level deeper.
func TestForEachNestedBody(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, func(step string, n int) StepResult {
		switch step {
		case "Split":
			return idsResult("a", "b")
		case "Sub":
			return idsResult("x", "y", "z")
		}
		return answerWith("Ok")
	})
	top := wf(flowSpec{names: []string{"Split", "Each"}, links: []string{"Split:*>Each"}})
	outer := wf(flowSpec{names: []string{"Sub", "Inner"}, links: []string{"Sub:*>Inner"}})
	withBody(&outer, "Inner", wf(flowSpec{names: []string{"Leaf"}}), "steps.sub.output.ids", 2)
	withBody(&top, "Each", outer, "steps.split.output.ids", 2)
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	if n := f.runsInTree(); n != 1+2+6 {
		t.Fatalf("%d runs, want the top, 2 outer items and 6 inner items", n)
	}
	for _, c := range f.itemsOf(id) {
		if c.Status != RunFinished || c.WorkflowName != "flow › Each" {
			t.Errorf("outer item = %+v", c)
		}
		inner := f.itemsOf(c.ID)
		if len(inner) != 3 {
			t.Fatalf("%d inner items", len(inner))
		}
		for i, g := range inner {
			if g.Status != RunFinished || g.Depth != 2 || g.WorkflowName != "flow › Each › Inner" || string(g.Item) != fmt.Sprintf("%q", []string{"x", "y", "z"}[i]) || g.RootRunID != id {
				t.Errorf("inner item %d = %+v", i, g)
			}
		}
	}
	if n := len(f.promptsOf("Leaf")); n != 6 {
		t.Fatalf("Leaf ran %d times", n)
	}
}

// A Workflow step in a body calls through the top run's called map (D6), and
// the body run's inputs are the parent's, so the mapping reads them.
func TestForEachBodyWithASubWorkflowStep(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, splitWith([]string{"a", "b"}, answers(nil)))
	callee := wf(flowSpec{names: []string{"W"}, prompts: map[string]string{"W": "work on {{q}}"}, inputs: []WorkflowDeclaredInput{{Name: "q", Label: "Q", Required: true}}})
	top := wf(flowSpec{names: []string{"Split", "Each"}, links: []string{"Split:*>Each"}, inputs: []WorkflowDeclaredInput{{Name: "repo", Label: "Repo"}}})
	body := wf(flowSpec{names: []string{"Call"}})
	known(&top, callee)
	call(&top, &body, "Call", callee, map[string]string{"q": "{{repo}}"})
	markYield(&body, "Call")
	withBody(&top, "Each", body, "steps.split.output.ids", 1)
	id := f.insertSnap(top, map[string]string{"repo": "huddle"}, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	if n := f.runsInTree(); n != 5 {
		t.Fatalf("%d runs, want the top, 2 items and their 2 calls", n)
	}
	p := f.promptsOf("W")
	if len(p) != 2 || !strings.Contains(p[0], "work on huddle") {
		t.Fatalf("prompts %v", p)
	}
	for _, c := range f.itemsOf(id) {
		calls := f.childrenOf(c.ID)
		if len(calls) != 1 || calls[0].Depth != 2 || calls[0].WorkflowName != callee.Name || calls[0].Item != nil {
			t.Errorf("the item's call = %+v", calls)
		}
	}
	// The yielding Workflow step collects the callee's output (IMM-3222).
	ys := f.eachOutput(id, 1).Output.Yields
	if len(ys) != 2 {
		t.Fatalf("yields = %+v", ys)
	}
	for i, y := range ys {
		if y.ItemIndex != i || y.Step != "call" || !strings.Contains(string(y.Output), "n-Ok") {
			t.Errorf("yield %d = %+v, want the callee's output", i, y)
		}
	}
}

// A body costs a depth level per item (ADR 0006 section 3.9): a workflow whose
// body calls the workflow again spends two levels a round and stops at the cap,
// and a body for-each in a run at the cap fails without a child.
func TestForEachBodyDepth(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, splitWith([]string{"a"}, answers(nil)))
	top := wf(flowSpec{names: []string{"Split", "Each"}, links: []string{"Split:*>Each"}})
	body := wf(flowSpec{names: []string{"Again"}})
	call(&top, &body, "Again", top, nil)
	withBody(&top, "Each", body, "steps.split.output.ids", 1)
	known(&top, top)
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	r := f.status(id)
	if r.Status != RunFailed || !strings.Contains(r.Error, "would run 6 levels deep") {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	// Depths 0 (top), 1 (item), 2 (call), 3 (item), 4 (call), 5 (item).
	if n := f.runsInTree(); n != 6 {
		t.Fatalf("%d runs, want 6", n)
	}

	f2 := newNoticeFix(t, splitWith([]string{"a"}, answers(nil)))
	id2 := f2.insertSnap(bodyFlow(1), nil, RunPending)
	f2.store.runs[id2].Depth = maxRunDepth
	f2.run(id2)
	r2 := f2.status(id2)
	if r2.Status != RunFailed || !strings.Contains(r2.Error, `the body of step "Each" would run 6 levels deep`) {
		t.Fatalf("run at the cap is %s: %q", r2.Status, r2.Error)
	}
	if len(f2.childrenOf(id2)) != 0 {
		t.Fatal("a child was made past the depth cap")
	}
}

// The tree's child cap counts body items, checked before any child starts.
func TestForEachBodyRespectsTheTreeCap(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, splitWith(itemNames(4), answers(nil)))
	f.eng.maxChildren = 3
	id := f.insertSnap(bodyFlow(1), nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFailed || !strings.Contains(r.Error, "has started 3 workflows, the most one run may") {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	if len(f.childrenOf(id)) != 0 {
		t.Fatal("a child started although the list does not fit the tree")
	}
}

// Each item run has its own execution limit (ADR 0006 section 3.3): a body
// step that runs three times per item does so in every item.
func TestForEachBodyExecutionLimitIsPerItem(t *testing.T) {
	t.Parallel()
	var rounds atomic.Int32
	f := newNoticeFix(t, splitWith(itemNames(2), func(step string, n int) StepResult {
		// Again, Again, Done in each item.
		if step == "Loop" {
			if rounds.Add(1)%3 == 0 {
				return answerWith("Done")
			}
			return answerWith("Again")
		}
		return answerWith("Ok")
	}))
	top := wf(flowSpec{names: []string{"Split", "Each"}, links: []string{"Split:*>Each"}})
	body := wf(flowSpec{names: []string{"Loop"}, answers: map[string][]string{"Loop": {"Again", "Done"}}, links: []string{"Loop:Again>Loop", "Loop:Done>END"}})
	withBody(&top, "Each", body, "steps.split.output.ids", 1)
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	for _, c := range f.itemsOf(id) {
		eq(t, f.rowsOf(c.ID), []string{"Loop@:finished:Again", "Loop@:finished:Again", "Loop@:finished:Done"})
	}
}

// The call form is unchanged: its children are the callee's runs, named after
// it, with no item.
func TestForEachCallFormChildrenHaveNoItem(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, splitWith([]string{"a", "b"}, answers(nil)))
	top, child := forEachFlow(1)
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	for _, c := range f.itemsOf(id) {
		if c.Item != nil || c.WorkflowName != child.Name || uuidString(c.WorkflowID) != uuidString(stepUUID(child.WorkflowID)) {
			t.Errorf("call-form child = %+v", c)
		}
	}
}

// The run read labels a body child with its item, cut to 500 characters.
func TestChildItemLabel(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("é", 600)
	for _, c := range []struct {
		raw  string
		want *string
	}{
		{"", nil},
		{`"plain"`, ptr("plain")},
		{`{"b": 2, "a": "x"}`, ptr(`{"a":"x","b":2}`)},
		{`42`, ptr("42")},
		{`"` + long + `"`, ptr(strings.Repeat("é", maxChildItemLabel))},
	} {
		got := childItemLabel([]byte(c.raw))
		if (got == nil) != (c.want == nil) || (got != nil && *got != *c.want) {
			t.Errorf("childItemLabel(%.40s) = %v, want %v", c.raw, got, c.want)
		}
	}
	d := runDetailOut(runRow{Children: []sqlc.ListChildWorkflowRunsRow{{Item: []byte(`"a"`)}, {}}})
	if d.Children[0].Item == nil || *d.Children[0].Item != "a" || d.Children[1].Item != nil {
		t.Errorf("children = %+v", d.Children)
	}
	if raw, _ := json.Marshal(d.Children[1]); strings.Contains(string(raw), `"item"`) {
		t.Errorf("a call's child carries an item key: %s", raw)
	}
}
