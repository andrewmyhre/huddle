package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Workflow sections (IMM-3258) over the in-memory stores: the workflow PATCH's
// replace and its rules, the step routes handing a section on when its first
// step goes, and the YAML. The SQL (the CHECKs, the deferred unique key, the
// lock) is workflow_sections_db_test.go's.

// sectionSteps gives the workflow w top-level steps named by tops, then a
// for-each "each" with one body step "inner", and returns the ids by name.
func sectionSteps(rig *workflowRig, w string, tops ...string) map[string]string {
	rig.t.Helper()
	id, err := parseUUID(w)
	if err != nil {
		rig.t.Fatal(err)
	}
	ids := map[string]string{}
	var steps []stepRow
	add := func(name, kind string, parent pgtype.UUID) pgtype.UUID {
		sid, _ := newUUID()
		steps = append(steps, stepRow{WorkflowStep: sqlc.WorkflowStep{ID: sid, WorkflowID: id, Name: name, Kind: kind, ParentStepID: parent, Position: int32(len(steps))}})
		ids[name] = uuidString(sid)
		return sid
	}
	for _, n := range tops {
		add(n, kindPrompt, pgtype.UUID{})
	}
	each := add("each", kindForEach, pgtype.UUID{})
	add("inner", kindPrompt, each)
	rig.store.mu.Lock()
	if rig.store.graphs == nil {
		rig.store.graphs = map[pgtype.UUID]workflowGraph{}
	}
	rig.store.graphs[id] = workflowGraph{Steps: steps}
	rig.store.mu.Unlock()
	return ids
}

func sec(id, name, color, first string) map[string]any {
	m := map[string]any{"name": name, "color": color, "first_step_id": first}
	if id != "" {
		m["id"] = id
	}
	return m
}

func (rig *workflowRig) patchSections(w string, list ...map[string]any) Workflow {
	rig.t.Helper()
	if list == nil {
		list = []map[string]any{}
	}
	rec := rig.send(http.MethodPatch, rig.path(rig.orgA, w), map[string]any{"sections": list})
	rig.want(rec, http.StatusOK)
	return decodeWorkflow(rig.t, rec.Body.String())
}

func sectionNames(list []WorkflowSection) string {
	var out []string
	for _, s := range list {
		out = append(out, s.Name+"/"+s.Color)
	}
	return strings.Join(out, ",")
}

