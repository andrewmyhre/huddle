package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// For-each bodies in the step and link routes (IMM-3217, ADR 0006 sections 3.1
// and 3.2) over the in-memory store, which holds the rules through the same
// checkStepScope and checkLinkEnds as Postgres. The SQL (the foreign key, its
// cascade, the crossing-link delete) is workflow_bodies_db_test.go's.

func (rig *stepRig) patch(wf pgtype.UUID, id string, body map[string]any) *bodyResp {
	rig.t.Helper()
	rec := rig.send(http.MethodPatch, rig.path(rig.orgA, wf, id), body)
	return &bodyResp{code: rec.Code, body: rec.Body.String()}
}

// bodyResp is a response's status and body.
type bodyResp struct {
	code int
	body string
}

func (rig *stepRig) wantDetail(r *bodyResp, code int, detail string) {
	rig.t.Helper()
	if r.code != code || !strings.Contains(r.body, detail) {
		rig.t.Fatalf("status %d, body %s; want %d with %q", r.code, r.body, code, detail)
	}
}

func (rig *stepRig) post(wf pgtype.UUID, body map[string]any) *bodyResp {
	rig.t.Helper()
	rec := rig.send(http.MethodPost, rig.path(rig.orgA, wf, ""), body)
	return &bodyResp{code: rec.Code, body: rec.Body.String()}
}

func (rig *stepRig) postLink(wf pgtype.UUID, body map[string]any) *bodyResp {
	rig.t.Helper()
	rec := rig.send(http.MethodPost, rig.linkPath(rig.orgA, wf, ""), body)
	return &bodyResp{code: rec.Code, body: rec.Body.String()}
}

