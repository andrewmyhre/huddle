package server

// The workflow graph check (IMM-2030, epic IMM-1997). A workflow is a graph:
// its steps are the nodes, and each step has OUTPUTS, one per declared answer
// plus the implicit Any. A link joins an output to the step that runs next, or
// to End. The first step (position 0) is where a run starts.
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
// The check is computed from the steps and links on every read and is not
// stored.

// Kinds of GraphWarning.
const (
	warnNoSteps     = "no_steps"
	warnUnreachable = "unreachable"
	warnNoExit      = "no_exit"
)

type graphAnswer struct{ ID, Label string }

type graphStep struct {
	ID, Name string
	Answers  []graphAnswer
}

// graphLink joins an output of From to To. Answer "" is the Any output; To ""
// is End.
type graphLink struct{ From, Answer, To string }

// GraphWarning is one thing worth a second look in a workflow's graph.
type GraphWarning struct {
	Kind    string `json:"kind" enum:"no_steps,unreachable,no_exit" doc:"no_steps: the workflow has no step. unreachable: no path from the first step reaches the step. no_exit: no path from the step reaches an output that ends the run (a loop with no way out). An unlinked output ends the run, so there is no dead-end warning."`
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
	linked := map[key]string{}
	for _, l := range links {
		linked[key{l.From, l.Answer}] = l.To
	}
	index := map[string]int{}
	for i, s := range steps {
		index[s.ID] = i
	}

	// edges[i] are the steps step i can go to; exits[i] is true when an output
	// of step i ends the run: an explicit End link, or no link to follow.
	edges := make([][]int, len(steps))
	exits := make([]bool, len(steps))
	resolve := func(i int, to string) {
		if to == "" {
			exits[i] = true
		} else if j, ok := index[to]; ok {
			edges[i] = append(edges[i], j)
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

	reached := make([]bool, len(steps))
	reached[0] = true
	for stack := []int{0}; len(stack) > 0; {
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
	return warnings
}

func quote(s string) string { return "\"" + s + "\"" }
