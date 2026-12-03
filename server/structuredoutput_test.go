package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/andrewmyhre/huddle/client"
	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// IMM-2191: a message's output schema, and the structured result of its
// turn.

const testSchema = `{"type":"object","properties":{"n":{"type":"integer"}},"required":["n"],"additionalProperties":false}`

// TestParseOutputSchema: absent and null are unstructured; a JSON object
// that compiles is accepted and compacted; everything else is refused with
// a reason.
func TestParseOutputSchema(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"", "null", "  null  "} {
		if s, err := parseOutputSchema(json.RawMessage(raw)); s != nil || err != nil {
			t.Errorf("parseOutputSchema(%q) = %v, %v; want nil, nil", raw, s, err)
		}
	}
	if s, err := parseOutputSchema(nil); s != nil || err != nil {
		t.Errorf("parseOutputSchema(nil) = %v, %v; want nil, nil", s, err)
	}

	s, err := parseOutputSchema(json.RawMessage("{ \"type\" : \"object\",\n \"properties\": {\"n\": {\"type\": \"integer\"}}, \"required\": [\"n\"], \"additionalProperties\": false }"))
	if err != nil {
		t.Fatalf("a valid schema: %v", err)
	}
	if string(s.raw) != testSchema {
		t.Errorf("raw = %s, want compacted %s", s.raw, testSchema)
	}
	if got, _ := protojson.Marshal(s.message); !strings.Contains(string(got), `"required"`) {
		t.Errorf("message = %s, want the schema", got)
	}
	if s.weight != 3 {
		t.Errorf("weight = %d, want 3 (root, its property, one required name; additionalProperties false is no subschema)", s.weight)
	}

	// Self references and another built-in draft are fine.
	for _, ok := range []string{
		`{}`,
		`{"$defs":{"n":{"type":"integer"}},"type":"object","properties":{"n":{"$ref":"#/$defs/n"}}}`,
		`{"$schema":"http://json-schema.org/draft-07/schema#","type":"object"}`,
	} {
		if _, err := parseOutputSchema(json.RawMessage(ok)); err != nil {
			t.Errorf("parseOutputSchema(%s) = %v, want nil", ok, err)
		}
	}

	deep := strings.Repeat(`{"items":`, maxOutputSchemaDepth) + `{}` + strings.Repeat(`}`, maxOutputSchemaDepth)
	atLimit := strings.Repeat(`{"items":`, maxOutputSchemaDepth-1) + `{}` + strings.Repeat(`}`, maxOutputSchemaDepth-1)
	if _, err := parseOutputSchema(json.RawMessage(atLimit)); err != nil {
		t.Errorf("a schema exactly %d levels deep: %v", maxOutputSchemaDepth, err)
	}
	big := `{"description":"` + strings.Repeat("x", maxOutputSchemaBytes) + `"}`
	justFits := `{"description":"` + strings.Repeat("x", maxOutputSchemaBytes-len(`{"description":""}`)) + `"}`
	if _, err := parseOutputSchema(json.RawMessage(justFits)); err != nil {
		t.Errorf("a schema of exactly %d bytes: %v", len(justFits), err)
	}
	for _, c := range []struct{ name, raw, want string }{
		{"an array", `[{"type":"object"}]`, "must be a JSON object"},
		{"a string", `"{\"type\":\"object\"}"`, "must be a JSON object"},
		{"a boolean schema", `true`, "must be a JSON object"},
		{"a number", `5`, "must be a JSON object"},
		{"not JSON", `{"type":`, "not valid JSON"},
		{"two values", `{} {}`, "not valid JSON"},
		{"too deep", deep, "nests deeper than 32 levels"},
		{"too large", big, "at most 65536 are allowed"},
		{"a type that is not one", `{"type":"objekt"}`, "does not compile as JSON Schema"},
		{"a type of the wrong kind", `{"type":5}`, "does not compile as JSON Schema"},
		{"a bad pattern", `{"type":"string","pattern":"("}`, "does not compile as JSON Schema"},
		{"a dangling self reference", `{"$ref":"#/$defs/missing"}`, "does not compile as JSON Schema"},
	} {
		_, err := parseOutputSchema(json.RawMessage(c.raw))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want one containing %q", c.name, err, c.want)
		}
	}
}

// exponentialSchema is the review's schema (PR #102, B1): $defs a0..an,
// each applying the next twice, so checking a value against a0 doubles per
// level. n = 22 took 23s to validate before the caps.
func exponentialSchema(n int) string {
	var defs []string
	for i := 0; i < n; i++ {
		defs = append(defs, fmt.Sprintf(`"a%d":{"allOf":[{"$ref":"#/$defs/a%d"},{"$ref":"#/$defs/a%d"}]}`, i, i+1, i+1))
	}
	defs = append(defs, fmt.Sprintf(`"a%d":{"type":"integer"}`, n))
	return `{"$ref":"#/$defs/a0","$defs":{` + strings.Join(defs, ",") + `}}`
}

