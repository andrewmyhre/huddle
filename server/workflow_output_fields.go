package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
)

// Declared step outputs (IMM-3176, ADR 0005 section 4.5, D11). A prompt step
// may declare the structured output it returns as named, typed fields. This
// file is the pure part: it checks a declaration, builds the JSON Schema the
// agent is asked to answer in, validates the reply in Go (the schema is only a
// request, the reply is checked here), and types a path into the declared
// fields for the graph check and, later, the pickers.

// Field types. The JSON a field holds is in the comment.
const (
	fieldText   = "text"   // string
	fieldNumber = "number" // number
	fieldYesNo  = "yes_no" // boolean
	fieldObject = "object" // object, one level deep
)

// A field is one of these base types and, with List set (IMM-3274), a list of
// it. The first release stored two list types, text_list and object_list; they
// are still read and accepted (legacyType) and mean text and object with List.
const (
	legacyTextList   = "text_list"
	legacyObjectList = "object_list"
)

// legacyType maps a stored or sent type to a base type and list flag: the
// legacy list types become their base with list set, anything else is kept.
func legacyType(t string, list bool) (string, bool) {
	switch t {
	case legacyTextList:
		return fieldText, true
	case legacyObjectList:
		return fieldObject, true
	}
	return t, list
}

// storedType is the type and list flag a field is written to the database
// with. A rolling deploy runs the previous version beside this one, and that
// version knows only text, number, yes_no, object, text_list and object_list:
// it reads text with list as a scalar text field and panics on a type it does
// not know. So the combinations it understands are stored in their legacy form
// (text and list as text_list, object and list as object_list, no list flag),
// and only a combination that version cannot have (a list of numbers or of
// yes/no values, a single object, a list sub-field of those) is stored in the
// new form. Every write to the database goes through storedType and its
// callers below. API responses and YAML export keep the new form. A later
// release can store the new form once no previous-version pod remains; the
// readers (legacyType) accept both forms either way.
func storedType(t string, list bool) (string, bool) {
	if list {
		switch t {
		case fieldText:
			return legacyTextList, false
		case fieldObject:
			return legacyObjectList, false
		}
	}
	return t, list
}

// storedSubFields is subs in the stored form (storedType), as a copy.
func storedSubFields(subs []OutputSubField) []OutputSubField {
	if subs == nil {
		return nil
	}
	out := make([]OutputSubField, len(subs))
	for i, f := range subs {
		f.Type, f.List = storedType(f.Type, f.List)
		out[i] = f
	}
	return out
}

// storedOutputFields is a declaration in the stored form (storedType), as a copy.
func storedOutputFields(in []OutputField) []OutputField {
	if in == nil {
		return nil
	}
	out := make([]OutputField, len(in))
	for i, f := range in {
		f.Type, f.List = storedType(f.Type, f.List)
		f.Fields = storedSubFields(f.Fields)
		out[i] = f
	}
	return out
}

const (
	maxOutputFields     = 20
	maxOutputFieldName  = 40
	maxOutputFieldLabel = 100
	maxOutputFieldDesc  = 500
	// maxOutputFieldsBytes is the most a declaration may take as JSON.
	maxOutputFieldsBytes = 60000
)

var outputFieldName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// OutputSubField is a field of the objects in an object field. It cannot
// itself be an object: a declaration nests one level.
type OutputSubField struct {
	Name        string `json:"name" doc:"The field's name: a lowercase letter, then lowercase letters, digits and underscores, at most 40 characters. Unique in the object."`
	Label       string `json:"label" doc:"What the field is called to a person: 1 to 100 characters once trimmed."`
	Type        string `json:"type" enum:"text,number,yes_no,text_list" doc:"text (a string), number or yes_no (true or false). The legacy text_list is still accepted and means text with list set."`
	List        bool   `json:"list,omitempty" required:"false" doc:"True when the field is a list of its type. Omitted is false."`
	Description string `json:"description" required:"false" doc:"Tells the agent what to put in the field: at most 500 characters. Empty when there is none."`
}

// UnmarshalJSON reads the legacy text_list as text with List set, so a stored
// declaration or snapshot from before IMM-3274 loads unchanged.
func (s *OutputSubField) UnmarshalJSON(b []byte) error {
	type plain OutputSubField
	p := plain(*s)
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	p.Type, p.List = legacyType(p.Type, p.List)
	*s = OutputSubField(p)
	return nil
}

