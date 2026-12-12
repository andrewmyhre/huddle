package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// IMM-3219: a for-each's body is nested in the run snapshot, the top level
// holding top-level rows only, at any depth; links go with their scope.
func TestSnapshotNestsBodies(t *testing.T) {
	t.Parallel()
	mk := func() pgtype.UUID { u, _ := newUUID(); return u }
	w := sqlc.Workflow{ID: mk(), Name: "W"}
	top, each, plan, inner, deep, after, callee := mk(), mk(), mk(), mk(), mk(), mk(), mk()
	step := func(id pgtype.UUID, name string, pos int32, kind string, parent pgtype.UUID) stepRow {
		return stepRow{WorkflowStep: sqlc.WorkflowStep{ID: id, Name: name, Position: pos, Kind: kind, ParentStepID: parent, InputMap: []byte(`{}`), Concurrency: 1}}
	}
	none := pgtype.UUID{}
	g := workflowGraph{
		Steps: []stepRow{
			step(top, "Top", 0, kindPrompt, none),
			step(each, "Each", 1, kindForEach, none),
			step(plan, "Plan", 2, kindPrompt, each),
			step(inner, "Inner", 3, kindForEach, each),
			step(deep, "Deep", 4, kindSubWorkflow, inner),
			step(after, "After", 5, kindPrompt, none),
		},
		Links: []sqlc.WorkflowStepLink{
			{ID: mk(), FromStepID: each, ToStepID: after},
			{ID: mk(), FromStepID: plan, ToStepID: inner},
			{ID: mk(), FromStepID: deep},
			{ID: mk(), FromStepID: top, ToStepID: each},
			{ID: mk(), FromStepID: inner},
		},
	}
	g.Steps[4].CallWorkflowID = callee
	snap := snapshotOf(w, g)
	names := func(steps []RunSnapshotStep) string {
		var n []string
		for _, s := range steps {
			n = append(n, s.Name)
		}
		return strings.Join(n, ",")
	}
	if got := names(snap.Steps); got != "Top,Each,After" {
		t.Fatalf("top-level steps = %s, want Top,Each,After", got)
	}
	if len(snap.Unplaced) != 0 {
		t.Errorf("unplaced body steps %v", snap.Unplaced)
	}
	if len(snap.Links) != 2 || snap.Links[0].FromStepID != uuidString(top) || snap.Links[1].FromStepID != uuidString(each) {
		t.Errorf("top-level links = %+v, want Top>Each then Each>After", snap.Links)
	}
	if snap.Steps[0].Body != nil || snap.Steps[2].Body != nil {
		t.Errorf("a step with no body carries one: %+v", snap.Steps)
	}
	b := snap.Steps[1].Body
	if b == nil || names(b.Steps) != "Plan,Inner" {
		t.Fatalf("Each's body = %+v, want Plan,Inner", b)
	}
	// End has no target and sorts first, as at the top level.
	if len(b.Links) != 2 || b.Links[0].FromStepID != uuidString(inner) || b.Links[0].ToStepID != "" || b.Links[1].FromStepID != uuidString(plan) || b.Links[1].ToStepID != uuidString(inner) {
		t.Errorf("Each's body links = %+v, want Inner>End then Plan>Inner", b.Links)
	}
	nb := b.Steps[1].Body
	if nb == nil || names(nb.Steps) != "Deep" || len(nb.Links) != 1 || nb.Links[0].FromStepID != uuidString(deep) {
		t.Fatalf("Inner's body = %+v, want Deep with its End link", nb)
	}
	if nb.Steps[0].CallWorkflowID != uuidString(callee) {
		t.Errorf("the nested call = %q", nb.Steps[0].CallWorkflowID)
	}
	// Callee names reach body steps too.
	withCalleeNames(&snap, map[string]WorkflowRunSnapshot{uuidString(callee): {Name: "Callee"}})
	if got := snap.Steps[1].Body.Steps[1].Body.Steps[0].CallWorkflowName; got != "Callee" {
		t.Errorf("nested callee name = %q, want Callee", got)
	}
	// The body is stored as JSON and reads back the same; a body's links are
	// never null.
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	var back WorkflowRunSnapshot
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back.Steps[1].Body == nil || back.Steps[1].Body.Steps[1].Body == nil || back.Steps[1].Body.Steps[1].Body.Steps[0].Name != "Deep" {
		t.Errorf("round trip lost the bodies: %s", raw)
	}
	if strings.Contains(string(raw), `"links":null`) || strings.Contains(string(raw), `"steps":null`) {
		t.Errorf("a null list in the stored snapshot: %s", raw)
	}
	// A for-each with no body steps has no body.
	plain := snapshotOf(w, workflowGraph{Steps: []stepRow{step(each, "Each", 0, kindForEach, none)}})
	if plain.Steps[0].Body != nil || len(plain.Unplaced) != 0 {
		t.Errorf("a for-each with no body: %+v", plain)
	}
	if raw, _ := json.Marshal(plain); strings.Contains(string(raw), `"body"`) {
		t.Errorf("a snapshot without bodies carries a body key: %s", raw)
	}
}

