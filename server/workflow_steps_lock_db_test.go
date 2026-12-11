package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Step and answer writes of one workflow are serialized by the workflow's row
// lock (IMM-2029): a move reads the order inside its transaction, so a delete
// or an append running beside it cannot leave a gap or a clash. Postgres only.

type stepDB struct {
	t    *testing.T
	pool *pgxpool.Pool
	q    *sqlc.Queries
	api  *WorkflowStepAPI
	ctx  context.Context
	org  pgtype.UUID
	flow pgtype.UUID
}

func newStepDB(t *testing.T, slug string) *stepDB {
	t.Helper()
	pool := testDBPool(t)
	ctx := noteRequestSession(context.Background(), &Session{UserID: testSub})
	q := sqlc.New(pool)
	org, _ := newUUID()
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: org, Slug: slug, Name: slug, CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	flow, _ := newUUID()
	if _, err := q.InsertWorkflow(ctx, sqlc.InsertWorkflowParams{ID: flow, OrganizationID: org, Name: "w", CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	return &stepDB{t: t, pool: pool, q: q, api: NewWorkflowStepAPI(pool, nil), ctx: ctx, org: org, flow: flow}
}

func (s *stepDB) add(name string, answers ...string) (WorkflowStep, error) {
	in := &CreateWorkflowStepInput{OrgID: uuidString(s.org), WorkflowID: uuidString(s.flow)}
	in.Body.Name = name
	for _, a := range answers {
		in.Body.Answers = append(in.Body.Answers, AnswerInput{Label: a})
	}
	out, err := s.api.Create(s.ctx, in)
	if err != nil {
		return WorkflowStep{}, err
	}
	return out.Body.Step, nil
}

func (s *stepDB) list() []WorkflowStep {
	out, err := s.api.List(s.ctx, &WorkflowStepsInput{OrgID: uuidString(s.org), WorkflowID: uuidString(s.flow)})
	if err != nil {
		s.t.Fatal(err)
	}
	return out.Body.Steps
}

// dense fails unless the steps sit at 0, 1, 2 ... with no gap and no repeat.
func (s *stepDB) dense(when string) []WorkflowStep {
	s.t.Helper()
	steps := s.list()
	for i, st := range steps {
		if st.Position != i {
			s.t.Errorf("%s: step %q is at position %d at index %d (positions must be 0..n-1)", when, st.Name, st.Position, i)
			break
		}
	}
	return steps
}

func (s *stepDB) move(id string, to int) error {
	in := &PatchWorkflowStepInput{OrgID: uuidString(s.org), WorkflowID: uuidString(s.flow), StepID: id}
	in.Body.Position.Sent, in.Body.Position.Value = true, to
	_, err := s.api.Patch(s.ctx, in)
	return err
}

func (s *stepDB) remove(id string) error {
	_, err := s.api.Delete(s.ctx, &WorkflowStepInput{OrgID: uuidString(s.org), WorkflowID: uuidString(s.flow), StepID: id})
	return err
}

// together runs the functions at once, released by one gate, and returns their errors.
func together(fs ...func() error) []error {
	errs := make([]error, len(fs))
	gate := make(chan struct{})
	var wg sync.WaitGroup
	for i, f := range fs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-gate
			errs[i] = f()
		}()
	}
	close(gate)
	wg.Wait()
	return errs
}

