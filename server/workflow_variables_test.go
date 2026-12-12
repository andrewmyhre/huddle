package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Workflow variables (IMM-3233) over the in-memory stores: the rules on the
// step and workflow routes, {{name}} in every template kind, before the step
// runs, loops, parallel branches, for-each body scope and freezing, the graph
// warnings, YAML and snapshot back-compat. workflow_variables_db_test.go runs
// the routes and the CHECK over Postgres.

// promote declares fields on the named step of s, each promoted to a variable.
func promote(s *WorkflowRunSnapshot, step string, fields ...OutputField) {
	for i := range s.Steps {
		if s.Steps[i].Name == step {
			for _, f := range fields {
				f.Variable = true
				if f.Label == "" {
					f.Label = f.Name
				}
				if f.Type == "" {
					f.Type = fieldText
				}
				s.Steps[i].OutputFields = append(s.Steps[i].OutputFields, f)
			}
			return
		}
	}
	panic("no step " + step)
}

// reply is a step result with that answer and output.
func reply(answer string, output map[string]any) StepResult {
	b, _ := json.Marshal(map[string]any{"answer": answer, "output": output})
	return StepResult{Succeeded: true, Output: b}
}

func noteField(variable bool) map[string]any {
	return map[string]any{"name": "note", "label": "Note", "type": "text", "variable": variable}
}

// ---- the routes ----

func TestWorkflowVariablePromoteAndRefuse(t *testing.T) {
	rig := newStepRig(t)
	plan := rig.add(rig.flowA, map[string]any{"name": "Plan", "output_fields": []any{noteField(true)}})
	if f := rig.list(rig.flowA)["Plan"].OutputFields; len(f) != 1 || !f[0].Variable {
		t.Fatalf("promoted field = %+v", f)
	}
	// The flag is omitted when false.
	other := rig.add(rig.flowA, map[string]any{"name": "Other", "output_fields": []any{noteField(false)}})
	if r := rig.list(rig.flowA)["Other"]; r.OutputFields[0].Variable {
		t.Fatalf("unpromoted field = %+v", r.OutputFields)
	}
	// One variable per name across the workflow.
	rig.wantDetail(rig.patch(rig.flowA, other.ID, map[string]any{"output_fields": []any{noteField(true)}}), http.StatusUnprocessableEntity, `already promotes a variable named`)
	rig.wantDetail(rig.post(rig.flowA, map[string]any{"name": "Third", "output_fields": []any{noteField(true)}}), http.StatusUnprocessableEntity, "already promotes")
	// The step's own promotion is not a clash with itself.
	if r := rig.patch(rig.flowA, plan.ID, map[string]any{"prompt": "again", "output_fields": []any{noteField(true)}}); r.code != http.StatusOK {
		t.Fatalf("re-saving the promoting step: %d %s", r.code, r.body)
	}
	// Reserved names, whatever the step.
	for _, n := range []string{"item", "item_index", "steps"} {
		rig.wantDetail(rig.patch(rig.flowA, other.ID, map[string]any{"output_fields": []any{map[string]any{"name": n, "label": "X", "type": "text", "variable": true}}}), http.StatusUnprocessableEntity, "reserved")
	}
	// Unpromoted, a field may still be called item.
	if r := rig.patch(rig.flowA, other.ID, map[string]any{"output_fields": []any{map[string]any{"name": "item", "label": "X", "type": "text"}}}); r.code != http.StatusOK {
		t.Fatalf("an unpromoted field named item: %d %s", r.code, r.body)
	}
	// An input's name.
	rig.store.mu.Lock()
	rig.store.inputs = map[pgtype.UUID][]WorkflowDeclaredInput{rig.flowA: {{Name: "repo", Label: "Repo"}}}
	rig.store.mu.Unlock()
	rig.wantDetail(rig.patch(rig.flowA, other.ID, map[string]any{"output_fields": []any{map[string]any{"name": "repo", "label": "R", "type": "text", "variable": true}}}), http.StatusUnprocessableEntity, `the workflow has an input named`)
	// A gate's field can be promoted.
	rig.add(rig.flowA, map[string]any{"name": "Gate", "kind": "approval", "answers": []any{map[string]any{"label": "Go"}}, "output_fields": []any{map[string]any{"name": "why", "label": "Why", "type": "text", "variable": true}}})
}

