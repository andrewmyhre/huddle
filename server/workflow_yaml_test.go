package server

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

func yid(n byte) pgtype.UUID { return pgtype.UUID{Bytes: [16]byte{15: n}, Valid: true} }

func ycanvas(x, y float64) (pgtype.Float8, pgtype.Float8) {
	return pgtype.Float8{Float64: x, Valid: true}, pgtype.Float8{Float64: y, Valid: true}
}

// yamlFixture is a workflow with every kind, a parallel split, an explicit End
// link and a link from the Any output.
func yamlFixture() (sqlc.Workflow, []stepRow, []sqlc.WorkflowStepLink, map[pgtype.UUID]string) {
	w := sqlc.Workflow{ID: yid(1), Name: "Issue flow", Description: "Split and build",
		Inputs: inputsJSON([]WorkflowDeclaredInput{{Name: "issue", Label: "Issue", Required: true, Description: "the id"}, {Name: "mode", Label: "Mode"}})}
	x1, y1 := ycanvas(120, 80)
	x2, y2 := ycanvas(-5.5, 300)
	assess := stepRow{WorkflowStep: sqlc.WorkflowStep{ID: yid(10), Name: "Assess size", Prompt: "Read {{issue}}.\nThen decide.\n", SkillName: "issue-flow", ProfileName: "coder", Kind: kindPrompt, CanvasX: x1, CanvasY: y1},
		Answers: []sqlc.WorkflowStepAnswer{
			{ID: yid(20), Label: "Split", Condition: "too big"},
			{ID: yid(21), Label: "Fine as is"},
			{ID: yid(22), Label: "Stop"},
		}}
	fan := stepRow{WorkflowStep: sqlc.WorkflowStep{ID: yid(11), Name: "Fan out", Kind: kindForEach, CallWorkflowID: yid(1), InputMap: inputMapJSON(map[string]string{"issue": "{{item.identifier}}"}), ListPath: "steps.assess_size.output.children", Concurrency: 3, CanvasX: x2, CanvasY: y2}}
	build := stepRow{WorkflowStep: sqlc.WorkflowStep{ID: yid(12), Name: "Build", Prompt: "build", Kind: kindPrompt, Concurrency: 1}}
	docs := stepRow{WorkflowStep: sqlc.WorkflowStep{ID: yid(13), Name: "Docs", Kind: kindSubWorkflow, CallWorkflowID: yid(2), InputMap: inputMapJSON(map[string]string{"topic": "{{issue}}"}), Concurrency: 1}}
	wait := stepRow{WorkflowStep: sqlc.WorkflowStep{ID: yid(14), Name: "Wait for both", Kind: kindJoin, Concurrency: 1}}
	steps := []stepRow{assess, fan, build, docs, wait}
	links := []sqlc.WorkflowStepLink{
		{FromStepID: yid(10), AnswerID: yid(20), ToStepID: yid(11)},
		{FromStepID: yid(10), AnswerID: yid(21), ToStepID: yid(12)},
		{FromStepID: yid(10), AnswerID: yid(21), ToStepID: yid(13)},
		{FromStepID: yid(10), AnswerID: yid(22)}, // explicit End
		{FromStepID: yid(12), ToStepID: yid(14)}, // Any
		{FromStepID: yid(13), ToStepID: yid(14)},
	}
	return w, steps, links, map[pgtype.UUID]string{yid(2): "Write docs"}
}

