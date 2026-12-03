package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// IMM-2191: the output schema on a request, SchemaFor and DecodeStructured.

// TestResolveOutputSchema (IMM-2197, IMM-2198): nil is unstructured, a
// json.RawMessage or *string is the schema text, a map[string]any is the
// schema itself, encoded, and any other value (any other map type
// included) asks for its Go type's schema, as SchemaFor derives it,
// without reading it.
func TestResolveOutputSchema(t *testing.T) {
	text := `{"type":"object"}`
	spaced := "  " + text + "\n"
	var nilString *string
	var nilAnswer *answer
	var nilMap map[string]int
	var nilAnyMap map[string]any
	type namedAnyMap map[string]any
	empty := ""
	answerSchema, err := SchemaFor[answer]()
	if err != nil {
		t.Fatal(err)
	}
	mapSchema := `{"type":"object","additionalProperties":{"type":"integer"}}`
	for _, c := range []struct {
		name string
		in   any
		want string // "" for unstructured
	}{
		{"nil", nil, ""},
		{"a nil *string", nilString, ""},
		{"a nil RawMessage", json.RawMessage(nil), ""},
		{"an empty RawMessage", json.RawMessage{}, ""},
		{"a null RawMessage", json.RawMessage("null"), ""},
		{"an empty *string", &empty, ""},
		{"a RawMessage", json.RawMessage(text), text},
		{"a spaced RawMessage", json.RawMessage(spaced), text},
		{"a *string", &text, text},
		// The value is never read: a struct holding schema-looking
		// fields is still its own type's schema.
		{"a struct value", answer{Title: "ignored"}, string(answerSchema)},
		{"a pointer to a struct", &answer{Title: "ignored"}, string(answerSchema)},
		{"a nil pointer to a struct", nilAnswer, string(answerSchema)},
		{"a map", map[string]int{"type": 1}, mapSchema},
		{"a nil map", nilMap, mapSchema},
		// IMM-2198: exactly map[string]any is the schema, encoded.
		{"a map[string]any", map[string]any{"type": "object", "required": []string{"n"}}, `{"required":["n"],"type":"object"}`},
		{"a map[string]interface{}", map[string]interface{}{"type": "object"}, text},
		{"an empty map[string]any", map[string]any{}, `{}`},
		{"a nil map[string]any", nilAnyMap, ""},
		// A pointer to one is a Go type like any pointer: a map's schema.
		{"a *map[string]any", &map[string]any{"type": "string"}, `{"type":"object","additionalProperties":{}}`},
		// Every other map is its Go type's schema, holding a schema or not.
		{"a map[string]string", map[string]string{"type": "object"}, `{"type":"object","additionalProperties":{"type":"string"}}`},
		{"a named map[string]any", namedAnyMap{"type": "string"}, `{"type":"object","additionalProperties":{}}`},
	} {
		got, err := resolveOutputSchema(c.in)
		if err != nil || string(got) != c.want {
			t.Errorf("%s: resolveOutputSchema = %s, %v; want %s", c.name, got, err, c.want)
		}
	}
	// Schema text that is not a JSON object is refused.
	bad, list := "{nope", "[1]"
	for i, in := range []any{&bad, json.RawMessage(bad), &list, json.RawMessage(list)} {
		if _, err := resolveOutputSchema(in); err == nil {
			t.Errorf("bad schema text %d (%T): resolveOutputSchema = no error", i, in)
		}
	}
	// A plain string or []byte is a Go type, not schema text, and its root
	// is not an object: SchemaFor's error, even when it holds a schema.
	for name, in := range map[string]any{
		"string":  text,
		"[]byte":  []byte(text),
		"[]int":   []int{1},
		"chan":    make(chan int),
		"func":    func() {},
		"a value": 3,
	} {
		got, err := resolveOutputSchema(in)
		if err == nil || !strings.Contains(err.Error(), "output schema: SchemaFor") {
			t.Errorf("%s: resolveOutputSchema = %s, %v; want SchemaFor's error", name, got, err)
		}
	}
	if _, err := resolveOutputSchema(text); err == nil || !strings.Contains(err.Error(), "a structured reply is a JSON object") {
		t.Errorf("string: error %v, want the root error", err)
	}
	// A map[string]any that encoding/json cannot encode never leaves the
	// client.
	if got, err := resolveOutputSchema(map[string]any{"bad": make(chan int)}); err == nil || !strings.Contains(err.Error(), "encode the map[string]any schema") {
		t.Errorf("unencodable map[string]any = %s, %v; want the encode error", got, err)
	}
	// Types a caller plausibly meant as schema text say what to pass
	// instead; other refused types do not.
	type rawAlias json.RawMessage
	raw := json.RawMessage(text)
	hint := "pass json.RawMessage(text) or a *string"
	for name, in := range map[string]any{
		"string":           text,
		"[]byte":           []byte(text),
		"*json.RawMessage": &raw,
		"named RawMessage": rawAlias(text),
	} {
		if _, err := resolveOutputSchema(in); err == nil || !strings.Contains(err.Error(), hint) {
			t.Errorf("%s: error %v, want it to say %q", name, err, hint)
		}
	}
	for name, in := range map[string]any{"[]int": []int{1}, "a value": 3} {
		if _, err := resolveOutputSchema(in); err == nil || strings.Contains(err.Error(), hint) {
			t.Errorf("%s: error %v, want no schema text hint", name, err)
		}
	}
}

