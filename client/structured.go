package client

// Structured output (IMM-2191). A message may carry an output schema, a
// JSON Schema its turn's reply must match; the turn's value then arrives as
// SessionMessage.StructuredOutput. SchemaFor derives a schema from a Go
// type and DecodeStructured decodes the value into it.

import (
	"bytes"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"
)

// The values of SessionMessage.Failure.
const (
	// FailureStructuredOutputRetries: the model could not produce a reply
	// matching the output schema within the SDK's retries.
	FailureStructuredOutputRetries = "structured_output_retries"
	// FailureStructuredOutputInvalid: the harness gave no structured reply,
	// does not support structured output, or gave one that is unreadable,
	// too large, holds a NUL character or does not match the schema's
	// patterns (which the harness checks after its SDK, so the SDK did not
	// retry; send the message again for another attempt). Holding the reply
	// to the rest of the schema is the harness SDK's job
	// (FailureStructuredOutputRetries when it gives up), and
	// DecodeStructured is the caller's own check of the type.
	FailureStructuredOutputInvalid = "structured_output_invalid"
	// FailureUnattendedTool: the session is unattended (IMM-2217) and its
	// agent attempted a tool, or its harness asked a person for a decision
	// or an answer, which also stops the session. It can be any turn's
	// failure, structured or not.
	FailureUnattendedTool = "unattended_tool"
	// FailureStopped: a person stopped the session before the turn
	// finished (IMM-2209). The message is not run again.
	FailureStopped = "stopped"
	// FailureInterrupted: the server stopped the harness before the turn
	// finished: a restart or rolling deploy, or its provider's run cap
	// (IMM-2201). A harness that stopped responding sends no completion, so
	// its turn never completes (a *SessionEndedError), and
	// only ever stops a harness between turns. The turn was cut off rather than
	// failing on its own; the message is not run again (it was already
	// taken in), so send it again to retry it.
	FailureInterrupted = "interrupted"
	// FailureTurnInterrupted: the turn was cut short on request while the
	// harness kept running (IMM-2026), so the session goes on. Unlike
	// FailureInterrupted, nothing stopped the harness. The message is not
	// run again.
	FailureTurnInterrupted = "turn_interrupted"
	// FailureCancelled: a person cancelled the turn (cancel turn, IMM-2452)
	// while the harness kept running, so the session goes on;
	// TurnCompleted.Cancellation says who and when. The message is not run
	// again.
	FailureCancelled = "cancelled"
)

// ErrTurnNotCompleted is DecodeStructured's error for a message whose turn
// has not completed yet (or never will, if it was not sent).
var ErrTurnNotCompleted = errors.New("the message's turn has not completed")

// ErrNotStructured is DecodeStructured's error for a message sent without an
// output schema, whose reply is never structured.
var ErrNotStructured = errors.New("the message did not ask for structured output")

// TurnFailedError is DecodeStructured's and WaitForReply's error for a
// message whose turn failed. Failure is one of the Failure constants when a
// client can act on it: the structured output (FailureStructuredOutputRetries,
// FailureStructuredOutputInvalid), or a stop that cut the turn off
// (FailureStopped by a person, FailureInterrupted by the server, which tells
// a restart from a real failure). It is empty for any other failure.
type TurnFailedError struct {
	Failure string
	Reason  string
}

func (e *TurnFailedError) Error() string {
	if e.Failure != "" {
		return "the turn failed (" + e.Failure + "): " + e.Reason
	}
	return "the turn failed: " + e.Reason
}

