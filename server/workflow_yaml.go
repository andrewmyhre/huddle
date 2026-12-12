package server

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
	"go.yaml.in/yaml/v3"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/harness/runtime"
)

// The workflow YAML format, version 1 (IMM-3081, part of IMM-3080 and ADR 0005
// section 10). It is the pure half of export and import: ExportWorkflowYAML
// turns a workflow read from the store into bytes, and ImportWorkflowYAML
// turns bytes into a validated WorkflowDoc or a list of Problems, each with
// the YAML path it is about. The routes (IMM-3082) and the UI (IMM-3083)
// build on it; nothing here touches HTTP or the database.
//
// Steps and answers are named by a stable key, never by database id, and a
// link is the `next` of an answer (or of the step, for the implicit Any
// output). `next` is one key or a list of keys (a parallel split). A called
// workflow is named by its name: the importing organization resolves it, the
// format only keeps the name. Every limit and name rule is the one the create
// and patch handlers use (workflow_steps.go, workflow_inputs.go,
// workflow_templates.go); the checks call those functions, so the two cannot
// drift.
//
// Strict: an unknown field is a problem with its path, so a server that does
// not know a newer addition refuses the file instead of dropping it.
//
// A step's declared `output_fields` (IMM-3176) are in the format since IMM-3082.
// IMM-3171 added three optional parts, so a file without them keeps its
// meaning and the version stays 1: the workflow's declared `outputs` (IMM-3177),
// `groups` (IMM-3170) with a step's `group` naming one by its key, and the
// approval kind, whose message is the prompt and whose shown outputs are `show`
// (its answers and output_fields are every step's). A reader from before this
// refuses a file that uses them, because the walker rejects unknown fields.
//
// A declared output's `from` names a step by the slug of its name
// (steps.<slug>.output.<field>), as the route does, not by the file's key. Its
// type and the fields of an object list come from the source and are checked
// against it; an output taken from a called workflow's output can only be
// checked once the importing organization resolves that workflow, so the
// importer finishes that check (planImport).

// WorkflowYAMLVersion is the only version this code reads and writes.
const WorkflowYAMLVersion = 1

// WorkflowDoc is a workflow as a YAML document.
type WorkflowDoc struct {
	Version     int        `yaml:"version"`
	Name        string     `yaml:"name"`
	Description string     `yaml:"description,omitempty"`
	Inputs      []DocInput `yaml:"inputs,omitempty"`
	// Outputs are the workflow's declared outputs (IMM-3177).
	Outputs []DocOutput `yaml:"outputs,omitempty"`
	// Groups are the visual step groups (IMM-3170); a step names one by key.
	Groups []DocGroup `yaml:"groups,omitempty"`
	// Sections are the named sections of the top-level steps (IMM-3258).
	Sections []DocSection `yaml:"sections,omitempty"`
	Steps    []DocStep    `yaml:"steps"`
	_        struct{}     `yaml:"-"`
}

// DocSection is one section (IMM-3258): it starts at the top-level step whose
// key is From. The export lists them in step order; the import takes them in
// any order, since the steps' order is the sections' order.
type DocSection struct {
	Name  string `yaml:"name"`
	Color string `yaml:"color"`
	From  string `yaml:"from"`
}

// DocOutput is one declared output of the workflow (WorkflowDeclaredOutput).
type DocOutput struct {
	Name        string         `yaml:"name"`
	Label       string         `yaml:"label"`
	Description string         `yaml:"description,omitempty"`
	From        string         `yaml:"from"`
	Type        string         `yaml:"type,omitempty"`
	List        bool           `yaml:"list,omitempty"`
	Fields      []DocOutputSub `yaml:"fields,omitempty"`
}

// DocGroup is one step group. Colour gray is the default and is left out.
type DocGroup struct {
	Key   string `yaml:"key"`
	Label string `yaml:"label"`
	Color string `yaml:"color,omitempty"`
}

// DocInput is one declared input (WorkflowDeclaredInput).
type DocInput struct {
	Name        string `yaml:"name"`
	Label       string `yaml:"label"`
	Required    bool   `yaml:"required,omitempty"`
	Description string `yaml:"description,omitempty"`
}

// DocCanvas is a step's place on the canvas.
type DocCanvas struct {
	X *float64 `yaml:"x"`
	Y *float64 `yaml:"y"`
}

// DocStep is one step. Which fields a kind may set is checkKindFields's rule.
type DocStep struct {
	Key  string `yaml:"key"`
	Name string `yaml:"name"`
	// Kind is prompt, join, sub_workflow, for_each or approval; absent is prompt. An
	// approval step's prompt is its message.
	Kind    string     `yaml:"kind,omitempty"`
	Prompt  string     `yaml:"prompt,omitempty"`
	Skill   string     `yaml:"skill,omitempty"`
	Profile string     `yaml:"profile,omitempty"`
	Canvas  *DocCanvas `yaml:"canvas,omitempty"`
	// Group is the key of the step's group, absent for none.
	Group string `yaml:"group,omitempty"`
	// OutputFields are the structured output a prompt step declares (IMM-3176).
	OutputFields []DocOutputField `yaml:"output_fields,omitempty"`
	// Show are an approval step's shown outputs, bare paths (IMM-3179).
	Show []string `yaml:"show,omitempty"`
	// Workflow is the called workflow's name (sub_workflow and for_each).
	Workflow string `yaml:"workflow,omitempty"`
	// Inputs is the step's input_map (sub_workflow and for_each).
	Inputs map[string]string `yaml:"inputs,omitempty"`
	// List is the for_each's list_path; Concurrency its 1 to 4 (0 is absent).
	List        string `yaml:"list,omitempty"`
	Concurrency *int   `yaml:"concurrency,omitempty"`
	// JoinRule is a join's fan-in rule (IMM-3193): all_finish or first; absent
	// is all_succeed.
	JoinRule string `yaml:"join_rule,omitempty"`
	// Yield marks a body step whose finished executions append to the
	// for-each's yields (ADR 0006 section 3.5, IMM-3222). Only a body step can
	// yield: the import refuses it at the top level, as the step routes do.
	Yield   bool        `yaml:"yield,omitempty"`
	Answers []DocAnswer `yaml:"answers,omitempty"`
	// Steps is a for_each's inline body (IMM-3223, ADR 0006 section 3.7): a
	// nested list in the same format, run once per item. A for_each has either
	// Workflow and Inputs (the call form) or Steps. Keys are unique across the
	// file; a `next` in the body names keys of the body's own list only.
	Steps []DocStep `yaml:"steps,omitempty"`
	// Next is the link of the implicit Any output.
	Next *Targets `yaml:"next,omitempty"`
}

