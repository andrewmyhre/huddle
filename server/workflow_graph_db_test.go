package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The graph editor's API (IMM-3037, IMM-3033): an optional condition on each
// answer and a canvas place on each step, over the real test Postgres.

func graphStatus(err error) int {
	if se, ok := err.(interface{ GetStatus() int }); ok {
		return se.GetStatus()
	}
	if err == nil {
		return http.StatusOK
	}
	return -1
}

// answersIn builds the PATCH list from the entries, each {id, label, condition
// (nil = omitted)}.
type ansSpec struct {
	id, label string
	cond      *string
	null      bool
}

func (s *stepDB) setAnswers(step string, spec ...ansSpec) (WorkflowStep, error) {
	in := &PatchWorkflowStepInput{OrgID: uuidString(s.org), WorkflowID: uuidString(s.flow), StepID: step}
	var l []AnswerInput
	for _, a := range spec {
		x := AnswerInput{ID: a.id, Label: a.label}
		if a.cond != nil {
			x.Condition.Sent, x.Condition.Value = true, *a.cond
		}
		if a.null {
			x.Condition.Sent, x.Condition.Null = true, true
		}
		l = append(l, x)
	}
	in.Body.Answers.Sent, in.Body.Answers.Value = true, l
	out, err := s.api.Patch(s.ctx, in)
	if err != nil {
		return WorkflowStep{}, err
	}
	return out.Body.Step, nil
}

