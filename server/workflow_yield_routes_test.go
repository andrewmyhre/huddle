package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The yield flag in the step routes (IMM-3222, ADR 0006 section 3.5) over the
// in-memory store, which holds the rule through the same checkStepScope as
// Postgres: only a step inside a for-each body can yield, of any kind.

func TestWorkflowStepYieldCreate(t *testing.T) {
	rig := newStepRig(t)
	rig.wantDetail(rig.post(rig.flowA, map[string]any{"name": "Top", "yield": true}), http.StatusUnprocessableEntity, "only a step inside a for-each body can yield")
	if n := rig.names(rig.flowA); n != "" {
		t.Fatalf("a refused create stored a step: %s", n)
	}
	each := rig.add(rig.flowA, map[string]any{"name": "Each", "kind": "for_each"})
	// Every kind may yield in a body: a prompt, a Workflow step, a nested
	// for-each and a join.
	rig.add(rig.flowA, map[string]any{"name": "Plan", "parent_step_id": each.ID, "yield": true})
	rig.add(rig.flowA, map[string]any{"name": "Call", "kind": "sub_workflow", "call_workflow_id": uuidString(rig.flowA2), "parent_step_id": each.ID, "yield": true})
	rig.add(rig.flowA, map[string]any{"name": "Inner", "kind": "for_each", "parent_step_id": each.ID, "yield": true})
	rig.add(rig.flowA, map[string]any{"name": "Join", "kind": "join", "parent_step_id": each.ID, "yield": true})
	rig.add(rig.flowA, map[string]any{"name": "Quiet", "parent_step_id": each.ID})
	by := rig.list(rig.flowA)
	for name, want := range map[string]bool{"Each": false, "Plan": true, "Call": true, "Inner": true, "Join": true, "Quiet": false} {
		if by[name].Yield != want {
			t.Errorf("%s yield = %v, want %v", name, by[name].Yield, want)
		}
	}
	// yield false on a top-level step is the default, and accepted.
	if r := rig.post(rig.flowA, map[string]any{"name": "Top", "yield": false}); r.code != http.StatusOK && r.code != http.StatusCreated {
		t.Fatalf("yield false at the top: %d %s", r.code, r.body)
	}
}

func TestWorkflowStepYieldPatch(t *testing.T) {
	rig := newStepRig(t)
	top := rig.add(rig.flowA, map[string]any{"name": "Top"})
	each := rig.add(rig.flowA, map[string]any{"name": "Each", "kind": "for_each"})
	other := rig.add(rig.flowA, map[string]any{"name": "Other", "kind": "for_each"})
	body := rig.add(rig.flowA, map[string]any{"name": "Body", "parent_step_id": each.ID})

	rig.wantDetail(rig.patch(rig.flowA, top.ID, map[string]any{"yield": true}), http.StatusUnprocessableEntity, "only a step inside a for-each body can yield")
	rig.wantDetail(rig.patch(rig.flowA, body.ID, map[string]any{"yield": nil}), http.StatusUnprocessableEntity, "yield may be left out but not null")
	if r := rig.patch(rig.flowA, top.ID, map[string]any{"yield": false}); r.code != http.StatusOK {
		t.Fatalf("yield false at the top: %d %s", r.code, r.body)
	}
	if r := rig.patch(rig.flowA, body.ID, map[string]any{"yield": true}); r.code != http.StatusOK {
		t.Fatalf("yield on a body step: %d %s", r.code, r.body)
	}
	// A patch that does not send yield keeps it.
	if r := rig.patch(rig.flowA, body.ID, map[string]any{"prompt": "changed"}); r.code != http.StatusOK || !rig.list(rig.flowA)["Body"].Yield {
		t.Fatalf("an unrelated patch dropped yield: %d %s", r.code, r.body)
	}
	// A move to another body keeps it.
	if r := rig.patch(rig.flowA, body.ID, map[string]any{"parent_step_id": other.ID}); r.code != http.StatusOK || !rig.list(rig.flowA)["Body"].Yield {
		t.Fatalf("a move between bodies: %d %s", r.code, r.body)
	}
	// A move to the top level is refused unless the same patch clears yield.
	rig.wantDetail(rig.patch(rig.flowA, body.ID, map[string]any{"parent_step_id": nil}), http.StatusUnprocessableEntity, "only a step inside a for-each body can yield")
	if s := rig.list(rig.flowA)["Body"]; parentOf(s) != other.ID || !s.Yield {
		t.Fatalf("a refused move changed the step: %+v", s)
	}
	if r := rig.patch(rig.flowA, body.ID, map[string]any{"parent_step_id": nil, "yield": false}); r.code != http.StatusOK {
		t.Fatalf("a move to the top with yield false: %d %s", r.code, r.body)
	}
	if s := rig.list(rig.flowA)["Body"]; s.ParentStepID != nil || s.Yield {
		t.Fatalf("after the move: %+v", s)
	}
}

// The run snapshot carries yield on a body step (IMM-3222), nested bodies
// included, and never on a step it reads as top level.
func TestSnapshotCarriesYield(t *testing.T) {
	t.Parallel()
	mk := func() pgtype.UUID { u, _ := newUUID(); return u }
	top, each, plan, inner, leaf := mk(), mk(), mk(), mk(), mk()
	step := func(id pgtype.UUID, name string, pos int32, kind string, parent pgtype.UUID, yield bool) stepRow {
		return stepRow{WorkflowStep: sqlc.WorkflowStep{ID: id, Name: name, Position: pos, Kind: kind, ParentStepID: parent, Yield: yield, InputMap: []byte(`{}`), Concurrency: 1}}
	}
	none := pgtype.UUID{}
	snap := snapshotOf(sqlc.Workflow{ID: mk(), Name: "W"}, workflowGraph{Steps: []stepRow{
		step(top, "Top", 0, kindPrompt, none, true),
		step(each, "Each", 1, kindForEach, none, false),
		step(plan, "Plan", 2, kindPrompt, each, true),
		step(inner, "Inner", 3, kindForEach, each, true),
		step(leaf, "Leaf", 4, kindPrompt, inner, true),
	}})
	if snap.Steps[0].Yield || snap.Steps[1].Yield {
		t.Fatalf("a top-level step yields in the snapshot: %+v", snap.Steps)
	}
	body := snap.Steps[1].Body
	if body == nil || len(body.Steps) != 2 || !body.Steps[0].Yield || !body.Steps[1].Yield || !body.Steps[1].Body.Steps[0].Yield {
		t.Fatalf("body = %+v", body)
	}
	raw, _ := json.Marshal(snap)
	if strings.Count(string(raw), `"yield":true`) != 3 {
		t.Fatalf("snapshot JSON %s, want yield true three times", raw)
	}
}