// DocOutputField is one declared output field of a prompt step
// (OutputField); an object field holds the fields of its objects. List makes
// it a list of its type (IMM-3274); the import still reads the legacy text_list
// and object_list types.
type DocOutputField struct {
	Name        string         `yaml:"name"`
	Label       string         `yaml:"label"`
	Type        string         `yaml:"type"`
	List        bool           `yaml:"list,omitempty"`
	Description string         `yaml:"description,omitempty"`
	Fields      []DocOutputSub `yaml:"fields,omitempty"`
	// Answer is the label of the step's answer the field belongs to, absent
	// for a field every outcome has (IMM-3195).
	Answer string `yaml:"answer,omitempty"`
	// Variable promotes the field to a workflow variable (IMM-3233); the
	// import holds the routes' rules (checkDocVariables).
	Variable bool `yaml:"variable,omitempty"`
}

// DocOutputSub is a field of the objects of an object field.
type DocOutputSub struct {
	Name        string `yaml:"name"`
	Label       string `yaml:"label"`
	Type        string `yaml:"type"`
	List        bool   `yaml:"list,omitempty"`
	Description string `yaml:"description,omitempty"`
}

// outputFieldsOfDoc and docOutputFields convert between the file's form and
// the API's, which cleanOutputFields checks. The file names a field's answer by
// label and the API by id: outputFieldsOfDoc leaves AnswerID empty (the import
// sets it once the answers have ids, answerFieldIDs), and docOutputFields
// takes the step's answer labels by id.
func outputFieldsOfDoc(in []DocOutputField) []OutputField {
	out := make([]OutputField, 0, len(in))
	for _, f := range in {
		o := OutputField{Name: f.Name, Label: f.Label, Type: f.Type, List: f.List, Description: f.Description, Variable: f.Variable}
		o.Type, o.List = legacyType(o.Type, o.List)
		for _, s := range f.Fields {
			st, sl := legacyType(s.Type, s.List)
			o.Fields = append(o.Fields, OutputSubField{Name: s.Name, Label: s.Label, Type: st, List: sl, Description: s.Description})
		}
		out = append(out, o)
	}
	return out
}

func docOutputFields(in []OutputField, answerLabels map[string]string) []DocOutputField {
	var out []DocOutputField
	for _, f := range in {
		o := DocOutputField{Name: f.Name, Label: f.Label, Type: f.Type, List: f.List, Description: f.Description, Answer: answerLabels[f.AnswerID], Variable: f.Variable}
		for _, s := range f.Fields {
			o.Fields = append(o.Fields, DocOutputSub{Name: s.Name, Label: s.Label, Type: s.Type, List: s.List, Description: s.Description})
		}
		out = append(out, o)
	}
	return out
}

// DocAnswer is one declared answer and its link.
type DocAnswer struct {
	Key       string   `yaml:"key"`
	Label     string   `yaml:"label"`
	Condition string   `yaml:"condition,omitempty"`
	Next      *Targets `yaml:"next,omitempty"`
}

// Targets is where an output links: step keys. A nil *Targets is no link; a
// non-nil one with no keys is the explicit End link (`next: []`).
type Targets struct{ Keys []string }

// MarshalYAML writes one key as a scalar and several as a flow list.
func (t Targets) MarshalYAML() (any, error) {
	if len(t.Keys) == 1 {
		return t.Keys[0], nil
	}
	n := &yaml.Node{Kind: yaml.SequenceNode, Style: yaml.FlowStyle}
	for _, k := range t.Keys {
		n.Content = append(n.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k})
	}
	return n, nil
}

// UnmarshalYAML reads a key or a list of keys.
func (t *Targets) UnmarshalYAML(n *yaml.Node) error {
	switch n.Kind {
	case yaml.ScalarNode:
		if n.Tag != "!!str" {
			return nextTypeErr(n)
		}
		t.Keys = []string{n.Value}
	case yaml.SequenceNode:
		t.Keys = []string{}
		for _, c := range n.Content {
			if c.Kind != yaml.ScalarNode || c.Tag != "!!str" {
				return nextTypeErr(n)
			}
			t.Keys = append(t.Keys, c.Value)
		}
	default:
		return nextTypeErr(n)
	}
	return nil
}

// nextTypeErr is a TypeError, so the importer can put a path to its line.
func nextTypeErr(n *yaml.Node) error {
	return &yaml.TypeError{Errors: []string{fmt.Sprintf("line %d: next must be a step key or a list of step keys", n.Line)}}
}

// Problem is one thing wrong with a file, at a YAML path such as
// `steps[2].answers[0].next[1]` (empty for the document itself).
type Problem struct {
	Path    string `json:"path"`
	Message string `json:"message"`
	// Line is the 1-based line in the file when known, else 0.
	Line int `json:"line,omitempty"`
}

func (p Problem) String() string {
	if p.Path == "" {
		return p.Message
	}
	return p.Path + ": " + p.Message
}

// docKey is the form of a step or answer key: the step-slug rule, so a key
// can stand in a `steps.<key>` path.
var docKey = regexp.MustCompile(`^[a-z0-9_]+$`)

// ---- export ----

// ExportWorkflowYAML writes the workflow w with its steps (each with its
// answers, in order) and links. callee maps a workflow id to its name, for the
// steps that call one; the workflow's own name is added, so a recursive call
// exports by name. groups are the workflow's step groups, in the store's order
// (created, then id). Keys come from the step names (slugs, made unique with a
// numeric suffix) and from the answer labels.
//
// A for-each's body steps (parent_step_id, IMM-3217) export nested under it
// as its `steps` (IMM-3223). Each scope lists its steps in the store's order
// (position, then id), and keys are handed out depth first in the order the
// file lists the steps, so an import, which writes the steps in that order,
// exports the same file again. What an inconsistent row holds that the API
// refuses and the import would refuse is left out (IMM-3240): a link whose ends
// are in different scopes; a group's members outside the scope of its first
// member in the file, which keep their step but lose the group; and the called
// workflow and inputs of a for-each that also has body steps, which keeps its
// body. The deep_body warning's rows (bodies nested more than maxBodyDepth
// deep) are exported as they are, and the import refuses them.
func ExportWorkflowYAML(w sqlc.Workflow, steps []stepRow, links []sqlc.WorkflowStepLink, callee map[pgtype.UUID]string, groups []sqlc.WorkflowStepGroup) ([]byte, error) {
	return exportWorkflowYAML(w, steps, links, callee, groups, nil)
}