// OutputField is one declared field of a step's output.
type OutputField struct {
	Name        string           `json:"name" doc:"The field's name: a lowercase letter, then lowercase letters, digits and underscores, at most 40 characters. Unique in the step. Later steps read it as steps.<step>.output.<name>."`
	Label       string           `json:"label" doc:"What the field is called to a person: 1 to 100 characters once trimmed."`
	Type        string           `json:"type" enum:"text,number,yes_no,object,text_list,object_list" doc:"text (a string), number, yes_no (true or false) or object (an object with the fields below). The legacy text_list and object_list are still accepted and mean text and object with list set. Every declared field is required in the agent's reply, but an empty string or an empty list is a valid value."`
	List        bool             `json:"list,omitempty" required:"false" doc:"True when the field is a list of its type (a list of text, of numbers, of yes/no values or of objects). Omitted is false."`
	Description string           `json:"description" required:"false" doc:"Tells the agent what to put in the field: at most 500 characters. Empty when there is none."`
	Fields      []OutputSubField `json:"fields,omitempty" required:"false" doc:"object only: the fields of the object (or of each item of a list of objects), at least 1 and at most 20, of type text, number or yes_no, each optionally a list."`
	// AnswerID ties the field to one outcome (IMM-3195): the field is asked for
	// and required only when the agent picks that answer. Empty applies to every
	// outcome.
	AnswerID string `json:"answer_id,omitempty" required:"false" format:"uuid" doc:"Prompt steps only: the id of one of the step's answers. The field is then part of that answer's outcome: asked for and required only when the agent picks that answer, absent otherwise. Omit for a field every outcome has. 422 for an id that is not one of the step's answers; a step that is created has no answer ids yet, so set it with a patch. Removing an answer removes its fields."`
	// Variable promotes the field to a workflow variable (IMM-3233): later
	// steps read it as {{name}}, the field's name (workflow_variables.go).
	Variable bool `json:"variable,omitempty" required:"false" doc:"Promote the field to a workflow variable (IMM-3233): any later step reads it as {{name}}, the field's name, which resolves as steps.<step>.output.<name> does (the latest finished execution of this step the reading step can see; empty before it has run). A variable of a for-each body step is visible only inside that body. 422 when the name is item, item_index or steps, is the name of one of the workflow's inputs, or is promoted by another field of the workflow, and on a step that yields. Omitted is false."`
}

// UnmarshalJSON reads the legacy text_list and object_list as their base type
// with List set, so a stored declaration or snapshot loads unchanged.
func (f *OutputField) UnmarshalJSON(b []byte) error {
	type plain OutputField
	p := plain(*f)
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	p.Type, p.List = legacyType(p.Type, p.List)
	*f = OutputField(p)
	return nil
}

func validFieldType(t string, nested bool) bool {
	switch t {
	case fieldText, fieldNumber, fieldYesNo:
		return true
	case fieldObject:
		return !nested
	}
	return false
}

// cleanFieldHead trims and checks the name, label and description every field
// has; where is "output field" or "output field x:" for the message.
func cleanFieldHead(where, name, label, desc string) (string, string, string, error) {
	bad := func(msg string) error { return huma.Error422UnprocessableEntity(where + ": " + msg) }
	name = strings.TrimSpace(name)
	label = strings.TrimSpace(label)
	desc = strings.TrimSpace(desc)
	switch {
	case len(name) > maxOutputFieldName || !outputFieldName.MatchString(name):
		return "", "", "", bad("name " + quote(name) + " must be a lowercase letter, then lowercase letters, digits or underscores, at most 40 characters")
	case label == "" || utf8.RuneCountInString(label) > maxOutputFieldLabel:
		return "", "", "", bad("the label must be 1 to 100 characters")
	case utf8.RuneCountInString(desc) > maxOutputFieldDesc:
		return "", "", "", bad("the description must be at most 500 characters")
	case hasNULChar(label) || hasNULChar(desc):
		return "", "", "", bad("must not contain a NUL character")
	}
	return name, label, desc, nil
}

