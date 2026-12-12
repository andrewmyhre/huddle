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
	fieldText       = "text"        // string
	fieldNumber     = "number"      // number
	fieldYesNo      = "yes_no"      // boolean
	fieldTextList   = "text_list"   // array of strings
	fieldObjectList = "object_list" // array of objects, one level deep
)

const (
	maxOutputFields     = 20
	maxOutputFieldName  = 40
	maxOutputFieldLabel = 100
	maxOutputFieldDesc  = 500
	// maxOutputFieldsBytes is the most a declaration may take as JSON.
	maxOutputFieldsBytes = 60000
)

var outputFieldName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// OutputSubField is a field of the objects in an object_list field. It cannot
// itself be a list of objects: a declaration nests one level.
type OutputSubField struct {
	Name        string `json:"name" doc:"The field's name: a lowercase letter, then lowercase letters, digits and underscores, at most 40 characters. Unique in the object."`
	Label       string `json:"label" doc:"What the field is called to a person: 1 to 100 characters once trimmed."`
	Type        string `json:"type" enum:"text,number,yes_no,text_list" doc:"text (a string), number, yes_no (true or false) or text_list (a list of strings)."`
	Description string `json:"description" required:"false" doc:"Tells the agent what to put in the field: at most 500 characters. Empty when there is none."`
}

// OutputField is one declared field of a step's output.
type OutputField struct {
	Name        string           `json:"name" doc:"The field's name: a lowercase letter, then lowercase letters, digits and underscores, at most 40 characters. Unique in the step. Later steps read it as steps.<step>.output.<name>."`
	Label       string           `json:"label" doc:"What the field is called to a person: 1 to 100 characters once trimmed."`
	Type        string           `json:"type" enum:"text,number,yes_no,text_list,object_list" doc:"text (a string), number, yes_no (true or false), text_list (a list of strings) or object_list (a list of objects with the fields below). Every declared field is required in the agent's reply, but an empty string or an empty list is a valid value."`
	Description string           `json:"description" required:"false" doc:"Tells the agent what to put in the field: at most 500 characters. Empty when there is none."`
	Fields      []OutputSubField `json:"fields,omitempty" required:"false" doc:"object_list only: the fields of each object, at least 1 and at most 20, of type text, number, yes_no or text_list."`
	// AnswerID ties the field to one outcome (IMM-3195): the field is asked for
	// and required only when the agent picks that answer. Empty applies to every
	// outcome.
	AnswerID string `json:"answer_id,omitempty" required:"false" format:"uuid" doc:"Prompt steps only: the id of one of the step's answers. The field is then part of that answer's outcome: asked for and required only when the agent picks that answer, absent otherwise. Omit for a field every outcome has. 422 for an id that is not one of the step's answers; a step that is created has no answer ids yet, so set it with a patch. Removing an answer removes its fields."`
	// Variable promotes the field to a workflow variable (IMM-3233): later
	// steps read it as {{name}}, the field's name (workflow_variables.go).
	Variable bool `json:"variable,omitempty" required:"false" doc:"Promote the field to a workflow variable (IMM-3233): any later step reads it as {{name}}, the field's name, which resolves as steps.<step>.output.<name> does (the latest finished execution of this step the reading step can see; empty before it has run). A variable of a for-each body step is visible only inside that body. 422 when the name is item, item_index or steps, is the name of one of the workflow's inputs, or is promoted by another field of the workflow, and on a step that yields. Omitted is false."`
}

