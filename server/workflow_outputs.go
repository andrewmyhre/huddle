package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"
)

// Workflow outputs (IMM-3177, ADR 0005 section 4.6, D12). A workflow declares
// named outputs, each mapped from one field of one of its steps (or a step's
// answer). When a run ends the engine resolves them from the executions the end
// can see and stores them as the run's output, so a sub-workflow step in a
// caller exposes them as steps.<step>.output.<name>.
//
// The type of an output is the type of its source field. It is stored with the
// output when the workflow is saved, because a caller reads it without the
// callee's steps; the graph check warns when the source has since changed or
// gone (missing_output_source), and a save re-reads it.

const (
	maxWorkflowOutputs     = 20
	maxWorkflowOutputsJSON = 60000
	maxOutputFrom          = 500
	typeAnswer             = fieldText
)

// WorkflowDeclaredOutput is one declared output of a workflow.
type WorkflowDeclaredOutput struct {
	Name        string           `json:"name" doc:"What a caller reads: steps.<step>.output.<name>. A lowercase letter, then lowercase letters, digits and underscores, at most 40 characters. Unique in the workflow."`
	Label       string           `json:"label" doc:"What a person sees: 1 to 100 characters once trimmed."`
	Description string           `json:"description" doc:"At most 500 characters; empty when none."`
	From        string           `json:"from" doc:"The step field it is taken from: steps.<step>.output.<field>, or steps.<step>.answer."`
	Type        string           `json:"type" enum:"text,number,yes_no,object,text_list,object_list" doc:"The base type of the source field when the workflow was saved. The legacy text_list and object_list mean text and object with list set."`
	List        bool             `json:"list,omitempty" required:"false" doc:"True when the source field was a list of its type. Omitted is false."`
	Fields      []OutputSubField `json:"fields,omitempty" required:"false" doc:"For an object: the fields of the object (or of each item of a list of objects)."`
}

// UnmarshalJSON reads the legacy text_list and object_list as their base type
// with List set (IMM-3274), so stored outputs and snapshots load unchanged.
func (o *WorkflowDeclaredOutput) UnmarshalJSON(b []byte) error {
	type plain WorkflowDeclaredOutput
	p := plain(*o)
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	p.Type, p.List = legacyType(p.Type, p.List)
	*o = WorkflowDeclaredOutput(p)
	return nil
}

// WorkflowDeclaredOutputIn is one entry of the outputs a caller sends.
type WorkflowDeclaredOutputIn struct {
	Name        string `json:"name" doc:"A lowercase letter, then lowercase letters, digits and underscores, at most 40 characters. Unique in the workflow."`
	Label       string `json:"label" doc:"1 to 100 characters once trimmed."`
	Description string `json:"description,omitempty" required:"false" doc:"At most 500 characters. Omitted is empty."`
	From        string `json:"from" doc:"The source: steps.<step>.output.<field> for a field a prompt step declares, a declared output of the workflow a sub-workflow step calls, or a for-each count; steps.<step>.answer for a step's chosen answer. The step is named by its slug (lowercase, digits and underscores)."`
	Type        string `json:"type,omitempty" required:"false" doc:"The base type the editor showed for the source. When sent it must equal the source field's type, so a form that is out of date is refused (422). Omitted is not checked. The legacy text_list and object_list mean text and object with list set."`
	List        *bool  `json:"list,omitempty" required:"false" doc:"Whether the editor showed the source as a list. When sent it must equal the source field's list flag (422 otherwise). Omitted is not checked."`
}

// storedOutputs is the declared outputs in the stored form (storedType), as a copy.
func storedOutputs(in []WorkflowDeclaredOutput) []WorkflowDeclaredOutput {
	if in == nil {
		return nil
	}
	out := make([]WorkflowDeclaredOutput, len(in))
	for i, o := range in {
		o.Type, o.List = storedType(o.Type, o.List)
		o.Fields = storedSubFields(o.Fields)
		out[i] = o
	}
	return out
}

// outputsJSON is the stored form of the outputs.
func outputsJSON(in []WorkflowDeclaredOutput) []byte {
	if len(in) == 0 {
		return []byte("[]")
	}
	b, _ := json.Marshal(storedOutputs(in)) // plain strings and slices cannot fail
	return b
}

// outputsOf reads the stored form; a damaged value declares nothing.
func outputsOf(raw []byte) []WorkflowDeclaredOutput {
	out := []WorkflowDeclaredOutput{}
	if len(raw) > 0 {
		if json.Unmarshal(raw, &out) != nil || out == nil {
			return []WorkflowDeclaredOutput{}
		}
	}
	return out
}