func TestWorkflowVariableAndYield(t *testing.T) {
	rig := newStepRig(t)
	each := rig.add(rig.flowA, map[string]any{"name": "Each", "kind": "for_each"})
	// A yielding step promotes nothing.
	rig.wantDetail(rig.post(rig.flowA, map[string]any{"name": "Y", "parent_step_id": each.ID, "yield": true, "output_fields": []any{noteField(true)}}), http.StatusUnprocessableEntity, "a step that yields cannot promote")
	// A promoting step cannot be made yielding.
	b := rig.add(rig.flowA, map[string]any{"name": "B", "parent_step_id": each.ID, "output_fields": []any{noteField(true)}})
	rig.wantDetail(rig.patch(rig.flowA, b.ID, map[string]any{"yield": true}), http.StatusUnprocessableEntity, "a step that yields cannot promote")
	if s := rig.list(rig.flowA)["B"]; s.Yield {
		t.Fatal("a refused patch made the step yield")
	}
	// A yielding step cannot gain a promoted field.
	y := rig.add(rig.flowA, map[string]any{"name": "Y2", "parent_step_id": each.ID, "yield": true, "output_fields": []any{map[string]any{"name": "other", "label": "O", "type": "text"}}})
	rig.wantDetail(rig.patch(rig.flowA, y.ID, map[string]any{"output_fields": []any{map[string]any{"name": "other", "label": "O", "type": "text", "variable": true}}}), http.StatusUnprocessableEntity, "a step that yields cannot promote")
	// Turning both around in one patch is fine.
	if r := rig.patch(rig.flowA, b.ID, map[string]any{"yield": true, "output_fields": []any{noteField(false)}}); r.code != http.StatusOK {
		t.Fatalf("yield with the variable dropped: %d %s", r.code, r.body)
	}
}

func TestWorkflowInputRefusesAVariableName(t *testing.T) {
	rig := newWorkflowRig(t)
	w := rig.create(rig.orgA, "Flow", "")
	id, _ := parseUUID(w.ID)
	rig.store.mu.Lock()
	if rig.store.graphs == nil {
		rig.store.graphs = map[pgtype.UUID]workflowGraph{}
	}
	rig.store.graphs[id] = workflowGraph{Steps: []stepRow{{WorkflowStep: sqlc.WorkflowStep{Name: "Plan", OutputFields: outputFieldsJSON([]OutputField{{Name: "summary", Label: "S", Type: fieldText, Variable: true}})}}}}
	rig.store.mu.Unlock()
	rec := rig.send(http.MethodPatch, rig.path(rig.orgA, w.ID), map[string]any{"inputs": []any{map[string]any{"name": "summary", "label": "S"}}})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `step \"Plan\" promotes`) {
		t.Fatalf("an input named like a variable: %d %s", rec.Code, rec.Body.String())
	}
	rec = rig.send(http.MethodPatch, rig.path(rig.orgA, w.ID), map[string]any{"inputs": []any{map[string]any{"name": "repo", "label": "R"}}})
	if rec.Code != http.StatusOK {
		t.Fatalf("another input: %d %s", rec.Code, rec.Body.String())
	}
}

// ---- the pure resolver ----

