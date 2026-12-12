package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Yield outputs (IMM-3222, ADR 0006 section 3.5) over the in-memory store: each
// finished execution of a body step marked yield appends {item_index, step,
// answer, output} to the for-each's yields, by item and then seq.
// workflow_yield_db_test.go runs the main scenarios over Postgres.

// markYield marks the named steps of s yield.
func markYield(s *WorkflowRunSnapshot, names ...string) {
	for _, n := range names {
		found := false
		for i := range s.Steps {
			if s.Steps[i].Name == n {
				s.Steps[i].Yield, found = true, true
			}
		}
		if !found {
			panic("no step " + n)
		}
	}
}

// yieldFlow is bodyFlow with the named body steps marked yield.
func yieldFlow(concurrency int, yielding ...string) WorkflowRunSnapshot {
	top := wf(flowSpec{names: []string{"Split", "Each", "After"}, links: []string{"Split:*>Each", "Each:*>After"}})
	body := wf(flowSpec{names: []string{"B1", "B2"}, links: []string{"B1:*>B2"}})
	markYield(&body, yielding...)
	withBody(&top, "Each", body, "steps.split.output.ids", concurrency)
	return top
}

// yieldTrail is each entry as index:step:answer.
func yieldTrail(ys []eachYield) []string {
	out := []string{}
	for _, y := range ys {
		out = append(out, fmt.Sprintf("%d:%s:%s", y.ItemIndex, y.Step, y.Answer))
	}
	return out
}

// Two yielding steps: every item gives one entry per step, ordered by item and
// then seq whatever order the items ran in, and After reads the list.
func TestYieldTwoStepsInItemOrder(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, splitWith([]string{"a", "b", "c"}, func(step string, n int) StepResult {
		return answerWith(step)
	}))
	top := yieldFlow(2, "B1", "B2")
	for i := range top.Steps {
		if top.Steps[i].Name == "After" {
			top.Steps[i].Prompt = "{{steps.each.output.count}} done, first {{steps.each.output.yields}}"
		}
	}
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	o := f.eachOutput(id, 1).Output
	eq(t, yieldTrail(o.Yields), []string{"0:b1:Any", "0:b2:Any", "1:b1:Any", "1:b2:Any", "2:b1:Any", "2:b2:Any"})
	if o.Count != 3 || o.Finished != 3 || o.Truncated || len(o.Items) != 0 {
		t.Fatalf("output = %+v", o)
	}
	for _, y := range o.Yields {
		if want := `{"note":"n-B` + y.Step[1:] + `"}`; string(y.Output) != want {
			t.Errorf("yield %+v: output %s, want %s", y, y.Output, want)
		}
	}
	p := f.promptsOf("After")
	if len(p) != 1 || !strings.Contains(p[0], "3 done") || !strings.Contains(p[0], `"step":"b2"`) {
		t.Fatalf("After's prompt = %q", p)
	}
}

// Only the marked step yields: B2 alone gives one entry per item.
func TestYieldOnlyMarkedSteps(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, splitWith([]string{"a", "b"}, answers(nil)))
	id := f.insertSnap(yieldFlow(1, "B2"), nil, RunPending)
	f.run(id)
	eq(t, yieldTrail(f.eachOutput(id, 1).Output.Yields), []string{"0:b2:Any", "1:b2:Any"})
}

