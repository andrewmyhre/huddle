package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgtype"
)

func fld(name, typ string) OutputField {
	return OutputField{Name: name, Label: strings.ToUpper(name), Type: typ}
}

// lst is a list field of the base type typ.
func lst(name, typ string) OutputField {
	f := fld(name, typ)
	f.List = true
	return f
}

func objList(name string, subs ...OutputSubField) OutputField {
	f := lst(name, fieldObject)
	f.Fields = subs
	return f
}

func sub(name, typ string) OutputSubField { return OutputSubField{Name: name, Label: name, Type: typ} }

func subList(name, typ string) OutputSubField {
	s := sub(name, typ)
	s.List = true
	return s
}

var allTypes = []OutputField{
	fld("title", fieldText), fld("count", fieldNumber), fld("ready", fieldYesNo), lst("issue_ids", fieldText),
	objList("leaves", sub("id", fieldText), sub("size", fieldNumber), subList("tags", fieldText), sub("done", fieldYesNo)),
}

func TestValidateOutput(t *testing.T) {
	t.Parallel()
	good := `{"answer":"Split","output":{"title":"T","count":3,"ready":false,"issue_ids":["a","b"],"leaves":[{"id":"x","size":1.5,"tags":["p"],"done":true}]}}`
	got, err := validateOutput(allTypes, json.RawMessage(good))
	if err != nil {
		t.Fatalf("a good reply: %v", err)
	}
	var back struct {
		Answer string         `json:"answer"`
		Output map[string]any `json:"output"`
	}
	if json.Unmarshal(got, &back) != nil || back.Answer != "Split" || len(back.Output) != 5 {
		t.Errorf("stored = %s", got)
	}
	// Empty values are valid.
	if _, err := validateOutput(allTypes, json.RawMessage(`{"answer":"Ready","output":{"title":"","count":0,"ready":false,"issue_ids":[],"leaves":[]}}`)); err != nil {
		t.Errorf("empty values: %v", err)
	}
	// Undeclared properties are dropped, at the top and inside objects, and the
	// answer and anything else outside output stay.
	got, err = validateOutput(allTypes[3:], json.RawMessage(`{"answer":"A","extra":1,"output":{"issue_ids":["a"],"junk":"x","leaves":[{"id":"1","size":2,"tags":[],"done":true,"more":1}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if s := string(got); strings.Contains(s, "junk") || strings.Contains(s, "more") || !strings.Contains(s, `"extra":1`) || !strings.Contains(s, `"issue_ids":["a"]`) {
		t.Errorf("extras = %s", s)
	}

	for _, c := range []struct{ name, reply, want string }{
		{"no output at all", `{"answer":"A"}`, "output field `title` is missing"},
		{"output not an object", `{"answer":"A","output":[1]}`, "not an object"},
		{"output null", `{"answer":"A","output":null}`, "not an object"},
		{"missing field", `{"answer":"A","output":{"title":"","count":1,"ready":true,"issue_ids":[]}}`, "output field `leaves` is missing"},
		{"null field", `{"answer":"A","output":{"title":null,"count":1,"ready":true,"issue_ids":[],"leaves":[]}}`, "output field `title` must be text"},
		{"text given a number", `{"answer":"A","output":{"title":5,"count":1,"ready":true,"issue_ids":[],"leaves":[]}}`, "output field `title` must be text"},
		{"number overflowing float64", `{"answer":"A","output":{"title":"","count":1e999,"ready":true,"issue_ids":[],"leaves":[]}}`, "output field `count` must be a number"},
		{"number given text", `{"answer":"A","output":{"title":"","count":"3","ready":true,"issue_ids":[],"leaves":[]}}`, "output field `count` must be a number"},
		{"yes_no given text", `{"answer":"A","output":{"title":"","count":1,"ready":"yes","issue_ids":[],"leaves":[]}}`, "output field `ready` must be yes or no"},
		{"list given text", `{"answer":"A","output":{"title":"","count":1,"ready":true,"issue_ids":"a","leaves":[]}}`, "output field `issue_ids` must be a list of text"},
		{"list item of the wrong type", `{"answer":"A","output":{"title":"","count":1,"ready":true,"issue_ids":["a",2],"leaves":[]}}`, "output field `issue_ids` item 2 must be text"},
		{"objects given a string", `{"answer":"A","output":{"title":"","count":1,"ready":true,"issue_ids":[],"leaves":"x"}}`, "output field `leaves` must be a list of objects"},
		{"object item not an object", `{"answer":"A","output":{"title":"","count":1,"ready":true,"issue_ids":[],"leaves":[{"id":"1","size":1,"tags":[],"done":true},3]}}`, "output field `leaves` item 2 must be an object"},
		{"object field missing", `{"answer":"A","output":{"title":"","count":1,"ready":true,"issue_ids":[],"leaves":[{},{"id":"1"}]}}`, "output field `leaves` item 1: `id` is missing"},
		{"object field of the wrong type", `{"answer":"A","output":{"title":"","count":1,"ready":true,"issue_ids":[],"leaves":[{"id":"1","size":"big","tags":[],"done":true}]}}`, "output field `leaves` item 1: `size` must be a number"},
		{"nested list item of the wrong type", `{"answer":"A","output":{"title":"","count":1,"ready":true,"issue_ids":[],"leaves":[{"id":"1","size":1,"tags":[true],"done":true}]}}`, "output field `leaves` item 1: `tags` item 1 must be text"},
	} {
		_, err := validateOutput(allTypes, json.RawMessage(c.reply))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want it to contain %q", c.name, err, c.want)
		}
	}
	// No declared fields: the reply is untouched.
	free := json.RawMessage(`{"answer":"A","output":{"anything":[1]}}`)
	if got, err := validateOutput(nil, free); err != nil || string(got) != string(free) {
		t.Errorf("free output = %s, %v", got, err)
	}
}

func TestDeclaredOutputSchema(t *testing.T) {
	t.Parallel()
	raw, err := stepSchema(&RunSnapshotStep{Answers: []StepAnswer{{Label: "Split"}}, OutputFields: allTypes})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := checkOutputSchema(context.Background(), raw); err != nil {
		t.Fatalf("the server refuses the schema: %v", err)
	}
	var s struct {
		Required   []string `json:"required"`
		Properties struct {
			Output struct {
				Required             []string       `json:"required"`
				AdditionalProperties bool           `json:"additionalProperties"`
				Properties           map[string]any `json:"properties"`
			} `json:"output"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	o := s.Properties.Output
	if strings.Join(s.Required, ",") != "answer,output" || strings.Join(o.Required, ",") != "title,count,ready,issue_ids,leaves" || o.AdditionalProperties || len(o.Properties) != 5 {
		t.Errorf("schema = %s", raw)
	}
	ids, _ := json.Marshal(o.Properties["issue_ids"])
	if string(ids) != `{"description":"ISSUE_IDS","items":{"type":"string"},"type":"array"}` {
		t.Errorf("issue_ids = %s", ids)
	}
	// A step with no fields keeps today's free output.
	free, _ := stepSchema(&RunSnapshotStep{Answers: []StepAnswer{{Label: "A"}}})
	if strings.Contains(string(free), `"required":["answer","output"]`) || !strings.Contains(string(free), "Anything the next steps should know") {
		t.Errorf("free schema = %s", free)
	}
	// The prompt lists each field and its type.
	p := buildStepPrompt(&RunSnapshotStep{Prompt: "go", Answers: []StepAnswer{{Label: "Split"}}, OutputFields: allTypes}, nil, nil, nil, nil)
	for _, want := range []string{`"issue_ids" (a list of text)`, `"leaves" (a list of objects)`, `each item has "size" (a number)`, "exactly the fields listed below"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt lacks %q:\n%s", want, p)
		}
	}
}

func TestCleanOutputFields(t *testing.T) {
	t.Parallel()
	if got, err := cleanOutputFields([]OutputField{{Name: " a ", Label: " A ", Type: fieldText, Description: " d "}}); err != nil || got[0].Name != "a" || got[0].Label != "A" || got[0].Description != "d" {
		t.Errorf("trim = %+v, %v", got, err)
	}
	if got, err := cleanOutputFields(nil); err != nil || got == nil || len(got) != 0 {
		t.Errorf("nil = %#v, %v", got, err)
	}
	many := make([]OutputField, 21)
	for i := range many {
		many[i] = fld("f"+strings.Repeat("a", i), fieldText)
	}
	bad := func(name string, in []OutputField) {
		t.Helper()
		if _, err := cleanOutputFields(in); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	bad("21 fields", many)
	bad("bad name", []OutputField{fld("Bad", fieldText)})
	bad("name starts with a digit", []OutputField{fld("1a", fieldText)})
	bad("name too long", []OutputField{fld("a"+strings.Repeat("b", 40), fieldText)})
	bad("no label", []OutputField{{Name: "a", Label: " ", Type: fieldText}})
	bad("label too long", []OutputField{{Name: "a", Label: strings.Repeat("x", 101), Type: fieldText}})
	bad("description too long", []OutputField{{Name: "a", Label: "A", Type: fieldText, Description: strings.Repeat("x", 501)}})
	bad("NUL", []OutputField{{Name: "a", Label: "A\x00", Type: fieldText}})
	bad("duplicate", []OutputField{fld("a", fieldText), fld("a", fieldNumber)})
	bad("unknown type", []OutputField{fld("a", "date")})
	bad("fields on a text", []OutputField{{Name: "a", Label: "A", Type: fieldText, Fields: []OutputSubField{sub("x", fieldText)}}})
	bad("object list with no fields", []OutputField{objList("a")})
	bad("object in an object", []OutputField{objList("a", sub("b", fieldObject))})
	bad("legacy object_list in an object", []OutputField{objList("a", sub("b", legacyObjectList))})
	bad("duplicate nested", []OutputField{objList("a", sub("b", fieldText), sub("b", fieldText))})
	big := make([]OutputField, 20)
	for i := range big {
		big[i] = OutputField{Name: "f" + strings.Repeat("a", i), Label: strings.Repeat("l", 100), Type: fieldObject, List: true, Description: strings.Repeat("d", 500)}
		for j := 0; j < 20; j++ {
			big[i].Fields = append(big[i].Fields, OutputSubField{Name: "s" + strings.Repeat("b", j), Label: strings.Repeat("l", 100), Type: fieldText, Description: strings.Repeat("d", 500)})
		}
	}
	bad("a declaration over 60000 bytes", big)
	bad("nested bad type", []OutputField{objList("a", sub("b", "date"))})
}

func TestOutputPathType(t *testing.T) {
	t.Parallel()
	decl := append(append([]OutputField{}, allTypes...),
		lst("counts", fieldNumber), lst("flags", fieldYesNo),
		OutputField{Name: "owner", Label: "Owner", Type: fieldObject, Fields: []OutputSubField{sub("name", fieldText), subList("roles", fieldText)}})
	for _, c := range []struct {
		path string
		want string
		list bool
	}{
		{"title", fieldText, false}, {"issue_ids", fieldText, true}, {"issue_ids.0", fieldText, false}, {"leaves", fieldObject, true},
		{"leaves.2", fieldObject, false}, {"leaves.2.id", fieldText, false}, {"leaves.0.tags", fieldText, true}, {"leaves.0.tags.1", fieldText, false},
		{"counts", fieldNumber, true}, {"counts.1", fieldNumber, false}, {"flags.0", fieldYesNo, false},
		{"owner", fieldObject, false}, {"owner.name", fieldText, false}, {"owner.roles", fieldText, true}, {"owner.roles.0", fieldText, false},
		{"ghost", "", false}, {"title.0", "", false}, {"issue_ids.x", "", false}, {"leaves.0.ghost", "", false}, {"leaves.id", "", false}, {"leaves.0.id.0", "", false},
		{"owner.ghost", "", false}, {"owner.0", "", false},
	} {
		got, list, ok := outputPathType(decl, strings.Split(c.path, "."))
		if (c.want != "") != ok || got != c.want || list != c.list {
			t.Errorf("%s = %q list=%v, %v; want %q list=%v", c.path, got, list, ok, c.want, c.list)
		}
	}
}

func TestTypedGraphWarnings(t *testing.T) {
	t.Parallel()
	split := graphStep{ID: "s", Name: "Split", OutputFields: allTypes}
	free := graphStep{ID: "f", Name: "Free"}
	each := func(list string, m map[string]string) graphStep {
		return graphStep{ID: "e", Name: "Each", Kind: kindForEach, CallWorkflow: "w", ListPath: list, InputMap: m,
			Callee: &graphCallee{Name: "Build", Inputs: []WorkflowDeclaredInput{{Name: "issue"}}}}
	}
	for _, c := range []struct {
		name string
		step graphStep
		want string
	}{
		{"a declared list", each("steps.split.output.issue_ids", map[string]string{"issue": "{{item}}"}), ""},
		{"a list of objects with an item field", each("steps.split.output.leaves", map[string]string{"issue": "{{item.id}}"}), ""},
		{"a field that is not declared in the list", each("steps.split.output.ghost", nil), "unknown_field/e"},
		{"a text field is not a list", each("steps.split.output.title", nil), "not_a_list/e"},
		{"an item of a list is not a list", each("steps.split.output.issue_ids.0", nil), "not_a_list/e"},
		{"a mapping reads a declared field", each("", map[string]string{"issue": "{{steps.split.output.title}}"}), "no_list_path/e"},
		{"a mapping reads an undeclared field", each("steps.split.output.issue_ids", map[string]string{"issue": "{{steps.split.output.ghost}} {{steps.split.output.ghost}}"}), "unknown_field/e"},
		{"a mapping reads a nested undeclared field", each("steps.split.output.issue_ids", map[string]string{"issue": "{{steps.split.output.leaves.0.ghost}}"}), "unknown_field/e"},
		{"the answer is not checked", each("steps.split.output.issue_ids", map[string]string{"issue": "{{steps.split.answer}}"}), ""},
		{"the whole output is not checked", each("steps.split.output.issue_ids", map[string]string{"issue": "{{steps.split.output}}"}), ""},
		{"a free output is not checked", each("steps.free.output.anything", map[string]string{"issue": "{{steps.free.output.x.y}}"}), ""},
	} {
		w := validateGraph([]graphStep{split, free, c.step}, nil, nil)
		var got []string
		for _, x := range w {
			if x.Kind == warnUnknownField || x.Kind == warnNotAList || x.Kind == warnNoListPath {
				got = append(got, x.Kind+"/"+x.StepID)
			}
		}
		if strings.Join(got, " ") != c.want {
			t.Errorf("%s: warnings %v, want %q", c.name, got, c.want)
		}
	}
	// Two steps sharing a slug is the ambiguity check's, not a field check.
	dup := graphStep{ID: "d", Name: "split", OutputFields: allTypes}
	e := each("steps.split.output.ghost", nil)
	for _, x := range validateGraph([]graphStep{split, dup, e}, nil, nil) {
		if x.Kind == warnUnknownField {
			t.Errorf("an ambiguous slug was field-checked: %+v", x)
		}
	}
}

func TestStepOutputFieldsOverTheAPI(t *testing.T) {
	rig := newStepRig(t)
	fields := []map[string]any{
		{"name": "issue_ids", "label": "Issue ids", "type": "text_list", "description": "In dependency order."},
		{"name": "leaves", "label": "Leaves", "type": "object_list", "fields": []map[string]any{{"name": "id", "label": "Id", "type": "text"}}},
	}
	p := rig.add(rig.flowA, map[string]any{"name": "Split", "answers": lab("Split", "Ready"), "output_fields": fields})
	if len(p.OutputFields) != 2 || p.OutputFields[0].Name != "issue_ids" || p.OutputFields[0].Description != "In dependency order." || p.OutputFields[1].Fields[0].Name != "id" {
		t.Errorf("created = %+v", p.OutputFields)
	}
	plain := rig.add(rig.flowA, map[string]any{"name": "Plain"})
	if plain.OutputFields == nil || len(plain.OutputFields) != 0 {
		t.Errorf("a step with none returns an empty list: %#v", plain.OutputFields)
	}
	// A list returns what was stored, in order.
	rec := rig.send(http.MethodGet, rig.path(rig.orgA, rig.flowA, p.ID), nil)
	rig.want(rec, http.StatusOK)
	if got := decodeStep(t, rec.Body.String()); len(got.OutputFields) != 2 || got.OutputFields[1].Name != "leaves" {
		t.Errorf("read back = %+v", got.OutputFields)
	}
	patch := func(id string, body map[string]any) *httptest.ResponseRecorder {
		return rig.send(http.MethodPatch, rig.path(rig.orgA, rig.flowA, id), body)
	}
	// Omitted keeps, a new list replaces, an empty one clears.
	rec = patch(p.ID, map[string]any{"name": "Split it"})
	rig.want(rec, http.StatusOK)
	if got := decodeStep(t, rec.Body.String()); len(got.OutputFields) != 2 {
		t.Errorf("omitted should keep: %+v", got.OutputFields)
	}
	rec = patch(p.ID, map[string]any{"output_fields": []map[string]any{{"name": "n", "label": "N", "type": "number"}, {"name": "ok", "label": "Ok", "type": "yes_no"}}})
	rig.want(rec, http.StatusOK)
	if got := decodeStep(t, rec.Body.String()); len(got.OutputFields) != 2 || got.OutputFields[0].Name != "n" || got.OutputFields[1].Type != "yes_no" {
		t.Errorf("replaced = %+v", got.OutputFields)
	}
	rec = patch(p.ID, map[string]any{"output_fields": []any{}})
	rig.want(rec, http.StatusOK)
	if got := decodeStep(t, rec.Body.String()); len(got.OutputFields) != 0 {
		t.Errorf("cleared = %+v", got.OutputFields)
	}
	for name, code := range map[string]int{
		"null":         codeOf(patch(p.ID, map[string]any{"output_fields": nil})),
		"a bad type":   codeOf(patch(p.ID, map[string]any{"output_fields": []map[string]any{{"name": "a", "label": "A", "type": "date"}}})),
		"a duplicate":  codeOf(patch(p.ID, map[string]any{"output_fields": []map[string]any{{"name": "a", "label": "A", "type": "text"}, {"name": "a", "label": "B", "type": "text"}}})),
		"on a join":    rig.send(http.MethodPost, rig.path(rig.orgA, rig.flowA, ""), map[string]any{"name": "J", "kind": "join", "output_fields": fields[:1]}).Code,
		"nested lists": rig.send(http.MethodPost, rig.path(rig.orgA, rig.flowA, ""), map[string]any{"name": "N", "output_fields": []map[string]any{{"name": "a", "label": "A", "type": "object_list", "fields": []map[string]any{{"name": "b", "label": "B", "type": "object_list"}}}}}).Code,
	} {
		if code != http.StatusUnprocessableEntity {
			t.Errorf("%s: status %d, want 422", name, code)
		}
	}
	j := rig.add(rig.flowA, map[string]any{"name": "Wait", "kind": "join"})
	if code := codeOf(patch(j.ID, map[string]any{"output_fields": fields[:1]})); code != http.StatusUnprocessableEntity {
		t.Errorf("output_fields on a join by patch: %d, want 422", code)
	}
	// The snapshot carries them, and a step with none carries none.
	snap := snapshotOf(sqlc.Workflow{}, workflowGraph{Steps: []stepRow{rig.store.rows[0], rig.store.rows[1]}})
	if len(snap.Steps[0].OutputFields) != 0 || len(snap.Steps[1].OutputFields) != 0 {
		t.Errorf("snapshot = %+v", snap.Steps)
	}
	if out := patch(p.ID, map[string]any{"output_fields": fields}); out.Code != http.StatusOK {
		t.Fatal(out.Body.String())
	}
	snap = snapshotOf(sqlc.Workflow{}, workflowGraph{Steps: []stepRow{rig.store.rows[0]}})
	raw, _ := json.Marshal(snap.Steps[0])
	if len(snap.Steps[0].OutputFields) != 2 || !strings.Contains(string(raw), `"output_fields":[{"name":"issue_ids"`) {
		t.Errorf("snapshot = %s", raw)
	}
}

func codeOf(r *httptest.ResponseRecorder) int { return r.Code }

// Fields that belong to an answer (IMM-3195).

const (
	ansYes = "00000000-0000-4000-8000-0000000000a1"
	ansNo  = "00000000-0000-4000-8000-0000000000a2"
)

func ofAnswer(f OutputField, id string) OutputField {
	f.AnswerID = id
	return f
}

// outcomeDecl is a step whose "No" answer has a reason and whose "Yes" answer
// has a plan, with a summary every outcome has.
var outcomeDecl = []OutputField{
	fld("summary", fieldText), ofAnswer(lst("plan", fieldText), ansYes), ofAnswer(fld("reason", fieldText), ansNo),
}

func TestCleanOutputFieldsAnswerID(t *testing.T) {
	t.Parallel()
	got, err := cleanOutputFields([]OutputField{ofAnswer(fld("a", fieldText), " "+strings.ToUpper(ansYes)+" "), fld("b", fieldText)})
	if err != nil {
		t.Fatal(err)
	}
	if got[0].AnswerID != ansYes || got[1].AnswerID != "" {
		t.Errorf("answer ids = %q %q, want the canonical id and none", got[0].AnswerID, got[1].AnswerID)
	}
	if _, err := cleanOutputFields([]OutputField{ofAnswer(fld("a", fieldText), "nope")}); err == nil || !strings.Contains(err.Error(), "answer_id") {
		t.Errorf("a bad uuid: %v", err)
	}
	// Names stay unique across outcomes, and the cap counts every field.
	if _, err := cleanOutputFields([]OutputField{ofAnswer(fld("a", fieldText), ansYes), ofAnswer(fld("a", fieldText), ansNo)}); err == nil || !strings.Contains(err.Error(), "twice") {
		t.Errorf("one name in two outcomes: %v", err)
	}
	var many []OutputField
	for i := 0; i < maxOutputFields+1; i++ {
		id := ansYes
		if i%2 == 1 {
			id = ansNo
		}
		many = append(many, ofAnswer(fld(fmt.Sprintf("f%d", i), fieldText), id))
	}
	if _, err := cleanOutputFields(many); err == nil {
		t.Error("21 fields across outcomes were accepted")
	}
}

func TestCheckAndPruneFieldAnswers(t *testing.T) {
	t.Parallel()
	if err := checkFieldAnswers(outcomeDecl, []string{ansYes, ansNo}, false); err != nil {
		t.Errorf("both answers exist: %v", err)
	}
	if err := checkFieldAnswers(outcomeDecl, []string{ansYes}, false); err == nil || !strings.Contains(err.Error(), "reason") {
		t.Errorf("a removed answer: %v", err)
	}
	if err := checkFieldAnswers(outcomeDecl, nil, false); err == nil {
		t.Error("a new step has no answer ids, yet a field named one")
	}
	if err := checkFieldAnswers([]OutputField{fld("a", fieldText)}, nil, true); err != nil {
		t.Errorf("a gate's shared field: %v", err)
	}
	if err := checkFieldAnswers(outcomeDecl, []string{ansYes, ansNo}, true); err == nil {
		t.Error("a gate's field belonged to an answer")
	}
	got := pruneFieldAnswers(outcomeDecl, []string{ansYes})
	if len(got) != 2 || got[0].Name != "summary" || got[1].Name != "plan" {
		t.Errorf("pruned = %+v", got)
	}
}

func TestSettleFieldAnswers(t *testing.T) {
	t.Parallel()
	both := []string{ansYes, ansNo}
	// The classic editor sends answers and fields together without showing
	// answer_id (IMM-3195): removing No drops reason, as a patch of the answers
	// alone does.
	for _, sent := range []bool{true, false} {
		got, err := settleFieldAnswers(outcomeDecl, both, []string{ansYes}, sent, false)
		if err != nil || len(got) != 2 || got[0].Name != "summary" || got[1].Name != "plan" {
			t.Errorf("sent %v, No removed = %+v, %v", sent, got, err)
		}
	}
	if got, err := settleFieldAnswers(outcomeDecl, both, both, true, false); err != nil || len(got) != 3 {
		t.Errorf("nothing removed = %+v, %v", got, err)
	}
	// An id that was never one of the step's answers is still refused.
	stray := append([]OutputField{}, outcomeDecl...)
	stray = append(stray, ofAnswer(fld("odd", fieldText), "00000000-0000-4000-8000-0000000000ff"))
	if _, err := settleFieldAnswers(stray, both, both, true, false); err == nil || !strings.Contains(err.Error(), "odd") {
		t.Errorf("an unknown answer: %v", err)
	}
	// Kept fields are never refused: a dangling id (an answer removed by a
	// patch that raced this one) is pruned.
	if got, err := settleFieldAnswers(stray, both, both, false, false); err != nil || len(got) != 3 {
		t.Errorf("kept with a dangling id = %+v, %v", got, err)
	}
	// A gate's field may not name an answer, even one being removed.
	if _, err := settleFieldAnswers(outcomeDecl, both, []string{ansYes}, true, true); err == nil {
		t.Error("a gate's field belonged to an answer")
	}
}

func TestLockedFieldAnswers(t *testing.T) {
	t.Parallel()
	answer := func(id string) sqlc.WorkflowStepAnswer {
		return sqlc.WorkflowStepAnswer{ID: mustUUIDNoT(id), Label: id}
	}
	// No was removed by another patch between this one's read and the lock
	// (IMM-3198): the sent field naming it goes with it, not a 422.
	cur := stepRow{WorkflowStep: sqlc.WorkflowStep{Kind: kindPrompt}, Answers: []sqlc.WorkflowStepAnswer{answer(ansYes)}}
	in := changeStepIn{stepKindFields: stepKindFields{OutputFields: outcomeDecl}, SetOutputFields: true, ReadAnswerIDs: []string{ansYes, ansNo}}
	got, err := lockedFieldAnswers(cur, in)
	if err != nil || len(got) != 2 || got[0].Name != "summary" || got[1].Name != "plan" {
		t.Errorf("raced removal = %+v, %v", got, err)
	}
	// Without the ids read, the same field is refused: what the store did
	// before IMM-3198.
	in.ReadAnswerIDs = nil
	if _, err := lockedFieldAnswers(cur, in); err == nil || !strings.Contains(err.Error(), "reason") {
		t.Errorf("no read ids: %v", err)
	}
	// An id that was never one of the step's answers is still a 422.
	in.ReadAnswerIDs = []string{ansYes, ansNo}
	in.OutputFields = append(append([]OutputField{}, outcomeDecl...), ofAnswer(fld("odd", fieldText), "00000000-0000-4000-8000-0000000000ff"))
	if _, err := lockedFieldAnswers(cur, in); err == nil || !strings.Contains(err.Error(), "odd") {
		t.Errorf("an unknown answer: %v", err)
	}
	// Kept (not sent) fields are pruned, as before.
	in.OutputFields, in.SetOutputFields = outcomeDecl, false
	if got, err := lockedFieldAnswers(cur, in); err != nil || len(got) != 2 {
		t.Errorf("kept = %+v, %v", got, err)
	}
	// A patch that sets the answers keeps only those it names.
	in.SetOutputFields, in.SetAnswers = true, true
	in.Answers = []answerIn{{ID: mustUUIDNoT(ansYes), Label: "Yes"}}
	cur.Answers = append(cur.Answers, answer(ansNo))
	if got, err := lockedFieldAnswers(cur, in); err != nil || len(got) != 2 {
		t.Errorf("answers set = %+v, %v", got, err)
	}
	// A gate's field may not name an answer, even one that raced away.
	cur.Kind, in.SetAnswers = kindApproval, false
	if _, err := lockedFieldAnswers(cur, in); err == nil {
		t.Error("a gate's field belonged to an answer")
	}
}

// racingStepStore is the in-memory store with another patch removing the
// answer gone between Patch's read and the store's lock, and the store's own
// settle under the lock as the Postgres store does it (IMM-3198).
type racingStepStore struct {
	*memStepStore
	gone pgtype.UUID
	read []string // the ReadAnswerIDs Update was given
}

func (r *racingStepStore) Update(ctx context.Context, in changeStepIn) (stepRow, error) {
	r.read = in.ReadAnswerIDs
	r.mu.Lock()
	var cur stepRow
	for i := range r.rows {
		if r.rows[i].ID == in.ID {
			kept := r.rows[i].Answers[:0:0]
			for _, a := range r.rows[i].Answers {
				if a.ID != r.gone {
					kept = append(kept, a)
				}
			}
			r.rows[i].Answers = kept
			cur = r.rows[i]
		}
	}
	r.mu.Unlock()
	var err error
	if in.OutputFields, err = lockedFieldAnswers(cur, in); err != nil {
		return stepRow{}, err
	}
	return r.memStepStore.Update(ctx, in)
}

// TestPatchReadAnswerIDs: Patch hands the store the answer ids of its own read
// of the step (IMM-3198), so a sent field naming an answer another patch
// removed before the lock is pruned with it rather than refused.
func TestPatchReadAnswerIDs(t *testing.T) {
	rig := newStepRig(t)
	p := rig.add(rig.flowA, map[string]any{"name": "Ask", "answers": lab("Yes", "No")})
	yes, no := p.Answers[0].ID, p.Answers[1].ID
	race := &racingStepStore{memStepStore: rig.store, gone: mustUUIDNoT(no)}
	rig.api.store = race
	fields := []map[string]any{
		{"name": "summary", "label": "Summary", "type": "text"},
		{"name": "plan", "label": "Plan", "type": "text", "answer_id": yes},
		{"name": "reason", "label": "Reason", "type": "text", "answer_id": no},
	}
	rec := rig.send(http.MethodPatch, rig.path(rig.orgA, rig.flowA, p.ID), map[string]any{"output_fields": fields})
	rig.want(rec, http.StatusOK)
	if len(race.read) != 2 || race.read[0] != yes || race.read[1] != no {
		t.Errorf("ReadAnswerIDs = %v, want the answers Patch read: %s %s", race.read, yes, no)
	}
	got := decodeStep(t, rec.Body.String())
	if len(got.Answers) != 1 || len(got.OutputFields) != 2 || got.OutputFields[0].Name != "summary" || got.OutputFields[1].Name != "plan" {
		t.Errorf("after the race = %+v %+v, want No's field pruned", got.Answers, got.OutputFields)
	}
}

func TestCheckStepSchema(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	answers := []StepAnswer{{ID: ansYes, Label: "Yes"}, {ID: ansNo, Label: "No"}}
	if err := checkStepSchema(ctx, kindPrompt, answers, outcomeDecl); err != nil {
		t.Errorf("a small declaration: %v", err)
	}
	// A shared list of objects with long descriptions fits once, but is
	// repeated in each answer's outcome (IMM-3195).
	long := strings.Repeat("d", 500)
	shared := objList("items")
	for i := 0; i < maxOutputFields; i++ {
		shared.Fields = append(shared.Fields, OutputSubField{Name: fmt.Sprintf("s%d", i), Label: "S", Type: fieldText, Description: long})
	}
	decl := []OutputField{shared}
	var many []StepAnswer
	for i := 0; i < maxOutputFields-1; i++ {
		id := fmt.Sprintf("00000000-0000-4000-8000-0000000001%02d", i)
		many = append(many, StepAnswer{ID: id, Label: fmt.Sprintf("A%d", i)})
		decl = append(decl, ofAnswer(fld(fmt.Sprintf("f%d", i), fieldText), id))
	}
	if _, err := cleanOutputFields(decl); err != nil {
		t.Fatalf("the declaration is over a field cap: %v", err)
	}
	plain := make([]OutputField, 0, len(decl))
	for _, f := range decl {
		f.AnswerID = ""
		plain = append(plain, f)
	}
	if err := checkStepSchema(ctx, kindPrompt, many, plain); err != nil {
		t.Errorf("the same fields shared: %v", err)
	}
	err := checkStepSchema(ctx, kindPrompt, many, decl)
	var se huma.StatusError
	if !errors.As(err, &se) || se.GetStatus() != http.StatusUnprocessableEntity || !strings.Contains(err.Error(), "reply schema") {
		t.Errorf("an oversized schema: %v, want a 422", err)
	}
	// A gate sends no schema.
	if err := checkStepSchema(ctx, kindApproval, many, plain); err != nil {
		t.Errorf("a gate: %v", err)
	}
}

func TestOutcomesOutputSchemaNoSharedFields(t *testing.T) {
	t.Parallel()
	// Every field belongs to an answer: Any's outcome has no fields at all,
	// an empty object (IMM-3195).
	raw, err := stepSchema(&RunSnapshotStep{Answers: []StepAnswer{{ID: ansYes, Label: "Yes"}, {ID: ansNo, Label: "No"}}, OutputFields: []OutputField{ofAnswer(fld("plan", fieldText), ansYes)}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := checkOutputSchema(context.Background(), raw); err != nil {
		t.Fatalf("the server refuses the schema: %v\n%s", err, raw)
	}
	var s struct {
		Properties struct {
			Output struct {
				AnyOf []struct {
					Required    []string       `json:"required"`
					Properties  map[string]any `json:"properties"`
					Description string         `json:"description"`
				} `json:"anyOf"`
			} `json:"output"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	v := s.Properties.Output.AnyOf
	if len(v) != 2 || strings.Join(v[0].Required, ",") != "plan" {
		t.Fatalf("schema = %s", raw)
	}
	if v[1].Required == nil || len(v[1].Required) != 0 || len(v[1].Properties) != 0 || !strings.Contains(v[1].Description, `"Any" or "No"`) {
		t.Errorf("the empty outcome = %+v, want required [] and no properties", v[1])
	}
	if !strings.Contains(string(raw), `"required":[]`) {
		t.Errorf("the empty outcome's required is not []: %s", raw)
	}
}

func TestOutcomesOutputSchema(t *testing.T) {
	t.Parallel()
	answers := []StepAnswer{{ID: ansYes, Label: "Yes"}, {ID: ansNo, Label: "No"}, {ID: "00000000-0000-4000-8000-0000000000a3", Label: "Later"}}
	// No field names an answer: the plain schema, unchanged.
	plain, err := stepSchema(&RunSnapshotStep{Answers: answers, OutputFields: allTypes})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plain), "anyOf") {
		t.Errorf("a step without answer fields got outcomes: %s", plain)
	}
	raw, err := stepSchema(&RunSnapshotStep{Answers: answers, OutputFields: outcomeDecl})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := checkOutputSchema(context.Background(), raw); err != nil {
		t.Fatalf("the server refuses the schema: %v\n%s", err, raw)
	}
	var s struct {
		Type       string `json:"type"`
		Properties struct {
			Output struct {
				AnyOf []struct {
					Required    []string `json:"required"`
					Description string   `json:"description"`
				} `json:"anyOf"`
			} `json:"output"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	v := s.Properties.Output.AnyOf
	// Yes, No, then the shared outcome for Any and Later (no fields of its own).
	if s.Type != "object" || len(v) != 3 {
		t.Fatalf("schema = %s", raw)
	}
	for i, want := range []struct{ req, says string }{
		{"summary,plan", `"Yes"`}, {"summary,reason", `"No"`}, {"summary", `"Any" or "Later"`},
	} {
		if got := strings.Join(v[i].Required, ","); got != want.req || !strings.Contains(v[i].Description, want.says) {
			t.Errorf("variant %d = %v %q, want %s for %s", i, v[i].Required, v[i].Description, want.req, want.says)
		}
	}
}

func TestValidateOutcome(t *testing.T) {
	t.Parallel()
	// The chosen outcome's fields pass; another outcome's are not asked for and are dropped.
	got, err := validateOutcome(outcomeDecl, ansYes, json.RawMessage(`{"answer":"Yes","output":{"summary":"s","plan":["a"],"reason":"stray"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if s := string(got); !strings.Contains(s, `"output":{"summary":"s","plan":["a"]}`) {
		t.Errorf("cleaned = %s", s)
	}
	if _, err := validateOutcome(outcomeDecl, ansNo, json.RawMessage(`{"answer":"No","output":{"summary":"s","reason":"r"}}`)); err != nil {
		t.Errorf("No with its reason and no plan: %v", err)
	}
	// A missing or mistyped field of the chosen outcome fails, naming it.
	for name, c := range map[string]struct{ id, reply, field string }{
		"missing own":    {ansNo, `{"answer":"No","output":{"summary":"s","plan":["a"]}}`, "reason"},
		"missing shared": {ansYes, `{"answer":"Yes","output":{"plan":["a"]}}`, "summary"},
		"mistyped":       {ansYes, `{"answer":"Yes","output":{"summary":"s","plan":"a"}}`, "plan"},
	} {
		if _, err := validateOutcome(outcomeDecl, c.id, json.RawMessage(c.reply)); err == nil || !strings.Contains(err.Error(), c.field) {
			t.Errorf("%s: %v, want a failure naming %s", name, err, c.field)
		}
	}
	// Any needs the shared fields only.
	got, err = validateOutcome(outcomeDecl, "", json.RawMessage(`{"answer":"Any","output":{"summary":"s","plan":["x"]}}`))
	if err != nil || !strings.Contains(string(got), `"output":{"summary":"s"}`) {
		t.Errorf("Any = %s, %v", got, err)
	}
	// An outcome with no fields at all is an empty object.
	got, err = validateOutcome([]OutputField{ofAnswer(fld("why", fieldText), ansNo)}, ansYes, json.RawMessage(`{"answer":"Yes"}`))
	if err != nil || !strings.Contains(string(got), `"output":{}`) {
		t.Errorf("no fields = %s, %v", got, err)
	}
}

func TestChooseAnswerThenOutcome(t *testing.T) {
	t.Parallel()
	step := &RunSnapshotStep{Answers: []StepAnswer{{ID: ansYes, Label: "Yes"}, {ID: ansNo, Label: "No"}}, OutputFields: outcomeDecl}
	id, label := chooseAnswer(step, json.RawMessage(`{"answer":"no","output":{"summary":"s","reason":"r"}}`))
	if label != "No" || uuidString(id) != ansNo {
		t.Fatalf("chose %q %s", label, uuidString(id))
	}
	if _, err := validateOutcome(step.OutputFields, uuidString(id), json.RawMessage(`{"answer":"no","output":{"summary":"s","reason":"r"}}`)); err != nil {
		t.Error(err)
	}
	p := buildStepPrompt(step, nil, nil, nil, func(string) (json.RawMessage, bool) { return nil, false })
	if !strings.Contains(p, `"reason" (text) (only when the answer is "No")`) || !strings.Contains(p, `"summary" (text): SUMMARY`) {
		t.Errorf("prompt does not say which outcome a field is for:\n%s", p)
	}
}

func TestOutputPathTypeAnswerField(t *testing.T) {
	t.Parallel()
	if typ, _, ok := outputPathType(outcomeDecl, []string{"plan", "0"}); !ok || typ != fieldText {
		t.Errorf("plan.0 = %q %v", typ, ok)
	}
	if typ, _, ok := outputPathType(outcomeDecl, []string{"reason"}); !ok || typ != fieldText {
		t.Errorf("reason = %q %v", typ, ok)
	}
}

func TestStepAnswerFieldsOverTheAPI(t *testing.T) {
	rig := newStepRig(t)
	patch := func(id string, body map[string]any) *httptest.ResponseRecorder {
		return rig.send(http.MethodPatch, rig.path(rig.orgA, rig.flowA, id), body)
	}
	field := func(name, answer string) map[string]any {
		f := map[string]any{"name": name, "label": name, "type": "text"}
		if answer != "" {
			f["answer_id"] = answer
		}
		return f
	}
	// A new step has no answer ids yet.
	rec := rig.send(http.MethodPost, rig.path(rig.orgA, rig.flowA, ""), map[string]any{"name": "N", "answers": lab("Yes"), "output_fields": []any{field("a", ansYes)}})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("create with an answer_id: %d, want 422", rec.Code)
	}
	p := rig.add(rig.flowA, map[string]any{"name": "Review", "answers": lab("Yes", "No"), "output_fields": []any{field("summary", "")}})
	yes, no := p.Answers[0].ID, p.Answers[1].ID
	rec = patch(p.ID, map[string]any{"output_fields": []any{field("summary", ""), field("plan", yes), field("reason", no)}})
	rig.want(rec, http.StatusOK)
	if got := decodeStep(t, rec.Body.String()); len(got.OutputFields) != 3 || got.OutputFields[1].AnswerID != yes || got.OutputFields[2].AnswerID != no || got.OutputFields[0].AnswerID != "" {
		t.Fatalf("stored = %+v", got.OutputFields)
	}
	for name, body := range map[string]map[string]any{
		"an unknown answer": {"output_fields": []any{field("x", "00000000-0000-4000-8000-0000000000ff")}},
		"not a uuid":        {"output_fields": []any{field("x", "nope")}},
		"one name twice":    {"output_fields": []any{field("x", yes), field("x", no)}},
	} {
		if code := codeOf(patch(p.ID, body)); code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d, want 422", name, code)
		}
	}
	// Answers and fields in one patch: checked against the new answers.
	rec = patch(p.ID, map[string]any{"answers": []map[string]any{{"id": yes, "label": "Approved"}, {"id": no, "label": "No"}, {"label": "Later"}}, "output_fields": []any{field("summary", ""), field("plan", yes), field("reason", no)}})
	rig.want(rec, http.StatusOK)
	// Removing an answer removes its fields. The classic editor sends the
	// answers and every field together, and does not show answer_id, so a
	// patch with both removes them too (IMM-3195).
	rec = patch(p.ID, map[string]any{"answers": []map[string]any{{"id": yes, "label": "Approved"}}, "output_fields": []any{field("summary", ""), field("plan", yes), field("reason", no)}})
	rig.want(rec, http.StatusOK)
	if got := decodeStep(t, rec.Body.String()); len(got.OutputFields) != 2 || got.OutputFields[1].Name != "plan" {
		t.Errorf("after removing No with the fields sent = %+v", got.OutputFields)
	}
	// And so does a patch of the answers alone.
	rec = patch(p.ID, map[string]any{"answers": []map[string]any{}})
	rig.want(rec, http.StatusOK)
	if got := decodeStep(t, rec.Body.String()); len(got.OutputFields) != 1 || got.OutputFields[0].Name != "summary" {
		t.Errorf("after removing Approved = %+v", got.OutputFields)
	}
	// A gate's fields cannot belong to an answer.
	g := rig.add(rig.flowA, map[string]any{"name": "Gate", "kind": "approval", "prompt": "ok?", "answers": lab("Approve")})
	if code := codeOf(patch(g.ID, map[string]any{"output_fields": []any{field("why", g.Answers[0].ID)}})); code != http.StatusUnprocessableEntity {
		t.Errorf("a gate field with an answer: %d, want 422", code)
	}
}

// IMM-3274: every base type is a list when List is set.
var listCombos = []OutputField{
	fld("title", fieldText), lst("titles", fieldText),
	fld("count", fieldNumber), lst("counts", fieldNumber),
	fld("ready", fieldYesNo), lst("flags", fieldYesNo),
	{Name: "owner", Label: "OWNER", Type: fieldObject, Fields: []OutputSubField{sub("name", fieldText), subList("roles", fieldNumber)}},
	objList("leaves", sub("id", fieldText), subList("sizes", fieldNumber)),
}

func TestCleanOutputFieldsEveryCombination(t *testing.T) {
	t.Parallel()
	got, err := cleanOutputFields(listCombos)
	if err != nil {
		t.Fatalf("clean: %v", err)
	}
	if len(got) != 8 || !got[1].List || got[0].List || got[6].Type != fieldObject || got[6].List || !got[7].List || !got[6].Fields[1].List {
		t.Errorf("cleaned = %+v", got)
	}
	// The legacy list types are accepted and read as their base with List.
	legacy, err := cleanOutputFields([]OutputField{
		{Name: "a", Label: "A", Type: legacyTextList},
		{Name: "b", Label: "B", Type: legacyObjectList, Fields: []OutputSubField{{Name: "c", Label: "C", Type: legacyTextList}}},
	})
	if err != nil {
		t.Fatalf("legacy: %v", err)
	}
	if legacy[0].Type != fieldText || !legacy[0].List || legacy[1].Type != fieldObject || !legacy[1].List || legacy[1].Fields[0].Type != fieldText || !legacy[1].Fields[0].List {
		t.Errorf("legacy = %+v", legacy)
	}
	if _, err := cleanOutputFields([]OutputField{fld("a", fieldText), {Name: "b", Label: "B", Type: fieldText, Fields: []OutputSubField{sub("x", fieldText)}}}); err == nil {
		t.Error("fields on a text were accepted")
	}
	if _, err := cleanOutputFields([]OutputField{{Name: "o", Label: "O", Type: fieldObject}}); err == nil {
		t.Error("an object with no fields was accepted")
	}
}

func TestStoredLegacyFieldsLoadAsBaseAndList(t *testing.T) {
	t.Parallel()
	raw := []byte(`[{"name":"ids","label":"Ids","type":"text_list","description":""},
		{"name":"leaves","label":"Leaves","type":"object_list","fields":[{"name":"tags","label":"Tags","type":"text_list"},{"name":"id","label":"Id","type":"text"}]},
		{"name":"n","label":"N","type":"number"}]`)
	got := outputFieldsOf(raw)
	if len(got) != 3 || got[0].Type != fieldText || !got[0].List || got[1].Type != fieldObject || !got[1].List || got[1].Fields[0].Type != fieldText || !got[1].Fields[0].List || got[1].Fields[1].List || got[2].List {
		t.Fatalf("read = %+v", got)
	}
	// The legacy form is what is written (a rolling deploy, see storedType),
	// and reads back the same.
	back := outputFieldsOf(outputFieldsJSON(got))
	if !reflect.DeepEqual(back, got) || !strings.Contains(string(outputFieldsJSON(got)), "text_list") {
		t.Errorf("rewritten = %s", outputFieldsJSON(got))
	}
	// A snapshot's steps and a declared output read the same way.
	var snap RunSnapshotStep
	if err := json.Unmarshal([]byte(`{"output_fields":[{"name":"ids","label":"Ids","type":"text_list"}]}`), &snap); err != nil || len(snap.OutputFields) != 1 || snap.OutputFields[0].Type != fieldText || !snap.OutputFields[0].List {
		t.Errorf("snapshot = %+v, %v", snap.OutputFields, err)
	}
	outs := outputsOf([]byte(`[{"name":"o","label":"O","description":"","from":"steps.s.output.a","type":"object_list","fields":[{"name":"t","label":"T","type":"text_list"}]}]`))
	if len(outs) != 1 || outs[0].Type != fieldObject || !outs[0].List || !outs[0].Fields[0].List || outs[0].Fields[0].Type != fieldText {
		t.Errorf("outputs = %+v", outs)
	}
}

func TestFieldSchemaEveryCombination(t *testing.T) {
	t.Parallel()
	props := declaredOutputSchema(listCombos)["properties"].(map[string]any)
	typeOf := func(name string) (string, string) {
		s := props[name].(map[string]any)
		if s["type"] == "array" {
			return "array", s["items"].(map[string]any)["type"].(string)
		}
		return s["type"].(string), ""
	}
	for name, want := range map[string][2]string{
		"title": {"string", ""}, "titles": {"array", "string"}, "count": {"number", ""}, "counts": {"array", "number"},
		"ready": {"boolean", ""}, "flags": {"array", "boolean"}, "owner": {"object", ""}, "leaves": {"array", "object"},
	} {
		if a, b := typeOf(name); a != want[0] || b != want[1] {
			t.Errorf("%s schema = %s/%s, want %v", name, a, b, want)
		}
	}
	owner := props["owner"].(map[string]any)
	if owner["additionalProperties"] != false || len(owner["required"].([]string)) != 2 {
		t.Errorf("owner schema = %v", owner)
	}
	roles := owner["properties"].(map[string]any)["roles"].(map[string]any)
	if roles["type"] != "array" || roles["items"].(map[string]any)["type"] != "number" {
		t.Errorf("roles schema = %v", roles)
	}
}

func TestValidateOutputEveryCombination(t *testing.T) {
	t.Parallel()
	good := `{"answer":"Any","output":{"title":"t","titles":["a"],"count":1,"counts":[1,2.5],"ready":true,"flags":[true,false],` +
		`"owner":{"roles":[3],"name":"n","extra":1},"leaves":[{"sizes":[],"id":"x"}],"extra":1}}`
	got, err := validateOutput(listCombos, json.RawMessage(good))
	if err != nil {
		t.Fatalf("good reply: %v", err)
	}
	// Declared order, nothing undeclared.
	want := `{"title":"t","titles":["a"],"count":1,"counts":[1,2.5],"ready":true,"flags":[true,false],"owner":{"name":"n","roles":[3]},"leaves":[{"id":"x","sizes":[]}]}`
	var top struct {
		Output json.RawMessage `json:"output"`
	}
	if json.Unmarshal(got, &top) != nil || string(top.Output) != want {
		t.Errorf("stored output = %s\nwant %s", top.Output, want)
	}
	withOutput := func(name, val string) string {
		m := map[string]string{"title": `"t"`, "titles": `[]`, "count": `0`, "counts": `[]`, "ready": `false`, "flags": `[]`, "owner": `{"name":"n","roles":[]}`, "leaves": `[]`}
		m[name] = val
		var parts []string
		for _, f := range listCombos {
			parts = append(parts, `"`+f.Name+`":`+m[f.Name])
		}
		return `{"answer":"Any","output":{` + strings.Join(parts, ",") + `}}`
	}
	if _, err := validateOutput(listCombos, json.RawMessage(withOutput("title", `"t"`))); err != nil {
		t.Fatalf("baseline: %v", err)
	}
	for _, c := range []struct{ field, val, msg string }{
		{"counts", `[1,"x"]`, "item 2 must be a number"},
		{"counts", `3`, "must be a list of numbers"},
		{"flags", `[true,1]`, "item 2 must be yes or no"},
		{"flags", `"yes"`, "must be a list of yes or no values"},
		{"titles", `["a",2]`, "item 2 must be text"},
		{"owner", `[]`, "must be an object"},
		{"owner", `{"name":"n"}`, "`roles` is missing"},
		{"owner", `{"name":"n","roles":["x"]}`, "item 1 must be a number"},
		{"leaves", `{}`, "must be a list of objects"},
		{"leaves", `[{"id":"x"}]`, "item 1: `sizes` is missing"},
		{"leaves", `[1]`, "item 1 must be an object"},
	} {
		_, err := validateOutput(listCombos, json.RawMessage(withOutput(c.field, c.val)))
		if err == nil || !strings.Contains(err.Error(), c.msg) || !strings.Contains(err.Error(), c.field) {
			t.Errorf("%s=%s: err = %v, want %q", c.field, c.val, err, c.msg)
		}
	}
}

func TestListFlagInGraphChecks(t *testing.T) {
	t.Parallel()
	steps := []graphStep{{ID: "s", Name: "Split", OutputFields: listCombos}}
	for _, c := range []struct {
		path    string
		warning bool
	}{
		{"steps.split.output.titles", false}, {"steps.split.output.counts", false}, {"steps.split.output.flags", false},
		{"steps.split.output.leaves", false}, {"steps.split.output.title", true}, {"steps.split.output.owner", true},
	} {
		fe := graphStep{ID: "f", Name: "Each", Kind: kindForEach, ListPath: c.path}
		got := fieldWarnings(fe, newGraphScopes(append([]graphStep{}, append(steps, fe)...)), nil)
		if (len(got) > 0) != c.warning {
			t.Errorf("%s: warnings %+v, want warning=%v", c.path, got, c.warning)
		}
	}
	// A declared output is typed with its list flag, and a drift is a warning.
	outs := []WorkflowDeclaredOutput{{Name: "o", From: "steps.split.output.counts", Type: fieldNumber}}
	if w := outputWarnings(steps, outs); len(w) != 1 {
		t.Errorf("a number output over a number list: %+v", w)
	}
	outs[0].List = true
	if w := outputWarnings(steps, outs); len(w) != 0 {
		t.Errorf("a matching number list: %+v", w)
	}
}

func TestWorkflowOutputInTypeAndList(t *testing.T) {
	t.Parallel()
	steps := []graphStep{{ID: "s", Name: "Split", OutputFields: listCombos}}
	yes, no := true, false
	ok := func(in WorkflowDeclaredOutputIn) []WorkflowDeclaredOutput {
		in.Name, in.Label = "o", "O"
		got, err := cleanWorkflowOutputs([]WorkflowDeclaredOutputIn{in}, steps)
		if err != nil {
			t.Fatalf("%+v: %v", in, err)
		}
		return got
	}
	if g := ok(WorkflowDeclaredOutputIn{From: "steps.split.output.counts", Type: fieldNumber, List: &yes}); g[0].Type != fieldNumber || !g[0].List {
		t.Errorf("number list = %+v", g)
	}
	if g := ok(WorkflowDeclaredOutputIn{From: "steps.split.output.titles", Type: legacyTextList}); g[0].Type != fieldText || !g[0].List {
		t.Errorf("legacy text_list = %+v", g)
	}
	ok(WorkflowDeclaredOutputIn{From: "steps.split.output.titles"})
	for _, in := range []WorkflowDeclaredOutputIn{
		{From: "steps.split.output.counts", Type: fieldNumber, List: &no},
		{From: "steps.split.output.title", Type: legacyTextList},
		{From: "steps.split.output.counts", Type: fieldText, List: &yes},
	} {
		in.Name, in.Label = "o", "O"
		if _, err := cleanWorkflowOutputs([]WorkflowDeclaredOutputIn{in}, steps); err == nil {
			t.Errorf("%+v: a mismatch was accepted", in)
		}
	}
}

func TestEmptyValueEveryCombination(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		f    OutputField
		want string
	}{
		{fld("a", fieldText), `""`}, {lst("a", fieldNumber), `[]`}, {fld("a", fieldNumber), `0`}, {fld("a", fieldYesNo), `false`},
		{listCombos[6], `{"name":"","roles":[]}`}, {listCombos[7], `[]`},
	} {
		if got := string(emptyValue(c.f.Type, c.f.List, c.f.Fields)); got != c.want {
			t.Errorf("%+v = %s, want %s", c.f, got, c.want)
		}
	}
}

// IMM-3274: a step created with the legacy types, or with the new base type and list flag, is returned in the new form.
func TestStepOutputFieldsListFlagOverTheAPI(t *testing.T) {
	rig := newStepRig(t)
	fields := []map[string]any{
		{"name": "legacy_ids", "label": "Legacy ids", "type": "text_list"},
		{"name": "legacy_leaves", "label": "Legacy leaves", "type": "object_list", "fields": []map[string]any{{"name": "tags", "label": "Tags", "type": "text_list"}}},
		{"name": "scores", "label": "Scores", "type": "number", "list": true},
		{"name": "flags", "label": "Flags", "type": "yes_no", "list": true},
		{"name": "owner", "label": "Owner", "type": "object", "fields": []map[string]any{{"name": "roles", "label": "Roles", "type": "number", "list": true}}},
	}
	p := rig.add(rig.flowA, map[string]any{"name": "Split", "answers": lab("Split", "Ready"), "output_fields": fields})
	got := p.OutputFields
	if len(got) != 5 {
		t.Fatalf("created = %+v", got)
	}
	for i, want := range []struct {
		typ  string
		list bool
	}{{fieldText, true}, {fieldObject, true}, {fieldNumber, true}, {fieldYesNo, true}, {fieldObject, false}} {
		if got[i].Type != want.typ || got[i].List != want.list {
			t.Errorf("field %d = %s list=%v, want %s list=%v", i, got[i].Type, got[i].List, want.typ, want.list)
		}
	}
	if !got[1].Fields[0].List || got[1].Fields[0].Type != fieldText || !got[4].Fields[0].List || got[4].Fields[0].Type != fieldNumber {
		t.Errorf("sub fields = %+v / %+v", got[1].Fields, got[4].Fields)
	}
	// A bad list combination is still 422: an object inside an object.
	bad := rig.send(http.MethodPost, rig.path(rig.orgA, rig.flowA, ""), map[string]any{"name": "Bad", "output_fields": []map[string]any{{"name": "a", "label": "A", "type": "object", "fields": []map[string]any{{"name": "b", "label": "B", "type": "object"}}}}})
	if bad.Code != http.StatusUnprocessableEntity {
		t.Errorf("an object in an object: status %d, want 422", bad.Code)
	}
}