func TestWorkflowSectionsCreateRenameRecolourRemove(t *testing.T) {
	rig := newWorkflowRig(t)
	w := rig.create(rig.orgA, "Big flow", "")
	if w.Sections == nil || len(w.Sections) != 0 {
		t.Fatalf("a new workflow's sections = %#v, want an empty list (the implicit default section has no row)", w.Sections)
	}
	ids := sectionSteps(rig, w.ID, "a", "b", "c")

	// Renaming the default section stores one at the first top-level step.
	got := rig.patchSections(w.ID, sec("", "Gather data", "blue", ids["a"]))
	if len(got.Sections) != 1 || got.Sections[0].ID == "" || got.Sections[0].Name != "Gather data" || got.Sections[0].FirstStepID != ids["a"] {
		t.Fatalf("sections = %+v", got.Sections)
	}
	gather := got.Sections[0].ID

	// Rename and recolour keep the id; a new section is added; the list comes
	// back in step order whatever order it was sent in. Names are trimmed.
	got = rig.patchSections(w.ID, sec("", "Consolidate", "orange", ids["c"]), sec(gather, "  Gather  ", "green", ids["a"]))
	if sectionNames(got.Sections) != "Gather/green,Consolidate/orange" || got.Sections[0].ID != gather || got.Sections[1].FirstStepID != ids["c"] {
		t.Fatalf("sections = %+v, want Gather (kept id) then Consolidate", got.Sections)
	}
	consolidate := got.Sections[1].ID

	// GET and the list carry them; a PATCH without sections keeps them.
	rec := rig.send(http.MethodGet, rig.path(rig.orgA, w.ID), nil)
	rig.want(rec, http.StatusOK)
	if g := decodeWorkflow(t, rec.Body.String()); sectionNames(g.Sections) != "Gather/green,Consolidate/orange" {
		t.Errorf("get sections = %+v", g.Sections)
	}
	rig.want(rig.send(http.MethodPatch, rig.path(rig.orgA, w.ID), map[string]any{"name": "Bigger flow"}), http.StatusOK)
	rec = rig.send(http.MethodGet, rig.path(rig.orgA, ""), nil)
	rig.want(rec, http.StatusOK)
	var list struct {
		Workflows []Workflow `json:"workflows"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list.Workflows) != 1 || sectionNames(list.Workflows[0].Sections) != "Gather/green,Consolidate/orange" {
		t.Errorf("list = %s", rec.Body)
	}

	// Leaving a section out removes it; moving one keeps its id.
	got = rig.patchSections(w.ID, sec(consolidate, "Consolidate", "orange", ids["b"]))
	if len(got.Sections) != 1 || got.Sections[0].ID != consolidate || got.Sections[0].FirstStepID != ids["b"] {
		t.Fatalf("sections = %+v", got.Sections)
	}
	// An empty list removes every section.
	if got = rig.patchSections(w.ID); len(got.Sections) != 0 {
		t.Fatalf("sections = %+v, want none", got.Sections)
	}
}

func TestWorkflowSectionsRefused(t *testing.T) {
	rig := newWorkflowRig(t)
	w := rig.create(rig.orgA, "Flow", "")
	ids := sectionSteps(rig, w.ID, "a", "b")
	kept := rig.patchSections(w.ID, sec("", "Kept", "gray", ids["a"])).Sections[0].ID
	other, _ := newUUID()
	for _, tc := range []struct {
		name   string
		body   any
		detail string
	}{
		{"null", nil, "may be left out but not null"},
		{"bad colour", []any{sec("", "S", "magenta", ids["b"])}, "colour must be one of gray, blue, green, amber, red, orange, purple, teal, pink"},
		{"hex colour", []any{sec("", "S", "#ff0000", ids["b"])}, "colour must be one of"},
		{"css token", []any{sec("", "S", "--tone-blue", ids["b"])}, "colour must be one of"},
		{"blank name", []any{sec("", "   ", "blue", ids["b"])}, "name must not be blank"},
		{"long name", []any{sec("", strings.Repeat("x", 61), "blue", ids["b"])}, "at most 60 characters"},
		{"NUL", []any{sec("", "a\x00b", "blue", ids["b"])}, "NUL character"},
		{"body step", []any{sec("", "S", "blue", ids["inner"])}, "must start at a top-level step"},
		{"unknown step", []any{sec("", "S", "blue", uuidString(other))}, "is not a step of this workflow"},
		{"not a uuid", []any{sec("", "S", "blue", "nope")}, "body.sections[0].first_step_id"},
		{"same step", []any{sec("", "S", "blue", ids["b"]), sec("", "T", "red", ids["b"])}, "two sections start at the same step"},
		{"listed twice", []any{sec(kept, "S", "blue", ids["a"]), sec(kept, "T", "red", ids["b"])}, "listed twice"},
		{"unknown id", []any{sec(uuidString(other), "S", "blue", ids["b"])}, "no section with that id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := rig.send(http.MethodPatch, rig.path(rig.orgA, w.ID), map[string]any{"sections": tc.body})
			if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), tc.detail) {
				t.Fatalf("status %d %s, want 422 with %q", rec.Code, rec.Body, tc.detail)
			}
		})
	}
	rec := rig.send(http.MethodGet, rig.path(rig.orgA, w.ID), nil)
	if g := decodeWorkflow(t, rec.Body.String()); sectionNames(g.Sections) != "Kept/gray" {
		t.Errorf("a refused PATCH changed the sections: %+v", g.Sections)
	}
}

func TestWorkflowSectionsLimit(t *testing.T) {
	rig := newWorkflowRig(t)
	w := rig.create(rig.orgA, "Long flow", "")
	var names []string
	for i := 0; i <= maxWorkflowSections; i++ {
		names = append(names, fmt.Sprintf("s%d", i))
	}
	ids := sectionSteps(rig, w.ID, names...)
	var list []map[string]any
	for i := 0; i < maxWorkflowSections; i++ {
		list = append(list, sec("", names[i], sectionColors[i%len(sectionColors)], ids[names[i]]))
	}
	if got := rig.patchSections(w.ID, list...); len(got.Sections) != maxWorkflowSections {
		t.Fatalf("50 sections: got %d", len(got.Sections))
	}
	list = append(list, sec("", "one more", "blue", ids[names[maxWorkflowSections]]))
	rec := rig.send(http.MethodPatch, rig.path(rig.orgA, w.ID), map[string]any{"sections": list})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "at most 50 sections") {
		t.Fatalf("51 sections: %d %s", rec.Code, rec.Body)
	}
}

// The permission is the workflow PATCH's: Workflows Patch.
func TestWorkflowSectionsNeedWorkflowPatch(t *testing.T) {
	rig := newWorkflowRig(t)
	w := rig.create(rig.orgA, "Flow", "")
	ids := sectionSteps(rig, w.ID, "a")
	rig.grant(rig.orgA, Read)
	rec := rig.send(http.MethodPatch, rig.path(rig.orgA, w.ID), map[string]any{"sections": []any{sec("", "S", "blue", ids["a"])}})
	rig.want(rec, http.StatusForbidden)
}

func TestSectionMoves(t *testing.T) {
	mk := func() pgtype.UUID { id, _ := newUUID(); return id }
	a, b, c, d, each, inner := mk(), mk(), mk(), mk(), mk(), mk()
	// Order: a, each (inner in its body), b, c, d.
	steps := []stepRow{
		{WorkflowStep: sqlc.WorkflowStep{ID: a, Position: 0}},
		{WorkflowStep: sqlc.WorkflowStep{ID: each, Position: 1}},
		{WorkflowStep: sqlc.WorkflowStep{ID: inner, Position: 2, ParentStepID: each}},
		{WorkflowStep: sqlc.WorkflowStep{ID: b, Position: 3}},
		{WorkflowStep: sqlc.WorkflowStep{ID: c, Position: 4}},
		{WorkflowStep: sqlc.WorkflowStep{ID: d, Position: 5}},
	}
	s1, s2, s3 := mk(), mk(), mk()
	sections := []sqlc.WorkflowSection{{ID: s1, FirstStepID: a}, {ID: s2, FirstStepID: c}, {ID: s3, FirstStepID: d}}
	is := func(x pgtype.UUID) func(pgtype.UUID) bool { return func(y pgtype.UUID) bool { return x == y } }

	// a goes: s1 moves to each, the next top-level step (body steps skipped).
	moves, drops := sectionMoves(sections, steps, is(a))
	if moves[s1] != each || len(drops) != 0 || len(moves) != 1 {
		t.Errorf("a leaving: moves %v drops %v, want s1 to each", moves, drops)
	}
	// c goes: the next step d starts s3, so s2 is dropped.
	moves, drops = sectionMoves(sections, steps, is(c))
	if len(moves) != 0 || len(drops) != 1 || drops[0] != s2 {
		t.Errorf("c leaving: moves %v drops %v, want s2 dropped", moves, drops)
	}
	// d goes: no step follows, so s3 is dropped.
	moves, drops = sectionMoves(sections, steps, is(d))
	if len(moves) != 0 || len(drops) != 1 || drops[0] != s3 {
		t.Errorf("d leaving: moves %v drops %v, want s3 dropped", moves, drops)
	}
	// b goes: it starts no section, so nothing changes.
	if moves, drops = sectionMoves(sections, steps, is(b)); len(moves)+len(drops) != 0 {
		t.Errorf("b leaving: moves %v drops %v", moves, drops)
	}
}

// The step routes hand a section on when its first step is deleted or moved
// into a body, or drop it.
func TestWorkflowSectionsFollowStepDeleteAndMove(t *testing.T) {
	rig := newStepRig(t)
	a := rig.add(rig.flowA, map[string]any{"name": "a"})
	each := rig.add(rig.flowA, map[string]any{"name": "each", "kind": "for_each"})
	b := rig.add(rig.flowA, map[string]any{"name": "b"})
	c := rig.add(rig.flowA, map[string]any{"name": "c"})
	d := rig.add(rig.flowA, map[string]any{"name": "d"})
	id := func(s string) pgtype.UUID { u, _ := parseUUID(s); return u }
	s1, _ := newUUID()
	s2, _ := newUUID()
	s3, _ := newUUID()
	rig.store.mu.Lock()
	rig.store.sections = []sqlc.WorkflowSection{
		{ID: s1, WorkflowID: rig.flowA, Name: "one", Color: "blue", FirstStepID: id(b.ID)},
		{ID: s2, WorkflowID: rig.flowA, Name: "two", Color: "red", FirstStepID: id(c.ID)},
		{ID: s3, WorkflowID: rig.flowA, Name: "three", Color: "teal", FirstStepID: id(d.ID)},
	}
	rig.store.mu.Unlock()
	firsts := func() map[pgtype.UUID]string {
		rig.store.mu.Lock()
		defer rig.store.mu.Unlock()
		out := map[pgtype.UUID]string{}
		for _, s := range rig.store.sections {
			out[s.ID] = uuidString(s.FirstStepID)
		}
		return out
	}

	// b moves into each's body: the next top-level step, c, starts s2, so s1
	// is dropped.
	rig.want(rig.send(http.MethodPatch, rig.path(rig.orgA, rig.flowA, b.ID), map[string]any{"parent_step_id": each.ID}), http.StatusOK)
	if f := firsts(); len(f) != 2 || f[s2] != c.ID || f[s3] != d.ID {
		t.Fatalf("after b moved into a body: %v, want s1 dropped (c already starts s2)", f)
	}
	// Give a a section, then move a into the body: it moves to each.
	rig.store.mu.Lock()
	rig.store.sections = append(rig.store.sections, sqlc.WorkflowSection{ID: s1, WorkflowID: rig.flowA, Name: "one", Color: "blue", FirstStepID: id(a.ID)})
	rig.store.mu.Unlock()
	rig.want(rig.send(http.MethodPatch, rig.path(rig.orgA, rig.flowA, a.ID), map[string]any{"parent_step_id": each.ID}), http.StatusOK)
	if f := firsts(); f[s1] != each.ID {
		t.Fatalf("after a moved into a body: %v, want s1 at each", f)
	}
	// Deleting c: the next step, d, starts s3, so s2 is dropped.
	rig.want(rig.send(http.MethodDelete, rig.path(rig.orgA, rig.flowA, c.ID), nil), http.StatusNoContent)
	if f := firsts(); len(f) != 2 || f[s1] != each.ID || f[s3] != d.ID {
		t.Fatalf("after c deleted: %v, want s2 dropped", f)
	}
	// Deleting d, the last step, drops s3.
	rig.want(rig.send(http.MethodDelete, rig.path(rig.orgA, rig.flowA, d.ID), nil), http.StatusNoContent)
	if f := firsts(); len(f) != 1 || f[s1] != each.ID {
		t.Fatalf("after d deleted: %v, want s3 dropped", f)
	}
	// A new last step, then deleting each moves s1 to it.
	e := rig.add(rig.flowA, map[string]any{"name": "e"})
	rig.want(rig.send(http.MethodDelete, rig.path(rig.orgA, rig.flowA, each.ID), nil), http.StatusNoContent)
	if f := firsts(); len(f) != 1 || f[s1] != e.ID {
		t.Fatalf("after each deleted: %v, want s1 at e", f)
	}
}

const sectionsFixture = `version: 1
name: Sectioned
sections:
  - name: Gather data
    color: blue
    from: fetch
  - name: Consolidate
    color: orange
    from: merge
steps:
  - key: fetch
    name: Fetch
    prompt: Fetch it.
  - key: each
    name: Each
    kind: for_each
    list: steps.fetch.output.items
    steps:
      - key: look
        name: Look
        prompt: Look at it.
  - key: merge
    name: Merge
    prompt: Merge them.
`

func TestWorkflowSectionsYAMLRoundTrip(t *testing.T) {
	rig := newWorkflowRig(t)
	rec := rig.importYAML(rig.orgA, sectionsFixture)
	rig.want(rec, http.StatusCreated)
	w := decodeWorkflow(t, rec.Body.String())
	rec = rig.send(http.MethodGet, rig.path(rig.orgA, w.ID), nil)
	rig.want(rec, http.StatusOK)
	if g := decodeWorkflow(t, rec.Body.String()); sectionNames(g.Sections) != "Gather data/blue,Consolidate/orange" {
		t.Fatalf("imported sections = %+v", g.Sections)
	}
	rec = rig.export(rig.orgA, w.ID)
	rig.want(rec, http.StatusOK)
	if rec.Body.String() != sectionsFixture {
		t.Errorf("export differs from the imported file:\n%s\nwant:\n%s", rec.Body, sectionsFixture)
	}
	// Listed out of step order, they import and export in step order.
	swapped := strings.Replace(sectionsFixture, `  - name: Gather data
    color: blue
    from: fetch
  - name: Consolidate
    color: orange
    from: merge
`, `  - name: Consolidate
    color: orange
    from: merge
  - name: Gather data
    color: blue
    from: fetch
`, 1)
	swapped = strings.Replace(swapped, "name: Sectioned", "name: Sectioned again", 1)
	rec = rig.importYAML(rig.orgA, swapped)
	rig.want(rec, http.StatusCreated)
	rec = rig.export(rig.orgA, decodeWorkflow(t, rec.Body.String()).ID)
	if want := strings.Replace(sectionsFixture, "name: Sectioned", "name: Sectioned again", 1); rec.Body.String() != want {
		t.Errorf("export of a file with sections out of order:\n%s", rec.Body)
	}
}

func TestWorkflowSectionsYAMLRefused(t *testing.T) {
	rig := newWorkflowRig(t)
	for _, tc := range []struct {
		name, from, to, path, detail string
	}{
		{"unknown colour", "color: orange", "color: magenta", "body.sections[1].color", "colour must be one of"},
		{"unknown step", "from: merge", "from: nowhere", "body.sections[1].from", "which is not the key of a step"},
		{"body step", "from: merge", "from: look", "body.sections[1].from", "a step inside a for-each's body"},
		{"same step", "from: merge", "from: fetch", "body.sections[1].from", "sections[0] also starts at"},
		{"blank name", "name: Consolidate", "name: ' '", "body.sections[1].name", "must not be blank"},
		{"missing from", "    from: merge\n", "", "body.sections[1].from", "from is required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := rig.importYAML(rig.orgA, strings.Replace(sectionsFixture, tc.from, tc.to, 1))
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), tc.detail) || !strings.Contains(rec.Body.String(), tc.path) {
				t.Fatalf("status %d %s, want 400 at %s with %q", rec.Code, rec.Body, tc.path, tc.detail)
			}
		})
	}
	var many strings.Builder
	many.WriteString("version: 1\nname: Many\nsections:\n")
	for i := 0; i <= maxWorkflowSections; i++ {
		fmt.Fprintf(&many, "  - name: s%d\n    color: blue\n    from: s%d\n", i, i)
	}
	many.WriteString("steps:\n")
	for i := 0; i <= maxWorkflowSections; i++ {
		fmt.Fprintf(&many, "  - key: s%d\n    name: S%d\n    prompt: p\n", i, i)
	}
	rec := rig.importYAML(rig.orgA, many.String())
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "at most 50 sections") {
		t.Fatalf("51 sections: %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rig.snapshot(), "Sectioned") {
		t.Error("a refused file was imported")
	}
}
