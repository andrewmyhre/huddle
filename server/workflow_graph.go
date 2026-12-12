package server

import (
	"sort"
	"strings"
)

// The workflow graph check (IMM-2030, epic IMM-1997). A workflow is a graph:
// its steps are the nodes, and each step has OUTPUTS, one per declared answer
// plus the implicit Any. A link joins an output to the step that runs next, or
// to End. The first step (the lowest-positioned top-level step, IMM-3217) is
// where a run starts.
//
// Owner decision (2026-12-02): an unlinked output ENDS THE RUN, so any step can
// act as an End step and nothing is a "dead end". An answer with no link of its
// own follows the step's Any link; if Any is not linked either, the output ends
// the run, exactly like an explicit End link. So a one-step workflow with no
// links is complete, and Any need not be linked.
//
// Two warnings remain. They are advice, never a reason to refuse a write:
//
//   - unreachable: no path from the first step reaches the step.
//   - no_exit: no path from the step reaches an output that ends the run. That
//     is a loop with no way out: every output of every step in the cycle (or
//     leading into it) points back into it. A cycle is fine when one output
//     leaves it, by an explicit End link or by being unlinked: the review loop
//     of the issue-flow example. The loop cap (for example 3 review rounds) is a
//     run-time concern and is not checked here. The run step, a follow-up, must
//     refuse a workflow that has a no_exit warning.
//
// An empty workflow is also reported (no_steps): there is nowhere to start.
//
// IMM-3164 (ADR 0005 section 8): one output may link to several steps (a
// parallel split), steps have kinds (join, sub_workflow, for_each), and the
// check grows the warnings of the kinds. An output with several links starts
// every one of them; an answer with links of its own follows only those, and
// one with none follows all of Any's. The typed warnings (unknown_field,
// not_a_list, missing_output_source, gate_without_answers) come with the issues
// that add what they check.
//
// The check is computed from the steps and links on every read and is not
// stored.

// Kinds of GraphWarning.
const (
	warnNoSteps     = "no_steps"
	warnUnreachable = "unreachable"
	warnNoExit      = "no_exit"

	warnMissingWorkflow     = "missing_workflow"
	warnNoListPath          = "no_list_path"
	warnJoinSingleBranch    = "join_single_branch"
	warnJoinWithoutSplit    = "join_without_split"
	warnJoinsDisagree       = "joins_disagree"
	warnUnknownStepRef      = "unknown_step_ref"
	warnAmbiguousStepRef    = "ambiguous_step_ref"
	warnMissingInput        = "missing_input"
	warnUndeclaredInput     = "undeclared_input"
	warnUnknownField        = "unknown_field"
	warnNotAList            = "not_a_list"
	warnMissingOutputSource = "missing_output_source"

	// For-each bodies (IMM-3218, ADR 0006 section 3.8).
	warnCrossScopeLink  = "cross_scope_link"
	warnEmptyBody       = "empty_body"
	warnBodyAndCall     = "body_and_call"
	warnBodyStepRef     = "body_step_ref"
	warnItemOutsideBody = "item_outside_body"
	warnDeepBody        = "deep_body"
	// IMM-3241: a body step reads a step of its own body, of the same name as
	// an outer step, before that body step has run.
	warnReadBeforeRun = "read_before_run"
)

// Step kinds (workflow_steps.kind). An empty kind in the checker is a prompt.
const (
	kindPrompt      = "prompt"
	kindJoin        = "join"
	kindSubWorkflow = "sub_workflow"
	kindForEach     = "for_each"
	kindApproval    = "approval"
)

type graphAnswer struct{ ID, Label string }

// graphCallee is the workflow a sub-workflow or for-each step calls, as far as
// the check needs it.
type graphCallee struct {
	Name   string
	Inputs []WorkflowDeclaredInput
	// Outputs are what the callee declares (IMM-3177), which a caller's step
	// exposes as its fields.
	Outputs []WorkflowDeclaredOutput
}

type graphStep struct {
	ID, Name string
	Answers  []graphAnswer
	// Kind is a step kind; empty is a prompt step.
	Kind string
	// CallWorkflow is the id of the called workflow, "" when none (never set, or
	// deleted). Callee is that workflow when the caller could read it.
	CallWorkflow string
	Callee       *graphCallee
	InputMap     map[string]string
	ListPath     string
	// OutputFields are the fields a prompt step declares (IMM-3176); none is
	// free output, which no reference is checked against.
	OutputFields []OutputField
	// Prompt and ShowOutputs are an approval gate's message and shown outputs (IMM-3179).
	Prompt      string
	ShowOutputs []string
	// Parent is the id of the for-each whose body the step is in, "" for top
	// level (IMM-3217). The run starts at the first top-level step.
	Parent string
}

