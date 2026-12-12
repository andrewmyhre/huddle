package server

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// For-each bodies in the YAML format (IMM-3223, ADR 0006 section 3.7): a body
// exports nested under its for-each, imports as body steps with
// parent_step_id, and `next` stays within its list.

// bodiesFixture is the export of bodiesRows: a top-level group, a call-form
// for-each, and a for-each whose body holds a Repeat, an approval gate, a
// group of its own and a nested for-each with a body. The gate, the nested
// for-each and its body step yield (IMM-3222). A body step carries a skill,
// a profile, a canvas place and output fields, the gate shows one of them, and
// a body Workflow step has inputs (IMM-3240), so every field a step can have
// is written inside a body.
const bodiesFixture = `version: 1
name: Bodies
groups:
  - key: outer
    label: Outer
  - key: inner
    label: Inner
    color: blue
steps:
  - key: split
    name: Split
    prompt: Split.
    group: outer
    next: each_issue
  - key: each_issue
    name: Each issue
    kind: for_each
    group: outer
    list: steps.split.output.issues
    concurrency: 2
    steps:
      - key: plan
        name: Plan
        prompt: Plan {{item.id}}.
        skill: triage
        profile: coder
        canvas:
          x: 40
          "y": 80
        group: inner
        output_fields:
          - name: summary
            label: Summary
            type: text
        next: check
      - key: check
        name: Check
        prompt: Check.
        group: inner
        answers:
          - key: done
            label: Done
            next: approve
        next: plan
      - key: approve
        name: Approve
        kind: approval
        prompt: Ship {{item.id}}?
        show:
          - steps.plan.output.summary
        yield: true
        answers:
          - key: "yes"
            label: "Yes"
            next: each_part
          - key: "no"
            label: "No"
            next: []
      - key: each_part
        name: Each part
        kind: for_each
        list: steps.split.output.issues
        yield: true
        steps:
          - key: part
            name: Part
            prompt: Do {{item}}.
            yield: true
            next: implement
          - key: implement
            name: Implement
            kind: sub_workflow
            workflow: Helper
            inputs:
              issue: '{{item}}'
    next: [call_each, wrap_up]
  - key: call_each
    name: Call each
    kind: for_each
    workflow: Helper
    inputs:
      issue: '{{item}}'
    list: steps.split.output.issues
    next: wrap_up
  - key: wrap_up
    name: Wrap up
    kind: join
`

