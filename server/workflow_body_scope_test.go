package server

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// Body template scope (IMM-3221, ADR 0006 section 3.4) over the in-memory
// store: the item in every template of a body, the outer scope frozen when the
// for-each starts, a body's own step names hiding outer ones, nesting, the cap
// and restart. workflow_body_scope_db_test.go runs the main scenario over
// Postgres.

// issuesResult is a Split answer with a title and a list of issue objects,
// each with an id and a list of parts.
func issuesResult() StepResult {
	b, _ := json.Marshal(map[string]any{"answer": "Ok", "output": map[string]any{
		"title":  "T",
		"issues": []any{map[string]any{"id": "a", "parts": []string{"p1", "p2"}}, map[string]any{"id": "b", "parts": []string{"p3"}}},
	}})
	return StepResult{Succeeded: true, Output: b}
}

// scopeOfExec is the frozen scope stored on execution seq of the run.
func (f *noticeFix) scopeOfExec(run pgtype.UUID, seq int) map[string]json.RawMessage {
	f.t.Helper()
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	raw := f.store.steps[run][seq].Scope
	if raw == nil {
		return nil
	}
	out := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &out); err != nil {
		f.t.Fatalf("scope %s: %v", raw, err)
	}
	return out
}

// headsOf is the prompt text of each launch of the step, without the context
// and instructions buildStepPrompt adds after it.
func (f *noticeFix) headsOf(step string) []string {
	var out []string
	for _, p := range f.promptsOf(step) {
		head, _, _ := strings.Cut(p, "\n\n")
		out = append(out, head)
	}
	return out
}

