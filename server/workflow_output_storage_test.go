package server

import (
	"encoding/json"
	"strings"
	"testing"
)

// Deploy-safe storage (IMM-3274): the combinations the previous version reads
// are written in their legacy form, and every reader still gives the new form.

func TestStoredTypeMapsEachCombination(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		typ      string
		list     bool
		wantType string
		wantList bool
	}{
		{fieldText, false, fieldText, false},
		{fieldNumber, false, fieldNumber, false},
		{fieldYesNo, false, fieldYesNo, false},
		{fieldObject, false, fieldObject, false},
		{fieldText, true, legacyTextList, false},
		{fieldObject, true, legacyObjectList, false},
		{fieldNumber, true, fieldNumber, true},
		{fieldYesNo, true, fieldYesNo, true},
	} {
		gt, gl := storedType(c.typ, c.list)
		if gt != c.wantType || gl != c.wantList {
			t.Errorf("storedType(%s, %v) = %s, %v; want %s, %v", c.typ, c.list, gt, gl, c.wantType, c.wantList)
		}
		// Reading what was stored gives the new form back.
		rt, rl := legacyType(gt, gl)
		if rt != c.typ || rl != c.list {
			t.Errorf("round trip of %s, %v = %s, %v", c.typ, c.list, rt, rl)
		}
	}
}

func TestOutputFieldsAreStoredLegacyAndReadBack(t *testing.T) {
	t.Parallel()
	in := []OutputField{
		{Name: "ids", Label: "Ids", Type: fieldText, List: true},
		{Name: "n", Label: "N", Type: fieldNumber, List: true},
		{Name: "one", Label: "One", Type: fieldObject, Fields: []OutputSubField{{Name: "a", Label: "A", Type: fieldText}}},
		{Name: "many", Label: "Many", Type: fieldObject, List: true, Fields: []OutputSubField{
			{Name: "tags", Label: "Tags", Type: fieldText, List: true},
			{Name: "ok", Label: "Ok", Type: fieldYesNo, List: true},
		}},
	}
	raw := outputFieldsJSON(in)
	var stored []map[string]any
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	if stored[0]["type"] != "text_list" || stored[0]["list"] != nil {
		t.Errorf("text list stored as %v", stored[0])
	}
	if stored[1]["type"] != "number" || stored[1]["list"] != true {
		t.Errorf("number list stored as %v", stored[1])
	}
	if stored[2]["type"] != "object" || stored[2]["list"] != nil {
		t.Errorf("object stored as %v", stored[2])
	}
	if stored[3]["type"] != "object_list" || stored[3]["list"] != nil {
		t.Errorf("object list stored as %v", stored[3])
	}
	subs := stored[3]["fields"].([]any)
	if s := subs[0].(map[string]any); s["type"] != "text_list" || s["list"] != nil {
		t.Errorf("list sub-field stored as %v", s)
	}
	if s := subs[1].(map[string]any); s["type"] != "yes_no" || s["list"] != true {
		t.Errorf("yes_no list sub-field stored as %v", s)
	}
	// The input is not changed, and the readers give the new form.
	if in[0].Type != fieldText || !in[0].List {
		t.Errorf("the input was changed: %+v", in[0])
	}
	if got, want := jsonOf(t, outputFieldsOf(raw)), jsonOf(t, in); got != want {
		t.Errorf("read back %s, want %s", got, want)
	}
}

func TestDeclaredOutputsAreStoredLegacyAndReadBack(t *testing.T) {
	t.Parallel()
	in := []WorkflowDeclaredOutput{
		{Name: "a", From: "steps.s.output.a", Type: fieldText, List: true},
		{Name: "b", From: "steps.s.output.b", Type: fieldObject, List: true, Fields: []OutputSubField{{Name: "t", Label: "T", Type: fieldText, List: true}}},
		{Name: "c", From: "steps.s.output.c", Type: fieldYesNo, List: true},
		{Name: "d", From: "steps.s.output.d", Type: fieldObject},
	}
	raw := outputsJSON(in)
	for _, want := range []string{`"type":"text_list"`, `"type":"object_list"`, `"type":"yes_no","list":true`, `"type":"object"`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("stored outputs lack %s: %s", want, raw)
		}
	}
	if got, want := jsonOf(t, outputsOf(raw)), jsonOf(t, in); got != want {
		t.Errorf("read back %s, want %s", got, want)
	}
}

