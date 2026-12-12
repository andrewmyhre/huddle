package server

import (
	"strings"
	"testing"
)

// Per-scope graph validation and the for-each body warnings (IMM-3218, ADR
// 0006 section 3.8).

// bstep builds a checker step in the body of parent ("" for top level).
func bstep(id, name, kind, parent string) graphStep {
	return graphStep{ID: id, Name: name, Kind: kind, Parent: parent}
}

func TestValidateGraphScopes(t *testing.T) {
	t.Parallel()
	listed := func(s graphStep) graphStep {
		s.OutputFields = []OutputField{
			{Name: "issues", Type: fieldObject, List: true, Fields: []OutputSubField{{Name: "id", Type: fieldText}, {Name: "tags", Type: fieldText, List: true}}},
			{Name: "names", Type: fieldText, List: true},
		}
		return s
	}
	each := func(id, name, parent, list string) graphStep {
		s := bstep(id, name, kindForEach, parent)
		s.ListPath = list
		return s
	}
	called := func(s graphStep) graphStep {
		s.CallWorkflow, s.Callee = "w2", &graphCallee{Name: "Leaf", Inputs: []WorkflowDeclaredInput{{Name: "x"}}}
		return s
	}
	sub := func(id, name, parent string, m map[string]string) graphStep {
		s := called(bstep(id, name, kindSubWorkflow, parent))
		s.InputMap = m
		return s
	}
	split := listed(bstep("s", "Split", "", ""))
	topLinks := []graphLink{{"s", "", "f"}}
	for _, c := range []struct {
		name  string
		steps []graphStep
		links []graphLink
		want  string
	}{
		{"a body is its own scope: no unreachable body steps",
			[]graphStep{split, each("f", "Each", "", "steps.split.output.issues"), bstep("p", "Plan", "", "f"), bstep("b", "Build", "", "f")},
			append(topLinks, graphLink{"p", "", "b"}), ""},
		{"an unlinked body step is unreachable from the body's start",
			[]graphStep{split, each("f", "Each", "", "steps.split.output.issues"), bstep("p", "Plan", "", "f"), bstep("b", "Build", "", "f")},
			topLinks, "unreachable/b"},
		{"a body loop with no way out",
			[]graphStep{split, each("f", "Each", "", "steps.split.output.issues"), bstep("p", "Plan", "", "f"), bstep("b", "Build", "", "f")},
			append(topLinks, graphLink{"p", "", "b"}, graphLink{"b", "", "p"}), "no_exit/p no_exit/b"},
		{"a join in a body without a split",
			[]graphStep{split, each("f", "Each", "", "steps.split.output.issues"), bstep("p", "Plan", "", "f"), bstep("j", "J", kindJoin, "f")},
			append(topLinks, graphLink{"p", "", "j"}), "join_without_split/j"},
		{"a for-each with neither body nor callee", []graphStep{split, each("f", "Each", "", "steps.split.output.issues")}, topLinks, "empty_body/f"},
		{"a for-each with both", []graphStep{split, called(each("f", "Each", "", "steps.split.output.issues")), bstep("p", "Plan", "", "f")}, topLinks, "body_and_call/f"},
		{"a crossing link", []graphStep{split, each("f", "Each", "", "steps.split.output.issues"), bstep("p", "Plan", "", "f")},
			append(topLinks, graphLink{"s", "", "p"}), "cross_scope_link/s"},
		{"a top-level template names a body step",
			[]graphStep{split, each("f", "Each", "", "steps.split.output.issues"), bstep("p", "Plan", "", "f"), sub("u", "Use", "", map[string]string{"x": "{{steps.plan.answer}}"})},
			append(topLinks, graphLink{"f", "", "u"}), "body_step_ref/u"},
		{"a body template names an outer step and a body step",
			[]graphStep{split, each("f", "Each", "", "steps.split.output.issues"), bstep("p", "Plan", "", "f"), sub("u", "Use", "f", map[string]string{"x": "{{steps.split.output.names}} {{steps.plan.answer}} {{item.id}} {{item_index}}"})},
			append(topLinks, graphLink{"p", "", "u"}), ""},
		{"the same name in two scopes is not ambiguous",
			[]graphStep{split, each("f", "Each", "", "steps.split.output.issues"), bstep("p", "Split", "", "f"), sub("u", "Use", "f", map[string]string{"x": "{{steps.split.answer}}"})},
			append(topLinks, graphLink{"p", "", "u"}), ""},
		{"item.<path> and item_index at the top level",
			[]graphStep{split, sub("u", "Use", "", map[string]string{"x": "{{item.id}}"}), sub("v", "Index", "", map[string]string{"x": "{{item_index}}"})},
			[]graphLink{{"s", "", "u"}, {"u", "", "v"}}, "item_outside_body/u item_outside_body/v"},
		{"a top-level for-each over item.<path>",
			[]graphStep{split, called(each("f", "Each", "", "item.tags"))}, topLinks, "no_list_path/f"},
		{"a link out of the scope is one warning, not also no_exit",
			[]graphStep{split, each("f", "Each", "", "steps.split.output.issues"), bstep("p", "Plan", "", "f")},
			[]graphLink{{"s", "", "f"}, {"p", "", "s"}}, "cross_scope_link/p"},
		{"empty_body comes in step order with missing_workflow",
			[]graphStep{split, bstep("u", "Use", kindSubWorkflow, ""), each("f", "Each", "", "steps.split.output.issues")},
			[]graphLink{{"s", "", "u"}, {"u", "", "f"}}, "missing_workflow/u empty_body/f"},
		{"orphaned parents leave the top level empty",
			[]graphStep{bstep("a", "A", "", "gone"), bstep("b", "B", "", "a")}, nil, ""},
		{"cyclic parents",
			[]graphStep{bstep("a", "A", "", "b"), bstep("b", "B", "", "a")}, nil, ""},
		{"bare item and a call-form mapping are not item_outside_body",
			[]graphStep{split, sub("u", "Use", "", map[string]string{"x": "{{item}}"}), func() graphStep {
				s := called(each("f", "Each", "", "steps.split.output.names"))
				s.InputMap = map[string]string{"x": "{{item.id}}"}
				return s
			}()},
			[]graphLink{{"s", "", "u"}, {"u", "", "f"}}, ""},
		{"a nested for-each over a list field of the item",
			[]graphStep{split, each("f", "Each", "", "steps.split.output.issues"), called(each("g", "Tags", "f", "item.tags"))}, topLinks, ""},
		{"a nested for-each over an unknown field of the item",
			[]graphStep{split, each("f", "Each", "", "steps.split.output.issues"), called(each("g", "Tags", "f", "item.nope"))}, topLinks, "unknown_field/g"},
		{"a nested for-each over a text field of the item",
			[]graphStep{split, each("f", "Each", "", "steps.split.output.issues"), called(each("g", "Tags", "f", "item.id"))}, topLinks, "not_a_list/g"},
		{"an item of a text list is not checked",
			[]graphStep{split, each("f", "Each", "", "steps.split.output.names"), called(each("g", "Tags", "f", "item.nope"))}, topLinks, ""},
		// IMM-3241: read_before_run.
		{"a body step reads its body's same-named step before it runs",
			[]graphStep{split, each("f", "Each", "", "steps.split.output.issues"), sub("u", "Use", "f", map[string]string{"x": "{{steps.split.answer}}"}), bstep("p", "Split", "", "f")},
			append(topLinks, graphLink{"u", "", "p"}), "read_before_run/u"},
		{"a body step reads its own name, which hides an outer step",
			[]graphStep{split, each("f", "Each", "", "steps.split.output.issues"), sub("u", "Split", "f", map[string]string{"x": "{{steps.split.answer}}"})},
			topLinks, "read_before_run/u"},
		{"a body step reads its own name on a loop back to it",
			[]graphStep{split, each("f", "Each", "", "steps.split.output.issues"), sub("u", "Split", "f", map[string]string{"x": "{{steps.split.answer}}"}), bstep("p", "Check", "", "f")},
			append(topLinks, graphLink{"u", "", "p"}, graphLink{"p", "a", "u"}), ""},
		{"a body step reads a later body step no outer step shares a name with",
			[]graphStep{split, each("f", "Each", "", "steps.split.output.issues"), sub("u", "Use", "f", map[string]string{"x": "{{steps.plan.answer}}"}), bstep("p", "Plan", "", "f")},
			append(topLinks, graphLink{"u", "", "p"}), ""},
		{"a top-level step reads a later step",
			[]graphStep{split, sub("u", "Use", "", map[string]string{"x": "{{steps.later.answer}}"}), bstep("l", "Later", "", "")},
			[]graphLink{{"s", "", "u"}, {"u", "", "l"}}, ""},
		{"a nested body reads an enclosing body's same-named step that runs after its for-each",
			[]graphStep{split, each("f", "Each", "", "steps.split.output.issues"), each("g", "Tags", "f", "item.tags"),
				sub("u", "Use", "g", map[string]string{"x": "{{steps.split.answer}}"}), bstep("p", "Split", "", "f")},
			append(topLinks, graphLink{"g", "", "p"}), "read_before_run/u"},
		{"a nested body reads an enclosing body's same-named step that ran before its for-each",
			[]graphStep{split, each("f", "Each", "", "steps.split.output.issues"), bstep("p", "Split", "", "f"), each("g", "Tags", "f", "item.tags"),
				sub("u", "Use", "g", map[string]string{"x": "{{steps.split.answer}}"})},
			append(topLinks, graphLink{"p", "", "g"}), ""},
		// IMM-3240: an approval gate's message, and an outer step two scopes out.
		{"an approval message reads its body's same-named step before it runs",
			[]graphStep{split, each("f", "Each", "", "steps.split.output.issues"), func() graphStep {
				g := bstep("a", "Approve", kindApproval, "f")
				g.Prompt, g.Answers = "Ship {{steps.split.answer}}?", []graphAnswer{{ID: "ok", Label: "OK"}}
				return g
			}(), bstep("p", "Split", "", "f")},
			append(topLinks, graphLink{"a", "", "p"}), "read_before_run/a"},
		{"an approval message reads its body's same-named step after it ran",
			[]graphStep{split, each("f", "Each", "", "steps.split.output.issues"), bstep("p", "Split", "", "f"), func() graphStep {
				g := bstep("a", "Approve", kindApproval, "f")
				g.Prompt, g.Answers = "Ship {{steps.split.answer}}?", []graphAnswer{{ID: "ok", Label: "OK"}}
				return g
			}()},
			append(topLinks, graphLink{"p", "", "a"}), ""},
		{"a nested body step reads its body's step that hides a top-level step two scopes out",
			[]graphStep{split, each("f", "Each", "", "steps.split.output.issues"), each("g", "Tags", "f", "item.tags"),
				sub("u", "Use", "g", map[string]string{"x": "{{steps.split.answer}}"}), bstep("p", "Split", "", "g")},
			append(topLinks, graphLink{"u", "", "p"}), "read_before_run/u"},
		{"a nested body step reads its body's step after it ran, two scopes in",
			[]graphStep{split, each("f", "Each", "", "steps.split.output.issues"), each("g", "Tags", "f", "item.tags"),
				bstep("p", "Split", "", "g"), sub("u", "Use", "g", map[string]string{"x": "{{steps.split.answer}}"})},
			append(topLinks, graphLink{"p", "", "u"}), ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := kindsOf(validateGraph(c.steps, c.links, nil)); got != c.want {
				t.Errorf("warnings = %q, want %q", got, c.want)
			}
		})
	}
}