func TestTemplateVariableResolution(t *testing.T) {
	t.Parallel()
	vars := func(name string) (any, bool, bool) {
		switch name {
		case "summary":
			return "S", true, true
		case "ids":
			return []any{"a", "b"}, true, true
		case "later":
			return nil, false, true
		}
		return nil, false, false
	}
	sc := templateScope{Inputs: map[string]string{"repo": "huddle"}, Vars: vars}
	got, err := renderTemplate("{{repo}} {{summary}} {{ids}} [{{later}}] [{{nothing}}]", sc)
	if err != nil || got != `huddle S ["a","b"] [] []` {
		t.Fatalf("render = %q, %v", got, err)
	}
	// A declared input wins over a variable of the same name.
	clash := templateScope{Inputs: map[string]string{"summary": "INPUT"}, Vars: vars}
	if got, _ := renderTemplate("{{summary}}", clash); got != "INPUT" {
		t.Fatalf("precedence = %q", got)
	}
	// A list path may be a variable's bare name.
	list, err := resolveListPath("ids", sc)
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %v, %v", list, err)
	}
	if _, err := resolveListPath("summary", sc); err == nil {
		t.Fatal("a text variable is a list")
	}
	for _, p := range []string{"item", "steps", "Bad"} {
		if _, err := parseForEachListPath(p); err == nil {
			t.Errorf("list path %q parsed", p)
		}
	}
	// A prompt: the variable, empty before it has a value, an unknown name as
	// written, and a declared input first.
	declared := []WorkflowDeclaredInput{{Name: "repo"}}
	if got := substitute("{{repo}} {{summary}} [{{later}}] {{nothing}}", declared, map[string]string{"repo": "huddle"}, sc); got != "huddle S [] {{nothing}}" {
		t.Fatalf("substitute = %q", got)
	}
	if got := substitute("{{summary}}", []WorkflowDeclaredInput{{Name: "summary"}}, map[string]string{"summary": "INPUT"}, sc); got != "INPUT" {
		t.Fatalf("substitute precedence = %q", got)
	}
	// No variables (a run stored before them): the name is left as written.
	if got := substitute("{{summary}}", nil, nil, templateScope{}); got != "{{summary}}" {
		t.Fatalf("substitute without variables = %q", got)
	}
	// show_outputs takes a variable's name, and still refuses a reserved one.
	if out, err := cleanShowOutputs([]string{"summary", "steps.plan.output"}); err != nil || len(out) != 2 {
		t.Fatalf("show_outputs = %v, %v", out, err)
	}
	if _, err := cleanShowOutputs([]string{"item"}); err == nil {
		t.Fatal("show_outputs took item")
	}
}

// ---- the engine ----

// {{name}} in a prompt (before and after its step), an input map, a gate's
// message and shown outputs, and a for-each's list path; the for-each body
// reads the outer variable from its frozen scope.
func TestVariableInEveryTemplate(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, func(step string, n int) StepResult {
		if step == "Split" {
			return reply("Ok", map[string]any{"ids": []string{"x", "y"}, "note": "N"})
		}
		return answerWith("Ok")
	})
	callee := wf(flowSpec{names: []string{"W"}, prompts: map[string]string{"W": "work on {{q}}"},
		inputs: []WorkflowDeclaredInput{{Name: "q", Label: "Q", Required: true}}})
	top := wf(flowSpec{names: []string{"Early", "Split", "Use", "Call", "G", "Each"},
		links:   []string{"Early:*>Split", "Split:*>Use", "Use:*>Call", "Call:*>G", "G:Go>Each"},
		kinds:   map[string]string{"G": kindApproval},
		answers: map[string][]string{"G": {"Go"}},
		prompts: map[string]string{
			"Early": "early [{{note}}]",
			"Use":   "use {{note}} {{ids}} {{repo}}",
			"G":     "approve {{note}}?",
		},
		inputs: []WorkflowDeclaredInput{{Name: "repo", Label: "Repo"}}})
	promote(&top, "Split", OutputField{Name: "ids", Type: fieldText, List: true}, OutputField{Name: "note"})
	known(&top, callee)
	call(&top, &top, "Call", callee, map[string]string{"q": "{{note}}-{{repo}}"})
	for i := range top.Steps {
		if top.Steps[i].Name == "G" {
			top.Steps[i].ShowOutputs = []string{"note", "ids"}
		}
	}
	withBody(&top, "Each", wf(flowSpec{names: []string{"B"}, prompts: map[string]string{"B": "b {{item}} {{note}}"}}), "ids", 1)
	id := f.insertSnap(top, map[string]string{"repo": "huddle"}, RunPending)
	if err := f.eng.Start(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the gate", func() bool {
		rows := f.rowsOf(id)
		return len(rows) > 0 && rows[len(rows)-1] == "G@:waiting:" || f.status(id).Status == RunFailed
	})
	if r := f.status(id); r.Status == RunFailed {
		t.Fatalf("run failed: %s %v", r.Error, f.rowsOf(id))
	}
	f.store.mu.Lock()
	var req gateRequest
	for _, r := range f.store.steps[id] {
		if r.StepName == "G" {
			_ = json.Unmarshal(r.Request, &req)
		}
	}
	f.store.mu.Unlock()
	if req.Message != "approve N?" || len(req.Outputs) != 2 || req.Outputs[0].Path != "note" || string(req.Outputs[0].Value) != `"N"` || string(req.Outputs[1].Value) != `["x","y"]` {
		t.Fatalf("gate request = %+v", req)
	}
	if !f.answerGate(id, top, "G", "Go", "", nil) {
		t.Fatal("the answer did not win")
	}
	f.eng.Wait()
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	eq(t, f.headsOf("Early"), []string{"early []"})
	eq(t, f.headsOf("Use"), []string{`use N ["x","y"] huddle`})
	eq(t, f.headsOf("W"), []string{"work on N-huddle"})
	eq(t, f.headsOf("B"), []string{"b x N", "b y N"})
	// The for-each froze the outer variable its body reads.
	sc := f.scopeOfExec(id, 5)
	if string(sc["var:note"]) != `"N"` {
		t.Fatalf("frozen scope = %v", sc)
	}
}

