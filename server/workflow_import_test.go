package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The workflow YAML routes (IMM-3082) over the in-memory store. The format's
// own checks are workflow_yaml_test.go's; the transaction and the SQL are the
// database tests' (which run only where HUDDLE_TEST_DATABASE_URL is set).

func (m *memWorkflowStore) Graph(_ context.Context, org, id pgtype.UUID) (workflowGraph, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fail["Graph"]; err != nil {
		return workflowGraph{}, err
	}
	for _, w := range m.rows {
		if w.ID == id && w.OrganizationID == org {
			return m.graphs[id], nil
		}
	}
	return workflowGraph{}, errWorkflowNotFound
}

func (m *memWorkflowStore) Import(_ context.Context, p importPlan) (sqlc.Workflow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fail["Import"]; err != nil {
		return sqlc.Workflow{}, err
	}
	if m.taken(p.Workflow.OrganizationID, p.Workflow.Name, pgtype.UUID{}) {
		return sqlc.Workflow{}, errWorkflowNameTaken
	}
	w := sqlc.Workflow{ID: p.Workflow.ID, OrganizationID: p.Workflow.OrganizationID, Name: p.Workflow.Name, Description: p.Workflow.Description,
		Inputs: p.Workflow.Inputs, Outputs: p.Workflow.Outputs, CreatedBy: p.Actor, UpdatedBy: p.Actor}
	m.rows = append(m.rows, w)
	g := workflowGraph{}
	for _, gr := range p.Groups {
		g.Groups = append(g.Groups, sqlc.WorkflowStepGroup{ID: gr.ID, WorkflowID: w.ID, Label: gr.Label, Color: gr.Color})
	}
	for i, st := range p.Steps {
		row := stepRow{WorkflowStep: sqlc.WorkflowStep{ID: st.In.ID, WorkflowID: w.ID, Kind: st.In.Kind, Name: st.In.Name,
			Prompt: st.In.Prompt, SkillName: st.In.Skill, ProfileName: st.In.Profile, Position: int32(i), CallWorkflowID: st.In.CallWorkflow,
			OutputFields: outputFieldsJSON(st.In.OutputFields), InputMap: inputMapJSON(st.In.InputMap), ListPath: st.In.ListPath, Concurrency: concurrencyOf(st.In.Concurrency), ShowOutputs: showOutputsJSON(st.In.ShowOutputs), GroupID: st.Group, ParentStepID: st.In.Parent, Yield: st.In.Yield}}
		if st.Canvas != nil {
			row.CanvasX = pgtype.Float8{Float64: st.Canvas[0], Valid: true}
			row.CanvasY = pgtype.Float8{Float64: st.Canvas[1], Valid: true}
		}
		for j, a := range st.In.Answers {
			row.Answers = append(row.Answers, sqlc.WorkflowStepAnswer{ID: st.AnswerIDs[j], StepID: st.In.ID, Label: a.Label, Condition: deref(a.Condition), Position: int32(j)})
		}
		g.Steps = append(g.Steps, row)
	}
	for _, l := range p.Links {
		g.Links = append(g.Links, sqlc.WorkflowStepLink{ID: l.ID, WorkflowID: w.ID, FromStepID: l.From, AnswerID: l.Answer, ToStepID: l.To})
	}
	for _, sec := range p.Sections {
		g.Sections = append(g.Sections, sqlc.WorkflowSection{ID: sec.ID, WorkflowID: w.ID, Name: sec.Name, Color: sec.Color, FirstStepID: sec.FirstStep})
	}
	sortSections(g.Sections, g.Steps)
	if m.graphs == nil {
		m.graphs = map[pgtype.UUID]workflowGraph{}
	}
	m.graphs[w.ID] = g
	return w, nil
}

// importYAML posts a file.
func (rig *workflowRig) importYAML(org pgtype.UUID, yaml string) *httptest.ResponseRecorder {
	rig.t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, rig.path(org, "")+"/import", strings.NewReader(yaml))
	req.Header.Set("Content-Type", "application/yaml")
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	rig.h.ServeHTTP(rec, req)
	return rec
}

func (rig *workflowRig) export(org pgtype.UUID, id string) *httptest.ResponseRecorder {
	rig.t.Helper()
	return rig.send(http.MethodGet, rig.path(org, id)+"/export", nil)
}