// graphLink joins an output of From to To. Answer "" is the Any output; To ""
// is End.
type graphLink struct{ From, Answer, To string }

// GraphWarning is one thing worth a second look in a workflow's graph.
type GraphWarning struct {
	Kind    string `json:"kind" enum:"no_steps,unreachable,no_exit,missing_workflow,no_list_path,join_single_branch,join_without_split,joins_disagree,unknown_step_ref,ambiguous_step_ref,missing_input,undeclared_input,unknown_field,not_a_list,gate_without_answers,missing_output_source,cross_scope_link,empty_body,body_and_call,body_step_ref,item_outside_body,deep_body,read_before_run,variable_not_upstream,unknown_variable" doc:"no_steps: the workflow has no step. unreachable: no path from the first step reaches the step. no_exit: no path from the step reaches an output that ends the run (a loop with no way out). An unlinked output ends the run, so there is no dead-end warning. missing_workflow: a sub-workflow step has no called workflow (never set, or deleted). no_list_path: a for-each step has no list path, or a top-level for-each runs over item.<path>. join_single_branch: only one branch of a split upstream can reach the join, so it waits for nothing. join_without_split: no split is upstream of the join, so it passes through. joins_disagree: the branches of one split can reach different joins. unknown_step_ref: an input mapping or list path names a step that is not in the workflow. ambiguous_step_ref: it names a step name two steps share. missing_input: a required input of the called workflow has no mapping. undeclared_input: the mapping names an input the called workflow does not declare. unknown_field: an input mapping or list path reads a field a prompt step does not declare (a step with free output is not checked). not_a_list: a for-each list path names a declared field that is not a list. gate_without_answers: an approval step declares no answer for the person to choose. An approval step's message and shown outputs are checked for unknown_step_ref, ambiguous_step_ref and unknown_field too. missing_output_source: a declared output of the workflow is taken from a step or field that is gone, or that has changed type; the output is empty in a run until it is chosen again. For-each bodies: unreachable, no_exit, the join warnings and the references are checked per scope (the top level, and each body from its first step). cross_scope_link: a link joins steps in different scopes. empty_body: a for-each has neither body steps nor a called workflow (the workflow it called may have been deleted). body_and_call: a for-each has both. body_step_ref: a template names a step inside a for-each body it is not in, or a variable a step in such a body promotes (IMM-3233), which resolves empty. item_outside_body: a top-level template uses item.<path> or item_index (a top-level for-each over item.<path> is no_list_path). deep_body: bodies nest more than 4 deep, which only a row saved before the step routes refused it can do (IMM-3240). read_before_run: a body template names a step of its own body (or of an enclosing body) that carries the name of an outer step and cannot have run yet, so the value is empty rather than the outer step's. variable_not_upstream: a step reads a variable (IMM-3233) whose promoting step is not upstream of it (no path of links leads from that step to the reader, or to the for-each whose body holds it), so the value is empty when it runs; not_a_list also covers a for-each that runs over a variable that is not a list, or over an input. unknown_variable: a template's {{name}}, a for-each's list path or a gate's shown output names a bare name that is neither an input of the workflow nor a variable a step promotes (a typo, or a variable whose step was deleted or un-promoted); a prompt keeps it as written, and anything else reads it as empty. The blocking kinds, which refuse a run, are no_steps, no_exit, missing_workflow, no_list_path, missing_input, undeclared_input, gate_without_answers, cross_scope_link, empty_body and body_and_call."`
	StepID  string `json:"step_id,omitempty" required:"false" format:"uuid" doc:"The step the warning is about; absent for no_steps."`
	Message string `json:"message" doc:"A sentence a person can read."`
}