// DecodeStructured decodes m's structured reply into a T. m is a message as
// GetSession or WaitForReply returns it. A
// reply of JSON null decodes as null does (T's zero value, for most T).
// The errors say why there is no value: ErrTurnNotCompleted,
// ErrNotStructured, or a *TurnFailedError carrying the server's reason;
// a value that does not decode into a T is a *StructuredDecodeError
// holding it.
func DecodeStructured[T any](m *SessionMessage) (T, error) {
	var out T
	switch {
	case m == nil:
		return out, errors.New("no message")
	case len(m.OutputSchema) == 0:
		return out, ErrNotStructured
	case m.CompletedAt == nil:
		return out, ErrTurnNotCompleted
	case m.Success == nil || !*m.Success:
		return out, &TurnFailedError{Failure: m.Failure, Reason: m.Error}
	}
	// The server completes a structured turn as succeeded only with a
	// value, so none here is a reply of JSON null (which SessionMessage
	// reads as nil), and decodes as null does.
	raw := m.StructuredOutput
	if len(raw) == 0 {
		raw = json.RawMessage("null")
	}
	return decodeStructuredValue[T](raw)
}

// SchemaFor is a JSON Schema for T, as encoding/json encodes a T, for a
// request's OutputSchema. A struct is an object of its exported fields under
// their json names, with additionalProperties false; a field is required
// unless it is a pointer or tagged omitempty or omitzero. A field's
// `description:"..."` tag becomes its description, which the model sees.
// Slices and arrays are arrays and maps are objects; a pointer, slice or
// map also allows null, as encoding/json writes a nil one. time.Time is a
// date-time string, a type with its own MarshalText is a string, and
// json.RawMessage, an interface or a type with its own MarshalJSON is any
// value. A recursive type (an embedded one included), a channel, a
// function or a complex number is an error.
//
// The root must be a JSON object, so T must be a struct or a map (or a
// pointer to one); anything else is an error (IMM-2192). The reply is a tool
// input, always a JSON object, and the Claude harness refuses a root whose
// type is not exactly "object", as the Anthropic API does. The root never
// allows null, so SchemaFor[*T]() is T's schema and a map's root is
// "object".
func SchemaFor[T any]() (json.RawMessage, error) {
	return schemaForType(reflect.TypeFor[T]())
}

// schemaForType is SchemaFor for a reflect.Type, which a request's
// OutputSchema shares (resolveOutputSchema).
func schemaForType(t reflect.Type) (json.RawMessage, error) {
	s, err := schemaOf(t, map[reflect.Type]bool{})
	if err != nil {
		return nil, err
	}
	s = notNullable(s)
	if s.vals["type"] != "object" {
		return nil, fmt.Errorf("SchemaFor[%s]: a structured reply is a JSON object, so the type must be a struct or a map", typeName(t))
	}
	return json.Marshal(s)
}

// resolveOutputSchema is a request's OutputSchema as JSON: nil for an
// unstructured message (IMM-2197).
//
//   - nil is unstructured.
//   - A json.RawMessage or a *string is the schema's JSON text, sent as is
//     (trimmed); it must be a JSON object. Empty text, "null" or a nil
//     *string is unstructured. This is for a schema known only at run time,
//     a workflow step's, say.
//   - A map[string]any (exactly that type) is the schema itself, encoded
//     with encoding/json and then checked as schema text is; a nil one is
//     unstructured; an empty, non-nil one is the schema {}, which any value
//     matches. A named map type, a *map[string]any or any other map is a
//     Go type.
//   - Any other value's dynamic Go type is the schema, as SchemaFor derives
//     it; the value itself is never read or marshalled. So a nil *T asks
//     for T's schema just as a T does, a map asks for a map's, and a type
//     whose root is not an object (a string or a []byte among them) is
//     SchemaFor's error, which for a string or byte-slice type also says to
//     pass json.RawMessage(text) or a *string.
func resolveOutputSchema(v any) (json.RawMessage, error) {
	var raw []byte
	switch s := v.(type) {
	case nil:
		return nil, nil
	case json.RawMessage:
		raw = s
	case *string:
		if s == nil {
			return nil, nil
		}
		raw = []byte(*s)
	case map[string]any:
		// Exactly map[string]any: a hand-written schema, marshalled as is
		// (IMM-2198). A named map type or any other map is a Go type. A nil
		// one encodes as null, which is unstructured below.
		b, err := json.Marshal(s)
		if err != nil {
			return nil, fmt.Errorf("output schema: encode the map[string]any schema: %w", err)
		}
		raw = b
	default:
		t := reflect.TypeOf(v)
		schema, err := schemaForType(t)
		if err != nil {
			if looksLikeSchemaText(t) {
				return nil, fmt.Errorf("output schema: %w; for schema text pass json.RawMessage(text) or a *string", err)
			}
			return nil, fmt.Errorf("output schema: %w", err)
		}
		return schema, nil
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, nil
	}
	if !json.Valid(raw) {
		return nil, errors.New("output schema is not valid JSON")
	}
	if raw[0] != '{' {
		return nil, errors.New("output schema is not a JSON object")
	}
	return json.RawMessage(raw), nil
}

