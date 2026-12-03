package server

// Structured output (IMM-2191). A message may carry an output_schema, a JSON
// Schema its turn's reply must match. The API checks the schema here before
// accepting the message, the runner sends it to the harness on the Prompt,
// and when the turn completes settleStructuredTurn decides what the turn
// produced: the structured value, or a failed turn saying why there is none.
//
// The harness's SDK holds the reply to the schema (it retries, and gives up
// with TURN_FAILURE_STRUCTURED_OUTPUT_RETRIES). Huddle does not run the
// schema against the reply: a caller-supplied schema can make validation
// cost hundreds of megabytes on the API process, which is the wrong place
// to pay it. Huddle compiles the schema once, to refuse one that is
// malformed, refers outside itself or is too heavy for the harness to
// compile, and then bounds and carries the value. A Go caller's own type
// check is client.DecodeStructured.
//
// The schema is caller-supplied JSON and the structured value is agent
// output, so both are treated as data: bounded in size and never
// evaluated, and the compiler is never allowed to load anything (no remote
// $ref, no file $ref, no unknown $schema), so a schema cannot make the
// server read a file or fetch a URL.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"regexp/syntax"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

const (
	// maxOutputSchemaBytes bounds an output_schema as sent.
	maxOutputSchemaBytes = 64 << 10
	// maxOutputSchemaDepth bounds how deeply its objects and arrays nest.
	maxOutputSchemaDepth = 32
	// maxStructuredOutputBytes bounds a turn's structured value, as compact
	// JSON. A larger one fails the turn.
	maxStructuredOutputBytes = 256 << 10
	// maxStructuredReason bounds a reason built from an error's message.
	maxStructuredReason = 500
	// maxTurnError bounds a turn's error as stored on its message.
	maxTurnError = 2000
	// maxTurnReply bounds a turn's reply text as stored on its message
	// (IMM-2212), the same bound as a structured value.
	maxTurnReply = 256 << 10

	// The caps below bound what compiling a schema costs, here and in the
	// harness, which compiles the same schema: size alone does not, since
	// a 1.4 KB schema whose $defs each apply the next one twice doubles
	// per level.
	//
	// maxOutputSchemaWeight bounds a schema's weight (schemaWeight): its
	// subschemas counted with every $ref expanded in place, plus enum
	// values and required names.
	maxOutputSchemaWeight = 2048
	// maxOutputSchemaPatterns bounds the regular expressions, pattern values
	// and patternProperties keys.
	maxOutputSchemaPatterns = 32
	// maxPatternBytes bounds one regular expression, as written, and
	// maxPatternInsts as compiled: x{1000} is 7 bytes and 1000
	// instructions.
	maxPatternBytes = 256
	maxPatternInsts = 512

	// outputSchemaURL is the location the schema is compiled under. A
	// relative $ref resolves against it; the .invalid name can never
	// resolve, and the compiler loads nothing anyway (refusingLoader).
	outputSchemaURL = "https://output-schema.huddle.invalid/schema.json"
)

// The values of session_messages.failure (migration 000017).
const (
	failureStructuredRetries = "structured_output_retries"
	failureStructuredInvalid = "structured_output_invalid"
	// failureStopped: a person stopped the session before the turn
	// finished; failureInterrupted: Huddle ended the harness first (a
	// shutdown, a newer launch or the deadline). IMM-2209,
	// migration 000022.
	failureStopped     = "stopped"
	failureInterrupted = "interrupted"
	// failureTurnInterrupted: a person (or part b's send-now) cut the turn
	// short and the harness kept running (IMM-2026, migration 000004).
	// Distinct from failureInterrupted, where Huddle ended the harness.
	failureTurnInterrupted = "turn_interrupted"
	// failureCancelled: a person cancelled the turn (cancel turn, IMM-2452,
	// migration 000007): Huddle's TURN_FAILURE_CANCELLED in place of the
	// harness's TURN_INTERRUPTED.
	failureCancelled = "cancelled"
)

// errSchemaLoad is what the compiler gets for any resource outside the
// schema itself.
var errSchemaLoad = errors.New("output_schema may refer only to itself: remote, file and unknown $schema references are not loaded")

// refusingLoader is the compiler's only URLLoader: it loads nothing, and
// notes that it was asked, since the library's error does not wrap ours.
// The JSON Schema metaschemas are built into the library and never reach
// it.
type refusingLoader struct{ asked bool }

func (l *refusingLoader) Load(string) (any, error) {
	l.asked = true
	return nil, errSchemaLoad
}