// cleanOutputFields checks a step's declaration and returns it trimmed, never nil.
func cleanOutputFields(in []OutputField) ([]OutputField, error) {
	if len(in) > maxOutputFields {
		return nil, huma.Error422UnprocessableEntity("a step declares at most 20 output fields")
	}
	out := make([]OutputField, 0, len(in))
	seen := map[string]bool{}
	for i, f := range in {
		where := "output_fields[" + strconv.Itoa(i) + "]"
		name, label, desc, err := cleanFieldHead(where, f.Name, f.Label, f.Description)
		if err != nil {
			return nil, err
		}
		where = "output field " + quote(name)
		if seen[name] {
			return nil, huma.Error422UnprocessableEntity(where + " is declared twice")
		}
		seen[name] = true
		typ, list := legacyType(f.Type, f.List)
		if !validFieldType(typ, false) {
			return nil, huma.Error422UnprocessableEntity(where + ": type must be one of text, number, yes_no, object")
		}
		c := OutputField{Name: name, Label: label, Type: typ, List: list, Description: desc, Variable: f.Variable}
		if a := strings.TrimSpace(f.AnswerID); a != "" {
			id, err := parseUUID(a)
			if err != nil || !id.Valid {
				return nil, huma.Error422UnprocessableEntity(where + ": answer_id is not a uuid")
			}
			c.AnswerID = uuidString(id)
		}
		if typ != fieldObject {
			if len(f.Fields) > 0 {
				return nil, huma.Error422UnprocessableEntity(where + ": only an object field has fields")
			}
			out = append(out, c)
			continue
		}
		if len(f.Fields) == 0 {
			return nil, huma.Error422UnprocessableEntity(where + ": an object needs at least one field")
		}
		if len(f.Fields) > maxOutputFields {
			return nil, huma.Error422UnprocessableEntity(where + ": an object has at most 20 fields")
		}
		subSeen := map[string]bool{}
		for j, s := range f.Fields {
			sw := where + " field " + strconv.Itoa(j)
			sn, sl, sd, err := cleanFieldHead(sw, s.Name, s.Label, s.Description)
			if err != nil {
				return nil, err
			}
			sw = where + " field " + quote(sn)
			if subSeen[sn] {
				return nil, huma.Error422UnprocessableEntity(sw + " is declared twice")
			}
			subSeen[sn] = true
			st, sList := legacyType(s.Type, s.List)
			if st == fieldObject || st == legacyObjectList {
				return nil, huma.Error422UnprocessableEntity(sw + ": an object cannot hold another object; declare it with fields of text, number or yes_no, each of which may be a list")
			}
			if !validFieldType(st, true) {
				return nil, huma.Error422UnprocessableEntity(sw + ": type must be one of text, number, yes_no")
			}
			c.Fields = append(c.Fields, OutputSubField{Name: sn, Label: sl, Type: st, List: sList, Description: sd})
		}
		out = append(out, c)
	}
	// The table holds 64 KiB (pg_column_size); stay well under it so the write is a 422, not a 500.
	if b, _ := json.Marshal(out); len(b) > maxOutputFieldsBytes {
		return nil, huma.Error422UnprocessableEntity("the output declaration is too large: shorten the labels and descriptions or declare fewer fields")
	}
	return out, nil
}

// outputFieldsJSON is the stored form of a declaration.
func outputFieldsJSON(f []OutputField) []byte {
	if len(f) == 0 {
		return []byte("[]")
	}
	b, _ := json.Marshal(storedOutputFields(f)) // plain strings and slices cannot fail
	return b
}

// outputFieldsOf reads the stored form; a damaged value declares nothing.
func outputFieldsOf(raw []byte) []OutputField {
	out := []OutputField{}
	if len(raw) > 0 {
		if json.Unmarshal(raw, &out) != nil || out == nil {
			return []OutputField{}
		}
	}
	return out
}

// fieldSchema is the JSON Schema of one field's value: its base type, as an
// array of it when list is set.
func fieldSchema(typ string, list bool, desc string, subs []OutputSubField) map[string]any {
	var item map[string]any
	switch typ {
	case fieldText:
		item = map[string]any{"type": "string"}
	case fieldNumber:
		item = map[string]any{"type": "number"}
	case fieldYesNo:
		item = map[string]any{"type": "boolean"}
	case fieldObject:
		props := map[string]any{}
		names := make([]string, 0, len(subs))
		for _, f := range subs {
			props[f.Name] = fieldSchema(f.Type, f.List, fieldHint(f.Label, f.Description), nil)
			names = append(names, f.Name)
		}
		item = map[string]any{"type": "object", "properties": props, "required": names, "additionalProperties": false}
	}
	s := item
	if list {
		s = map[string]any{"type": "array", "items": item}
	}
	if desc != "" {
		s["description"] = desc
	}
	return s
}

