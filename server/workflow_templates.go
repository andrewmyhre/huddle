package server

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Templates and paths of workflow composition (IMM-3164, ADR 0005 section 6.1).
// A sub-workflow or for-each step maps each input of the workflow it calls to a
// template: text with {{ ... }} expressions. A for-each also names its list by a
// bare path. This file is the pure part: it parses a template, lists what it
// refers to, and resolves a path into a value. The engine issues
// (IMM-3166, IMM-3167) call the same functions, so validation and execution
// cannot disagree about what a template means.
//
// The expressions:
//
//	{{name}}                       the calling run's input name, else the
//	                               workflow variable name (IMM-3233)
//	{{steps.<step>.<path>}}        a path into the latest finished execution of
//	                               the step (named by its slug) stored output,
//	                               which is {answer, output}
//	{{item}}, {{item.<path>}}      in a for-each: the current item, a path into it
//	{{item_index}}                 in a for-each: the item's index from 0
//
// Typed validation (is the field declared, is it a list) is IMM-3176's. Here a
// template is only checked to be well formed.
//
// A variable (IMM-3233, workflow_variables.go) is a declared output field
// promoted on its step; {{name}} reads it as {{steps.<step>.output.<name>}}
// would. A name is never both an input and a variable (the routes refuse the
// clash), but where a snapshot holds both the declared input wins, so a
// template that read an input keeps its meaning. A for-each's list path and a
// gate's shown output may also be a variable's bare name.

const (
	maxInputMapEntries = 20
	maxInputMapValue   = 2000
	maxListPath        = 500
)

var (
	// pathKey is one key of a path; pathIndex one array index.
	pathKey   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)
	pathIndex = regexp.MustCompile(`^[0-9]+$`)
	// stepSlug is the form of a step's name in a path.
	stepSlug = regexp.MustCompile(`^[a-z0-9_]+$`)
	nonSlug  = regexp.MustCompile(`[^a-z0-9]+`)
)

// stepSlugOf is a step's name as a path segment: lowercase, every run of
// characters other than a-z and 0-9 becomes "_", trimmed of "_". "Assess size"
// is "assess_size". Two names may share a slug; the graph check warns.
func stepSlugOf(name string) string {
	return strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(name), "_"), "_")
}

// Kinds of reference a template makes.
const (
	refInput     = "input"
	refStep      = "step"
	refItem      = "item"
	refItemIndex = "item_index"
)

// templateRef is one {{ ... }} expression.
type templateRef struct {
	Kind string
	// Name is the input or variable name (refInput) or the step slug (refStep).
	Name string
	// Path is what follows: after the slug (refStep) or after item (refItem).
	Path []string
}

// templatePart is literal text, or a reference when Ref is not nil.
type templatePart struct {
	Text string
	Ref  *templateRef
}

// parsePath splits a dotted path and checks every segment.
func parsePath(raw string) ([]string, error) {
	segs := strings.Split(raw, ".")
	for _, s := range segs {
		if !pathKey.MatchString(s) && !pathIndex.MatchString(s) {
			return nil, fmt.Errorf("%q is not a valid path segment (a key of letters, digits, _ and -, or an array index)", s)
		}
	}
	return segs, nil
}

// parseExpression reads what is between the braces of one expression.
func parseExpression(expr string) (*templateRef, error) {
	expr = strings.TrimSpace(expr)
	switch {
	case expr == "":
		return nil, fmt.Errorf("an empty {{ }}")
	case expr == "item_index":
		return &templateRef{Kind: refItemIndex}, nil
	case expr == "item":
		return &templateRef{Kind: refItem}, nil
	case strings.HasPrefix(expr, "item."):
		path, err := parsePath(expr[len("item."):])
		if err != nil {
			return nil, fmt.Errorf("{{%s}}: %w", expr, err)
		}
		return &templateRef{Kind: refItem, Path: path}, nil
	case strings.HasPrefix(expr, "steps."):
		// The slug segment follows the stepSlug rule, which allows a leading
		// digit ("2. Review" is 2_review); only what follows it is a path.
		slug, rest, _ := strings.Cut(expr[len("steps."):], ".")
		if !stepSlug.MatchString(slug) {
			return nil, fmt.Errorf("{{%s}}: %q is not a step name as a path (lowercase letters, digits and _)", expr, slug)
		}
		if rest == "" {
			return nil, fmt.Errorf("{{%s}}: name what to read of the step, for example steps.%s.answer", expr, slug)
		}
		path, err := parsePath(rest)
		if err != nil {
			return nil, fmt.Errorf("{{%s}}: %w", expr, err)
		}
		return &templateRef{Kind: refStep, Name: slug, Path: path}, nil
	case workflowInputName.MatchString(expr) && len(expr) <= maxWorkflowInputName:
		return &templateRef{Kind: refInput, Name: expr}, nil
	}
	return nil, fmt.Errorf("{{%s}} is not an input name, steps.<step>.<path>, item, item.<path> or item_index", expr)
}

// parseTemplate splits a template into literal text and references. An
// unterminated {{ or an expression that is none of the forms above is an error.
func parseTemplate(s string) ([]templatePart, error) {
	var parts []templatePart
	for len(s) > 0 {
		open := strings.Index(s, "{{")
		if open < 0 {
			parts = append(parts, templatePart{Text: s})
			break
		}
		if open > 0 {
			parts = append(parts, templatePart{Text: s[:open]})
		}
		rest := s[open+2:]
		end := strings.Index(rest, "}}")
		if end < 0 {
			return nil, fmt.Errorf("a {{ is never closed")
		}
		ref, err := parseExpression(rest[:end])
		if err != nil {
			return nil, err
		}
		parts = append(parts, templatePart{Ref: ref})
		s = rest[end+2:]
	}
	return parts, nil
}