// TestOutputSchemaCaps: what checking a value could cost is bounded when
// the schema is submitted, each cap with its own message, and a schema
// exactly at a cap is accepted.
func TestOutputSchemaCaps(t *testing.T) {
	t.Parallel()
	// alts is a schema whose anyOf has n branches: weight n+1.
	alts := func(n int) string {
		return `{"anyOf":[` + strings.TrimSuffix(strings.Repeat(`{"type":"string"},`, n), ",") + `]}`
	}
	patterns := func(n int, p string) string {
		var all []string
		for i := 0; i < n; i++ {
			all = append(all, `{"pattern":`+strconv.Quote(p)+`}`)
		}
		return `{"allOf":[` + strings.Join(all, ",") + `]}`
	}
	long := strings.Repeat("a", maxPatternBytes)
	for _, ok := range []string{
		alts(maxOutputSchemaWeight - 1),
		exponentialSchema(9), // weight 2046: a_i weighs 1 + 2*(1 + a_{i+1})
		patterns(maxOutputSchemaPatterns, "a"),
		`{"pattern":` + strconv.Quote(long) + `}`,
		`{"pattern":"a{510}"}`, // 512 instructions compiled
		`{"properties":{"pattern":{"type":"string"},"$dynamicRef":{}}}`,
		`{"$defs":{"leaf":{"type":"integer"}},"properties":{"a":{"$ref":"#/$defs/leaf"},"b":{"$ref":"#/$defs/leaf"}}}`,
	} {
		if _, err := parseOutputSchema(json.RawMessage(ok)); err != nil {
			t.Errorf("parseOutputSchema(%.80s) = %v, want nil", ok, err)
		}
	}
	names := make([]string, maxOutputSchemaWeight)
	for i := range names {
		names[i] = strconv.Quote("p" + strconv.Itoa(i))
	}
	required := `{"required":[` + strings.Join(names, ",") + `]}`
	enum := `{"enum":[` + strings.Join(names, ",") + `]}`
	for _, c := range []struct{ name, raw, want string }{
		{"the review's exponential schema", exponentialSchema(20), "weighs more than 2048"},
		// The walk stops at the first schema over the cap, so depth costs
		// nothing: 200 levels would be 2^200 expanded subschemas.
		{"a much deeper exponential schema", exponentialSchema(200), "weighs more than 2048"},
		{"one subschema too many", alts(maxOutputSchemaWeight), "weighs more than 2048"},
		{"enum values weigh", enum, "weighs more than 2048"},
		{"required names weigh", required, "weighs more than 2048"},
		{"recursion", `{"properties":{"c":{"$ref":"#"}}}`, "may not refer to itself"},
		{"recursion through contentSchema", `{"contentMediaType":"application/json","contentSchema":{"$ref":"#"}}`, "may not refer to itself"},
		{"recursion through $defs", `{"$defs":{"a":{"items":{"$ref":"#/$defs/b"}},"b":{"items":{"$ref":"#/$defs/a"}}},"$ref":"#/$defs/a"}`, "may not refer to itself"},
		{"a dynamic reference", `{"$dynamicAnchor":"x","items":{"$dynamicRef":"#x"}}`, "$dynamicRef"},
		{"a recursive reference", `{"$schema":"https://json-schema.org/draft/2019-09/schema","$recursiveAnchor":true,"items":{"$recursiveRef":"#"}}`, "$recursiveRef"},
		{"too many patterns", patterns(maxOutputSchemaPatterns+1, "a"), "more than 32 regular expressions"},
		{"too many patternProperties", `{"patternProperties":{"a":{}},"allOf":[` + strings.TrimSuffix(strings.Repeat(`{"pattern":"b"},`, maxOutputSchemaPatterns), ",") + `]}`, "more than 32 regular expressions"},
		{"a long pattern", `{"pattern":` + strconv.Quote(long+"a") + `}`, "regular expression of 257 bytes"},
		{"a long patternProperties key", `{"patternProperties":{` + strconv.Quote(long+"a") + `:{}}}`, "regular expression of 257 bytes"},
		{"a pattern that compiles large", `{"pattern":"a{511}"}`, "513 instructions"},
		{"a NUL in a string", `{"description":"a\u0000b"}`, "NUL character"},
		{"a NUL in a key", `{"properties":{"a\u0000":{}}}`, "NUL character"},
	} {
		start := time.Now()
		_, err := parseOutputSchema(json.RawMessage(c.raw))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want one containing %q", c.name, err, c.want)
		}
		// Not a tight bound: refusing without expanding is pinned by the
		// deterministic visit count in TestSchemaWeightStopsEarly, and this
		// only has to tell a walk that stopped from one that never would
		// (2^200). One second was missed 4 times in a -race -count=3 run on a
		// loaded node (IMM-2544).
		if d := time.Since(start); d > 30*time.Second {
			t.Errorf("%s: took %v to refuse", c.name, d)
		}
	}
	// A backslash before u0000 is not a NUL.
	if _, err := parseOutputSchema(json.RawMessage(`{"description":"\\u0000"}`)); err != nil {
		t.Errorf("an escaped backslash: %v", err)
	}
}

// TestSchemaWeightStopsEarly: a schema that repeats a $ref to a heavy
// definition thousands of times is refused after a walk of about the cap,
// not one of every reference (review round 3, B1: 2500 references to a
// definition of weight 2045 walked millions of schemas, 1.46s and 919 MB).
func TestSchemaWeightStopsEarly(t *testing.T) {
	// Serial: sets the package hook weighVisited.
	heavy := `{"anyOf":[` + strings.TrimSuffix(strings.Repeat(`{},`, maxOutputSchemaWeight-4), ",") + `]}`
	refs := strings.TrimSuffix(strings.Repeat(`{"$ref":"#/$defs/d"},`, 2500), ",")
	probe := `{"$defs":{"d":` + heavy + `},"allOf":[` + refs + `]}`
	if len(probe) > maxOutputSchemaBytes {
		t.Fatalf("probe is %d bytes, over the size cap", len(probe))
	}
	visits := 0
	weighVisited = func() { visits++ }
	defer func() { weighVisited = nil }()
	_, err := parseOutputSchema(json.RawMessage(probe))
	if err == nil || !strings.Contains(err.Error(), "weighs more than 2048") {
		t.Fatalf("err = %v, want the weight refusal", err)
	}
	if visits > 3*maxOutputSchemaWeight {
		t.Errorf("the walk visited %d schemas, want at most %d", visits, 3*maxOutputSchemaWeight)
	}
}