func TestAnswerConditionRoundTripOverPostgres(t *testing.T) {
	t.Parallel()
	d := newStepDB(t, "wfg-cond")
	// Created with conditions; a new step's answer without one has none.
	in := &CreateWorkflowStepInput{OrgID: uuidString(d.org), WorkflowID: uuidString(d.flow)}
	in.Body.Name = "Review"
	in.Body.Answers = []AnswerInput{{Label: "blocking"}, {Label: "clean"}}
	in.Body.Answers[0].Condition.Sent, in.Body.Answers[0].Condition.Value = true, "  pick this when the review found blocking findings  "
	out, err := d.api.Create(d.ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	st := out.Body.Step
	if st.Answers[0].Condition != "pick this when the review found blocking findings" || st.Answers[1].Condition != "" {
		t.Fatalf("created conditions = %q, %q", st.Answers[0].Condition, st.Answers[1].Condition)
	}
	blocking, clean := st.Answers[0].ID, st.Answers[1].ID

	// A rename and a move with the condition omitted keeps the stored one, and the id.
	st, err = d.setAnswers(st.ID, ansSpec{id: clean, label: "all good"}, ansSpec{id: blocking, label: "has blockers"})
	if err != nil {
		t.Fatal(err)
	}
	if st.Answers[1].ID != blocking || st.Answers[1].Label != "has blockers" || st.Answers[1].Condition != "pick this when the review found blocking findings" {
		t.Errorf("rename+move with the condition omitted = %+v", st.Answers)
	}
	// A new value replaces it; a new answer with a condition gets it; a new one without gets none.
	st, err = d.setAnswers(st.ID,
		ansSpec{id: clean, label: "all good", cond: sp("when nothing is wrong")},
		ansSpec{id: blocking, label: "has blockers"},
		ansSpec{label: "unsure", cond: sp("when you cannot tell")},
		ansSpec{label: "other"})
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Answers[0].Condition + "|" + st.Answers[1].Condition + "|" + st.Answers[2].Condition + "|" + st.Answers[3].Condition; got != "when nothing is wrong|pick this when the review found blocking findings|when you cannot tell|" {
		t.Errorf("conditions = %q", got)
	}
	// Null and empty clear; a whitespace-only one is empty.
	st, err = d.setAnswers(st.ID,
		ansSpec{id: clean, label: "all good", null: true},
		ansSpec{id: blocking, label: "has blockers", cond: sp("")},
		ansSpec{id: st.Answers[2].ID, label: "unsure", cond: sp("   ")},
		ansSpec{id: st.Answers[3].ID, label: "other", cond: sp("kept?")})
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Answers[0].Condition + "|" + st.Answers[1].Condition + "|" + st.Answers[2].Condition + "|" + st.Answers[3].Condition; got != "|||kept?" {
		t.Errorf("after clearing = %q", got)
	}
	// Persisted: a fresh read, and a patch of another field, keep it.
	pin := &PatchWorkflowStepInput{OrgID: uuidString(d.org), WorkflowID: uuidString(d.flow), StepID: st.ID}
	pin.Body.Prompt.Sent, pin.Body.Prompt.Value = true, "p"
	if _, err := d.api.Patch(d.ctx, pin); err != nil {
		t.Fatal(err)
	}
	if got := d.list()[0].Answers[3].Condition; got != "kept?" {
		t.Errorf("a patch of the prompt changed a condition: %q", got)
	}

	// Bounds: 1000 characters (counted as characters) pass, 1001 do not; NUL is refused.
	long := strings.Repeat("é", 1000)
	if st, err = d.setAnswers(st.ID, ansSpec{id: clean, label: "all good", cond: sp(long)}); err != nil || st.Answers[0].Condition != long {
		t.Fatalf("1000 characters: %v", err)
	}
	if _, err := d.setAnswers(st.ID, ansSpec{id: clean, label: "all good", cond: sp(long + "x")}); graphStatus(err) != http.StatusUnprocessableEntity {
		t.Errorf("1001 characters: %v, want 422", err)
	}
	if _, err := d.setAnswers(st.ID, ansSpec{id: clean, label: "all good", cond: sp("a\x00b")}); graphStatus(err) != http.StatusUnprocessableEntity {
		t.Errorf("NUL: %v, want 422", err)
	}
	// The database refuses what the handler would have: the CHECK is its own guard.
	if _, err := d.pool.Exec(d.ctx, `UPDATE workflow_step_answers SET condition = $1 WHERE id = $2`, long+"x", clean); err == nil {
		t.Error("the table accepted a 1001-character condition")
	}
	// A removed answer is gone with its condition; the step keeps the rest.
	st, err = d.setAnswers(st.ID, ansSpec{id: clean, label: "all good"})
	if err != nil || len(st.Answers) != 1 || st.Answers[0].Condition != long {
		t.Errorf("removal: %+v %v", st.Answers, err)
	}
}

// The wire decoding of the condition: omitted, null and "" are three states.
func TestAnswerInputConditionDecoding(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]struct{ sent, null bool }{
		`{"label":"a"}`:                    {false, false},
		`{"label":"a","condition":null}`:   {true, true},
		`{"label":"a","condition":""}`:     {true, false},
		`{"label":"a","condition":"when"}`: {true, false},
	} {
		var a AnswerInput
		if err := json.Unmarshal([]byte(body), &a); err != nil {
			t.Fatal(err)
		}
		if a.Condition.Sent != want.sent || a.Condition.Null != want.null {
			t.Errorf("%s: sent=%v null=%v, want %v", body, a.Condition.Sent, a.Condition.Null, want)
		}
	}
	// The cleaner maps them: omitted is nil (keep), null and "" point at "".
	got, err := cleanStepAnswers([]AnswerInput{{Label: "a"}, {Label: "b", Condition: OmittableNullable[string]{Sent: true, Null: true}}, {Label: "c", Condition: OmittableNullable[string]{Sent: true}}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Condition != nil || got[1].Condition == nil || *got[1].Condition != "" || got[2].Condition == nil || *got[2].Condition != "" {
		t.Errorf("cleaned = %+v", got)
	}
}

func TestWorkflowLayoutOverPostgres(t *testing.T) {
	t.Parallel()
	d := newStepDB(t, "wfg-layout")
	a, _ := d.add("A")
	b, _ := d.add("B")
	c, _ := d.add("C")
	for _, s := range []WorkflowStep{a, b, c} {
		if s.CanvasX != nil || s.CanvasY != nil {
			t.Fatalf("a new step is placed: %+v", s)
		}
	}
	// Another workflow of the same organization, and one of another organization.
	other := newStepDB(t, "wfg-layout-other")
	foreign, _ := other.add("Foreign")
	flow2, _ := newUUID()
	if _, err := d.pool.Exec(d.ctx, `INSERT INTO workflows (id, organization_id, name, created_by, updated_by) VALUES ($1, $2, 'two', $3, $3)`, flow2, d.org, testSub); err != nil {
		t.Fatal(err)
	}
	d2 := &stepDB{t: t, pool: d.pool, q: d.q, api: d.api, ctx: d.ctx, org: d.org, flow: flow2}
	sibling, _ := d2.add("Sibling")

	place := func(org, flow pgtype.UUID, e ...WorkflowLayoutStep) ([]WorkflowStep, error) {
		in := &SetWorkflowLayoutInput{OrgID: uuidString(org), WorkflowID: uuidString(flow)}
		in.Body.Steps = e
		out, err := d.api.SetLayout(d.ctx, in)
		if err != nil {
			return nil, err
		}
		return out.Body.Steps, nil
	}
	snap := func() (time.Time, string, []time.Time) {
		var wu time.Time
		var by string
		if err := d.pool.QueryRow(d.ctx, `SELECT updated_at, updated_by FROM workflows WHERE id = $1`, d.flow).Scan(&wu, &by); err != nil {
			t.Fatal(err)
		}
		var su []time.Time
		for _, s := range d.list() {
			su = append(su, s.UpdatedAt)
		}
		return wu, by, su
	}
	// Age the rows so a bump by now() would show.
	if _, err := d.pool.Exec(d.ctx, `UPDATE workflows SET updated_at = '2020-01-01', updated_by = 'old' WHERE id = $1`, d.flow); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(d.ctx, `UPDATE workflow_steps SET updated_at = '2020-01-01' WHERE workflow_id = $1`, d.flow); err != nil {
		t.Fatal(err)
	}
	wu0, by0, su0 := snap()

	steps, err := place(d.org, d.flow, WorkflowLayoutStep{ID: a.ID, X: 10.5, Y: -20}, WorkflowLayoutStep{ID: c.ID, X: 99999.75, Y: -100000})
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 3 || steps[0].CanvasX == nil || *steps[0].CanvasX != 10.5 || *steps[0].CanvasY != -20 || steps[1].CanvasX != nil || *steps[2].CanvasX != 99999.75 || *steps[2].CanvasY != -100000 {
		t.Fatalf("placed = %+v", steps)
	}
	// Persisted; order untouched.
	got := d.list()
	if got[0].Name != "A" || got[1].Name != "B" || got[2].Name != "C" || got[2].CanvasX == nil || *got[2].CanvasX != 99999.75 {
		t.Errorf("after layout = %+v", got)
	}
	// Not a content edit: no updated_at or updated_by of the workflow or any step changed.
	wu1, by1, su1 := snap()
	if !wu1.Equal(wu0) || by1 != by0 {
		t.Errorf("the workflow was touched: %v %q -> %v %q", wu0, by0, wu1, by1)
	}
	for i := range su0 {
		if !su1[i].Equal(su0[i]) {
			t.Errorf("step %d updated_at moved: %v -> %v", i, su0[i], su1[i])
		}
	}
	// A content edit still bumps both (the control: the snapshot can see a bump).
	pin := &PatchWorkflowStepInput{OrgID: uuidString(d.org), WorkflowID: uuidString(d.flow), StepID: a.ID}
	pin.Body.Prompt.Sent, pin.Body.Prompt.Value = true, "x"
	if _, err := d.api.Patch(d.ctx, pin); err != nil {
		t.Fatal(err)
	}
	if wu2, _, _ := snap(); !wu2.After(wu0) {
		t.Error("control: a patch did not bump the workflow's updated_at")
	}
	// A content edit leaves the place alone.
	if got := d.list(); got[0].CanvasX == nil || *got[0].CanvasX != 10.5 {
		t.Errorf("a patch moved the card: %+v", got[0])
	}

	// All or nothing, scoped to the workflow and the organization.
	before := d.list()
	for name, e := range map[string]WorkflowLayoutStep{
		"another workflow's step": {ID: sibling.ID, X: 1, Y: 1},
		"another organization's":  {ID: foreign.ID, X: 1, Y: 1},
		"no such step":            {ID: "00000000-0000-4000-8000-000000000001", X: 1, Y: 1},
	} {
		if _, err := place(d.org, d.flow, WorkflowLayoutStep{ID: b.ID, X: 5, Y: 5}, e); graphStatus(err) != http.StatusUnprocessableEntity {
			t.Errorf("%s: %v, want 422", name, err)
		}
	}
	after := d.list()
	if after[1].CanvasX != nil || *after[0].CanvasX != *before[0].CanvasX {
		t.Errorf("a refused layout moved something: %+v", after)
	}
	if s := d2.list()[0]; s.CanvasX != nil {
		t.Errorf("the sibling workflow's step was placed: %+v", s)
	}
	if s := other.list()[0]; s.CanvasX != nil {
		t.Errorf("the other organization's step was placed: %+v", s)
	}
	// The route names both: this workflow through another organization is 404.
	if _, err := place(other.org, d.flow, WorkflowLayoutStep{ID: a.ID, X: 1, Y: 1}); graphStatus(err) != http.StatusNotFound {
		t.Errorf("another organization's route: %v, want 404", err)
	}
	// The query itself names both: the wrong workflow or organization places nothing.
	for name, pair := range map[string][2]pgtype.UUID{"wrong workflow": {d.org, flow2}, "wrong organization": {other.org, d.flow}} {
		var id pgtype.UUID
		id, _ = parseUUID(a.ID)
		n, err := d.q.SetWorkflowStepLayout(d.ctx, sqlc.SetWorkflowStepLayoutParams{OrganizationID: pair[0], WorkflowID: pair[1], Ids: []pgtype.UUID{id}, Xs: []float64{7}, Ys: []float64{7}})
		if err != nil || n != 0 {
			t.Errorf("SetWorkflowStepLayout via %s: %d rows (%v), want none", name, n, err)
		}
	}
	// Input checks.
	for name, e := range map[string][]WorkflowLayoutStep{
		"empty":     nil,
		"twice":     {{ID: a.ID}, {ID: a.ID}},
		"x too big": {{ID: a.ID, X: 100001}},
		"y too low": {{ID: a.ID, Y: -100001}},
		"bad id":    {{ID: "nope"}},
	} {
		if _, err := place(d.org, d.flow, e...); graphStatus(err) != http.StatusUnprocessableEntity {
			t.Errorf("%s: %v, want 422", name, err)
		}
	}
	// The table's own bound and pairing.
	if _, err := d.pool.Exec(d.ctx, `UPDATE workflow_steps SET canvas_x = 100001, canvas_y = 0 WHERE id = $1`, a.ID); err == nil {
		t.Error("the table accepted canvas_x 100001")
	}
	if _, err := d.pool.Exec(d.ctx, `UPDATE workflow_steps SET canvas_x = 1, canvas_y = NULL WHERE id = $1`, b.ID); err == nil {
		t.Error("the table accepted a half-placed step")
	}
}