// bodiesRows are the stored rows bodiesFixture is the export of, in an order
// the editor could leave them: a body step created after the steps that
// follow its for-each, so the export must not list rows by position alone.
func bodiesRows() (sqlc.Workflow, []stepRow, []sqlc.WorkflowStepLink, map[pgtype.UUID]string, []sqlc.WorkflowStepGroup) {
	w := sqlc.Workflow{ID: yid(1), Name: "Bodies"}
	groups := []sqlc.WorkflowStepGroup{{ID: yid(90), Label: "Outer", Color: defaultGroupColor}, {ID: yid(91), Label: "Inner", Color: "blue"}}
	row := func(id byte, name, kind, prompt string, parent byte) stepRow {
		r := stepRow{WorkflowStep: sqlc.WorkflowStep{ID: yid(id), Name: name, Kind: kind, Prompt: prompt, Concurrency: 1, JoinRule: joinAllSucceed}}
		if parent != 0 {
			r.ParentStepID = yid(parent)
		}
		return r
	}
	split := row(10, "Split", kindPrompt, "Split.", 0)
	split.GroupID = yid(90)
	each := row(11, "Each issue", kindForEach, "", 0)
	each.ListPath, each.Concurrency, each.GroupID = "steps.split.output.issues", 2, yid(90)
	plan := row(20, "Plan", kindPrompt, "Plan {{item.id}}.", 11)
	plan.GroupID = yid(91)
	plan.SkillName, plan.ProfileName = "triage", "coder"
	plan.CanvasX, plan.CanvasY = pgtype.Float8{Float64: 40, Valid: true}, pgtype.Float8{Float64: 80, Valid: true}
	plan.OutputFields = outputFieldsJSON([]OutputField{{Name: "summary", Label: "Summary", Type: fieldText}})
	check := row(21, "Check", kindPrompt, "Check.", 11)
	check.GroupID = yid(91)
	check.Answers = []sqlc.WorkflowStepAnswer{{ID: yid(40), Label: "Done"}}
	approve := row(22, "Approve", kindApproval, "Ship {{item.id}}?", 11)
	approve.Answers = []sqlc.WorkflowStepAnswer{{ID: yid(41), Label: "Yes"}, {ID: yid(42), Label: "No"}}
	approve.Yield = true
	approve.ShowOutputs = showOutputsJSON([]string{"steps.plan.output.summary"})
	part := row(24, "Each part", kindForEach, "", 11)
	part.ListPath, part.Yield = "steps.split.output.issues", true
	inner := row(30, "Part", kindPrompt, "Do {{item}}.", 24)
	inner.Yield = true
	impl := row(31, "Implement", kindSubWorkflow, "", 24)
	impl.CallWorkflowID = yid(2)
	impl.InputMap = inputMapJSON(map[string]string{"issue": "{{item}}"})
	call := row(12, "Call each", kindForEach, "", 0)
	call.CallWorkflowID, call.ListPath = yid(2), "steps.split.output.issues"
	call.InputMap = inputMapJSON(map[string]string{"issue": "{{item}}"})
	wrap := row(13, "Wrap up", kindJoin, "", 0)
	steps := []stepRow{split, each, plan, check, call, wrap, approve, part, inner, impl}
	links := []sqlc.WorkflowStepLink{
		{FromStepID: yid(10), ToStepID: yid(11)},
		{FromStepID: yid(11), ToStepID: yid(12)},
		{FromStepID: yid(11), ToStepID: yid(13)},
		{FromStepID: yid(12), ToStepID: yid(13)},
		{FromStepID: yid(20), ToStepID: yid(21)},
		{FromStepID: yid(21), ToStepID: yid(20)}, // the Repeat goes round
		{FromStepID: yid(21), AnswerID: yid(40), ToStepID: yid(22)},
		{FromStepID: yid(22), AnswerID: yid(41), ToStepID: yid(24)},
		{FromStepID: yid(22), AnswerID: yid(42)}, // End ends the item
		{FromStepID: yid(30), ToStepID: yid(31)},
		// Older rows that cross a scope: left out of the export.
		{FromStepID: yid(20), AnswerID: pgtype.UUID{}, ToStepID: yid(13)},
		{FromStepID: yid(30), ToStepID: yid(22)},
	}
	return w, steps, links, map[pgtype.UUID]string{yid(2): "Helper"}, groups
}

func TestWorkflowYAMLExportsBodiesNested(t *testing.T) {
	w, steps, links, callee, groups := bodiesRows()
	got, err := ExportWorkflowYAML(w, steps, links, callee, groups)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != bodiesFixture {
		t.Fatalf("export:\n%s\nwant:\n%s", got, bodiesFixture)
	}
	// The same rows in another order export the same file.
	rev := append([]stepRow(nil), steps...)
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	// Reversed rows keep each scope's own order reversed, so only the
	// keys and nesting are compared: every step is under the same parent.
	again, err := ExportWorkflowYAML(w, rev, links, callee, groups)
	if err != nil {
		t.Fatal(err)
	}
	doc, probs := ImportWorkflowYAML(again)
	if len(probs) > 0 {
		t.Fatalf("%v\n%s", probs, again)
	}
	parents := map[string]string{}
	var walk func(list []DocStep, parent string)
	walk = func(list []DocStep, parent string) {
		for _, s := range list {
			parents[s.Key] = parent
			walk(s.Steps, s.Key)
		}
	}
	walk(doc.Steps, "")
	for k, want := range map[string]string{"split": "", "each_issue": "", "plan": "each_issue", "approve": "each_issue", "each_part": "each_issue", "part": "each_part", "call_each": ""} {
		if parents[k] != want {
			t.Errorf("%s is under %q, want %q", k, parents[k], want)
		}
	}
}

func TestWorkflowYAMLBodiesRoundTrip(t *testing.T) {
	doc, probs := ImportWorkflowYAML([]byte(bodiesFixture))
	if len(probs) > 0 {
		t.Fatalf("%v", probs)
	}
	again, err := marshalDoc(*doc)
	if err != nil {
		t.Fatal(err)
	}
	if string(again) != bodiesFixture {
		t.Fatalf("import then marshal changed the file:\n%s", again)
	}
}