// TestCheckOutputSchemaSlots: at most maxSchemaCompiles schemas are
// checked at once; another waits for a slot, or for its request to end,
// and an absent schema needs none.
func TestCheckOutputSchemaSlots(t *testing.T) {
	// Serial: fills and counts the package-level schemaCompileSlots, which
	// every parallel test that creates a session with an output_schema
	// also takes a slot from. Run in parallel it saw their slots in its
	// count ("4 slots taken after the check, want 3", IMM-2544) and could
	// make theirs 503.
	for range maxSchemaCompiles {
		schemaCompileSlots <- struct{}{}
	}
	held := maxSchemaCompiles
	defer func() {
		for ; held > 0; held-- {
			<-schemaCompileSlots
		}
	}()
	short, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	for _, raw := range []string{"", " null "} {
		if s, err := checkOutputSchema(short, json.RawMessage(raw)); s != nil || err != nil {
			t.Fatalf("an absent schema (%q) = %v, %v; want nil, nil without a slot", raw, s, err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := checkOutputSchema(ctx, json.RawMessage(testSchema))
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("a fifth check ran with every slot taken: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("a check whose request ended = %v, want context.Canceled", err)
		}
	case <-time.After(loadFactor * 5 * time.Second):
		t.Fatal("a check whose request ended still waits for a slot")
	}
	// Over HTTP, a request that ends while it waits is a 503.
	ended, endNow := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer endNow()
	api := make(chan error, 1)
	go func() {
		_, err := checkedOutputSchema(ended, json.RawMessage(testSchema))
		api <- err
	}()
	select {
	case err := <-api:
		var se huma.StatusError
		if !errors.As(err, &se) || se.GetStatus() != http.StatusServiceUnavailable {
			t.Fatalf("checkedOutputSchema with every slot taken = %v, want a 503", err)
		}
	case <-time.After(loadFactor * 5 * time.Second):
		t.Fatal("checkedOutputSchema waited past its request's end")
	}

	go func() {
		s, err := checkOutputSchema(context.Background(), json.RawMessage(testSchema))
		if err == nil && s == nil {
			err = errors.New("no schema")
		}
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("a fifth check ran with every slot taken: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	<-schemaCompileSlots
	held--
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(loadFactor * 5 * time.Second):
		t.Fatal("the check did not run once a slot was free")
	}
	// The check gave its slot back.
	if n := len(schemaCompileSlots); n != held {
		t.Errorf("%d slots taken after the check, want %d", n, held)
	}
}

// TestSchemaWeight: each subschema counts once for every place a $ref
// uses it, with enum values and required names added, whatever keyword
// reaches it.
func TestSchemaWeight(t *testing.T) {
	t.Parallel()
	const draft7 = `"$schema":"http://json-schema.org/draft-07/schema#",`
	for _, c := range []struct {
		name, raw string
		want      int
	}{
		{"one schema", `{"type":"integer"}`, 1},
		{"single-value keywords", `{"not":{},"if":{},"then":{},"else":{},"allOf":[{}],"anyOf":[{}],"oneOf":[{}],"prefixItems":[{}],"properties":{"a":{}},"dependentSchemas":{"a":{}}}`, 11},
		{"every-element keywords", `{"propertyNames":{},"unevaluatedProperties":{},"contains":{},"items":{},"unevaluatedItems":{},"additionalProperties":{},"patternProperties":{"x":{}}}`, 8},
		{"content schema", `{"contentMediaType":"application/json","contentSchema":{}}`, 2},
		{"nested", `{"properties":{"a":{"items":{"type":"integer"}}}}`, 3},
		{"a $ref counts its target each time", `{"$defs":{"l":{"anyOf":[{},{}]}},"properties":{"a":{"$ref":"#/$defs/l"},"b":{"$ref":"#/$defs/l"}}}`, 9},
		{"an anchorless $dynamicRef is a $ref", `{"$defs":{"l":{}},"items":{"$dynamicRef":"#/$defs/l"}}`, 3},
		{"draft-07 tuple items and additionalItems", `{` + draft7 + `"items":[{},{}],"additionalItems":{}}`, 4},
		// A list of names is draft-07's dependentRequired, and weighs the same.
		{"draft-07 dependencies", `{` + draft7 + `"dependencies":{"a":{},"b":["c","d"]}}`, 4},
		{"enum, required and dependentRequired", `{"enum":[1,2,3],"required":["a","b"],"dependentRequired":{"a":["b","c"]}}`, 8},
	} {
		s, err := parseOutputSchema(json.RawMessage(c.raw))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if s.weight != c.want {
			t.Errorf("%s: weight = %d, want %d", c.name, s.weight, c.want)
		}
	}
}

// TestOutputSchemaLoadsNothing: a reference outside the schema is refused,
// whatever its scheme, and the server never reads a file or fetches a URL
// for it. The httptest server proves no request was made.
func TestOutputSchemaLoadsNothing(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"type":"object"}`))
	}))
	defer srv.Close()
	for _, raw := range []string{
		fmt.Sprintf(`{"$ref":%q}`, srv.URL+"/schema.json"),
		fmt.Sprintf(`{"type":"object","properties":{"a":{"$ref":%q}}}`, srv.URL+"/a.json#/x"),
		fmt.Sprintf(`{"$schema":%q,"type":"object"}`, srv.URL+"/meta.json"),
		fmt.Sprintf(`{"$id":%q,"$ref":"other.json"}`, srv.URL+"/root.json"),
		fmt.Sprintf(`{"$dynamicRef":%q}`, srv.URL+"/d.json"),
		`{"$ref":"file:///etc/passwd"}`,
		`{"$ref":"/etc/hostname"}`,
		`{"$ref":"other.json"}`,
		`{"allOf":[{"$ref":"urn:example:thing"}]}`,
	} {
		_, err := parseOutputSchema(json.RawMessage(raw))
		if !errors.Is(err, errSchemaLoad) {
			t.Errorf("parseOutputSchema(%s) = %v, want errSchemaLoad", raw, err)
		}
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("the schema server was asked %d times, want never", n)
	}
}

func structuredValue(t *testing.T, raw string) *structpb.Value {
	t.Helper()
	v := &structpb.Value{}
	if err := protojson.Unmarshal([]byte(raw), v); err != nil {
		t.Fatal(err)
	}
	return v
}

// TestSettleStructuredTurn covers every branch of settleStructuredTurn, and
// that the harness's own TurnCompleted is never modified.
func TestSettleStructuredTurn(t *testing.T) {
	t.Parallel()
	schema, err := parseOutputSchema(json.RawMessage(testSchema))
	if err != nil {
		t.Fatal(err)
	}
	invalid := harnessv1.TurnFailure_TURN_FAILURE_STRUCTURED_OUTPUT_INVALID
	retries := harnessv1.TurnFailure_TURN_FAILURE_STRUCTURED_OUTPUT_RETRIES
	none := harnessv1.TurnFailure_TURN_FAILURE_UNSPECIFIED
	hugeValue := `{"n":1,"pad":"` + strings.Repeat("x", maxStructuredOutputBytes) + `"}`
	// atCap is exactly maxStructuredOutputBytes as compact JSON.
	atCap := `{"pad":"` + strings.Repeat("x", maxStructuredOutputBytes-len(`{"pad":""}`)) + `"}`
	overCap := `{"pad":"` + strings.Repeat("x", maxStructuredOutputBytes+1-len(`{"pad":""}`)) + `"}`
	for _, c := range []struct {
		name     string
		schema   *outputSchema
		in       *harnessv1.TurnCompleted
		capable  bool
		same     bool // the harness's own message is kept
		success  bool
		failure  harnessv1.TurnFailure
		errWant  string // a substring of the error; "" for exactly the input's
		value    string // the structured value; "" for none
		keepsOut bool   // the stored event still carries a value
	}{
		{name: "unstructured, as before", in: &harnessv1.TurnCompleted{PromptId: "p", Success: true},
			same: true, success: true},
		{name: "unstructured failure, as before", in: &harnessv1.TurnCompleted{PromptId: "p", Error: "boom"},
			same: true, failure: none},
		{name: "unstructured turn drops a value", in: &harnessv1.TurnCompleted{PromptId: "p", Success: true, StructuredOutput: structuredValue(t, `{"n":1}`)},
			success: true},
		{name: "unstructured turn drops a structured failure", in: &harnessv1.TurnCompleted{PromptId: "p", Error: "x", Failure: retries},
			failure: none},
		{name: "structured success", schema: schema, capable: true,
			in:   &harnessv1.TurnCompleted{PromptId: "p", Success: true, StructuredOutput: structuredValue(t, `{ "n" : 3 }`)},
			same: true, success: true, value: `{"n":3}`, keepsOut: true},
		{name: "structured, the SDK gave up", schema: schema, capable: true,
			in:   &harnessv1.TurnCompleted{PromptId: "p", Error: "error_max_structured_output_retries", Failure: retries},
			same: true, failure: retries},
		{name: "structured failure drops a value", schema: schema, capable: true,
			in:      &harnessv1.TurnCompleted{PromptId: "p", Error: "boom", StructuredOutput: structuredValue(t, `{"n":3}`)},
			failure: none},
		{name: "structured, no value", schema: schema, capable: true,
			in:      &harnessv1.TurnCompleted{PromptId: "p", Success: true},
			failure: invalid, errWant: "the harness gave none"},
		{name: "structured, a harness without the capability", schema: schema,
			in:      &harnessv1.TurnCompleted{PromptId: "p", Success: true},
			failure: invalid, errWant: "did not advertise structured_output"},
		{name: "structured, too large", schema: schema, capable: true,
			in:      &harnessv1.TurnCompleted{PromptId: "p", Success: true, StructuredOutput: structuredValue(t, hugeValue)},
			failure: invalid, errWant: "at most 262144 are allowed"},
		// Huddle does not run the schema against the value: the harness's
		// SDK holds the reply to it (the design change after review round
		// 2). So a value that does not match is carried as it is.
		{name: "structured, a value the schema would refuse", schema: schema, capable: true,
			in:   &harnessv1.TurnCompleted{PromptId: "p", Success: true, StructuredOutput: structuredValue(t, `{"n":"three"}`)},
			same: true, success: true, value: `{"n":"three"}`, keepsOut: true},
		{name: "structured, a null value", schema: schema, capable: true,
			in:   &harnessv1.TurnCompleted{PromptId: "p", Success: true, StructuredOutput: structuredValue(t, `null`)},
			same: true, success: true, value: `null`, keepsOut: true},
		{name: "structured, exactly the size cap", schema: schema, capable: true,
			in:   &harnessv1.TurnCompleted{PromptId: "p", Success: true, StructuredOutput: structuredValue(t, atCap)},
			same: true, success: true, value: atCap, keepsOut: true},
		{name: "structured, one byte over the size cap", schema: schema, capable: true,
			in:      &harnessv1.TurnCompleted{PromptId: "p", Success: true, StructuredOutput: structuredValue(t, overCap)},
			failure: invalid, errWant: "at most 262144 are allowed"},
		{name: "structured, a NUL in a key", schema: schema, capable: true,
			in:      &harnessv1.TurnCompleted{PromptId: "p", Success: true, StructuredOutput: structuredValue(t, `{"a\u0000":1}`)},
			failure: invalid, errWant: "NUL character"},
		{name: "structured, a NUL in an object's value", schema: schema, capable: true,
			in:      &harnessv1.TurnCompleted{PromptId: "p", Success: true, StructuredOutput: structuredValue(t, `{"a":{"b":"x\u0000"}}`)},
			failure: invalid, errWant: "NUL character"},
		{name: "structured, a NUL deep in a list", schema: schema, capable: true,
			in:      &harnessv1.TurnCompleted{PromptId: "p", Success: true, StructuredOutput: structuredValue(t, `{"a":[1,["x\u0000"]]}`)},
			failure: invalid, errWant: "NUL character"},
		{name: "a NUL in the error", schema: schema, capable: true,
			in:      &harnessv1.TurnCompleted{PromptId: "p", Error: "gave\x00up", Failure: retries},
			failure: retries, errWant: "gaveup"},
		// The harness says a reply is invalid when it does not match the
		// schema's patterns, which it checks after the SDK (IMM-2195).
		{name: "structured, the harness found a pattern mismatch", schema: schema, capable: true,
			in:   &harnessv1.TurnCompleted{PromptId: "p", Error: "does not match", Failure: invalid},
			same: true, failure: invalid},
		{name: "structured, invalid with a value drops the value", schema: schema, capable: true,
			in:      &harnessv1.TurnCompleted{PromptId: "p", Error: "does not match", Failure: invalid, StructuredOutput: structuredValue(t, `{"n":3}`)},
			failure: invalid},
		{name: "unstructured turn drops invalid", in: &harnessv1.TurnCompleted{PromptId: "p", Error: "x", Failure: invalid},
			failure: none},
		{name: "structured, an unknown failure", schema: schema, capable: true,
			in:      &harnessv1.TurnCompleted{PromptId: "p", Error: "x", Failure: harnessv1.TurnFailure(99)},
			failure: none},
		{name: "structured success clears a failure", schema: schema, capable: true,
			in:      &harnessv1.TurnCompleted{PromptId: "p", Success: true, Failure: retries, StructuredOutput: structuredValue(t, `{"n":3}`)},
			success: true, value: `{"n":3}`, keepsOut: true},
		{name: "unstructured success clears a failure", in: &harnessv1.TurnCompleted{PromptId: "p", Success: true, Failure: invalid},
			success: true},
		{name: "structured, a NUL", schema: schema, capable: true,
			in:      &harnessv1.TurnCompleted{PromptId: "p", Success: true, StructuredOutput: structuredValue(t, `{"n":1,"s":"a\u0000b"}`)},
			failure: invalid, errWant: "NUL character"},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := proto.Clone(c.in)
			got := settleStructuredTurn(c.schema, c.in, c.capable)
			if !proto.Equal(c.in, before) {
				t.Fatal("the harness's TurnCompleted was modified")
			}
			if (got.tc == c.in) != c.same {
				t.Errorf("kept the harness's message = %v, want %v", got.tc == c.in, c.same)
			}
			if got.tc.GetSuccess() != c.success || got.tc.GetFailure() != c.failure {
				t.Errorf("success %v failure %v, want %v %v", got.tc.GetSuccess(), got.tc.GetFailure(), c.success, c.failure)
			}
			if c.errWant == "" && got.tc.GetError() != c.in.GetError() {
				t.Errorf("error = %q, want the harness's %q", got.tc.GetError(), c.in.GetError())
			}
			if c.errWant != "" && !strings.Contains(got.tc.GetError(), c.errWant) {
				t.Errorf("error = %q, want one containing %q", got.tc.GetError(), c.errWant)
			}
			if string(got.structured) != c.value {
				t.Errorf("structured = %s, want %s", got.structured, c.value)
			}
			if (got.tc.GetStructuredOutput() != nil) != c.keepsOut {
				t.Errorf("event value kept = %v, want %v", got.tc.GetStructuredOutput() != nil, c.keepsOut)
			}
			if c.errWant != "" && len(got.tc.GetError()) > maxStructuredReason {
				t.Errorf("reason is %d bytes, want it bounded", len(got.tc.GetError()))
			}
		})
	}
}

// structuredAnswer scripts a harness that answers each prompt with
// TurnStarted and the TurnCompleted complete builds.
func structuredAnswer(plan *sessionPlan, complete func(promptID string) *harnessv1.TurnCompleted) func(*fakeLabSession, string) {
	return func(s *fakeLabSession, promptID string) {
		turn := "turn-" + promptID[strings.LastIndex(promptID, "-")+1:]
		tc := complete(promptID)
		tc.TurnId, tc.PromptId = turn, promptID
		s.send(agentEvent("main", plan.next(), &harnessv1.TurnStarted{TurnId: turn, PromptId: promptID}),
			agentEvent("main", plan.next(), tc))
	}
}

// startStructured starts a session on rig whose first message carries
// schema.
func startStructured(t *testing.T, rig *convRig, first, schema string) *sessionRun {
	t.Helper()
	var s *outputSchema
	if schema != "" {
		var err error
		if s, err = parseOutputSchema(json.RawMessage(schema)); err != nil {
			t.Fatal(err)
		}
	}
	return startWithSchema(t, rig, first, s)
}

// startWithSchema starts a session on rig whose first message carries
// s.
func startWithSchema(t *testing.T, rig *convRig, first string, s *outputSchema) *sessionRun {
	t.Helper()
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	p := labPlan{
		cfg:     LabConfig{Harness: LabHarnessClaude, Model: "claude-test"},
		env:     map[string]string{"ANTHROPIC_API_KEY": convSecret, "HUDDLE_MODEL": "claude-test"},
		secret:  []byte(convSecret),
		harness: LabHarness{Image: "registry.invalid/harness:1", Command: []string{"node", "main.js"}},
	}
	r, err := rig.runner.startSession(sqlc.Session{ID: id, ProjectID: rig.project, Status: SessionRunning, Generation: 1}, p, first, s)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// storedTurnCompleted is the stored turn_completed event's TurnCompleted.
func storedTurnCompleted(t *testing.T, rig *convRig) (*harnessv1.TurnCompleted, string) {
	t.Helper()
	rig.store.mu.Lock()
	defer rig.store.mu.Unlock()
	for _, e := range rig.store.events {
		if e.Kind != "turn_completed" {
			continue
		}
		var m harnessv1.FromHarness
		if err := protojson.Unmarshal(e.Event, &m); err != nil {
			t.Fatal(err)
		}
		return m.GetAgentEvent().GetTurnCompleted(), string(e.Event)
	}
	t.Fatal("no turn_completed event stored")
	return nil, ""
}

// TestSessionStructuredTurn: the runner sends a message's schema to the
// harness, stores it with the message, and stores the turn's structured
// value on the message and on the turn_completed event; a turn that cannot
// give one completes failed with the reason and failure, on the row and the
// event alike, and the session goes idle as for any failed turn. An
// unstructured message is unchanged: no schema sent or stored, and a value
// the harness sends anyway is dropped.
func TestSessionStructuredTurn(t *testing.T) {
	t.Parallel()
	capable := &harnessv1.Capabilities{StructuredOutput: true}
	for _, c := range []struct {
		name     string
		schema   string
		caps     *harnessv1.Capabilities
		complete func() *harnessv1.TurnCompleted
		success  bool
		value    string
		failure  string
		errWant  string
	}{
		{name: "unstructured", caps: capable,
			complete: func() *harnessv1.TurnCompleted {
				return &harnessv1.TurnCompleted{Success: true, StructuredOutput: structuredValue(t, `{"n":1}`)}
			},
			success: true},
		{name: "structured", schema: testSchema, caps: capable,
			complete: func() *harnessv1.TurnCompleted {
				return &harnessv1.TurnCompleted{Success: true, StructuredOutput: structuredValue(t, `{"n":7}`)}
			},
			success: true, value: `{"n":7}`},
		{name: "retries exhausted", schema: testSchema, caps: capable,
			complete: func() *harnessv1.TurnCompleted {
				return &harnessv1.TurnCompleted{Error: "gave up after 3 attempts", Failure: harnessv1.TurnFailure_TURN_FAILURE_STRUCTURED_OUTPUT_RETRIES}
			},
			failure: failureStructuredRetries, errWant: "gave up after 3 attempts"},
		{name: "a harness without the capability", schema: testSchema,
			complete: func() *harnessv1.TurnCompleted { return &harnessv1.TurnCompleted{Success: true} },
			failure:  failureStructuredInvalid, errWant: "did not advertise structured_output"},
		// The Hello's capability is what tells the two reasons apart.
		{name: "a capable harness that gave no value", schema: testSchema, caps: capable,
			complete: func() *harnessv1.TurnCompleted { return &harnessv1.TurnCompleted{Success: true} },
			failure:  failureStructuredInvalid, errWant: "but the harness gave none"},
		// Holding the value to the schema is the harness SDK's job: Huddle
		// carries what it is given.
		{name: "a value the schema would refuse", schema: testSchema, caps: capable,
			complete: func() *harnessv1.TurnCompleted {
				return &harnessv1.TurnCompleted{Success: true, StructuredOutput: structuredValue(t, `{"n":"seven"}`)}
			},
			success: true, value: `{"n":"seven"}`},
		// The harness's pattern check (IMM-2195) fails a turn invalid, on
		// the event as on the row.
		{name: "a harness that found a pattern mismatch", schema: testSchema, caps: capable,
			complete: func() *harnessv1.TurnCompleted {
				return &harnessv1.TurnCompleted{Error: "it said so", Failure: harnessv1.TurnFailure_TURN_FAILURE_STRUCTURED_OUTPUT_INVALID}
			},
			failure: failureStructuredInvalid, errWant: "it said so"},
		// Postgres cannot store a NUL, so the stored error drops it.
		{name: "an error holding a NUL", schema: testSchema, caps: capable,
			complete: func() *harnessv1.TurnCompleted {
				return &harnessv1.TurnCompleted{Error: "gave\x00up", Failure: harnessv1.TurnFailure_TURN_FAILURE_STRUCTURED_OUTPUT_RETRIES}
			},
			failure: failureStructuredRetries, errWant: "gaveup"},
		{name: "a success that carries a failure", schema: testSchema, caps: capable,
			complete: func() *harnessv1.TurnCompleted {
				return &harnessv1.TurnCompleted{Success: true, Failure: harnessv1.TurnFailure_TURN_FAILURE_STRUCTURED_OUTPUT_RETRIES, StructuredOutput: structuredValue(t, `{"n":7}`)}
			},
			success: true, value: `{"n":7}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			plan := &sessionPlan{}
			rig := newConvRig(t, plan)
			rig.launcher.caps = c.caps
			rig.launcher.onPrompt = structuredAnswer(plan, func(string) *harnessv1.TurnCompleted { return c.complete() })
			r := startStructured(t, rig, "count", c.schema)
			rig.waitCompleted(t, 1)

			sess := rig.launcher.all()[0]
			sess.mu.Lock()
			sent := sess.schemas
			sess.mu.Unlock()
			if len(sent) != 1 {
				t.Fatalf("%d prompts sent, want 1", len(sent))
			}
			rig.store.mu.Lock()
			ins, done := rig.store.inserts[0], rig.store.complete[0]
			rig.store.mu.Unlock()
			if c.schema == "" {
				if sent[0] != nil || ins.OutputSchema != nil {
					t.Errorf("unstructured: schema sent %v, stored %s; want neither", sent[0], ins.OutputSchema)
				}
			} else {
				want, _ := parseOutputSchema(json.RawMessage(c.schema))
				if !proto.Equal(sent[0], want.message) {
					t.Errorf("schema sent = %v, want %v", sent[0], want.message)
				}
				if string(ins.OutputSchema) != c.schema {
					t.Errorf("schema stored = %s, want %s", ins.OutputSchema, c.schema)
				}
			}
			if done.Success.Bool != c.success || string(done.StructuredOutput) != c.value || done.Failure != c.failure {
				t.Errorf("stored completion = success %v value %s failure %q; want %v %s %q",
					done.Success.Bool, done.StructuredOutput, done.Failure, c.success, c.value, c.failure)
			}
			if !strings.Contains(done.Error, c.errWant) || (c.errWant == "") != (done.Error == "") {
				t.Errorf("stored error = %q, want %q", done.Error, c.errWant)
			}

			tc, raw := storedTurnCompleted(t, rig)
			if tc.GetSuccess() != c.success {
				t.Errorf("event success = %v, want %v: %s", tc.GetSuccess(), c.success, raw)
			}
			if c.value != "" {
				got, _ := protojson.Marshal(tc.GetStructuredOutput())
				if compactJSON(t, got) != c.value {
					t.Errorf("event structured_output = %s, want %s", got, c.value)
				}
			} else if tc.GetStructuredOutput() != nil {
				t.Errorf("event carries a structured_output it should not: %s", raw)
			}
			if failureName(tc.GetFailure()) != c.failure || (c.failure == "") != (tc.GetFailure() == harnessv1.TurnFailure_TURN_FAILURE_UNSPECIFIED) {
				t.Errorf("event failure = %v, want %q", tc.GetFailure(), c.failure)
			}
			if c.errWant != "" && !strings.Contains(tc.GetError(), c.errWant) {
				t.Errorf("event error = %q, want %q", tc.GetError(), c.errWant)
			}

			// The live read path says the same.
			m := r.liveMessages()[0]
			if string(m.StructuredOutput) != c.value || m.Failure != c.failure || !strings.Contains(m.Error, c.errWant) ||
				(c.schema == "") != (m.OutputSchema == nil) {
				t.Errorf("live message = %+v", m)
			}
			// A failed turn does not fail the session.
			if !r.requestStop() {
				t.Fatal("stop refused")
			}
			waitDone(t, r)
			rig.assertStatuses(t, SessionRunning, SessionIdle, SessionStopped)
		})
	}
}

