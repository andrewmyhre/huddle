package server

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgconn"
)

// Workflow sections over Postgres (IMM-3258): the replace with its deferred
// unique key, the CHECKs, the step delete and the move into a body handing a
// section on under the workflow's lock, the YAML round trip, and a section
// PATCH racing the delete of its first step. Runs where
// HUDDLE_TEST_DATABASE_URL is set.

type sectionDB struct {
	*stepDB
	wapi *WorkflowAPI
}

func newSectionDB(t *testing.T, slug string) *sectionDB {
	d := newStepDB(t, slug)
	return &sectionDB{stepDB: d, wapi: NewWorkflowAPI(d.pool, nil)}
}

func (s *sectionDB) patch(list ...WorkflowSectionIn) ([]WorkflowSection, error) {
	in := &PatchWorkflowInput{OrgID: uuidString(s.org), WorkflowID: uuidString(s.flow)}
	if list == nil {
		list = []WorkflowSectionIn{}
	}
	in.Body.Sections.Sent, in.Body.Sections.Value = true, list
	out, err := s.wapi.Patch(s.ctx, in)
	if err != nil {
		return nil, err
	}
	return out.Body.Workflow.Sections, nil
}

func (s *sectionDB) get() []WorkflowSection {
	s.t.Helper()
	out, err := s.wapi.Get(s.ctx, &WorkflowInput{OrgID: uuidString(s.org), WorkflowID: uuidString(s.flow)})
	if err != nil {
		s.t.Fatal(err)
	}
	return out.Body.Workflow.Sections
}

func (s *sectionDB) must(list ...WorkflowSectionIn) []WorkflowSection {
	s.t.Helper()
	out, err := s.patch(list...)
	if err != nil {
		s.t.Fatal(err)
	}
	return out
}

// firsts is each section's name and the name of its first step, in order.
func (s *sectionDB) firsts() string {
	s.t.Helper()
	names := map[string]string{}
	for _, st := range s.list() {
		names[st.ID] = st.Name
	}
	var out []string
	for _, sec := range s.get() {
		out = append(out, sec.Name+"@"+names[sec.FirstStepID])
	}
	return strings.Join(out, ",")
}

func want422(t *testing.T, err error, detail string) {
	t.Helper()
	var se huma.StatusError
	if !errors.As(err, &se) || se.GetStatus() != 422 || !strings.Contains(err.Error(), detail) {
		t.Fatalf("err = %v, want a 422 with %q", err, detail)
	}
}