type answer struct {
	Title  string   `json:"title" description:"A short title."`
	Count  int      `json:"count"`
	Tags   []string `json:"tags,omitempty"`
	Score  *float64 `json:"score"`
	Hidden string   `json:"-"`
	secret string
	Nested struct {
		OK bool `json:"ok"`
	} `json:"nested"`
	When   time.Time         `json:"when"`
	Labels map[string]uint8  `json:"labels"`
	Pair   [2]int            `json:"pair"`
	Any    json.RawMessage   `json:"any"`
	ID     int64             `json:"id,string"`
	Extra  map[string]string `json:"extra,omitzero"`
	Addr   netip.Addr        `json:"addr"`
	Maybe  *int              `json:"maybe,string"`
	Raw    []byte            `json:"raw"`
	embedded
}

type embedded struct {
	Note string `json:"note"`
}

func TestSchemaFor(t *testing.T) {
	got, err := SchemaFor[answer]()
	if err != nil {
		t.Fatal(err)
	}
	want := `{"type":"object","properties":{` +
		`"title":{"type":"string","description":"A short title."},` +
		`"count":{"type":"integer"},` +
		`"tags":{"type":["array","null"],"items":{"type":"string"}},` +
		`"score":{"type":["number","null"]},` +
		`"nested":{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"],"additionalProperties":false},` +
		`"when":{"type":"string","format":"date-time"},` +
		`"labels":{"type":["object","null"],"additionalProperties":{"type":"integer","minimum":0}},` +
		`"pair":{"type":"array","items":{"type":"integer"},"minItems":2,"maxItems":2},` +
		`"any":{},` +
		`"id":{"type":"string"},` +
		`"extra":{"type":["object","null"],"additionalProperties":{"type":"string"}},` +
		`"addr":{"type":"string"},` +
		`"maybe":{"type":["string","null"]},` +
		`"raw":{"type":["string","null"],"contentEncoding":"base64"},` +
		`"note":{"type":"string"}` +
		`},"required":["title","count","nested","when","labels","pair","any","id","addr","raw","note"],"additionalProperties":false}`
	if string(got) != want {
		t.Errorf("SchemaFor[answer] =\n%s\nwant\n%s", got, want)
	}
	if !json.Valid(got) {
		t.Error("not valid JSON")
	}

	type node struct {
		Next *node `json:"next"`
	}
	if _, err := SchemaFor[node](); err == nil || !strings.Contains(err.Error(), "recursive") {
		t.Errorf("a recursive type = %v, want an error saying so", err)
	}
	if _, err := SchemaFor[struct{ C chan int }](); err == nil {
		t.Error("a channel field = no error")
	}
	// The root must be exactly type "object" (IMM-2192): the harness and
	// the API refuse any other, so SchemaFor does too.
	for name, f := range map[string]func() (json.RawMessage, error){
		"[]int":  SchemaFor[[]int],
		"string": SchemaFor[string],
		"any":    SchemaFor[any],
		"*[]int": SchemaFor[*[]int],
	} {
		if got, err := f(); err == nil || !strings.Contains(err.Error(), "struct or a map") {
			t.Errorf("SchemaFor[%s] = %s, %v; want an error naming the root", name, got, err)
		}
	}
	// json.RawMessage is an alias of jsontext.Value, the name reflect
	// gives it; the error names it as the caller wrote it.
	for want, f := range map[string]func() (json.RawMessage, error){
		"SchemaFor[json.RawMessage]:":  SchemaFor[json.RawMessage],
		"SchemaFor[*json.RawMessage]:": SchemaFor[*json.RawMessage],
	} {
		if _, err := f(); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%s = %v, want an error naming it", want, err)
		}
	}
	if got, err := SchemaFor[map[string]int](); err != nil || string(got) != `{"type":"object","additionalProperties":{"type":"integer"}}` {
		t.Errorf("SchemaFor[map[string]int] = %s, %v", got, err)
	}
	direct, _ := SchemaFor[answer]()
	if got, err := SchemaFor[*answer](); err != nil || string(got) != string(direct) {
		t.Errorf("SchemaFor[*answer] = %s, %v; want SchemaFor[answer]'s schema", got, err)
	}
	if got, err := SchemaFor[**answer](); err != nil || !strings.HasPrefix(string(got), `{"type":"object",`) {
		t.Errorf("SchemaFor[**answer] = %s, %v; want a root of type object", got, err)
	}
	// An embedded struct that embeds itself is recursion too, not a stack
	// overflow (review SMELL3), and so is one deeper down.
	if _, err := SchemaFor[selfEmbedded](); err == nil || !strings.Contains(err.Error(), "recursive") {
		t.Errorf("a self-embedding type = %v, want an error saying so", err)
	}
	if _, err := SchemaFor[outerEmbedded](); err == nil || !strings.Contains(err.Error(), "recursive") {
		t.Errorf("an embedding cycle = %v, want an error saying so", err)
	}
	// The same struct embedded twice, side by side, is not recursion.
	if _, err := SchemaFor[struct {
		A struct{ embedded } `json:"a"`
		B struct{ embedded } `json:"b"`
	}](); err != nil {
		t.Errorf("a struct embedded in two fields: %v", err)
	}
}