// The plan writes the steps depth first with the parent of each body step,
// and links resolve within their scope.
func TestWorkflowImportPlansBodies(t *testing.T) {
	doc, probs := ImportWorkflowYAML([]byte(bodiesFixture))
	if len(probs) > 0 {
		t.Fatalf("%v", probs)
	}
	plan, probs, err := planImport(doc, yid(3), testSub, map[string]pgtype.UUID{"helper": yid(2)}, nil, "Bodies")
	if err != nil || len(probs) > 0 {
		t.Fatalf("%v %v", err, probs)
	}
	var names, paths []string
	ids := map[string]pgtype.UUID{}
	for _, st := range plan.Steps {
		names = append(names, st.In.Name)
		paths = append(paths, st.Path)
		ids[st.In.Name] = st.In.ID
	}
	if got := strings.Join(names, ","); got != "Split,Each issue,Plan,Check,Approve,Each part,Part,Implement,Call each,Wrap up" {
		t.Fatalf("order %s", got)
	}
	if got := strings.Join(paths, ","); got != "steps[0],steps[1],steps[1].steps[0],steps[1].steps[1],steps[1].steps[2],steps[1].steps[3],steps[1].steps[3].steps[0],steps[1].steps[3].steps[1],steps[2],steps[3]" {
		t.Fatalf("paths %s", got)
	}
	parent := map[string]pgtype.UUID{}
	for _, st := range plan.Steps {
		parent[st.In.Name] = st.In.Parent
	}
	for name, want := range map[string]pgtype.UUID{"Split": {}, "Each issue": {}, "Plan": ids["Each issue"], "Approve": ids["Each issue"], "Each part": ids["Each issue"], "Part": ids["Each part"], "Implement": ids["Each part"], "Call each": {}} {
		if parent[name] != want {
			t.Errorf("%s parent %v, want %v", name, parent[name], want)
		}
	}
	// yield: true is planned on its step only (IMM-3222).
	var yielding []string
	for _, st := range plan.Steps {
		if st.In.Yield {
			yielding = append(yielding, st.In.Name)
		}
	}
	if got := strings.Join(yielding, ","); got != "Approve,Each part,Part" {
		t.Errorf("yielding steps %s", got)
	}
	if probs := checkPlanScopes(plan); len(probs) > 0 {
		t.Errorf("scope problems in a good plan: %v", probs)
	}
}

func TestWorkflowImportPlanScopesBackstop(t *testing.T) {
	doc, probs := ImportWorkflowYAML([]byte(bodiesFixture))
	if len(probs) > 0 {
		t.Fatalf("%v", probs)
	}
	plan, _, err := planImport(doc, yid(3), testSub, map[string]pgtype.UUID{"helper": yid(2)}, nil, "Bodies")
	if err != nil {
		t.Fatal(err)
	}
	// A link from a body step to a top-level step, which the file's checks
	// refuse first, is refused by checkLinkEnds too.
	plan.Links = append(plan.Links, importLink{From: plan.Steps[2].In.ID, To: plan.Steps[0].In.ID})
	// And a body under a for-each that calls a workflow, by checkStepScope.
	plan.Steps[9].In.Parent = plan.Steps[8].In.ID
	got := checkPlanScopes(plan)
	want := map[string]string{"steps[1].steps[0].next": errLinkScope.Error(), "steps[3]": errParentCalls.Error()}
	for _, p := range got {
		if want[p.Path] == p.Message {
			delete(want, p.Path)
		}
	}
	if len(want) > 0 {
		t.Errorf("missing %v in %v", want, got)
	}
}

