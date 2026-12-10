package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Approval gates over Postgres (IMM-3179, ADR 0005 4.7): the waiting row and
// run status against the real CHECKs, the answer route (the first answer wins,
// the second is 409), the loop, restart and cancel. workflow_gates_test.go runs
// the walk scenarios in memory.

// gateRun is a run of gateFlow with the gate declaring a decision field and
// showing A's output.
func (f *engineFix) gateRun(base context.Context) (pgtype.UUID, WorkflowRunSnapshot) {
	f.t.Helper()
	snap := f.snapshot(gateFlow())
	for i := range snap.Steps {
		if snap.Steps[i].Name == "G" {
			snap.Steps[i].OutputFields = []OutputField{{Name: "decision", Label: "Decision", Type: fieldText}}
			snap.Steps[i].ShowOutputs = []string{"steps.a.output"}
		}
	}
	id := f.insertRun(snap, map[string]string{"ticket": "T-1"}, RunPending)
	f.eng.base = base
	f.eng.gatePollOverride = 50 * time.Millisecond
	if err := f.eng.Start(context.Background(), id); err != nil {
		f.t.Fatal(err)
	}
	return id, snap
}

// waitFor polls until ok is true.
func (f *engineFix) waitFor(what string, ok func() bool) {
	f.t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	f.t.Fatalf("timed out waiting for %s", what)
}

func (f *engineFix) waitTrail(id pgtype.UUID, want ...string) {
	f.t.Helper()
	f.waitFor("trail "+strings.Join(want, ","), func() bool { return strings.Join(f.trail(id), ",") == strings.Join(want, ",") })
}

func answerHTTPStatus(err error) int {
	var se interface{ GetStatus() int }
	if errors.As(err, &se) {
		return se.GetStatus()
	}
	if err == nil {
		return http.StatusOK
	}
	return -1
}

func answerIDOf(snap WorkflowRunSnapshot, step, label string) string {
	for _, s := range snap.Steps {
		if s.Name == step {
			for _, a := range s.Answers {
				if a.Label == label {
					return a.ID
				}
			}
		}
	}
	return ""
}

