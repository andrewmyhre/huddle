package server

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The composition constructs of the YAML format (IMM-3171): step groups,
// declared workflow outputs and approval gate settings. The pure format is
// tested here; the routes over the in-memory store and the Postgres round trip
// are in workflow_import_test.go and workflow_import_db_test.go.

// compositionFixture is in the form the export writes: every construct, so an
// import then export is byte for byte the same file.
const compositionFixture = `version: 1
name: Composed
description: Groups, outputs and a gate.
inputs:
  - name: issue
    label: Issue
    required: true
outputs:
  - name: summary
    label: Summary
    from: steps.assess.output.summary
    type: text
  - name: tasks
    label: Tasks
    description: What to do.
    from: steps.assess.output.tasks
    type: object
    list: true
    fields:
      - name: title
        label: Title
        type: text
  - name: verdict
    label: Verdict
    from: steps.review.answer
    type: text
  - name: reply
    label: Reply
    from: steps.review.output.comment
    type: text
groups:
  - key: planning
    label: Planning
    color: blue
  - key: shipping
    label: Shipping
  - key: planning_2
    label: planning
    color: teal
steps:
  - key: assess
    name: Assess
    prompt: Read {{ inputs.issue }}.
    canvas:
      x: 10
      "y": 20
    group: planning
    output_fields:
      - name: summary
        label: Summary
        type: text
      - name: tasks
        label: Tasks
        type: object
        list: true
        fields:
          - name: title
            label: Title
            type: text
    answers:
      - key: go
        label: Go
        next: review
      - key: stop
        label: Stop
        next: []
  - key: review
    name: Review
    kind: approval
    prompt: Please look at {{ steps.assess.output.summary }}.
    group: shipping
    show:
      - steps.assess.output.summary
      - steps.assess.output.tasks
    answers:
      - key: approve
        label: Approve
        next: done
      - key: request_changes
        label: Request changes
        condition: when it needs work
        next: assess
  - key: done
    name: Done
    kind: join
    group: planning_2
`

func TestWorkflowYAMLCompositionRoundTripThroughTheAPI(t *testing.T) {
	rig := newWorkflowRig(t)
	rec := rig.importYAML(rig.orgA, compositionFixture)
	rig.want(rec, http.StatusCreated)
	w := decodeWorkflow(t, rec.Body.String())
	if len(w.Outputs) != 4 || w.Outputs[1].Type != fieldObject || !w.Outputs[1].List || len(w.Outputs[1].Fields) != 1 {
		t.Fatalf("outputs %+v", w.Outputs)
	}
	exp := rig.export(rig.orgA, w.ID)
	rig.want(exp, http.StatusOK)
	if exp.Body.String() != compositionFixture {
		t.Fatalf("export differs from the imported file:\n%s", exp.Body)
	}
	// The copy has its own groups and exports as the same file.
	rec = rig.importYAML(rig.orgA, exp.Body.String())
	rig.want(rec, http.StatusCreated)
	w2 := decodeWorkflow(t, rec.Body.String())
	exp2 := rig.export(rig.orgA, w2.ID)
	if want := strings.Replace(compositionFixture, "name: Composed", "name: Composed (2)", 1); exp2.Body.String() != want {
		t.Fatalf("copy export differs:\n%s", exp2.Body)
	}
}

func TestWorkflowYAMLGroupsRoundTrip(t *testing.T) {
	w, steps, links, callee := yamlFixture()
	groups := []sqlc.WorkflowStepGroup{
		{ID: yid(40), Label: "Plan it", Color: "gray"},
		{ID: yid(41), Label: "Plan it", Color: "red"},
		{ID: yid(42), Label: "***", Color: "pink"},
	}
	steps[0].GroupID = yid(41)
	steps[2].GroupID = yid(40)
	steps[3].GroupID = yid(99) // not among the groups: left out, not exported as ""
	first, err := ExportWorkflowYAML(w, steps, links, callee, groups)
	if err != nil {
		t.Fatal(err)
	}
	doc, probs := ImportWorkflowYAML(first)
	if len(probs) > 0 {
		t.Fatalf("import refused its own export: %v\n%s", probs, first)
	}
	if got := []DocGroup{{"plan_it", "Plan it", "gray"}, {"plan_it_2", "Plan it", "red"}, {"group", "***", "pink"}}; !reflect.DeepEqual(doc.Groups, got) {
		t.Errorf("groups %+v", doc.Groups)
	}
	if doc.Steps[0].Group != "plan_it_2" || doc.Steps[2].Group != "plan_it" || doc.Steps[3].Group != "" {
		t.Errorf("step groups %q %q %q", doc.Steps[0].Group, doc.Steps[2].Group, doc.Steps[3].Group)
	}
	second, err := marshalDoc(*doc)
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) {
		t.Fatalf("export, import, marshal changed the file:\n--- first\n%s--- second\n%s", first, second)
	}
	if strings.Contains(string(first), "color: gray") {
		t.Errorf("the default colour must be left out:\n%s", first)
	}
	// Export is deterministic.
	again, _ := ExportWorkflowYAML(w, steps, links, callee, groups)
	if string(again) != string(first) {
		t.Error("two exports differ")
	}
}