func TestWorkflowYAMLBodyProblems(t *testing.T) {
	deep := func(levels int) string {
		var b strings.Builder
		b.WriteString("version: 1\nname: F\nsteps:\n")
		ind := "  "
		for i := 0; i < levels; i++ {
			b.WriteString(ind + "- key: l" + strings.Repeat("x", i) + "\n" + ind + "  name: L" + strings.Repeat("x", i) + "\n" + ind + "  kind: for_each\n" + ind + "  steps:\n")
			ind += "    "
		}
		b.WriteString(ind + "- {key: leaf, name: Leaf}\n")
		return b.String()
	}
	body := func(inner, after string) string {
		return "version: 1\nname: F\nsteps:\n  - key: top\n    name: Top\n  - key: each\n    name: Each\n    kind: for_each\n    steps:\n" + inner + after
	}
	cases := []struct {
		name, yaml, path, msg string
	}{
		{"next out of the body", body("      - {key: a, name: A, next: top}\n", ""), "steps[1].steps[0].next", "steps[0] in another scope"},
		{"answer next out of the body", body("      - key: a\n        name: A\n        answers: [{key: ok, label: OK, next: [a, top]}]\n", ""), "steps[1].steps[0].answers[0].next[1]", "in another scope"},
		{"next into a body", body("      - {key: a, name: A}\n", "  - {key: c, name: C, next: a}\n"), "steps[2].next", "steps[1].steps[0] in another scope"},
		{"next into a sibling body", body("      - {key: a, name: A}\n", "  - key: other\n    name: Other\n    kind: for_each\n    steps:\n      - {key: b, name: B, next: a}\n"), "steps[2].steps[0].next", "in another scope"},
		{"too deep", deep(5), "steps[0].steps[0].steps[0].steps[0].steps[0].steps", "at most 4 deep"},
		{"call and body", "version: 1\nname: F\nsteps:\n  - key: each\n    name: Each\n    kind: for_each\n    workflow: Other\n    steps:\n      - {key: a, name: A}\n", "steps[0].steps", "not both"},
		{"inputs and body", "version: 1\nname: F\nsteps:\n  - key: each\n    name: Each\n    kind: for_each\n    inputs: {a: b}\n    steps:\n      - {key: a, name: A}\n", "steps[0].steps", "not both"},
		{"body on a prompt step", "version: 1\nname: F\nsteps:\n  - key: p\n    name: P\n    steps:\n      - {key: a, name: A}\n", "steps[0].steps", "only a for_each"},
		{"key twice across scopes", body("      - {key: top, name: A}\n", ""), "steps[1].steps[0].key", "also the key of steps[0]"},
		{"name twice across scopes", body("      - {key: a, name: top}\n", ""), "steps[1].steps[0].name", "also the name of steps[0]"},
		{"unknown field in a body", body("      - {key: a, name: A, colour: red}\n", ""), "steps[1].steps[0].colour", "unknown field"},
		{"bad field in a body", body("      - {key: a, name: A, kind: join, prompt: hi}\n", ""), "steps[1].steps[0].prompt", "join step has no prompt"},
		{"group across scopes", "version: 1\nname: F\ngroups: [{key: g, label: G}]\nsteps:\n  - {key: top, name: Top, group: g}\n  - key: each\n    name: Each\n    kind: for_each\n    steps:\n      - {key: a, name: A, group: g}\n", "steps[1].steps[0].group", "share one scope"},
		{"yield at the top", "version: 1\nname: F\nsteps:\n  - {key: a, name: A, yield: true}\n", "steps[0].yield", "only a step inside a for-each body can yield"},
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
			t.Fatalf("want a problem at %q containing %q, got %v\n%s", tc.path, tc.msg, probs, tc.yaml)
		})
	}
	// Four levels is the limit, not over it; yield: false is no yield.
	if _, probs := ImportWorkflowYAML([]byte(deep(4))); len(probs) > 0 {
		t.Errorf("four levels refused: %v", probs)
	}
	if _, probs := ImportWorkflowYAML([]byte(body("      - {key: a, name: A, yield: false, next: b}\n      - {key: b, name: B}\n", "    next: top\n"))); len(probs) > 0 {
		t.Errorf("a body with links in scope refused: %v", probs)
	}
}