func scopeKeys(m map[string]json.RawMessage) []string {
	out := []string{}
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// The item, its index, the parent's inputs and outer step outputs in a body's
// prompts; a parent input named item is hidden by the item inside the body
// only; the body reads its own earlier steps; and the for-each stores what it
// froze.
func TestBodyScopeItemAndOuterOutputsInPrompts(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, func(step string, n int) StepResult {
		if step == "Split" {
			return issuesResult()
		}
		return answerWith("Ok")
	})
	top := wf(flowSpec{names: []string{"Split", "Each", "After"}, links: []string{"Split:*>Each", "Each:*>After"},
		prompts: map[string]string{"After": "top item=[{{item}}] index=[{{item_index}}] path=[{{item.id}}]"},
		inputs:  []WorkflowDeclaredInput{{Name: "repo", Label: "Repo"}, {Name: "item", Label: "Item"}}})
	withBody(&top, "Each", wf(flowSpec{names: []string{"B1", "B2"}, links: []string{"B1:*>B2"}, prompts: map[string]string{
		"B1": "Do {{item.id}} #{{item_index}} of {{steps.split.output.title}} in {{repo}}; whole={{item}}; parts={{ item.parts }}; ghost=[{{item.nope}}]",
		"B2": "after {{steps.b1.output.note}} / {{steps.split.answer}}",
	}}), "steps.split.output.issues", 1)
	id := f.insertSnap(top, map[string]string{"repo": "huddle", "item": "INPUT"}, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	eq(t, f.headsOf("B1"), []string{
		`Do a #0 of T in huddle; whole={"id":"a","parts":["p1","p2"]}; parts=["p1","p2"]; ghost=[]`,
		`Do b #1 of T in huddle; whole={"id":"b","parts":["p3"]}; parts=["p3"]; ghost=[]`,
	})
	eq(t, f.headsOf("B2"), []string{"after n-Ok / Ok", "after n-Ok / Ok"})
	// Outside the body the input named item is the input, and item paths are left as written.
	eq(t, f.headsOf("After"), []string{"top item=[INPUT] index=[{{item_index}}] path=[{{item.id}}]"})
	// The for-each froze only the outer step its body reads, as stored.
	sc := f.scopeOfExec(id, 1)
	eq(t, scopeKeys(sc), []string{"split"})
	if !strings.Contains(string(sc["split"]), `"title":"T"`) {
		t.Fatalf("frozen split = %s", sc["split"])
	}
}

// A Workflow step's input map, a gate's message and shown outputs, and a
// nested for-each over item.parts: the item and the outer scope reach each, a
// nested body inherits the frozen scope with its parent body's outputs merged
// in, and its own item hides the outer one.
func TestBodyScopeInputMapGateAndNestedListPath(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, func(step string, n int) StepResult {
		if step == "Split" {
			return issuesResult()
		}
		return answerWith("Ok")
	})
	f.eng.gatePollOverride = 20 * time.Millisecond
	callee := wf(flowSpec{names: []string{"W"}, prompts: map[string]string{"W": "work on {{q}}"},
		inputs: []WorkflowDeclaredInput{{Name: "q", Label: "Q", Required: true}}})
	top := wf(flowSpec{names: []string{"Split", "Each"}, links: []string{"Split:*>Each"}})
	known(&top, callee)
	body := wf(flowSpec{names: []string{"Pre", "Call", "G", "Inner"}, links: []string{"Pre:*>Call", "Call:*>G", "G:Go>Inner"},
		kinds:   map[string]string{"G": kindApproval},
		answers: map[string][]string{"G": {"Go"}},
		prompts: map[string]string{
			"Pre": "pre {{item.id}}",
			"G":   "Approve {{item.id}} #{{item_index}} of {{steps.split.output.title}}?",
		}})
	call(&top, &body, "Call", callee, map[string]string{"q": "{{item.id}}-{{item_index}}-{{steps.split.output.title}}"})
	for i := range body.Steps {
		if body.Steps[i].Name == "G" {
			body.Steps[i].ShowOutputs = []string{"steps.split.output.title", "steps.pre.output.note"}
		}
	}
	withBody(&body, "Inner", wf(flowSpec{names: []string{"Leaf"}, prompts: map[string]string{
		"Leaf": "leaf {{item}} #{{item_index}} of {{steps.split.output.title}} after {{steps.pre.output.note}}",
	}}), "item.parts", 1)
	withBody(&top, "Each", body, "steps.split.output.issues", 1)
	id := f.insertSnap(top, nil, RunPending)
	if err := f.eng.Start(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	// Each item waits at its gate in turn (concurrency 1).
	for i, want := range []string{"Approve a #0 of T?", "Approve b #1 of T?"} {
		var item pgtype.UUID
		waitUntil(t, "a gate in item", func() bool {
			kids := f.itemsOf(id)
			if len(kids) <= i {
				return false
			}
			item = kids[i].ID
			for _, r := range f.rowsOf(item) {
				if r == "G@:waiting:" {
					return true
				}
			}
			return false
		})
		f.store.mu.Lock()
		var req gateRequest
		for _, r := range f.store.steps[item] {
			if r.StepName == "G" {
				_ = json.Unmarshal(r.Request, &req)
			}
		}
		f.store.mu.Unlock()
		if req.Message != want || len(req.Outputs) != 2 || string(req.Outputs[0].Value) != `"T"` || string(req.Outputs[1].Value) != `"n-Ok"` {
			t.Fatalf("item %d gate request = %+v", i, req)
		}
		if !f.answerGate(item, f.snapshotOf(item), "G", "Go", "", nil) {
			t.Fatal("the answer did not win")
		}
	}
	f.eng.Wait()
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	eq(t, f.headsOf("W"), []string{"work on a-0-T", "work on b-1-T"})
	eq(t, f.headsOf("Leaf"), []string{
		"leaf p1 #0 of T after n-Ok", "leaf p2 #1 of T after n-Ok", "leaf p3 #0 of T after n-Ok",
	})
	// The outer for-each froze split only: pre is the body's own step. Each
	// item's Inner froze split (inherited) and pre (its parent body's).
	eq(t, scopeKeys(f.scopeOfExec(id, 1)), []string{"split"})
	for _, c := range f.itemsOf(id) {
		eq(t, scopeKeys(f.scopeOfExec(c.ID, 3)), []string{"pre", "split"})
	}
}

// A step name used inside and outside a body: inside, the body's own step
// hides the outer one even before it runs; outside, the body's is invisible.
func TestBodyScopeSameNamedStepInsideAndOutside(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, splitWith([]string{"x"}, answers(map[string][]string{"Review": {"Outer", "Inner"}})))
	top := wf(flowSpec{names: []string{"Split", "Review", "Each", "After"}, links: []string{"Split:*>Review", "Review:*>Each", "Each:*>After"},
		prompts: map[string]string{"After": "after [{{steps.review.output.note}}]"}})
	withBody(&top, "Each", wf(flowSpec{names: []string{"First", "Review", "Use"}, links: []string{"First:*>Review", "Review:*>Use"}, prompts: map[string]string{
		"First": "first [{{steps.review.output.note}}] [{{steps.split.answer}}]",
		"Use":   "use [{{steps.review.output.note}}]",
	}}), "steps.split.output.ids", 1)
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	eq(t, f.headsOf("First"), []string{"first [] [Ok]"})
	eq(t, f.headsOf("Use"), []string{"use [n-Inner]"})
	eq(t, f.headsOf("After"), []string{"after [n-Outer]"})
	eq(t, scopeKeys(f.scopeOfExec(id, 2)), []string{"split"})
}