// exportWorkflowYAML is ExportWorkflowYAML with the workflow's sections
// (IMM-3258), in step order. A section whose first step is not a top-level
// step among steps (which the routes refuse) is left out.
func exportWorkflowYAML(w sqlc.Workflow, steps []stepRow, links []sqlc.WorkflowStepLink, callee map[pgtype.UUID]string, groups []sqlc.WorkflowStepGroup, sections []sqlc.WorkflowSection) ([]byte, error) {
	names := map[pgtype.UUID]string{w.ID: w.Name}
	for id, n := range callee {
		names[id] = n
	}
	doc := WorkflowDoc{Version: WorkflowYAMLVersion, Name: w.Name, Description: w.Description}
	for _, in := range inputsOf(w.Inputs) {
		doc.Inputs = append(doc.Inputs, DocInput{Name: in.Name, Label: in.Label, Required: in.Required, Description: in.Description})
	}

	// An output whose source step or field is gone, or has changed type (the
	// missing_output_source advice), would be refused on import: leave it out.
	// A source in a called workflow's output cannot be judged here (the export
	// does not know what the callee declares), so it is kept.
	// The scopes (IMM-3223): the top level and each body, in the store's order.
	// A step whose parent is not among the steps is top level.
	have := make(map[pgtype.UUID]bool, len(steps))
	for _, s := range steps {
		have[s.ID] = true
	}
	scope := make(map[pgtype.UUID]pgtype.UUID, len(steps))
	children := map[pgtype.UUID][]int{}
	for i, s := range steps {
		var p pgtype.UUID
		if s.ParentStepID.Valid && have[s.ParentStepID] {
			p = s.ParentStepID
		}
		scope[s.ID] = p
		children[p] = append(children[p], i)
	}
	// order is the steps depth first, as the file lists them. Only the steps
	// reachable from the top level are in it, so a parent cycle (which the
	// store refuses) cannot loop.
	var order []int
	var visit func(parent pgtype.UUID)
	visit = func(parent pgtype.UUID) {
		for _, i := range children[parent] {
			order = append(order, i)
			visit(steps[i].ID)
		}
	}
	visit(pgtype.UUID{})

	// An output names a top-level step: body steps are invisible outside their
	// body (ADR 0006 section 3.4), and the import checks against the top level.
	gsteps := make([]graphStep, 0, len(steps))
	for _, i := range children[pgtype.UUID{}] {
		s := steps[i]
		gsteps = append(gsteps, graphStep{Name: s.Name, Kind: s.Kind, OutputFields: graphFields(s.Kind, outputFieldsOf(s.OutputFields))})
	}
	for _, o := range outputsOf(w.Outputs) {
		if !outputNeedsCalleeOf(gsteps, o.From) {
			if typ, list, _, problem := outputSource(gsteps, o.From); problem != "" || typ != o.Type || list != o.List {
				continue
			}
		}
		doc.Outputs = append(doc.Outputs, docOutputOf(o))
	}
	groupKeys := map[pgtype.UUID]string{}
	gused := map[string]bool{}
	for _, g := range groups {
		k := uniqueKey(stepSlugOf(g.Label), "group", maxStepName, gused)
		groupKeys[g.ID] = k
		doc.Groups = append(doc.Groups, DocGroup{Key: k, Label: g.Label, Color: g.Color})
	}

	keys := map[pgtype.UUID]string{}
	used := map[string]bool{}
	// groupScope is the scope of each group's first member in the file.
	groupScope := map[pgtype.UUID]pgtype.UUID{}
	for _, i := range order {
		keys[steps[i].ID] = uniqueKey(stepSlugOf(steps[i].Name), "step", maxStepName, used)
		if g := steps[i].GroupID; g.Valid {
			if _, seen := groupScope[g]; !seen {
				groupScope[g] = scope[steps[i].ID]
			}
		}
	}
	// out[from][answer] are the targets in link order; the Any output is the
	// invalid answer id.
	type output struct{ from, answer pgtype.UUID }
	out := map[output]*Targets{}
	for _, l := range links {
		o := output{l.FromStepID, l.AnswerID}
		to := ""
		if l.ToStepID.Valid {
			// A target that is not among the steps cannot be named, and one in
			// another scope than the from step may not be (IMM-3223): skip the
			// link.
			k, ok := keys[l.ToStepID]
			if !ok || scope[l.ToStepID] != scope[l.FromStepID] {
				continue
			}
			to = k
		}
		t := out[o]
		if t == nil {
			t = &Targets{Keys: []string{}}
			out[o] = t
		}
		if to != "" {
			t.Keys = append(t.Keys, to)
		}
	}

	var scopeSteps func(parent pgtype.UUID) []DocStep
	stepDoc := func(s stepRow) DocStep {
		d := DocStep{Key: keys[s.ID], Name: s.Name, Prompt: s.Prompt, Skill: s.SkillName, Profile: s.ProfileName}
		// Only a body step yields (IMM-3222); the CHECK keeps it off the top.
		d.Yield = s.Yield && s.ParentStepID.Valid
		if s.Kind != "" && s.Kind != kindPrompt {
			d.Kind = s.Kind
		}
		if s.GroupID.Valid && groupScope[s.GroupID] == scope[s.ID] {
			// A group that is not among the groups cannot be named: leave it out.
			d.Group = groupKeys[s.GroupID]
		}
		if s.CanvasX.Valid && s.CanvasY.Valid {
			x, y := s.CanvasX.Float64, s.CanvasY.Float64
			d.Canvas = &DocCanvas{X: &x, Y: &y}
		}
		if s.Kind == kindSubWorkflow || s.Kind == kindForEach && len(children[s.ID]) == 0 {
			d.Workflow = names[s.CallWorkflowID]
			d.Inputs = inputMapOf(s.InputMap)
			if len(d.Inputs) == 0 {
				d.Inputs = nil
			}
		}
		answerLabels := make(map[string]string, len(s.Answers))
		for _, a := range s.Answers {
			answerLabels[uuidString(a.ID)] = a.Label
		}
		d.OutputFields = docOutputFields(outputFieldsOf(s.OutputFields), answerLabels)
		if sh := showOutputsOf(s.ShowOutputs); len(sh) > 0 {
			d.Show = sh
		}
		if s.Kind == kindJoin && s.JoinRule != joinAllSucceed {
			d.JoinRule = s.JoinRule
		}
		if s.Kind == kindForEach {
			d.List = s.ListPath
			if c := int(s.Concurrency); c > 1 {
				d.Concurrency = &c
			}
		}
		akeys := map[string]bool{}
		for _, a := range s.Answers {
			d.Answers = append(d.Answers, DocAnswer{
				Key: uniqueKey(stepSlugOf(a.Label), "answer", maxStepAnswerLen, akeys), Label: a.Label, Condition: a.Condition,
				Next: out[output{s.ID, a.ID}],
			})
		}
		d.Next = out[output{s.ID, pgtype.UUID{}}]
		d.Steps = scopeSteps(s.ID)
		return d
	}
	scopeSteps = func(parent pgtype.UUID) []DocStep {
		var list []DocStep
		for _, i := range children[parent] {
			list = append(list, stepDoc(steps[i]))
		}
		return list
	}
	doc.Steps = scopeSteps(pgtype.UUID{})
	sections = append([]sqlc.WorkflowSection(nil), sections...)
	sortSections(sections, steps)
	for _, sec := range sections {
		if k, ok := keys[sec.FirstStepID]; ok && !scope[sec.FirstStepID].Valid {
			doc.Sections = append(doc.Sections, DocSection{Name: sec.Name, Color: sec.Color, From: k})
		}
	}
	return marshalDoc(doc)
}