// outputSource finds what an output's from names in steps: its type and, for a
// list of objects, the object's fields. problem is worded for the person
// choosing, "" when found. Only a top-level step is a source (IMM-3240): a
// body step runs in a child run per item and is invisible outside its body
// (ADR 0006 section 3.4), and the export and import check outputs against the
// top level.
func outputSource(steps []graphStep, from string) (typ string, list bool, subs []OutputSubField, problem string) {
	if len(from) > maxOutputFrom {
		return "", false, nil, "from is too long"
	}
	ref, err := parseListPath(from)
	if err != nil || ref.Kind != refStep {
		return "", false, nil, "from must look like steps.<step>.output.<field> or steps.<step>.answer"
	}
	var found []graphStep
	inBody := ""
	for _, s := range steps {
		if stepSlugOf(s.Name) != ref.Name {
			continue
		}
		if s.Parent != "" {
			inBody = s.Name
			continue
		}
		found = append(found, s)
	}
	switch {
	case len(found) == 0 && inBody != "":
		return "", false, nil, "step " + quote(inBody) + " is inside a for-each body, so it cannot be a workflow output: choose a top-level step, such as the for-each"
	case len(found) == 0:
		return "", false, nil, "the workflow has no step " + quote(ref.Name)
	case len(found) > 1:
		return "", false, nil, "more than one step is called " + quote(found[0].Name) + ", so it cannot be chosen: rename one"
	}
	s := found[0]
	if len(ref.Path) == 1 && ref.Path[0] == "answer" {
		return typeAnswer, false, nil, ""
	}
	if len(ref.Path) != 2 || ref.Path[0] != "output" {
		return "", false, nil, "from must look like steps.<step>.output.<field> or steps.<step>.answer"
	}
	field := ref.Path[1]
	switch s.Kind {
	case kindSubWorkflow:
		if s.Callee == nil {
			return "", false, nil, "step " + quote(s.Name) + " has no workflow to call"
		}
		for _, o := range s.Callee.Outputs {
			if o.Name == field {
				return o.Type, o.List, o.Fields, ""
			}
		}
		return "", false, nil, "the workflow step " + quote(s.Name) + " calls does not declare an output " + quote(field)
	case kindForEach:
		switch field {
		case "count", "finished", "failed", "skipped":
			return fieldNumber, false, nil, ""
		}
		return "", false, nil, "a for-each step offers the counts count, finished, failed and skipped"
	case kindJoin:
		return "", false, nil, "a join has no fields to choose"
	case "", kindPrompt, kindApproval:
		// An approval gate always has the comment (graphFields adds it).
		if len(s.OutputFields) == 0 {
			return "", false, nil, "step " + quote(s.Name) + " does not declare output fields: declare " + quote(field) + " on it first"
		}
		for _, f := range s.OutputFields {
			if f.Name == field {
				return f.Type, f.List, f.Fields, ""
			}
		}
		return "", false, nil, "step " + quote(s.Name) + " does not declare a field " + quote(field)
	}
	return "", false, nil, "step " + quote(s.Name) + " has no fields to choose"
}

// cleanWorkflowOutputs validates the list a caller sends against the
// workflow's steps (at most 20, unique names of the form of an input's, a
// label, a source that exists and, when the caller sent one, a type that
// matches the source's) and returns it with each type filled in.
func cleanWorkflowOutputs(in []WorkflowDeclaredOutputIn, steps []graphStep) ([]WorkflowDeclaredOutput, error) {
	if len(in) > maxWorkflowOutputs {
		return nil, huma.Error422UnprocessableEntity(fmt.Sprintf("a workflow declares at most %d outputs", maxWorkflowOutputs))
	}
	out := make([]WorkflowDeclaredOutput, 0, len(in))
	seen := map[string]bool{}
	for i, x := range in {
		where := fmt.Sprintf("outputs[%d]: ", i)
		name, label, desc := x.Name, strings.TrimSpace(x.Label), strings.TrimSpace(x.Description)
		switch {
		case hasNULChar(x.Name) || hasNULChar(x.Label) || hasNULChar(x.Description) || hasNULChar(x.From):
			return nil, huma.Error422UnprocessableEntity(where + "must not contain a NUL character")
		case len(name) > maxWorkflowInputName || !workflowInputName.MatchString(name):
			return nil, huma.Error422UnprocessableEntity(where + "name must be a lowercase letter then lowercase letters, digits or underscores, at most 40 characters")
		case seen[name]:
			return nil, huma.Error422UnprocessableEntity(where + "name " + quote(name) + " is declared twice")
		case utf8.RuneCountInString(label) < 1 || utf8.RuneCountInString(label) > maxOutputFieldLabel:
			return nil, huma.Error422UnprocessableEntity(where + "label must be 1 to 100 characters")
		case utf8.RuneCountInString(desc) > maxOutputFieldDesc:
			return nil, huma.Error422UnprocessableEntity(where + "description must be at most 500 characters")
		}
		seen[name] = true
		typ, list, subs, problem := outputSource(steps, x.From)
		if problem != "" {
			return nil, huma.Error422UnprocessableEntity(where + problem)
		}
		// A legacy list type implies the list flag; a type sent with no list is not checked for it.
		sentType, sentList := legacyType(x.Type, false)
		if x.List != nil && !*x.List && (x.Type == legacyTextList || x.Type == legacyObjectList) {
			return nil, huma.Error422UnprocessableEntity(where + "type " + quote(x.Type) + " means a list, which contradicts list false: send type " + quote(sentType) + " with list false, or list true")
		}
		if x.List != nil {
			sentList = *x.List
		}
		sentTyped := x.Type != "" && sentType != typ
		if sentTyped || ((x.List != nil || sentList) && sentList != list) {
			if x.Type == "" {
				sentType = typ
			}
			return nil, huma.Error422UnprocessableEntity(where + "type mismatch: " + quote(x.From) + " is " + typeName(typ, list) + ", not " + typeName(sentType, sentList))
		}
		out = append(out, WorkflowDeclaredOutput{Name: name, Label: label, Description: desc, From: x.From, Type: typ, List: list, Fields: subs})
	}
	if b, _ := json.Marshal(out); len(b) > maxWorkflowOutputsJSON {
		return nil, huma.Error422UnprocessableEntity("the outputs are too large: shorten the labels and descriptions or declare fewer")
	}
	return out, nil
}

