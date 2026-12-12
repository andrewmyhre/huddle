package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// IMM-3219 over the real test Postgres: the snapshot read nests bodies, and
// its called map holds the callee of a Workflow step and of a for-each inside
// a body, at any depth. Runs only where HUDDLE_TEST_DATABASE_URL is set (CI).
func TestSnapshotBodiesOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	org, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: org, Slug: "wsb-a", Name: "wsb-a", CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	project, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: project, Slug: "wsb-p", Name: "wsb-p", CreatedBy: testSub, OrganizationID: org}); err != nil {
		t.Fatal(err)
	}
	sctx := noteRequestSession(ctx, &Session{UserID: testSub})
	wfAPI, api := NewWorkflowAPI(pool, nil), NewWorkflowStepAPI(pool, nil)
	mkFlow := func(name string) string {
		in := &CreateWorkflowInput{OrgID: uuidString(org)}
		in.Body.Name = name
		out, err := wfAPI.Create(sctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return out.Body.Workflow.ID
	}
	mk := func(wf, name, kind, parent, callee string) WorkflowStep {
		t.Helper()
		in := &CreateWorkflowStepInput{OrgID: uuidString(org), WorkflowID: wf}
		in.Body.Name, in.Body.Kind, in.Body.ParentStepID = name, kind, parent
		if kind == "" {
			in.Body.Prompt = "do " + name
		}
		out, err := api.Create(sctx, in)
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		if callee != "" {
			p := &PatchWorkflowStepInput{OrgID: uuidString(org), WorkflowID: wf, StepID: out.Body.Step.ID}
			p.Body.CallWorkflowID.Sent, p.Body.CallWorkflowID.Value = true, callee
			if _, err := api.Patch(sctx, p); err != nil {
				t.Fatalf("call from %s: %v", name, err)
			}
		}
		return out.Body.Step
	}
	link := func(wf, from, to string) {
		t.Helper()
		in := &CreateWorkflowLinkInput{OrgID: uuidString(org), WorkflowID: wf}
		in.Body.FromStepID, in.Body.ToStepID = from, to
		if _, err := api.CreateLink(sctx, in); err != nil {
			t.Fatal(err)
		}
	}

	flow, deepCallee, eachCallee, further := mkFlow("snap bodies"), mkFlow("deep callee"), mkFlow("each callee"), mkFlow("further")
	mk(further, "F", "", "", "")
	mk(deepCallee, "D", "", "", "")
	// The each callee calls on in turn, so the walk follows a callee's calls.
	mk(eachCallee, "Again", kindSubWorkflow, "", further)
	each := mk(flow, "Each", kindForEach, "", "")
	plan := mk(flow, "Plan", "", each.ID, "")
	inner := mk(flow, "Inner", kindForEach, each.ID, "")
	call := mk(flow, "Call", kindSubWorkflow, inner.ID, deepCallee)
	mk(flow, "Each callee", kindForEach, each.ID, eachCallee)
	after := mk(flow, "After", "", "", "")
	link(flow, each.ID, after.ID)
	link(flow, plan.ID, inner.ID)
	link(flow, call.ID, "")

	wid, err := parseUUID(flow)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := pgWorkflowRunStore{pool: pool, Queries: q}.Snapshot(ctx, project, wid)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Unplaced) != 0 || len(snap.Steps) != 2 || snap.Steps[0].ID != each.ID || snap.Steps[1].ID != after.ID {
		t.Fatalf("top-level steps = %+v, want Each and After", snap.Steps)
	}
	if len(snap.Links) != 1 || snap.Links[0].FromStepID != each.ID {
		t.Errorf("top-level links = %+v, want Each>After only", snap.Links)
	}
	b := snap.Steps[0].Body
	if b == nil || len(b.Steps) != 3 || b.Steps[0].ID != plan.ID || b.Steps[1].ID != inner.ID || len(b.Links) != 1 {
		t.Fatalf("Each's body = %+v", b)
	}
	if b.Steps[2].CallWorkflowName != "each callee" {
		t.Errorf("the body for-each's callee name = %q", b.Steps[2].CallWorkflowName)
	}
	nb := b.Steps[1].Body
	if nb == nil || len(nb.Steps) != 1 || nb.Steps[0].ID != call.ID || nb.Steps[0].CallWorkflowName != "deep callee" || len(nb.Links) != 1 {
		t.Fatalf("Inner's body = %+v", nb)
	}
	for _, id := range []string{deepCallee, eachCallee, further} {
		if _, ok := snap.Called[id]; !ok {
			t.Errorf("called map lacks %s: %v", id, snap.Called)
		}
	}
	if len(snap.Called) != 3 {
		t.Errorf("called map has %d entries, want 3", len(snap.Called))
	}
	// Every body step is placed, so the start does not refuse it (IMM-3220).
	if err := errUnplacedSteps(snap); err != nil {
		t.Errorf("a snapshot with bodies is refused: %v", err)
	}
}