func TestWorkflowYAMLRoundTrip(t *testing.T) {
	w, steps, links, callee := yamlFixture()
	first, err := ExportWorkflowYAML(w, steps, links, callee, nil)
	if err != nil {
		t.Fatal(err)
	}
	doc, probs := ImportWorkflowYAML(first)
	if len(probs) > 0 {
		t.Fatalf("import refused its own export: %v\n%s", probs, first)
	}
	second, err := marshalDoc(*doc)
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) {
		t.Fatalf("export, import, marshal changed the file:\n--- first\n%s--- second\n%s", first, second)
	}

	// The facts the file must carry.
	for _, want := range []string{
		"version: 1", "name: Issue flow", "key: assess_size", "kind: for_each", "kind: sub_workflow", "kind: join",
		"workflow: Issue flow", "workflow: Write docs", "next: [build, docs]", "next: []", "next: wait_for_both",
		"concurrency: 3", "x: 120", "x: -5.5", "skill: issue-flow", "profile: coder", "condition: too big",
	} {
		if !strings.Contains(string(first), want) {
			t.Errorf("export lacks %q:\n%s", want, first)
		}
	}
	if strings.Contains(string(first), "kind: prompt") {
		t.Errorf("a prompt step must leave kind out:\n%s", first)
	}

	if len(doc.Steps) != 5 || len(doc.Inputs) != 2 {
		t.Fatalf("steps %d inputs %d", len(doc.Steps), len(doc.Inputs))
	}
	a := doc.Steps[0]
	if a.Prompt != "Read {{issue}}.\nThen decide.\n" || a.Canvas == nil || *a.Canvas.X != 120 || *a.Canvas.Y != 80 {
		t.Errorf("assess step lost prompt or canvas: %+v", a)
	}
	if got := a.Answers[1].Next.Keys; !reflect.DeepEqual(got, []string{"build", "docs"}) {
		t.Errorf("parallel next = %v", got)
	}
	if n := a.Answers[2].Next; n == nil || len(n.Keys) != 0 {
		t.Errorf("explicit End lost: %+v", n)
	}
	if a.Answers[0].Next == nil || a.Answers[0].Next.Keys[0] != "fan_out" {
		t.Errorf("single next lost: %+v", a.Answers[0].Next)
	}
	f := doc.Steps[1]
	if f.Kind != kindForEach || *f.Concurrency != 3 || f.List != "steps.assess_size.output.children" || f.Inputs["issue"] != "{{item.identifier}}" || f.Workflow != "Issue flow" {
		t.Errorf("for_each step lost fields: %+v", f)
	}
	if doc.Steps[2].Next == nil || doc.Steps[2].Next.Keys[0] != "wait_for_both" {
		t.Errorf("Any link lost: %+v", doc.Steps[2].Next)
	}
	if !doc.Inputs[0].Required || doc.Inputs[0].Description != "the id" {
		t.Errorf("input lost: %+v", doc.Inputs[0])
	}
}

