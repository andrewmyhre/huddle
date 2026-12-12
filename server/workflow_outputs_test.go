package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Workflow outputs (IMM-3177): the save checks, the graph advice, the
// resolution at the end of a run and what a caller's sub-workflow step sees.

func outStep(name, kind string, fields ...OutputField) graphStep {
	return graphStep{ID: name, Name: name, Kind: kind, OutputFields: fields}
}

func TestCleanWorkflowOutputs(t *testing.T) {
	t.Parallel()
	fields := []OutputField{
		{Name: "summary", Label: "Summary", Type: fieldText},
		{Name: "leaves", Label: "Leaves", Type: fieldObject, List: true, Fields: []OutputSubField{{Name: "id", Label: "Id", Type: fieldText}}},
	}
	callee := &graphCallee{Name: "child", Outputs: []WorkflowDeclaredOutput{{Name: "pr_url", Type: fieldText}}}
	steps := []graphStep{
		outStep("Split", kindPrompt, fields...),
		outStep("Free", kindPrompt),
		outStep("Run child", kindSubWorkflow),
		outStep("Each", kindForEach),
		outStep("Twin", kindPrompt, fields...), outStep("twin", kindPrompt, fields...),
	}
	steps[2].Callee = callee
	ok := func(from, typ string) WorkflowDeclaredOutputIn {
		return WorkflowDeclaredOutputIn{Name: "x", Label: "X", From: from, Type: typ}
	}
	got, err := cleanWorkflowOutputs([]WorkflowDeclaredOutputIn{
		{Name: "a", Label: " A ", From: "steps.split.output.summary"},
		{Name: "b", Label: "B", From: "steps.split.output.leaves", Type: legacyObjectList},
		{Name: "c", Label: "C", From: "steps.split.answer"},
		{Name: "d", Label: "D", From: "steps.run_child.output.pr_url"},
		{Name: "e", Label: "E", From: "steps.each.output.failed"},
	}, steps)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Label != "A" || got[0].Type != fieldText || got[1].Type != fieldObject || !got[1].List || len(got[1].Fields) != 1 || got[2].Type != fieldText || got[3].Type != fieldText || got[4].Type != fieldNumber {
		t.Fatalf("got %+v", got)
	}
	bad := map[string]WorkflowDeclaredOutputIn{
		"unknown step":     ok("steps.nope.output.summary", ""),
		"unknown field":    ok("steps.split.output.nothing", ""),
		"type mismatch":    ok("steps.split.output.summary", fieldNumber),
		"free output":      ok("steps.free.output.anything", ""),
		"callee lacks it":  ok("steps.run_child.output.other", ""),
		"for-each field":   ok("steps.each.output.items", ""),
		"ambiguous step":   ok("steps.twin.output.summary", ""),
		"not a path":       ok("summary", ""),
		"too deep":         ok("steps.split.output.leaves.0.id", ""),
		"braces":           ok("{{steps.split.output.summary}}", ""),
		"nul":              {Name: "x", Label: "X", From: "steps.split.answer\x00"},
		"bad name":         {Name: "X-1", Label: "X", From: "steps.split.answer"},
		"blank label":      {Name: "x", Label: " ", From: "steps.split.answer"},
		"long description": {Name: "x", Label: "X", From: "steps.split.answer", Description: strings.Repeat("d", 501)},
	}
	for name, in := range bad {
		if _, err := cleanWorkflowOutputs([]WorkflowDeclaredOutputIn{in}, steps); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, err := cleanWorkflowOutputs([]WorkflowDeclaredOutputIn{ok("steps.split.answer", ""), ok("steps.split.answer", "")}, steps); err == nil {
		t.Error("a name declared twice was accepted")
	}
	many := make([]WorkflowDeclaredOutputIn, 21)
	if _, err := cleanWorkflowOutputs(many, steps); err == nil {
		t.Error("21 outputs were accepted")
	}
}

func TestOutputWarningsForADeletedOrChangedSource(t *testing.T) {
	t.Parallel()
	outs := []WorkflowDeclaredOutput{
		{Name: "a", From: "steps.split.output.summary", Type: fieldText},
		{Name: "b", From: "steps.gone.output.summary", Type: fieldText},
		{Name: "c", From: "steps.split.output.count", Type: fieldText},
		{Name: "d", From: "steps.split.output.summary", Type: fieldNumber},
	}
	steps := []graphStep{outStep("Split", kindPrompt, OutputField{Name: "summary", Label: "S", Type: fieldText})}
	w := outputWarnings(steps, outs)
	if len(w) != 3 || w[0].Kind != warnMissingOutputSource || !strings.Contains(w[0].Message, `"b"`) || !strings.Contains(w[1].Message, `"c"`) || !strings.Contains(w[2].Message, `"d"`) {
		t.Fatalf("warnings %+v", w)
	}
	if got := blockingWarnings(w); len(got) != 0 {
		t.Fatalf("an output warning blocks a run: %+v", got)
	}
}

// A workflow output reads only a top-level step (IMM-3240): a body step runs
// in a child run per item, so the save refuses it and a stored one warns.
func TestWorkflowOutputsRefuseABodyStep(t *testing.T) {
	t.Parallel()
	each := outStep("Each", kindForEach)
	plan := outStep("Plan", kindPrompt, OutputField{Name: "summary", Label: "S", Type: fieldText})
	plan.Parent = each.ID
	steps := []graphStep{each, plan}
	for _, from := range []string{"steps.plan.output.summary", "steps.plan.answer"} {
		_, err := cleanWorkflowOutputs([]WorkflowDeclaredOutputIn{{Name: "s", Label: "S", From: from}}, steps)
		if err == nil || !strings.Contains(err.Error(), "inside a for-each body") {
			t.Errorf("%s: %v, want the body refusal", from, err)
		}
	}
	// The for-each itself is a source.
	if _, err := cleanWorkflowOutputs([]WorkflowDeclaredOutputIn{{Name: "n", Label: "N", From: "steps.each.output.count"}}, steps); err != nil {
		t.Errorf("the for-each's count: %v", err)
	}
	w := outputWarnings(steps, []WorkflowDeclaredOutput{{Name: "s", From: "steps.plan.output.summary", Type: fieldText}})
	if len(w) != 1 || w[0].Kind != warnMissingOutputSource || !strings.Contains(w[0].Message, "inside a for-each body") {
		t.Errorf("a stored body source: %+v", w)
	}
}

// outputsFlow is A, which answers Yes or No, then B (Yes) or C (No); B and C
// declare a note field and the workflow maps both to outputs.
func outputsFlow() flowSpec {
	return flowSpec{names: []string{"A", "B", "C"}, answers: map[string][]string{"A": {"Yes", "No"}},
		links: []string{"A:Yes>B", "A:No>C", "B:*>END", "C:*>END"}}
}

func withOutputs(f *noticeFix, id pgtype.UUID, outs []WorkflowDeclaredOutput, declare ...string) {
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	var s WorkflowRunSnapshot
	_ = json.Unmarshal(f.store.runs[id].Snapshot, &s)
	s.Outputs = outs
	for i := range s.Steps {
		for _, d := range declare {
			if s.Steps[i].Name == d {
				s.Steps[i].OutputFields = []OutputField{{Name: "note", Label: "Note", Type: fieldText}}
			}
		}
	}
	f.store.runs[id].Snapshot, _ = json.Marshal(s)
}

func TestRunStoresItsDeclaredOutputsAndAbsentOnesAreNull(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(map[string][]string{"A": {"Yes"}}))
	id, _ := f.insertRun(outputsFlow(), nil, RunPending)
	withOutputs(f, id, []WorkflowDeclaredOutput{
		{Name: "b_note", From: "steps.b.output.note", Type: fieldText},
		{Name: "c_note", From: "steps.c.output.note", Type: fieldText},
		{Name: "chosen", From: "steps.a.answer", Type: fieldText},
	}, "B", "C")
	f.run(id)
	r := f.status(id)
	if r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	var got struct {
		Answer string
		Output map[string]any
	}
	if err := json.Unmarshal(r.Output, &got); err != nil {
		t.Fatal(err)
	}
	if got.Answer != "Any" || len(got.Output) != 3 || got.Output["b_note"] != "n-Ok" || got.Output["c_note"] != nil || got.Output["chosen"] != "Yes" {
		t.Fatalf("output %s", r.Output)
	}
	if _, kept := got.Output["note"]; kept {
		t.Fatalf("the stopgap output leaked in: %s", r.Output)
	}
}

