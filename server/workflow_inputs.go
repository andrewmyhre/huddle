package server

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
)

// The declared inputs of a workflow (IMM-3034, epic IMM-3032; owner decision
// 2026-12-04). A workflow declares named inputs and the person starting a run
// fills them in. A step's prompt uses {{name}} placeholders, substituted when
// the run executes the step (the engine, IMM-3035). A required input that is
// missing is refused when the run starts.
//
// They are stored as a jsonb array on the workflow, in the order declared.

const (
	maxWorkflowInputs           = 20
	maxWorkflowInputName        = 40
	maxWorkflowInputLabel       = 100
	maxWorkflowInputDescription = 500
	// maxWorkflowInputValue is the longest value a run takes for one input.
	maxWorkflowInputValue = 10000
)

// workflowInputName is the name rule: a placeholder {{name}} is always one
// token, so a name starts with a letter and holds lowercase letters, digits
// and underscores.
var workflowInputName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// WorkflowDeclaredInput is one declared input.
type WorkflowDeclaredInput struct {
	Name        string `json:"name" pattern:"^[a-z][a-z0-9_]*$" maxLength:"40" doc:"The placeholder name: a prompt writes {{name}}. A lowercase letter, then lowercase letters, digits and underscores, at most 40 characters. Unique in the workflow."`
	Label       string `json:"label" doc:"What the person starting a run sees: 1 to 100 characters once trimmed."`
	Required    bool   `json:"required" doc:"A run cannot start without a value for a required input."`
	Description string `json:"description" doc:"Help for the person filling it in, at most 500 characters; empty when none."`
}

// WorkflowDeclaredInputIn is one entry of the inputs a caller sends.
type WorkflowDeclaredInputIn struct {
	Name        string `json:"name" doc:"The placeholder name: a lowercase letter, then lowercase letters, digits and underscores, at most 40 characters. Unique in the workflow."`
	Label       string `json:"label" doc:"What the person starting a run sees: 1 to 100 characters once trimmed."`
	Required    bool   `json:"required,omitempty" required:"false" doc:"Omitted is false."`
	Description string `json:"description,omitempty" required:"false" doc:"At most 500 characters. Omitted is empty."`
}

// cleanWorkflowInputs validates the list a caller sends: at most 20, unique
// names of the form above, a label of 1 to 100 characters, a description of at
// most 500, and no NUL character anywhere (Postgres jsonb cannot hold one).
func cleanWorkflowInputs(in []WorkflowDeclaredInputIn) ([]WorkflowDeclaredInput, error) {
	if len(in) > maxWorkflowInputs {
		return nil, huma.Error422UnprocessableEntity(fmt.Sprintf("a workflow takes at most %d inputs", maxWorkflowInputs))
	}
	out := make([]WorkflowDeclaredInput, 0, len(in))
	seen := map[string]bool{}
	for i, x := range in {
		where := fmt.Sprintf("inputs[%d]: ", i)
		name, label := x.Name, strings.TrimSpace(x.Label)
		switch {
		case hasNULChar(x.Name) || hasNULChar(x.Label) || hasNULChar(x.Description):
			return nil, huma.Error422UnprocessableEntity(where + "must not contain a NUL character")
		case len(name) > maxWorkflowInputName || !workflowInputName.MatchString(name):
			return nil, huma.Error422UnprocessableEntity(where + "name must be a lowercase letter then lowercase letters, digits or underscores, at most 40 characters")
		case seen[name]:
			return nil, huma.Error422UnprocessableEntity(where + "name " + quote(name) + " is declared twice")
		case utf8.RuneCountInString(label) < 1 || utf8.RuneCountInString(label) > maxWorkflowInputLabel:
			return nil, huma.Error422UnprocessableEntity(where + "label must be 1 to 100 characters")
		case utf8.RuneCountInString(x.Description) > maxWorkflowInputDescription:
			return nil, huma.Error422UnprocessableEntity(where + "description must be at most 500 characters")
		}
		seen[name] = true
		out = append(out, WorkflowDeclaredInput{Name: name, Label: label, Required: x.Required, Description: x.Description})
	}
	return out, nil
}

// inputsJSON is the stored form of the inputs.
func inputsJSON(in []WorkflowDeclaredInput) []byte {
	if in == nil {
		in = []WorkflowDeclaredInput{}
	}
	b, _ := json.Marshal(in) // a slice of plain structs cannot fail
	return b
}

// inputsOf reads the stored form; a damaged value is no inputs.
func inputsOf(raw []byte) []WorkflowDeclaredInput {
	out := []WorkflowDeclaredInput{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &out)
	}
	if out == nil {
		out = []WorkflowDeclaredInput{}
	}
	return out
}