// uniqueKey returns slug, or fallback when it is empty, cut to max characters,
// with _2, _3 added (the base cut so the whole stays within max) until it is
// not in used, and records it.
func uniqueKey(slug, fallback string, max int, used map[string]bool) string {
	if slug == "" {
		slug = fallback
	}
	if len(slug) > max {
		slug = slug[:max]
	}
	k := slug
	for i := 2; used[k]; i++ {
		suffix := "_" + strconv.Itoa(i)
		base := slug
		if len(base)+len(suffix) > max {
			base = base[:max-len(suffix)]
		}
		k = base + suffix
	}
	used[k] = true
	return k
}

// marshalDoc writes a document with two-space indentation.
func marshalDoc(doc WorkflowDoc) ([]byte, error) {
	// Leave out what a reader may omit: a prompt kind, a concurrency of 1 and
	// the default group colour.
	doc.Steps = omitDefaults(doc.Steps)
	doc.Groups = append([]DocGroup(nil), doc.Groups...)
	for i := range doc.Groups {
		if doc.Groups[i].Color == defaultGroupColor {
			doc.Groups[i].Color = ""
		}
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// omitDefaults copies steps without a prompt kind and a concurrency of 1, in
// bodies too (IMM-3223).
func omitDefaults(steps []DocStep) []DocStep {
	if steps == nil {
		return nil
	}
	steps = append([]DocStep(nil), steps...)
	for i := range steps {
		if steps[i].Kind == kindPrompt {
			steps[i].Kind = ""
		}
		if c := steps[i].Concurrency; c != nil && *c == 1 {
			steps[i].Concurrency = nil
		}
		steps[i].Steps = omitDefaults(steps[i].Steps)
	}
	return steps
}

// ---- import ----

// maxWorkflowYAMLBytes bounds a file before it is parsed.
const maxWorkflowYAMLBytes = 1 << 20

// ImportWorkflowYAML parses and validates a file. On success the problems are
// nil and the document is normalized (trimmed names, kind set, for_each
// concurrency filled in). On failure the document is nil and every problem
// found is returned, in file order where the check allows.
func ImportWorkflowYAML(data []byte) (*WorkflowDoc, []Problem) {
	if len(data) > maxWorkflowYAMLBytes {
		return nil, []Problem{{Message: "the file is larger than 1 MiB"}}
	}
	var root yaml.Node
	if err := yaml.NewDecoder(bytes.NewReader(data)).Decode(&root); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, []Problem{{Message: "the file is empty"}}
		}
		if strings.Contains(err.Error(), "alias") {
			return nil, []Problem{{Message: "the file uses too many YAML aliases or anchors (" + trimLine(err.Error()) + ")"}}
		}
		return nil, []Problem{{Message: "not valid YAML: " + trimLine(err.Error())}}
	}
	if root.Kind != yaml.DocumentNode || len(root.Content) != 1 || root.Content[0].Kind != yaml.MappingNode {
		return nil, []Problem{{Message: "the document must be a mapping with version, name and steps", Line: root.Line}}
	}
	var probs []Problem
	lines := map[int]string{}
	walkSchema(root.Content[0], reflect.TypeOf(WorkflowDoc{}), "", lines, &probs)
	if len(probs) > 0 {
		return nil, probs
	}
	var doc WorkflowDoc
	if err := root.Content[0].Decode(&doc); err != nil {
		var te *yaml.TypeError
		if errors.As(err, &te) {
			for _, m := range te.Errors {
				probs = append(probs, typeProblem(m, lines))
			}
		} else {
			probs = append(probs, Problem{Message: err.Error()})
		}
		return nil, probs
	}
	probs = validateDoc(&doc)
	if len(probs) > 0 {
		return nil, probs
	}
	return &doc, nil
}

var lineRE = regexp.MustCompile(`^line (\d+): `)

func trimLine(m string) string {
	return strings.TrimPrefix(strings.TrimPrefix(m, "yaml: "), "line ")
}

// typeProblem turns a yaml TypeError message ("line 4: cannot unmarshal ...")
// into a Problem, finding the path from the line.
func typeProblem(m string, lines map[int]string) Problem {
	p := Problem{Message: m}
	if sub := lineRE.FindStringSubmatch(m); sub != nil {
		p.Line, _ = strconv.Atoi(sub[1])
		p.Message = m[len(sub[0]):]
		p.Path = lines[p.Line]
	}
	return p
}

// walkSchema records the path of every node by line and reports each mapping
// key that the struct type t has no yaml field for. It follows pointers,
// slices and structs; a map[string]string is free-form.
func walkSchema(n *yaml.Node, t reflect.Type, path string, lines map[int]string, probs *[]Problem) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	lines[n.Line] = path
	switch {
	case t.Kind() == reflect.Struct && n.Kind == yaml.MappingNode:
		fields := map[string]reflect.Type{}
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			tag := strings.Split(f.Tag.Get("yaml"), ",")[0]
			if tag == "-" || !f.IsExported() {
				continue
			}
			if tag == "" {
				tag = strings.ToLower(f.Name)
			}
			fields[tag] = f.Type
		}
		seen := map[string]bool{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			child := k.Value
			if path != "" {
				child = path + "." + k.Value
			}
			ft, ok := fields[k.Value]
			switch {
			case !ok:
				*probs = append(*probs, Problem{Path: child, Message: "unknown field " + quote(k.Value), Line: k.Line})
			case seen[k.Value]:
				*probs = append(*probs, Problem{Path: child, Message: "field " + quote(k.Value) + " is given twice", Line: k.Line})
			case v.Kind == yaml.ScalarNode && v.Tag == "!!null" && ft == reflect.TypeOf((*Targets)(nil)):
				*probs = append(*probs, Problem{Path: child, Message: "next must be a step key or a list of step keys, not null (leave it out for no link, or write [] for End)", Line: v.Line})
			default:
				walkSchema(v, ft, child, lines, probs)
			}
			seen[k.Value] = true
		}
	case t.Kind() == reflect.Slice && n.Kind == yaml.SequenceNode && t != reflect.TypeOf(Targets{}.Keys):
		for i, c := range n.Content {
			walkSchema(c, t.Elem(), fmt.Sprintf("%s[%d]", path, i), lines, probs)
		}
	}
}