func validFieldType(t string, nested bool) bool {
	switch t {
	case fieldText, fieldNumber, fieldYesNo, fieldTextList:
		return true
	case fieldObjectList:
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
		if !validFieldType(f.Type, false) {
			return nil, huma.Error422UnprocessableEntity(where + ": type must be one of text, number, yes_no, text_list, object_list")
		}
		c := OutputField{Name: name, Label: label, Type: f.Type, Description: desc, Variable: f.Variable}
		if a := strings.TrimSpace(f.AnswerID); a != "" {
			id, err := parseUUID(a)
			if err != nil || !id.Valid {
				return nil, huma.Error422UnprocessableEntity(where + ": answer_id is not a uuid")
			}
			c.AnswerID = uuidString(id)
		}
		if f.Type != fieldObjectList {
			if len(f.Fields) > 0 {
				return nil, huma.Error422UnprocessableEntity(where + ": only an object_list field has fields")
			}
			out = append(out, c)
			continue
		}
		if len(f.Fields) == 0 {
			return nil, huma.Error422UnprocessableEntity(where + ": a list of objects needs at least one field for the objects")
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
			if s.Type == fieldObjectList {
				return nil, huma.Error422UnprocessableEntity(sw + ": a list of objects cannot hold another list of objects; declare it with fields of text, number, yes_no or text_list")
			}
			if !validFieldType(s.Type, true) {
				return nil, huma.Error422UnprocessableEntity(sw + ": type must be one of text, number, yes_no, text_list")
			}
			c.Fields = append(c.Fields, OutputSubField{Name: sn, Label: sl, Type: s.Type, Description: sd})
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
	b, _ := json.Marshal(f) // plain strings and slices cannot fail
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

// fieldSchema is the JSON Schema of one field's value.
func fieldSchema(typ, desc string, subs []OutputSubField) map[string]any {
	var s map[string]any
	switch typ {
	case fieldText:
		s = map[string]any{"type": "string"}
	case fieldNumber:
		s = map[string]any{"type": "number"}
	case fieldYesNo:
		s = map[string]any{"type": "boolean"}
	case fieldTextList:
		s = map[string]any{"type": "array", "items": map[string]any{"type": "string"}}
	case fieldObjectList:
		props := map[string]any{}
		names := make([]string, 0, len(subs))
		for _, f := range subs {
			props[f.Name] = fieldSchema(f.Type, fieldHint(f.Label, f.Description), nil)
			names = append(names, f.Name)
		}
		s = map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": props, "required": names, "additionalProperties": false}}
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
		props[f.Name] = fieldSchema(f.Type, fieldHint(f.Label, f.Description), f.Fields)
		names = append(names, f.Name)
	}
	return map[string]any{
		"type": "object", "properties": props, "required": names, "additionalProperties": false,
		"description": "The values the next steps need, exactly these fields.",
	}
}

// typeName is how a type reads in a failure message.
func typeName(t string) string {
	switch t {
	case fieldText:
		return "text"
	case fieldNumber:
		return "a number"
	case fieldYesNo:
		return "yes or no (true or false)"
	case fieldTextList:
		return "a list of text"
	case fieldObjectList:
		return "a list of objects"
	}
	return t
}

// checkValue reports why raw is not a value of type typ, "" when it is.
func checkValue(typ string, raw json.RawMessage, subs []OutputSubField) string {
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
	case fieldTextList, fieldObjectList:
		if len(raw) == 0 || raw[0] != '[' {
			return "must be " + typeName(typ)
		}
	}
	return ""
}

// validateObject checks an object's fields against the declaration and returns
// it with only the declared fields. what prefixes a failure ("output field
// `leaves` item 3: ").
func validateObject(obj map[string]json.RawMessage, fields []OutputSubField, what string) (map[string]json.RawMessage, error) {
	out := make(map[string]json.RawMessage, len(fields))
	for _, f := range fields {
		raw, ok := obj[f.Name]
		if !ok {
			return nil, fmt.Errorf("%s`%s` is missing", what, f.Name)
		}
		if msg := checkValue(f.Type, raw, nil); msg != "" {
			return nil, fmt.Errorf("%s`%s` %s", what, f.Name, msg)
		}
		if f.Type == fieldTextList {
			if err := checkTextItems(raw, what+"`"+f.Name+"`"); err != nil {
				return nil, err
			}
		}
		out[f.Name] = raw
	}
	return out, nil
}

// checkTextItems requires every item of a JSON array to be a string.
func checkTextItems(raw json.RawMessage, what string) error {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return fmt.Errorf("%s must be a list of text", what)
	}
	for i, it := range items {
		if msg := checkValue(fieldText, it, nil); msg != "" {
			return fmt.Errorf("%s item %d %s", what, i+1, msg)
		}
	}
	return nil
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
		if msg := checkValue(f.Type, raw, nil); msg != "" {
			return nil, fmt.Errorf("%s %s", what, msg)
		}
		switch f.Type {
		case fieldTextList:
			if err := checkTextItems(raw, what); err != nil {
				return nil, err
			}
		case fieldObjectList:
			var items []json.RawMessage
			if err := json.Unmarshal(raw, &items); err != nil {
				return nil, fmt.Errorf("%s must be a list of objects", what)
			}
			cleaned := make([]map[string]json.RawMessage, 0, len(items))
			for j, it := range items {
				var o map[string]json.RawMessage
				if err := json.Unmarshal(it, &o); err != nil || o == nil {
					return nil, fmt.Errorf("%s item %d must be an object", what, j+1)
				}
				c, err := validateObject(o, f.Fields, fmt.Sprintf("%s item %d: ", what, j+1))
				if err != nil {
					return nil, err
				}
				cleaned = append(cleaned, c)
			}
			// Declared order inside each object.
			ordered := make([]json.RawMessage, 0, len(cleaned))
			for _, c := range cleaned {
				ordered = append(ordered, orderedObject(f.Fields, c))
			}
			b, _ := json.Marshal(ordered)
			raw = b
		}
		if i > 0 {
			clean.WriteByte(',')
		}
		name, _ := json.Marshal(f.Name)
		clean.Write(name)
		clean.WriteByte(':')
		clean.Write(bytes.TrimSpace(raw))
	}
	clean.WriteByte('}')
	top["output"] = clean.Bytes()
	return json.Marshal(top)
}

// orderedObject writes an object's declared fields in declaration order.
func orderedObject(fields []OutputSubField, o map[string]json.RawMessage) json.RawMessage {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, f := range fields {
		if i > 0 {
			b.WriteByte(',')
		}
		name, _ := json.Marshal(f.Name)
		b.Write(name)
		b.WriteByte(':')
		b.Write(bytes.TrimSpace(o[f.Name]))
	}
	b.WriteByte('}')
	return b.Bytes()
}

// outputPathType is the type of a path into a step's declared output: the path
// starts at the field name (steps.<step>.output.<path>). A field is its
// declared type; an index into a list is the item, text for a text_list and
// "object" for an object_list, whose fields follow. ok is false when the path
// leads to something the step does not declare.
func outputPathType(fields []OutputField, path []string) (typ string, ok bool) {
	const object = "object"
	cur := object
	var subs []OutputSubField
	top := true
	for _, seg := range path {
		switch {
		case cur == object && top:
			found := false
			for _, f := range fields {
				if f.Name == seg {
					cur, subs, found = f.Type, f.Fields, true
					break
				}
			}
			if !found {
				return "", false
			}
			top = false
		case cur == object:
			found := false
			for _, f := range subs {
				if f.Name == seg {
					cur, subs, found = f.Type, nil, true
					break
				}
			}
			if !found {
				return "", false
			}
		case (cur == fieldTextList || cur == fieldObjectList) && pathIndex.MatchString(seg):
			if cur == fieldTextList {
				cur = fieldText
			} else {
				cur = object
			}
		default:
			return "", false
		}
	}
	return cur, true
}