func TestWorkflowYAMLOutputsRoundTrip(t *testing.T) {
	w, steps, links, callee := yamlFixture()
	steps[0].OutputFields = outputFieldsJSON([]OutputField{
		{Name: "children", Label: "Children", Type: "object", List: true, Fields: []OutputSubField{{Name: "id", Label: "Id", Type: "text"}}},
		{Name: "size", Label: "Size", Type: "number"},
	})
	w.Outputs = outputsJSON([]WorkflowDeclaredOutput{
		{Name: "kids", Label: "Kids", Description: "The children.", From: "steps.assess_size.output.children", Type: "object", List: true, Fields: []OutputSubField{{Name: "id", Label: "Id", Type: "text"}}},
		{Name: "size", Label: "Size", From: "steps.assess_size.output.size", Type: "number"},
		{Name: "how", Label: "How", From: "steps.assess_size.answer", Type: "text"},
		{Name: "n", Label: "N", From: "steps.fan_out.output.count", Type: "number"},
	})
	first, err := ExportWorkflowYAML(w, steps, links, callee, nil)
	if err != nil {
		t.Fatal(err)
	}
	doc, probs := ImportWorkflowYAML(first)
	if len(probs) > 0 {
		t.Fatalf("import refused its own export: %v\n%s", probs, first)
	}
	if len(doc.Outputs) != 4 || doc.Outputs[0].Fields[0].Name != "id" || doc.Outputs[1].Type != "number" {
		t.Fatalf("outputs %+v", doc.Outputs)
	}
	second, _ := marshalDoc(*doc)
	if string(first) != string(second) {
		t.Fatalf("export, import, marshal changed the file:\n--- first\n%s--- second\n%s", first, second)
	}
}