func TestWorkflowSectionsOverPostgres(t *testing.T) {
	t.Parallel()
	d := newSectionDB(t, "wf-sections")
	ids := map[string]string{}
	for _, n := range []string{"a", "b", "c", "d"} {
		st, err := d.add(n)
		if err != nil {
			t.Fatal(err)
		}
		ids[n] = st.ID
	}
	// A for-each with a body step, at the end.
	each, err := d.api.Create(d.ctx, func() *CreateWorkflowStepInput {
		in := &CreateWorkflowStepInput{OrgID: uuidString(d.org), WorkflowID: uuidString(d.flow)}
		in.Body.Name, in.Body.Kind = "each", kindForEach
		return in
	}())
	if err != nil {
		t.Fatal(err)
	}
	ids["each"] = each.Body.Step.ID
	inner := &CreateWorkflowStepInput{OrgID: uuidString(d.org), WorkflowID: uuidString(d.flow)}
	inner.Body.Name, inner.Body.ParentStepID = "inner", ids["each"]
	innerOut, err := d.api.Create(d.ctx, inner)
	if err != nil {
		t.Fatal(err)
	}
	ids["inner"] = innerOut.Body.Step.ID

	if got := d.get(); got == nil || len(got) != 0 {
		t.Fatalf("sections of a new workflow = %#v, want an empty list", got)
	}
	// Create, then rename and recolour, keeping the id.
	got := d.must(WorkflowSectionIn{Name: "Gather data", Color: "blue", FirstStepID: ids["a"]})
	gather := got[0].ID
	got = d.must(WorkflowSectionIn{ID: gather, Name: " Gather ", Color: "teal", FirstStepID: ids["a"]}, WorkflowSectionIn{Name: "Consolidate", Color: "orange", FirstStepID: ids["c"]})
	if len(got) != 2 || got[0].ID != gather || got[0].Name != "Gather" || got[0].Color != "teal" || got[1].Name != "Consolidate" {
		t.Fatalf("sections = %+v", got)
	}
	consolidate := got[1].ID
	// Two sections swap first steps in one PATCH: the unique key is checked
	// at the end of the statement.
	got = d.must(WorkflowSectionIn{ID: gather, Name: "Gather", Color: "teal", FirstStepID: ids["c"]}, WorkflowSectionIn{ID: consolidate, Name: "Consolidate", Color: "orange", FirstStepID: ids["a"]})
	if d.firsts() != "Consolidate@a,Gather@c" {
		t.Fatalf("after a swap: %s", d.firsts())
	}
	// The rules: a body step, an unknown step, a bad colour, the limit.
	_, err = d.patch(WorkflowSectionIn{Name: "S", Color: "blue", FirstStepID: ids["inner"]})
	want422(t, err, "must start at a top-level step")
	_, err = d.patch(WorkflowSectionIn{Name: "S", Color: "blue", FirstStepID: gather})
	want422(t, err, "is not a step of this workflow")
	_, err = d.patch(WorkflowSectionIn{Name: "S", Color: "magenta", FirstStepID: ids["a"]})
	want422(t, err, "colour must be one of")
	if d.firsts() != "Consolidate@a,Gather@c" {
		t.Fatalf("a refused PATCH changed the sections: %s", d.firsts())
	}
	// The table's own CHECKs and keys hold for any other writer.
	// A bad colour, an untrimmed or long name, and a second section at a's.
	for _, c := range []struct{ name, color, step string }{
		{"x", "magenta", "b"}, {" x", "blue", "b"}, {strings.Repeat("x", 61), "blue", "b"}, {"x", "blue", "a"},
	} {
		var pgErr *pgconn.PgError
		_, err := d.pool.Exec(d.ctx, `INSERT INTO workflow_sections (id, workflow_id, name, color, first_step_id) VALUES (gen_random_uuid(), $1, $2, $3, $4)`,
			d.flow, c.name, c.color, mustUUID(t, ids[c.step]))
		if !errors.As(err, &pgErr) || !strings.HasPrefix(pgErr.Code, "23") {
			t.Errorf("%+v: err = %v, want a constraint violation", c, err)
		}
	}

	// Deleting a section's first step moves it to the next top-level step.
	if err := d.remove(ids["a"]); err != nil {
		t.Fatal(err)
	}
	if d.firsts() != "Consolidate@b,Gather@c" {
		t.Fatalf("after a deleted: %s, want Consolidate moved to b", d.firsts())
	}
	// Moving b into the body: the next step c starts Gather, so Consolidate
	// is dropped.
	mv := &PatchWorkflowStepInput{OrgID: uuidString(d.org), WorkflowID: uuidString(d.flow), StepID: ids["b"]}
	mv.Body.ParentStepID.Sent, mv.Body.ParentStepID.Value = true, ids["each"]
	if _, err := d.api.Patch(d.ctx, mv); err != nil {
		t.Fatal(err)
	}
	if d.firsts() != "Gather@c" {
		t.Fatalf("after b moved into the body: %s, want Consolidate dropped", d.firsts())
	}
	// Moving c into the body moves Gather to d.
	mv.StepID = ids["c"]
	if _, err := d.api.Patch(d.ctx, mv); err != nil {
		t.Fatal(err)
	}
	if d.firsts() != "Gather@d" {
		t.Fatalf("after c moved into the body: %s, want Gather at d", d.firsts())
	}
	// Deleting d moves it to each (the body steps are skipped); deleting each,
	// the last top-level step, drops it.
	if err := d.remove(ids["d"]); err != nil {
		t.Fatal(err)
	}
	if d.firsts() != "Gather@each" {
		t.Fatalf("after d deleted: %s", d.firsts())
	}
	if err := d.remove(ids["each"]); err != nil {
		t.Fatal(err)
	}
	if got := d.get(); len(got) != 0 {
		t.Fatalf("after the last step deleted: %+v, want no sections", got)
	}
}