// validateGraph returns the warnings for the graph, each kind in step order;
// none means nothing to check.
//
// IMM-3218 (ADR 0006 section 3.8): the graph checks run once per scope, the
// top level and each for-each body, so a body has its own start (its
// lowest-positioned step), reachability, exits, splits and joins, and body steps
// are not unreachable from the top level. The kind, reference and body checks
// run over the whole workflow, resolving a step name in the scope of the step
// that names it.
func validateGraph(steps []graphStep, links []graphLink, inputs []WorkflowDeclaredInput) []GraphWarning {
	if len(steps) == 0 {
		return []GraphWarning{{Kind: warnNoSteps, Message: "the workflow has no steps"}}
	}
	sc := newGraphScopes(steps)
	sc.next = map[string][]string{}
	for _, l := range links {
		if from, ok := sc.parentOf[l.From]; ok && l.To != "" && from == sc.parentOf[l.To] {
			sc.next[l.From] = append(sc.next[l.From], l.To)
		}
	}
	var flow, joins []GraphWarning
	for _, parent := range sc.order {
		var sub []graphStep
		for _, s := range steps {
			if s.Parent == parent {
				sub = append(sub, s)
			}
		}
		var subLinks []graphLink
		for _, l := range links {
			if from, ok := sc.parentOf[l.From]; ok && from == parent {
				// A link to a step of another scope leaves this one: it is
				// cross_scope_link, so here it ends the run rather than also
				// making a loop with no way out.
				if to, ok := sc.parentOf[l.To]; ok && to != parent {
					l.To = ""
				}
				subLinks = append(subLinks, l)
			}
		}
		f, j := scopeWarnings(sub, subLinks, sc.bodyOf(parent))
		flow = append(flow, f...)
		joins = append(joins, j...)
	}
	warnings := flow
	warnings = append(warnings, bodyWarnings(steps, links, sc)...)
	warnings = append(warnings, kindWarnings(steps, sc)...)
	warnings = append(warnings, gateWarnings(steps, sc)...)
	warnings = append(warnings, variableWarnings(steps, links, sc, inputs)...)
	warnings = append(warnings, joins...)
	return warnings
}

// scopeWarnings are the graph checks of one scope: steps are its steps in
// position order, links those whose from step is in it (a link to a step of
// another scope is not followed). where names the body for the messages, ""
// at the top level. It returns the reach and exit warnings, then the join
// warnings.
func scopeWarnings(steps []graphStep, links []graphLink, where string) (flow, joins []GraphWarning) {
	// A scope with no step (an orphaned or cyclic parent leaves the top level
	// empty) has nothing to check and no start.
	if len(steps) == 0 {
		return nil, nil
	}
	type key struct{ from, answer string }
	linked := map[key][]string{}
	for _, l := range links {
		linked[key{l.From, l.Answer}] = append(linked[key{l.From, l.Answer}], l.To)
	}
	index := map[string]int{}
	for i, s := range steps {
		index[s.ID] = i
	}

	// edges[i] are the steps step i can go to; exits[i] is true when an output
	// of step i ends the run: an explicit End link, or no link to follow.
	// splits[i] are the target groups of the outputs of step i that start two
	// or more branches.
	edges := make([][]int, len(steps))
	exits := make([]bool, len(steps))
	splits := make([][][]int, len(steps))
	resolve := func(i int, tos []string) {
		var group []int
		for _, to := range tos {
			if to == "" {
				exits[i] = true
			} else if j, ok := index[to]; ok {
				edges[i] = append(edges[i], j)
				group = append(group, j)
			}
		}
		if len(group) >= 2 {
			splits[i] = append(splits[i], group)
		}
	}
	for i, s := range steps {
		anyTo, hasAny := linked[key{s.ID, ""}]
		for _, a := range s.Answers {
			if to, ok := linked[key{s.ID, a.ID}]; ok {
				resolve(i, to)
			} else if hasAny {
				resolve(i, anyTo)
			}
			// No link of its own and no Any link: the output ends the run, and
			// so does Any below (exits is set once for the step either way).
		}
		if hasAny {
			resolve(i, anyTo)
		} else {
			exits[i] = true
		}
	}

	// The start is the scope's first step (IMM-3217, ADR 0006 section 3.1): at
	// the top level the lowest top-level step, in a body its lowest body step.
	const start = 0
	reached := make([]bool, len(steps))
	reached[start] = true
	for stack := []int{start}; len(stack) > 0; {
		i := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, j := range edges[i] {
			if !reached[j] {
				reached[j] = true
				stack = append(stack, j)
			}
		}
	}

	// canEnd: a path from the step reaches an output that ends the run. Walk the edges backwards from
	// the steps that exit.
	back := make([][]int, len(steps))
	for i, to := range edges {
		for _, j := range to {
			back[j] = append(back[j], i)
		}
	}
	canEnd := make([]bool, len(steps))
	var stack []int
	for i, e := range exits {
		if e {
			canEnd[i] = true
			stack = append(stack, i)
		}
	}
	for len(stack) > 0 {
		j := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, i := range back[j] {
			if !canEnd[i] {
				canEnd[i] = true
				stack = append(stack, i)
			}
		}
	}

	first, loop := "the first step", ""
	if where != "" {
		first, loop = "the first step of "+where, " (in "+where+", the item can never end)"
	}
	for i, s := range steps {
		if !reached[i] {
			flow = append(flow, GraphWarning{Kind: warnUnreachable, StepID: s.ID,
				Message: "step " + quote(s.Name) + " cannot be reached from " + first})
		}
		if !canEnd[i] {
			flow = append(flow, GraphWarning{Kind: warnNoExit, StepID: s.ID,
				Message: "step " + quote(s.Name) + " is in a loop with no way out" + loop + ": link one of its outputs, or a step it leads to, to End or leave it unlinked"})
		}
	}
	// IMM-3190: a join at the start whose Any links to two or more steps is a
	// start split: the run's root passes through it and splits there.
	startSplit := false
	if steps[start].Kind == kindJoin {
		n := 0
		for _, to := range linked[key{steps[start].ID, ""}] {
			if _, ok := index[to]; ok {
				n++
			}
		}
		startSplit = n >= 2
	}
	return flow, joinWarnings(steps, edges, splits, start, startSplit)
}