func TestRunWithoutDeclaredOutputsKeepsTheLastStepsOutput(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(map[string][]string{"A": {"Yes"}}))
	id, _ := f.insertRun(outputsFlow(), nil, RunPending)
	f.run(id)
	var got struct{ Output struct{ Note string } }
	if err := json.Unmarshal(f.status(id).Output, &got); err != nil || got.Output.Note != "n-Ok" {
		t.Fatalf("output %s: %v", f.status(id).Output, err)
	}
}

func TestSubWorkflowStepExposesTheCalleesDeclaredOutputs(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	top, child := parentAndChild()
	child.Outputs = []WorkflowDeclaredOutput{{Name: "result", Label: "Result", From: "steps.c1.output.note", Type: fieldText}}
	for i := range child.Steps {
		if child.Steps[i].Name == "C1" {
			child.Steps[i].OutputFields = []OutputField{{Name: "note", Label: "Note", Type: fieldText}}
		}
	}
	top.Called = nil
	known(&top, child)
	top.Steps[1].InputMap = map[string]string{"q": "x"}
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	f.store.mu.Lock()
	sRow := f.store.steps[id][1]
	f.store.mu.Unlock()
	var got struct {
		Output map[string]any
	}
	if err := json.Unmarshal(sRow.Output, &got); err != nil || len(got.Output) != 1 || got.Output["result"] != "n-Ok" {
		t.Fatalf("the step's output %s: %v", sRow.Output, err)
	}
	// A later step reads it with a template, as it reads any field.
	sc := templateScope{Steps: func(slug string) (json.RawMessage, bool) { return sRow.Output, slug == "s" }}
	if v, err := renderTemplate("{{steps.s.output.result}}", sc); err != nil || v != "n-Ok" {
		t.Fatalf("template gave %q: %v", v, err)
	}
}