func TestApprovalGateOverPostgres(t *testing.T) {
	t.Parallel()
	f := newEngineFix(t, always("Ok"))
	id, snap := f.gateRun(f.ctx)
	f.waitTrail(id, "A:finished:Any", "G:waiting:")
	f.waitFor("the run waiting", func() bool { return f.get(id).Status == RunWaiting }) // the run row is written just after the gate's
	rows, err := f.q.ListWorkflowRunStepsForEngine(f.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	gate := rows[1]
	if gate.SessionID.Valid || gate.StepKind != kindApproval || !gate.StartedAt.Valid || gate.FinishedAt.Valid {
		t.Fatalf("gate row %+v", gate)
	}
	var req gateRequest
	if err := json.Unmarshal(gate.Request, &req); err != nil || req.Message != "Review n-Ok for T-1" || len(req.Outputs) != 1 || req.Outputs[0].Path != "steps.a.output" {
		t.Fatalf("request %s (%v)", gate.Request, err)
	}
	if n := f.fake.launchCount(); n != 1 {
		t.Fatalf("%d sessions launched, want 1", n)
	}
	var outbox int
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM integration_outbox WHERE kind = 'workflow_approval_needed' AND payload->>'run_id' = $1`, uuidString(id)).Scan(&outbox); err != nil || outbox != 1 {
		t.Fatalf("outbox rows %d (%v), want 1", outbox, err)
	}

	api := NewWorkflowRunAPI(f.pool, nil).WithRunner(f.eng)
	sctx := noteRequestSession(f.ctx, &Session{UserID: testSub})
	in := func(answer, comment string, out map[string]any) *AnswerWorkflowGateInput {
		x := &AnswerWorkflowGateInput{ProjectID: uuidString(f.project), RunID: uuidString(id), ExecutionID: uuidString(gate.ID)}
		x.Body.AnswerID, x.Body.Comment, x.Body.Output = answer, comment, out
		return x
	}
	// The run detail shows the gate as waiting.
	if d, err := api.Get(sctx, &WorkflowRunInput{ProjectID: uuidString(f.project), RunID: uuidString(id)}); err != nil || d.Body.Run.WaitingGates != 1 || d.Body.Run.Status != RunWaiting {
		t.Fatalf("detail %+v (%v)", d, err)
	}
	approve := answerIDOf(snap, "G", "Approve")
	for name, bad := range map[string]*AnswerWorkflowGateInput{
		"not an answer of the gate": in(answerIDOf(snap, "A", "Ok"), "", nil),
		"unknown field":             in(approve, "", map[string]any{"nope": "x"}),
		"wrong type":                in(approve, "", map[string]any{"decision": 3}),
		"long comment":              in(approve, strings.Repeat("x", maxGateComment+1), nil),
	} {
		if _, err := api.AnswerGate(sctx, bad); answerHTTPStatus(err) != http.StatusUnprocessableEntity {
			t.Errorf("%s: status %d (%v), want 422", name, answerHTTPStatus(err), err)
		}
	}
	if _, err := api.AnswerGate(sctx, &AnswerWorkflowGateInput{ProjectID: uuidString(f.project), RunID: uuidString(id), ExecutionID: uuidString(rows[0].ID)}); answerHTTPStatus(err) != http.StatusConflict {
		t.Errorf("answering a prompt step: status %d, want 409", answerHTTPStatus(err))
	}
	// Another project's route finds nothing.
	other := in(approve, "", nil)
	other.ProjectID = uuidString(id)
	if _, err := api.AnswerGate(sctx, other); answerHTTPStatus(err) == http.StatusOK {
		t.Error("an answer through the wrong project was accepted")
	}
	if _, err := api.AnswerGate(sctx, in(approve, "looks good", map[string]any{"decision": "go"})); err != nil {
		t.Fatal(err)
	}
	if _, err := api.AnswerGate(sctx, in(approve, "again", nil)); answerHTTPStatus(err) != http.StatusConflict {
		t.Errorf("second answer: status %d, want 409", answerHTTPStatus(err))
	}
	f.waitTrail(id, "A:finished:Any", "G:finished:Approve", "B:finished:Any")
	f.waitFor("run finished", func() bool { return f.get(id).Status == RunFinished })
	rows, _ = f.q.ListWorkflowRunStepsForEngine(f.ctx, id)
	var out struct {
		Answer     string
		Output     map[string]any
		AnsweredBy string `json:"answered_by"`
	}
	if err := json.Unmarshal(rows[1].Output, &out); err != nil || out.Answer != "Approve" || out.Output["comment"] != "looks good" || out.Output["decision"] != "go" || out.AnsweredBy != testSub {
		t.Fatalf("gate output %s (%v)", rows[1].Output, err)
	}
	if rows[1].AnsweredBy != testSub || !rows[1].AnsweredAt.Valid {
		t.Fatalf("answered_by %q at %v", rows[1].AnsweredBy, rows[1].AnsweredAt)
	}
}

func TestApprovalGateCancelWhileWaitingOverPostgres(t *testing.T) {
	t.Parallel()
	f := newEngineFix(t, always("Ok"))
	id, snap := f.gateRun(f.ctx)
	f.waitTrail(id, "A:finished:Any", "G:waiting:")
	api := NewWorkflowRunAPI(f.pool, nil).WithRunner(f.eng)
	sctx := noteRequestSession(f.ctx, &Session{UserID: testSub})
	if _, err := api.Cancel(sctx, &WorkflowRunInput{ProjectID: uuidString(f.project), RunID: uuidString(id)}); err != nil {
		t.Fatal(err)
	}
	f.eng.Wait()
	okRun(t, f.get(id), RunCancelled)
	eq(t, f.trail(id), []string{"A:finished:Any", "G:cancelled:"})
	// A cancelled run's gate cannot be answered.
	rows, _ := f.q.ListWorkflowRunStepsForEngine(f.ctx, id)
	x := &AnswerWorkflowGateInput{ProjectID: uuidString(f.project), RunID: uuidString(id), ExecutionID: uuidString(rows[1].ID)}
	x.Body.AnswerID = answerIDOf(snap, "G", "Approve")
	if _, err := api.AnswerGate(sctx, x); answerHTTPStatus(err) != http.StatusConflict {
		t.Errorf("answer after cancel: status %d, want 409", answerHTTPStatus(err))
	}
}

// A restart finds the waiting gate as a row: nothing is sent again, and the
// answer carries the run on.
func TestApprovalGateSurvivesARestartOverPostgres(t *testing.T) {
	t.Parallel()
	f := newEngineFix(t, always("Ok"))
	base1, stop1 := context.WithCancel(f.ctx)
	id, snap := f.gateRun(base1)
	f.waitTrail(id, "A:finished:Any", "G:waiting:")
	f.waitFor("the run waiting", func() bool { return f.get(id).Status == RunWaiting })
	stop1()
	f.eng.Wait()
	if st := f.get(id).Status; st != RunWaiting {
		t.Fatalf("run is %s after the engine stopped, want waiting", st)
	}
	eng2 := NewWorkflowEngine(f.pool, f.fake, func(context.Context, string, pgtype.UUID, Permission) bool { return true }, nil)
	eng2.gatePollOverride = 50 * time.Millisecond
	f.eng = eng2
	if err := eng2.Begin(f.ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng2.Wait)
	f.waitFor("the run waiting again", func() bool { return f.get(id).Status == RunWaiting })
	if n := f.fake.launchCount(); n != 1 {
		t.Fatalf("%d sessions launched, want 1 (a restart sends nothing again)", n)
	}
	var outbox int
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM integration_outbox WHERE kind = 'workflow_approval_needed' AND payload->>'run_id' = $1`, uuidString(id)).Scan(&outbox); err != nil || outbox != 1 {
		t.Fatalf("outbox rows %d (%v), want 1", outbox, err)
	}
	api := NewWorkflowRunAPI(f.pool, nil).WithRunner(eng2)
	sctx := noteRequestSession(f.ctx, &Session{UserID: testSub})
	rows, _ := f.q.ListWorkflowRunStepsForEngine(f.ctx, id)
	x := &AnswerWorkflowGateInput{ProjectID: uuidString(f.project), RunID: uuidString(id), ExecutionID: uuidString(rows[1].ID)}
	x.Body.AnswerID = answerIDOf(snap, "G", "Approve")
	if _, err := api.AnswerGate(sctx, x); err != nil {
		t.Fatal(err)
	}
	f.waitFor("run finished", func() bool { return f.get(id).Status == RunFinished })
	eq(t, f.trail(id), []string{"A:finished:Any", "G:finished:Approve", "B:finished:Any"})
}