// maxBodyDepth is how deep for-each bodies may nest (IMM-3218, ADR 0006
// section 3.8), a top-level for-each's body being depth 1: each body item is a
// child run, and a run tree has 5 call-depth levels. The API refuses a write
// past it (checkStepScope, IMM-3240) and so does the importer; deep_body warns
// about a row saved before the API held the cap.
const maxBodyDepth = 4

// graphScopes is the scope structure of a workflow's steps (IMM-3218): which
// body each step is in, and the step names each scope holds, so a reference
// resolves in the scope of the step that makes it.
type graphScopes struct {
	byID map[string]graphStep
	// parentOf is each step's scope: the id of its for-each, "" for top level.
	parentOf map[string]string
	// order lists the scopes: the top level, then each body in the order its
	// first step appears.
	order []string
	// slugs counts the step names of each scope; anywhere counts them over the
	// whole workflow.
	slugs    map[string]map[string]int
	bySlug   map[string]map[string]graphStep
	anywhere map[string]int
	// next lists the steps each step links to in its own scope (IMM-3241), for
	// runsBefore.
	next map[string][]string
}

func newGraphScopes(steps []graphStep) graphScopes {
	sc := graphScopes{byID: map[string]graphStep{}, parentOf: map[string]string{}, order: []string{""},
		slugs: map[string]map[string]int{}, bySlug: map[string]map[string]graphStep{}, anywhere: map[string]int{}}
	seen := map[string]bool{"": true}
	for _, s := range steps {
		sc.byID[s.ID] = s
		sc.parentOf[s.ID] = s.Parent
		if !seen[s.Parent] {
			seen[s.Parent] = true
			sc.order = append(sc.order, s.Parent)
		}
		slug := stepSlugOf(s.Name)
		if sc.slugs[s.Parent] == nil {
			sc.slugs[s.Parent], sc.bySlug[s.Parent] = map[string]int{}, map[string]graphStep{}
		}
		sc.slugs[s.Parent][slug]++
		sc.bySlug[s.Parent][slug] = s
		sc.anywhere[slug]++
	}
	return sc
}

// bodyOf names a scope for a message: "" for the top level.
func (sc graphScopes) bodyOf(parent string) string {
	if parent == "" {
		return ""
	}
	if f, ok := sc.byID[parent]; ok {
		return "the body of " + quote(f.Name)
	}
	return "a for-each body"
}

// lookup resolves a step name as a step in scope sees it: in its own scope
// first, then each enclosing scope out to the top level (ADR 0006 section
// 3.4; an inner name hides an outer one). n is how many steps of the first
// scope that has the name carry it; step is that step when n is 1. inBody is
// true when no visible scope has the name but a body elsewhere does.
func (sc graphScopes) lookup(scope, slug string) (step graphStep, n int, inBody bool) {
	seen := map[string]bool{}
	for at := scope; !seen[at]; {
		seen[at] = true
		if n := sc.slugs[at][slug]; n > 0 {
			return sc.bySlug[at][slug], n, false
		}
		if at == "" {
			break
		}
		at = sc.parentOf[at]
	}
	return graphStep{}, 0, sc.anywhere[slug] > 0
}