func TestOutputsRoute(t *testing.T) {
	t.Parallel()
	rig := newWorkflowRig(t)
	w := rig.create(rig.orgA, "Flow", "")
	id := mustUUID(t, w.ID)
	step := sqlc.WorkflowStep{ID: mustNewUUID(t), WorkflowID: id, Kind: kindPrompt, Name: "Split",
		OutputFields: outputFieldsJSON([]OutputField{{Name: "summary", Label: "Summary", Type: fieldText}})}
	rig.store.graphs = map[pgtype.UUID]workflowGraph{id: {Steps: []stepRow{{WorkflowStep: step}}}}
	patch := func(outs any) *httptest.ResponseRecorder {
		return rig.send(http.MethodPatch, rig.path(rig.orgA, w.ID), map[string]any{"outputs": outs})
	}
	rec := patch([]map[string]any{{"name": "summary", "label": "Summary", "from": "steps.split.output.summary", "type": "text"}})
	rig.want(rec, http.StatusOK)
	got := decodeWorkflow(t, rec.Body.String())
	if len(got.Outputs) != 1 || got.Outputs[0].Type != fieldText || got.Outputs[0].From != "steps.split.output.summary" {
		t.Fatalf("workflow %+v", got)
	}
	// A stale form, an unknown field and an unknown step are 422 and change nothing.
	for _, bad := range []map[string]any{
		{"name": "s", "label": "S", "from": "steps.split.output.summary", "type": "number"},
		{"name": "s", "label": "S", "from": "steps.split.output.nope"},
		{"name": "s", "label": "S", "from": "steps.gone.output.summary"},
	} {
		rig.want(patch([]map[string]any{bad}), http.StatusUnprocessableEntity)
	}
	if again := decodeWorkflow(t, rig.send(http.MethodGet, rig.path(rig.orgA, w.ID), nil).Body.String()); len(again.Outputs) != 1 {
		t.Fatalf("a refused save changed the outputs: %+v", again.Outputs)
	}
	// Omitting outputs keeps them; an empty list clears them; null is 422.
	rig.want(rig.send(http.MethodPatch, rig.path(rig.orgA, w.ID), map[string]any{"description": "d"}), http.StatusOK)
	if kept := decodeWorkflow(t, rig.send(http.MethodGet, rig.path(rig.orgA, w.ID), nil).Body.String()); len(kept.Outputs) != 1 {
		t.Fatalf("outputs not kept: %+v", kept.Outputs)
	}
	rig.want(rig.send(http.MethodPatch, rig.path(rig.orgA, w.ID), map[string]any{"outputs": nil}), http.StatusUnprocessableEntity)
	rig.want(patch([]map[string]any{}), http.StatusOK)
	// A deleted step is a warning, not a broken save: the stored output stays.
	rig.want(patch([]map[string]any{{"name": "summary", "label": "Summary", "from": "steps.split.output.summary"}}), http.StatusOK)
	rig.store.graphs[id] = workflowGraph{}
	if w := outputWarnings(nil, outputsOf(rig.store.rows[0].Outputs)); len(w) != 1 || w[0].Kind != warnMissingOutputSource {
		t.Fatalf("warnings %+v", w)
	}
}