// Request changes loops back to A, whose next execution sees the gate's
// comment; the loop cap fails the fourth round.
func TestApprovalGateLoopOverPostgres(t *testing.T) {
	t.Parallel()
	f := newEngineFix(t, always("Ok"))
	id, snap := f.gateRun(f.ctx)
	api := NewWorkflowRunAPI(f.pool, nil).WithRunner(f.eng)
	sctx := noteRequestSession(f.ctx, &Session{UserID: testSub})
	for round := 1; round <= 3; round++ {
		f.waitFor("a waiting gate", func() bool {
			tr := f.trail(id)
			return len(tr) > 0 && tr[len(tr)-1] == "G:waiting:"
		})
		rows, _ := f.q.ListWorkflowRunStepsForEngine(f.ctx, id)
		x := &AnswerWorkflowGateInput{ProjectID: uuidString(f.project), RunID: uuidString(id), ExecutionID: uuidString(rows[len(rows)-1].ID)}
		x.Body.AnswerID, x.Body.Comment = answerIDOf(snap, "G", "Rework"), "round "+string(rune('0'+round))
		if _, err := api.AnswerGate(sctx, x); err != nil {
			t.Fatal(err)
		}
	}
	f.waitFor("run failed", func() bool { return f.get(id).Status == RunFailed })
	if e := f.get(id).Error; !strings.Contains(e, "fourth time") {
		t.Fatalf("error %q", e)
	}
	f.fake.mu.Lock()
	defer f.fake.mu.Unlock()
	if len(f.fake.launches) < 2 || !strings.Contains(strings.ReplaceAll(f.fake.launches[1].Prompt, `": "`, `":"`), `"comment":"round 1"`) {
		t.Fatalf("the second A did not see the comment: %d launches", len(f.fake.launches))
	}
}