// hasBody is true when a step has body steps.
func (sc graphScopes) hasBody(id string) bool { return sc.slugs[id] != nil }

// depth is how many for-each bodies a step is in.
func (sc graphScopes) depth(id string) int {
	d := 0
	seen := map[string]bool{}
	for at := sc.parentOf[id]; at != "" && !seen[at]; at = sc.parentOf[at] {
		seen[at] = true
		d++
	}
	return d
}

// runsBefore is true when a path of links leads from step from to step to in
// their scope, so from can have run when to starts (IMM-3241). A step runs
// before itself only on a loop back to it.
func (sc graphScopes) runsBefore(from, to string) bool {
	seen := map[string]bool{}
	for stack := append([]string(nil), sc.next[from]...); len(stack) > 0; {
		at := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if at == to {
			return true
		}
		if !seen[at] {
			seen[at] = true
			stack = append(stack, sc.next[at]...)
		}
	}
	return false
}

// readBeforeRun is true when step s, in a body, names t, a body step it sees
// whose name an enclosing scope's step also carries, and t cannot have run by
// the time s reads it (IMM-3241): the body's own name hides the outer step,
// and an item run resolves a body step that has not run yet to empty, not to
// the outer value. When t is in an enclosing body, the reader is the nested
// for-each of that body that s is in, which freezes its scope as it starts.
// Reading a later step is not flagged otherwise, as at the top level.
func (sc graphScopes) readBeforeRun(s, t graphStep) bool {
	if s.Parent == "" || t.Parent == "" {
		return false
	}
	reader, seen := s.ID, map[string]bool{}
	for sc.parentOf[reader] != t.Parent {
		if seen[reader] || sc.parentOf[reader] == "" {
			return false
		}
		seen[reader] = true
		reader = sc.parentOf[reader]
	}
	if _, n, _ := sc.lookup(sc.parentOf[t.Parent], stepSlugOf(t.Name)); n == 0 {
		return false
	}
	return !sc.runsBefore(t.ID, reader)
}

// refWarning is the warning, if any, for a template of step s naming the step
// slug (IMM-3218): unknown_step_ref, ambiguous_step_ref, or body_step_ref when
// the name is only in a body s cannot see into; read_before_run (IMM-3241)
// when it names a body step that hides an outer one and has not run yet.
func (sc graphScopes) refWarning(s graphStep, slug string) (GraphWarning, bool) {
	t, n, inBody := sc.lookup(s.Parent, slug)
	switch {
	case n == 1 && sc.readBeforeRun(s, t):
		return GraphWarning{Kind: warnReadBeforeRun, StepID: s.ID,
			Message: "step " + quote(s.Name) + " refers to " + quote(slug) + ", the step of that name in its for-each body, which has not run yet when it is read, so the value is empty, not the outer step's: rename one of them"}, true
	case n == 1:
		return GraphWarning{}, false
	case n > 1:
		return GraphWarning{Kind: warnAmbiguousStepRef, StepID: s.ID,
			Message: "step " + quote(s.Name) + " refers to " + quote(slug) + ", which more than one step is called: rename one of them"}, true
	case inBody:
		return GraphWarning{Kind: warnBodyStepRef, StepID: s.ID,
			Message: "step " + quote(s.Name) + " refers to " + quote(slug) + ", a step in a for-each body it cannot see, so the value is empty: read the for-each's output instead"}, true
	}
	return GraphWarning{Kind: warnUnknownStepRef, StepID: s.ID,
		Message: "step " + quote(s.Name) + " refers to a step " + quote(slug) + " that this workflow does not have"}, true
}