// fieldHint is what the agent is told a field is for: the description, else the label.
func fieldHint(label, desc string) string {
	if desc != "" {
		return desc
	}
	return label
}

// hasAnswerFields reports whether any field belongs to one answer (IMM-3195).
func hasAnswerFields(fields []OutputField) bool {
	for _, f := range fields {
		if f.AnswerID != "" {
			return true
		}
	}
	return false
}

// outcomeFields are the fields of the outcome whose answer id is answerID
// (IMM-3195): the shared fields and that answer's own, in declaration order.
// "" (Any, or an answer with no id) is the shared fields only.
func outcomeFields(fields []OutputField, answerID string) []OutputField {
	out := make([]OutputField, 0, len(fields))
	for _, f := range fields {
		if f.AnswerID == "" || (answerID != "" && f.AnswerID == answerID) {
			out = append(out, f)
		}
	}
	return out
}

// checkFieldAnswers refuses a field whose answer_id is not one of answerIDs,
// the step's answers (IMM-3195). gate is true for an approval step, whose
// fields a person fills in and cannot belong to an answer.
func checkFieldAnswers(fields []OutputField, answerIDs []string, gate bool) error {
	have := make(map[string]bool, len(answerIDs))
	for _, id := range answerIDs {
		have[id] = true
	}
	for _, f := range fields {
		switch {
		case f.AnswerID == "":
		case gate:
			return huma.Error422UnprocessableEntity("output field " + quote(f.Name) + ": only a prompt step's fields may belong to an answer")
		case !have[f.AnswerID]:
			return huma.Error422UnprocessableEntity("output field " + quote(f.Name) + ": answer_id is not one of the step's answers")
		}
	}
	return nil
}

// pruneFieldAnswers drops the fields of answers that are not in answerIDs: a
// removed answer takes its fields with it (IMM-3195).
func pruneFieldAnswers(fields []OutputField, answerIDs []string) []OutputField {
	have := make(map[string]bool, len(answerIDs))
	for _, id := range answerIDs {
		have[id] = true
	}
	out := make([]OutputField, 0, len(fields))
	for _, f := range fields {
		if f.AnswerID == "" || have[f.AnswerID] {
			out = append(out, f)
		}
	}
	return out
}

// settleFieldAnswers is the declaration a patch leaves (IMM-3195). before is
// the step's answer ids, after those the patch keeps, and sent says the patch
// sent output_fields. A field of an answer the patch removes goes with it,
// whether the fields were sent or kept: the classic editor sends both and
// does not show answer_id, so it cannot leave such a field out itself. A sent
// field that names an id that was never one of the step's answers, or a gate's
// field that names any, is a 422.
func settleFieldAnswers(fields []OutputField, before, after []string, sent, gate bool) ([]OutputField, error) {
	if sent {
		known := append(append(make([]string, 0, len(before)+len(after)), before...), after...)
		if err := checkFieldAnswers(fields, known, gate); err != nil {
			return nil, err
		}
	}
	return pruneFieldAnswers(fields, after), nil
}

// checkStepSchema builds the reply schema a run of a prompt step with these
// answers and fields would send, and refuses it as the engine would at launch
// (IMM-3195): shared fields are repeated in every outcome, so a declaration
// that fits the field caps can still make a schema over maxOutputSchemaBytes.
func checkStepSchema(ctx context.Context, kind string, answers []StepAnswer, fields []OutputField) error {
	if kind != kindPrompt || len(fields) == 0 {
		return nil
	}
	raw, err := stepSchema(&RunSnapshotStep{Kind: kind, Answers: answers, OutputFields: fields})
	if err == nil {
		_, err = checkOutputSchema(ctx, raw)
	}
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return huma.Error422UnprocessableEntity("the step's output fields make a reply schema a run cannot send (" + err.Error() + "): use shorter descriptions or fewer fields")
	}
	return nil
}