// outputWarnings are the graph advice about a workflow's declared outputs: one
// whose source step or field no longer exists, or whose source is now of
// another type than the output says, is null in every run until it is chosen
// again. It blocks nothing.
func outputWarnings(steps []graphStep, outs []WorkflowDeclaredOutput) []GraphWarning {
	var w []GraphWarning
	for _, o := range outs {
		typ, list, _, problem := outputSource(steps, o.From)
		switch {
		case problem != "":
			w = append(w, GraphWarning{Kind: warnMissingOutputSource,
				Message: "the workflow output " + quote(o.Name) + " is taken from " + quote(o.From) + ", which is gone (" + problem + "): choose its source again"})
		case typ != o.Type || list != o.List:
			w = append(w, GraphWarning{Kind: warnMissingOutputSource,
				Message: "the workflow output " + quote(o.Name) + " was " + typeName(o.Type, o.List) + " and its source " + quote(o.From) + " is now " + typeName(typ, list) + ": save the outputs again"})
		}
	}
	return w
}

// rememberFinalOutput resolves the declared outputs of a run whose walk ended
// well and keeps them for finalRunOutput, which stores them with the run. It is
// computed from the executions the root branch can see at the end, so a step in
// a branch that never joined, or that never ran, gives null rather than an
// error. A workflow with no declared outputs keeps nothing. The scope is the
// root branch's as any template's is (scopeOf, IMM-3222), so a body's item run
// resolves with its item and frozen outer scope too.
func (e *WorkflowEngine) rememberFinalOutput(run pgtype.UUID, w *runWalk) {
	if len(w.snap.Outputs) == 0 {
		return
	}
	scope := w.scopeOf(w.root)
	values := make(map[string]any, len(w.snap.Outputs))
	for _, o := range w.snap.Outputs {
		values[o.Name] = nil
		ref, err := parseListPath(o.From)
		if err != nil {
			continue
		}
		if v, ok := scope.resolveRef(ref); ok {
			values[o.Name] = v
		}
	}
	answer := anyAnswer
	vis := w.visible(w.root)
	for i := len(vis) - 1; i >= 0; i-- {
		if vis[i].Status == RunFinished {
			if vis[i].Answer != "" {
				answer = vis[i].Answer
			}
			break
		}
	}
	e.finals.Store(run, declaredRunOutput{answer: answer, values: values})
}

// declaredRunOutput is a run's resolved declared outputs, waiting to be stored.
type declaredRunOutput struct {
	answer string
	values map[string]any
}

// takeFinalOutput is the stored form of the outputs rememberFinalOutput kept for
// run, if any. Over the output cap the values are dropped and truncated is set,
// as for the stopgap output, rather than failing a run whose work succeeded.
func (e *WorkflowEngine) takeFinalOutput(run pgtype.UUID, fits func(json.RawMessage) bool) (json.RawMessage, bool) {
	v, ok := e.finals.LoadAndDelete(run)
	if !ok {
		return nil, false
	}
	d := v.(declaredRunOutput)
	build := func(withValues bool) json.RawMessage {
		m := map[string]any{"answer": d.answer, "output": d.values}
		if !withValues {
			m["output"] = map[string]any{}
			m["truncated"] = true
		}
		b, _ := json.Marshal(m)
		return b
	}
	if full := build(true); fits(full) {
		return full, true
	}
	e.log.Warn("workflow run: the declared outputs are over the output cap and were dropped", zap.String("run", uuidString(run)))
	return build(false), true
}

// outputsOfOrNil is the stored outputs for a snapshot: none is absent.
func outputsOfOrNil(raw []byte) []WorkflowDeclaredOutput {
	if o := outputsOf(raw); len(o) > 0 {
		return o
	}
	return nil
}

// calleeFields are a callee's declared outputs as the fields a caller's
// sub-workflow step exposes, so a path into them is typed like a prompt step's.
func calleeFields(outs []WorkflowDeclaredOutput) []OutputField {
	fields := make([]OutputField, 0, len(outs))
	for _, o := range outs {
		fields = append(fields, OutputField{Name: o.Name, Label: o.Label, Type: o.Type, List: o.List, Description: o.Description, Fields: o.Fields})
	}
	return fields
}