// After a loop the latest execution wins.
func TestVariableLatestWinsInALoop(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, func(step string, n int) StepResult {
		switch step {
		case "Draft":
			return reply("Ok", map[string]any{"note": fmt.Sprintf("v%d", n)})
		case "Review":
			if n < 3 {
				return answerWith("Again")
			}
			return answerWith("Done")
		}
		return answerWith("Ok")
	})
	top := wf(flowSpec{names: []string{"Draft", "Review", "After"}, links: []string{"Draft:*>Review", "Review:Again>Draft", "Review:Done>After"},
		answers: map[string][]string{"Review": {"Again", "Done"}},
		prompts: map[string]string{"Draft": "draft [{{note}}]", "Review": "review {{note}}", "After": "after {{note}}"}})
	promote(&top, "Draft", OutputField{Name: "note"})
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	eq(t, f.headsOf("Draft"), []string{"draft []", "draft [v1]", "draft [v2]"})
	eq(t, f.headsOf("Review"), []string{"review v1", "review v2", "review v3"})
	eq(t, f.headsOf("After"), []string{"after v3"})
}

// A parallel branch does not see a sibling's variable until a join.
func TestVariableParallelBranchVisibility(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, func(step string, n int) StepResult {
		if step == "A" {
			return reply("Ok", map[string]any{"note": "from-a"})
		}
		return answerWith("Ok")
	})
	top := wf(flowSpec{names: []string{"Start", "A", "B", "J", "After"},
		links:   []string{"Start:*>A", "Start:*>B", "A:*>J", "B:*>J", "J:*>After"},
		kinds:   map[string]string{"J": kindJoin},
		prompts: map[string]string{"B": "b [{{note}}]", "After": "after [{{note}}]"}})
	promote(&top, "A", OutputField{Name: "note"})
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	eq(t, f.headsOf("B"), []string{"b []"})
	eq(t, f.headsOf("After"), []string{"after [from-a]"})
}

