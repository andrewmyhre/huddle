package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/harness/runtime"
)

// Workflow composition (IMM-3164, ADR 0005): templates and paths, the graph
// warnings of the new step kinds, the parallel-link rules, the step routes'
// kind fields, and the refusal to start a run the engine cannot execute.

func TestStepSlug(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"Assess size": "assess_size", "  Split!! the issue ": "split_the_issue", "a-b": "a_b", "Ünï": "n", "***": ""} {
		if got := stepSlugOf(in); got != want {
			t.Errorf("stepSlugOf(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseTemplate(t *testing.T) {
	t.Parallel()
	refs, err := templateRefs("Fix {{ issue }} per {{steps.assess_size.output.children.0}} and {{item.id}} {{item}} {{item_index}} {{steps.a.answer}}")
	if err != nil {
		t.Fatal(err)
	}
	want := []templateRef{
		{Kind: refInput, Name: "issue"},
		{Kind: refStep, Name: "assess_size", Path: []string{"output", "children", "0"}},
		{Kind: refItem, Path: []string{"id"}},
		{Kind: refItem},
		{Kind: refItemIndex},
		{Kind: refStep, Name: "a", Path: []string{"answer"}},
	}
	if len(refs) != len(want) {
		t.Fatalf("refs = %+v", refs)
	}
	for i := range want {
		if refs[i].Kind != want[i].Kind || refs[i].Name != want[i].Name || strings.Join(refs[i].Path, ".") != strings.Join(want[i].Path, ".") {
			t.Errorf("ref %d = %+v, want %+v", i, refs[i], want[i])
		}
	}
	if refs, err := templateRefs("no expressions } here {"); err != nil || len(refs) != 0 {
		t.Errorf("a lone brace is text: %v, %v", refs, err)
	}
	// A step slug may start with a digit ("2. Review" is 2_review); only the
	// path after it follows the key rule.
	if refs, err := templateRefs("{{steps.2_review.output.n}} {{ steps.10.answer }}"); err != nil || len(refs) != 2 ||
		refs[0].Name != "2_review" || strings.Join(refs[0].Path, ".") != "output.n" || refs[1].Name != "10" || strings.Join(refs[1].Path, ".") != "answer" {
		t.Errorf("a slug that starts with a digit: %+v, %v", refs, err)
	}
	if lp, err := parseListPath("steps.3_plan.output.ids"); err != nil || lp.Name != "3_plan" {
		t.Errorf("a list path through a digit slug: %+v, %v", lp, err)
	}
	for _, bad := range []string{"{{steps.A.x}}", "{{steps.a-b.x}}", "{{steps.2_review}}", "{{steps.2_review.}}", "{{", "a {{ b", "{{}}", "{{ Upper }}", "{{steps.x}}", "{{steps.X.y}}", "{{steps.a.b c}}", "{{item.}}", "{{item.1x}}", "{{a b}}", "{{steps..y}}"} {
		if _, err := parseTemplate(bad); err == nil {
			t.Errorf("%q must not parse", bad)
		}
	}
}

func TestParseListPath(t *testing.T) {
	t.Parallel()
	r, err := parseListPath("steps.split.output.leaves")
	if err != nil || r.Kind != refStep || r.Name != "split" || strings.Join(r.Path, ".") != "output.leaves" {
		t.Errorf("parseListPath = %+v, %v", r, err)
	}
	for _, bad := range []string{"", "{{steps.split.output.leaves}}", "split.output", "steps.split", "item.x", "steps.split.out put"} {
		if _, err := parseListPath(bad); err == nil {
			t.Errorf("%q must not be a list path", bad)
		}
	}
}

func TestRenderTemplate(t *testing.T) {
	t.Parallel()
	stored := json.RawMessage(`{"answer":"Split","output":{"children":["A-1","A-2"],"count":2,"ok":true,"note":"x {{issue}}","none":null}}`)
	sc := templateScope{
		Inputs: map[string]string{"issue": "ISS-9", "item": "from input"},
		Steps: func(slug string) (json.RawMessage, bool) {
			if slug == "assess_size" {
				return stored, true
			}
			return nil, false
		},
	}
	for in, want := range map[string]string{
		"{{issue}}":                               "ISS-9",
		"{{ steps.assess_size.answer }}":          "Split",
		"{{steps.assess_size.output.children.1}}": "A-2",
		"{{steps.assess_size.output.children}}":   `["A-1","A-2"]`,
		"{{steps.assess_size.output.count}}":      "2",
		"{{steps.assess_size.output.ok}}":         "true",
		"{{steps.assess_size.output.none}}":       "",
		"{{steps.assess_size.output.missing}}":    "",
		"{{steps.assess_size.output.children.9}}": "",
		"{{steps.nobody.answer}}":                 "",
		"a {{steps.assess_size.output.note}} b":   "a x {{issue}} b",
		"{{item}}":                                "from input",
		"{{item_index}}":                          "",
		"plain } text":                            "plain } text",
		"{{missing_input}}":                       "",
	} {
		got, err := renderTemplate(in, sc)
		if err != nil || got != want {
			t.Errorf("renderTemplate(%q) = %q, %v, want %q", in, got, err, want)
		}
	}
	// Inside a for-each, item shadows an input named item.
	sc.HasItem, sc.ItemIndex = true, 3
	sc.Item = map[string]any{"id": "ISS-1", "tags": []any{"a", "b"}, "n": float64(7)}
	for in, want := range map[string]string{
		"{{item}}":        `{"id":"ISS-1","n":7,"tags":["a","b"]}`,
		"{{item.id}}":     "ISS-1",
		"{{item.tags.1}}": "b",
		"{{item.n}}":      "7",
		"{{item.nope}}":   "",
		"{{item_index}}":  "3",
		"{{issue}}":       "ISS-9",
	} {
		got, err := renderTemplate(in, sc)
		if err != nil || got != want {
			t.Errorf("for-each renderTemplate(%q) = %q, %v, want %q", in, got, err, want)
		}
	}
	sc.Item = "ISS-5"
	if got, _ := renderTemplate("{{item}}", sc); got != "ISS-5" {
		t.Errorf("a text item renders as it is, got %q", got)
	}
	if _, err := renderTemplate("{{", sc); err == nil {
		t.Error("an unclosed template must be an error")
	}
}

func TestResolveListPath(t *testing.T) {
	t.Parallel()
	sc := templateScope{Steps: func(slug string) (json.RawMessage, bool) {
		return json.RawMessage(`{"answer":"Split","output":{"leaves":["a","b"],"name":"x","empty":[]}}`), slug == "split"
	}}
	got, err := resolveListPath("steps.split.output.leaves", sc)
	if err != nil || len(got) != 2 {
		t.Errorf("list = %v, %v", got, err)
	}
	if got, err := resolveListPath("steps.split.output.empty", sc); err != nil || len(got) != 0 {
		t.Errorf("an empty list is a list: %v, %v", got, err)
	}
	for _, bad := range []string{"steps.split.output.name", "steps.split.output.nope", "steps.other.output.leaves", "bad"} {
		if _, err := resolveListPath(bad, sc); err == nil || (bad != "bad" && !strings.Contains(err.Error(), "is not a list")) {
			t.Errorf("%q: err = %v", bad, err)
		}
	}
}

// gstep builds a checker step of a kind.
func gstep(id, name, kind string) graphStep { return graphStep{ID: id, Name: name, Kind: kind} }

func TestValidateGraphKinds(t *testing.T) {
	t.Parallel()
	callee := &graphCallee{Name: "Build", Inputs: []WorkflowDeclaredInput{{Name: "issue", Required: true}, {Name: "note"}}}
	sub := func(id, name string, m map[string]string) graphStep {
		s := gstep(id, name, kindSubWorkflow)
		s.CallWorkflow, s.Callee, s.InputMap = "w2", callee, m
		return s
	}
	forEach := func(id, name, list string, m map[string]string) graphStep {
		s := sub(id, name, m)
		s.Kind, s.ListPath = kindForEach, list
		return s
	}
	for _, c := range []struct {
		name  string
		steps []graphStep
		links []graphLink
		want  string
	}{
		{"a sub-workflow with its input mapped", []graphStep{sub("a", "A", map[string]string{"issue": "{{x}}"})}, nil, ""},
		{"no callee", []graphStep{gstep("a", "A", kindSubWorkflow)}, nil, "missing_workflow/a"},
		{"a for-each with no callee and no list", []graphStep{gstep("a", "A", kindForEach)}, nil, "missing_workflow/a no_list_path/a"},
		{"a required input unmapped", []graphStep{sub("a", "A", nil)}, nil, "missing_input/a"},
		{"a required input mapped to blank", []graphStep{sub("a", "A", map[string]string{"issue": "  "})}, nil, "missing_input/a"},
		{"an undeclared input", []graphStep{sub("a", "A", map[string]string{"issue": "x", "ghost": "y"})}, nil, "undeclared_input/a"},
		{"a for-each with list and item mapping", []graphStep{{ID: "s", Name: "Split"}, forEach("a", "Each", "steps.split.output.ids", map[string]string{"issue": "{{item}}"})},
			[]graphLink{{"s", "", "a"}}, ""},
		{"an unknown step in the mapping", []graphStep{sub("a", "A", map[string]string{"issue": "{{steps.gone.output.x}}"})}, nil, "unknown_step_ref/a"},
		{"an unknown step in the list path", []graphStep{forEach("a", "Each", "steps.gone.output.x", map[string]string{"issue": "{{item}}"})}, nil, "unknown_step_ref/a"},
		{"an ambiguous step name", []graphStep{{ID: "s1", Name: "Split it"}, {ID: "s2", Name: "split-it"}, sub("a", "A", map[string]string{"issue": "{{steps.split_it.answer}}"})},
			[]graphLink{{"s1", "", "s2"}, {"s2", "", "a"}}, "ambiguous_step_ref/a"},
		{"a known step is no warning", []graphStep{{ID: "s", Name: "Assess size"}, sub("a", "A", map[string]string{"issue": "{{steps.assess_size.output.x}}"})},
			[]graphLink{{"s", "", "a"}}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := kindsOf(validateGraph(c.steps, c.links)); got != c.want {
				t.Errorf("warnings = %q, want %q", got, c.want)
			}
		})
	}
}

func TestValidateGraphParallelAndJoins(t *testing.T) {
	t.Parallel()
	join := func(id string) graphStep { return gstep(id, "Join "+id, kindJoin) }
	for _, c := range []struct {
		name  string
		steps []graphStep
		links []graphLink
		want  string
	}{
		{"a split meeting at a join", []graphStep{step("a", "A"), step("b", "B"), step("c", "C"), join("j"), step("z", "Z")},
			[]graphLink{{"a", "", "b"}, {"a", "", "c"}, {"b", "", "j"}, {"c", "", "j"}, {"j", "", "z"}}, ""},
		{"every branch of a split is reached and followed", []graphStep{step("a", "A"), step("b", "B"), step("c", "C")},
			[]graphLink{{"a", "", "b"}, {"a", "", "c"}}, ""},
		{"a step only a parallel branch reaches is reachable", []graphStep{step("a", "A"), step("b", "B"), step("c", "C")},
			[]graphLink{{"a", "", "b"}}, "unreachable/c"},
		{"a loop in one branch with no way out", []graphStep{step("a", "A"), step("b", "B"), step("c", "C")},
			[]graphLink{{"a", "", "b"}, {"a", "", "c"}, {"c", "", "c"}}, "no_exit/c"},
		{"a join with no split above it", []graphStep{step("a", "A"), join("j")}, []graphLink{{"a", "", "j"}}, "join_without_split/j"},
		{"a split of which one branch reaches the join", []graphStep{step("a", "A"), step("b", "B"), step("c", "C"), join("j")},
			[]graphLink{{"a", "", "b"}, {"a", "", "c"}, {"b", "", "j"}}, "join_single_branch/j"},
		{"a conditional branch that skips the join still leaves two reaching it", []graphStep{step("a", "A"), step("b", "B", "ok"), step("c", "C"), join("j")},
			[]graphLink{{"a", "", "b"}, {"a", "", "c"}, {"b", "b:ok", "j"}, {"c", "", "j"}}, ""},
		{"branches reaching different joins", []graphStep{step("a", "A"), step("b", "B"), step("c", "C"), join("j1"), join("j2")},
			[]graphLink{{"a", "", "b"}, {"a", "", "c"}, {"b", "", "j1"}, {"c", "", "j2"}}, "join_single_branch/j1 join_single_branch/j2 joins_disagree/a"},
		{"nested splits, inner join then outer join", []graphStep{step("a", "A"), step("b", "B"), step("c", "C"), step("d", "D"), step("e", "E"), join("j1"), join("j2")},
			[]graphLink{{"a", "", "b"}, {"a", "", "c"}, {"b", "", "d"}, {"b", "", "e"}, {"d", "", "j1"}, {"e", "", "j1"}, {"j1", "", "j2"}, {"c", "", "j2"}}, ""},
		{"answers of one step are not a split", []graphStep{step("a", "A", "x", "y"), step("b", "B"), step("c", "C"), join("j")},
			[]graphLink{{"a", "a:x", "b"}, {"a", "a:y", "c"}, {"b", "", "j"}, {"c", "", "j"}}, "join_without_split/j"},
		{"an answer with no link of its own follows all of Any's", []graphStep{step("a", "A", "x"), step("b", "B"), step("c", "C"), join("j")},
			[]graphLink{{"a", "", "b"}, {"a", "", "c"}, {"b", "", "j"}, {"c", "", "j"}}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := kindsOf(validateGraph(c.steps, c.links)); got != c.want {
				t.Errorf("warnings = %q, want %q", got, c.want)
			}
		})
	}
}