// outcomesOutputSchema is the JSON Schema of the output of a step whose fields
// belong to answers (IMM-3195). The harness hands the reply schema to the API as
// a tool's input schema, whose root may not be a oneOf, anyOf or allOf, and
// oneOf is rewritten for a schema with patterns, so the choice is made under
// output instead: an anyOf of one object per outcome, each with exactly its
// fields (the shared ones and the answer's own) and described by the answers
// it is for. The schema cannot tie the variant to the answer; validateOutcome
// does, in Go. Answers with no fields of their own share the variant of Any.
func outcomesOutputSchema(fields []OutputField, answers []StepAnswer) map[string]any {
	shared := []string{quote(anyAnswer)}
	var variants []any
	for _, a := range answers {
		own := false
		for _, f := range fields {
			if f.AnswerID != "" && f.AnswerID == a.ID {
				own = true
				break
			}
		}
		if !own {
			shared = append(shared, quote(a.Label))
			continue
		}
		v := declaredOutputSchema(outcomeFields(fields, a.ID))
		v["description"] = "The output when the answer is " + quote(a.Label) + ": exactly these fields."
		variants = append(variants, v)
	}
	v := declaredOutputSchema(outcomeFields(fields, ""))
	v["description"] = "The output when the answer is " + strings.Join(shared, " or ") + ": exactly these fields."
	variants = append(variants, v)
	return map[string]any{
		"anyOf":       variants,
		"description": "The values the next steps need: the fields of the outcome the answer names.",
	}
}

// declaredOutputSchema is the JSON Schema of the output object a step with declared
// fields returns: every field is a required property, and no other is allowed.
func declaredOutputSchema(fields []OutputField) map[string]any {
	props := map[string]any{}
	names := make([]string, 0, len(fields))
	for _, f := range fields {
		props[f.Name] = fieldSchema(f.Type, f.List, fieldHint(f.Label, f.Description), f.Fields)
		names = append(names, f.Name)
	}
	return map[string]any{
		"type": "object", "properties": props, "required": names, "additionalProperties": false,
		"description": "The values the next steps need, exactly these fields.",
	}
}

// typeName is how a type reads in a failure message.
func typeName(t string, list bool) string {
	t, list = legacyType(t, list)
	if list {
		switch t {
		case fieldText:
			return "a list of text"
		case fieldNumber:
			return "a list of numbers"
		case fieldYesNo:
			return "a list of yes or no values"
		case fieldObject:
			return "a list of objects"
		}
		return "a list of " + t
	}
	switch t {
	case fieldText:
		return "text"
	case fieldNumber:
		return "a number"
	case fieldYesNo:
		return "yes or no (true or false)"
	case fieldObject:
		return "an object"
	}
	return t
}

// checkValue reports why raw is not a value of the base type typ (one value,
// not a list), "" when it is.
func checkValue(typ string, raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	switch typ {
	case fieldText:
		if len(raw) == 0 || raw[0] != '"' {
			return "must be text"
		}
	case fieldNumber:
		var n float64 // overflowing float64 (1e999) is an error here
		if len(raw) == 0 || (raw[0] != '-' && (raw[0] < '0' || raw[0] > '9')) || json.Unmarshal(raw, &n) != nil {
			return "must be a number"
		}
	case fieldYesNo:
		if string(raw) != "true" && string(raw) != "false" {
			return "must be yes or no (true or false)"
		}
	case fieldObject:
		if len(raw) == 0 || raw[0] != '{' {
			return "must be an object"
		}
	}
	return ""
}