func TestValidateGraphDeepBody(t *testing.T) {
	t.Parallel()
	// Five nested for-eaches, each holding the next; the fifth holds a step.
	var steps []graphStep
	parent := ""
	for _, id := range []string{"f1", "f2", "f3", "f4", "f5"} {
		steps = append(steps, graphStep{ID: id, Name: id, Kind: kindForEach, ListPath: "steps.x.output.l", Parent: parent})
		parent = id
	}
	steps = append(steps, graphStep{ID: "leaf", Name: "Leaf", Parent: "f5"})
	var deep []string
	for _, w := range validateGraph(steps, nil, nil) {
		switch w.Kind {
		case warnDeepBody:
			deep = append(deep, w.StepID)
		case warnUnreachable, warnEmptyBody, warnMissingWorkflow:
			t.Errorf("unexpected %s on %s", w.Kind, w.StepID)
		}
	}
	// f5's body is the fifth level.
	if strings.Join(deep, ",") != "f5" {
		t.Errorf("deep_body on %v, want f5", deep)
	}
	// Four levels are fine.
	if ws := validateGraph(steps[:4], nil, nil); strings.Contains(kindsOf(ws), warnDeepBody) {
		t.Errorf("four levels warn: %s", kindsOf(ws))
	}
}

// TestSnapshotWarningsOrder: the run check reads a snapshot's steps by
// position, then id, as the links list does, not in the depth-first order of
// the nested bodies (PR #185 review).
func TestSnapshotWarningsOrder(t *testing.T) {
	t.Parallel()
	sub := func(id string, pos int) RunSnapshotStep {
		return RunSnapshotStep{ID: id, Name: id, Kind: kindSubWorkflow, Position: pos}
	}
	s := WorkflowRunSnapshot{Steps: []RunSnapshotStep{
		sub("a", 0),
		{ID: "f", Name: "f", Kind: kindForEach, ListPath: "steps.a.output.l", Position: 1,
			Body: &RunSnapshotBody{Steps: []RunSnapshotStep{sub("b", 4)}}},
		sub("d", 3), sub("c", 3),
	}}
	if got := kindsOf(blockingWarnings(snapshotWarnings(s))); got != "missing_workflow/a missing_workflow/c missing_workflow/d missing_workflow/b" {
		t.Errorf("blocking = %q", got)
	}
	// A top-level for-each over item.<path> refuses a run.
	s = WorkflowRunSnapshot{Steps: []RunSnapshotStep{{ID: "f", Name: "f", Kind: kindForEach, CallWorkflowID: "w2", ListPath: "item.tags"}},
		Called: map[string]WorkflowRunSnapshot{"w2": {Name: "Leaf", Steps: []RunSnapshotStep{{ID: "l", Name: "l"}}}}}
	if got := kindsOf(runWarnings(s)); got != "no_list_path/f" {
		t.Errorf("run warnings = %q", got)
	}
}

func TestBlockingWarningsOfBodies(t *testing.T) {
	t.Parallel()
	var all []GraphWarning
	for _, k := range []string{warnCrossScopeLink, warnEmptyBody, warnBodyAndCall, warnBodyStepRef, warnItemOutsideBody, warnDeepBody, warnReadBeforeRun} {
		all = append(all, GraphWarning{Kind: k})
	}
	if got := kindsOf(blockingWarnings(all)); got != "cross_scope_link/ empty_body/ body_and_call/" {
		t.Errorf("blocking = %q", got)
	}
}

func TestForEachListPathTakesItem(t *testing.T) {
	t.Parallel()
	for _, ok := range []string{"steps.split.output.issues", "item.tags", "item.a.0"} {
		if _, err := cleanListPath(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"item", "item_index", "items.x", "{{item.x}}", "item.-x"} {
		if _, err := cleanListPath(bad); err == nil {
			t.Errorf("%q is accepted", bad)
		}
	}
	// Elsewhere a path still names a step.
	if _, err := parseListPath("item.tags"); err == nil {
		t.Error("parseListPath takes item.<path>")
	}
}