// Through the routes: import, export and import again keep the bodies, and a
// cross-scope next is the 400 problem list with the path.
func TestWorkflowImportBodiesThroughTheAPI(t *testing.T) {
	rig := newWorkflowRig(t)
	rig.create(rig.orgA, "Helper", "")
	rec := rig.importYAML(rig.orgA, bodiesFixture)
	rig.want(rec, 201)
	w := decodeWorkflow(t, rec.Body.String())
	exp := rig.export(rig.orgA, w.ID)
	rig.want(exp, 200)
	if exp.Body.String() != bodiesFixture {
		t.Fatalf("export differs:\n%s", exp.Body)
	}
	rec = rig.importYAML(rig.orgA, exp.Body.String())
	rig.want(rec, 201)
	w2 := decodeWorkflow(t, rec.Body.String())
	exp2 := rig.export(rig.orgA, w2.ID)
	if want := strings.Replace(bodiesFixture, "name: Bodies", "name: Bodies (2)", 1); exp2.Body.String() != want {
		t.Fatalf("second export differs:\n%s", exp2.Body)
	}

	bad := strings.Replace(bodiesFixture, "            next: []\n", "            next: wrap_up\n", 1)
	rec = rig.importYAML(rig.orgA, bad)
	rig.want(rec, 400)
	if !strings.Contains(rec.Body.String(), "body.steps[1].steps[2].answers[1].next") || !strings.Contains(rec.Body.String(), "another scope") {
		t.Fatalf("problem body %s", rec.Body)
	}
}

// What an inconsistent row holds that the import would refuse is left out of
// the export (IMM-3240), so the file imports: a group spanning scopes keeps
// only the members in the scope of its first member, and a for-each with both
// body steps and a callee keeps its body.
func TestWorkflowYAMLExportDropsWhatImportRefuses(t *testing.T) {
	w := sqlc.Workflow{ID: yid(1), Name: "Mixed"}
	groups := []sqlc.WorkflowStepGroup{{ID: yid(90), Label: "G", Color: defaultGroupColor}}
	top := stepRow{WorkflowStep: sqlc.WorkflowStep{ID: yid(10), Name: "Top", Kind: kindPrompt, GroupID: yid(90), Concurrency: 1}}
	each := stepRow{WorkflowStep: sqlc.WorkflowStep{ID: yid(11), Name: "Each", Kind: kindForEach, ListPath: "steps.top.output.l", CallWorkflowID: yid(2), InputMap: inputMapJSON(map[string]string{"a": "{{item}}"}), GroupID: yid(90), Concurrency: 1}}
	inner := stepRow{WorkflowStep: sqlc.WorkflowStep{ID: yid(20), Name: "Inner", Kind: kindPrompt, ParentStepID: yid(11), GroupID: yid(90), Concurrency: 1}}
	got, err := ExportWorkflowYAML(w, []stepRow{top, each, inner}, nil, map[pgtype.UUID]string{yid(2): "Helper"}, groups)
	if err != nil {
		t.Fatal(err)
	}
	doc, probs := ImportWorkflowYAML(got)
	if len(probs) > 0 {
		t.Fatalf("import refused the export: %v\n%s", probs, got)
	}
	e := doc.Steps[1]
	if doc.Steps[0].Group != "g" || e.Group != "g" || e.Steps[0].Group != "" {
		t.Errorf("groups: top %q, each %q, inner %q; want the body member dropped", doc.Steps[0].Group, e.Group, e.Steps[0].Group)
	}
	if e.Workflow != "" || len(e.Inputs) > 0 || len(e.Steps) != 1 {
		t.Errorf("for-each kept workflow %q inputs %v with %d body steps", e.Workflow, e.Inputs, len(e.Steps))
	}
	// The legitimate case (IMM-3249): a for-each whose callee was cleared
	// (null) but whose input_map was left behind, with a body. The leftover
	// mapping is dropped, so the file imports.
	bare := stepRow{WorkflowStep: sqlc.WorkflowStep{ID: yid(12), Name: "Bare", Kind: kindForEach, ListPath: "steps.top.output.l", InputMap: inputMapJSON(map[string]string{"a": "{{item}}"}), Concurrency: 1}}
	under := stepRow{WorkflowStep: sqlc.WorkflowStep{ID: yid(21), Name: "Under", Kind: kindPrompt, ParentStepID: yid(12), Concurrency: 1}}
	got, err = ExportWorkflowYAML(w, []stepRow{top, bare, under}, nil, nil, groups)
	if err != nil {
		t.Fatal(err)
	}
	doc, probs = ImportWorkflowYAML(got)
	if len(probs) > 0 {
		t.Fatalf("import refused the export of a leftover input_map: %v\n%s", probs, got)
	}
	if b := doc.Steps[1]; b.Workflow != "" || len(b.Inputs) > 0 || len(b.Steps) != 1 {
		t.Errorf("for-each with a null callee kept workflow %q inputs %v with %d body steps", b.Workflow, b.Inputs, len(b.Steps))
	}
}