// problems collects the checks of one document.
type problems struct{ list []Problem }

func (p *problems) add(path, msg string) { p.list = append(p.list, Problem{Path: path, Message: msg}) }

// addErr records the message of a clean* function's error.
func (p *problems) addErr(path string, err error) { p.add(path, err.Error()) }

func validateDoc(d *WorkflowDoc) []Problem {
	var p problems
	switch {
	case d.Version == 0:
		p.add("version", "version is required (the only version is 1)")
	case d.Version != WorkflowYAMLVersion:
		p.add("version", fmt.Sprintf("version %d is not supported (the only version is 1)", d.Version))
	}
	if name, err := cleanWorkflowName(d.Name); err != nil {
		p.addErr("name", err)
	} else {
		d.Name = name
	}
	if desc, err := cleanWorkflowDescription(d.Description); err != nil {
		p.addErr("description", err)
	} else {
		d.Description = desc
	}
	validateDocInputs(d, &p)
	groups := validateDocGroups(d, &p)

	// Keys and names are unique across the file, bodies included (IMM-3223):
	// a step's name is unique in its workflow whatever its scope.
	sc := &docScopes{keys: map[string]docPlace{}, names: map[string]string{}, groups: map[string]docPlace{}}
	sc.index(d.Steps, "steps", "", 0, &p)
	sc.check(d.Steps, "steps", "", 0, groups, &p)
	checkDocVariables(d, &p)
	validateDocSections(d, &p)
	// The outputs are checked against the steps, so after them. A source in a
	// called workflow waits for the importer (callees nil).
	checkDocOutputs(d, nil, &p)
	return p.list
}

// docPlace is where a key is in a file: its path and its scope, the key of
// the for-each whose body holds it ("" for the top level).
type docPlace struct{ path, scope string }

// docScopes holds a file's keys across its scopes (IMM-3223).
type docScopes struct {
	// keys and names (lower case) are every step's, by key and name.
	keys  map[string]docPlace
	names map[string]string
	// groups is the first member seen of each group, for the scope rule.
	groups map[string]docPlace
}

// index records the keys and names of list, the steps of one scope at path,
// and of the bodies under it, refusing a key or name used twice and a body
// nested deeper than maxBodyDepth. depth is the list's: 0 for the top level.
func (sc *docScopes) index(list []DocStep, path, scope string, depth int, p *problems) {
	for i := range list {
		s, at := &list[i], fmt.Sprintf("%s[%d]", path, i)
		switch {
		case s.Key == "":
			p.add(at+".key", "key is required")
		case len(s.Key) > maxStepName || !docKey.MatchString(s.Key):
			p.add(at+".key", "key must be lowercase letters, digits and underscores, at most 100 characters")
		default:
			if prev, dup := sc.keys[s.Key]; dup {
				p.add(at+".key", fmt.Sprintf("key %s is also the key of %s", quote(s.Key), prev.path))
			}
			sc.keys[s.Key] = docPlace{at, scope}
		}
		if name, err := cleanStepName(s.Name); err == nil {
			if prev, dup := sc.names[strings.ToLower(name)]; dup {
				p.add(at+".name", fmt.Sprintf("name %s is also the name of %s (names are compared ignoring case)", quote(name), prev))
			}
			sc.names[strings.ToLower(name)] = at
		}
		if len(s.Steps) == 0 {
			continue
		}
		if depth+1 > maxBodyDepth {
			p.add(at+".steps", fmt.Sprintf("bodies nest at most %d deep", maxBodyDepth))
			continue
		}
		sc.index(s.Steps, at+".steps", s.Key, depth+1, p)
	}
}

// elsewhere is the path of the step with key k when the file has one, for
// a `next` that names a step of another scope.
func (sc *docScopes) elsewhere(k string) (string, bool) {
	at, ok := sc.keys[k]
	return at.path, ok
}

// check validates each step of list (a scope at path) and the bodies under it
// that are not too deep (depth as index's): the step's own fields, its links within the scope, its
// group's scope, and the body rules of ADR 0006 section 3.1.
func (sc *docScopes) check(list []DocStep, path, scope string, depth int, groups map[string]int, p *problems) {
	keys := map[string]int{}
	for i, s := range list {
		if s.Key != "" {
			keys[s.Key] = i
		}
	}
	for i := range list {
		s, at := &list[i], fmt.Sprintf("%s[%d]", path, i)
		validateDocStep(s, at, keys, groups, sc.elsewhere, p)
		if g := s.Group; g != "" {
			if _, ok := groups[g]; ok {
				if first, seen := sc.groups[g]; !seen {
					sc.groups[g] = docPlace{at, scope}
				} else if first.scope != scope {
					p.add(at+".group", "group "+quote(g)+" also holds "+first.path+", which is in another scope: a group's members share one scope")
				}
			}
		}
		if s.Yield && scope == "" {
			p.add(at+".yield", "only a step inside a for-each body can yield")
		}
		if len(s.Steps) == 0 {
			continue
		}
		switch {
		case s.Kind != kindForEach:
			p.add(at+".steps", "only a for_each step has a body (steps)")
			continue
		case s.Workflow != "" || len(s.Inputs) > 0:
			p.add(at+".steps", "a for_each has either workflow and inputs (it calls a workflow per item) or steps (a body), not both")
		}
		if depth+1 <= maxBodyDepth {
			sc.check(s.Steps, at+".steps", s.Key, depth+1, groups, p)
		}
	}
}

// validateDocInputs checks the declared inputs with cleanWorkflowInputs, one
// at a time so a problem has its own path.
func validateDocInputs(d *WorkflowDoc, p *problems) {
	if len(d.Inputs) > maxWorkflowInputs {
		p.add("inputs", fmt.Sprintf("a workflow takes at most %d inputs", maxWorkflowInputs))
	}
	seen := map[string]int{}
	for i, in := range d.Inputs {
		at := fmt.Sprintf("inputs[%d]", i)
		clean, err := cleanWorkflowInputs([]WorkflowDeclaredInputIn{{Name: in.Name, Label: in.Label, Required: in.Required, Description: in.Description}})
		if err != nil {
			msg := strings.TrimPrefix(err.Error(), "inputs[0]: ")
			field := ""
			for _, f := range []string{"name", "label", "description"} {
				if strings.HasPrefix(msg, f+" ") {
					field = "." + f
				}
			}
			p.add(at+field, msg)
			continue
		}
		if j, dup := seen[in.Name]; dup {
			p.add(at+".name", fmt.Sprintf("name %s is also the name of inputs[%d]", quote(in.Name), j))
		}
		seen[in.Name] = i
		d.Inputs[i] = DocInput{Name: clean[0].Name, Label: clean[0].Label, Required: clean[0].Required, Description: clean[0].Description}
	}
}