func TestWorkflowYAMLApprovalGateRoundTrip(t *testing.T) {
	w := sqlc.Workflow{ID: yid(1), Name: "Gate"}
	steps := []stepRow{
		{WorkflowStep: sqlc.WorkflowStep{ID: yid(10), Name: "Work", Prompt: "do", Kind: kindPrompt, OutputFields: outputFieldsJSON([]OutputField{{Name: "plan", Label: "Plan", Type: "text"}})}},
		{WorkflowStep: sqlc.WorkflowStep{ID: yid(11), Name: "OK?", Kind: kindApproval, Prompt: "Check {{ steps.work.output.plan }}", ShowOutputs: showOutputsJSON([]string{"steps.work.output.plan"}),
			OutputFields: outputFieldsJSON([]OutputField{{Name: "reason", Label: "Reason", Type: "text"}})},
			Answers: []sqlc.WorkflowStepAnswer{{ID: yid(20), Label: "Yes"}, {ID: yid(21), Label: "No", Condition: "if wrong"}}},
	}
	links := []sqlc.WorkflowStepLink{{FromStepID: yid(10), ToStepID: yid(11)}, {FromStepID: yid(11), AnswerID: yid(21), ToStepID: yid(10)}}
	first, err := ExportWorkflowYAML(w, steps, links, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	doc, probs := ImportWorkflowYAML(first)
	if len(probs) > 0 {
		t.Fatalf("%v\n%s", probs, first)
	}
	g := doc.Steps[1]
	if g.Kind != kindApproval || g.Prompt != "Check {{ steps.work.output.plan }}" || !reflect.DeepEqual(g.Show, []string{"steps.work.output.plan"}) ||
		len(g.OutputFields) != 1 || len(g.Answers) != 2 || g.Answers[1].Condition != "if wrong" || g.Answers[1].Next == nil {
		t.Fatalf("gate lost settings: %+v", g)
	}
	second, _ := marshalDoc(*doc)
	if string(first) != string(second) {
		t.Fatalf("changed:\n%s\n%s", first, second)
	}
}

func problemPaths(probs []Problem) string {
	var out []string
	for _, p := range probs {
		out = append(out, p.Path)
	}
	return strings.Join(out, ",")
}

func TestWorkflowYAMLCompositionProblemsAreAllListed(t *testing.T) {
	_, probs := ImportWorkflowYAML([]byte(`version: 1
name: X
outputs:
  - {name: Bad Name, label: L, from: steps.a.output.r}
  - {name: ok, label: "", from: steps.a.output.r}
  - {name: ok, label: Twice, from: steps.a.output.r}
  - {name: nowhere, label: N, from: steps.zzz.output.r}
  - {name: nofield, label: N, from: steps.a.output.nope}
  - {name: wrong, label: N, from: steps.a.output.r, type: number}
  - {name: bad_from, label: N, from: nonsense}
  - {name: fields, label: N, from: steps.a.output.r, fields: [{name: x, label: X, type: text}]}
groups:
  - {key: g, label: " "}
  - {key: g, label: Two, color: mauve}
  - {key: "Not A Key", label: Three}
steps:
  - key: a
    name: A
    prompt: p
    group: missing
    output_fields:
      - {name: r, label: R, type: text}
  - key: b
    name: B
    prompt: p
    group: g
`))
	// Groups, then the steps, then the outputs (which are checked against the steps).
	want := "groups[0].label,groups[1].key,groups[1].color,groups[2].key,steps[0].group," +
		"outputs[0].name,outputs[1].label,outputs[2].name,outputs[3].from,outputs[4].from,outputs[5].type,outputs[6].from,outputs[7].fields"
	if got := problemPaths(probs); got != want {
		t.Fatalf("problems:\n got %s\nwant %s\n%v", got, want, probs)
	}
}

func TestWorkflowYAMLGroupAndOutputCaps(t *testing.T) {
	var b strings.Builder
	b.WriteString("version: 1\nname: X\noutputs:\n")
	for i := 0; i <= maxWorkflowOutputs; i++ {
		b.WriteString("  - {name: o" + string(rune('a'+i)) + ", label: L, from: steps.a.output.r}\n")
	}
	b.WriteString("groups:\n")
	for i := 0; i <= maxWorkflowGroups; i++ {
		b.WriteString("  - {key: g" + string(rune('a'+i%26)) + string(rune('a'+i/26)) + ", label: G}\n")
	}
	b.WriteString("steps:\n  - key: a\n    name: A\n    prompt: p\n    output_fields:\n      - {name: r, label: R, type: text}\n")
	_, probs := ImportWorkflowYAML([]byte(b.String()))
	if g := problemPaths(probs); g != "groups,outputs" {
		t.Fatalf("problems %s: %v", g, probs)
	}
}

// The outputs taken from a called workflow are checked by the importer, which
// knows what the organization's workflows declare, as the route does.
func TestPlanImportChecksOutputsAgainstTheCallee(t *testing.T) {
	file := `version: 1
name: Caller
outputs:
  - {name: got, label: Got, from: steps.call.output.answer, type: text}
  - {name: self, label: Self, from: steps.again.output.got, type: text}
steps:
  - key: call
    name: Call
    kind: sub_workflow
    workflow: Helper
  - key: again
    name: Again
    kind: sub_workflow
    workflow: Caller
`
	doc, probs := ImportWorkflowYAML([]byte(file))
	if len(probs) > 0 {
		t.Fatalf("the format alone refuses: %v", probs)
	}
	org := yid(7)
	existing := map[string]pgtype.UUID{"helper": yid(8)}
	plan, probs, err := planImport(doc, org, "me", existing, map[string][]WorkflowDeclaredOutput{"helper": {{Name: "answer", Label: "A", Type: "text"}}}, "Caller")
	if err != nil || len(probs) > 0 {
		t.Fatalf("%v %v", err, probs)
	}
	if got := outputsOf(plan.Workflow.Outputs); len(got) != 2 || got[1].From != "steps.again.output.got" || got[1].Type != "text" {
		t.Fatalf("outputs %+v", got)
	}
	// The callee lacks the output, or declares another type.
	for name, c := range map[string][]WorkflowDeclaredOutput{"none": nil, "type": {{Name: "answer", Label: "A", Type: "number"}}} {
		doc, _ := ImportWorkflowYAML([]byte(file))
		_, probs, err = planImport(doc, org, "me", existing, map[string][]WorkflowDeclaredOutput{"helper": c}, "Caller")
		if err != nil || problemPaths(probs) != "outputs[0].from,outputs[1].from" && problemPaths(probs) != "outputs[0].type,outputs[1].from" {
			t.Errorf("%s: %v %v", name, err, probs)
		}
	}
}

func TestWorkflowYAMLExportLeavesOutStaleOutputs(t *testing.T) {
	w, steps, links, callee := yamlFixture()
	steps[0].OutputFields = outputFieldsJSON([]OutputField{{Name: "size", Label: "Size", Type: "number"}})
	w.Outputs = outputsJSON([]WorkflowDeclaredOutput{
		{Name: "size", Label: "Size", From: "steps.assess_size.output.size", Type: "number"},
		{Name: "gone_step", Label: "G", From: "steps.deleted.output.x", Type: "text"},
		{Name: "gone_field", Label: "G", From: "steps.assess_size.output.nope", Type: "text"},
		{Name: "retyped", Label: "R", From: "steps.assess_size.output.size", Type: "text"},
		{Name: "kept", Label: "K", From: "steps.docs.output.result", Type: "text"},
	})
	b, err := ExportWorkflowYAML(w, steps, links, callee, nil)
	if err != nil {
		t.Fatal(err)
	}
	doc, probs := ImportWorkflowYAML(b)
	if len(probs) > 0 {
		t.Fatalf("an export must re-import: %v\n%s", probs, b)
	}
	var names []string
	for _, o := range doc.Outputs {
		names = append(names, o.Name)
	}
	if strings.Join(names, ",") != "size,kept" {
		t.Fatalf("outputs %v", names)
	}
}

// A field that belongs to an answer (IMM-3195) names the answer by label in the
// file; the import gives it the id of the answer it creates, and export then
// import is the same file.
func TestWorkflowYAMLAnswerFieldsRoundTrip(t *testing.T) {
	w := sqlc.Workflow{ID: yid(1), Name: "Review"}
	yes, no := uuidString(yid(20)), uuidString(yid(21))
	steps := []stepRow{
		{WorkflowStep: sqlc.WorkflowStep{ID: yid(10), Name: "Review", Prompt: "check", Kind: kindPrompt, OutputFields: outputFieldsJSON([]OutputField{
			{Name: "summary", Label: "Summary", Type: fieldText}, {Name: "plan", Label: "Plan", Type: fieldText, List: true, AnswerID: yes}, {Name: "reason", Label: "Reason", Type: fieldText, AnswerID: no},
		})}, Answers: []sqlc.WorkflowStepAnswer{{ID: yid(20), Label: "Approved"}, {ID: yid(21), Label: "Rejected"}}},
	}
	first, err := ExportWorkflowYAML(w, steps, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(first), "answer: Approved") || !strings.Contains(string(first), "answer: Rejected") {
		t.Fatalf("export does not name the answers:\n%s", first)
	}
	doc, probs := ImportWorkflowYAML(first)
	if len(probs) > 0 {
		t.Fatalf("%v\n%s", probs, first)
	}
	if f := doc.Steps[0].OutputFields; len(f) != 3 || f[0].Answer != "" || f[1].Answer != "Approved" || f[2].Answer != "Rejected" {
		t.Fatalf("fields = %+v", f)
	}
	second, _ := marshalDoc(*doc)
	if string(first) != string(second) {
		t.Fatalf("changed:\n%s\n%s", first, second)
	}
	plan, probs, err := planImport(doc, yid(7), "me", nil, nil, "Review")
	if err != nil || len(probs) > 0 {
		t.Fatalf("%v %v", err, probs)
	}
	st := plan.Steps[0]
	of := st.In.OutputFields
	if of[0].AnswerID != "" || of[1].AnswerID != uuidString(st.AnswerIDs[0]) || of[2].AnswerID != uuidString(st.AnswerIDs[1]) {
		t.Errorf("planned fields %+v, answers %v", of, st.AnswerIDs)
	}
}

func TestWorkflowYAMLAnswerFieldProblems(t *testing.T) {
	file := `version: 1
name: R
steps:
  - key: a
    name: A
    prompt: p
    output_fields:
      - {name: r, label: R, type: text, answer: rejected}
      - {name: s, label: S, type: text, answer: Maybe}
    answers:
      - {key: rej, label: Rejected}
  - key: g
    name: G
    kind: approval
    prompt: ok?
    output_fields:
      - {name: w, label: W, type: text, answer: Yes}
    answers:
      - {key: y, label: "Yes"}
`
	doc, probs := ImportWorkflowYAML([]byte(file))
	if got := problemPaths(probs); got != "steps[0].output_fields[1].answer,steps[1].output_fields[0].answer" {
		t.Fatalf("problems %s: %v", got, probs)
	}
	// A label is matched ignoring case and written as the answer spells it.
	if doc != nil && doc.Steps[0].OutputFields[0].Answer != "Rejected" {
		t.Errorf("answer = %q", doc.Steps[0].OutputFields[0].Answer)
	}
}