// A step that reads a sub-workflow step's output is checked against what the
// callee declares now: the same check runs on the editor's read and on a run's
// snapshot.
func TestCallerWarnsWhenTheCalleeNoLongerDeclaresWhatItReads(t *testing.T) {
	t.Parallel()
	callee := &graphCallee{Name: "Build", Inputs: []WorkflowDeclaredInput{{Name: "x"}},
		Outputs: []WorkflowDeclaredOutput{{Name: "pr_url", Type: fieldText}, {Name: "ids", Type: fieldText, List: true}}}
	run := graphStep{ID: "r", Name: "Run build", Kind: kindSubWorkflow, CallWorkflow: "w", Callee: callee}
	free := &graphCallee{Name: "Free", Inputs: []WorkflowDeclaredInput{{Name: "x"}}}
	runFree := graphStep{ID: "f", Name: "Run free", Kind: kindSubWorkflow, CallWorkflow: "w2", Callee: free}
	reader := func(m string) graphStep {
		return graphStep{ID: "n", Name: "Next", Kind: kindSubWorkflow, CallWorkflow: "w", Callee: &graphCallee{Name: "N", Inputs: []WorkflowDeclaredInput{{Name: "x"}}}, InputMap: map[string]string{"x": m}}
	}
	for _, c := range []struct{ name, tmpl, want string }{
		{"a declared output", "{{steps.run_build.output.pr_url}}", ""},
		{"an output the callee dropped", "{{steps.run_build.output.merged}}", "unknown_field"},
		{"a callee with free output is not checked", "{{steps.run_free.output.anything}}", ""},
	} {
		var got []string
		for _, x := range validateGraph([]graphStep{run, runFree, reader(c.tmpl)}, nil, nil) {
			if x.Kind == warnUnknownField || x.Kind == warnNotAList {
				got = append(got, x.Kind)
			}
		}
		if strings.Join(got, " ") != c.want {
			t.Errorf("%s: warnings %v, want %q", c.name, got, c.want)
		}
	}
	// A list path that now names a text output is no longer a list.
	each := graphStep{ID: "e", Name: "Each", Kind: kindForEach, CallWorkflow: "w", Callee: &graphCallee{Name: "N", Inputs: []WorkflowDeclaredInput{{Name: "x"}}}, ListPath: "steps.run_build.output.pr_url"}
	if w := validateGraph([]graphStep{run, each}, nil, nil); !strings.Contains(kindsOf(w), "not_a_list") {
		t.Errorf("a text callee output as a for-each list: %s", kindsOf(w))
	}
	// The snapshot's check sees the same, through the called map.
	top := WorkflowRunSnapshot{WorkflowID: "top", Steps: []RunSnapshotStep{
		{ID: "r", Name: "Run build", Kind: kindSubWorkflow, CallWorkflowID: "c", Answers: []StepAnswer{}},
		{ID: "n", Name: "Next", Kind: kindSubWorkflow, CallWorkflowID: "c", InputMap: map[string]string{"x": "{{steps.run_build.output.merged}}"}, Answers: []StepAnswer{}},
	}}
	called := map[string]WorkflowRunSnapshot{"c": {Name: "Build", Inputs: []WorkflowDeclaredInput{{Name: "x"}}, Outputs: callee.Outputs}}
	if k := kindsOf(snapshotWarningsIn(top, called)); !strings.Contains(k, "unknown_field") {
		t.Errorf("snapshot warnings: %s", k)
	}
}