func TestStoredSnapshotEncodesStepsBodiesAndCallees(t *testing.T) {
	t.Parallel()
	f := []OutputField{{Name: "ids", Label: "Ids", Type: fieldText, List: true}}
	callee := wf(flowSpec{names: []string{"W"}})
	callee.Steps[0].OutputFields = f
	callee.Outputs = []WorkflowDeclaredOutput{{Name: "ids", From: "steps.w.output.ids", Type: fieldText, List: true}}
	top := bodyFlow(1)
	top.Steps[0].OutputFields = f
	top.Steps[1].Body.Steps[0].OutputFields = f
	known(&top, callee)
	raw, err := json.Marshal(storedSnapshot(top))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(raw), `"type":"text_list"`); n != 4 {
		t.Errorf("%d legacy text_list fields stored, want 4 (step, body step, callee step, callee output): %s", n, raw)
	}
	if strings.Contains(string(raw), `"list":true`) {
		t.Errorf("a list flag was stored: %s", raw)
	}
	if top.Steps[0].OutputFields[0].Type != fieldText || !top.Steps[0].OutputFields[0].List {
		t.Errorf("the snapshot was changed")
	}
	var back WorkflowRunSnapshot
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if g := back.Steps[0].OutputFields[0]; g.Type != fieldText || !g.List {
		t.Errorf("read back %+v", g)
	}
}

func TestSentLegacyListTypeWithListFalseIsRefused(t *testing.T) {
	t.Parallel()
	steps := []graphStep{{Name: "S", Kind: kindPrompt, OutputFields: []OutputField{{Name: "ids", Label: "Ids", Type: fieldText, List: true}}}}
	no := false
	_, err := cleanWorkflowOutputs([]WorkflowDeclaredOutputIn{{Name: "o", Label: "O", From: "steps.s.output.ids", Type: "text_list", List: &no}}, steps)
	if err == nil || !strings.Contains(err.Error(), "text_list") || !strings.Contains(err.Error(), "list false") {
		t.Fatalf("err = %v, want a 422 naming text_list and list false", err)
	}
	yes := true
	if _, err := cleanWorkflowOutputs([]WorkflowDeclaredOutputIn{{Name: "o", Label: "O", From: "steps.s.output.ids", Type: "text_list", List: &yes}}, steps); err != nil {
		t.Fatalf("text_list with list true: %v", err)
	}
}

// A run that started before this release holds a legacy text_list field in its
// snapshot: the for-each runs over the array and the reply is accepted.
func TestLegacySnapshotFieldDrivesAForEach(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, splitWith([]string{"a", "b"}, answers(nil)))
	top := bodyFlow(1)
	raw, _ := json.Marshal(top)
	legacy := strings.Replace(string(raw), `"name":"Split"`, `"output_fields":[{"name":"ids","label":"Ids","type":"text_list","description":""}],"name":"Split"`, 1)
	if legacy == string(raw) {
		t.Fatal("the snapshot was not patched")
	}
	var snap WorkflowRunSnapshot
	if err := json.Unmarshal([]byte(legacy), &snap); err != nil {
		t.Fatal(err)
	}
	if g := snap.Steps[0].OutputFields; len(g) != 1 || g[0].Type != fieldText || !g[0].List {
		t.Fatalf("legacy field read as %+v", g)
	}
	if _, err := validateOutcome(snap.Steps[0].OutputFields, "", json.RawMessage(`{"answer":"Ok","output":{"ids":["a","b"]}}`)); err != nil {
		t.Fatalf("validateOutcome refused the array: %v", err)
	}
	id := f.insertSnap(snap, map[string]string{"repo": "huddle"}, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	if kids := f.itemsOf(id); len(kids) != 2 {
		t.Fatalf("%d items, want 2", len(kids))
	}
}

// A callee whose declared outputs snapshot is legacy still reports them.
func TestLegacyCalleeOutputsSnapshot(t *testing.T) {
	t.Parallel()
	callee := wf(flowSpec{names: []string{"W"}})
	callee.Steps[0].OutputFields = []OutputField{{Name: "tags", Label: "Tags", Type: fieldText, List: true}}
	callee.Outputs = []WorkflowDeclaredOutput{{Name: "tags", Label: "Tags", From: "steps.w.output.tags", Type: fieldText, List: true}}
	raw, _ := json.Marshal(storedSnapshot(callee))
	if !strings.Contains(string(raw), `"type":"text_list"`) {
		t.Fatalf("not stored legacy: %s", raw)
	}
	var legacy WorkflowRunSnapshot
	if err := json.Unmarshal(raw, &legacy); err != nil {
		t.Fatal(err)
	}
	top := wf(flowSpec{names: []string{"Split", "Each"}, links: []string{"Split:*>Each"}})
	known(&top, legacy)
	forEach(&top, "Each", legacy, "steps.split.output.ids", nil, 1)
	f := newNoticeFix(t, splitWith([]string{"x"}, func(step string, n int) StepResult {
		b, _ := json.Marshal(map[string]any{"answer": "Ok", "output": map[string]any{"tags": []string{"t1", "t2"}}})
		return StepResult{Succeeded: true, Output: b}
	}))
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	kids := f.itemsOf(id)
	if len(kids) != 1 || kids[0].Status != RunFinished {
		t.Fatalf("children = %+v", kids)
	}
	var out struct {
		Output map[string]any
	}
	if err := json.Unmarshal(kids[0].Output, &out); err != nil {
		t.Fatal(err)
	}
	if tags, _ := out.Output["tags"].([]any); len(tags) != 2 {
		t.Fatalf("child output %s, want the tags array", kids[0].Output)
	}
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