// TestSessionStructuredScrubbed: the credential is scrubbed from a
// structured value and from a turn's error, on the row, the event and the
// live message alike.
func TestSessionStructuredScrubbed(t *testing.T) {
	t.Parallel()
	const loose = `{"type":"object","properties":{"s":{"type":"string"}}}`
	for _, c := range []struct {
		name     string
		complete *harnessv1.TurnCompleted
	}{
		{"in the value", &harnessv1.TurnCompleted{Success: true, StructuredOutput: structuredValue(t, `{"s":"key `+convSecret+`"}`)}},
		{"in the error", &harnessv1.TurnCompleted{Error: "gave up: key " + convSecret, Failure: harnessv1.TurnFailure_TURN_FAILURE_STRUCTURED_OUTPUT_RETRIES}},
	} {
		t.Run(c.name, func(t *testing.T) {
			plan := &sessionPlan{}
			rig := newConvRig(t, plan)
			rig.launcher.caps = &harnessv1.Capabilities{StructuredOutput: true}
			rig.launcher.onPrompt = structuredAnswer(plan, func(string) *harnessv1.TurnCompleted { return proto.Clone(c.complete).(*harnessv1.TurnCompleted) })
			r := startStructured(t, rig, "count", loose)
			rig.waitCompleted(t, 1)
			rig.store.mu.Lock()
			done := rig.store.complete[0]
			rig.store.mu.Unlock()
			stored := done.Error + string(done.StructuredOutput)
			if strings.Contains(stored, convSecret) || !strings.Contains(stored, labRedacted) {
				t.Errorf("stored completion = %q, want the credential redacted", stored)
			}
			m := r.liveMessages()[0]
			live := m.Error + string(m.StructuredOutput)
			if strings.Contains(live, convSecret) || !strings.Contains(live, labRedacted) {
				t.Errorf("live message = %q, want the credential redacted", live)
			}
			// newConvRig's cleanup checks every stored byte, the event too.
		})
	}
}