// importFixture is in the form the export writes, so an import then export is
// byte for byte the same file.
const importFixture = `version: 1
name: Triage an issue
description: Look at an issue and decide.
inputs:
  - name: issue
    label: The issue
    required: true
steps:
  - key: read_the_issue
    name: Read the issue
    prompt: Read {{ inputs.issue }}.
    skill: issue-flow
    profile: coder
    canvas:
      x: 120
      "y": 80
    output_fields:
      - name: summary
        label: Summary
        type: text
        description: One line.
      - name: tasks
        label: Tasks
        type: object
        list: true
        fields:
          - name: title
            label: Title
            type: text
    answers:
      - key: looks_fine
        label: Looks fine
        condition: when it is clear
        next: [build_it, check_it]
      - key: needs_work
        label: Needs work
        next: []
  - key: build_it
    name: Build it
    prompt: Build.
    canvas:
      x: 400
      "y": 80
    next: done
  - key: check_it
    name: Check it
    prompt: Check.
    next: done
  - key: done
    name: Done
    kind: join
`

func TestWorkflowImportRoundTripThroughTheAPI(t *testing.T) {
	rig := newWorkflowRig(t)
	rec := rig.importYAML(rig.orgA, importFixture)
	rig.want(rec, http.StatusCreated)
	w := decodeWorkflow(t, rec.Body.String())
	if w.Name != "Triage an issue" || w.Description != "Look at an issue and decide." || len(w.Inputs) != 1 || w.Inputs[0].Name != "issue" || !w.Inputs[0].Required {
		t.Fatalf("workflow %+v", w)
	}
	exp := rig.export(rig.orgA, w.ID)
	rig.want(exp, http.StatusOK)
	if got := exp.Header().Get("Content-Type"); got != "application/yaml" {
		t.Fatalf("content type %q", got)
	}
	if got := exp.Header().Get("Content-Disposition"); got != `attachment; filename=triage_an_issue.yaml` {
		t.Fatalf("content disposition %q", got)
	}
	if exp.Body.String() != importFixture {
		t.Fatalf("export differs from the imported file:\n%s", exp.Body)
	}
	// Importing the export again is a clash: the copy is suffixed and is the
	// same workflow in every other way.
	rec = rig.importYAML(rig.orgA, exp.Body.String())
	rig.want(rec, http.StatusCreated)
	w2 := decodeWorkflow(t, rec.Body.String())
	if w2.Name != "Triage an issue (2)" || w2.ID == w.ID {
		t.Fatalf("copy %+v", w2)
	}
	exp2 := rig.export(rig.orgA, w2.ID)
	rig.want(exp2, http.StatusOK)
	if want := strings.Replace(importFixture, "name: Triage an issue", "name: Triage an issue (2)", 1); exp2.Body.String() != want {
		t.Fatalf("copy export differs:\n%s", exp2.Body)
	}
}

func TestWorkflowImportNameClashSuffixes(t *testing.T) {
	rig := newWorkflowRig(t)
	rig.create(rig.orgA, "Flow", "")
	rig.create(rig.orgA, "FLOW (2)", "")
	rec := rig.importYAML(rig.orgA, "version: 1\nname: flow\nsteps: []\n")
	rig.want(rec, http.StatusCreated)
	if got := decodeWorkflow(t, rec.Body.String()).Name; got != "flow (3)" {
		t.Fatalf("name %q", got)
	}
	// Another organization's names do not count.
	rig.grant(rig.orgB, Create)
	rig.want(rig.importYAML(rig.orgB, "version: 1\nname: Flow\nsteps: []\n"), http.StatusCreated)
}

func TestClashNameKeepsTheNameWithinTheLimit(t *testing.T) {
	long := strings.Repeat("a", maxWorkflowName)
	got := clashName(long, map[string]bool{long: true})
	if len(got) != maxWorkflowName || !strings.HasSuffix(got, " (2)") {
		t.Fatalf("%q (%d)", got, len(got))
	}
}