// The step routes and the table CHECKs for an approval step.
func TestApprovalStepRoutesOverPostgres(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newEngineFix(t, always("Ok"))
	pool := f.pool
	sctx := noteRequestSession(ctx, &Session{UserID: testSub})
	var org pgtype.UUID
	if err := pool.QueryRow(ctx, `SELECT organization_id FROM projects WHERE id = $1`, f.project).Scan(&org); err != nil {
		t.Fatal(err)
	}
	wfAPI, stepAPI := NewWorkflowAPI(pool, nil), NewWorkflowStepAPI(pool, nil)
	wf := &CreateWorkflowInput{OrgID: uuidString(org)}
	wf.Body.Name = "Gated"
	w, err := wfAPI.Create(sctx, wf)
	if err != nil {
		t.Fatal(err)
	}
	create := func(mut func(*CreateWorkflowStepInput)) (*WorkflowStepOutput, error) {
		in := &CreateWorkflowStepInput{OrgID: uuidString(org), WorkflowID: w.Body.Workflow.ID}
		mut(in)
		return stepAPI.Create(sctx, in)
	}
	if _, err := create(func(in *CreateWorkflowStepInput) { in.Body.Name, in.Body.Kind = "NoAnswers", "approval" }); answerHTTPStatus(err) != http.StatusUnprocessableEntity {
		t.Errorf("approval with no answer: %d, want 422", answerHTTPStatus(err))
	}
	if _, err := create(func(in *CreateWorkflowStepInput) {
		in.Body.Name, in.Body.Kind, in.Body.Skill = "Skilled", "approval", "x"
		in.Body.Answers = []AnswerInput{{Label: "Ok"}}
	}); answerHTTPStatus(err) != http.StatusUnprocessableEntity {
		t.Errorf("approval with a skill: %d, want 422", answerHTTPStatus(err))
	}
	if _, err := create(func(in *CreateWorkflowStepInput) {
		in.Body.Name, in.Body.ShowOutputs = "Plain", []string{"steps.a.output"}
	}); answerHTTPStatus(err) != http.StatusUnprocessableEntity {
		t.Errorf("prompt step with show_outputs: %d, want 422", answerHTTPStatus(err))
	}
	if _, err := create(func(in *CreateWorkflowStepInput) {
		in.Body.Name, in.Body.Kind = "Commented", "approval"
		in.Body.Answers = []AnswerInput{{Label: "Ok"}}
		in.Body.OutputFields = []OutputField{{Name: "comment", Label: "C", Type: fieldText}}
	}); answerHTTPStatus(err) != http.StatusUnprocessableEntity {
		t.Errorf("a field named comment: %d, want 422", answerHTTPStatus(err))
	}
	out, err := create(func(in *CreateWorkflowStepInput) {
		in.Body.Name, in.Body.Kind, in.Body.Prompt = "Review", "approval", "Please review {{steps.design.output}}"
		in.Body.Answers = []AnswerInput{{Label: "Approve"}, {Label: "Request changes"}}
		in.Body.ShowOutputs = []string{"steps.design.output"}
		in.Body.OutputFields = []OutputField{{Name: "decision", Label: "Decision", Type: fieldText}}
	})
	if err != nil {
		t.Fatal(err)
	}
	s := out.Body.Step
	if s.Kind != "approval" || s.Prompt == "" || len(s.ShowOutputs) != 1 || len(s.OutputFields) != 1 || len(s.Answers) != 2 {
		t.Fatalf("step %+v", s)
	}
	patch := &PatchWorkflowStepInput{OrgID: uuidString(org), WorkflowID: w.Body.Workflow.ID, StepID: s.ID}
	patch.Body.Answers.Sent, patch.Body.Answers.Value = true, []AnswerInput{}
	if _, err := stepAPI.Patch(sctx, patch); answerHTTPStatus(err) != http.StatusUnprocessableEntity {
		t.Errorf("removing every answer: %d, want 422", answerHTTPStatus(err))
	}
	// The table holds the same split: a gate with a skill, a prompt step with shown outputs.
	if _, err := pool.Exec(ctx, `UPDATE workflow_steps SET skill_name = 'x' WHERE id = $1`, s.ID); err == nil {
		t.Error("the table accepted a skill on an approval step")
	}
	if _, err := pool.Exec(ctx, `UPDATE workflow_steps SET kind = 'prompt' WHERE id = $1`, s.ID); err == nil {
		t.Error("the table accepted show_outputs on a prompt step")
	}
	// An approval step with a bad message template is 422, and the graph check blocks a run for a gate with no answer.
	if _, err := create(func(in *CreateWorkflowStepInput) {
		in.Body.Name, in.Body.Kind, in.Body.Prompt = "Bad", "approval", "oops {{steps.a"
		in.Body.Answers = []AnswerInput{{Label: "Ok"}}
	}); answerHTTPStatus(err) != http.StatusUnprocessableEntity {
		t.Errorf("a bad message template: %d, want 422", answerHTTPStatus(err))
	}
}