// IMM-3219: the start check still sees body steps, and resolves a body step's
// callee through the run's called map.
func TestRunWarningsSeeBodySteps(t *testing.T) {
	t.Parallel()
	called := map[string]WorkflowRunSnapshot{"w2": {WorkflowID: "w2", Name: "Child", Inputs: []WorkflowDeclaredInput{{Name: "issue", Required: true}},
		Steps: []RunSnapshotStep{{ID: "c1", Name: "C1", Kind: kindPrompt}}, Links: []RunSnapshotLink{{FromStepID: "c1"}}}}
	top := WorkflowRunSnapshot{WorkflowID: "w1", Name: "Top", Called: called,
		Steps: []RunSnapshotStep{{ID: "t1", Name: "Each", Kind: kindForEach, ListPath: "inputs.list", Body: &RunSnapshotBody{
			Steps: []RunSnapshotStep{{ID: "b1", Name: "Call", Kind: kindSubWorkflow, CallWorkflowID: "w2"}},
			Links: []RunSnapshotLink{{FromStepID: "b1"}},
		}}},
		Links: []RunSnapshotLink{{FromStepID: "t1"}}}
	var found bool
	for _, w := range runWarnings(top) {
		if w.Kind == warnMissingInput && w.StepID == "b1" {
			found = true
		}
	}
	if !found {
		t.Errorf("warnings = %+v, want the body step's missing input", runWarnings(top))
	}
}