type selfEmbedded struct {
	*selfEmbedded
	X int
}

type outerEmbedded struct {
	*innerEmbedded
	X int
}

type innerEmbedded struct {
	*outerEmbedded
	Y int
}

// TestSchemaForAcceptsWhatJSONWrites: the schema SchemaFor makes accepts
// what encoding/json writes for a T, nil pointers, slices and maps included.
func TestSchemaForAcceptsWhatJSONWrites(t *testing.T) {
	type item struct {
		P    *int             `json:"p"`
		S    []string         `json:"s"`
		M    map[string]int   `json:"m"`
		B    []byte           `json:"b"`
		Addr netip.Addr       `json:"addr"`
		Next *struct{ N int } `json:"next"`
	}
	raw, err := SchemaFor[item]()
	if err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("s.json", doc); err != nil {
		t.Fatal(err)
	}
	s, err := c.Compile("s.json")
	if err != nil {
		t.Fatal(err)
	}
	one := 1
	for _, v := range []item{{}, {P: &one, S: []string{"a"}, M: map[string]int{"a": 1}, B: []byte("x"), Addr: netip.MustParseAddr("10.0.0.1"), Next: &struct{ N int }{2}}} {
		b, _ := json.Marshal(v)
		inst, _ := jsonschema.UnmarshalJSON(bytes.NewReader(b))
		if err := s.Validate(inst); err != nil {
			t.Errorf("SchemaFor's schema refuses %s: %v", b, err)
		}
	}
}

func TestDecodeStructured(t *testing.T) {
	now := time.Now()
	yes, no := true, false
	schema := json.RawMessage(`{"type":"object"}`)
	type out struct {
		N int `json:"n"`
	}
	got, err := DecodeStructured[out](&SessionMessage{OutputSchema: schema, CompletedAt: &now, Success: &yes, StructuredOutput: json.RawMessage(`{"n":4}`)})
	if err != nil || got.N != 4 {
		t.Errorf("DecodeStructured = %+v, %v; want n 4", got, err)
	}
	if _, err := DecodeStructured[out](&SessionMessage{CompletedAt: &now, Success: &yes}); !errors.Is(err, ErrNotStructured) {
		t.Errorf("unstructured = %v, want ErrNotStructured", err)
	}
	if _, err := DecodeStructured[out](&SessionMessage{OutputSchema: schema}); !errors.Is(err, ErrTurnNotCompleted) {
		t.Errorf("open turn = %v, want ErrTurnNotCompleted", err)
	}
	var tf *TurnFailedError
	_, err = DecodeStructured[out](&SessionMessage{OutputSchema: schema, CompletedAt: &now, Success: &no,
		Failure: FailureStructuredOutputRetries, Error: "gave up"})
	if !errors.As(err, &tf) || tf.Failure != FailureStructuredOutputRetries || tf.Reason != "gave up" {
		t.Errorf("failed turn = %v, want a TurnFailedError", err)
	}
	if _, err := DecodeStructured[out](&SessionMessage{OutputSchema: schema, CompletedAt: &now, Success: &yes,
		StructuredOutput: json.RawMessage(`{"n":"four"}`)}); err == nil {
		t.Error("a value that does not decode = no error")
	}
	if _, err := DecodeStructured[out](nil); err == nil {
		t.Error("nil message = no error")
	}
	// A reply of JSON null, which a message reads as nil, decodes as null
	// (review NIT1).
	for _, v := range []json.RawMessage{nil, json.RawMessage("null")} {
		p, err := DecodeStructured[*out](&SessionMessage{OutputSchema: schema, CompletedAt: &now, Success: &yes, StructuredOutput: v})
		if err != nil || p != nil {
			t.Errorf("a null reply (%q) = %v, %v; want nil, nil", v, p, err)
		}
	}
}