// A body step's variable is visible inside its body, per item, and empty
// outside it; an outer variable that has not run yet freezes as null.
func TestVariableBodyScope(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, func(step string, n int) StepResult {
		switch step {
		case "Split":
			return reply("Ok", map[string]any{"ids": []string{"x", "y"}, "note": "N"})
		case "B1":
			return reply("Ok", map[string]any{"inner": fmt.Sprintf("i%d", n)})
		case "Late":
			return reply("Ok", map[string]any{"late": "L"})
		}
		return answerWith("Ok")
	})
	top := wf(flowSpec{names: []string{"Split", "Each", "Late", "After"}, links: []string{"Split:*>Each", "Each:*>Late", "Late:*>After"},
		prompts: map[string]string{"After": "after [{{inner}}] [{{late}}]"}})
	promote(&top, "Split", OutputField{Name: "ids", Type: fieldText, List: true}, OutputField{Name: "note"})
	promote(&top, "Late", OutputField{Name: "late"})
	body := wf(flowSpec{names: []string{"B1", "B2"}, links: []string{"B1:*>B2"}, prompts: map[string]string{
		"B1": "b1 [{{inner}}]",
		"B2": "b2 {{item}} {{inner}} {{note}} [{{late}}]",
	}})
	promote(&body, "B1", OutputField{Name: "inner"})
	withBody(&top, "Each", body, "ids", 1)
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	// Per item: each item reads its own B1's variable, never the other's.
	eq(t, f.headsOf("B1"), []string{"b1 []", "b1 []"})
	eq(t, f.headsOf("B2"), []string{"b2 x i1 N []", "b2 y i2 N []"})
	// Outside the body the body's variable is empty (not left as written).
	eq(t, f.headsOf("After"), []string{"after [] [L]"})
	sc := f.scopeOfExec(id, 1)
	eq(t, scopeKeys(sc), []string{"var:late", "var:note"})
	if string(sc["var:late"]) != "null" || string(sc["var:note"]) != `"N"` {
		t.Fatalf("frozen scope = %v", sc)
	}
}

// A body step reading a variable a sibling body promotes reads it empty, as
// the top level does, rather than keeping {{inner}} as written.
func TestVariableSiblingBodyIsEmpty(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, func(step string, n int) StepResult {
		switch step {
		case "Split":
			return reply("Ok", map[string]any{"ids": []string{"x"}})
		case "B1":
			return reply("Ok", map[string]any{"inner": "I"})
		}
		return answerWith("Ok")
	})
	top := wf(flowSpec{names: []string{"Split", "E1", "E2", "After"}, links: []string{"Split:*>E1", "E1:*>E2", "E2:*>After"},
		prompts: map[string]string{"After": "after [{{inner}}]"}})
	promote(&top, "Split", OutputField{Name: "ids", Type: fieldText, List: true})
	b1 := wf(flowSpec{names: []string{"B1"}, prompts: map[string]string{"B1": "b1"}})
	promote(&b1, "B1", OutputField{Name: "inner"})
	withBody(&top, "E1", b1, "ids", 1)
	withBody(&top, "E2", wf(flowSpec{names: []string{"C1"}, prompts: map[string]string{"C1": "c1 [{{inner}}]"}}), "ids", 1)
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	eq(t, f.headsOf("C1"), []string{"c1 []"})
	eq(t, f.headsOf("After"), []string{"after []"})
}

// A nested body inherits the outer variable and its parent body's variable.
func TestVariableNestedBodyInherits(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, func(step string, n int) StepResult {
		switch step {
		case "Split":
			return reply("Ok", map[string]any{"ids": []string{"x"}, "note": "N"})
		case "Pre":
			return reply("Ok", map[string]any{"parts": []string{"p1", "p2"}})
		}
		return answerWith("Ok")
	})
	top := wf(flowSpec{names: []string{"Split", "Each"}, links: []string{"Split:*>Each"}})
	promote(&top, "Split", OutputField{Name: "ids", Type: fieldText, List: true}, OutputField{Name: "note"})
	body := wf(flowSpec{names: []string{"Pre", "Inner"}, links: []string{"Pre:*>Inner"}})
	promote(&body, "Pre", OutputField{Name: "parts", Type: fieldText, List: true})
	withBody(&body, "Inner", wf(flowSpec{names: []string{"Leaf"}, prompts: map[string]string{"Leaf": "leaf {{item}} {{note}} {{parts}}"}}), "parts", 1)
	withBody(&top, "Each", body, "ids", 1)
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	eq(t, f.headsOf("Leaf"), []string{`leaf p1 N ["p1","p2"]`, `leaf p2 N ["p1","p2"]`})
}