// IMM-3219: a run stored before bodies (and before kinds) has no body key and
// reads exactly as it did.
func TestOldSnapshotStillReads(t *testing.T) {
	t.Parallel()
	const stored = `{"workflow_id":"8b0c6c55-6e0f-4b8e-9a52-1f1e0f1c2d3e","name":"Old","description":"from before bodies","inputs":[{"name":"repo","label":"Repo","required":true}],` +
		`"steps":[{"id":"11111111-1111-4111-8111-111111111111","name":"Code","prompt":"code {{repo}}","skill":"","profile":"","position":0,"answers":[{"id":"33333333-3333-4333-8333-333333333333","label":"ok","position":0}]},` +
		`{"id":"22222222-2222-4222-8222-222222222222","name":"Review","prompt":"review","skill":"","profile":"","position":1,"answers":[]}],` +
		`"links":[{"from_step_id":"11111111-1111-4111-8111-111111111111","answer_id":"33333333-3333-4333-8333-333333333333","to_step_id":"22222222-2222-4222-8222-222222222222"},{"from_step_id":"22222222-2222-4222-8222-222222222222"}]}`
	d := runDetailOut(runRow{Run: sqlc.WorkflowRun{Snapshot: []byte(stored)}})
	s := d.Snapshot
	if s.Name != "Old" || len(s.Inputs) != 1 || len(s.Steps) != 2 || len(s.Links) != 2 || len(s.Unplaced) != 0 {
		t.Fatalf("old snapshot = %+v", s)
	}
	if s.Steps[0].Name != "Code" || s.Steps[0].Kind != "" || len(s.Steps[0].Answers) != 1 || s.Steps[1].Name != "Review" {
		t.Errorf("old steps = %+v", s.Steps)
	}
	for _, st := range s.Steps {
		if st.Body != nil {
			t.Errorf("old step %s has a body", st.Name)
		}
	}
	if s.Links[0].ToStepID != "22222222-2222-4222-8222-222222222222" || s.Links[1].ToStepID != "" {
		t.Errorf("old links = %+v", s.Links)
	}
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"body"`) {
		t.Errorf("the old snapshot reads back with a body key: %s", raw)
	}
	// The start check over it is what it was: nothing blocks.
	if bl := blockingWarnings(snapshotWarnings(s)); len(bl) != 0 {
		t.Errorf("blocking warnings over the old snapshot = %+v", bl)
	}
}

// IMM-3220 (the IMM-3219 review): a workflow with no body snapshots exactly as
// before bodies, byte for byte: no body key, top-level steps and links as they
// were. The golden JSON pins it.
func TestNoBodySnapshotGoldenJSON(t *testing.T) {
	t.Parallel()
	id := func(s string) pgtype.UUID { u, _ := parseUUID(s); return u }
	wid, code, each, review, ok, callee := id("8b0c6c55-6e0f-4b8e-9a52-1f1e0f1c2d3e"), id("11111111-1111-4111-8111-111111111111"),
		id("22222222-2222-4222-8222-222222222222"), id("44444444-4444-4444-8444-444444444444"), id("33333333-3333-4333-8333-333333333333"), id("55555555-5555-4555-8555-555555555555")
	w := sqlc.Workflow{ID: wid, Name: "Golden", Description: "no bodies", Inputs: []byte(`[{"name":"repo","label":"Repo","required":true}]`)}
	g := workflowGraph{
		Steps: []stepRow{
			{WorkflowStep: sqlc.WorkflowStep{ID: code, WorkflowID: wid, Name: "Code", Prompt: "code {{repo}}", Position: 0, Kind: kindPrompt, InputMap: []byte(`{}`), Concurrency: 1},
				Answers: []sqlc.WorkflowStepAnswer{{ID: ok, StepID: code, Label: "ok"}}},
			{WorkflowStep: sqlc.WorkflowStep{ID: each, WorkflowID: wid, Name: "Each", Position: 1, Kind: kindForEach, CallWorkflowID: callee,
				InputMap: []byte(`{"q":"{{item}}"}`), ListPath: "steps.code.output.ids", Concurrency: 2}},
			{WorkflowStep: sqlc.WorkflowStep{ID: review, WorkflowID: wid, Name: "Review", Prompt: "review", Position: 2, Kind: kindPrompt, InputMap: []byte(`{}`), Concurrency: 1}},
		},
		Links: []sqlc.WorkflowStepLink{
			{ID: id("66666666-6666-4666-8666-666666666666"), FromStepID: review},
			{ID: id("77777777-7777-4777-8777-777777777777"), FromStepID: each, ToStepID: review},
			{ID: id("88888888-8888-4888-8888-888888888888"), FromStepID: code, AnswerID: ok, ToStepID: each},
		},
	}
	raw, err := json.Marshal(snapshotOf(w, g))
	if err != nil {
		t.Fatal(err)
	}
	const golden = `{"workflow_id":"8b0c6c55-6e0f-4b8e-9a52-1f1e0f1c2d3e","name":"Golden","description":"no bodies","inputs":[{"name":"repo","label":"Repo","required":true,"description":""}],"steps":[` +
		`{"id":"11111111-1111-4111-8111-111111111111","name":"Code","prompt":"code {{repo}}","skill":"","profile":"","position":0,"answers":[{"id":"33333333-3333-4333-8333-333333333333","label":"ok","condition":""}],"kind":"prompt"},` +
		`{"id":"22222222-2222-4222-8222-222222222222","name":"Each","prompt":"","skill":"","profile":"","position":1,"answers":[],"kind":"for_each","call_workflow_id":"55555555-5555-4555-8555-555555555555","input_map":{"q":"{{item}}"},"list_path":"steps.code.output.ids","concurrency":2},` +
		`{"id":"44444444-4444-4444-8444-444444444444","name":"Review","prompt":"review","skill":"","profile":"","position":2,"answers":[],"kind":"prompt"}],` +
		`"links":[{"from_step_id":"44444444-4444-4444-8444-444444444444"},` +
		`{"from_step_id":"11111111-1111-4111-8111-111111111111","answer_id":"33333333-3333-4333-8333-333333333333","to_step_id":"22222222-2222-4222-8222-222222222222"},` +
		`{"from_step_id":"22222222-2222-4222-8222-222222222222","to_step_id":"44444444-4444-4444-8444-444444444444"}]}`
	// IMM-3262: no groups on the graph, no group key and no groups list: the golden is unchanged.
	if strings.Contains(string(raw), "group") {
		t.Errorf("group keys in a snapshot with no groups: %s", raw)
	}
	if string(raw) != golden {
		t.Errorf("snapshot JSON changed:\n got %s\nwant %s", raw, golden)
	}
}

// IMM-3262: the snapshot carries each step's group and the groups in use, once
// each in first-use order (top level first, then bodies depth first); a group
// no step is in is left out.
func TestSnapshotCarriesGroups(t *testing.T) {
	t.Parallel()
	id := func(s string) pgtype.UUID { u, _ := parseUUID(s); return u }
	wid, a, b, each, inner, loose := id("8b0c6c55-6e0f-4b8e-9a52-1f1e0f1c2d3e"), id("11111111-1111-4111-8111-111111111111"), id("22222222-2222-4222-8222-222222222222"),
		id("33333333-3333-4333-8333-333333333333"), id("44444444-4444-4444-8444-444444444444"), id("55555555-5555-4555-8555-555555555555")
	gTop, gBody, gUnused := id("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"), id("bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"), id("cccccccc-cccc-4ccc-8ccc-cccccccccccc")
	row := func(sid pgtype.UUID, name string, pos int32, kind string, parent, group pgtype.UUID) stepRow {
		return stepRow{WorkflowStep: sqlc.WorkflowStep{ID: sid, WorkflowID: wid, Name: name, Position: pos, Kind: kind, ParentStepID: parent, GroupID: group}}
	}
	none := pgtype.UUID{}
	w := sqlc.Workflow{ID: wid, Name: "Grouped"}
	g := workflowGraph{
		Steps: []stepRow{
			row(a, "A", 0, kindPrompt, none, gTop),
			row(each, "Each", 1, kindForEach, none, none),
			row(b, "B", 2, kindPrompt, none, gTop),
			row(inner, "Inner", 3, kindPrompt, each, gBody),
			row(loose, "Loose", 4, kindPrompt, each, none),
		},
		// Listed with the body's group first and an unused one: the order is the steps'.
		Groups: []sqlc.WorkflowStepGroup{
			{ID: gUnused, Label: "Unused", Color: "red"},
			{ID: gBody, Label: "In body", Color: "teal"},
			{ID: gTop, Label: "Top", Color: "blue"},
		},
	}
	snap := snapshotOf(w, g)
	if len(snap.Groups) != 2 || snap.Groups[0] != (RunSnapshotGroup{ID: uuidString(gTop), Label: "Top", Color: "blue"}) || snap.Groups[1] != (RunSnapshotGroup{ID: uuidString(gBody), Label: "In body", Color: "teal"}) {
		t.Fatalf("groups = %+v, want Top then In body", snap.Groups)
	}
	if snap.Steps[0].GroupID != uuidString(gTop) || snap.Steps[1].GroupID != "" || snap.Steps[2].GroupID != uuidString(gTop) {
		t.Errorf("top-level membership = %q %q %q", snap.Steps[0].GroupID, snap.Steps[1].GroupID, snap.Steps[2].GroupID)
	}
	bs := snap.Steps[1].Body.Steps
	if bs[0].GroupID != uuidString(gBody) || bs[1].GroupID != "" {
		t.Errorf("body membership = %q %q", bs[0].GroupID, bs[1].GroupID)
	}
	// Stored and read back, it is the same; an old snapshot with neither key still reads.
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	var back WorkflowRunSnapshot
	if err := json.Unmarshal(raw, &back); err != nil || len(back.Groups) != 2 || back.Steps[2].GroupID != uuidString(gTop) {
		t.Errorf("round trip: %v %s", err, raw)
	}
	var old WorkflowRunSnapshot
	if err := json.Unmarshal([]byte(`{"workflow_id":"`+uuidString(wid)+`","name":"Old","description":"","inputs":[],"steps":[{"id":"`+uuidString(a)+`","name":"A","prompt":"","skill":"","profile":"","position":0,"answers":[]}],"links":[]}`), &old); err != nil || len(old.Groups) != 0 || old.Steps[0].GroupID != "" {
		t.Errorf("an old snapshot: %v %+v", err, old)
	}
	// Without groups on the graph, steps carrying no group id produce none of the keys.
	g.Groups = nil
	for i := range g.Steps {
		g.Steps[i].GroupID = none
	}
	raw, err = json.Marshal(snapshotOf(w, g))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "group") {
		t.Errorf("a workflow with no groups has group keys: %s", raw)
	}
	// A step naming a group the graph does not hold adds no list entry (never, by the foreign key).
	g.Steps[0].GroupID = gTop
	if got := snapshotOf(w, g).Groups; len(got) != 0 {
		t.Errorf("groups from nowhere: %+v", got)
	}
}