func TestCheckAddLink(t *testing.T) {
	t.Parallel()
	ids := make([]pgtype.UUID, 12)
	for i := range ids {
		ids[i], _ = newUUID()
	}
	link := func(to pgtype.UUID) sqlc.WorkflowStepLink { return sqlc.WorkflowStepLink{ToStepID: to} }
	var none pgtype.UUID
	if err := checkAddLink(nil, ids[0]); err != nil {
		t.Errorf("first link: %v", err)
	}
	if err := checkAddLink(nil, none); err != nil {
		t.Errorf("first link to End: %v", err)
	}
	if err := checkAddLink([]sqlc.WorkflowStepLink{link(ids[0])}, ids[1]); err != nil {
		t.Errorf("a second target: %v", err)
	}
	if err := checkAddLink([]sqlc.WorkflowStepLink{link(ids[0])}, ids[0]); err != errLinkDuplicate {
		t.Errorf("the same target twice: %v", err)
	}
	if err := checkAddLink([]sqlc.WorkflowStepLink{link(none)}, none); err != errLinkDuplicate {
		t.Errorf("End twice: %v", err)
	}
	if err := checkAddLink([]sqlc.WorkflowStepLink{link(ids[0])}, none); err != errLinkEndMix {
		t.Errorf("End beside a step link: %v", err)
	}
	if err := checkAddLink([]sqlc.WorkflowStepLink{link(none)}, ids[0]); err != errLinkEndMix {
		t.Errorf("a step link beside End: %v", err)
	}
	var ten []sqlc.WorkflowStepLink
	for i := 0; i < maxLinksPerOutput; i++ {
		ten = append(ten, link(ids[i]))
	}
	if err := checkAddLink(ten, ids[10]); err != errLinkCap {
		t.Errorf("the eleventh link: %v", err)
	}
	if err := checkAddLink(ten[:9], ids[10]); err != nil {
		t.Errorf("the tenth link: %v", err)
	}
}