// bodyWarnings are the checks of for-each bodies (IMM-3218, ADR 0006 section
// 3.8): links that cross scopes, a for-each with both a body and a callee,
// bodies nested too deep, and item references at the top level.
func bodyWarnings(steps []graphStep, links []graphLink, sc graphScopes) []GraphWarning {
	var out []GraphWarning
	crossed := map[string]bool{}
	for _, l := range links {
		from, ok := sc.parentOf[l.From]
		to, toOK := sc.parentOf[l.To]
		if !ok || l.To == "" || !toOK || from == to || crossed[l.From] {
			continue
		}
		crossed[l.From] = true
		out = append(out, GraphWarning{Kind: warnCrossScopeLink, StepID: l.From,
			Message: "step " + quote(sc.byID[l.From].Name) + " links to " + quote(sc.byID[l.To].Name) + ", which is in another scope: a link stays within the top level or within one for-each body, so remove it"})
	}
	for _, s := range steps {
		if s.Kind != kindForEach {
			continue
		}
		// empty_body is reported by kindWarnings, where missing_workflow was.
		switch body := sc.hasBody(s.ID); {
		case body && s.CallWorkflow != "":
			out = append(out, GraphWarning{Kind: warnBodyAndCall, StepID: s.ID,
				Message: "for-each " + quote(s.Name) + " has both body steps and a workflow to call: remove one of them"})
		case body && sc.depth(s.ID)+1 > maxBodyDepth:
			out = append(out, GraphWarning{Kind: warnDeepBody, StepID: s.ID,
				Message: "the body of for-each " + quote(s.Name) + " is nested more than 4 deep: a run may reach the depth cap of 5 and fail"})
		}
	}
	for _, s := range steps {
		if s.Parent != "" {
			continue
		}
		if expr, ok := itemOutsideBody(s); ok {
			out = append(out, GraphWarning{Kind: warnItemOutsideBody, StepID: s.ID,
				Message: "step " + quote(s.Name) + " uses " + quote(expr) + ", but it is not in a for-each body, so the value is empty"})
		}
	}
	return out
}

// itemOutsideBody finds the first item reference in the templates of a
// top-level step (IMM-3218): item.<path> or item_index in a sub-workflow's
// mapping or an approval's message. A top-level for-each over item.<path> is
// no_list_path instead, as the run cannot start it. A for-each's own
// mapping runs per item (the call form), so item is in scope there; a bare
// {{item}} outside a for-each reads the input named item, so it is not flagged.
func itemOutsideBody(s graphStep) (string, bool) {
	var tmpls []string
	switch s.Kind {
	case kindSubWorkflow:
		names := make([]string, 0, len(s.InputMap))
		for n := range s.InputMap {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			tmpls = append(tmpls, s.InputMap[n])
		}
	case kindApproval:
		tmpls = append(tmpls, s.Prompt)
	}
	for _, t := range tmpls {
		rs, err := templateRefs(t)
		if err != nil {
			continue
		}
		for _, r := range rs {
			switch {
			case r.Kind == refItemIndex:
				return "{{item_index}}", true
			case r.Kind == refItem && len(r.Path) > 0:
				return "{{item." + strings.Join(r.Path, ".") + "}}", true
			}
		}
	}
	return "", false
}

// kindWarnings are the warnings of sub-workflow and for-each steps: a missing
// callee or list, references to steps that are not there, and a mapping that
// does not fit the called workflow's inputs.
func kindWarnings(steps []graphStep, sc graphScopes) []GraphWarning {
	var out []GraphWarning
	for _, s := range steps {
		if s.Kind != kindSubWorkflow && s.Kind != kindForEach {
			continue
		}
		// A for-each with no callee runs its body, or has empty_body (IMM-3218),
		// in the place missing_workflow had.
		switch {
		case s.Kind == kindSubWorkflow && s.CallWorkflow == "":
			out = append(out, GraphWarning{Kind: warnMissingWorkflow, StepID: s.ID,
				Message: "step " + quote(s.Name) + " has no workflow to run: choose one (the workflow it called may have been deleted)"})
		case s.Kind == kindForEach && s.CallWorkflow == "" && !sc.hasBody(s.ID):
			out = append(out, GraphWarning{Kind: warnEmptyBody, StepID: s.ID,
				Message: "for-each " + quote(s.Name) + " has nothing to run per item: add steps to its body, or choose a workflow to call (the workflow it called may have been deleted)"})
		}
		switch list := strings.TrimSpace(s.ListPath); {
		case s.Kind != kindForEach:
		case list == "":
			out = append(out, GraphWarning{Kind: warnNoListPath, StepID: s.ID,
				Message: "step " + quote(s.Name) + " has no list to run over: choose the list an earlier step produces"})
		case s.Parent == "" && strings.HasPrefix(list, "item."):
			// item.<path> names the item of an enclosing for-each; a top-level
			// step has none, so the run cannot read the list (IMM-3218).
			out = append(out, GraphWarning{Kind: warnNoListPath, StepID: s.ID,
				Message: "step " + quote(s.Name) + " runs over " + quote(list) + ", but it is not in a for-each body, so there is no item to read: choose the list an earlier step produces"})
		}
		// References, in a stable order: the list path, then the mapping by input name.
		var refs []templateRef
		if s.ListPath != "" {
			if r, err := parseForEachListPath(s.ListPath); err == nil {
				refs = append(refs, r)
			}
		}
		names := make([]string, 0, len(s.InputMap))
		for n := range s.InputMap {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			if rs, err := templateRefs(s.InputMap[n]); err == nil {
				refs = append(refs, rs...)
			}
		}
		out = append(out, fieldWarnings(s, sc, names)...)
		seen := map[string]bool{}
		for _, r := range refs {
			if r.Kind != refStep || seen[r.Name] {
				continue
			}
			seen[r.Name] = true
			if w, ok := sc.refWarning(s, r.Name); ok {
				out = append(out, w)
			}
		}
		if s.Callee == nil {
			continue
		}
		declared := map[string]bool{}
		for _, in := range s.Callee.Inputs {
			declared[in.Name] = true
			if in.Required && strings.TrimSpace(s.InputMap[in.Name]) == "" {
				out = append(out, GraphWarning{Kind: warnMissingInput, StepID: s.ID,
					Message: "step " + quote(s.Name) + " does not map the required input " + quote(in.Name) + " of " + quote(s.Callee.Name)})
			}
		}
		for _, n := range names {
			if !declared[n] {
				out = append(out, GraphWarning{Kind: warnUndeclaredInput, StepID: s.ID,
					Message: "step " + quote(s.Name) + " maps the input " + quote(n) + ", which " + quote(s.Callee.Name) + " does not declare"})
			}
		}
	}
	return out
}

