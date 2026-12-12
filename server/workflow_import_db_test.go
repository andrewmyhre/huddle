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
outputs:
  - name: children
    label: Children
    from: steps.assess.output.children
    type: text_list
  - name: how
    label: How
    from: steps.assess.answer
    type: text
  - name: handled
    label: Handled
    from: steps.fan.output.count
    type: number
groups:
  - key: planning
    label: Planning
    color: blue
  - key: finishing
    label: Finishing
steps:
  - key: assess
    name: Assess
    prompt: Look at {{issue}}.
    canvas:
      x: 10
      "y": 20
    group: planning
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
    group: finishing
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
	for _, want := range []string{"outputs:", "from: steps.fan.output.count", "type: number", "groups:", "key: planning", "color: blue", "key: finishing", "group: planning", "group: finishing", "kind: for_each", "kind: sub_workflow", "kind: join", "next: [fan, helper_call]", "next: []", "output_fields:", "workflow: Rich flow", "workflow: Helper", "concurrency: 2"} {
		if !strings.Contains(e1, want) {
			t.Errorf("export lacks %q:\n%s", want, e1)
		}
	}
	g, err := pgWorkflowStore{pool: pool, Queries: q}.Graph(ctx, orgID, mustUUID(t, rich.ID))
	if err != nil || len(g.Steps) != 4 || len(g.Links) != 6 {
		t.Fatalf("graph: %d steps, %d links, %v", len(g.Steps), len(g.Links), err)
	}
	// Groups and outputs are stored, and the steps are in their groups.
	if len(g.Groups) != 2 || g.Groups[0].Label != "Planning" || g.Groups[0].Color != "blue" || g.Groups[1].Label != "Finishing" || g.Groups[1].Color != "gray" {
		t.Fatalf("groups %+v", g.Groups)
	}
	if g.Steps[0].GroupID != g.Groups[0].ID || g.Steps[1].GroupID != g.Groups[1].ID || g.Steps[2].GroupID.Valid || g.Steps[3].GroupID.Valid {
		t.Errorf("step groups %v %v %v %v", g.Steps[0].GroupID, g.Steps[1].GroupID, g.Steps[2].GroupID, g.Steps[3].GroupID)
	}
	if len(rich.Outputs) != 3 || rich.Outputs[0].Name != "children" || rich.Outputs[0].Type != "text" || !rich.Outputs[0].List || rich.Outputs[2].Type != "number" {
		t.Errorf("outputs %+v", rich.Outputs)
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

	// The copy's groups are its own (not the original's), and the original keeps its.
	cg, err := pgWorkflowStore{pool: pool, Queries: q}.Graph(ctx, orgID, mustUUID(t, cp.ID))
	if err != nil || len(cg.Groups) != 2 || cg.Groups[0].ID == g.Groups[0].ID || cg.Steps[0].GroupID != cg.Groups[0].ID {
		t.Fatalf("copy groups %+v (%v)", cg.Groups, err)
	}

	// For-each bodies (IMM-3223) are stored with parent_step_id, depth first,
	// and export back byte for byte.
	bw, err := imp(bodiesFixture)
	if err != nil {
		t.Fatal(err)
	}
	if got := export(bw); got != bodiesFixture {
		t.Fatalf("bodies export differs:\n%s", got)
	}
	bg, err := pgWorkflowStore{pool: pool, Queries: q}.Graph(ctx, orgID, mustUUID(t, bw.ID))
	if err != nil || len(bg.Steps) != 10 {
		t.Fatalf("bodies graph: %d steps, %v", len(bg.Steps), err)
	}
	bparent := map[string]pgtype.UUID{}
	bid := map[string]pgtype.UUID{}
	for _, s := range bg.Steps {
		bparent[s.Name], bid[s.Name] = s.ParentStepID, s.ID
	}
	if bparent["Plan"] != bid["Each issue"] || bparent["Part"] != bid["Each part"] || bparent["Each part"] != bid["Each issue"] || bparent["Split"].Valid || bparent["Call each"].Valid {
		t.Errorf("parents %v", bparent)
	}
	wfs0 := count("workflows")
	if _, err := imp(strings.Replace(bodiesFixture, "            next: []\n", "            next: wrap_up\n", 1)); err == nil || count("workflows") != wfs0 {
		t.Errorf("a cross-scope next was imported: %v", err)
	}

	// A file that breaks a groups or outputs rule is a 400 and writes nothing:
	// an output from a field its step lacks, and a step in an unknown group.
	for name, bad := range map[string]string{
		"output source": strings.Replace(richImportFixture, "from: steps.assess.output.children", "from: steps.assess.output.nope", 1),
		"unknown group": strings.Replace(richImportFixture, "group: planning", "group: nowhere", 1),
		"callee output": strings.Replace(richImportFixture, "from: steps.assess.answer", "from: steps.helper_call.output.result", 1),
	} {
		wfs0 := count("workflows")
		_, err := imp(bad)
		var se interface{ GetStatus() int }
		if !errors.As(err, &se) || se.GetStatus() != http.StatusBadRequest || count("workflows") != wfs0 {
			t.Errorf("%s: %v", name, err)
		}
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
	plan, probs, err := planImport(doc, orgID, testSub, map[string]pgtype.UUID{"helper": mustUUID(t, w.ID)}, nil, "Rolled back")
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