func (rig *stepRig) list(wf pgtype.UUID) map[string]WorkflowStep {
	rig.t.Helper()
	rec := rig.send(http.MethodGet, rig.path(rig.orgA, wf, ""), nil)
	rig.want(rec, http.StatusOK)
	var out struct {
		Steps []WorkflowStep `json:"steps"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		rig.t.Fatal(err)
	}
	by := map[string]WorkflowStep{}
	for _, s := range out.Steps {
		by[s.Name] = s
	}
	return by
}

func parentOf(s WorkflowStep) string {
	if s.ParentStepID == nil {
		return ""
	}
	return *s.ParentStepID
}

func TestWorkflowStepBodyCreateAndList(t *testing.T) {
	rig := newStepRig(t)
	top := rig.add(rig.flowA, map[string]any{"name": "Split"})
	each := rig.add(rig.flowA, map[string]any{"name": "Each", "kind": "for_each"})
	body := rig.add(rig.flowA, map[string]any{"name": "Plan", "parent_step_id": each.ID})
	if parentOf(body) != each.ID || top.ParentStepID != nil || each.ParentStepID != nil {
		t.Fatalf("parents: top %v, each %v, body %v; want only the body under the for-each", top.ParentStepID, each.ParentStepID, body.ParentStepID)
	}
	if body.Position != 2 {
		t.Errorf("body position = %d, want 2: positions stay global", body.Position)
	}
	// A nested for-each in the body may hold a body of its own.
	inner := rig.add(rig.flowA, map[string]any{"name": "Inner", "kind": "for_each", "parent_step_id": each.ID})
	deep := rig.add(rig.flowA, map[string]any{"name": "Deep", "parent_step_id": inner.ID})
	got := rig.list(rig.flowA)
	if parentOf(got["Plan"]) != each.ID || parentOf(got["Deep"]) != inner.ID || parentOf(got["Split"]) != "" {
		t.Errorf("list parents = Plan %q Deep %q Split %q", parentOf(got["Plan"]), parentOf(got["Deep"]), parentOf(got["Split"]))
	}
	// The JSON says null for a top-level step, not a missing key.
	rec := rig.send(http.MethodGet, rig.path(rig.orgA, rig.flowA, top.ID), nil)
	rig.want(rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), `"parent_step_id":null`) {
		t.Errorf("a top-level step's parent_step_id is not null: %s", rec.Body)
	}
	_ = deep
}

func TestWorkflowStepBodyParentRules(t *testing.T) {
	rig := newStepRig(t)
	prompt := rig.add(rig.flowA, map[string]any{"name": "Prompt"})
	caller := rig.add(rig.flowA, map[string]any{"name": "Caller", "kind": "for_each", "call_workflow_id": uuidString(rig.flowA2)})
	other := rig.add(rig.flowA2, map[string]any{"name": "Other each", "kind": "for_each"})

	rig.wantDetail(rig.post(rig.flowA, map[string]any{"name": "x", "parent_step_id": prompt.ID}), http.StatusUnprocessableEntity, "must be a for_each")
	rig.wantDetail(rig.post(rig.flowA, map[string]any{"name": "x", "parent_step_id": caller.ID}), http.StatusUnprocessableEntity, "either a called workflow or a body")
	rig.wantDetail(rig.post(rig.flowA, map[string]any{"name": "x", "parent_step_id": other.ID}), http.StatusUnprocessableEntity, "not a step of this workflow")
	rig.wantDetail(rig.post(rig.flowA, map[string]any{"name": "x", "parent_step_id": "nope"}), http.StatusUnprocessableEntity, "parent_step_id")
	if n := rig.names(rig.flowA); n != "Prompt,Caller" {
		t.Errorf("a refused create stored a step: %s", n)
	}

	// A for-each with a body cannot get a callee, and a moved-in step cannot
	// join a for-each that has one.
	each := rig.add(rig.flowA, map[string]any{"name": "Each", "kind": "for_each"})
	rig.add(rig.flowA, map[string]any{"name": "Body", "parent_step_id": each.ID})
	rig.wantDetail(rig.patch(rig.flowA, each.ID, map[string]any{"call_workflow_id": uuidString(rig.flowA2)}), http.StatusUnprocessableEntity, "has body steps")
	rig.wantDetail(rig.patch(rig.flowA, prompt.ID, map[string]any{"parent_step_id": caller.ID}), http.StatusUnprocessableEntity, "either a called workflow or a body")
	// The call form without a body keeps working.
	if r := rig.patch(rig.flowA, caller.ID, map[string]any{"call_workflow_id": nil}); r.code != http.StatusOK {
		t.Fatalf("clearing a callee: %d %s", r.code, r.body)
	}
	if r := rig.patch(rig.flowA, caller.ID, map[string]any{"call_workflow_id": uuidString(rig.flowA2)}); r.code != http.StatusOK {
		t.Fatalf("setting a callee on a for-each with no body: %d %s", r.code, r.body)
	}
}

func TestWorkflowStepBodyCycle(t *testing.T) {
	rig := newStepRig(t)
	outer := rig.add(rig.flowA, map[string]any{"name": "Outer", "kind": "for_each"})
	inner := rig.add(rig.flowA, map[string]any{"name": "Inner", "kind": "for_each", "parent_step_id": outer.ID})
	deeper := rig.add(rig.flowA, map[string]any{"name": "Deeper", "kind": "for_each", "parent_step_id": inner.ID})
	for _, target := range []string{outer.ID, inner.ID, deeper.ID} {
		rig.wantDetail(rig.patch(rig.flowA, outer.ID, map[string]any{"parent_step_id": target}), http.StatusUnprocessableEntity, "its own body")
	}
	// Moving the inner for-each up to the top level is fine, and its body goes with it.
	if r := rig.patch(rig.flowA, inner.ID, map[string]any{"parent_step_id": nil}); r.code != http.StatusOK {
		t.Fatalf("move to top: %d %s", r.code, r.body)
	}
	got := rig.list(rig.flowA)
	if parentOf(got["Inner"]) != "" || parentOf(got["Deeper"]) != inner.ID {
		t.Errorf("after the move: Inner %q, Deeper %q", parentOf(got["Inner"]), parentOf(got["Deeper"]))
	}
	// And now the outer one may go into the inner's body.
	if r := rig.patch(rig.flowA, outer.ID, map[string]any{"parent_step_id": deeper.ID}); r.code != http.StatusOK {
		t.Fatalf("move into an unrelated body: %d %s", r.code, r.body)
	}
}

func TestWorkflowStepBodyDeleteCascades(t *testing.T) {
	rig := newStepRig(t)
	rig.add(rig.flowA, map[string]any{"name": "First"})
	each := rig.add(rig.flowA, map[string]any{"name": "Each", "kind": "for_each"})
	inner := rig.add(rig.flowA, map[string]any{"name": "Inner", "kind": "for_each", "parent_step_id": each.ID})
	rig.add(rig.flowA, map[string]any{"name": "Deep", "parent_step_id": inner.ID})
	rig.add(rig.flowA, map[string]any{"name": "Last"})
	rig.want(rig.send(http.MethodDelete, rig.path(rig.orgA, rig.flowA, each.ID), nil), http.StatusNoContent)
	if n := rig.names(rig.flowA); n != "First,Last" {
		t.Errorf("after deleting the for-each = %s, want its body gone and positions dense", n)
	}
}

func TestWorkflowLinkScopes(t *testing.T) {
	rig := newStepRig(t)
	top := rig.add(rig.flowA, map[string]any{"name": "Top", "answers": lab("yes")})
	each := rig.add(rig.flowA, map[string]any{"name": "Each", "kind": "for_each"})
	a := rig.add(rig.flowA, map[string]any{"name": "A", "parent_step_id": each.ID, "answers": lab("ok")})
	b := rig.add(rig.flowA, map[string]any{"name": "B", "parent_step_id": each.ID})
	other := rig.add(rig.flowA, map[string]any{"name": "Other", "kind": "for_each"})
	c := rig.add(rig.flowA, map[string]any{"name": "C", "parent_step_id": other.ID})

	for name, body := range map[string]map[string]any{
		"top to body (Any)":    {"from_step_id": top.ID, "to_step_id": a.ID},
		"top to body (answer)": {"from_step_id": top.ID, "answer_id": top.Answers[0].ID, "to_step_id": a.ID},
		"body to top":          {"from_step_id": a.ID, "to_step_id": top.ID},
		"for-each to its body": {"from_step_id": each.ID, "to_step_id": a.ID},
		"body to another body": {"from_step_id": a.ID, "answer_id": a.Answers[0].ID, "to_step_id": c.ID},
		"added split":          {"from_step_id": a.ID, "to_step_id": c.ID, "add": true},
	} {
		r := rig.postLink(rig.flowA, body)
		if r.code != http.StatusUnprocessableEntity || !strings.Contains(r.body, "different scopes") {
			t.Errorf("%s: %d %s, want 422 naming the scopes", name, r.code, r.body)
		}
	}
	// Within a scope, and End, are fine.
	rig.link(rig.flowA, a.ID, "", b.ID)
	rig.link(rig.flowA, a.ID, a.Answers[0].ID, "")
	rig.link(rig.flowA, top.ID, "", each.ID)
	rig.link(rig.flowA, each.ID, "", other.ID)
	if n := len(rig.listLinks(rig.flowA).Links); n != 4 {
		t.Errorf("links = %d, want 4", n)
	}
}

func TestWorkflowStepMoveDropsCrossingLinks(t *testing.T) {
	rig := newStepRig(t)
	top := rig.add(rig.flowA, map[string]any{"name": "Top"})
	mid := rig.add(rig.flowA, map[string]any{"name": "Mid"})
	end := rig.add(rig.flowA, map[string]any{"name": "End"})
	each := rig.add(rig.flowA, map[string]any{"name": "Each", "kind": "for_each"})
	in := rig.add(rig.flowA, map[string]any{"name": "In", "parent_step_id": each.ID})
	rig.link(rig.flowA, top.ID, "", mid.ID)
	rig.link(rig.flowA, mid.ID, "", end.ID)
	rig.link(rig.flowA, end.ID, "", "")
	rig.link(rig.flowA, top.ID, "", each.ID) // replaces Top's Any
	rig.link(rig.flowA, top.ID, "", mid.ID)  // and back

	// Mid moves into the body: Top -> Mid and Mid -> End cross now and go; End's
	// own End link stays.
	if r := rig.patch(rig.flowA, mid.ID, map[string]any{"parent_step_id": each.ID}); r.code != http.StatusOK {
		t.Fatalf("move: %d %s", r.code, r.body)
	}
	links := rig.listLinks(rig.flowA).Links
	if len(links) != 1 || links[0].FromStepID != end.ID || links[0].ToStepID != nil {
		t.Fatalf("links after the move = %+v, want only End's End link", links)
	}
	// In the body it links to its new neighbour.
	rig.link(rig.flowA, in.ID, "", mid.ID)
	// A PATCH that keeps the parent drops nothing.
	if r := rig.patch(rig.flowA, mid.ID, map[string]any{"name": "Mid2", "parent_step_id": each.ID}); r.code != http.StatusOK {
		t.Fatalf("rename: %d %s", r.code, r.body)
	}
	if n := len(rig.listLinks(rig.flowA).Links); n != 2 {
		t.Errorf("links after a same-scope patch = %d, want 2", n)
	}
}

func TestWorkflowGroupMembersShareAScope(t *testing.T) {
	rig := newStepRig(t)
	g := rig.addGroup(rig.flowA, map[string]any{"label": "G"})
	a := rig.add(rig.flowA, map[string]any{"name": "A"})
	b := rig.add(rig.flowA, map[string]any{"name": "B"})
	each := rig.add(rig.flowA, map[string]any{"name": "Each", "kind": "for_each"})
	in := rig.add(rig.flowA, map[string]any{"name": "In", "parent_step_id": each.ID})
	for _, id := range []string{a.ID, b.ID} {
		if r := rig.patch(rig.flowA, id, map[string]any{"group_id": g.ID}); r.code != http.StatusOK {
			t.Fatalf("join group: %d %s", r.code, r.body)
		}
	}
	// A body step cannot join a top-level group, and a member cannot move to a
	// body while it stays in the group.
	rig.wantDetail(rig.patch(rig.flowA, in.ID, map[string]any{"group_id": g.ID}), http.StatusUnprocessableEntity, "one scope")
	rig.wantDetail(rig.patch(rig.flowA, b.ID, map[string]any{"parent_step_id": each.ID}), http.StatusUnprocessableEntity, "one scope")
	// Leaving the group in the same PATCH is fine.
	if r := rig.patch(rig.flowA, b.ID, map[string]any{"parent_step_id": each.ID, "group_id": nil}); r.code != http.StatusOK {
		t.Fatalf("move out of the group into the body: %d %s", r.code, r.body)
	}
	// A group of body steps alone is fine.
	g2 := rig.addGroup(rig.flowA, map[string]any{"label": "H"})
	for _, id := range []string{in.ID, b.ID} {
		if r := rig.patch(rig.flowA, id, map[string]any{"group_id": g2.ID}); r.code != http.StatusOK {
			t.Fatalf("join body group: %d %s", r.code, r.body)
		}
	}
}

func TestValidateGraphStartsAtTheFirstTopLevelStep(t *testing.T) {
	// A body step at position 0 (the editor writes depth first, but a reorder
	// can put one there) is not the start: the first top-level step is.
	steps := []graphStep{
		{ID: "b", Name: "Body", Parent: "f"},
		{ID: "t", Name: "Top"},
		{ID: "f", Name: "Each", Kind: kindForEach, ListPath: "steps.top.output.list", CallWorkflow: ""},
	}
	links := []graphLink{{From: "t", To: "f"}}
	for _, w := range validateGraph(steps, links, nil) {
		if w.Kind == warnUnreachable && (w.StepID == "t" || w.StepID == "f") {
			t.Errorf("top-level step %s is unreachable: the start is not the first top-level step", w.StepID)
		}
	}
	// With no body steps the start is position 0, as before.
	flat := []graphStep{{ID: "a", Name: "A"}, {ID: "b", Name: "B"}}
	ws := validateGraph(flat, nil, nil)
	if len(ws) != 1 || ws[0].Kind != warnUnreachable || ws[0].StepID != "b" {
		t.Errorf("flat warnings = %+v, want only B unreachable", ws)
	}
}

// IMM-3220: a workflow with a body runs; only body steps the snapshot cannot
// place (a parent cycle, refused on write) refuse the start, never silently.
func TestStartRefusesOnlyUnplacedBodySteps(t *testing.T) {
	each, _ := newUUID()
	body, _ := newUUID()
	withBody := snapshotOf(sqlcWorkflowNamed("w"), workflowGraph{Steps: []stepRow{stepRowOf(each, pgtype.UUID{}, kindForEach), stepRowOf(body, each, kindPrompt)}})
	if err := errUnplacedSteps(withBody); err != nil {
		t.Fatalf("a workflow with a body is refused: %v", err)
	}
	// Two for-eachs that are each other's parent reach no top level.
	a, _ := newUUID()
	b, _ := newUUID()
	cycle := snapshotOf(sqlcWorkflowNamed("w"), workflowGraph{Steps: []stepRow{stepRowOf(each, pgtype.UUID{}, kindForEach), stepRowOf(a, b, kindForEach), stepRowOf(b, a, kindForEach)}})
	if len(cycle.Steps) != 1 || len(cycle.Unplaced) != 2 {
		t.Fatalf("cycle snapshot: %d top steps, unplaced %v", len(cycle.Steps), cycle.Unplaced)
	}
	err := errUnplacedSteps(cycle)
	if err == nil || !strings.Contains(err.Error(), "2 body step(s)") {
		t.Fatalf("a parent cycle: %v, want the 422", err)
	}
	if code := err.(interface{ GetStatus() int }).GetStatus(); code != http.StatusUnprocessableEntity {
		t.Errorf("status = %d, want 422", code)
	}
	// A called workflow with one refuses the run too.
	withBody.Called = map[string]WorkflowRunSnapshot{"x": cycle}
	if errUnplacedSteps(withBody) == nil {
		t.Error("a run whose callee has unplaced steps is not refused")
	}
	// The list is not part of the stored snapshot.
	raw, _ := json.Marshal(cycle)
	if strings.Contains(strings.ToLower(string(raw)), "unplaced") {
		t.Errorf("the snapshot JSON carries the unplaced steps: %s", raw)
	}
}

func sqlcWorkflowNamed(name string) sqlc.Workflow {
	id, _ := newUUID()
	return sqlc.Workflow{ID: id, Name: name}
}

func stepRowOf(id, parent pgtype.UUID, kind string) stepRow {
	return stepRow{WorkflowStep: sqlc.WorkflowStep{ID: id, Name: uuidString(id), Kind: kind, ParentStepID: parent}}
}

// Bodies nest at most 4 deep in the step routes (IMM-3240), as the editor and
// the importer hold: a create or a move past it is a 422 and stores nothing,
// and a move counts the moved step's own body.
func TestWorkflowStepBodyDepthCap(t *testing.T) {
	rig := newStepRig(t)
	parent := ""
	var chain []WorkflowStep
	for _, name := range []string{"F1", "F2", "F3", "F4"} {
		body := map[string]any{"name": name, "kind": "for_each"}
		if parent != "" {
			body["parent_step_id"] = parent
		}
		s := rig.add(rig.flowA, body)
		chain = append(chain, s)
		parent = s.ID
	}
	// F4's body is the fourth level: a step and an empty for-each fit there.
	rig.add(rig.flowA, map[string]any{"name": "Leaf", "parent_step_id": chain[3].ID})
	f5 := rig.add(rig.flowA, map[string]any{"name": "F5", "kind": "for_each", "parent_step_id": chain[3].ID})
	rig.wantDetail(rig.post(rig.flowA, map[string]any{"name": "Too deep", "parent_step_id": f5.ID}), http.StatusUnprocessableEntity, "nest at most 4 deep")
	if _, ok := rig.list(rig.flowA)["Too deep"]; ok {
		t.Fatal("a refused create stored its step")
	}

	// A top-level for-each with a body is two levels: it fits under F3 (its
	// body step at level 4) but not under F4.
	m := rig.add(rig.flowA, map[string]any{"name": "Mover", "kind": "for_each"})
	rig.add(rig.flowA, map[string]any{"name": "Mover body", "parent_step_id": m.ID})
	rig.wantDetail(rig.patch(rig.flowA, m.ID, map[string]any{"parent_step_id": chain[3].ID}), http.StatusUnprocessableEntity, "nest at most 4 deep")
	if got := rig.list(rig.flowA); parentOf(got["Mover"]) != "" {
		t.Fatalf("a refused move moved the step under %q", parentOf(got["Mover"]))
	}
	if r := rig.patch(rig.flowA, m.ID, map[string]any{"parent_step_id": chain[2].ID}); r.code != http.StatusOK {
		t.Fatalf("a move to level 3 with a body at level 4: %d %s", r.code, r.body)
	}
	// And the step routes leave no row that deep_body warns about.
	rec := rig.send(http.MethodGet, rig.linkPath(rig.orgA, rig.flowA, ""), nil)
	if strings.Contains(rec.Body.String(), warnDeepBody) {
		t.Errorf("deep_body after writes the routes allowed: %s", rec.Body)
	}
}

// A row saved before the cap that is already deeper (IMM-3240) can still be
// changed by a write that does not make it deeper; one that does is refused.
func TestCheckStepScopeKeepsOlderDeepRowsEditable(t *testing.T) {
	ids := make([]pgtype.UUID, 7)
	for i := range ids {
		ids[i] = yid(byte(50 + i))
	}
	// f1 > f2 > f3 > f4 > f5 > leaf: leaf is at level 5. other is top level.
	var all []stepRow
	parent := pgtype.UUID{}
	for i := 0; i < 5; i++ {
		all = append(all, stepRowOf(ids[i], parent, kindForEach))
		parent = ids[i]
	}
	leaf := stepRowOf(ids[5], ids[4], kindPrompt)
	all = append(all, leaf, stepRowOf(ids[6], pgtype.UUID{}, kindForEach))
	none := pgtype.UUID{}
	if err := checkStepScope(all, leaf.ID, kindPrompt, none, ids[4], none, false); err != nil {
		t.Errorf("an edit in place of a deep row: %v", err)
	}
	if err := checkStepScope(all, leaf.ID, kindPrompt, none, ids[3], none, false); err != nil {
		t.Errorf("a move one level up: %v", err)
	}
	if err := checkStepScope(all, ids[1], kindForEach, none, ids[0], none, false); err != nil {
		t.Errorf("an edit in place of a for-each over a deep body: %v", err)
	}
	// f2 (with three bodies under it) moved under other: no deeper than now.
	if err := checkStepScope(all, ids[1], kindForEach, none, ids[6], none, false); err != nil {
		t.Errorf("a move that keeps the depth: %v", err)
	}
	// other moved into f5's body (level 5) is refused, and so is a new step
	// there.
	if err := checkStepScope(all, ids[6], kindForEach, none, ids[4], none, false); !errors.Is(err, errBodyTooDeep) {
		t.Errorf("a move to level 5: %v, want errBodyTooDeep", err)
	}
	if err := checkStepScope(all, yid(99), kindPrompt, none, ids[4], none, false); !errors.Is(err, errBodyTooDeep) {
		t.Errorf("a new step at level 5: %v, want errBodyTooDeep", err)
	}
}
