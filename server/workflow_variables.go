package server

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Workflow variables (IMM-3233; owner request 2026-12-11). A declared output
// field of a step (workflow_output_fields.go) may be promoted to a variable,
// stored as "variable": true on the field. Any following step reads it with
// the input syntax, {{name}}, the field's name. It resolves as
// {{steps.<step>.output.<name>}} does: the stored output of the latest
// finished execution of the promoting step that the reading branch can see,
// empty before that step has run. It names the step by id, not by slug, so a
// rename does not break a reference and two steps sharing a slug do not make
// it ambiguous.
//
// The rules, held by the step routes, the workflow route (inputs) and the
// import:
//
//   - the name follows the input rule (a field's name already does);
//   - it is not item, item_index or steps (reserved);
//   - it is not one of the workflow's inputs;
//   - one variable per name across the workflow, bodies included;
//   - a yielding step (IMM-3222) promotes nothing, and a step that promotes a
//     field cannot be made yielding (migration 000130 holds it too).
//
// Where it resolves: every template (a prompt step's prompt, a gate's
// message, an input map), a for-each's list path and a gate's shown output,
// which may be the bare name. Precedence: a declared input wins over a
// variable of the same name. The routes refuse that clash, so it only arises
// in a snapshot written around a racing save; the input wins so that a
// template keeps the meaning it had.
//
// For-each bodies (ADR 0006): a variable promoted by a body step is visible
// only inside that body (and the bodies nested in it), per item, because a
// body's item run walks the body as its snapshot. Outer variables are visible
// inside a body, frozen with the outer scope when the for-each starts
// (freezeScope, as "var:<name>" entries, a null for one with no value yet).
// Outside its body a variable is empty; the graph check warns (body_step_ref).

// reservedVariableNames cannot be variables: item and item_index are a
// for-each's, and steps starts a step path.
var reservedVariableNames = map[string]bool{"item": true, "item_index": true, "steps": true}

// frozenVarPrefix keys a variable in a body's frozen scope (IMM-3233). A step
// slug never holds ':', so it cannot clash with a step's entry.
const frozenVarPrefix = "var:"

// varLookup resolves a variable by name: its value, whether it has one, and
// whether the name is a variable in scope at all (so a prompt can tell a
// variable that has no value yet, which is empty, from a name it leaves as
// written).
type varLookup func(name string) (value any, ok, isVar bool)

// variableNameRef reads a bare variable name (a for-each list path or a gate's
// shown output): a name of the input form that is not reserved.
func variableNameRef(s string) (templateRef, bool) {
	s = strings.TrimSpace(s)
	if len(s) > maxWorkflowInputName || !workflowInputName.MatchString(s) || reservedVariableNames[s] {
		return templateRef{}, false
	}
	return templateRef{Kind: refInput, Name: s}, true
}

// promotedFields are the names of the fields a declaration promotes.
func promotedFields(fields []OutputField) []string {
	var out []string
	for _, f := range fields {
		if f.Variable {
			out = append(out, f.Name)
		}
	}
	return out
}

// checkFieldVariables holds the rules one declaration can break alone: a
// promoted field's name is not reserved, and a yielding step promotes nothing.
func checkFieldVariables(fields []OutputField, yield bool) error {
	for _, n := range promotedFields(fields) {
		switch {
		case yield:
			return huma.Error422UnprocessableEntity("output field " + quote(n) + " cannot be a variable: a step that yields cannot promote its output fields (turn yield off, or the variable)")
		case reservedVariableNames[n]:
			return huma.Error422UnprocessableEntity("output field " + quote(n) + " cannot be a variable: item, item_index and steps are reserved names")
		}
	}
	return nil
}

// checkStepVariables holds the variable rules for the step id about to have
// fields and yield, against all (the workflow's steps as read under its lock;
// the step's own row, if any, is skipped) and the workflow's inputs.
func checkStepVariables(all []stepRow, inputs []WorkflowDeclaredInput, id pgtype.UUID, fields []OutputField, yield bool) error {
	if err := checkFieldVariables(fields, yield); err != nil {
		return err
	}
	names := promotedFields(fields)
	if len(names) == 0 {
		return nil
	}
	input := map[string]bool{}
	for _, in := range inputs {
		input[in.Name] = true
	}
	other := map[string]string{}
	for _, r := range all {
		if r.ID == id {
			continue
		}
		for _, n := range promotedFields(outputFieldsOf(r.OutputFields)) {
			other[n] = r.Name
		}
	}
	for _, n := range names {
		switch {
		case input[n]:
			return huma.Error422UnprocessableEntity("output field " + quote(n) + " cannot be a variable: the workflow has an input named " + quote(n))
		case other[n] != "":
			return huma.Error422UnprocessableEntity("output field " + quote(n) + " cannot be a variable: step " + quote(other[n]) + " already promotes a variable named " + quote(n))
		}
	}
	return nil
}

