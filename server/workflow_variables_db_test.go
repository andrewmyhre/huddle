package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The variable rules over Postgres (IMM-3233): the step routes under the
// workflow's lock with the inputs read in the same transaction, the workflow
// route's input check, and migration 000130's CHECK.
func TestWorkflowVariablesOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	org, _ := newUUID()
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: org, Slug: "wfv-a", Name: "wfv-a", CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	sctx := noteRequestSession(ctx, &Session{UserID: testSub})
	wfAPI, api := NewWorkflowAPI(pool, nil), NewWorkflowStepAPI(pool, nil)
	in := &CreateWorkflowInput{OrgID: uuidString(org)}
	in.Body.Name = "vars"
	in.Body.Inputs = []WorkflowDeclaredInputIn{{Name: "repo", Label: "Repo"}}
	w, err := wfAPI.Create(sctx, in)
	if err != nil {
		t.Fatal(err)
	}
	flow := w.Body.Workflow.ID
	field := func(name string, variable bool) []OutputField {
		return []OutputField{{Name: name, Label: "X", Type: fieldText, Variable: variable}}
	}
	create := func(name, kind, parent string, yield bool, fields []OutputField) (WorkflowStep, error) {
		in := &CreateWorkflowStepInput{OrgID: uuidString(org), WorkflowID: flow}
		in.Body.Name, in.Body.Kind, in.Body.ParentStepID, in.Body.Yield, in.Body.OutputFields = name, kind, parent, yield, fields
		out, err := api.Create(sctx, in)
		if err != nil {
			return WorkflowStep{}, err
		}
		return out.Body.Step, nil
	}
	patch := func(id string, set func(*PatchWorkflowStepInput)) (WorkflowStep, error) {
		in := &PatchWorkflowStepInput{OrgID: uuidString(org), WorkflowID: flow, StepID: id}
		set(in)
		out, err := api.Patch(sctx, in)
		if err != nil {
			return WorkflowStep{}, err
		}
		return out.Body.Step, nil
	}
	is422 := func(what string, err error, msg string) {
		t.Helper()
		var se interface{ GetStatus() int }
		if !errors.As(err, &se) || se.GetStatus() != http.StatusUnprocessableEntity || !strings.Contains(err.Error(), msg) {
			t.Fatalf("%s: %v, want a 422 with %q", what, err, msg)
		}
	}
	plan, err := create("Plan", "", "", false, field("summary", true))
	if err != nil || len(plan.OutputFields) != 1 || !plan.OutputFields[0].Variable {
		t.Fatalf("a promoted field: %+v %v", plan, err)
	}
	_, err = create("Other", "", "", false, field("summary", true))
	is422("a second variable of the name", err, `step "Plan" already promotes`)
	_, err = create("Other", "", "", false, field("repo", true))
	is422("an input's name", err, `input named "repo"`)
	_, err = create("Other", "", "", false, field("steps", true))
	is422("a reserved name", err, "reserved")
	each, err := create("Each", kindForEach, "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = create("Y", "", each.ID, true, field("y", true))
	is422("a yielding step", err, "yields")
	body, err := create("B", "", each.ID, false, field("inner", true))
	if err != nil {
		t.Fatal(err)
	}
	_, err = patch(body.ID, func(in *PatchWorkflowStepInput) { in.Body.Yield.Sent, in.Body.Yield.Value = true, true })
	is422("yield on a promoting step", err, "yields")
	// The workflow route refuses an input named like a variable.
	pin := &PatchWorkflowInput{OrgID: uuidString(org), WorkflowID: flow}
	pin.Body.Inputs.Sent, pin.Body.Inputs.Value = true, []WorkflowDeclaredInputIn{{Name: "inner", Label: "I"}}
	_, err = wfAPI.Patch(sctx, pin)
	is422("an input named like a body variable", err, `step "B" promotes`)
	// The CHECK holds the yield rule for any other writer.
	if _, err := pool.Exec(ctx, `UPDATE workflow_steps SET yield = true WHERE id = $1`, body.ID); sqlState(err) != "23514" {
		t.Fatalf("yield on a promoting row: %v, want a check violation", err)
	}
	// An unpromoted field on a yielding step passes the CHECK.
	if _, err := create("Y2", "", each.ID, true, field("y", false)); err != nil {
		t.Fatalf("a yielding step with a plain field: %v", err)
	}
}

// A step PATCH promoting x and a workflow PATCH adding an input x, at once:
// both take the workflow's row lock and check against what the other
// committed, so at most one wins and the workflow never holds both.
func TestWorkflowVariableConcurrentPromoteAndInput(t *testing.T) {
	t.Parallel()
	d := newStepDB(t, "wfv-conc")
	wfAPI := NewWorkflowAPI(d.pool, nil)
	for round := 0; round < 20; round++ {
		name := fmt.Sprintf("v%d", round)
		st, err := d.add("s" + name)
		if err != nil {
			t.Fatal(err)
		}
		errs := together(
			func() error {
				in := &PatchWorkflowStepInput{OrgID: uuidString(d.org), WorkflowID: uuidString(d.flow), StepID: st.ID}
				in.Body.OutputFields.Sent, in.Body.OutputFields.Value = true, []OutputField{{Name: name, Label: "X", Type: fieldText, Variable: true}}
				_, err := d.api.Patch(d.ctx, in)
				return err
			},
			func() error {
				in := &PatchWorkflowInput{OrgID: uuidString(d.org), WorkflowID: uuidString(d.flow)}
				in.Body.Inputs.Sent, in.Body.Inputs.Value = true, []WorkflowDeclaredInputIn{{Name: name, Label: "I"}}
				_, err := wfAPI.Patch(d.ctx, in)
				return err
			},
		)
		for i, err := range errs {
			var se interface{ GetStatus() int }
			if err != nil && (!errors.As(err, &se) || se.GetStatus() != http.StatusUnprocessableEntity) {
				t.Fatalf("round %d: call %d: %v, want success or a 422", round, i, err)
			}
		}
		w, err := d.q.GetWorkflow(d.ctx, sqlc.GetWorkflowParams{ID: d.flow, OrganizationID: d.org})
		if err != nil {
			t.Fatal(err)
		}
		hasInput := false
		for _, in := range inputsOf(w.Inputs) {
			hasInput = hasInput || in.Name == name
		}
		var promoted bool
		for _, s := range d.list() {
			for _, f := range s.OutputFields {
				promoted = promoted || (f.Variable && f.Name == name)
			}
		}
		if hasInput && promoted {
			t.Fatalf("round %d: the workflow has both an input and a variable named %q", round, name)
		}
		if (errs[0] == nil) == (errs[1] == nil) {
			t.Fatalf("round %d: errors %v, want exactly one refused", round, errs)
		}
	}
}