// outputSchema is a checked output_schema.
type outputSchema struct {
	// raw is the schema as compact JSON, as it is stored.
	raw json.RawMessage
	// weight is its schemaWeight.
	weight int
	// message is the schema as it goes to the harness.
	message *structpb.Struct
}

// maxSchemaCompiles bounds the output_schemas checked at once. Checking
// one at the size caps costs about 150ms and 43 MB; 64 at once peaked at
// 384 MB, so a burst of requests waits here instead of stacking memory on
// the API.
const maxSchemaCompiles = 4

// schemaCompileSlots holds a token for each output_schema being checked.
var schemaCompileSlots = make(chan struct{}, maxSchemaCompiles)

// checkOutputSchema is parseOutputSchema, run in one of maxSchemaCompiles
// slots. It waits for a slot until ctx is done, returning ctx's error. An
// absent or null schema needs no slot.
func checkOutputSchema(ctx context.Context, raw json.RawMessage) (*outputSchema, error) {
	if t := bytes.TrimSpace(raw); len(t) == 0 || bytes.Equal(t, []byte("null")) {
		return nil, nil
	}
	select {
	case schemaCompileSlots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-schemaCompileSlots }()
	return parseOutputSchema(raw)
}

// parseOutputSchema checks raw, a request's output_schema. Absent or JSON
// null is an unstructured message: nil and no error. Otherwise it must be a
// JSON object of at most maxOutputSchemaBytes and maxOutputSchemaDepth
// levels that compiles as JSON Schema (draft 2020-12 unless its $schema
// names another) without loading anything.
func parseOutputSchema(raw json.RawMessage) (*outputSchema, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if len(trimmed) > maxOutputSchemaBytes {
		return nil, fmt.Errorf("output_schema is %d bytes; at most %d are allowed", len(trimmed), maxOutputSchemaBytes)
	}
	if trimmed[0] != '{' {
		return nil, errors.New("output_schema must be a JSON object")
	}
	if err := checkJSONDepth(trimmed, maxOutputSchemaDepth); err != nil {
		return nil, err
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, trimmed); err != nil {
		return nil, errors.New("output_schema is not valid JSON")
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(compact.Bytes()))
	if err != nil {
		return nil, errors.New("output_schema is not valid JSON")
	}
	if err := checkSchemaText(doc); err != nil {
		return nil, err
	}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	c.UseRegexpEngine(compileBoundedRegexp)
	// Content assertions are only compiled, never run, here; with them on,
	// the compiler builds a contentSchema (for contentMediaType
	// application/json), so schemaWeight can weigh it and catch a
	// self-reference through it.
	c.AssertContent()
	loader := &refusingLoader{}
	c.UseLoader(loader)
	if err := c.AddResource(outputSchemaURL, doc); err != nil {
		return nil, fmt.Errorf("output_schema: %s", oneLine(err.Error()))
	}
	compiled, err := c.Compile(outputSchemaURL)
	if err != nil {
		if loader.asked {
			return nil, errSchemaLoad
		}
		return nil, fmt.Errorf("output_schema does not compile as JSON Schema: %s", oneLine(err.Error()))
	}
	weight, err := schemaWeight(compiled)
	if err != nil {
		return nil, err
	}
	msg := &structpb.Struct{}
	if err := protojson.Unmarshal(compact.Bytes(), msg); err != nil {
		return nil, errors.New("output_schema cannot be sent to the harness")
	}
	return &outputSchema{raw: json.RawMessage(compact.Bytes()), weight: weight, message: msg}, nil
}

// checkJSONDepth reports an error when raw nests objects and arrays deeper
// than limit. Whether raw is one valid JSON value is json.Compact's to say.
func checkJSONDepth(raw []byte, limit int) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	invalid := errors.New("output_schema is not valid JSON")
	depth := 0
	for {
		tok, err := dec.Token()
		if err != nil {
			return invalid
		}
		switch tok {
		case json.Delim('{'), json.Delim('['):
			depth++
			if depth > limit {
				return fmt.Errorf("output_schema nests deeper than %d levels", limit)
			}
		case json.Delim('}'), json.Delim(']'):
			depth--
		}
		if depth == 0 {
			return nil
		}
	}
}

// errSchemaNUL refuses a NUL character, which Postgres jsonb cannot store.
var errSchemaNUL = errors.New(`output_schema may not contain a NUL character (\u0000)`)