// A snapshot stored before variables has no flag: {{name}} is an input or
// left as written, as before; the flag round-trips through the snapshot JSON.
func TestVariableSnapshotBackCompat(t *testing.T) {
	t.Parallel()
	old := `{"workflow_id":"00000000-0000-4000-8000-000000000001","name":"F","description":"","inputs":[],"steps":[{"id":"00000000-0000-4000-8000-000000000002","name":"Plan","prompt":"","skill":"","profile":"","position":0,"answers":[],"output_fields":[{"name":"note","label":"Note","type":"text"}]}],"links":[]}`
	var snap WorkflowRunSnapshot
	if err := json.Unmarshal([]byte(old), &snap); err != nil {
		t.Fatal(err)
	}
	if v := snapshotVariables(snap); len(v) != 0 {
		t.Fatalf("an old snapshot has variables: %v", v)
	}
	promote(&snap, "Plan", OutputField{Name: "summary"})
	raw, _ := json.Marshal(snap)
	if !strings.Contains(string(raw), `"variable":true`) || strings.Count(string(raw), `"variable"`) != 1 {
		t.Fatalf("snapshot JSON = %s", raw)
	}
	var back WorkflowRunSnapshot
	_ = json.Unmarshal(raw, &back)
	if v := snapshotVariables(back); v["summary"] != back.Steps[0].ID || len(v) != 1 {
		t.Fatalf("variables after the round trip = %v", v)
	}
	// The snapshot of a stored workflow carries the flag.
	mk := func() pgtype.UUID { u, _ := newUUID(); return u }
	s := snapshotOf(sqlc.Workflow{ID: mk(), Name: "W"}, workflowGraph{Steps: []stepRow{{WorkflowStep: sqlc.WorkflowStep{ID: mk(), Name: "Plan", Kind: kindPrompt, InputMap: []byte(`{}`), Concurrency: 1,
		OutputFields: outputFieldsJSON([]OutputField{{Name: "note", Label: "N", Type: fieldText, Variable: true}})}}}})
	if len(s.Steps) != 1 || !s.Steps[0].OutputFields[0].Variable {
		t.Fatalf("snapshotOf = %+v", s.Steps)
	}
}

// ---- the graph check ----

func TestVariableGraphWarnings(t *testing.T) {
	t.Parallel()
	promoted := func(n, typ string) []OutputField {
		return []OutputField{{Name: n, Label: n, Type: typ, Variable: true}}
	}
	kinds := func(ws []GraphWarning) []string {
		var out []string
		for _, w := range ws {
			if w.Kind == warnVariableNotUpstream || w.Kind == warnBodyStepRef || w.Kind == warnNotAList {
				out = append(out, w.Kind+"@"+w.StepID)
			}
		}
		return out
	}
	// A reads x before B promotes it; C after B is fine; B reads its own x
	// with no loop back.
	steps := []graphStep{
		{ID: "a", Name: "A", Prompt: "{{x}}"},
		{ID: "b", Name: "B", Prompt: "{{x}}", OutputFields: promoted("x", fieldText)},
		{ID: "c", Name: "C", Prompt: "{{x}}"},
	}
	links := []graphLink{{From: "a", To: "b"}, {From: "b", To: "c"}}
	eq(t, kinds(validateGraph(steps, links, nil)), []string{"variable_not_upstream@a", "variable_not_upstream@b"})
	// A loop back makes B (and A) downstream of B.
	eq(t, kinds(validateGraph(steps, append(links, graphLink{From: "c", To: "a"}), nil)), nil)

	// Parallel branches: B reads A's variable, a sibling; J after the join is fine.
	steps = []graphStep{
		{ID: "s", Name: "S"},
		{ID: "a", Name: "A", OutputFields: promoted("x", fieldText)},
		{ID: "b", Name: "B", InputMap: map[string]string{"q": "{{x}}"}, Kind: kindSubWorkflow, CallWorkflow: "w"},
		{ID: "j", Name: "J", Kind: kindJoin},
		{ID: "g", Name: "G", Kind: kindApproval, Answers: []graphAnswer{{ID: "go", Label: "Go"}}, Prompt: "ok {{x}}?", ShowOutputs: []string{"x"}},
	}
	links = []graphLink{{From: "s", To: "a"}, {From: "s", To: "b"}, {From: "a", To: "j"}, {From: "b", To: "j"}, {From: "j", To: "g"}}
	eq(t, kinds(validateGraph(steps, links, nil)), []string{"variable_not_upstream@b"})

	// Bodies: an outer variable upstream of the for-each is fine inside; a
	// body variable read outside is body_step_ref; a for-each over a text
	// variable is not_a_list; a body variable read in a nested body is fine.
	steps = []graphStep{
		{ID: "p", Name: "P", OutputFields: append(promoted("note", fieldText), OutputField{Name: "ids", Label: "ids", Type: fieldText, List: true, Variable: true})},
		{ID: "e", Name: "E", Kind: kindForEach, ListPath: "ids"},
		{ID: "b1", Name: "B1", Parent: "e", Prompt: "{{note}}", OutputFields: promoted("inner", fieldText)},
		{ID: "n", Name: "N", Parent: "e", Kind: kindForEach, ListPath: "note"},
		{ID: "leaf", Name: "Leaf", Parent: "n", Prompt: "{{inner}}"},
		{ID: "after", Name: "After", Prompt: "{{inner}}"},
	}
	links = []graphLink{{From: "p", To: "e"}, {From: "e", To: "after"}, {From: "b1", To: "n"}}
	eq(t, kinds(validateGraph(steps, links, nil)), []string{"not_a_list@n", "body_step_ref@after"})
	// The outer variable read in a body whose for-each is not downstream.
	links = []graphLink{{From: "e", To: "p"}, {From: "p", To: "after"}, {From: "b1", To: "n"}}
	got := kinds(validateGraph(steps, links, nil))
	if !strings.Contains(strings.Join(got, ","), "variable_not_upstream@b1") {
		t.Fatalf("an outer variable from downstream of the for-each: %v", got)
	}
}