// A move beside a delete and an append: each round, one step is deleted, the
// last is moved to the front and a new one is appended, all at once. Without
// the lock the move is computed from an order the delete changes, and a round
// ends with a gap, a repeat or a unique violation.
func TestWorkflowStepConcurrentMoveDeleteAppendKeepPositionsDense(t *testing.T) {
	t.Parallel()
	d := newStepDB(t, "wfs-lock-a")
	for i := 0; i < 6; i++ {
		if _, err := d.add(fmt.Sprintf("s%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	for round := 0; round < 25; round++ {
		steps := d.list()
		first, last := steps[0], steps[len(steps)-1]
		errs := together(
			func() error { return d.remove(first.ID) },
			func() error { return d.move(last.ID, 0) },
			func() error { _, err := d.add(fmt.Sprintf("r%d", round)); return err },
		)
		for i, err := range errs {
			if err != nil {
				t.Fatalf("round %d: call %d failed: %v", round, i, err)
			}
		}
		d.dense(fmt.Sprintf("round %d", round))
		if got := d.list(); len(got) != 6 || got[0].ID != last.ID {
			names := []string{}
			for _, s := range got {
				names = append(names, s.Name)
			}
			t.Fatalf("round %d: order %v, want 6 steps with %q first", round, names, last.Name)
		}
	}
}

// Appends at once: every one succeeds, at its own place. The position
// constraint alone would turn the losers into errors.
func TestWorkflowStepConcurrentAppendsAllLandAndStayDense(t *testing.T) {
	t.Parallel()
	d := newStepDB(t, "wfs-lock-b")
	var fs []func() error
	for i := 0; i < 12; i++ {
		fs = append(fs, func() error { _, err := d.add(fmt.Sprintf("a%02d", i), "x", "y"); return err })
	}
	for i, err := range together(fs...) {
		if err != nil {
			t.Errorf("append %d: %v", i, err)
		}
	}
	if steps := d.dense("after the appends"); len(steps) != 12 {
		t.Errorf("%d steps, want 12", len(steps))
	}
}

// The answers over Postgres: ids survive a rename and a reorder, a removed id
// is gone, a swap of labels works under the per-row label index, an id of
// another step is refused, and every answer query is scoped by its step's
// workflow and organization when called directly.
func TestWorkflowStepAnswersOverPostgres(t *testing.T) {
	t.Parallel()
	d := newStepDB(t, "wfs-answers")
	ctx := d.ctx
	st, err := d.add("Review", "clean", "blocking", "unsure")
	if err != nil {
		t.Fatal(err)
	}
	other, err := d.add("Other", "solo")
	if err != nil {
		t.Fatal(err)
	}
	clean, blocking, unsure := st.Answers[0], st.Answers[1], st.Answers[2]
	patch := func(answers ...AnswerInput) (WorkflowStep, error) {
		in := &PatchWorkflowStepInput{OrgID: uuidString(d.org), WorkflowID: uuidString(d.flow), StepID: st.ID}
		in.Body.Answers.Sent, in.Body.Answers.Value = true, answers
		out, err := d.api.Patch(ctx, in)
		if err != nil {
			return WorkflowStep{}, err
		}
		return out.Body.Step, nil
	}
	got, err := patch(AnswerInput{ID: blocking.ID, Label: "swap A"}, AnswerInput{ID: clean.ID, Label: "clean"}, AnswerInput{Label: "partly"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Answers) != 3 || got.Answers[0] != (StepAnswer{ID: blocking.ID, Label: "swap A"}) || got.Answers[1] != clean || got.Answers[2].Label != "partly" {
		t.Fatalf("after rename and reorder = %+v", got.Answers)
	}
	var n int
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM workflow_step_answers WHERE id = $1`, unsure.ID).Scan(&n); err != nil || n != 0 {
		t.Errorf("the removed answer's row survives: %d (%v)", n, err)
	}
	// Two labels swapped in one write, though the label index is checked per row.
	if got, err = patch(AnswerInput{ID: clean.ID, Label: "swap A"}, AnswerInput{ID: blocking.ID, Label: "clean"}); err != nil {
		t.Fatalf("swap: %v", err)
	}
	if got.Answers[0] != (StepAnswer{ID: clean.ID, Label: "swap A"}) || got.Answers[1] != (StepAnswer{ID: blocking.ID, Label: "clean"}) || len(got.Answers) != 2 {
		t.Errorf("after the swap = %+v", got.Answers)
	}
	// Another step's answer id is refused and changes nothing.
	if _, err := patch(AnswerInput{ID: other.Answers[0].ID, Label: "x"}); err == nil || !strings.Contains(err.Error(), "not one of this step") {
		t.Errorf("another step's answer id: %v, want a 422", err)
	}
	if _, err := patch(AnswerInput{ID: unsure.ID, Label: "unsure"}); err == nil {
		t.Error("a removed answer's id was accepted")
	}
	after := d.list()
	if labels(after[0].Answers) != "swap A|clean" || labels(after[1].Answers) != "solo" {
		t.Errorf("after the refused patches: %s / %s", labels(after[0].Answers), labels(after[1].Answers))
	}
	// A rename of the step alone keeps its answers' ids.
	in := &PatchWorkflowStepInput{OrgID: uuidString(d.org), WorkflowID: uuidString(d.flow), StepID: st.ID}
	in.Body.Name.Sent, in.Body.Name.Value = true, "Review it"
	if out, err := d.api.Patch(ctx, in); err != nil || out.Body.Step.Answers[0].ID != clean.ID {
		t.Errorf("a step rename changed its answers: %+v (%v)", out, err)
	}

	// The queries, called directly with the wrong pair.
	other2, _ := newUUID()
	if _, err := d.q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: other2, Slug: "wfs-answers-b", Name: "b", CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	stepID, _ := parseUUID(st.ID)
	aid, _ := parseUUID(clean.ID)
	for name, c := range map[string]struct{ wf, org pgtype.UUID }{
		"another organization": {d.flow, other2},
		"another workflow":     {other2, d.org},
	} {
		if _, err := d.q.InsertWorkflowStepAnswer(ctx, sqlc.InsertWorkflowStepAnswerParams{ID: other2, StepID: stepID, WorkflowID: c.wf, OrganizationID: c.org, Label: "intruder", Position: 9}); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("InsertWorkflowStepAnswer via %s: %v, want no rows", name, err)
		}
		if rows, err := d.q.ListWorkflowStepAnswers(ctx, sqlc.ListWorkflowStepAnswersParams{WorkflowID: c.wf, OrganizationID: c.org}); err != nil || len(rows) != 0 {
			t.Errorf("ListWorkflowStepAnswers via %s: %d rows (%v)", name, len(rows), err)
		}
		if err := d.q.DeleteWorkflowStepAnswersExcept(ctx, sqlc.DeleteWorkflowStepAnswersExceptParams{StepID: stepID, Keep: []pgtype.UUID{}, WorkflowID: c.wf, OrganizationID: c.org}); err != nil {
			t.Fatal(err)
		}
		if err := d.q.ParkWorkflowStepAnswers(ctx, sqlc.ParkWorkflowStepAnswersParams{StepID: stepID, WorkflowID: c.wf, OrganizationID: c.org}); err != nil {
			t.Fatal(err)
		}
		if n, err := d.q.SetWorkflowStepAnswers(ctx, sqlc.SetWorkflowStepAnswersParams{StepID: stepID, WorkflowID: c.wf, OrganizationID: c.org, Ids: []pgtype.UUID{aid}, Labels: []string{"hijacked"}, Positions: []int32{0}}); err != nil || n != 0 {
			t.Errorf("SetWorkflowStepAnswers via %s: %d rows (%v), want none", name, n, err)
		}
		if _, err := d.q.LockWorkflowForUpdate(ctx, sqlc.LockWorkflowForUpdateParams{WorkflowID: c.wf, OrganizationID: c.org}); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("LockWorkflowForUpdate via %s: %v, want no rows", name, err)
		}
	}
	if now := d.list(); labels(now[0].Answers) != "swap A|clean" {
		t.Errorf("the wrong-pair queries changed the answers: %s", labels(now[0].Answers))
	}
	var wfBy string
	if err := d.pool.QueryRow(ctx, `SELECT updated_by FROM workflows WHERE id = $1`, d.flow).Scan(&wfBy); err != nil || wfBy != testSub {
		t.Errorf("workflow updated_by = %q (%v), want the step writer", wfBy, err)
	}
}

// A step write bumps the workflow's updated_at and updated_by.
func TestWorkflowStepWritesBumpTheWorkflowOverPostgres(t *testing.T) {
	t.Parallel()
	d := newStepDB(t, "wfs-touch")
	reset := func() {
		if _, err := d.pool.Exec(d.ctx, `UPDATE workflows SET updated_by = 'nobody', updated_at = now() - interval '1 day' WHERE id = $1`, d.flow); err != nil {
			t.Fatal(err)
		}
	}
	bumped := func(what string) {
		t.Helper()
		var by string
		var fresh bool
		if err := d.pool.QueryRow(d.ctx, `SELECT updated_by, updated_at > now() - interval '1 hour' FROM workflows WHERE id = $1`, d.flow).Scan(&by, &fresh); err != nil {
			t.Fatal(err)
		}
		if by != testSub || !fresh {
			t.Errorf("after %s the workflow has updated_by %q, fresh %v, want the step writer and a new time", what, by, fresh)
		}
	}
	reset()
	st, err := d.add("a")
	if err != nil {
		t.Fatal(err)
	}
	bumped("a create")
	reset()
	in := &PatchWorkflowStepInput{OrgID: uuidString(d.org), WorkflowID: uuidString(d.flow), StepID: st.ID}
	in.Body.Prompt.Sent, in.Body.Prompt.Value = true, "p"
	if _, err := d.api.Patch(d.ctx, in); err != nil {
		t.Fatal(err)
	}
	bumped("a patch")
	reset()
	if err := d.remove(st.ID); err != nil {
		t.Fatal(err)
	}
	bumped("a delete")
}

// A PATCH that sent output_fields read the step before another removed an
// answer (IMM-3198): under the lock the store prunes the field naming it,
// since the caller read it as one of the step's answers, and refuses it only
// when the caller never saw it. The store is called with the change the
// handler would build from the earlier read, once after the removal and once
// beside it.
func TestWorkflowStepFieldAnswersUnderLockOverPostgres(t *testing.T) {
	t.Parallel()
	d := newStepDB(t, "wfs-field-answers")
	st, err := d.add("Review", "Yes", "No")
	if err != nil {
		t.Fatal(err)
	}
	patch := func(set func(*PatchWorkflowStepInput)) (WorkflowStep, error) {
		in := &PatchWorkflowStepInput{OrgID: uuidString(d.org), WorkflowID: uuidString(d.flow), StepID: st.ID}
		set(in)
		out, err := d.api.Patch(d.ctx, in)
		if err != nil {
			return WorkflowStep{}, err
		}
		return out.Body.Step, nil
	}
	declare := func(yes, no string) []OutputField {
		return []OutputField{
			{Name: "summary", Label: "Summary", Type: fieldText},
			{Name: "plan", Label: "Plan", Type: fieldText, AnswerID: yes},
			{Name: "reason", Label: "Reason", Type: fieldText, AnswerID: no},
		}
	}
	// read sets the answers to Yes and a new No, declares a field of each,
	// and returns the step as a caller reads it.
	read := func() WorkflowStep {
		t.Helper()
		got, err := patch(func(in *PatchWorkflowStepInput) {
			in.Body.Answers.Sent, in.Body.Answers.Value = true, []AnswerInput{{ID: st.Answers[0].ID, Label: "Yes"}, {Label: "No"}}
		})
		if err != nil || len(got.Answers) != 2 {
			t.Fatalf("set answers = %+v, %v", got.Answers, err)
		}
		if got, err = patch(func(in *PatchWorkflowStepInput) {
			in.Body.OutputFields.Sent, in.Body.OutputFields.Value = true, declare(got.Answers[0].ID, got.Answers[1].ID)
		}); err != nil || len(got.OutputFields) != 3 {
			t.Fatalf("declare fields = %+v, %v", got.OutputFields, err)
		}
		return got
	}
	removeNo := func(seen WorkflowStep) error {
		_, err := patch(func(in *PatchWorkflowStepInput) {
			in.Body.Answers.Sent, in.Body.Answers.Value = true, []AnswerInput{{ID: seen.Answers[0].ID, Label: "Yes"}}
		})
		return err
	}
	// stale is the change a PATCH of the fields alone builds from seen.
	id, _ := parseUUID(st.ID)
	stale := func(seen WorkflowStep, readIDs bool) changeStepIn {
		c := changeStepIn{ID: id, Organization: d.org, Workflow: d.flow, Name: seen.Name, Prompt: seen.Prompt, Actor: testSub,
			stepKindFields: stepKindFields{OutputFields: declare(seen.Answers[0].ID, seen.Answers[1].ID)}, SetOutputFields: true}
		if readIDs {
			c.ReadAnswerIDs = []string{seen.Answers[0].ID, seen.Answers[1].ID}
		}
		return c
	}
	stored := func(when string) string {
		t.Helper()
		for _, s := range d.list() {
			if s.ID == st.ID {
				var names []string
				for _, f := range s.OutputFields {
					names = append(names, f.Name)
				}
				return strings.Join(names, "|")
			}
		}
		t.Fatalf("%s: the step is gone", when)
		return ""
	}

	// After the removal: pruned when the caller read No, a 422 when it did not.
	seen := read()
	if err := removeNo(seen); err != nil {
		t.Fatal(err)
	}
	if _, err := d.api.store.Update(d.ctx, stale(seen, false)); err == nil || !strings.Contains(err.Error(), "reason") {
		t.Errorf("a field naming an answer the caller never read: %v, want a 422", err)
	}
	if _, err := d.api.store.Update(d.ctx, stale(seen, true)); err != nil {
		t.Fatalf("a field naming an answer removed after the read: %v", err)
	}
	if got := stored("after the removal"); got != "summary|plan" {
		t.Errorf("fields after the removal = %s, want summary|plan", got)
	}

	// Beside the removal: whichever takes the lock first, both succeed and
	// No's field does not outlive it.
	for round := 0; round < 5; round++ {
		seen := read()
		errs := together(
			func() error { return removeNo(seen) },
			func() error { _, err := d.api.store.Update(d.ctx, stale(seen, true)); return err },
		)
		for i, err := range errs {
			if err != nil {
				t.Fatalf("round %d: write %d: %v", round, i, err)
			}
		}
		if got := stored(fmt.Sprintf("round %d", round)); got != "summary|plan" {
			t.Errorf("round %d: fields = %s, want summary|plan", round, got)
		}
	}
}