// checkInputVariables refuses an input that has the name of a variable one of
// steps promotes (IMM-3233).
func checkInputVariables(inputs []WorkflowDeclaredInput, steps []stepRow) error {
	owner := map[string]string{}
	for _, r := range steps {
		for _, n := range promotedFields(outputFieldsOf(r.OutputFields)) {
			owner[n] = r.Name
		}
	}
	for _, in := range inputs {
		if s, ok := owner[in.Name]; ok {
			return huma.Error422UnprocessableEntity("input " + quote(in.Name) + " has the name of a variable that step " + quote(s) + " promotes: rename one of them")
		}
	}
	return nil
}

// ---- the run ----

// snapshotVariables are the variables a snapshot's own steps promote, by
// name: the id of the promoting step. A body's steps are not its own (a body
// item run walks them as its snapshot), and a name that is a declared input is
// left out (the input wins). A run stored before variables has none.
func snapshotVariables(snap WorkflowRunSnapshot) map[string]string {
	input := map[string]bool{}
	for _, in := range snap.Inputs {
		input[in.Name] = true
	}
	out := map[string]string{}
	for i := range snap.Steps {
		s := &snap.Steps[i]
		for _, n := range promotedFields(s.OutputFields) {
			if _, dup := out[n]; !dup && !input[n] {
				out[n] = s.ID
			}
		}
	}
	return out
}

// latestVariable reads the variable name of the step id among execs: the
// output field of the latest finished execution of that step. ok is false
// when the step has not finished, or its output lacks the field (an answer's
// field when another answer was picked).
func latestVariable(execs []sqlc.WorkflowRunStep, id, name string) (any, bool) {
	for i := len(execs) - 1; i >= 0; i-- {
		x := execs[i]
		if x.Status != RunFinished || uuidString(x.StepID) != id {
			continue
		}
		var stored any
		if len(x.Output) == 0 || json.Unmarshal(x.Output, &stored) != nil {
			return nil, false
		}
		return pathValue(stored, []string{"output", name})
	}
	return nil, false
}

// bodyVariables adds to into the names the steps of the bodies under steps
// promote, nested bodies included.
func bodyVariables(steps []RunSnapshotStep, into map[string]bool) {
	for i := range steps {
		if b := steps[i].Body; b != nil {
			for j := range b.Steps {
				for _, n := range promotedFields(b.Steps[j].OutputFields) {
					into[n] = true
				}
			}
			bodyVariables(b.Steps, into)
		}
	}
}

// variables is the variable lookup of b's templates: the snapshot's own
// variables over the executions b can see, then, in a body's item run, the
// outer variables its for-each froze. A variable of a body below is a
// variable with no value here (it is not visible outside its body), so a
// prompt writes it empty rather than as written. So is one of a body this
// item run is not in (a sibling body's): the for-each froze it as null
// (freezeVariables), since the item run's snapshot holds only its body.
func (w *runWalk) variables(b *runBranch) varLookup {
	own := snapshotVariables(w.snap)
	input := map[string]bool{}
	for _, in := range w.snap.Inputs {
		input[in.Name] = true
	}
	below := map[string]bool{}
	bodyVariables(w.snap.Steps, below)
	var vis []sqlc.WorkflowRunStep
	seen := false
	return func(name string) (any, bool, bool) {
		if id, ok := own[name]; ok {
			if !seen {
				vis, seen = w.visible(b), true
			}
			v, has := latestVariable(vis, id, name)
			return v, has, true
		}
		if input[name] {
			return nil, false, false
		}
		raw, ok := w.outer[frozenVarPrefix+name]
		if !ok {
			return nil, false, below[name]
		}
		var v any
		if json.Unmarshal(raw, &v) != nil || v == nil {
			return nil, false, true
		}
		return v, true, true
	}
}

