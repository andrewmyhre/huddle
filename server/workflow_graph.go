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
	Kind    string `json:"kind" enum:"no_steps,unreachable,no_exit,missing_workflow,no_list_path,join_single_branch,join_without_split,joins_disagree,unknown_step_ref,ambiguous_step_ref,missing_input,undeclared_input,unknown_field,not_a_list,gate_without_answers,missing_output_source" doc:"no_steps: the workflow has no step. unreachable: no path from the first step reaches the step. no_exit: no path from the step reaches an output that ends the run (a loop with no way out). An unlinked output ends the run, so there is no dead-end warning. missing_workflow: a sub-workflow or for-each step has no called workflow (never set, or deleted). no_list_path: a for-each step has no list path. join_single_branch: only one branch of a split upstream can reach the join, so it waits for nothing. join_without_split: no split is upstream of the join, so it passes through. joins_disagree: the branches of one split can reach different joins. unknown_step_ref: an input mapping or list path names a step that is not in the workflow. ambiguous_step_ref: it names a step name two steps share. missing_input: a required input of the called workflow has no mapping. undeclared_input: the mapping names an input the called workflow does not declare. unknown_field: an input mapping or list path reads a field a prompt step does not declare (a step with free output is not checked). not_a_list: a for-each list path names a declared field that is not a list. gate_without_answers: an approval step declares no answer for the person to choose. An approval step's message and shown outputs are checked for unknown_step_ref, ambiguous_step_ref and unknown_field too. missing_output_source: a declared output of the workflow is taken from a step or field that is gone, or that has changed type; the output is empty in a run until it is chosen again. The blocking kinds, which refuse a run, are no_steps, no_exit, missing_workflow, no_list_path, missing_input, undeclared_input and gate_without_answers."`
	StepID  string `json:"step_id,omitempty" required:"false" format:"uuid" doc:"The step the warning is about; absent for no_steps."`
	Message string `json:"message" doc:"A sentence a person can read."`
}

// validateGraph returns the warnings for the graph, each kind in step order;
// none means nothing to check.
func validateGraph(steps []graphStep, links []graphLink) []GraphWarning {
	if len(steps) == 0 {
		return []GraphWarning{{Kind: warnNoSteps, Message: "the workflow has no steps"}}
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

	// The start is the first top-level step (IMM-3217, ADR 0006 section 3.1):
	// with no body steps, position 0 as before.
	start := 0
	for i, s := range steps {
		if s.Parent == "" {
			start = i
			break
		}
	}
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

	var warnings []GraphWarning
	for i, s := range steps {
		if !reached[i] {
			warnings = append(warnings, GraphWarning{Kind: warnUnreachable, StepID: s.ID,
				Message: "step " + quote(s.Name) + " cannot be reached from the first step"})
		}
		if !canEnd[i] {
			warnings = append(warnings, GraphWarning{Kind: warnNoExit, StepID: s.ID,
				Message: "step " + quote(s.Name) + " is in a loop with no way out: link one of its outputs, or a step it leads to, to End or leave it unlinked"})
		}
	}
	warnings = append(warnings, kindWarnings(steps)...)
	warnings = append(warnings, gateWarnings(steps)...)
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
	warnings = append(warnings, joinWarnings(steps, edges, splits, start, startSplit)...)
	return warnings
}

// kindWarnings are the warnings of sub-workflow and for-each steps: a missing
// callee or list, references to steps that are not there, and a mapping that
// does not fit the called workflow's inputs.
func kindWarnings(steps []graphStep) []GraphWarning {
	slugs := map[string]int{}
	for _, s := range steps {
		slugs[stepSlugOf(s.Name)]++
	}
	var out []GraphWarning
	for _, s := range steps {
		if s.Kind != kindSubWorkflow && s.Kind != kindForEach {
			continue
		}
		if s.CallWorkflow == "" {
			out = append(out, GraphWarning{Kind: warnMissingWorkflow, StepID: s.ID,
				Message: "step " + quote(s.Name) + " has no workflow to run: choose one (the workflow it called may have been deleted)"})
		}
		if s.Kind == kindForEach && strings.TrimSpace(s.ListPath) == "" {
			out = append(out, GraphWarning{Kind: warnNoListPath, StepID: s.ID,
				Message: "step " + quote(s.Name) + " has no list to run over: choose the list an earlier step produces"})
		}
		// References, in a stable order: the list path, then the mapping by input name.
		var refs []templateRef
		if s.ListPath != "" {
			if r, err := parseListPath(s.ListPath); err == nil {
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
		out = append(out, fieldWarnings(s, steps, slugs, names)...)
		seen := map[string]bool{}
		for _, r := range refs {
			if r.Kind != refStep || seen[r.Name] {
				continue
			}
			seen[r.Name] = true
			switch slugs[r.Name] {
			case 0:
				out = append(out, GraphWarning{Kind: warnUnknownStepRef, StepID: s.ID,
					Message: "step " + quote(s.Name) + " refers to a step " + quote(r.Name) + " that this workflow does not have"})
			case 1:
			default:
				out = append(out, GraphWarning{Kind: warnAmbiguousStepRef, StepID: s.ID,
					Message: "step " + quote(s.Name) + " refers to " + quote(r.Name) + ", which more than one step is called: rename one of them"})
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
// path outside output (answer, run_id, ...) are not checked.
func fieldWarnings(s graphStep, steps []graphStep, slugs map[string]int, mapNames []string) []GraphWarning {
	bySlug := map[string]graphStep{}
	for _, st := range steps {
		if slugs[stepSlugOf(st.Name)] == 1 {
			bySlug[stepSlugOf(st.Name)] = st
		}
	}
	var out []GraphWarning
	seen := map[string]bool{}
	check := func(r templateRef, isList bool) {
		target, ok := bySlug[r.Name]
		if r.Kind != refStep || !ok || len(r.Path) < 2 || r.Path[0] != "output" {
			return
		}
		// A prompt step's fields, or the outputs the workflow a sub-workflow
		// step calls declares (IMM-3177); a callee with none is free output.
		fields := target.OutputFields
		if target.Kind == kindSubWorkflow && target.Callee != nil {
			fields = calleeFields(target.Callee.Outputs)
		}
		if len(fields) == 0 {
			return
		}
		expr := "steps." + r.Name + "." + strings.Join(r.Path, ".")
		typ, found := outputPathType(fields, r.Path[1:])
		switch {
		case !found:
			if !seen[expr] {
				seen[expr] = true
				out = append(out, GraphWarning{Kind: warnUnknownField, StepID: s.ID,
					Message: "step " + quote(s.Name) + " reads " + quote(expr) + ", but " + quote(target.Name) + " does not declare that field"})
			}
		case isList && typ != fieldTextList && typ != fieldObjectList:
			out = append(out, GraphWarning{Kind: warnNotAList, StepID: s.ID,
				Message: "step " + quote(s.Name) + " runs over " + quote(expr) + ", which is not a list: choose a list field of " + quote(target.Name)})
		}
	}
	if s.Kind == kindForEach && s.ListPath != "" {
		if r, err := parseListPath(s.ListPath); err == nil {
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