// kindFieldPaths maps what checkKindFields says a kind lacks to its YAML field.
var kindFieldPaths = []struct{ what, field string }{
	{"has no prompt", "prompt"}, {"has no skill", "skill"}, {"has no profile", "profile"},
	{"has no called workflow", "workflow"}, {"has no input_map", "inputs"},
	{"has no output_fields", "output_fields"}, {"has no show_outputs", "show"}, {"has no list_path", "list"}, {"has no concurrency", "concurrency"}, {"has no join_rule", "join_rule"}, {"has no answers", "answers"},
}

// validateDocStep checks one step; keys are those of its own scope, and
// elsewhere finds a key of another scope (IMM-3223).
func validateDocStep(s *DocStep, at string, keys, groups map[string]int, elsewhere func(string) (string, bool), p *problems) {
	kind := s.Kind
	if kind == "" {
		kind = kindPrompt
	}
	if !stepKinds[kind] {
		p.add(at+".kind", "kind must be prompt, join, sub_workflow, for_each or approval (or absent for prompt)")
		kind = kindPrompt
	}
	s.Kind = kind
	if name, err := cleanStepName(s.Name); err != nil {
		p.addErr(at+".name", err)
	} else {
		s.Name = name
	}
	if v, err := cleanStepPrompt(s.Prompt); err != nil {
		p.addErr(at+".prompt", err)
	} else {
		s.Prompt = v
	}
	if v, err := cleanStepSkill(s.Skill); err != nil {
		p.addErr(at+".skill", err)
	} else {
		s.Skill = v
	}
	if v, err := cleanStepProfile(s.Profile); err != nil {
		p.addErr(at+".profile", err)
	} else {
		s.Profile = v
	}
	if g := s.Group; g != "" {
		if _, ok := groups[g]; !ok {
			p.add(at+".group", "group names "+quote(g)+", which is not the key of a group")
		}
	}
	if c := s.Canvas; c != nil {
		for _, f := range []struct {
			name string
			v    *float64
		}{{"x", c.X}, {"y", c.Y}} {
			switch {
			case f.v == nil:
				p.add(at+".canvas."+f.name, f.name+" is required in a canvas")
			case math.IsNaN(*f.v) || math.Abs(*f.v) > maxCanvas:
				p.add(at+".canvas."+f.name, fmt.Sprintf("%s must be between -%d and %d", f.name, maxCanvas, maxCanvas))
			}
		}
	}

	// The called workflow is a name here; whether it exists is the importer's.
	kf := stepKindFields{}
	if w := strings.TrimSpace(s.Workflow); w != "" {
		// Set even when the name is bad, so the kind check does not say it again.
		kf.CallWorkflow = pgtype.UUID{Valid: true}
		if name, err := cleanWorkflowName(w); err != nil {
			p.addErr(at+".workflow", err)
		} else {
			s.Workflow = name
		}
	}
	if len(s.Inputs) > 0 {
		if m, err := cleanInputMap(s.Inputs); err != nil {
			p.addErr(at+".inputs", err)
		} else {
			s.Inputs, kf.InputMap = m, m
		}
	}
	if l, err := cleanListPath(s.List); err != nil {
		p.addErr(at+".list", err)
	} else {
		s.List, kf.ListPath = l, l
	}
	if c := s.Concurrency; c != nil {
		if *c < 1 || *c > maxConcurrency {
			p.add(at+".concurrency", fmt.Sprintf("concurrency must be 1 to %d", maxConcurrency))
		} else {
			kf.Concurrency = *c
		}
	}
	if r, err := cleanJoinRule(strings.TrimSpace(s.JoinRule)); err != nil {
		p.addErr(at+".join_rule", err)
	} else {
		// all_succeed is the default, so it is left out like a concurrency of 1.
		if r == joinAllSucceed {
			r = ""
		}
		s.JoinRule, kf.JoinRule = r, r
	}
	if len(s.Show) > 0 {
		if sh, err := cleanShowOutputs(s.Show); err != nil {
			p.addErr(at+".show", err)
		} else {
			s.Show, kf.ShowOutputs = sh, sh
		}
	}
	if err := checkMessage(kind, s.Prompt); err != nil {
		p.addErr(at+".prompt", err)
	}
	if len(s.OutputFields) > 0 {
		if of, err := cleanOutputFields(outputFieldsOfDoc(s.OutputFields)); err != nil {
			p.addErr(at+".output_fields", err)
			kf.OutputFields = outputFieldsOfDoc(s.OutputFields)
		} else {
			// cleanOutputFields keeps the order, so each field's answer label
			// carries over by index (IMM-3195).
			cleaned := docOutputFields(of, nil)
			for j := range cleaned {
				cleaned[j].Answer = strings.TrimSpace(s.OutputFields[j].Answer)
			}
			s.OutputFields, kf.OutputFields = cleaned, of
		}
		checkDocFieldAnswers(s, kind, at, p)
	}
	if err := checkKindFields(kind, s.Prompt, s.Skill, s.Profile, runtime.Resources{}, kf, len(s.Answers)); err != nil {
		msg, path := err.Error(), at
		for _, f := range kindFieldPaths {
			if strings.Contains(msg, f.what) {
				path = at + "." + f.field
			}
		}
		p.add(path, msg)
	}
	if kind == kindForEach && s.Concurrency == nil {
		one := 1
		s.Concurrency = &one
	}

	answerKeys, labels := map[string]int{}, map[string]int{}
	if len(s.Answers) > maxStepAnswers {
		p.add(at+".answers", fmt.Sprintf("a step may declare at most %d answers", maxStepAnswers))
	}
	for j := range s.Answers {
		a, aat := &s.Answers[j], fmt.Sprintf("%s.answers[%d]", at, j)
		switch {
		case a.Key == "":
			p.add(aat+".key", "key is required")
		case len(a.Key) > maxStepAnswerLen || !docKey.MatchString(a.Key):
			p.add(aat+".key", "key must be lowercase letters, digits and underscores, at most 50 characters")
		default:
			if k, dup := answerKeys[a.Key]; dup {
				p.add(aat+".key", fmt.Sprintf("key %s is also the key of answers[%d]", quote(a.Key), k))
			}
			answerKeys[a.Key] = j
		}
		clean, err := cleanStepAnswers([]AnswerInput{{Label: a.Label, Condition: sentCondition(a.Condition)}}, false)
		if err != nil {
			field := ".label"
			if strings.Contains(err.Error(), "condition") {
				field = ".condition"
			}
			p.addErr(aat+field, err)
		} else {
			a.Label, a.Condition = clean[0].Label, *clean[0].Condition
			if k, dup := labels[strings.ToLower(a.Label)]; dup {
				p.add(aat+".label", fmt.Sprintf("label %s is also the label of answers[%d] (labels are compared ignoring case)", quote(a.Label), k))
			}
			labels[strings.ToLower(a.Label)] = j
		}
		checkTargets(a.Next, aat+".next", keys, elsewhere, p)
	}
	checkTargets(s.Next, at+".next", keys, elsewhere, p)
}