// freezeVariables adds to frozen the outer variables the body's templates
// read (IMM-3233), as b sees them now: the value, or null for a variable with
// none yet, so the item run still knows the name is a variable.
func (w *runWalk) freezeVariables(b *runBranch, body []RunSnapshotStep, frozen map[string]json.RawMessage) {
	names := map[string]bool{}
	bodyVarRefs(body, names)
	if len(names) == 0 {
		return
	}
	own := snapshotVariables(w.snap)
	// The body variables of other bodies: every one under this snapshot less
	// those the body itself (or a body in it) promotes.
	below, inBody := map[string]bool{}, map[string]bool{}
	bodyVariables(w.snap.Steps, below)
	bodyVariables([]RunSnapshotStep{{Body: &RunSnapshotBody{Steps: body}}}, inBody)
	vars := w.variables(b)
	for n := range names {
		// Only a variable visible here: the snapshot's own, or one frozen
		// further out. Any other body's variable (of a sibling body, say) is
		// frozen as null, so it reads empty in the body as it does here; a
		// body's own variable still wins there, as its own.
		if _, mine := own[n]; !mine {
			if _, outer := w.outer[frozenVarPrefix+n]; !outer {
				if below[n] && !inBody[n] {
					frozen[frozenVarPrefix+n] = json.RawMessage("null")
				}
				continue
			}
		}
		v, ok, isVar := vars(n)
		if !isVar {
			continue
		}
		raw := json.RawMessage("null")
		if ok {
			if enc, err := json.Marshal(v); err == nil {
				raw = enc
			}
		}
		frozen[frozenVarPrefix+n] = raw
	}
}

// bodyVarRefs adds to into every bare name the templates of steps read,
// nested bodies included: names that may be variables.
func bodyVarRefs(steps []RunSnapshotStep, into map[string]bool) {
	for i := range steps {
		s := &steps[i]
		for _, n := range templateNames(s.Prompt, s.InputMap, s.ListPath, s.ShowOutputs) {
			into[n] = true
		}
		if s.Body != nil {
			bodyVarRefs(s.Body.Steps, into)
		}
	}
}

// templateNames lists the bare names ({{name}}) a step's templates read, each
// once in a stable order: its prompt (as a prompt substitutes it and as a
// gate's message parses it), its input map, its list path and its shown
// outputs.
func templateNames(prompt string, inputMap map[string]string, listPath string, show []string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(r templateRef) {
		if r.Kind == refInput && !seen[r.Name] {
			seen[r.Name] = true
			out = append(out, r.Name)
		}
	}
	for _, m := range promptPlaceholder.FindAllStringSubmatch(prompt, -1) {
		if r, ok := variableNameRef(m[1]); ok {
			add(r)
		}
	}
	texts := []string{prompt}
	keys := make([]string, 0, len(inputMap))
	for k := range inputMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		texts = append(texts, inputMap[k])
	}
	for _, t := range texts {
		refs, _ := templateRefs(t)
		for _, r := range refs {
			add(r)
		}
	}
	for _, p := range append([]string{listPath}, show...) {
		if r, ok := variableNameRef(p); ok {
			add(r)
		}
	}
	return out
}

// ---- the graph check ----

// Kinds of GraphWarning for variables.
const (
	// warnVariableNotUpstream: a variable read where its step is not upstream.
	warnVariableNotUpstream = "variable_not_upstream"
	// warnUnknownVariable: a bare name that is neither an input nor a variable.
	warnUnknownVariable = "unknown_variable"
)

