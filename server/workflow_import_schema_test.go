package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
)

// bigOutcomesDoc is a workflow file whose one prompt step fits every field cap
// but makes a reply schema over maxOutputSchemaBytes: a shared list of objects
// with long descriptions, repeated in the outcome of each answer that has a
// field of its own (IMM-3198). shared moves every field to the shared outcome,
// which fits.
func bigOutcomesDoc(shared bool) WorkflowDoc {
	long := strings.Repeat("d", 500)
	list := DocOutputField{Name: "items", Label: "Items", Type: fieldObject, List: true}
	for i := 0; i < maxOutputFields; i++ {
		list.Fields = append(list.Fields, DocOutputSub{Name: fmt.Sprintf("s%d", i), Label: "S", Type: fieldText, Description: long})
	}
	step := DocStep{Key: "big", Name: "Big", Prompt: "p", OutputFields: []DocOutputField{list}}
	for i := 0; i < maxOutputFields-1; i++ {
		label := fmt.Sprintf("A%d", i)
		step.Answers = append(step.Answers, DocAnswer{Key: fmt.Sprintf("a%d", i), Label: label})
		f := DocOutputField{Name: fmt.Sprintf("f%d", i), Label: "F", Type: fieldText}
		if !shared {
			f.Answer = label
		}
		step.OutputFields = append(step.OutputFields, f)
	}
	return WorkflowDoc{Version: 1, Name: "Big", Steps: []DocStep{{Key: "first", Name: "First", Prompt: "p"}, step}}
}

func TestCheckImportSchemas(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	plan := func(shared bool) *importPlan {
		t.Helper()
		raw, err := marshalDoc(bigOutcomesDoc(shared))
		if err != nil {
			t.Fatal(err)
		}
		doc, probs := ImportWorkflowYAML(raw)
		if len(probs) > 0 {
			t.Fatalf("the file is refused before the schema check: %v", probs)
		}
		p, probs, err := planImport(doc, yid(7), "me", nil, nil, "Big")
		if err != nil || len(probs) > 0 {
			t.Fatalf("%v %v", err, probs)
		}
		return p
	}
	if probs, err := checkImportSchemas(ctx, plan(true)); err != nil || len(probs) > 0 {
		t.Errorf("the same fields shared: %v %v", probs, err)
	}
	// An oversized schema is one more problem of the file, refused with the
	// same 400 and problem list as every other import problem (IMM-3198).
	probs, err := checkImportSchemas(ctx, plan(false))
	if err != nil || len(probs) != 1 {
		t.Fatalf("an oversized schema: %v %v, want one problem", probs, err)
	}
	if p := probs[0]; p.Path != "steps[1].output_fields" || !strings.Contains(p.Message, `"Big"`) || !strings.Contains(p.Message, "reply schema") {
		t.Errorf("problem = %+v, want the second step's output_fields naming the step", p)
	}
	err = importProblems(probs)
	var se huma.StatusError
	if !errors.As(err, &se) || se.GetStatus() != http.StatusBadRequest {
		t.Fatalf("refusal = %v, want a 400", err)
	}
	var em *huma.ErrorModel
	if !errors.As(err, &em) || len(em.Errors) != 1 || em.Errors[0].Location != "body.steps[1].output_fields" {
		t.Errorf("error details = %+v, want the second step's output_fields", em)
	}
}