// looksLikeSchemaText reports whether t is a type a caller plausibly meant
// as schema text but resolveOutputSchema reads as a Go type: a string, a
// byte slice (a []byte, or a named type such as one over json.RawMessage),
// or a pointer to either (a *json.RawMessage among them).
func looksLikeSchemaText(t reflect.Type) bool {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t.Kind() == reflect.String || (t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8)
}

var (
	timeType      = reflect.TypeFor[time.Time]()
	rawType       = reflect.TypeFor[json.RawMessage]()
	marshalerType = reflect.TypeFor[json.Marshaler]()
	textType      = reflect.TypeFor[encoding.TextMarshaler]()
)

// schemaNode is one schema object, its keys kept in the order they were
// set so the properties come out in field order.
type schemaNode struct {
	keys []string
	vals map[string]any
}

func node(kv ...any) *schemaNode {
	n := &schemaNode{vals: map[string]any{}}
	for i := 0; i+1 < len(kv); i += 2 {
		n.set(kv[i].(string), kv[i+1])
	}
	return n
}

func (n *schemaNode) set(k string, v any) {
	if _, ok := n.vals[k]; !ok {
		n.keys = append(n.keys, k)
	}
	n.vals[k] = v
}

func (n *schemaNode) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, k := range n.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		kb, _ := json.Marshal(k)
		b.Write(kb)
		b.WriteByte(':')
		vb, err := json.Marshal(n.vals[k])
		if err != nil {
			return nil, err
		}
		b.Write(vb)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

func schemaOf(t reflect.Type, seen map[reflect.Type]bool) (*schemaNode, error) {
	if t.Kind() == reflect.Pointer {
		n, err := schemaOf(t.Elem(), seen)
		if err != nil {
			return nil, err
		}
		return nullable(n), nil
	}
	switch {
	case t == timeType:
		return node("type", "string", "format", "date-time"), nil
	case t == rawType:
		return node(), nil
	case implements(t, marshalerType):
		return node(), nil
	case implements(t, textType):
		// encoding/json writes a TextMarshaler (netip.Addr, say) as a
		// string.
		return node("type", "string"), nil
	}
	switch t.Kind() {
	case reflect.Bool:
		return node("type", "boolean"), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return node("type", "integer"), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return node("type", "integer", "minimum", 0), nil
	case reflect.Float32, reflect.Float64:
		return node("type", "number"), nil
	case reflect.String:
		return node("type", "string"), nil
	case reflect.Interface:
		return node(), nil
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() == reflect.Uint8 && t.Kind() == reflect.Slice {
			// encoding/json writes a []byte as a base64 string, and a nil
			// one as null.
			return nullable(node("type", "string", "contentEncoding", "base64")), nil
		}
		items, err := schemaOf(t.Elem(), seen)
		if err != nil {
			return nil, err
		}
		n := node("type", "array", "items", items)
		if t.Kind() == reflect.Array {
			n.set("minItems", t.Len())
			n.set("maxItems", t.Len())
			return n, nil
		}
		return nullable(n), nil
	case reflect.Map:
		vals, err := schemaOf(t.Elem(), seen)
		if err != nil {
			return nil, err
		}
		return nullable(node("type", "object", "additionalProperties", vals)), nil
	case reflect.Struct:
		if seen[t] {
			return nil, fmt.Errorf("SchemaFor: %s is recursive, which is not supported", t)
		}
		seen[t] = true
		defer delete(seen, t)
		props := node()
		var required []string
		if err := structFields(t, seen, props, &required); err != nil {
			return nil, err
		}
		n := node("type", "object", "properties", props)
		if len(required) > 0 {
			n.set("required", required)
		}
		n.set("additionalProperties", false)
		return n, nil
	}
	return nil, fmt.Errorf("SchemaFor: %s (a %s) has no JSON form", t, t.Kind())
}