// A run that ends on an approval gate maps the gate's comment, its declared
// fields and the answer it was given.
func TestDeclaredOutputsResolveFromAFinalApprovalGate(t *testing.T) {
	t.Parallel()
	f := newGateFix(t)
	spec := flowSpec{
		names: []string{"A", "G"}, kinds: map[string]string{"G": kindApproval},
		answers: map[string][]string{"G": {"Approve", "Rework"}},
		prompts: map[string]string{"G": "Review"},
		links:   []string{"A:*>G", "G:Approve>END", "G:Rework>A"},
	}
	id, _ := f.insertRun(spec, nil, RunPending)
	decl := []OutputField{{Name: "decision", Label: "Decision", Type: fieldText}}
	withOutputs(f, id, []WorkflowDeclaredOutput{
		{Name: "feedback", From: "steps.g.output.comment", Type: fieldText},
		{Name: "decision", From: "steps.g.output.decision", Type: fieldText},
		{Name: "verdict", From: "steps.g.answer", Type: fieldText},
	})
	f.store.mu.Lock()
	var snap WorkflowRunSnapshot
	_ = json.Unmarshal(f.store.runs[id].Snapshot, &snap)
	for i := range snap.Steps {
		if snap.Steps[i].Name == "G" {
			snap.Steps[i].OutputFields = decl
		}
	}
	f.store.runs[id].Snapshot, _ = json.Marshal(snap)
	f.store.mu.Unlock()
	if err := f.eng.Start(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	f.waitStatus(id, RunWaiting)
	if !f.answerGate(id, snap, "G", "Approve", "ship it", map[string]any{"decision": "go"}) {
		t.Fatal("the answer did not win")
	}
	f.eng.Wait()
	r := f.status(id)
	if r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	var got struct {
		Answer string
		Output map[string]any
	}
	if err := json.Unmarshal(r.Output, &got); err != nil || got.Answer != "Approve" || got.Output["feedback"] != "ship it" || got.Output["decision"] != "go" || got.Output["verdict"] != "Approve" {
		t.Fatalf("output %s: %v", r.Output, err)
	}
	// The save check offers the gate's comment and declared fields.
	steps := []graphStep{outStep("A", kindPrompt), {ID: "g", Name: "G", Kind: kindApproval, OutputFields: graphFields(kindApproval, decl)}}
	if _, err := cleanWorkflowOutputs([]WorkflowDeclaredOutputIn{{Name: "c", Label: "C", From: "steps.g.output.comment", Type: fieldText}, {Name: "d", Label: "D", From: "steps.g.output.decision"}}, steps); err != nil {
		t.Fatal(err)
	}
}