func TestCheckKindFields(t *testing.T) {
	t.Parallel()
	callee, _ := newUUID()
	none := runtime.Resources{}
	for _, c := range []struct {
		name                string
		kind, prompt, skill string
		res                 runtime.Resources
		f                   stepKindFields
		answers             int
		wantErr             string
	}{
		{"a plain prompt step", kindPrompt, "p", "s", none, stepKindFields{}, 3, ""},
		{"a prompt step with a callee", kindPrompt, "", "", none, stepKindFields{CallWorkflow: callee}, 0, "no called workflow"},
		{"a prompt step with a mapping", kindPrompt, "", "", none, stepKindFields{InputMap: map[string]string{"a": "b"}}, 0, "no input_map"},
		{"a prompt step with a list path", kindPrompt, "", "", none, stepKindFields{ListPath: "steps.a.b"}, 0, "no list_path"},
		{"a prompt step with concurrency 2", kindPrompt, "", "", none, stepKindFields{Concurrency: 2}, 0, "no concurrency"},
		{"a join", kindJoin, "", "", none, stepKindFields{}, 0, ""},
		{"a join with a prompt", kindJoin, "p", "", none, stepKindFields{}, 0, "no prompt"},
		{"a join with a skill", kindJoin, "", "s", none, stepKindFields{}, 0, "no skill"},
		{"a join with limits", kindJoin, "", "", runtime.Resources{CPULimit: "1"}, stepKindFields{}, 0, "no pod limits"},
		{"a join with answers", kindJoin, "", "", none, stepKindFields{}, 1, "no answers"},
		{"a join with a callee", kindJoin, "", "", none, stepKindFields{CallWorkflow: callee}, 0, "no called workflow"},
		{"a sub-workflow", kindSubWorkflow, "", "", none, stepKindFields{CallWorkflow: callee, InputMap: map[string]string{"a": "b"}}, 2, ""},
		{"a sub-workflow with a list path", kindSubWorkflow, "", "", none, stepKindFields{ListPath: "steps.a.b"}, 0, "no list_path"},
		{"a sub-workflow with a prompt", kindSubWorkflow, "p", "", none, stepKindFields{}, 0, "no prompt"},
		{"a for-each", kindForEach, "", "", none, stepKindFields{CallWorkflow: callee, ListPath: "steps.a.b", Concurrency: 4}, 0, ""},
		{"a for-each with answers", kindForEach, "", "", none, stepKindFields{}, 1, "no answers"},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := checkKindFields(c.kind, c.prompt, c.skill, "", c.res, c.f, c.answers)
			switch {
			case c.wantErr == "" && err != nil:
				t.Errorf("unexpected error: %v", err)
			case c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)):
				t.Errorf("error = %v, want one containing %q", err, c.wantErr)
			}
		})
	}
}