// gateInChild is a parent whose sub-workflow step calls a child that stops at
// an approval gate.
func gateInChild() WorkflowRunSnapshot {
	child := wf(flowSpec{names: []string{"C1", "G", "C2"}, kinds: map[string]string{"G": kindApproval}, answers: map[string][]string{"G": {"Approve"}},
		prompts: map[string]string{"C1": "work on {{q}}", "G": "ok?"}, links: []string{"C1:*>G", "G:Approve>C2"},
		inputs: []WorkflowDeclaredInput{{Name: "q", Label: "Q", Required: true}}})
	top := wf(flowSpec{names: []string{"P1", "S", "P2"}, links: []string{"P1:*>S", "S:*>P2"}})
	known(&top, child)
	call(&top, &top, "S", child, map[string]string{"q": "{{steps.p1.output.note}}"})
	return top
}

func (f *engineFix) childGateRun() (top, child pgtype.UUID) {
	f.t.Helper()
	top = f.insertRun(gateInChild(), nil, RunPending)
	f.eng.gatePollOverride = 50 * time.Millisecond
	if err := f.eng.Start(context.Background(), top); err != nil {
		f.t.Fatal(err)
	}
	f.waitFor("the child waiting at its gate", func() bool {
		if err := f.pool.QueryRow(f.ctx, `SELECT id FROM workflow_runs WHERE parent_run_id = $1 AND status = 'waiting'`, top).Scan(&child); err != nil {
			return false
		}
		return true
	})
	return top, child
}