// joinWarnings are the advice on joins and the splits above them. A split is
// an output that starts two or more branches (splits[i] lists the targets of
// each such output of step i). startSplit is true when the first step (index
// start) is a join whose Any links to two or more steps: a start split, which
// raises no join_without_split (IMM-3190).
func joinWarnings(steps []graphStep, edges [][]int, splits [][][]int, start int, startSplit bool) []GraphWarning {
	joins := map[int]bool{}
	for i, s := range steps {
		if s.Kind == kindJoin {
			joins[i] = true
		}
	}
	if len(joins) == 0 {
		return nil
	}
	// reach[i] are the steps reachable from step i along links, including i.
	reachFrom := func(from int) map[int]bool {
		seen := map[int]bool{from: true}
		for stack := []int{from}; len(stack) > 0; {
			i := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			for _, j := range edges[i] {
				if !seen[j] {
					seen[j] = true
					stack = append(stack, j)
				}
			}
		}
		return seen
	}
	cache := map[int]map[int]bool{}
	reach := func(i int) map[int]bool {
		if r, ok := cache[i]; ok {
			return r
		}
		r := reachFrom(i)
		cache[i] = r
		return r
	}

	var out []GraphWarning
	// For each join: the splits upstream of it, and how many of their branches
	// reach it.
	type upstream struct{ branches int }
	for j := range steps {
		if !joins[j] {
			continue
		}
		var ups []upstream
		for i := range steps {
			for _, group := range splits[i] {
				n := 0
				for _, t := range group {
					if reach(t)[j] {
						n++
					}
				}
				if n > 0 {
					ups = append(ups, upstream{n})
				}
			}
		}
		if len(ups) == 0 {
			if j == start && startSplit {
				continue
			}
			out = append(out, GraphWarning{Kind: warnJoinWithoutSplit, StepID: steps[j].ID,
				Message: "join " + quote(steps[j].Name) + " has no split upstream of it, so it waits for nothing and passes through"})
			continue
		}
		single := true
		for _, u := range ups {
			if u.branches > 1 {
				single = false
			}
		}
		if single {
			out = append(out, GraphWarning{Kind: warnJoinSingleBranch, StepID: steps[j].ID,
				Message: "only one branch of the split above join " + quote(steps[j].Name) + " can reach it, so it waits for nothing"})
		}
	}

	// A split whose branches can reach joins with nothing in common.
	for i := range steps {
		for _, group := range splits[i] {
			var sets []map[int]bool
			for _, t := range group {
				set := map[int]bool{}
				for k := range reach(t) {
					if joins[k] {
						set[k] = true
					}
				}
				if len(set) > 0 {
					sets = append(sets, set)
				}
			}
			if len(sets) < 2 {
				continue
			}
			common := false
			for k := range sets[0] {
				all := true
				for _, o := range sets[1:] {
					if !o[k] {
						all = false
						break
					}
				}
				if all {
					common = true
					break
				}
			}
			if !common {
				out = append(out, GraphWarning{Kind: warnJoinsDisagree, StepID: steps[i].ID,
					Message: "the branches that step " + quote(steps[i].Name) + " starts can reach different joins, so they never meet (the run fails if they do)"})
				break
			}
		}
	}
	return out
}