// structFields adds t's fields to props as encoding/json names them,
// flattening untagged embedded structs as it does.
func structFields(t reflect.Type, seen map[reflect.Type]bool, props *schemaNode, required *[]string) error {
	for i := range t.NumField() {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		ft := f.Type
		if f.Anonymous && name == "" {
			et := ft
			if et.Kind() == reflect.Pointer {
				et = et.Elem()
			}
			if et.Kind() == reflect.Struct {
				// An embedded struct is flattened, so it is recursion when
				// it embeds, however deep, a struct already being
				// described.
				if seen[et] {
					return fmt.Errorf("SchemaFor: %s is recursive, which is not supported", et)
				}
				seen[et] = true
				err := structFields(et, seen, props, required)
				delete(seen, et)
				if err != nil {
					return err
				}
				continue
			}
		}
		if !f.IsExported() {
			continue
		}
		if name == "" {
			name = f.Name
		}
		var s *schemaNode
		if hasOpt(opts, "string") && isScalar(ft) {
			s = node("type", "string")
			if ft.Kind() == reflect.Pointer {
				s = nullable(s)
			}
		} else {
			var err error
			if s, err = schemaOf(ft, seen); err != nil {
				return err
			}
		}
		if d := f.Tag.Get("description"); d != "" {
			s.set("description", d)
		}
		props.set(name, s)
		if ft.Kind() != reflect.Pointer && !hasOpt(opts, "omitempty") && !hasOpt(opts, "omitzero") {
			*required = append(*required, name)
		}
	}
	return nil
}

// implements reports whether a t, or a *t, implements i, as encoding/json
// asks of an addressable value.
func implements(t, i reflect.Type) bool {
	return t.Implements(i) || reflect.PointerTo(t).Implements(i)
}

// nullable is n also allowing null: a "type" becomes a list with "null".
// A schema with no "type" already allows any value.
func nullable(n *schemaNode) *schemaNode {
	switch typ := n.vals["type"].(type) {
	case string:
		n.set("type", []string{typ, "null"})
	}
	return n
}

// notNullable undoes nullable: a type list of one type and "null" becomes
// that type.
func notNullable(n *schemaNode) *schemaNode {
	if types, ok := n.vals["type"].([]string); ok && len(types) == 2 && types[1] == "null" {
		n.set("type", types[0])
	}
	return n
}

func hasOpt(opts, want string) bool {
	for o := range strings.SplitSeq(opts, ",") {
		if o == want {
			return true
		}
	}
	return false
}

func isScalar(t reflect.Type) bool {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Bool, reflect.String, reflect.Float32, reflect.Float64,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return true
	}
	return false
}

// typeName is t as a caller wrote it: json.RawMessage is an alias of
// jsontext.Value, which is the name reflect gives it.
func typeName(t reflect.Type) string {
	switch t {
	case rawType:
		return "json.RawMessage"
	case reflect.PointerTo(rawType):
		return "*json.RawMessage"
	}
	return t.String()
}