// A bare name that is neither an input nor a variable is unknown_variable,
// in a prompt, an input map, a gate's message and shown outputs and a
// for-each's list path; an input's name is fine, except as a list path.
func TestVariableGraphUnknownNames(t *testing.T) {
	t.Parallel()
	kinds := func(ws []GraphWarning) []string {
		var out []string
		for _, w := range ws {
			if w.Kind == warnUnknownVariable || w.Kind == warnNotAList {
				out = append(out, w.Kind+"@"+w.StepID)
			}
		}
		return out
	}
	steps := []graphStep{
		{ID: "p", Name: "P", Prompt: "{{repo}} {{summary}}", OutputFields: []OutputField{{Name: "summary", Label: "S", Type: fieldText, Variable: true}}},
		{ID: "typo", Name: "Typo", Prompt: "{{sumary}} {{item}} {{steps.p.output.summary}}"},
		{ID: "map", Name: "Map", Kind: kindSubWorkflow, CallWorkflow: "w", InputMap: map[string]string{"q": "{{gone}}"}},
		{ID: "g", Name: "G", Kind: kindApproval, Answers: []graphAnswer{{ID: "go", Label: "Go"}}, Prompt: "ok {{repo}}?", ShowOutputs: []string{"summary", "repo", "nope"}},
		{ID: "e", Name: "E", Kind: kindForEach, ListPath: "idz"},
		{ID: "b", Name: "B", Parent: "e"},
		{ID: "f", Name: "F", Kind: kindForEach, ListPath: "repo"},
		{ID: "c", Name: "C", Parent: "f"},
	}
	links := []graphLink{{From: "p", To: "typo"}, {From: "typo", To: "map"}, {From: "map", To: "g"}, {From: "g", To: "e"}, {From: "e", To: "f"}}
	inputs := []WorkflowDeclaredInput{{Name: "repo", Label: "Repo"}}
	eq(t, kinds(validateGraph(steps, links, inputs)), []string{"unknown_variable@typo", "unknown_variable@map", "unknown_variable@g", "unknown_variable@e", "not_a_list@f"})
	// None is blocking: a run is not refused for them.
	for _, w := range blockingWarnings(validateGraph(steps, links, inputs)) {
		if w.Kind == warnUnknownVariable {
			t.Fatalf("unknown_variable is blocking: %+v", w)
		}
	}
	// Without the input, {{repo}} is unknown too.
	got := strings.Join(kinds(validateGraph(steps, links, nil)), ",")
	if !strings.Contains(got, "unknown_variable@p") || !strings.Contains(got, "unknown_variable@f") {
		t.Fatalf("without the input: %s", got)
	}
}

