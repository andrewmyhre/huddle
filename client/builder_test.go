package client

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// TestBuilderNewSession: every new-session option lands on its field, and
// a message with no output method is unstructured (a nil OutputSchema).
func TestBuilderNewSession(t *testing.T) {
	req, err := NewMessage().WithMessage("hi").WithProvider(&Provider{ID: "Claude", Model: "m"}).
		WithHarness("claude-agent-sdk").WithTitle("T").SingleReply().Build()
	if err != nil {
		t.Fatal(err)
	}
	want := SendMessageRequest{Message: "hi", Provider: &Provider{ID: "Claude", Model: "m"}, Harness: "claude-agent-sdk", Title: "T", SingleReply: true}
	if !reflect.DeepEqual(req, want) {
		t.Errorf("Build = %+v, want %+v", req, want)
	}
}

// TestBuilderForSession: ForSession sets the session id, and the request
// carries nothing else.
func TestBuilderForSession(t *testing.T) {
	req, err := NewMessage().ForSession(testConv).WithMessage("again").Build()
	if err != nil {
		t.Fatal(err)
	}
	if want := (SendMessageRequest{SessionID: testConv, Message: "again"}); !reflect.DeepEqual(req, want) {
		t.Errorf("Build = %+v, want %+v", req, want)
	}
}

// TestBuilderOutputs: each output method gives the schema it should, as
// json.RawMessage: WithOutputType from the Go type, a map[string]any
// included; WithOutputSchema and WithOutputJSONSchema the text, trimmed;
// WithOutputSchemaMap the map, encoded.
func TestBuilderOutputs(t *testing.T) {
	answerSchema, _ := SchemaFor[answer]()
	anyMapSchema, _ := SchemaFor[map[string]any]()
	for name, c := range map[string]struct {
		b    *MessageBuilder
		want string
	}{
		"WithOutputType":                {NewMessage().WithOutputType(answer{}), string(answerSchema)},
		"WithOutputType nil pointer":    {NewMessage().WithOutputType((*answer)(nil)), string(answerSchema)},
		"WithOutputType map[string]any": {NewMessage().WithOutputType(map[string]any{"type": "string"}), string(anyMapSchema)},
		"WithOutputSchema":              {NewMessage().WithOutputSchema(` {"type":"object"} `), `{"type":"object"}`},
		"WithOutputJSONSchema":          {NewMessage().WithOutputJSONSchema(json.RawMessage(`{"type":"object"}`)), `{"type":"object"}`},
		"WithOutputSchemaMap":           {NewMessage().WithOutputSchemaMap(map[string]any{"type": "object", "required": []string{"n"}}), `{"required":["n"],"type":"object"}`},
	} {
		req, err := c.b.WithMessage("m").Build()
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		raw, ok := req.OutputSchema.(json.RawMessage)
		if !ok || string(raw) != c.want {
			t.Errorf("%s: OutputSchema = %T %v, want json.RawMessage %s", name, req.OutputSchema, req.OutputSchema, c.want)
			continue
		}
		// What SendMessage then sends is the same schema.
		if got, err := resolveOutputSchema(req.OutputSchema); err != nil || string(got) != c.want {
			t.Errorf("%s: SendMessage would send %s, %v", name, got, err)
		}
	}
}

// TestBuilderRefusals: Build refuses each bad request with its own error,
// and an output method's error names the method.
func TestBuilderRefusals(t *testing.T) {
	is := func(want error) func(error) bool { return func(err error) bool { return errors.Is(err, want) } }
	says := func(s string) func(error) bool {
		return func(err error) bool { return err != nil && strings.Contains(err.Error(), s) }
	}
	for name, c := range map[string]struct {
		b  *MessageBuilder
		ok func(error) bool
	}{
		"no message":                {NewMessage(), is(ErrEmptyMessage)},
		"blank message":             {NewMessage().WithMessage(" \n"), is(ErrEmptyMessage)},
		"empty session id":          {NewMessage().WithMessage("m").ForSession(""), is(ErrEmptySessionID)},
		"blank session id":          {NewMessage().WithMessage("m").ForSession(" "), is(ErrEmptySessionID)},
		"session and provider":      {NewMessage().WithMessage("m").ForSession("s").WithProvider(&Provider{ID: "p"}), is(ErrNewSessionOnly)},
		"session and model":         {NewMessage().WithMessage("m").ForSession("s").WithProvider(&Provider{Model: "m"}), is(ErrNewSessionOnly)},
		"session and harness":       {NewMessage().WithMessage("m").ForSession("s").WithHarness("h"), is(ErrNewSessionOnly)},
		"session and title":         {NewMessage().WithMessage("m").ForSession("s").WithTitle("t"), is(ErrNewSessionOnly)},
		"session and single reply":  {NewMessage().WithMessage("m").ForSession("s").SingleReply(), is(ErrNewSessionOnly)},
		"single reply then session": {NewMessage().WithMessage("m").SingleReply().ForSession("s"), is(ErrNewSessionOnly)},
		"type and schema":           {NewMessage().WithMessage("m").WithOutputType(answer{}).WithOutputSchema(`{}`), is(ErrOutputConflict)},
		"schema and json":           {NewMessage().WithMessage("m").WithOutputSchema(`{}`).WithOutputJSONSchema(json.RawMessage(`{}`)), is(ErrOutputConflict)},
		"json and map":              {NewMessage().WithMessage("m").WithOutputJSONSchema(json.RawMessage(`{}`)).WithOutputSchemaMap(map[string]any{}), is(ErrOutputConflict)},
		"the same one twice":        {NewMessage().WithMessage("m").WithOutputType(answer{}).WithOutputType(answer{}), is(ErrOutputConflict)},
		"a bad one then a good one": {NewMessage().WithMessage("m").WithOutputSchema(`[1]`).WithOutputType(answer{}), is(ErrOutputConflict)},
		"a type SchemaFor refuses":  {NewMessage().WithMessage("m").WithOutputType([]int{}), says("WithOutputType: SchemaFor")},
		"nil type":                  {NewMessage().WithMessage("m").WithOutputType(nil), says("WithOutputType: nil")},
		"schema text not an object": {NewMessage().WithMessage("m").WithOutputSchema(`[1]`), says("WithOutputSchema: output schema is not a JSON object")},
		"schema text not JSON":      {NewMessage().WithMessage("m").WithOutputSchema(`{`), says("WithOutputSchema: output schema is not valid JSON")},
		"empty schema text":         {NewMessage().WithMessage("m").WithOutputSchema(""), says("WithOutputSchema: the schema is empty or null")},
		"null json schema":          {NewMessage().WithMessage("m").WithOutputJSONSchema(json.RawMessage("null")), says("WithOutputJSONSchema: the schema is empty or null")},
		"nil map":                   {NewMessage().WithMessage("m").WithOutputSchemaMap(nil), says("WithOutputSchemaMap: the map is nil")},
		"unencodable map":           {NewMessage().WithMessage("m").WithOutputSchemaMap(map[string]any{"c": make(chan int)}), says("WithOutputSchemaMap: encode")},
	} {
		req, err := c.b.Build()
		if !c.ok(err) {
			t.Errorf("%s: Build err = %v", name, err)
		}
		if !reflect.DeepEqual(req, SendMessageRequest{}) {
			t.Errorf("%s: Build answered %+v with its error, want the zero request", name, req)
		}
	}
}