// A yielding step inside a Repeat yields once per round, with that round's
// answer.
func TestYieldInARepeat(t *testing.T) {
	t.Parallel()
	var rounds atomic.Int32
	f := newNoticeFix(t, splitWith(itemNames(2), func(step string, n int) StepResult {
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
	markYield(&body, "Loop")
	withBody(&top, "Each", body, "steps.split.output.ids", 1)
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	eq(t, yieldTrail(f.eachOutput(id, 1).Output.Yields), []string{"0:loop:Again", "0:loop:Again", "0:loop:Done", "1:loop:Again", "1:loop:Again", "1:loop:Done"})
}

// A failed item keeps what it yielded before it stopped; the skipped items
// yield nothing, and the failed step stores the yields with its error.
func TestYieldFailedItemKeepsEarlierEntries(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, splitWith(itemNames(4), func(step string, n int) StepResult {
		if step == "B2" && n == 2 {
			return StepResult{Error: "boom"}
		}
		return answerWith("Ok")
	}))
	id := f.insertSnap(yieldFlow(1, "B1", "B2"), nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFailed || !strings.Contains(r.Error, "boom") {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"Split@:finished:Any", "Each@:failed:"})
	o := f.eachOutput(id, 1).Output
	eq(t, yieldTrail(o.Yields), []string{"0:b1:Any", "0:b2:Any", "1:b1:Any"})
	if o.Count != 4 || o.Finished != 1 || o.Failed != 1 || o.Skipped != 2 {
		t.Fatalf("output = %+v", o)
	}
}

// A nested for-each may yield: its entry's output is the inner for-each's own
// {yields, count, ...}, whose entries are the inner body's.
func TestYieldNestedForEach(t *testing.T) {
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
	leaf := wf(flowSpec{names: []string{"Leaf"}})
	markYield(&leaf, "Leaf")
	withBody(&outer, "Inner", leaf, "steps.sub.output.ids", 2)
	markYield(&outer, "Inner")
	withBody(&top, "Each", outer, "steps.split.output.ids", 2)
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	ys := f.eachOutput(id, 1).Output.Yields
	eq(t, yieldTrail(ys), []string{"0:inner:Any", "1:inner:Any"})
	for _, y := range ys {
		var inner struct {
			Yields []eachYield
			Count  int
		}
		if err := json.Unmarshal(y.Output, &inner); err != nil {
			t.Fatal(err)
		}
		if inner.Count != 3 {
			t.Errorf("inner count %d", inner.Count)
		}
		eq(t, yieldTrail(inner.Yields), []string{"0:leaf:Any", "1:leaf:Any", "2:leaf:Any"})
	}
}

// A parallel group's join may yield: one entry per item when the join
// releases.
func TestYieldJoin(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, splitWith([]string{"a", "b"}, answers(nil)))
	top := wf(flowSpec{names: []string{"Split", "Each"}, links: []string{"Split:*>Each"}})
	body := wf(flowSpec{names: []string{"A", "B", "C", "J"}, kinds: map[string]string{"J": kindJoin}, links: []string{"A:*>B", "A:*>C", "B:*>J", "C:*>J"}})
	markYield(&body, "J")
	withBody(&top, "Each", body, "steps.split.output.ids", 1)
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	eq(t, yieldTrail(f.eachOutput(id, 1).Output.Yields), []string{"0:j:Any", "1:j:Any"})
}

// Over the output cap the entries keep their item, step and answer, lose their
// outputs, and truncated is set; the run still finishes.
func TestYieldTruncatedOverTheCap(t *testing.T) {
	t.Parallel()
	big := strings.Repeat("x", 30000)
	f := newNoticeFix(t, splitWith(itemNames(3), func(step string, n int) StepResult {
		b, _ := json.Marshal(map[string]any{"answer": "Ok", "output": map[string]any{"text": big}})
		return StepResult{Succeeded: true, Output: b}
	}))
	id := f.insertSnap(yieldFlow(1, "B1"), nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	o := f.eachOutput(id, 1).Output
	if !o.Truncated || o.Count != 3 || o.Finished != 3 {
		t.Fatalf("output = %+v, want truncated", o)
	}
	eq(t, yieldTrail(o.Yields), []string{"0:b1:Any", "1:b1:Any", "2:b1:Any"})
	for _, y := range o.Yields {
		if len(y.Output) != 0 {
			t.Errorf("yield %d kept its output", y.ItemIndex)
		}
	}
}

// A restart mid fan-out: the entries a finished item yielded before the stop
// are read back from its rows, and the rest come from the items run after.
func TestYieldRestartReadsEarlierEntries(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, splitWith(itemNames(3), answers(nil)))
	top := yieldFlow(1, "B1")
	id := f.insertSnap(top, nil, RunRunning)
	p := f.begun(id, top, "Split", kindPrompt, 0, pgtype.UUID{})
	f.ended(p, "Any", `{"answer":"Ok","output":{"ids":["i0","i1","i2"]}}`)
	exec := f.begun(id, top, "Each", kindForEach, 1, pgtype.UUID{})
	body := WorkflowRunSnapshot{WorkflowID: top.WorkflowID, Name: top.Name, Inputs: top.Inputs, Steps: top.Steps[1].Body.Steps, Links: top.Steps[1].Body.Links}
	snap, _ := json.Marshal(body)
	cid, _ := newUUID()
	if _, err := f.store.InsertChildWorkflowRun(f.ctx, sqlc.InsertChildWorkflowRunParams{ID: cid, WorkflowName: "flow › Each", Inputs: []byte(`{}`), Snapshot: snap,
		ParentStepExecutionID: exec, ItemIndex: pgtype.Int4{Int32: 0, Valid: true}, ParentRunID: id, MaxChildren: maxTreeChildren, Item: []byte(`"i0"`)}); err != nil {
		t.Fatal(err)
	}
	b1 := f.begun(cid, body, "B1", kindPrompt, 0, pgtype.UUID{})
	f.ended(b1, "Before", `{"answer":"Before","output":{"note":"before the restart"}}`)
	b2 := f.begun(cid, body, "B2", kindPrompt, 1, pgtype.UUID{})
	f.ended(b2, "Any", `{"answer":"Ok","output":{}}`)
	f.store.runs[cid].Status = RunFinished
	if err := f.eng.Begin(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.eng.Wait()
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	if n := len(f.promptsOf("B1")); n != 2 {
		t.Fatalf("B1 ran %d times after the restart, want 2", n)
	}
	ys := f.eachOutput(id, 1).Output.Yields
	eq(t, yieldTrail(ys), []string{"0:b1:Before", "1:b1:Any", "2:b1:Any"})
	if string(ys[0].Output) != `{"note":"before the restart"}` {
		t.Fatalf("item 0's entry = %s", ys[0].Output)
	}
}

// The call form keeps its items and has no yields: the full stored output,
// its items with their runs, answers and outputs and the counts (IMM-3241).
func TestYieldCallFormKeepsItems(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, splitWith([]string{"a", "b"}, answers(nil)))
	top, _ := forEachFlow(1)
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	kids := f.itemsOf(id)
	if len(kids) != 2 {
		t.Fatalf("%d children", len(kids))
	}
	want := fmt.Sprintf(`{"answer":"Any","output":{"count":2,"failed":0,"finished":2,"items":[`+
		`{"index":0,"run_id":%q,"status":"finished","answer":"Any","output":{"note":"n-Ok"}},`+
		`{"index":1,"run_id":%q,"status":"finished","answer":"Any","output":{"note":"n-Ok"}}],"skipped":0}}`,
		uuidString(kids[0].ID), uuidString(kids[1].ID))
	f.store.mu.Lock()
	got := string(f.store.steps[id][1].Output)
	f.store.mu.Unlock()
	if got != want {
		t.Fatalf("output\n got %s\nwant %s", got, want)
	}
}

// An empty list finishes the body for-each at once with no yields.
func TestYieldEmptyList(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, splitWith([]string{}, answers(nil)))
	id := f.insertSnap(yieldFlow(1, "B1"), nil, RunPending)
	f.run(id)
	o := f.eachOutput(id, 1).Output
	if o.Yields == nil || len(o.Yields) != 0 || o.Count != 0 || len(o.Items) != 0 {
		t.Fatalf("output = %+v", o)
	}
}