// ---- YAML ----

func TestVariableYAMLRoundTrip(t *testing.T) {
	t.Parallel()
	mk := func() pgtype.UUID { u, _ := newUUID(); return u }
	w := sqlc.Workflow{ID: mk(), Name: "Vars", Inputs: inputsJSON([]WorkflowDeclaredInput{{Name: "repo", Label: "Repo"}})}
	steps := []stepRow{
		{WorkflowStep: sqlc.WorkflowStep{ID: mk(), Name: "Plan", Kind: kindPrompt, Prompt: "Plan {{repo}}.", Position: 0, InputMap: []byte(`{}`), Concurrency: 1,
			OutputFields: outputFieldsJSON([]OutputField{{Name: "summary", Label: "Summary", Type: fieldText, Variable: true}, {Name: "notes", Label: "Notes", Type: fieldText}})}},
		{WorkflowStep: sqlc.WorkflowStep{ID: mk(), Name: "Use", Kind: kindPrompt, Prompt: "Use {{summary}}.", Position: 1, InputMap: []byte(`{}`), Concurrency: 1}},
	}
	out, err := ExportWorkflowYAML(w, steps, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(out), "variable: true") != 1 {
		t.Fatalf("export:\n%s", out)
	}
	doc, probs := ImportWorkflowYAML(out)
	if len(probs) > 0 {
		t.Fatalf("%v\n%s", probs, out)
	}
	fs := outputFieldsOfDoc(doc.Steps[0].OutputFields)
	if len(fs) != 2 || !fs[0].Variable || fs[1].Variable {
		t.Fatalf("imported fields = %+v", fs)
	}
	again, err := marshalDoc(*doc)
	if err != nil || string(again) != string(out) {
		t.Fatalf("round trip:\n%s\nwant:\n%s", again, out)
	}
}

func TestVariableYAMLRefusals(t *testing.T) {
	t.Parallel()
	field := func(name string) string {
		return "    output_fields:\n      - {name: " + name + ", label: X, type: text, variable: true}\n"
	}
	cases := []struct{ name, yaml, path, msg string }{
		{"reserved", "version: 1\nname: F\nsteps:\n  - key: a\n    name: A\n    prompt: P\n" + field("steps"), "steps[0].output_fields[0].variable", "reserved"},
		{"input", "version: 1\nname: F\ninputs: [{name: repo, label: Repo}]\nsteps:\n  - key: a\n    name: A\n    prompt: P\n" + field("repo"), "steps[0].output_fields[0].variable", "input named"},
		{"twice", "version: 1\nname: F\nsteps:\n  - key: a\n    name: A\n    prompt: P\n" + field("x") + "  - key: b\n    name: B\n    prompt: P\n" + field("x"), "steps[1].output_fields[0].variable", "steps[0] already promotes"},
		{"yield", "version: 1\nname: F\nsteps:\n  - key: e\n    name: E\n    kind: for_each\n    list: steps.a.output.x\n    steps:\n      - key: a\n        name: A\n        prompt: P\n        yield: true\n        output_fields:\n          - {name: x, label: X, type: text, variable: true}\n", "steps[0].steps[0].output_fields[0].variable", "yields"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc, probs := ImportWorkflowYAML([]byte(tc.yaml))
			if doc != nil || len(probs) == 0 {
				t.Fatalf("accepted:\n%s", tc.yaml)
			}
			for _, p := range probs {
				if p.Path == tc.path && strings.Contains(p.Message, tc.msg) {
					return
				}
			}
			t.Fatalf("want a problem at %q containing %q, got %v", tc.path, tc.msg, probs)
		})
	}
}