func TestWorkflowYAMLExportKeysAreUnique(t *testing.T) {
	w := sqlc.Workflow{ID: yid(1), Name: "W"}
	steps := []stepRow{
		{WorkflowStep: sqlc.WorkflowStep{ID: yid(10), Name: "Build it"}, Answers: []sqlc.WorkflowStepAnswer{{ID: yid(20), Label: "Yes!"}, {ID: yid(21), Label: "yes?"}}},
		{WorkflowStep: sqlc.WorkflowStep{ID: yid(11), Name: "build-it"}},
		{WorkflowStep: sqlc.WorkflowStep{ID: yid(12), Name: "***"}},
	}
	b, err := ExportWorkflowYAML(w, steps, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	doc, probs := ImportWorkflowYAML(b)
	if len(probs) > 0 {
		t.Fatalf("%v\n%s", probs, b)
	}
	got := []string{doc.Steps[0].Key, doc.Steps[1].Key, doc.Steps[2].Key, doc.Steps[0].Answers[0].Key, doc.Steps[0].Answers[1].Key}
	want := []string{"build_it", "build_it_2", "step", "yes", "yes_2"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("keys = %v, want %v", got, want)
	}
}

func TestWorkflowYAMLExportLongDuplicateNames(t *testing.T) {
	w := sqlc.Workflow{ID: yid(1), Name: "W"}
	long := strings.Repeat("a", 99)
	ans := strings.Repeat("b", 49)
	steps := []stepRow{
		{WorkflowStep: sqlc.WorkflowStep{ID: yid(10), Name: long}, Answers: []sqlc.WorkflowStepAnswer{{ID: yid(20), Label: ans}, {ID: yid(21), Label: ans + "!"}, {ID: yid(22), Label: ans + "?"}}},
		{WorkflowStep: sqlc.WorkflowStep{ID: yid(11), Name: long + "-"}},
		{WorkflowStep: sqlc.WorkflowStep{ID: yid(12), Name: long + "?"}},
	}
	// A link to a step that is not in the list is skipped, not exported as "".
	links := []sqlc.WorkflowStepLink{{FromStepID: yid(10), ToStepID: yid(99)}}
	b, err := ExportWorkflowYAML(w, steps, links, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	doc, probs := ImportWorkflowYAML(b)
	if len(probs) > 0 {
		t.Fatalf("%v\n%s", probs, b)
	}
	if len(doc.Steps[2].Key) > maxStepName || len(doc.Steps[0].Answers[2].Key) > maxStepAnswerLen {
		t.Errorf("keys too long: %q %q", doc.Steps[2].Key, doc.Steps[0].Answers[2].Key)
	}
	if n := doc.Steps[0].Next; n != nil && len(n.Keys) == 0 && strings.Contains(string(b), `next: ""`) {
		t.Errorf("empty next exported:\n%s", b)
	}
}

const yamlBase = `version: 1
name: Flow
steps:
  - key: a
    name: A
    prompt: p
    answers:
      - key: ok
        label: OK
        next: b
  - key: b
    name: B
`

func TestWorkflowYAMLImportValid(t *testing.T) {
	doc, probs := ImportWorkflowYAML([]byte(yamlBase))
	if len(probs) > 0 || doc == nil {
		t.Fatalf("%v", probs)
	}
	if doc.Steps[0].Kind != kindPrompt || doc.Steps[0].Answers[0].Next.Keys[0] != "b" {
		t.Errorf("%+v", doc.Steps[0])
	}
	// A zero-step workflow is allowed, as the API allows one.
	if _, probs := ImportWorkflowYAML([]byte("version: 1\nname: Empty\nsteps: []\n")); len(probs) > 0 {
		t.Errorf("empty workflow refused: %v", probs)
	}
}

func TestWorkflowYAMLImportProblems(t *testing.T) {
	long := strings.Repeat("x", 101)
	step := func(extra string) string {
		return "version: 1\nname: F\nsteps:\n  - key: a\n    name: A\n" + extra
	}
	two := "version: 1\nname: F\nsteps:\n  - key: a\n    name: A\n  - key: b\n    name: B\n"
	cases := []struct {
		name, yaml, path, msg string
	}{
		{"empty file", "", "", "empty"},
		{"not yaml", "a: [", "", "not valid YAML"},
		{"not a mapping", "- a\n", "", "must be a mapping"},
		{"no version", "name: F\nsteps: []\n", "version", "required"},
		{"future version", "version: 2\nname: F\nsteps: []\n", "version", "not supported"},
		{"version type", "version: one\nname: F\nsteps: []\n", "version", "cannot unmarshal"},
		{"no name", "version: 1\nsteps: []\n", "name", "blank"},
		{"long name", "version: 1\nname: " + long + "\nsteps: []\n", "name", "100"},
		{"long description", "version: 1\nname: F\ndescription: " + strings.Repeat("d", 2001) + "\nsteps: []\n", "description", "2000"},
		{"unknown top field", "version: 1\nname: F\nsteps: []\nflavour: x\n", "flavour", "unknown field"},
		{"unknown step field", step("    colour: red\n"), "steps[0].colour", "unknown field"},
		{"unknown answer field", step("    answers:\n      - key: k\n        label: L\n        nxt: a\n"), "steps[0].answers[0].nxt", "unknown field"},
		{"unknown canvas field", step("    canvas: {x: 1, y: 2, z: 3}\n"), "steps[0].canvas.z", "unknown field"},
		{"duplicate field", step("    prompt: a\n    prompt: b\n"), "steps[0].prompt", "twice"},
		{"input name", "version: 1\nname: F\ninputs:\n  - {name: Bad, label: L}\nsteps: []\n", "inputs[0].name", "lowercase"},
		{"input label", "version: 1\nname: F\ninputs:\n  - {name: ok}\nsteps: []\n", "inputs[0].label", "1 to 100"},
		{"input description", "version: 1\nname: F\ninputs:\n  - {name: ok, label: L, description: " + strings.Repeat("d", 501) + "}\nsteps: []\n", "inputs[0].description", "500"},
		{"input twice", "version: 1\nname: F\ninputs:\n  - {name: ok, label: L}\n  - {name: ok, label: M}\nsteps: []\n", "inputs[1].name", "also the name of inputs[0]"},
		{"too many inputs", "version: 1\nname: F\ninputs:\n" + strings.Repeat("  - {name: ok, label: L}\n", 21) + "steps: []\n", "inputs", "at most 20"},
		{"no key", "version: 1\nname: F\nsteps:\n  - name: A\n", "steps[0].key", "required"},
		{"bad key", "version: 1\nname: F\nsteps:\n  - {key: Bad Key, name: A}\n", "steps[0].key", "lowercase"},
		{"duplicate key", "version: 1\nname: F\nsteps:\n  - {key: a, name: A}\n  - {key: a, name: B}\n", "steps[1].key", "also the key of steps[0]"},
		{"duplicate name", "version: 1\nname: F\nsteps:\n  - {key: a, name: A}\n  - {key: b, name: a}\n", "steps[1].name", "also the name of steps[0]"},
		{"blank step name", "version: 1\nname: F\nsteps:\n  - {key: a, name: ' '}\n", "steps[0].name", "blank"},
		{"long step name", "version: 1\nname: F\nsteps:\n  - {key: a, name: " + long + "}\n", "steps[0].name", "100"},
		{"long prompt", step("    prompt: " + strings.Repeat("p", 20001) + "\n"), "steps[0].prompt", "20000"},
		{"bad skill", step("    skill: Not A Skill\n"), "steps[0].skill", "skill must be"},
		{"bad profile", step("    profile: Not_A_Profile\n"), "steps[0].profile", "profile must be"},
		{"unknown kind", step("    kind: gate\n"), "steps[0].kind", "kind must be"},
		{"approval with no answer", step("    kind: approval\n"), "steps[0]", "at least one answer"},
		{"approval comment field", step("    kind: approval\n    answers: [{key: ok, label: Ok}]\n    output_fields: [{name: comment, label: C, type: text}]\n"), "steps[0]", "comment"},
		{"approval bad show", step("    kind: approval\n    answers: [{key: ok, label: Ok}]\n    show: [steps.a.answer]\n"), "steps[0].show", "output"},
		{"canvas missing y", step("    canvas: {x: 1}\n"), "steps[0].canvas.y", "required"},
		{"canvas range", step("    canvas: {x: 100001, y: 1}\n"), "steps[0].canvas.x", "between"},
		{"join with prompt", step("    kind: join\n    prompt: hi\n"), "steps[0].prompt", "join step has no prompt"},
		{"join with answers", step("    kind: join\n    answers:\n      - {key: k, label: L}\n"), "steps[0].answers", "no answers"},
		{"prompt with workflow", step("    workflow: Other\n"), "steps[0].workflow", "no called workflow"},
		{"prompt with inputs", step("    inputs: {a: b}\n"), "steps[0].inputs", "no input_map"},
		{"prompt with list", step("    list: steps.a.output.x\n"), "steps[0].list", "no list_path"},
		{"prompt with concurrency", step("    concurrency: 2\n"), "steps[0].concurrency", "no concurrency"},
		{"long workflow name", step("    kind: sub_workflow\n    workflow: " + long + "\n"), "steps[0].workflow", "100"},
		{"bad input key", step("    kind: sub_workflow\n    workflow: W\n    inputs: {Bad: x}\n"), "steps[0].inputs", "not an input name"},
		{"bad template", step("    kind: sub_workflow\n    workflow: W\n    inputs: {ok: '{{'}\n"), "steps[0].inputs", "input_map"},
		{"long input value", step("    kind: sub_workflow\n    workflow: W\n    inputs: {ok: " + strings.Repeat("v", 2001) + "}\n"), "steps[0].inputs", "2000"},
		{"too many mapped inputs", step("    kind: sub_workflow\n    workflow: W\n    inputs:\n" + func() string {
			var b strings.Builder
			for i := 0; i < 21; i++ {
				b.WriteString("      k" + strings.Repeat("a", i) + ": v\n")
			}
			return b.String()
		}()), "steps[0].inputs", "at most 20"},
		{"bad list path", step("    kind: for_each\n    list: '{{steps.a.b}}'\n"), "steps[0].list", "list_path"},
		{"concurrency 0", step("    kind: for_each\n    concurrency: 0\n"), "steps[0].concurrency", "1 to 4"},
		{"concurrency 5", step("    kind: for_each\n    concurrency: 5\n"), "steps[0].concurrency", "1 to 4"},
		{"answer no key", step("    answers:\n      - label: L\n"), "steps[0].answers[0].key", "required"},
		{"answer bad key", step("    answers:\n      - {key: Bad, label: L}\n"), "steps[0].answers[0].key", "lowercase"},
		{"answer duplicate key", step("    answers:\n      - {key: k, label: L}\n      - {key: k, label: M}\n"), "steps[0].answers[1].key", "also the key of answers[0]"},
		{"answer blank label", step("    answers:\n      - {key: k, label: ' '}\n"), "steps[0].answers[0].label", "blank"},
		{"answer long label", step("    answers:\n      - {key: k, label: " + strings.Repeat("l", 51) + "}\n"), "steps[0].answers[0].label", "50"},
		{"answer Any", step("    answers:\n      - {key: k, label: any}\n"), "steps[0].answers[0].label", "reserved"},
		{"answer duplicate label", step("    answers:\n      - {key: k, label: L}\n      - {key: m, label: l}\n"), "steps[0].answers[1].label", "also the label of answers[0]"},
		{"answer long condition", step("    answers:\n      - {key: k, label: L, condition: " + strings.Repeat("c", 1001) + "}\n"), "steps[0].answers[0].condition", "1000"},
		{"too many answers", step("    answers:\n" + func() string {
			var b strings.Builder
			for i := 0; i < 21; i++ {
				b.WriteString("      - {key: k" + strings.Repeat("a", i) + ", label: L" + strings.Repeat("a", i) + "}\n")
			}
			return b.String()
		}()), "steps[0].answers", "at most 20"},
		{"next unknown", step("    answers:\n      - {key: k, label: L, next: zzz}\n"), "steps[0].answers[0].next", "not the key of a step"},
		{"next unknown in list", two + "    next: [a, zzz]\n", "steps[1].next[1]", "not the key of a step"},
		{"next twice", two + "    next: [a, a]\n", "steps[1].next[1]", "already links"},
		{"next on Any unknown", step("    next: zzz\n"), "steps[0].next", "not the key of a step"},
		{"next wrong type", step("    next: 5\n"), "steps[0].next", "step key"},
		{"next null", step("    next:\n"), "steps[0].next", "not null"},
		{"bad workflow name once", step("    kind: sub_workflow\n    workflow: " + long + "\n"), "steps[0].workflow", "100"},
		{"next list of maps", step("    next: [{a: b}]\n"), "steps[0].next", "step key"},
		{"too many links", "version: 1\nname: F\nsteps:\n  - {key: a, name: A, next: [a, a, a, a, a, a, a, a, a, a, a]}\n", "steps[0].next", "at most 10"},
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

func TestWorkflowYAMLImportReportsEveryProblem(t *testing.T) {
	_, probs := ImportWorkflowYAML([]byte("version: 3\nname: ''\nsteps:\n  - {key: a, name: A, next: zzz}\n  - {key: A, name: ''}\n"))
	paths := map[string]bool{}
	for _, p := range probs {
		paths[p.Path] = true
	}
	for _, want := range []string{"version", "name", "steps[0].next", "steps[1].key", "steps[1].name"} {
		if !paths[want] {
			t.Errorf("no problem at %q: %v", want, probs)
		}
	}
}

func TestWorkflowYAMLProblemLine(t *testing.T) {
	_, probs := ImportWorkflowYAML([]byte("version: 1\nname: F\nsteps: []\nflavour: x\n"))
	if len(probs) != 1 || probs[0].Line != 4 {
		t.Errorf("%+v", probs)
	}
	if got := probs[0].String(); got != "flavour: unknown field \"flavour\"" {
		t.Errorf("String() = %q", got)
	}
}

func TestWorkflowYAMLTooLarge(t *testing.T) {
	_, probs := ImportWorkflowYAML(make([]byte, maxWorkflowYAMLBytes+1))
	if len(probs) != 1 || !strings.Contains(probs[0].Message, "1 MiB") {
		t.Errorf("%v", probs)
	}
}

// The export of a workflow with no for-each body is pinned byte for byte
// (IMM-3240), so the body work (IMM-3223 onwards) cannot change a file that
// has none: yamlFixture with a group, output fields, a gate that shows one and
// a declared output. The golden file was written by the export on main before
// the change; to update it on purpose, write the test's output to the file.
func TestWorkflowYAMLExportNoBodyGolden(t *testing.T) {
	w, steps, links, callee := yamlFixture()
	w.Outputs = outputsJSON([]WorkflowDeclaredOutput{{Name: "verdict", Label: "Verdict", From: "steps.assess_size.output.verdict", Type: fieldText}})
	steps[0].OutputFields = outputFieldsJSON([]OutputField{{Name: "verdict", Label: "Verdict", Type: fieldText, Description: "one line"}})
	steps[2].GroupID, steps[3].GroupID = yid(90), yid(90)
	gate := stepRow{WorkflowStep: sqlc.WorkflowStep{ID: yid(15), Name: "Sign off", Kind: kindApproval, Prompt: "Ship it?", Concurrency: 1, ShowOutputs: showOutputsJSON([]string{"steps.assess_size.output.verdict"})},
		Answers: []sqlc.WorkflowStepAnswer{{ID: yid(23), Label: "Approve"}}}
	steps = append(steps, gate)
	links = append(links, sqlc.WorkflowStepLink{FromStepID: yid(14), ToStepID: yid(15)})
	groups := []sqlc.WorkflowStepGroup{{ID: yid(90), Label: "Parallel work", Color: "green"}}
	got, err := ExportWorkflowYAML(w, steps, links, callee, groups)
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/workflow_yaml_no_body.golden.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("export differs from the golden file:\n--- got\n%s--- want\n%s", got, want)
	}
	if _, probs := ImportWorkflowYAML(got); len(probs) > 0 {
		t.Fatalf("import refused the golden export: %v", probs)
	}
}