func quote(s string) string { return "\"" + s + "\"" }

// fieldWarnings are the typed checks of the references of a sub-workflow or
// for-each step (IMM-3176): a path into the output of a prompt step that
// declares fields must name a declared field (unknown_field), and a for-each
// list path must name a list (not_a_list). A step with free output, a step
// whose slug is ambiguous or missing (reported by the untyped checks), and a
// path outside output (answer, run_id, ...) are not checked. Names resolve in
// the step's scope (IMM-3218), and a list path item.<path> in a body is checked
// against the object_list the enclosing for-each runs over.
func fieldWarnings(s graphStep, sc graphScopes, mapNames []string) []GraphWarning {
	var out []GraphWarning
	seen := map[string]bool{}
	report := func(expr, owner string, typ string, found, isList bool) {
		switch {
		case !found:
			if !seen[expr] {
				seen[expr] = true
				out = append(out, GraphWarning{Kind: warnUnknownField, StepID: s.ID,
					Message: "step " + quote(s.Name) + " reads " + quote(expr) + ", but " + owner + " does not declare that field"})
			}
		case isList && typ != fieldTextList && typ != fieldObjectList:
			out = append(out, GraphWarning{Kind: warnNotAList, StepID: s.ID,
				Message: "step " + quote(s.Name) + " runs over " + quote(expr) + ", which is not a list: choose a list field of " + owner})
		}
	}
	check := func(r templateRef, isList bool) {
		if r.Kind == refItem && isList {
			subs, owner, ok := sc.itemFields(s.Parent)
			if !ok || len(r.Path) == 0 {
				return
			}
			typ, found := outputPathType(subFieldsAsFields(subs), r.Path)
			report("item."+strings.Join(r.Path, "."), owner, typ, found, true)
			return
		}
		if r.Kind != refStep || len(r.Path) < 2 || r.Path[0] != "output" {
			return
		}
		target, n, _ := sc.lookup(s.Parent, r.Name)
		if n != 1 {
			return
		}
		fields := targetFields(target)
		if len(fields) == 0 {
			return
		}
		typ, found := outputPathType(fields, r.Path[1:])
		report("steps."+r.Name+"."+strings.Join(r.Path, "."), quote(target.Name), typ, found, isList)
	}
	if s.Kind == kindForEach && s.ListPath != "" {
		if r, err := parseForEachListPath(s.ListPath); err == nil {
			check(r, true)
		}
	}
	for _, n := range mapNames {
		if rs, err := templateRefs(s.InputMap[n]); err == nil {
			for _, r := range rs {
				check(r, false)
			}
		}
	}
	return out
}

// targetFields are the fields a step's output declares: a prompt step's own, or
// the outputs the workflow a sub-workflow step calls declares (IMM-3177); none
// is free output.
func targetFields(target graphStep) []OutputField {
	if target.Kind == kindSubWorkflow && target.Callee != nil {
		return calleeFields(target.Callee.Outputs)
	}
	return target.OutputFields
}

// itemFields are the fields of the item in the body of the for-each forEach
// (IMM-3218): known when the for-each runs over steps.<step>.output.<field>, a
// declared object_list. owner names that list for a message.
func (sc graphScopes) itemFields(forEach string) ([]OutputSubField, string, bool) {
	f, ok := sc.byID[forEach]
	if !ok || f.Kind != kindForEach {
		return nil, "", false
	}
	r, err := parseListPath(strings.TrimSpace(f.ListPath))
	if err != nil || len(r.Path) != 2 || r.Path[0] != "output" {
		return nil, "", false
	}
	target, n, _ := sc.lookup(f.Parent, r.Name)
	if n != 1 {
		return nil, "", false
	}
	for _, fd := range targetFields(target) {
		if fd.Name == r.Path[1] && fd.Type == fieldObjectList {
			return fd.Fields, "the items of " + quote("steps."+r.Name+"."+strings.Join(r.Path, ".")), true
		}
	}
	return nil, "", false
}

// subFieldsAsFields reads an object's fields as top-level fields, for
// outputPathType.
func subFieldsAsFields(subs []OutputSubField) []OutputField {
	out := make([]OutputField, 0, len(subs))
	for _, f := range subs {
		out = append(out, OutputField{Name: f.Name, Label: f.Label, Type: f.Type})
	}
	return out
}