// IMM-3262 over the real test Postgres: the snapshot read carries membership
// and the groups in use (a callee's too), in the same transaction. A workflow
// with no groups has no group key. Runs only where HUDDLE_TEST_DATABASE_URL is set.
func TestSnapshotGroupsOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	org, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: org, Slug: "wsg-a", Name: "wsg-a", CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	project, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: project, Slug: "wsg-p", Name: "wsg-p", CreatedBy: testSub, OrganizationID: org}); err != nil {
		t.Fatal(err)
	}
	sctx := noteRequestSession(ctx, &Session{UserID: testSub})
	wfAPI, api := NewWorkflowAPI(pool, nil), NewWorkflowStepAPI(pool, nil)
	mkFlow := func(name string) string {
		in := &CreateWorkflowInput{OrgID: uuidString(org)}
		in.Body.Name = name
		out, err := wfAPI.Create(sctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return out.Body.Workflow.ID
	}
	mk := func(wf, name, kind, parent string) WorkflowStep {
		t.Helper()
		in := &CreateWorkflowStepInput{OrgID: uuidString(org), WorkflowID: wf}
		in.Body.Name, in.Body.Kind, in.Body.ParentStepID = name, kind, parent
		if kind == "" {
			in.Body.Prompt = "do " + name
		}
		out, err := api.Create(sctx, in)
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		return out.Body.Step
	}
	mkGroup := func(wf, label, color string) string {
		t.Helper()
		gid, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		w, err := parseUUID(wf)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := q.InsertWorkflowStepGroup(ctx, sqlc.InsertWorkflowStepGroupParams{ID: gid, WorkflowID: w, OrganizationID: org, Label: label, Color: color, CreatedBy: testSub}); err != nil {
			t.Fatal(err)
		}
		return uuidString(gid)
	}
	put := func(wf, step, group string) {
		t.Helper()
		p := &PatchWorkflowStepInput{OrgID: uuidString(org), WorkflowID: wf, StepID: step}
		p.Body.GroupID.Sent, p.Body.GroupID.Value = true, group
		if _, err := api.Patch(sctx, p); err != nil {
			t.Fatalf("group %s: %v", step, err)
		}
	}
	read := func(wf string) WorkflowRunSnapshot {
		t.Helper()
		wid, err := parseUUID(wf)
		if err != nil {
			t.Fatal(err)
		}
		snap, err := pgWorkflowRunStore{pool: pool, Queries: q}.Snapshot(ctx, project, wid)
		if err != nil {
			t.Fatal(err)
		}
		return snap
	}

	callee, flow, plain := mkFlow("grp callee"), mkFlow("grp flow"), mkFlow("grp plain")
	cg := mkGroup(callee, "Callee group", "pink")
	c1 := mk(callee, "C1", "", "")
	put(callee, c1.ID, cg)
	each := mk(flow, "Each", kindForEach, "")
	b1, b2 := mk(flow, "B1", "", each.ID), mk(flow, "B2", "", each.ID)
	top := mk(flow, "Top", "", "")
	gTop, gBody := mkGroup(flow, "Top group", "blue"), mkGroup(flow, "Body group", "green")
	mkGroup(flow, "Empty group", "red")
	put(flow, top.ID, gTop)
	put(flow, b1.ID, gBody)
	put(flow, b2.ID, gBody)
	p := &PatchWorkflowStepInput{OrgID: uuidString(org), WorkflowID: flow, StepID: each.ID}
	p.Body.CallWorkflowID.Sent, p.Body.CallWorkflowID.Value = true, callee
	// An inline body has no callee; call from a separate step to read the callee's groups.
	call := mk(flow, "Call", kindSubWorkflow, "")
	p.StepID = call.ID
	if _, err := api.Patch(sctx, p); err != nil {
		t.Fatal(err)
	}
	mk(plain, "Plain", "", "")

	snap := read(flow)
	if len(snap.Groups) != 2 {
		t.Fatalf("groups = %+v, want the two in use", snap.Groups)
	}
	got := map[string]RunSnapshotGroup{}
	for _, g := range snap.Groups {
		got[g.ID] = g
	}
	if got[gTop] != (RunSnapshotGroup{ID: gTop, Label: "Top group", Color: "blue"}) || got[gBody] != (RunSnapshotGroup{ID: gBody, Label: "Body group", Color: "green"}) {
		t.Errorf("groups = %+v", snap.Groups)
	}
	var topStep RunSnapshotStep
	for _, s := range snap.Steps {
		if s.ID == top.ID {
			topStep = s
		}
	}
	bodySteps := snap.Steps[0].Body
	if topStep.GroupID != gTop || bodySteps == nil || len(bodySteps.Steps) != 2 || bodySteps.Steps[0].GroupID != gBody || bodySteps.Steps[1].GroupID != gBody {
		t.Errorf("membership: top %q, body %+v", topStep.GroupID, bodySteps)
	}
	cs, ok := snap.Called[callee]
	if !ok || len(cs.Groups) != 1 || cs.Groups[0] != (RunSnapshotGroup{ID: cg, Label: "Callee group", Color: "pink"}) || cs.Steps[0].GroupID != cg {
		t.Errorf("the callee's groups = %+v", cs)
	}
	// No groups: no key at all, as before groups.
	raw, err := json.Marshal(read(plain))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "group") {
		t.Errorf("a workflow with no groups has group keys: %s", raw)
	}
}