// variableWarnings are the advice on variables (IMM-3233): a step that reads a
// variable whose promoting step is not upstream of it (variable_not_upstream;
// the value may be empty), one that reads a body's variable outside that body
// (body_step_ref; it is always empty there), and a for-each that runs over a
// variable that is not a list (not_a_list). Upstream is reachability along
// the links within the promoting step's scope: from it to the reading step,
// or to the for-each whose body holds the reader. A bare name that no step
// promotes and inputs does not declare is unknown_variable (a typo, or a
// variable whose step was deleted or un-promoted): a prompt keeps it as
// written, a gate shows nothing and a for-each fails. A for-each's bare list path
// that names an input rather than a variable is not_a_list (an input is
// text).
func variableWarnings(steps []graphStep, links []graphLink, sc graphScopes, inputs []WorkflowDeclaredInput) []GraphWarning {
	type def struct {
		step  graphStep
		field OutputField
	}
	defs := map[string]def{}
	for _, s := range steps {
		for _, f := range s.OutputFields {
			if _, dup := defs[f.Name]; f.Variable && !dup {
				defs[f.Name] = def{s, f}
			}
		}
	}
	input := map[string]bool{}
	for _, in := range inputs {
		input[in.Name] = true
	}
	next := map[string][]string{}
	for _, l := range links {
		if l.To != "" {
			next[l.From] = append(next[l.From], l.To)
		}
	}
	// reaches: a path of one link or more from from to to.
	reaches := func(from, to string) bool {
		seen := map[string]bool{}
		stack := append([]string(nil), next[from]...)
		for len(stack) > 0 {
			at := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if at == to {
				return true
			}
			if !seen[at] {
				seen[at] = true
				stack = append(stack, next[at]...)
			}
		}
		return false
	}
	var out []GraphWarning
	for _, s := range steps {
		for _, n := range templateNames(s.Prompt, s.InputMap, s.ListPath, s.ShowOutputs) {
			d, ok := defs[n]
			if !ok {
				isList := s.Kind == kindForEach && strings.TrimSpace(s.ListPath) == n
				switch {
				case isList && input[n]:
					out = append(out, GraphWarning{Kind: warnNotAList, StepID: s.ID,
						Message: fmt.Sprintf("step %s runs over the input %s, which is text, not a list: run over a list variable or a list field", quote(s.Name), quote(n))})
				case isList:
					out = append(out, GraphWarning{Kind: warnUnknownVariable, StepID: s.ID,
						Message: fmt.Sprintf("step %s runs over %s, but no step promotes a variable named %s, so a run fails the step: it is not a list", quote(s.Name), quote(n), quote(n))})
				case !input[n]:
					out = append(out, GraphWarning{Kind: warnUnknownVariable, StepID: s.ID,
						Message: fmt.Sprintf("step %s uses %s, which is neither an input of the workflow nor a variable a step promotes: a prompt keeps it as written, and anything else reads it as empty", quote(s.Name), quote(n))})
				}
				continue
			}
			// The reader, or the for-each holding it, in the promoter's scope.
			at, found := s.ID, false
			for hops := map[string]bool{}; !hops[at]; at = sc.parentOf[at] {
				hops[at] = true
				if sc.parentOf[at] == d.step.Parent {
					found = true
					break
				}
				if sc.parentOf[at] == "" {
					break
				}
			}
			switch {
			case !found:
				out = append(out, GraphWarning{Kind: warnBodyStepRef, StepID: s.ID,
					Message: "step " + quote(s.Name) + " uses the variable " + quote(n) + ", which step " + quote(d.step.Name) + " promotes in a for-each body it is not in, so the value is empty: read the for-each's yields instead"})
			case !reaches(d.step.ID, at):
				out = append(out, GraphWarning{Kind: warnVariableNotUpstream, StepID: s.ID,
					Message: "step " + quote(s.Name) + " uses the variable " + quote(n) + ", but step " + quote(d.step.Name) + ", which sets it, is not upstream of it, so the value is empty"})
			}
			if s.Kind == kindForEach && strings.TrimSpace(s.ListPath) == n && d.field.Type != fieldTextList && d.field.Type != fieldObjectList {
				out = append(out, GraphWarning{Kind: warnNotAList, StepID: s.ID,
					Message: fmt.Sprintf("step %s runs over the variable %s, which is not a list: choose a list field of %s", quote(s.Name), quote(n), quote(d.step.Name))})
			}
		}
	}
	return out
}

// ---- the YAML document ----

// checkDocVariables holds the variable rules over a whole file (IMM-3233), as
// the routes do: a promoted field's name is not reserved, not an input, and
// promoted once in the workflow, and a yielding step promotes nothing.
func checkDocVariables(d *WorkflowDoc, p *problems) {
	input := map[string]bool{}
	for _, in := range d.Inputs {
		input[in.Name] = true
	}
	first := map[string]string{}
	var walk func(list []DocStep, path string)
	walk = func(list []DocStep, path string) {
		for i := range list {
			s, at := &list[i], fmt.Sprintf("%s[%d]", path, i)
			for j, f := range s.OutputFields {
				if !f.Variable {
					continue
				}
				fat := fmt.Sprintf("%s.output_fields[%d].variable", at, j)
				n := strings.TrimSpace(f.Name)
				switch prev, dup := first[n]; {
				case s.Yield:
					p.add(fat, "output field "+quote(n)+" cannot be a variable: a step that yields cannot promote its output fields")
				case reservedVariableNames[n]:
					p.add(fat, "output field "+quote(n)+" cannot be a variable: item, item_index and steps are reserved names")
				case input[n]:
					p.add(fat, "output field "+quote(n)+" cannot be a variable: the workflow has an input named "+quote(n))
				case dup:
					p.add(fat, "output field "+quote(n)+" cannot be a variable: "+prev+" already promotes a variable named "+quote(n))
				default:
					first[n] = at
				}
			}
			walk(s.Steps, at+".steps")
		}
	}
	walk(d.Steps, "steps")
}