// TestSessionInsertFailureSurfaced: a message the API accepted whose
// row cannot be stored is named in the run's summary, not only counted.
func TestSessionInsertFailureSurfaced(t *testing.T) {
	t.Parallel()
	plan := &sessionPlan{}
	rig := newConvRig(t, plan)
	rig.store.insertErr = errors.New("unsupported Unicode escape sequence")
	r := rig.start(t, "hello")
	rig.waitCompleted(t, 1)
	if !r.requestStop() {
		t.Fatal("stop refused")
	}
	waitDone(t, r)
	sum := rig.store.lastSummary(t)
	want := "message 1 was accepted but could not be stored: unsupported Unicode escape sequence"
	found := false
	for _, e := range sum.Errors {
		found = found || e == want
	}
	if !found {
		t.Errorf("summary errors = %q, want %q", sum.Errors, want)
	}
	if !strings.Contains(rig.logs.String(), "an accepted message was not stored") {
		t.Error("no log line for the lost message")
	}
}

// TestSessionAPIStructuredMessage: over HTTP, an output_schema that is
// not a usable JSON Schema is 422 naming body.output_schema, at create and
// on a message alike, and nothing is sent; null is an unstructured message;
// a valid one reaches the harness, and the turn's structured value is on the
// message GET returns and on the turn_completed event the events page
// returns.
func TestSessionAPIStructuredMessage(t *testing.T) {
	t.Parallel()
	plan := &sessionPlan{}
	rig := newConvAPIRig(t, plan)
	rig.launcher.caps = &harnessv1.Capabilities{StructuredOutput: true}
	rig.launcher.onPrompt = structuredAnswer(plan, func(promptID string) *harnessv1.TurnCompleted {
		return &harnessv1.TurnCompleted{Success: true, StructuredOutput: structuredValue(t, `{"n":42}`)}
	})

	body := func(fields map[string]any) string {
		b, _ := json.Marshal(fields)
		return string(b)
	}
	bad := map[string]any{
		"an array":     []any{},
		"a string":     testSchema,
		"no compile":   map[string]any{"type": "objekt"},
		"a remote ref": map[string]any{"$ref": "https://example.invalid/s.json"},
		"a file ref":   map[string]any{"$ref": "file:///etc/passwd"},
		// The review's schema (PR #102, B1), which took 23s to check at 22
		// levels: refused at once, naming the limit.
		"the exponential schema": json.RawMessage(exponentialSchema(20)),
		"a NUL":                  map[string]any{"description": "a\x00b"},
	}
	says := map[string]string{"the exponential schema": "weighs more than 2048", "a NUL": "NUL character"}
	for name, schema := range bad {
		rec := rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), body(map[string]any{
			"provider_id": rig.provider, "model": "claude-test", "message": "x", "output_schema": schema,
		}))
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "body.output_schema") ||
			!strings.Contains(rec.Body.String(), says[name]) {
			t.Errorf("create with %s = %d %s, want 422 naming body.output_schema and %q", name, rec.Code, rec.Body, says[name])
		}
	}
	if n := len(rig.launcher.all()); n != 0 {
		t.Fatalf("%d harnesses launched by refused creates, want none", n)
	}

	// A create with a schema: its first message is structured.
	rec := rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), body(map[string]any{
		"provider_id": rig.provider, "model": "claude-test", "message": "count", "output_schema": json.RawMessage(testSchema),
	}))
	if rec.Code != http.StatusCreated {
		t.Fatalf("structured create = %d: %s", rec.Code, rec.Body)
	}
	var created ConversationCreatedOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &created.Body); err != nil {
		t.Fatal(err)
	}
	id := created.Body.Conversation.ID
	out := rig.waitTurns(t, id, 1)
	m := out.Body.Messages[0]
	if string(m.OutputSchema) != testSchema || string(m.StructuredOutput) != `{"n":42}` || m.Success == nil || !*m.Success {
		t.Fatalf("message 1 = %+v", m)
	}

	for name, schema := range bad {
		rec := rig.do(t, http.MethodPost, convPath(ConversationMessagesPath, rig.project, id), body(map[string]any{"message": "x", "output_schema": schema}))
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "body.output_schema") {
			t.Fatalf("send with %s = %d %s, want 422 naming body.output_schema", name, rec.Code, rec.Body)
		}
	}
	// null: unstructured, so the harness's value is dropped.
	if rec := rig.do(t, http.MethodPost, convPath(ConversationMessagesPath, rig.project, id), `{"message":"plain","output_schema":null}`); rec.Code != http.StatusAccepted {
		t.Fatalf("send with a null schema = %d: %s", rec.Code, rec.Body)
	}
	out = rig.waitTurns(t, id, 2)
	if m := out.Body.Messages[1]; !isNullJSON(m.OutputSchema) || !isNullJSON(m.StructuredOutput) || m.Message != "plain" {
		t.Errorf("unstructured message = %+v, want no schema and no value", m)
	}
	if n := len(out.Body.Messages); n != 2 {
		t.Errorf("%d messages, want 2: the refused sends stored nothing", n)
	}
	sess := rig.launcher.all()[0]
	sess.mu.Lock()
	schemas := append([]*structpb.Struct(nil), sess.schemas...)
	sess.mu.Unlock()
	if len(schemas) != 2 || schemas[0] == nil || schemas[1] != nil {
		t.Errorf("schemas sent = %v, want the create's, then none", schemas)
	}

	// The events page carries the value on the first turn's completion.
	// The events are flushed after the message, so wait for both.
	type eventPage struct {
		Events []struct {
			Kind  string          `json:"kind"`
			Event json.RawMessage `json:"event"`
		} `json:"events"`
	}
	var completions []json.RawMessage
	waitUntil(t, "both turn_completed events stored", func() bool {
		rec := rig.do(t, http.MethodGet, convPath(ConversationEventsPath, rig.project, id)+"?after_seq=0", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("events = %d: %s", rec.Code, rec.Body)
		}
		var page eventPage
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		completions = completions[:0]
		for _, e := range page.Events {
			if e.Kind == "turn_completed" {
				completions = append(completions, e.Event)
			}
		}
		return len(completions) == 2
	})
	var values []string
	for _, raw := range completions {
		var ev struct {
			AgentEvent struct {
				TurnCompleted struct {
					StructuredOutput json.RawMessage `json:"structured_output"`
				} `json:"turn_completed"`
			} `json:"agent_event"`
		}
		if err := json.Unmarshal(raw, &ev); err != nil {
			t.Fatal(err)
		}
		values = append(values, compactJSON(t, ev.AgentEvent.TurnCompleted.StructuredOutput))
	}
	if strings.Join(values, ";") != `{"n":42};` {
		t.Errorf("turn_completed structured_output values = %q, want the structured turn's then none", values)
	}
}