// Over 256 KiB of frozen outputs the for-each fails before any child starts.
func TestBodyScopeOverTheCapFailsTheStep(t *testing.T) {
	t.Parallel()
	big := strings.Repeat("x", 60*1024)
	f := newNoticeFix(t, func(step string, n int) StepResult {
		if step == "Split" {
			return idsResult("a")
		}
		b, _ := json.Marshal(map[string]any{"answer": "Ok", "output": map[string]any{"blob": big}})
		return StepResult{Succeeded: true, Output: b}
	})
	names := []string{"Split", "S1", "S2", "S3", "S4", "S5", "Each"}
	var links []string
	for i := 1; i < len(names); i++ {
		links = append(links, names[i-1]+":*>"+names[i])
	}
	top := wf(flowSpec{names: names, links: links})
	withBody(&top, "Each", wf(flowSpec{names: []string{"B"}, prompts: map[string]string{
		"B": "{{steps.s1.output.blob}}{{steps.s2.output.blob}}{{steps.s3.output.blob}}{{steps.s4.output.blob}}{{steps.s5.output.blob}}",
	}}), "steps.split.output.ids", 1)
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	r := f.status(id)
	if r.Status != RunFailed || !strings.Contains(r.Error, "KiB a for-each body may carry in") {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	if n := len(f.childrenOf(id)); n != 0 {
		t.Fatalf("%d children, want none", n)
	}
	if rows := f.rowsOf(id); rows[len(rows)-1] != "Each@:failed:" {
		t.Fatalf("rows %v", rows)
	}
}

// After a restart the item runs read the scope the for-each stored, not one
// worked out again from the outer executions.
func TestBodyScopeRestartReadsTheFrozenScope(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	top := wf(flowSpec{names: []string{"Split", "Each"}, links: []string{"Split:*>Each"}})
	withBody(&top, "Each", wf(flowSpec{names: []string{"B"}, prompts: map[string]string{"B": "{{item}} of {{steps.split.output.title}}"}}), "steps.split.output.ids", 1)
	id := f.insertSnap(top, nil, RunRunning)
	p := f.begun(id, top, "Split", kindPrompt, 0, pgtype.UUID{})
	f.ended(p, "Any", `{"answer":"Ok","output":{"title":"LIVE","ids":["i0","i1"]}}`)
	f.begun(id, top, "Each", kindForEach, 1, pgtype.UUID{})
	f.store.mu.Lock()
	f.store.steps[id][1].Scope = []byte(`{"split":{"answer":"Ok","output":{"title":"FROZEN"}}}`)
	f.store.mu.Unlock()
	if err := f.eng.Begin(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.eng.Wait()
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	eq(t, f.headsOf("B"), []string{"i0 of FROZEN", "i1 of FROZEN"})
	// The stored scope is kept as it was.
	if sc := f.scopeOfExec(id, 1); !strings.Contains(string(sc["split"]), "FROZEN") {
		t.Fatalf("scope = %s", sc["split"])
	}
}

// The prompt substitution on its own: the item wins over an input named item
// only in a body, and an item path is left as written outside one.
func TestSubstituteItem(t *testing.T) {
	t.Parallel()
	declared := []WorkflowDeclaredInput{{Name: "item"}, {Name: "item_index"}}
	values := map[string]string{"item": "IN", "item_index": "IX"}
	p := "{{item}} {{item_index}} {{item.k}} {{ item.list.1 }}"
	if got := substitute(p, declared, values, templateScope{}); got != "IN IX {{item.k}} {{ item.list.1 }}" {
		t.Errorf("outside a body: %q", got)
	}
	sc := templateScope{HasItem: true, Item: map[string]any{"k": "v", "list": []any{1.0, 2.0}}, ItemIndex: 3}
	if got := substitute(p, declared, values, sc); got != `{"k":"v","list":[1,2]} 3 v 2` {
		t.Errorf("in a body: %q", got)
	}
}

// The slugs a body freezes: every template kind, nested bodies, and a slug a
// scope's own step carries left out.
func TestBodyStepRefs(t *testing.T) {
	t.Parallel()
	steps := []RunSnapshotStep{
		{Name: "Own", Prompt: "{{steps.a.output}} {{steps.own.answer}}"},
		{Name: "G", Kind: kindApproval, Prompt: "{{ steps.b.answer }}", ShowOutputs: []string{"steps.c.output"}},
		{Name: "Call", Kind: kindSubWorkflow, InputMap: map[string]string{"q": "{{steps.d.output.x}}-{{item}}"}},
		{Name: "Inner", Kind: kindForEach, ListPath: "steps.e.output.list", Body: &RunSnapshotBody{Steps: []RunSnapshotStep{
			{Name: "Deep", Prompt: "{{steps.f.answer}} {{steps.own.answer}} {{steps.deep.answer}}"},
			{Name: "Inner2", Kind: kindForEach, ListPath: "item.parts"},
		}}},
	}
	got := map[string]bool{}
	bodyStepRefs(steps, nil, got)
	var keys []string
	for k := range got {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	eq(t, keys, []string{"a", "b", "c", "d", "e", "f"})
}
