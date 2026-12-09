package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// pgWorkflowStore.Import and Graph over the real test Postgres (IMM-3082):
// the whole file in one transaction, read back and exported, and a failure
// part-way leaving no row. Runs only where HUDDLE_TEST_DATABASE_URL is set (CI).

const richImportFixture = `version: 1
name: Rich flow
inputs:
  - name: issue
    label: Issue
    required: true
steps:
  - key: assess
    name: Assess
    prompt: Look at {{issue}}.
    canvas:
      x: 10
      "y": 20
    output_fields:
      - name: children
        label: Children
        type: text_list
    answers:
      - key: split
        label: Split
        next: [fan, helper_call]
      - key: stop
        label: Stop
        next: []
    next: fan
  - key: fan
    name: Fan
    kind: for_each
    workflow: Rich flow
    list: steps.assess.output.children
    concurrency: 2
    inputs:
      issue: "{{item}}"
    next: helper_call
  - key: helper_call
    name: Helper call
    kind: sub_workflow
    workflow: Helper
    inputs:
      issue: "{{issue}}"
    next: done
  - key: done
    name: Done
    kind: join
`

func TestWorkflowImportOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	orgID, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: orgID, Slug: "wf-import", Name: "wf-import", CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	org := uuidString(orgID)
	api := NewWorkflowAPI(pool, nil)
	sctx := noteRequestSession(ctx, &Session{UserID: testSub})
	cin := &CreateWorkflowInput{OrgID: org}
	cin.Body.Name = "Helper"
	if _, err := api.Create(sctx, cin); err != nil {
		t.Fatal(err)
	}
	imp := func(yaml string) (Workflow, error) {
		out, err := api.Import(sctx, &ImportWorkflowInput{OrgID: org, RawBody: []byte(yaml)})
		if err != nil {
			return Workflow{}, err
		}
		return out.Body.Workflow, nil
	}
	export := func(w Workflow) string {
		out, err := api.Export(sctx, &ExportWorkflowInput{OrgID: org, WorkflowID: w.ID})
		if err != nil {
			t.Fatal(err)
		}
		return string(out.Body)
	}
	count := func(table string) int {
		var n int
		query := "SELECT count(*) FROM " + table + " t WHERE t.organization_id = $1"
		if table != "workflows" {
			query = "SELECT count(*) FROM " + table + " t JOIN workflows w ON w.id = t.workflow_id WHERE w.organization_id = $1"
		}
		if err := pool.QueryRow(ctx, query, orgID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// A canonical file round trips byte for byte through the real store.
	w, err := imp(importFixture)
	if err != nil {
		t.Fatal(err)
	}
	if got := export(w); got != importFixture {
		t.Fatalf("export differs:\n%s", got)
	}

	// Every kind, parallel links, End, inputs, output_fields and a self-call.
	rich, err := imp(richImportFixture)
	if err != nil {
		t.Fatal(err)
	}
	e1 := export(rich)
	for _, want := range []string{"kind: for_each", "kind: sub_workflow", "kind: join", "next: [fan, helper_call]", "next: []", "output_fields:", "workflow: Rich flow", "workflow: Helper", "concurrency: 2"} {
		if !strings.Contains(e1, want) {
			t.Errorf("export lacks %q:\n%s", want, e1)
		}
	}
	g, err := pgWorkflowStore{pool: pool, Queries: q}.Graph(ctx, orgID, mustUUID(t, rich.ID))
	if err != nil || len(g.Steps) != 4 || len(g.Links) != 6 {
		t.Fatalf("graph: %d steps, %d links, %v", len(g.Steps), len(g.Links), err)
	}
	if uuidString(g.Steps[1].CallWorkflowID) != rich.ID {
		t.Errorf("the for_each does not call the new workflow itself")
	}
	// The copy exports as the same file under its suffixed name, and its
	// self-call is its own.
	cp, err := imp(e1)
	if err != nil || cp.Name != "Rich flow (2)" {
		t.Fatalf("copy %+v (%v)", cp, err)
	}
	if got, want := export(cp), strings.Replace(e1, "name: Rich flow\n", "name: Rich flow (2)\n", 1); strings.Replace(got, "workflow: Rich flow (2)", "workflow: Rich flow", 1) != strings.Replace(want, "workflow: Rich flow (2)", "workflow: Rich flow", 1) {
		t.Fatalf("copy export differs:\n%s", got)
	}

	// An unknown callee is a 400 and writes nothing.
	wfs, steps := count("workflows"), count("workflow_steps")
	_, err = imp(strings.Replace(richImportFixture, "workflow: Helper", "workflow: Nobody", 1))
	var se interface{ GetStatus() int }
	if !errors.As(err, &se) || se.GetStatus() != http.StatusBadRequest {
		t.Fatalf("unknown callee: %v", err)
	}

	// A failure part-way through the transaction rolls everything back: a
	// plan whose last step repeats a name (unique violation after the
	// workflow and the first steps were written).
	doc, probs := ImportWorkflowYAML([]byte(richImportFixture))
	if len(probs) > 0 {
		t.Fatal(probs)
	}
	plan, probs, err := planImport(doc, orgID, testSub, map[string]pgtype.UUID{"helper": mustUUID(t, w.ID)}, "Rolled back")
	if err != nil || len(probs) > 0 {
		t.Fatal(err, probs)
	}
	plan.Steps[3].In.Name = plan.Steps[0].In.Name
	if _, err := (pgWorkflowStore{pool: pool, Queries: q}).Import(ctx, *plan); !errors.Is(err, errStepNameTaken) {
		t.Fatalf("a duplicate step name: %v", err)
	}
	// A name the organization has is reported as taken, with nothing else written.
	plan.Workflow.Name = "helper"
	if _, err := (pgWorkflowStore{pool: pool, Queries: q}).Import(ctx, *plan); err != errWorkflowNameTaken {
		t.Fatalf("taken name: %v", err)
	}
	if count("workflows") != wfs || count("workflow_steps") != steps {
		t.Fatalf("a failed import left rows: workflows %d (was %d), steps %d (was %d)", count("workflows"), wfs, count("workflow_steps"), steps)
	}
}