func TestCleanInputMapAndListPath(t *testing.T) {
	t.Parallel()
	if m, err := cleanInputMap(map[string]string{"issue": "{{item}}", "note": "plain"}); err != nil || len(m) != 2 {
		t.Errorf("a good map: %v, %v", m, err)
	}
	if m, err := cleanInputMap(nil); err != nil || m == nil || len(m) != 0 {
		t.Errorf("nil is an empty map: %v, %v", m, err)
	}
	big := map[string]string{}
	for i := 0; i < 21; i++ {
		big["k"+strings.Repeat("a", i)] = ""
	}
	for name, m := range map[string]map[string]string{
		"21 entries":     big,
		"a bad key":      {"Bad": "x"},
		"a bad template": {"a": "{{"},
		"a long value":   {"a": strings.Repeat("x", 2001)},
		"a NUL":          {"a": "x\x00"},
	} {
		if _, err := cleanInputMap(m); err == nil {
			t.Errorf("%s must be refused", name)
		}
	}
	if p, err := cleanListPath("  steps.a.output.b "); err != nil || p != "steps.a.output.b" {
		t.Errorf("list path = %q, %v", p, err)
	}
	if p, err := cleanListPath(""); err != nil || p != "" {
		t.Errorf("an empty list path is a draft: %q, %v", p, err)
	}
	for _, bad := range []string{"nope", "{{steps.a.b}}", strings.Repeat("s", 501)} {
		if _, err := cleanListPath(bad); err == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
}

func TestSnapshotOrdersLinksByTargetPosition(t *testing.T) {
	t.Parallel()
	mk := func() pgtype.UUID { u, _ := newUUID(); return u }
	w := sqlc.Workflow{ID: mk(), Name: "W"}
	a, b, c := mk(), mk(), mk()
	step := func(id pgtype.UUID, name string, pos int32, kind string) stepRow {
		return stepRow{WorkflowStep: sqlc.WorkflowStep{ID: id, Name: name, Position: pos, Kind: kind, InputMap: []byte(`{}`), Concurrency: 1}}
	}
	l1, l2 := mk(), mk()
	g := workflowGraph{
		Steps: []stepRow{step(a, "A", 0, kindPrompt), step(b, "B", 1, kindPrompt), step(c, "C", 2, kindForEach)},
		// Created in the reverse of the target order.
		Links: []sqlc.WorkflowStepLink{{ID: l1, FromStepID: a, ToStepID: c}, {ID: l2, FromStepID: a, ToStepID: b}},
	}
	x, y := 12.5, -3.0
	g.Steps[0].CanvasX, g.Steps[0].CanvasY = pgtype.Float8{Float64: x, Valid: true}, pgtype.Float8{Float64: y, Valid: true}
	snap := snapshotOf(w, g)
	if snap.Steps[0].CanvasX == nil || *snap.Steps[0].CanvasX != x || *snap.Steps[0].CanvasY != y || snap.Steps[1].CanvasX != nil {
		t.Errorf("canvas places in the snapshot = %+v", snap.Steps)
	}
	if len(snap.Links) != 2 || snap.Links[0].ToStepID != uuidString(b) || snap.Links[1].ToStepID != uuidString(c) {
		t.Errorf("links = %+v, want b then c", snap.Links)
	}
	if snap.Steps[2].Kind != kindForEach || snap.Steps[2].Concurrency != 1 || snap.Steps[0].Concurrency != 0 {
		t.Errorf("steps = %+v", snap.Steps)
	}
}

func TestRunWarningsCoverCalledWorkflows(t *testing.T) {
	t.Parallel()
	callee := WorkflowRunSnapshot{WorkflowID: "w2", Name: "Child", Inputs: []WorkflowDeclaredInput{{Name: "issue", Required: true}},
		Steps: []RunSnapshotStep{{ID: "c1", Name: "C1", Kind: kindPrompt}}}
	// The callee calls itself without mapping its required input: recursion is allowed, the mapping is not optional.
	callee.Steps = append(callee.Steps, RunSnapshotStep{ID: "c2", Name: "Again", Kind: kindSubWorkflow, CallWorkflowID: "w2"})
	callee.Links = []RunSnapshotLink{{FromStepID: "c1", ToStepID: "c2"}}
	top := WorkflowRunSnapshot{WorkflowID: "w1", Name: "Top",
		Steps:  []RunSnapshotStep{{ID: "t1", Name: "Call", Kind: kindSubWorkflow, CallWorkflowID: "w2", InputMap: map[string]string{"issue": "{{x}}"}}},
		Called: map[string]WorkflowRunSnapshot{"w2": callee}}
	got := runWarnings(top)
	if len(got) != 1 || got[0].Kind != warnMissingInput || got[0].StepID != "c2" || !strings.Contains(got[0].Message, `in workflow "Child"`) {
		t.Errorf("warnings = %+v", got)
	}
	// A clean set has none, with a workflow that calls itself.
	top.Called["w2"] = WorkflowRunSnapshot{WorkflowID: "w2", Name: "Child", Inputs: callee.Inputs,
		Steps: []RunSnapshotStep{{ID: "c2", Name: "Again", Kind: kindSubWorkflow, CallWorkflowID: "w2", InputMap: map[string]string{"issue": "{{issue}}"}}}}
	if got := runWarnings(top); len(got) != 0 {
		t.Errorf("a recursive workflow with its input mapped must pass: %+v", got)
	}
}

func TestUnsupportedKindsRefuseARun(t *testing.T) {
	t.Parallel()
	prompt := WorkflowRunSnapshot{Name: "P", Steps: []RunSnapshotStep{{ID: "a", Name: "A"}, {ID: "b", Name: "B", Kind: kindPrompt}},
		Links: []RunSnapshotLink{{FromStepID: "a", ToStepID: "b"}, {FromStepID: "a", AnswerID: "x", ToStepID: "b"}}}
	if got := unsupportedKinds(prompt); len(got) != 0 {
		t.Errorf("prompt steps run: %+v", got)
	}
	// Joins and parallel links run since IMM-3165.
	join := prompt
	join.Steps = append(append([]RunSnapshotStep(nil), prompt.Steps...), RunSnapshotStep{ID: "j", Name: "J", Kind: kindJoin})
	join.Links = append(append([]RunSnapshotLink(nil), prompt.Links...), RunSnapshotLink{FromStepID: "a", ToStepID: "j"})
	if got := unsupportedKinds(join); len(got) != 0 {
		t.Errorf("a join and parallel links run: %+v", got)
	}
	// Sub-workflow steps run since IMM-3166; for-each steps are still refused.
	sub := prompt
	sub.Steps = append(append([]RunSnapshotStep(nil), prompt.Steps...), RunSnapshotStep{ID: "s", Name: "S", Kind: kindSubWorkflow})
	if got := unsupportedKinds(sub); len(got) != 0 {
		t.Errorf("a sub-workflow runs: %+v", got)
	}
	each := prompt
	each.Steps = append(append([]RunSnapshotStep(nil), prompt.Steps...), RunSnapshotStep{ID: "s", Name: "S", Kind: kindForEach})
	if got := unsupportedKinds(each); len(got) != 1 || got[0].StepID != "s" || !strings.Contains(got[0].Message, "for_each step") {
		t.Errorf("a for-each: %+v", got)
	}
	nested := prompt
	nested.Called = map[string]WorkflowRunSnapshot{"w": {Name: "Child", Steps: []RunSnapshotStep{{ID: "f", Name: "F", Kind: kindForEach}}}}
	if got := unsupportedKinds(nested); len(got) != 1 || !strings.Contains(got[0].Message, `in workflow "Child"`) {
		t.Errorf("a called workflow's kinds count: %+v", got)
	}
}

func TestStepKindsOverTheAPI(t *testing.T) {
	rig := newStepRig(t)
	// A default step is a prompt step.
	p := rig.add(rig.flowA, map[string]any{"name": "Plan", "prompt": "plan it"})
	if p.Kind != kindPrompt || p.CallWorkflowID != nil || p.Concurrency != 1 || p.ListPath != "" || len(p.InputMap) != 0 {
		t.Errorf("a default step = %+v", p)
	}
	j := rig.add(rig.flowA, map[string]any{"name": "Wait", "kind": "join"})
	if j.Kind != kindJoin {
		t.Errorf("join = %+v", j)
	}
	fe := rig.add(rig.flowA, map[string]any{"name": "Each", "kind": "for_each", "call_workflow_id": uuidString(rig.flowA), "list_path": "steps.plan.output.ids",
		"input_map": map[string]string{"issue": "{{item}}"}, "concurrency": 3})
	if fe.Kind != kindForEach || fe.CallWorkflowID == nil || *fe.CallWorkflowID != uuidString(rig.flowA) || fe.Concurrency != 3 || fe.InputMap["issue"] != "{{item}}" || fe.ListPath != "steps.plan.output.ids" {
		t.Errorf("for-each (a workflow may call itself) = %+v", fe)
	}
	sub := rig.add(rig.flowA, map[string]any{"name": "Call", "kind": "sub_workflow", "call_workflow_id": uuidString(rig.flowA2)})
	if sub.Kind != kindSubWorkflow || sub.Concurrency != 1 {
		t.Errorf("sub = %+v", sub)
	}

	post := func(body map[string]any) int {
		return rig.send(http.MethodPost, rig.path(rig.orgA, rig.flowA, ""), body).Code
	}
	for name, body := range map[string]map[string]any{
		"an unknown kind":               {"name": "x1", "kind": "approval"},
		"answers on a join":             {"name": "x2", "kind": "join", "answers": lab("a")},
		"answers on a for-each":         {"name": "x3", "kind": "for_each", "answers": lab("a")},
		"a prompt on a join":            {"name": "x4", "kind": "join", "prompt": "hi"},
		"a callee on a prompt step":     {"name": "x5", "call_workflow_id": uuidString(rig.flowA2)},
		"a callee in another org":       {"name": "x6", "kind": "sub_workflow", "call_workflow_id": uuidString(rig.flowB)},
		"a callee that does not exist":  {"name": "x7", "kind": "sub_workflow", "call_workflow_id": uuidString(pgtype.UUID{Valid: true})},
		"a list path on a sub-workflow": {"name": "x8", "kind": "sub_workflow", "list_path": "steps.a.b"},
		"a malformed list path":         {"name": "x9", "kind": "for_each", "list_path": "{{steps.a.b}}"},
		"a malformed template":          {"name": "y1", "kind": "sub_workflow", "input_map": map[string]string{"a": "{{"}},
		"concurrency on a sub-workflow": {"name": "y2", "kind": "sub_workflow", "concurrency": 2},
		"concurrency 5":                 {"name": "y3", "kind": "for_each", "concurrency": 5},
		"a mapping on a join":           {"name": "y4", "kind": "join", "input_map": map[string]string{"a": "b"}},
	} {
		if got := post(body); got != http.StatusUnprocessableEntity {
			t.Errorf("%s: status %d, want 422", name, got)
		}
	}

	patch := func(id string, body map[string]any) int {
		return rig.send(http.MethodPatch, rig.path(rig.orgA, rig.flowA, id), body).Code
	}
	if got := patch(j.ID, map[string]any{"kind": "prompt"}); got != http.StatusUnprocessableEntity {
		t.Errorf("a kind change: %d, want 422", got)
	}
	if got := patch(j.ID, map[string]any{"kind": "join", "name": "Wait for all"}); got != http.StatusOK {
		t.Errorf("sending the same kind: %d, want 200", got)
	}
	if got := patch(j.ID, map[string]any{"answers": lab("a")}); got != http.StatusUnprocessableEntity {
		t.Errorf("answers on a join by patch: %d, want 422", got)
	}
	if got := patch(j.ID, map[string]any{"answers": []any{}}); got != http.StatusOK {
		t.Errorf("an empty answer list on a join: %d, want 200", got)
	}
	if got := patch(p.ID, map[string]any{"concurrency": 2}); got != http.StatusUnprocessableEntity {
		t.Errorf("concurrency on a prompt step: %d, want 422", got)
	}
	if got := patch(fe.ID, map[string]any{"concurrency": 2, "list_path": "steps.plan.output.leaves", "input_map": map[string]string{"issue": "{{item.id}}"}}); got != http.StatusOK {
		t.Errorf("for-each fields by patch: %d, want 200", got)
	}
	if got := patch(fe.ID, map[string]any{"call_workflow_id": uuidString(rig.flowB)}); got != http.StatusUnprocessableEntity {
		t.Errorf("a callee of another org by patch: %d, want 422", got)
	}
	rec := rig.send(http.MethodPatch, rig.path(rig.orgA, rig.flowA, fe.ID), map[string]any{"call_workflow_id": nil})
	rig.want(rec, http.StatusOK)
	if got := decodeStep(t, rec.Body.String()); got.CallWorkflowID != nil || got.Concurrency != 2 || got.InputMap["issue"] != "{{item.id}}" {
		t.Errorf("a null callee clears it and keeps the rest: %+v", got)
	}
	// The list now warns about the missing callee and an unknown step.
	lk := rig.listLinks(rig.flowA)
	found := map[string]bool{}
	for _, w := range lk.Validation.Warnings {
		found[w.Kind+"/"+w.StepID] = true
	}
	if !found["missing_workflow/"+fe.ID] || found["no_list_path/"+fe.ID] {
		t.Errorf("warnings = %+v", lk.Validation.Warnings)
	}
}

func TestParallelLinksOverTheAPI(t *testing.T) {
	rig := newStepRig(t)
	a := rig.add(rig.flowA, map[string]any{"name": "a", "answers": lab("go")})
	var targets []WorkflowStep
	for i := 0; i < 11; i++ {
		targets = append(targets, rig.add(rig.flowA, map[string]any{"name": "t" + strings.Repeat("x", i)}))
	}
	post := func(to string, add bool, answer string) int {
		body := map[string]any{"from_step_id": a.ID, "add": add}
		if to != "" {
			body["to_step_id"] = to
		}
		if answer != "" {
			body["answer_id"] = answer
		}
		return rig.send(http.MethodPost, rig.linkPath(rig.orgA, rig.flowA, ""), body).Code
	}
	rig.want(rig.send(http.MethodPost, rig.linkPath(rig.orgA, rig.flowA, ""), map[string]any{"from_step_id": a.ID, "to_step_id": targets[0].ID}), http.StatusCreated)
	if got := post(targets[1].ID, true, ""); got != http.StatusCreated {
		t.Errorf("add a second target: %d", got)
	}
	if got := len(rig.listLinks(rig.flowA).Links); got != 2 {
		t.Errorf("links = %d, want 2", got)
	}
	if got := post(targets[1].ID, true, ""); got != http.StatusConflict {
		t.Errorf("the same target again: %d, want 409", got)
	}
	if got := post("", true, ""); got != http.StatusUnprocessableEntity {
		t.Errorf("End beside step links: %d, want 422", got)
	}
	// Without add, a link replaces every link of the output.
	if got := post(targets[2].ID, false, ""); got != http.StatusCreated {
		t.Errorf("replace: %d", got)
	}
	if got := len(rig.listLinks(rig.flowA).Links); got != 1 {
		t.Errorf("a replace must leave one link, got %d", got)
	}
	// End first, then a step: refused.
	if got := post("", false, ""); got != http.StatusCreated {
		t.Errorf("replace with End: %d", got)
	}
	if got := post(targets[3].ID, true, ""); got != http.StatusUnprocessableEntity {
		t.Errorf("a step beside End: %d, want 422", got)
	}
	// Ten links on an answer output, an eleventh refused.
	ans := a.Answers[0].ID
	for i := 0; i < 10; i++ {
		if got := post(targets[i].ID, true, ans); got != http.StatusCreated {
			t.Fatalf("link %d: %d", i, got)
		}
	}
	if got := post(targets[10].ID, true, ans); got != http.StatusUnprocessableEntity {
		t.Errorf("the eleventh link: %d, want 422", got)
	}
}

func TestCalleeDeletedBetweenCheckAndWrite(t *testing.T) {
	t.Parallel()
	// The foreign key on call_workflow_id is the only one that means "the callee is gone".
	fk := func(constraint string) error {
		return &pgconn.PgError{Code: "23503", ConstraintName: constraint}
	}
	if err := stepErr(fk("workflow_steps_call_workflow_id_fkey")); !errors.Is(err, errCalleeGone) {
		t.Errorf("a callee foreign key violation maps to %v", err)
	}
	if err := stepErr(fk("workflow_steps_workflow_id_fkey")); errors.Is(err, errCalleeGone) {
		t.Error("another foreign key must not read as a missing callee")
	}
	// Over the API with the fake store: the check passed, the write lost the race.
	rig := newStepRig(t)
	rig.store.fail = map[string]error{"Create": errCalleeGone}
	rec := rig.send(http.MethodPost, rig.path(rig.orgA, rig.flowA, ""), map[string]any{"name": "Call", "kind": "sub_workflow", "call_workflow_id": uuidString(rig.flowA2)})
	rig.want(rec, http.StatusUnprocessableEntity)
	delete(rig.store.fail, "Create")
	st := rig.add(rig.flowA, map[string]any{"name": "Call", "kind": "sub_workflow", "call_workflow_id": uuidString(rig.flowA2)})
	rig.store.fail["Update"] = errCalleeGone
	rec = rig.send(http.MethodPatch, rig.path(rig.orgA, rig.flowA, st.ID), map[string]any{"call_workflow_id": uuidString(rig.flowA2)})
	rig.want(rec, http.StatusUnprocessableEntity)
}