// A gate in a child run makes the child and the parent show waiting, counts in
// the top run's waiting_gates, holds no session slot, and is answered through
// the child's own run.
func TestApprovalGateInAChildRunOverPostgres(t *testing.T) {
	t.Parallel()
	f := newEngineFix(t, always("Ok"))
	top, child := f.childGateRun()
	f.waitFor("the top run waiting", func() bool { return f.get(top).Status == RunWaiting })
	store := pgWorkflowRunStore{pool: f.pool, Queries: f.q}
	got, err := store.Get(f.ctx, f.project, top)
	if err != nil {
		t.Fatal(err)
	}
	if d := runDetailOut(got); d.WaitingGates != 1 || d.Status != RunWaiting {
		t.Fatalf("top run: %d waiting gates, status %s", d.WaitingGates, d.Status)
	}
	rows, err := f.q.ListWorkflowRuns(f.ctx, sqlc.ListWorkflowRunsParams{ProjectID: f.project, RowLimit: 10})
	if err != nil || len(rows) != 1 || rows[0].WaitingGates != 1 {
		t.Fatalf("list: %d rows, %v", len(rows), err)
	}
	if n := f.eng.tree.held(top); n != 0 {
		t.Fatalf("the waiting gate holds %d session slots, want 0", n)
	}
	crow, _ := f.q.ListWorkflowRunStepsForEngine(f.ctx, child)
	api := NewWorkflowRunAPI(f.pool, nil).WithRunner(f.eng)
	x := &AnswerWorkflowGateInput{ProjectID: uuidString(f.project), RunID: uuidString(child), ExecutionID: uuidString(crow[len(crow)-1].ID)}
	var snap WorkflowRunSnapshot
	_ = json.Unmarshal(f.get(child).Snapshot, &snap)
	x.Body.AnswerID = answerIDOf(snap, "G", "Approve")
	if _, err := api.AnswerGate(noteRequestSession(f.ctx, &Session{UserID: testSub}), x); err != nil {
		t.Fatal(err)
	}
	f.waitFor("the top run finished", func() bool { return f.get(top).Status == RunFinished })
}

// Cancelling the top run cancels a gate waiting in a child.
func TestCancelTopRunCancelsGateInChildOverPostgres(t *testing.T) {
	t.Parallel()
	f := newEngineFix(t, always("Ok"))
	top, child := f.childGateRun()
	store := pgWorkflowRunStore{pool: f.pool, Queries: f.q}
	if _, err := store.Cancel(f.ctx, f.project, top, testSub); err != nil {
		t.Fatal(err)
	}
	_ = f.eng.Cancel(f.ctx, top)
	if r := f.get(child); r.Status != RunCancelled {
		t.Fatalf("child is %s, want cancelled", r.Status)
	}
	var n int
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM workflow_run_steps WHERE status = 'waiting' AND run_id IN ($1, $2)`, top, child).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d waiting executions left (%v)", n, err)
	}
}

// A personal token is a person: it reaches the handler as the user's session
// with no Token on the request, so it may answer, and the answer is the user's.
// A project, organization or install token is refused whoever made it.
func TestGateAnswerTokensOverPostgres(t *testing.T) {
	t.Parallel()
	f := newEngineFix(t, always("Ok"))
	id, snap := f.gateRun(f.ctx)
	f.waitTrail(id, "A:finished:Any", "G:waiting:")
	rows, _ := f.q.ListWorkflowRunStepsForEngine(f.ctx, id)
	exec := uuidString(rows[1].ID)
	api := NewWorkflowRunAPI(f.pool, nil).WithRunner(f.eng)
	in := func() *AnswerWorkflowGateInput {
		x := &AnswerWorkflowGateInput{ProjectID: uuidString(f.project), RunID: uuidString(id), ExecutionID: exec}
		x.Body.AnswerID = answerIDOf(snap, "G", "Approve")
		return x
	}
	sess := noteRequestSession(f.ctx, &Session{UserID: testSub})
	for _, tok := range []*Token{
		{ID: "t", Scope: db.TokenScopeProject, ProjectID: uuidString(f.project), Name: "t", Role: db.CustomTokenRole},
		{ID: "t", Scope: db.TokenScopeOrganization, Name: "t", Role: db.CustomTokenRole},
		{ID: "t", Scope: db.TokenScopeInstall, Name: "t", Role: db.CustomTokenRole},
	} {
		if _, err := api.AnswerGate(noteRequestToken(sess, tok), in()); answerHTTPStatus(err) != http.StatusForbidden {
			t.Errorf("a %s token: status %d, want 403", tok.Scope, answerHTTPStatus(err))
		}
	}
	if _, err := api.AnswerGate(sess, in()); err != nil {
		t.Fatal(err)
	}
	var by string
	if err := f.pool.QueryRow(f.ctx, `SELECT answered_by FROM workflow_run_steps WHERE id = $1`, rows[1].ID).Scan(&by); err != nil || by != testSub {
		t.Fatalf("answered_by %q (%v), want %q", by, err, testSub)
	}
}