func TestWorkflowSectionsLimitOverPostgres(t *testing.T) {
	t.Parallel()
	d := newSectionDB(t, "wf-sections-limit")
	var list []WorkflowSectionIn
	for i := 0; i <= maxWorkflowSections; i++ {
		st, err := d.add(fmt.Sprintf("s%02d", i))
		if err != nil {
			t.Fatal(err)
		}
		list = append(list, WorkflowSectionIn{Name: st.Name, Color: sectionColors[i%len(sectionColors)], FirstStepID: st.ID})
	}
	if got := d.must(list[:maxWorkflowSections]...); len(got) != maxWorkflowSections || got[0].Name != "s00" || got[49].Name != "s49" {
		t.Fatalf("50 sections: %d", len(got))
	}
	_, err := d.patch(list...)
	want422(t, err, "at most 50 sections")
}

func TestWorkflowSectionsYAMLOverPostgres(t *testing.T) {
	t.Parallel()
	d := newSectionDB(t, "wf-sections-yaml")
	out, err := d.wapi.Import(d.ctx, &ImportWorkflowInput{OrgID: uuidString(d.org), RawBody: []byte(sectionsFixture)})
	if err != nil {
		t.Fatal(err)
	}
	w := out.Body.Workflow
	exp, err := d.wapi.Export(d.ctx, &ExportWorkflowInput{OrgID: uuidString(d.org), WorkflowID: w.ID})
	if err != nil {
		t.Fatal(err)
	}
	if string(exp.Body) != sectionsFixture {
		t.Errorf("export differs from the imported file:\n%s", exp.Body)
	}
	g, err := d.wapi.Get(d.ctx, &WorkflowInput{OrgID: uuidString(d.org), WorkflowID: w.ID})
	if err != nil {
		t.Fatal(err)
	}
	if sectionNames(g.Body.Workflow.Sections) != "Gather data/blue,Consolidate/orange" {
		t.Errorf("imported sections = %+v", g.Body.Workflow.Sections)
	}
	// A refused file writes nothing.
	_, err = d.wapi.Import(d.ctx, &ImportWorkflowInput{OrgID: uuidString(d.org), RawBody: []byte(strings.Replace(strings.Replace(sectionsFixture, "color: orange", "color: magenta", 1), "name: Sectioned", "name: Refused", 1))})
	var se huma.StatusError
	if !errors.As(err, &se) || se.GetStatus() != 400 {
		t.Fatalf("bad colour import: %v, want 400", err)
	}
	var n int
	if err := d.pool.QueryRow(d.ctx, `SELECT count(*) FROM workflows WHERE organization_id = $1 AND name = 'Refused'`, d.org).Scan(&n); err != nil || n != 0 {
		t.Errorf("refused import left %d workflows (%v)", n, err)
	}
}

// A section PATCH naming a step beside the delete of that step: under the
// workflow's lock either the PATCH lands first and the delete hands the
// section on to the next step, or the delete lands first and the PATCH is
// refused. Without the lock the PATCH could check a step the delete then
// removes, and the section would be lost with it.
func TestWorkflowSectionsConcurrentPatchAndDeleteOverPostgres(t *testing.T) {
	t.Parallel()
	d := newSectionDB(t, "wf-sections-race")
	if _, err := d.add("keep"); err != nil {
		t.Fatal(err)
	}
	for round := 0; round < 20; round++ {
		first, err := d.add(fmt.Sprintf("first%d", round))
		if err != nil {
			t.Fatal(err)
		}
		next, err := d.add(fmt.Sprintf("next%d", round))
		if err != nil {
			t.Fatal(err)
		}
		errs := together(
			func() error {
				_, err := d.patch(WorkflowSectionIn{Name: fmt.Sprintf("r%d", round), Color: "green", FirstStepID: first.ID})
				return err
			},
			func() error { return d.remove(first.ID) },
		)
		if errs[1] != nil {
			t.Fatalf("round %d: delete: %v", round, errs[1])
		}
		got := d.get()
		switch {
		case errs[0] == nil:
			if len(got) != 1 || got[0].FirstStepID != next.ID {
				t.Fatalf("round %d: PATCH landed, sections %+v, want one at %s (handed on by the delete)", round, got, next.Name)
			}
		default:
			want422(t, errs[0], "is not a step of this workflow")
			if len(got) != 0 {
				t.Fatalf("round %d: PATCH refused, sections %+v, want none", round, got)
			}
		}
		// Clear for the next round.
		d.must()
		if err := d.remove(next.ID); err != nil {
			t.Fatal(err)
		}
	}
}