func TestWorkflowImportRefusedFileWritesNothing(t *testing.T) {
	rig := newWorkflowRig(t)
	rig.create(rig.orgA, "Existing", "")
	before := rig.snapshot()
	rec := rig.importYAML(rig.orgA, `version: 2
name: ""
steps:
  - key: a
    name: A
    prompt: p
    next: nowhere
  - key: a
    name: B
    prompt: p
    colour: red
`)
	rig.want(rec, http.StatusBadRequest)
	if rig.snapshot() != before {
		t.Fatal("a refused file wrote a workflow")
	}
	rec = rig.importYAML(rig.orgA, "version: 1\nname: X\nsteps:\n  - key: a\n    name: A\n    prompt: p\n    next: nowhere\n  - key: b\n    name: B\n    prompt: p\n    next: elsewhere\n")
	rig.want(rec, http.StatusBadRequest)
	var body struct {
		Detail string `json:"detail"`
		Errors []struct {
			Message  string `json:"message"`
			Location string `json:"location"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Errors) != 2 || body.Errors[0].Location != "body.steps[0].next" || body.Errors[1].Location != "body.steps[1].next" || !strings.Contains(body.Detail, "2 problems") {
		t.Fatalf("problems %+v", body)
	}
	if rig.snapshot() != before {
		t.Fatal("a refused file wrote a workflow")
	}
	for _, bad := range []string{"", "not: [valid", "- a\n- b\n"} {
		rig.want(rig.importYAML(rig.orgA, bad), http.StatusBadRequest)
	}
}

const callerFixture = `version: 1
name: Caller
steps:
  - key: call
    name: Call a helper
    kind: sub_workflow
    workflow: Helper
  - key: again
    name: Call myself
    kind: sub_workflow
    workflow: caller
`

func TestWorkflowImportResolvesCalleesByName(t *testing.T) {
	rig := newWorkflowRig(t)
	helper := rig.create(rig.orgA, "Helper", "")
	rig.grant(rig.orgB, Read, Create)
	other := rig.create(rig.orgB, "Elsewhere", "")
	rig.grant(rig.orgA, Read, Create)
	rec := rig.importYAML(rig.orgA, callerFixture)
	rig.want(rec, http.StatusCreated)
	w := decodeWorkflow(t, rec.Body.String())
	g := rig.store.graphs[mustUUID(t, w.ID)]
	if len(g.Steps) != 2 {
		t.Fatalf("steps %d", len(g.Steps))
	}
	if got := uuidString(g.Steps[0].CallWorkflowID); got != helper.ID {
		t.Fatalf("callee %s, want %s", got, helper.ID)
	}
	if got := uuidString(g.Steps[1].CallWorkflowID); got != w.ID {
		t.Fatalf("self-call %s, want the new workflow %s", got, w.ID)
	}
	// The self-call survives a rename for a clash: the name in the file is the
	// workflow being imported, whatever it ends up called.
	rec = rig.importYAML(rig.orgA, callerFixture)
	rig.want(rec, http.StatusCreated)
	w2 := decodeWorkflow(t, rec.Body.String())
	if w2.Name != "Caller (2)" {
		t.Fatalf("name %q", w2.Name)
	}
	if got := uuidString(rig.store.graphs[mustUUID(t, w2.ID)].Steps[1].CallWorkflowID); got != w2.ID {
		t.Fatalf("self-call of the copy %s, want %s", got, w2.ID)
	}
	exp := rig.export(rig.orgA, w2.ID)
	rig.want(exp, http.StatusOK)
	if !strings.Contains(exp.Body.String(), "workflow: Caller (2)") {
		t.Fatalf("export of the copy:\n%s", exp.Body)
	}
	// A name only another organization has is unknown here.
	before := rig.snapshot()
	rec = rig.importYAML(rig.orgA, strings.Replace(callerFixture, "workflow: Helper", "workflow: "+other.Name, 1))
	rig.want(rec, http.StatusBadRequest)
	if !strings.Contains(rec.Body.String(), "body.steps[0].workflow") || !strings.Contains(rec.Body.String(), "no workflow named") {
		t.Fatalf("problem: %s", rec.Body)
	}
	if rig.snapshot() != before {
		t.Fatal("an unknown callee wrote a workflow")
	}
}

func TestWorkflowExportAndImportPermissions(t *testing.T) {
	rig := newWorkflowRig(t)
	w := rig.create(rig.orgA, "Mine", "")
	// Create without Read: may import, may not export.
	rig.grant(rig.orgA, Create)
	rig.want(rig.importYAML(rig.orgA, "version: 1\nname: A\nsteps: []\n"), http.StatusCreated)
	rig.want(rig.export(rig.orgA, w.ID), http.StatusForbidden)
	// Read without Create: may export, may not import.
	rig.grant(rig.orgA, Read)
	before := rig.snapshot()
	rig.want(rig.export(rig.orgA, w.ID), http.StatusOK)
	rig.want(rig.importYAML(rig.orgA, "version: 1\nname: B\nsteps: []\n"), http.StatusForbidden)
	if rig.snapshot() != before {
		t.Fatal("a refused import wrote a workflow")
	}
	// Another organization's role is no use here, and its workflow is not found.
	rig.grant(rig.orgB, Read, Create)
	rig.want(rig.importYAML(rig.orgA, "version: 1\nname: C\nsteps: []\n"), http.StatusForbidden)
	rig.want(rig.export(rig.orgB, w.ID), http.StatusNotFound)
}

func TestWorkflowYAMLOutputFieldProblems(t *testing.T) {
	_, probs := ImportWorkflowYAML([]byte(`version: 1
name: X
steps:
  - key: a
    name: A
    prompt: p
    output_fields:
      - {name: Bad Name, label: L, type: text}
  - key: b
    name: B
    kind: join
    output_fields:
      - {name: ok, label: L, type: text}
`))
	got := []string{}
	for _, p := range probs {
		got = append(got, p.Path)
	}
	if strings.Join(got, ",") != "steps[0].output_fields,steps[1].output_fields" {
		t.Fatalf("problems %v", probs)
	}
}

// An export of a step whose callee was deleted has no workflow field, and
// importing it is accepted as the API accepts it, not rejected for an empty name.
func TestWorkflowExportOfADeletedCalleeImportsWithoutAnEmptyName(t *testing.T) {
	w, steps, links, _ := yamlFixture()
	for i := range steps {
		steps[i].Kind = kindSubWorkflow
		steps[i].CallWorkflowID = pgtype.UUID{}
		steps[i].Answers, steps[i].Prompt, steps[i].SkillName, steps[i].ProfileName = nil, "", "", ""
		break
	}
	links = nil
	data, err := ExportWorkflowYAML(w, steps[:1], links, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "workflow:") {
		t.Fatalf("export names a callee:\n%s", data)
	}
	// The API allows a called-workflow-less step (a deleted callee leaves
	// null, and the graph warns missing_workflow or empty_body), so the file is accepted.
	if _, probs := ImportWorkflowYAML(data); len(probs) != 0 {
		t.Fatalf("problems %v", probs)
	}
}

// IMM-3274: the import reads the legacy text_list and object_list types and the
// new base type with list: true alike, and the export writes the new form.
func TestWorkflowYAMLListToggleAndLegacyTypes(t *testing.T) {
	src := func(a, b string) string {
		return `version: 1
name: X
steps:
  - key: a
    name: A
    prompt: p
    output_fields:
      - name: ids
        label: Ids
` + a + `
      - name: leaves
        label: Leaves
` + b + `
        fields:
          - name: tags
            label: Tags
` + strings.ReplaceAll(a, "        ", "            ") + `
          - name: id
            label: Id
            type: text
`
	}
	read := func(y string) []OutputField {
		doc, probs := ImportWorkflowYAML([]byte(y))
		if len(probs) > 0 {
			t.Fatalf("problems %v", probs)
		}
		got, err := cleanOutputFields(outputFieldsOfDoc(doc.Steps[0].OutputFields))
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	legacy := read(src("        type: text_list", "        type: object_list"))
	current := read(src("        type: text\n        list: true", "        type: object\n        list: true"))
	if !reflect.DeepEqual(legacy, current) {
		t.Fatalf("legacy %+v != current %+v", legacy, current)
	}
	if legacy[0].Type != fieldText || !legacy[0].List || legacy[1].Type != fieldObject || !legacy[1].List || !legacy[1].Fields[0].List || legacy[1].Fields[1].List {
		t.Errorf("read = %+v", legacy)
	}
	out := docOutputFields(legacy, nil)
	if out[0].Type != "text" || !out[0].List || out[1].Type != "object" || !out[1].List || !out[1].Fields[0].List {
		t.Errorf("exported = %+v", out)
	}
}