// checkDocFieldAnswers checks the answer each output field names, by label
// (IMM-3195): one of the step's own answers, compared ignoring case as labels
// are, and written back as the answer spells it. Only a prompt step's fields
// may belong to an answer.
func checkDocFieldAnswers(s *DocStep, kind, at string, p *problems) {
	for j := range s.OutputFields {
		f := &s.OutputFields[j]
		want := strings.TrimSpace(f.Answer)
		if want == "" {
			f.Answer = ""
			continue
		}
		fat := fmt.Sprintf("%s.output_fields[%d].answer", at, j)
		if kind != kindPrompt {
			p.add(fat, "only a prompt step's output fields may belong to an answer")
			continue
		}
		found := false
		for _, a := range s.Answers {
			if strings.EqualFold(strings.TrimSpace(a.Label), want) {
				f.Answer, found = strings.TrimSpace(a.Label), true
				break
			}
		}
		if !found {
			p.add(fat, "answer "+quote(want)+" is not one of this step's answers")
		}
	}
}

// answerFieldIDs sets each field's AnswerID from the answer label the file
// gives it, ids holding the step's new answer ids by label in lower case
// (IMM-3195). The file was checked, so every label is found.
func answerFieldIDs(fields []OutputField, doc []DocOutputField, ids map[string]string) []OutputField {
	for j := range fields {
		if j < len(doc) && doc[j].Answer != "" {
			fields[j].AnswerID = ids[strings.ToLower(doc[j].Answer)]
		}
	}
	return fields
}

// sentCondition is a condition as cleanStepAnswers takes it: always sent.
func sentCondition(c string) OmittableNullable[string] {
	return OmittableNullable[string]{Sent: true, Value: c}
}

// checkTargets checks one output's link: every key names a step of the
// scope (keys), none twice, at most maxLinksPerOutput. elsewhere finds a key
// of another scope, which a link may not cross to (IMM-3223).
func checkTargets(t *Targets, at string, keys map[string]int, elsewhere func(string) (string, bool), p *problems) {
	if t == nil {
		return
	}
	if len(t.Keys) > maxLinksPerOutput {
		p.add(at, fmt.Sprintf("an output holds at most %d links", maxLinksPerOutput))
	}
	seen := map[string]bool{}
	for k, key := range t.Keys {
		kat := at
		if len(t.Keys) != 1 {
			kat = fmt.Sprintf("%s[%d]", at, k)
		}
		other, inOther := elsewhere(key)
		switch {
		case !hasKey(keys, key) && inOther:
			p.add(kat, "next names "+quote(key)+", which is "+other+" in another scope: next names steps of the same list only")
		case !hasKey(keys, key):
			p.add(kat, "next names "+quote(key)+", which is not the key of a step")
		case seen[key]:
			p.add(kat, "the output already links to "+quote(key))
		}
		seen[key] = true
	}
}

func hasKey(keys map[string]int, k string) bool { _, ok := keys[k]; return ok }

// validateDocGroups checks the groups with the routes' own functions (a label
// and a colour from the same lists, at most maxWorkflowGroups), and returns
// the keys by position. A group with no colour is gray.
func validateDocGroups(d *WorkflowDoc, p *problems) map[string]int {
	if len(d.Groups) > maxWorkflowGroups {
		p.add("groups", fmt.Sprintf("a workflow may have at most %d groups", maxWorkflowGroups))
	}
	keys := map[string]int{}
	for i := range d.Groups {
		g, at := &d.Groups[i], fmt.Sprintf("groups[%d]", i)
		switch {
		case g.Key == "":
			p.add(at+".key", "key is required")
		case len(g.Key) > maxStepName || !docKey.MatchString(g.Key):
			p.add(at+".key", "key must be lowercase letters, digits and underscores, at most 100 characters")
		default:
			if j, dup := keys[g.Key]; dup {
				p.add(at+".key", fmt.Sprintf("key %s is also the key of groups[%d]", quote(g.Key), j))
			}
			keys[g.Key] = i
		}
		if label, err := cleanGroupLabel(g.Label); err != nil {
			p.addErr(at+".label", err)
		} else {
			g.Label = label
		}
		if g.Color == "" {
			g.Color = defaultGroupColor
		}
		if color, err := cleanGroupColor(g.Color); err != nil {
			p.addErr(at+".color", err)
		} else {
			g.Color = color
		}
	}
	return keys
}

// validateDocSections checks the sections (IMM-3258) with the PATCH's own
// functions: at most maxWorkflowSections, a name and a colour from the
// palette, and a from that is the key of a top-level step, a different one
// for each section.
func validateDocSections(d *WorkflowDoc, p *problems) {
	if len(d.Sections) > maxWorkflowSections {
		p.add("sections", fmt.Sprintf("a workflow may have at most %d sections", maxWorkflowSections))
	}
	top := map[string]bool{}
	for _, s := range d.Steps {
		top[s.Key] = true
	}
	inBody := map[string]bool{}
	var body func(list []DocStep)
	body = func(list []DocStep) {
		for _, s := range list {
			inBody[s.Key] = true
			body(s.Steps)
		}
	}
	for _, s := range d.Steps {
		body(s.Steps)
	}
	from := map[string]int{}
	for i := range d.Sections {
		sec, at := &d.Sections[i], fmt.Sprintf("sections[%d]", i)
		if name, err := cleanSectionName(sec.Name); err != nil {
			p.addErr(at+".name", err)
		} else {
			sec.Name = name
		}
		if _, err := cleanSectionColor(sec.Color); err != nil {
			p.addErr(at+".color", err)
		}
		switch {
		case sec.From == "":
			p.add(at+".from", "from is required: the key of the top-level step the section starts at")
		case inBody[sec.From] && !top[sec.From]:
			p.add(at+".from", "from names "+quote(sec.From)+", a step inside a for-each's body; a section must start at a top-level step")
		case !top[sec.From]:
			p.add(at+".from", "from names "+quote(sec.From)+", which is not the key of a step")
		default:
			if j, dup := from[sec.From]; dup {
				p.add(at+".from", fmt.Sprintf("sections[%d] also starts at %s; each section starts at a different step", j, quote(sec.From)))
			}
			from[sec.From] = i
		}
	}
}