// validateValue checks raw against a field of base type typ (a list of it when
// list is set; subs are an object's fields) and returns it cleaned: an
// object keeps only its declared fields, in declaration order. what names the
// value for a failure ("output field `leaves`").
func validateValue(typ string, list bool, subs []OutputSubField, raw json.RawMessage, what string) (json.RawMessage, error) {
	raw = bytes.TrimSpace(raw)
	if !list {
		return validateOne(typ, subs, raw, what)
	}
	if len(raw) == 0 || raw[0] != '[' {
		return nil, fmt.Errorf("%s must be %s", what, typeName(typ, true))
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("%s must be %s", what, typeName(typ, true))
	}
	if typ != fieldObject {
		for i, it := range items {
			if msg := checkValue(typ, it); msg != "" {
				return nil, fmt.Errorf("%s item %d %s", what, i+1, msg)
			}
		}
		return raw, nil
	}
	out := make([]json.RawMessage, 0, len(items))
	for i, it := range items {
		c, err := validateOne(typ, subs, bytes.TrimSpace(it), fmt.Sprintf("%s item %d", what, i+1))
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	b, _ := json.Marshal(out)
	return b, nil
}

// validateOne checks a single value; what names it, and an object's own fields
// are reported as "<what>: `field` ...".
func validateOne(typ string, subs []OutputSubField, raw json.RawMessage, what string) (json.RawMessage, error) {
	if msg := checkValue(typ, raw); msg != "" {
		return nil, fmt.Errorf("%s %s", what, msg)
	}
	if typ != fieldObject {
		return raw, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return nil, fmt.Errorf("%s must be an object", what)
	}
	var b bytes.Buffer
	b.WriteByte('{')
	for i, f := range subs {
		v, ok := obj[f.Name]
		if !ok {
			return nil, fmt.Errorf("%s: `%s` is missing", what, f.Name)
		}
		c, err := validateValue(f.Type, f.List, nil, v, what+": `"+f.Name+"`")
		if err != nil {
			return nil, err
		}
		if i > 0 {
			b.WriteByte(',')
		}
		name, _ := json.Marshal(f.Name)
		b.Write(name)
		b.WriteByte(':')
		b.Write(c)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// validateOutput checks the stored reply {answer, output} of a step that
// declares fields. The output must be an object holding every declared field
// with a value of its type; an empty string or list is fine. It returns the
// reply with its output reduced to the declared fields (anything else the agent
// added is dropped), in declaration order. The error names the field.
func validateOutput(fields []OutputField, reply json.RawMessage) (json.RawMessage, error) {
	if len(fields) == 0 {
		return reply, nil
	}
	return validateFields(fields, reply)
}

// validateOutcome checks the reply of a step that declares fields against the
// outcome of the answer it chose, answerID ("" for Any) (IMM-3195): the shared
// fields and that answer's own must be there, another answer's are not asked
// for and, like anything undeclared, are dropped.
func validateOutcome(fields []OutputField, answerID string, reply json.RawMessage) (json.RawMessage, error) {
	if len(fields) == 0 {
		return reply, nil
	}
	return validateFields(outcomeFields(fields, answerID), reply)
}

// validateFields is validateOutput for a non-empty declaration, or for the
// outcome of an answer, which may have no fields (the output is then {}).
func validateFields(fields []OutputField, reply json.RawMessage) (json.RawMessage, error) {
	top := map[string]json.RawMessage{}
	if len(bytes.TrimSpace(reply)) > 0 {
		if err := json.Unmarshal(reply, &top); err != nil || top == nil {
			return nil, fmt.Errorf("its reply is not a JSON object")
		}
	}
	var obj map[string]json.RawMessage
	if raw, ok := top["output"]; ok {
		if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
			return nil, fmt.Errorf("its output is not an object with the declared fields")
		}
	}
	var clean bytes.Buffer
	clean.WriteByte('{')
	for i, f := range fields {
		raw, ok := obj[f.Name]
		what := "output field `" + f.Name + "`"
		if !ok {
			return nil, fmt.Errorf("%s is missing", what)
		}
		raw, err := validateValue(f.Type, f.List, f.Fields, raw, what)
		if err != nil {
			return nil, err
		}
		if i > 0 {
			clean.WriteByte(',')
		}
		name, _ := json.Marshal(f.Name)
		clean.Write(name)
		clean.WriteByte(':')
		clean.Write(raw)
	}
	clean.WriteByte('}')
	top["output"] = clean.Bytes()
	return json.Marshal(top)
}

// outputPathType is the type of a path into a step's declared output: the path
// starts at the field name (steps.<step>.output.<path>). A field is its
// declared base type and list flag; an index into a list is the item, of the
// same base type and not a list. An object, or an item of a list of objects,
// is followed by one of its fields. ok is false when the path leads to
// something the step does not declare.
func outputPathType(fields []OutputField, path []string) (typ string, list, ok bool) {
	cur := fieldObject
	var subs []OutputSubField
	top := true
	for _, seg := range path {
		switch {
		case cur == fieldObject && !list && top:
			found := false
			for _, f := range fields {
				if f.Name == seg {
					cur, list, subs, found = f.Type, f.List, f.Fields, true
					break
				}
			}
			if !found {
				return "", false, false
			}
			top = false
		case cur == fieldObject && !list:
			found := false
			for _, f := range subs {
				if f.Name == seg {
					cur, list, subs, found = f.Type, f.List, nil, true
					break
				}
			}
			if !found {
				return "", false, false
			}
		case list && pathIndex.MatchString(seg):
			list = false
		default:
			return "", false, false
		}
	}
	return cur, list, true
}