// templateRefs lists the references of a template, in order.
func templateRefs(s string) ([]templateRef, error) {
	parts, err := parseTemplate(s)
	if err != nil {
		return nil, err
	}
	var out []templateRef
	for _, p := range parts {
		if p.Ref != nil {
			out = append(out, *p.Ref)
		}
	}
	return out, nil
}

// parseListPath reads a for-each's list path: a bare path with no braces,
// steps.<step>.<path>, naming at least one thing to read of the step.
func parseListPath(s string) (templateRef, error) {
	if !strings.HasPrefix(s, "steps.") {
		return templateRef{}, fmt.Errorf("the list path must look like steps.<step>.output.<field>, without braces")
	}
	ref, err := parseExpression(s)
	if err != nil {
		return templateRef{}, err
	}
	return *ref, nil
}

// parseForEachListPath reads a for-each's list path as parseListPath does, and
// also item.<path>: in a body, a nested for-each may run over a field of the
// item (IMM-3218, ADR 0006 section 3.4). At the top level the graph check warns
// item_outside_body. A bare name is a variable (IMM-3233), read as a template's
// {{name}} is.
func parseForEachListPath(s string) (templateRef, error) {
	if ref, ok := variableNameRef(s); ok {
		return ref, nil
	}
	if !strings.HasPrefix(s, "item.") {
		if !strings.HasPrefix(s, "steps.") {
			return templateRef{}, fmt.Errorf("the list path must look like steps.<step>.output.<field>, a variable's name, or item.<path> in a for-each body, without braces")
		}
		return parseListPath(s)
	}
	ref, err := parseExpression(s)
	if err != nil {
		return templateRef{}, err
	}
	return *ref, nil
}

// pathValue follows path into a decoded JSON value: a key into an object, an
// index into an array. The second result is false when the path leads nowhere.
func pathValue(v any, path []string) (any, bool) {
	for _, seg := range path {
		switch x := v.(type) {
		case map[string]any:
			next, ok := x[seg]
			if !ok {
				return nil, false
			}
			v = next
		case []any:
			i, err := strconv.Atoi(seg)
			if err != nil || i < 0 || i >= len(x) {
				return nil, false
			}
			v = x[i]
		default:
			return nil, false
		}
	}
	return v, true
}

// templateScope is what a template is resolved against.
type templateScope struct {
	// Inputs are the calling run's inputs.
	Inputs map[string]string
	// Steps returns the stored output ({answer, output}) of the latest visible
	// finished execution of the step with that slug.
	Steps func(slug string) (json.RawMessage, bool)
	// Vars resolves a workflow variable by name (IMM-3233): its value, whether
	// it has one, and whether the name is a variable in scope at all. A name
	// that is a declared input is never a variable here (the input wins). nil
	// is no variables, as in a run stored before them.
	Vars varLookup
	// Item and ItemIndex are set inside a for-each.
	HasItem   bool
	Item      any
	ItemIndex int
}

// renderValue is how a resolved value is written into text: a string as it is,
// a number, boolean, object or array as compact JSON, nothing (missing or null)
// as the empty string.
func renderValue(v any, ok bool) string {
	if !ok || v == nil {
		return ""
	}
	if s, isString := v.(string); isString {
		return s
	}
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

// resolveRef is the value of one reference.
func (sc templateScope) resolveRef(r templateRef) (any, bool) {
	switch r.Kind {
	case refInput:
		if v, ok := sc.Inputs[r.Name]; ok || sc.Vars == nil {
			return v, ok
		}
		v, ok, _ := sc.Vars(r.Name)
		return v, ok
	case refItemIndex:
		return sc.ItemIndex, sc.HasItem
	case refItem:
		if !sc.HasItem {
			return nil, false
		}
		return pathValue(sc.Item, r.Path)
	case refStep:
		if sc.Steps == nil {
			return nil, false
		}
		raw, ok := sc.Steps(r.Name)
		if !ok {
			return nil, false
		}
		var stored any
		if json.Unmarshal(raw, &stored) != nil {
			return nil, false
		}
		return pathValue(stored, r.Path)
	}
	return nil, false
}

// renderTemplate resolves a template in one pass: a value is not expanded
// again, and a missing path is the empty string. An item reference outside a
// for-each is an input named item (item shadows an input only inside a
// for-each).
func renderTemplate(s string, sc templateScope) (string, error) {
	parts, err := parseTemplate(s)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, p := range parts {
		if p.Ref == nil {
			b.WriteString(p.Text)
			continue
		}
		r := *p.Ref
		if !sc.HasItem && r.Kind == refItem && len(r.Path) == 0 {
			r = templateRef{Kind: refInput, Name: "item"}
		}
		b.WriteString(renderValue(sc.resolveRef(r)))
	}
	return b.String(), nil
}

// resolveListPath reads a for-each's list: the path must lead to a JSON array.
// In a body it may be item.<path> (IMM-3221); with no item in scope that path
// leads nowhere, so it is not a list.
func resolveListPath(path string, sc templateScope) ([]any, error) {
	ref, err := parseForEachListPath(path)
	if err != nil {
		return nil, err
	}
	v, ok := sc.resolveRef(ref)
	list, isList := v.([]any)
	if !ok || !isList {
		return nil, fmt.Errorf("%s is not a list", path)
	}
	return list, nil
}