// docGraphSteps is the graph's view of the document's steps, for the outputs'
// source check: what graphOf makes of stored rows. callees maps a lowercase
// workflow name to what that workflow declares.
func docGraphSteps(d *WorkflowDoc, callees map[string][]WorkflowDeclaredOutput) []graphStep {
	steps := make([]graphStep, 0, len(d.Steps))
	for _, s := range d.Steps {
		kind := s.Kind
		if kind == "" {
			kind = kindPrompt
		}
		gs := graphStep{ID: s.Key, Name: s.Name, Kind: kind, OutputFields: graphFields(kind, outputFieldsOfDoc(s.OutputFields))}
		if s.Workflow != "" {
			gs.CallWorkflow = s.Workflow
			if outs, ok := callees[strings.ToLower(s.Workflow)]; ok {
				gs.Callee = &graphCallee{Name: s.Workflow, Outputs: outs}
			}
		}
		steps = append(steps, gs)
	}
	return steps
}

// checkDocOutputs checks the declared outputs the way PATCH .../workflows/{id}
// does (cleanWorkflowOutputs: the count, a name of an input's form and unique,
// a label, a description, a source that exists, the type when given), one at a
// time so a problem has its own path. callees are the workflows the steps may
// call, by lowercase name, and what each declares; nil means they are not known
// yet, and an output taken from a called workflow's output is then left for the
// importer. A workflow's own name is a self-call: its outputs that do not
// depend on a self-call are what a self-call offers. It returns the cleaned
// outputs (nil when a problem was found) and writes them back into the
// document.
func checkDocOutputs(d *WorkflowDoc, callees map[string][]WorkflowDeclaredOutput, p *problems) []WorkflowDeclaredOutput {
	if len(d.Outputs) == 0 {
		return nil
	}
	own := strings.ToLower(d.Name)
	// run checks every output with self as what a self-call offers.
	run := func(self []WorkflowDeclaredOutput, p *problems) []*WorkflowDeclaredOutput {
		known := map[string][]WorkflowDeclaredOutput{}
		for k, v := range callees {
			known[k] = v
		}
		if callees != nil {
			known[own] = self
		}
		steps := docGraphSteps(d, known)
		out := make([]*WorkflowDeclaredOutput, len(d.Outputs))
		seen := map[string]int{}
		if len(d.Outputs) > maxWorkflowOutputs {
			p.add("outputs", fmt.Sprintf("a workflow declares at most %d outputs", maxWorkflowOutputs))
		}
		for i, o := range d.Outputs {
			at := fmt.Sprintf("outputs[%d]", i)
			if o.Name != "" {
				if j, dup := seen[o.Name]; dup {
					p.add(at+".name", fmt.Sprintf("name %s is also the name of outputs[%d]", quote(o.Name), j))
					continue
				}
				seen[o.Name] = i
			}
			if outputNeedsCallee(steps, o.From) {
				// Its source is in a called workflow that is not known (yet).
				continue
			}
			sub := make([]OutputSubField, 0, len(o.Fields))
			for _, f := range o.Fields {
				st, sl := legacyType(f.Type, f.List)
				sub = append(sub, OutputSubField{Name: f.Name, Label: f.Label, Type: st, List: sl, Description: f.Description})
			}
			in := WorkflowDeclaredOutputIn{Name: o.Name, Label: o.Label, Description: o.Description, From: o.From, Type: o.Type}
			if o.List {
				yes := true
				in.List = &yes
			}
			clean, err := cleanWorkflowOutputs([]WorkflowDeclaredOutputIn{in}, steps)
			if err != nil {
				msg := strings.TrimPrefix(err.Error(), "outputs[0]: ")
				field := ".from"
				for _, f := range []string{"name", "label", "description"} {
					if strings.HasPrefix(msg, f+" ") {
						field = "." + f
					}
				}
				switch {
				case strings.HasPrefix(msg, "type mismatch"):
					field = ".type"
				case strings.HasPrefix(msg, "must not contain"):
					field = ""
				}
				p.add(at+field, msg)
				continue
			}
			c := clean[0]
			if len(o.Fields) > 0 && !reflect.DeepEqual(sub, append([]OutputSubField(nil), c.Fields...)) {
				p.add(at+".fields", "fields do not match the fields of "+quote(o.From)+": leave them out and they are taken from it")
				continue
			}
			out[i] = &c
		}
		return out
	}
	var self []WorkflowDeclaredOutput
	if callees != nil {
		// Fixpoint: the outputs a self-call offers only grow from pass to pass, so it stops.
		for i := 0; i <= maxWorkflowOutputs; i++ {
			var scratch problems
			var next []WorkflowDeclaredOutput
			for _, o := range run(self, &scratch) {
				if o != nil {
					next = append(next, *o)
				}
			}
			if len(next) == len(self) {
				break
			}
			self = next
		}
	}
	got := run(self, p)
	cleaned := make([]WorkflowDeclaredOutput, 0, len(got))
	for i, o := range got {
		if o == nil {
			continue
		}
		cleaned = append(cleaned, *o)
		d.Outputs[i] = docOutputOf(*o)
	}
	if len(cleaned) != len(d.Outputs) {
		return nil
	}
	if len(outputsJSON(cleaned)) > maxWorkflowOutputsJSON {
		p.add("outputs", "the outputs are too large: shorten the labels and descriptions or declare fewer")
		return nil
	}
	return cleaned
}

// outputNeedsCallee is true when an output's source is a field of a called
// workflow that the steps do not (yet) know: a sub-workflow step that names a
// workflow and has no callee.
func outputNeedsCallee(steps []graphStep, from string) bool {
	ref, err := parseListPath(from)
	if err != nil || ref.Kind != refStep {
		return false
	}
	for _, s := range steps {
		if stepSlugOf(s.Name) == ref.Name && s.Kind == kindSubWorkflow && s.CallWorkflow != "" && s.Callee == nil {
			return true
		}
	}
	return false
}

func docOutputOf(o WorkflowDeclaredOutput) DocOutput {
	d := DocOutput{Name: o.Name, Label: o.Label, Description: o.Description, From: o.From, Type: o.Type, List: o.List}
	for _, f := range o.Fields {
		d.Fields = append(d.Fields, DocOutputSub{Name: f.Name, Label: f.Label, Type: f.Type, List: f.List, Description: f.Description})
	}
	return d
}

// outputNeedsCalleeOf is true when an output's source is a field of a
// sub-workflow step, which only the callee's declared outputs can judge.
func outputNeedsCalleeOf(steps []graphStep, from string) bool {
	ref, err := parseListPath(from)
	if err != nil || ref.Kind != refStep {
		return false
	}
	for _, s := range steps {
		if stepSlugOf(s.Name) == ref.Name && s.Kind == kindSubWorkflow {
			return true
		}
	}
	return false
}