// isNullJSON reports whether raw is absent or JSON null, as a decoded
// json.RawMessage holds a null.
func isNullJSON(raw json.RawMessage) bool {
	return len(raw) == 0 || string(raw) == "null"
}

func compactJSON(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	if len(raw) == 0 {
		return ""
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(v)
	return string(out)
}

// roundTrip is what TestClientStructuredRoundTrip asks for.
type roundTrip struct {
	Risks []struct {
		Title    string `json:"title" description:"One line."`
		Severity int    `json:"severity"`
	} `json:"risks"`
	Summary string `json:"summary"`
}

// TestClientStructuredRoundTrip: the Go client's SchemaFor derives a schema
// the server accepts, SendMessage carries it to the harness for a new
// session and a follow-up, WaitForReply waits for each turn over the real
// router, and DecodeStructured decodes the turn's value back into the type
// it came from. A map[string]any schema reaches the server as the schema
// it holds, and one the server refuses is its 422. A value the harness gives that does not fit
// is carried, and DecodeStructured, the caller's own check, refuses it.
func TestClientStructuredRoundTrip(t *testing.T) {
	t.Parallel()
	plan := &sessionPlan{}
	rig := newConvAPIRig(t, plan)
	rig.launcher.caps = &harnessv1.Capabilities{StructuredOutput: true}
	want := roundTrip{Summary: "two risks"}
	want.Risks = append(want.Risks, struct {
		Title    string `json:"title" description:"One line."`
		Severity int    `json:"severity"`
	}{"deadline", 3}, struct {
		Title    string `json:"title" description:"One line."`
		Severity int    `json:"severity"`
	}{"budget", 2})
	value, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	rig.launcher.onPrompt = structuredAnswer(plan, func(promptID string) *harnessv1.TurnCompleted {
		if strings.HasSuffix(promptID, "-2") {
			return &harnessv1.TurnCompleted{Success: true, StructuredOutput: structuredValue(t, `{"risks":"none","summary":"x"}`)}
		}
		return &harnessv1.TurnCompleted{Success: true, StructuredOutput: structuredValue(t, string(value))}
	})
	srv := httptest.NewServer(rig.h)
	defer srv.Close()
	c := client.New(srv.URL, srv.Client(), client.WithHeader("Cookie", SessionCookie+"="+testSessionID))
	ctx := context.Background()

	schema, err := client.SchemaFor[roundTrip]()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parseOutputSchema(schema); err != nil {
		t.Fatalf("the server refuses SchemaFor's schema: %v", err)
	}
	sent, err := c.SendMessage(ctx, rig.project, client.SendMessageRequest{
		Provider: &client.Provider{ID: rig.provider, Model: "claude-test"}, Message: "List the risks.", OutputSchema: schema,
	})
	if err != nil {
		t.Fatal(err)
	}
	m, err := c.WaitForReply(ctx, rig.project, sent.SessionID, sent.PromptID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := client.DecodeStructured[roundTrip](m)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(got); string(b) != string(value) {
		t.Errorf("decoded %s, want %s", b, value)
	}

	again, err := c.SendMessage(ctx, rig.project, client.SendMessageRequest{SessionID: sent.SessionID, Message: "Again.", OutputSchema: schema})
	if err != nil {
		t.Fatal(err)
	}
	m, err = c.WaitForReply(ctx, rig.project, sent.SessionID, again.PromptID)
	if err != nil {
		t.Fatal(err)
	}
	// Huddle carries a value the schema would refuse; DecodeStructured is
	// the caller's own check, and refuses one that does not fit T.
	var tf *client.TurnFailedError
	if _, err := client.DecodeStructured[roundTrip](m); err == nil || errors.As(err, &tf) || !strings.Contains(err.Error(), "decode the structured reply") {
		t.Errorf("a value that does not fit T = %v, want a decode error", err)
	}

	// A map[string]any is the schema it holds (IMM-2198), stored as sent.
	mapped, err := c.SendMessage(ctx, rig.project, client.SendMessageRequest{
		SessionID: sent.SessionID, Message: "Map.",
		OutputSchema: map[string]any{"type": "object", "properties": map[string]any{"risks": map[string]any{}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(mapped.Message.OutputSchema); got != `{"properties":{"risks":{}},"type":"object"}` {
		t.Errorf("map[string]any schema stored as %s", got)
	}
	// One that is an object but not a usable schema is the server's 422.
	_, err = c.SendMessage(ctx, rig.project, client.SendMessageRequest{
		SessionID: sent.SessionID, Message: "Bad.", OutputSchema: map[string]any{"type": 5},
	})
	var apiErr *client.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnprocessableEntity || !strings.Contains(apiErr.Error(), "body.output_schema") {
		t.Errorf("an invalid map[string]any schema = %v, want a 422 naming body.output_schema", err)
	}
}

// TestCheckRelaxedRefs: with a regular expression in the schema, a
// reference may not reach into a location relaxPatterns rewrites, since
// the SDK's copy of the schema would then not compile (IMM-2195).
func TestCheckRelaxedRefs(t *testing.T) {
	t.Parallel()
	for _, s := range []string{
		`{"$defs":{"u":{"oneOf":[{"pattern":"^a"},{"type":"integer"}]}},"properties":{"x":{"$ref":"#/$defs/u/oneOf/0"}}}`,
		`{"if":{"pattern":"^a"},"then":{"minLength":2},"properties":{"x":{"$ref":"#/then"}}}`,
		`{"if":{"type":"string"},"else":{"minLength":2},"properties":{"x":{"pattern":"a","$ref":"#/else"}}}`,
		`{"not":{"pattern":"^a"},"properties":{"x":{"$ref":"#/not"}}}`,
		`{"patternProperties":{"^a":{"type":"string"}},"properties":{"x":{"$ref":"#/patternProperties/%5Ea"}}}`,
		`{"additionalProperties":{"type":"string"},"properties":{"x":{"pattern":"a","$ref":"#/additionalProperties"}}}`,
		`{"$defs":{"u":{"unevaluatedProperties":{"type":"string"}}},"properties":{"x":{"pattern":"a","$dynamicRef":"#/$defs/u/unevaluatedProperties"}}}`,
		`{"not":{"$anchor":"n","pattern":"^a"},"properties":{"x":{"$ref":"#n"}}}`,
		`{"patternProperties":{"^a":{"$id":"https://output-schema.huddle.invalid/p.json"}}}`,
		`{"$defs":{"r":{"$id":"r.json","oneOf":[{"type":"string"}]}},"properties":{"x":{"pattern":"a","$ref":"r.json#/oneOf/0"}}}`,
		`{"allOf":[{"oneOf":[{"pattern":"^a"}]}],"properties":{"x":{"$ref":"#/allOf/0/oneOf/0"}}}`,
		`{"not":{"type":"null"},"properties":{"x":{"pattern":"a","$ref":"#/%6Eot"}}}`,
	} {
		_, err := parseOutputSchema(json.RawMessage(s))
		if err == nil || !strings.Contains(err.Error(), "Move the target into $defs") {
			t.Errorf("parseOutputSchema(%s) = %v, want a refusal of the reference", s, err)
		}
	}
	for _, s := range []string{
		// No regular expression: the harness changes nothing.
		`{"oneOf":[{"type":"string"},{"type":"integer"}],"properties":{"x":{"$ref":"#/oneOf/0"}}}`,
		// A property called not or oneOf is a name, not the keyword.
		`{"properties":{"not":{"pattern":"^a"},"oneOf":{"type":"string"},"x":{"$ref":"#/properties/not"},"y":{"$ref":"#/properties/oneOf"}}}`,
		`{"$defs":{"if":{"type":"string"}},"properties":{"x":{"pattern":"a","$ref":"#/$defs/if"}}}`,
		// Into $defs, allOf and anyOf is fine, and data is not schema.
		`{"$defs":{"u":{"anyOf":[{"pattern":"^a"}]}},"allOf":[{"type":"object"}],"properties":{"x":{"$ref":"#/$defs/u/anyOf/0"},"y":{"$ref":"#/allOf/0"},"z":{"const":{"$ref":"#/not"}}}}`,
		`{"$defs":{"a":{"$anchor":"a","pattern":"^a"}},"properties":{"x":{"$ref":"#a"}}}`,
		// Under const the harness changes nothing, so "not" there is data.
		`{"$defs":{"c":{"const":{"not":{"type":"string"}}}},"properties":{"x":{"pattern":"a","$ref":"#/$defs/c/const/not"}}}`,
	} {
		if _, err := parseOutputSchema(json.RawMessage(s)); err != nil {
			t.Errorf("parseOutputSchema(%s) = %v, want nil", s, err)
		}
	}
}