// TestSendCarriesTheOutputSchema: SendMessage puts the schema in the body
// as output_schema, to an existing session and to a new one; with none,
// the body has no output_schema key at all. A message's null schema and
// value decode as nil. A map[string]any is sent as the schema it holds
// (IMM-2198).
func TestSendCarriesTheOutputSchema(t *testing.T) {
	var bodies []map[string]json.RawMessage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m map[string]json.RawMessage
		_ = json.Unmarshal(b, &m)
		bodies = append(bodies, m)
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/messages") {
			_, _ = io.WriteString(w, `{"message":{"n":2,"prompt_id":"p","output_schema":null,"structured_output":null,"error":"","failure":""}}`)
			return
		}
		_, _ = io.WriteString(w, `{"session":{"id":"c"},"message":{"n":1,"prompt_id":"conv-c-1"}}`)
	}))
	defer srv.Close()
	c := New(srv.URL, srv.Client())
	ctx := context.Background()
	schema := `{"type":"object"}`

	msg, err := c.SendMessage(ctx, "p", SendMessageRequest{SessionID: "c", Message: "plain"})
	if err != nil {
		t.Fatal(err)
	}
	if msg.Message.OutputSchema != nil || msg.Message.StructuredOutput != nil {
		t.Errorf("null schema and value decoded as %s, %s; want nil", msg.Message.OutputSchema, msg.Message.StructuredOutput)
	}
	for i, req := range []SendMessageRequest{
		{SessionID: "c", Message: "s", OutputSchema: json.RawMessage(schema)},
		{Message: "plain"},
		{Message: "s", Title: "T", OutputSchema: &schema},
		// A struct asks for its type's schema, byte for byte SchemaFor's.
		{SessionID: "c", Message: "s", OutputSchema: answer{}},
		{Message: "m", OutputSchema: map[string]any{"type": "object", "properties": map[string]any{"n": map[string]any{"type": "integer"}}}},
	} {
		if _, err := c.SendMessage(ctx, "p", req); err != nil {
			t.Fatalf("request %d: %v", i+1, err)
		}
	}
	if len(bodies) != 6 {
		t.Fatalf("%d requests, want 6", len(bodies))
	}
	if _, ok := bodies[0]["output_schema"]; ok || string(bodies[0]["message"]) != `"plain"` || len(bodies[0]) != 1 {
		t.Errorf("unstructured body = %v, want only message", bodies[0])
	}
	if string(bodies[1]["output_schema"]) != schema {
		t.Errorf("structured body's output_schema = %s, want %s", bodies[1]["output_schema"], schema)
	}
	if _, ok := bodies[2]["output_schema"]; ok || len(bodies[2]) != 1 {
		t.Errorf("unstructured new-session body = %v, want only message", bodies[2])
	}
	if string(bodies[3]["output_schema"]) != schema || string(bodies[3]["title"]) != `"T"` {
		t.Errorf("structured new-session body = %v", bodies[3])
	}
	if want, _ := SchemaFor[answer](); string(bodies[4]["output_schema"]) != string(want) {
		t.Errorf("struct body's output_schema = %s, want SchemaFor[answer] %s", bodies[4]["output_schema"], want)
	}
	if got, want := string(bodies[5]["output_schema"]), `{"properties":{"n":{"type":"integer"}},"type":"object"}`; got != want {
		t.Errorf("map[string]any body's output_schema = %s, want %s", got, want)
	}

	// A schema that is not JSON, or a plain string, never leaves the
	// client, to an existing session or a new one.
	for _, in := range []any{json.RawMessage("{"), schema} {
		for _, id := range []string{"c", ""} {
			if _, err := c.SendMessage(ctx, "p", SendMessageRequest{SessionID: id, Message: "s", OutputSchema: in}); err == nil {
				t.Errorf("%T %s to session %q was sent", in, in, id)
			}
		}
	}
	if len(bodies) != 6 {
		t.Errorf("%d requests after the refused schemas, want still 6", len(bodies))
	}
}