// checkSchemaText checks doc, a decoded output_schema, before it is
// compiled: no NUL character in any string or key, and at most
// maxOutputSchemaPatterns regular expressions of at most maxPatternBytes,
// each one RE2 and ECMA-262 read the same way (checkPatternPortable).
// A "pattern" whose value is not a string is not counted (it is a property
// named pattern, or the compiler refuses it).
func checkSchemaText(doc any) error {
	patterns := 0
	pattern := func(p string) error {
		patterns++
		if patterns > maxOutputSchemaPatterns {
			return fmt.Errorf("output_schema has more than %d regular expressions (pattern values and patternProperties keys)", maxOutputSchemaPatterns)
		}
		if err := checkPatternSize(p); err != nil {
			return err
		}
		return checkPatternPortable(p)
	}
	var walk func(v any) error
	walk = func(v any) error {
		switch v := v.(type) {
		case string:
			if strings.ContainsRune(v, 0) {
				return errSchemaNUL
			}
		case []any:
			for _, e := range v {
				if err := walk(e); err != nil {
					return err
				}
			}
		case map[string]any:
			for k, e := range v {
				if strings.ContainsRune(k, 0) {
					return errSchemaNUL
				}
				if p, ok := e.(string); ok && k == "pattern" {
					if err := pattern(p); err != nil {
						return err
					}
				}
				if m, ok := e.(map[string]any); ok && k == "patternProperties" {
					for p := range m {
						if err := pattern(p); err != nil {
							return err
						}
					}
				}
				if err := walk(e); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(doc); err != nil {
		return err
	}
	if patterns > 0 {
		return checkRelaxedRefs(doc)
	}
	return nil
}

// relaxedKeywords are the keywords the harness removes or moves in the
// schema it gives the SDK when the schema has a regular expression
// (relaxPatterns in harnesses/claude/src/patterns.ts): oneOf becomes anyOf,
// if/then/else move into an allOf, and not, patternProperties,
// additionalProperties and unevaluatedProperties can be removed. A $ref
// through one of them would point at nothing there, and the SDK could not
// compile the schema. Rewriting such references is possible but easy to
// get wrong, so Huddle refuses them (IMM-2195): it refuses all of these
// keywords, even where the harness would leave one in place, so that the
// rule does not depend on the harness's finer choices.
var relaxedKeywords = map[string]bool{
	"oneOf": true, "if": true, "then": true, "else": true, "not": true,
	"patternProperties": true, "additionalProperties": true, "unevaluatedProperties": true,
}

// schemaMapKeywords map names to schemas, so the segment after one is a
// name, not a keyword; schemaDataKeywords hold data, never schemas.
var (
	schemaMapKeywords  = map[string]bool{"properties": true, "$defs": true, "definitions": true, "patternProperties": true, "dependentSchemas": true, "dependencies": true}
	schemaDataKeywords = map[string]bool{"const": true, "enum": true, "default": true, "examples": true}
)

// checkRelaxedRefs refuses, in a schema with a regular expression, a $ref
// or $dynamicRef whose JSON pointer goes through a relaxedKeyword, and an
// $id, $anchor or $dynamicAnchor beneath one, which a reference by name
// would then miss.
func checkRelaxedRefs(doc any) error {
	refuse := func(what, kw string) error {
		return fmt.Errorf("output_schema has %s inside %s; with a regular expression in the schema, a reference may not reach into oneOf, if, then, else, not, patternProperties, additionalProperties or unevaluatedProperties (Huddle rewrites those for the SDK). Move the target into $defs", what, kw)
	}
	var walk func(v any, under string) error
	walk = func(v any, under string) error {
		switch v := v.(type) {
		case []any:
			for _, e := range v {
				if err := walk(e, under); err != nil {
					return err
				}
			}
		case map[string]any:
			for k, e := range v {
				switch {
				case schemaDataKeywords[k]:
					continue
				case k == "$ref" || k == "$dynamicRef":
					if ref, ok := e.(string); ok {
						if kw := refThroughRelaxed(doc, ref); kw != "" {
							return refuse(fmt.Sprintf("a $ref to %q", ref), kw)
						}
					}
				case (k == "$id" || k == "$anchor" || k == "$dynamicAnchor") && under != "":
					return refuse("an "+k, under)
				}
				next := under
				if relaxedKeywords[k] && next == "" {
					next = k
				}
				if m, ok := e.(map[string]any); ok && schemaMapKeywords[k] {
					for _, s := range m {
						if err := walk(s, next); err != nil {
							return err
						}
					}
					continue
				}
				if err := walk(e, next); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return walk(doc, "")
}

// refThroughRelaxed is the relaxedKeyword that ref's JSON pointer goes
// through, or "". A pointer from the root is followed through doc, so a
// property named not is not taken for the keyword; one from another
// resource ($id) is judged by its segments alone, which may refuse more
// than it needs to.
func refThroughRelaxed(doc any, ref string) string {
	hash := strings.IndexByte(ref, '#')
	if hash < 0 {
		return ""
	}
	frag, err := url.PathUnescape(ref[hash+1:])
	if err != nil || !strings.HasPrefix(frag, "/") {
		return ""
	}
	segs := strings.Split(frag[1:], "/")
	for i, seg := range segs {
		segs[i] = strings.ReplaceAll(strings.ReplaceAll(seg, "~1", "/"), "~0", "~")
	}
	if hash > 0 {
		for _, seg := range segs {
			if relaxedKeywords[seg] {
				return seg
			}
		}
		return ""
	}
	cur, keyword := doc, true
	for _, seg := range segs {
		switch c := cur.(type) {
		case map[string]any:
			if keyword {
				if relaxedKeywords[seg] {
					return seg
				}
				if schemaDataKeywords[seg] {
					return ""
				}
			}
			next, ok := c[seg]
			if !ok {
				return ""
			}
			_, isList := next.([]any)
			keyword = !(keyword && schemaMapKeywords[seg]) && !isList
			cur = next
		case []any:
			n, err := strconv.Atoi(seg)
			if err != nil || n < 0 || n >= len(c) {
				return ""
			}
			cur, keyword = c[n], true
		default:
			return ""
		}
	}
	return ""
}

// checkPatternSize reports a regular expression over maxPatternBytes.
func checkPatternSize(p string) error {
	if len(p) > maxPatternBytes {
		return fmt.Errorf("output_schema has a regular expression of %d bytes; at most %d are allowed", len(p), maxPatternBytes)
	}
	return nil
}

// compileBoundedRegexp is the compiler's regular expression engine: Go's
// own (linear time), refusing an expression over maxPatternBytes or
// maxPatternInsts.
func compileBoundedRegexp(p string) (jsonschema.Regexp, error) {
	if err := checkPatternSize(p); err != nil {
		return nil, err
	}
	re, err := syntax.Parse(p, syntax.Perl)
	if err != nil {
		return nil, err
	}
	prog, err := syntax.Compile(re.Simplify())
	if err != nil {
		return nil, err
	}
	if len(prog.Inst) > maxPatternInsts {
		return nil, fmt.Errorf("output_schema has a regular expression of %d instructions compiled; at most %d are allowed", len(prog.Inst), maxPatternInsts)
	}
	compiled, err := regexp.Compile(p)
	if err != nil {
		return nil, err
	}
	return compiled, nil
}

// schemaWeight is root's weight with every $ref expanded in place: one per
// subschema, plus one per enum value and per required or dependentRequired
// name. A dynamic reference, which resolves only while a value is checked,
// and a schema that refers back to itself are refused, as is a weight over
// maxOutputSchemaWeight, as soon as a schema's running total passes it.
func schemaWeight(root *jsonschema.Schema) (int, error) {
	// open is the schemas on the path from root: meeting one again is a
	// cycle. Nothing is memoised. A schema stops as soon as its running
	// total passes the cap, and a child that returns has a weight within
	// it, so every schema visits at most about 2*maxOutputSchemaWeight
	// expanded subschemas before it returns or refuses: the walk stays
	// small however many $refs a schema repeats.
	open := map[*jsonschema.Schema]bool{}
	var weigh func(s *jsonschema.Schema) (int, error)
	weigh = func(s *jsonschema.Schema) (int, error) {
		if s == nil {
			return 0, nil
		}
		if weighVisited != nil {
			weighVisited()
		}
		if open[s] {
			return 0, errors.New("output_schema may not refer to itself, directly or through other references")
		}
		if s.RecursiveRef != nil || (s.DynamicRef != nil && s.DynamicRef.Anchor != "") {
			return 0, errors.New("output_schema may not use $recursiveRef, or $dynamicRef to a $dynamicAnchor")
		}
		open[s] = true
		children := []*jsonschema.Schema{s.Ref, s.Not, s.If, s.Then, s.Else,
			s.PropertyNames, s.UnevaluatedProperties, s.Contains, s.Items2020,
			s.UnevaluatedItems, s.ContentSchema}
		if s.DynamicRef != nil {
			children = append(children, s.DynamicRef.Ref)
		}
		children = append(children, s.AllOf...)
		children = append(children, s.AnyOf...)
		children = append(children, s.OneOf...)
		children = append(children, s.PrefixItems...)
		for _, c := range s.Properties {
			children = append(children, c)
		}
		for _, c := range s.DependentSchemas {
			children = append(children, c)
		}
		for _, c := range s.PatternProperties {
			children = append(children, c)
		}
		deps := []any{s.Items, s.AdditionalItems, s.AdditionalProperties}
		w := 1 + len(s.Required)
		for _, v := range s.Dependencies {
			deps = append(deps, v)
			// The draft-07 form of dependentRequired.
			if names, ok := v.([]string); ok {
				w += len(names)
			}
		}
		for _, v := range deps {
			switch v := v.(type) {
			case *jsonschema.Schema:
				children = append(children, v)
			case []*jsonschema.Schema:
				children = append(children, v...)
			}
		}
		if s.Enum != nil {
			w += len(s.Enum.Values)
		}
		for _, names := range s.DependentRequired {
			w += len(names)
		}
		if w > maxOutputSchemaWeight {
			return 0, errSchemaWeight
		}
		// A nil slot weighs nothing; skipping it keeps the check above the
		// only one a leaf meets.
		for _, c := range children {
			if c == nil {
				continue
			}
			cw, err := weigh(c)
			if err != nil {
				return 0, err
			}
			if w += cw; w > maxOutputSchemaWeight {
				return 0, errSchemaWeight
			}
		}
		delete(open, s)
		return w, nil
	}
	return weigh(root)
}

// weighVisited, when set, is called for each schema schemaWeight visits:
// a test's counter.
var weighVisited func()

// errSchemaWeight refuses a schema over maxOutputSchemaWeight.
var errSchemaWeight = fmt.Errorf("output_schema is too complex: counting each subschema once for every place a $ref uses it, plus enum values and required names, it weighs more than %d", maxOutputSchemaWeight)

// settledTurn is what a TurnCompleted means for its message.
type settledTurn struct {
	// tc is the TurnCompleted to store and act on: the harness's own, or a
	// copy Huddle rewrote.
	tc *harnessv1.TurnCompleted
	// structured is the turn's structured value as compact JSON, nil when
	// it has none.
	structured json.RawMessage
}

// settleStructuredTurn decides what tc, the completion of a turn whose
// prompt asked for schema (nil: an unstructured prompt, or a turn no prompt
// of this run started), produced. capable is whether the harness
// advertised structured_output.
//
//   - An error drops any NUL character, which Postgres cannot store.
//   - A turn that succeeded carries no failure, and a failed one only
//     TURN_FAILURE_STOPPED or TURN_FAILURE_INTERRUPTED (IMM-2209: the
//     harness was stopped, on any turn), TURN_FAILURE_TURN_INTERRUPTED
//     (IMM-2026: the harness cut the turn short on request and kept
//     running, on any turn), or
//     TURN_FAILURE_STRUCTURED_OUTPUT_RETRIES or
//     TURN_FAILURE_STRUCTURED_OUTPUT_INVALID, and those only on a
//     structured turn. The harness sends INVALID for a reply that does not
//     match the schema's patterns, which it checks after the SDK
//     (IMM-2195). An unknown value is dropped, so the stored event and the
//     message agree.
//   - An unstructured turn and a failed one have no structured value: one
//     the harness sent is dropped.
//   - A structured turn that succeeded keeps its value only if there is
//     one, it reads as JSON of at most maxStructuredOutputBytes, and it
//     holds no NUL character. Otherwise the turn is rewritten to failed,
//     with TURN_FAILURE_STRUCTURED_OUTPUT_INVALID and the reason, so a
//     client never takes an unstructured reply for the structured one.
//     Whether the value matches the schema is the harness's to hold: its
//     SDK checks everything but the patterns, and the harness the patterns.
//
// tc itself is never modified: it may be shared with the hub.
func settleStructuredTurn(schema *outputSchema, tc *harnessv1.TurnCompleted, capable bool) settledTurn {
	if strings.ContainsRune(tc.GetError(), 0) {
		out := proto.Clone(tc).(*harnessv1.TurnCompleted)
		out.Error = strings.ReplaceAll(out.Error, "\x00", "")
		tc = out
	}
	failure := harnessv1.TurnFailure_TURN_FAILURE_UNSPECIFIED
	switch f := tc.GetFailure(); {
	case tc.GetSuccess():
	case schema != nil && (f == harnessv1.TurnFailure_TURN_FAILURE_STRUCTURED_OUTPUT_RETRIES || f == harnessv1.TurnFailure_TURN_FAILURE_STRUCTURED_OUTPUT_INVALID):
		failure = f
	case f == harnessv1.TurnFailure_TURN_FAILURE_STOPPED || f == harnessv1.TurnFailure_TURN_FAILURE_INTERRUPTED || f == harnessv1.TurnFailure_TURN_FAILURE_TURN_INTERRUPTED:
		// A stop cut the turn off, structured or not (IMM-2209), or an
		// interrupt did (IMM-2026).
		failure = f
	}
	if schema == nil || !tc.GetSuccess() || tc.GetFailure() != failure {
		dropValue := (schema == nil || !tc.GetSuccess()) && tc.GetStructuredOutput() != nil
		if dropValue || tc.GetFailure() != failure {
			out := proto.Clone(tc).(*harnessv1.TurnCompleted)
			if dropValue {
				out.StructuredOutput = nil
			}
			out.Failure = failure
			tc = out
		}
		if schema == nil || !tc.GetSuccess() {
			return settledTurn{tc: tc}
		}
	}
	fail := func(reason string) settledTurn {
		out := proto.Clone(tc).(*harnessv1.TurnCompleted)
		out.Success = false
		out.Error = reason
		out.Failure = harnessv1.TurnFailure_TURN_FAILURE_STRUCTURED_OUTPUT_INVALID
		out.StructuredOutput = nil
		return settledTurn{tc: out}
	}
	v := tc.GetStructuredOutput()
	if v == nil {
		if !capable {
			return fail("the turn asked for structured output, but the harness does not support it (it did not advertise structured_output), so it gave none")
		}
		return fail("the turn asked for structured output, but the harness gave none")
	}
	b, err := protojson.Marshal(v)
	if err != nil {
		return fail("the structured output could not be read")
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, b); err != nil {
		return fail("the structured output could not be read")
	}
	if compact.Len() > maxStructuredOutputBytes {
		return fail(fmt.Sprintf("the structured output is %d bytes; at most %d are allowed", compact.Len(), maxStructuredOutputBytes))
	}
	if hasNUL(v) {
		return fail(`the structured output contains a NUL character (\u0000), which cannot be stored`)
	}
	return settledTurn{tc: tc, structured: json.RawMessage(compact.Bytes())}
}

// hasNUL reports whether any string or key in v holds a NUL character.
func hasNUL(v *structpb.Value) bool {
	switch k := v.GetKind().(type) {
	case *structpb.Value_StringValue:
		return strings.ContainsRune(k.StringValue, 0)
	case *structpb.Value_ListValue:
		for _, e := range k.ListValue.GetValues() {
			if hasNUL(e) {
				return true
			}
		}
	case *structpb.Value_StructValue:
		for key, e := range k.StructValue.GetFields() {
			if strings.ContainsRune(key, 0) || hasNUL(e) {
				return true
			}
		}
	}
	return false
}

// failureName is the session_messages.failure value for f.
func failureName(f harnessv1.TurnFailure) string {
	switch f {
	case harnessv1.TurnFailure_TURN_FAILURE_STRUCTURED_OUTPUT_RETRIES:
		return failureStructuredRetries
	case harnessv1.TurnFailure_TURN_FAILURE_STRUCTURED_OUTPUT_INVALID:
		return failureStructuredInvalid
	case harnessv1.TurnFailure_TURN_FAILURE_UNATTENDED_TOOL:
		return failureUnattendedTool
	case harnessv1.TurnFailure_TURN_FAILURE_STOPPED:
		return failureStopped
	case harnessv1.TurnFailure_TURN_FAILURE_INTERRUPTED:
		return failureInterrupted
	case harnessv1.TurnFailure_TURN_FAILURE_TURN_INTERRUPTED:
		// IMM-2026: a turn cut short on request, the harness still up. Not
		// "interrupted", which means the server stopped the harness.
		return failureTurnInterrupted
	case harnessv1.TurnFailure_TURN_FAILURE_CANCELLED:
		return failureCancelled
	}
	return ""
}

// oneLine folds a multi-line message onto one line and bounds it at
// maxStructuredReason bytes, cut on a rune boundary.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return truncateRunes(s, maxStructuredReason)
}

// truncateRunes cuts s to at most n bytes without splitting a rune, marking
// a cut with an ellipsis.
func truncateRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n - len("...")
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "..."
}
