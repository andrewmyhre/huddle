package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Approval gates (IMM-3179) over the in-memory store: the waiting state, the
// answer, loops, branches, restart and cancel run without Postgres. The same
// scenarios run over Postgres in workflow_gates_db_test.go.

func (m *memEngineStore) MarkWorkflowRunWaiting(_ context.Context, id pgtype.UUID) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r := m.runs[id]; r != nil && r.Status == RunRunning {
		r.Status = RunWaiting
		return 1, nil
	}
	return 0, nil
}

func (m *memEngineStore) InsertWaitingWorkflowRunStep(_ context.Context, a sqlc.InsertWaitingWorkflowRunStepParams) (sqlc.InsertWaitingWorkflowRunStepRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r := m.runs[a.RunID]; r == nil || !isOpen(r.Status) {
		return sqlc.InsertWaitingWorkflowRunStepRow{}, pgx.ErrNoRows
	}
	for _, s := range m.steps[a.RunID] {
		if s.Seq == a.Seq {
			return sqlc.InsertWaitingWorkflowRunStepRow{}, pgx.ErrNoRows
		}
	}
	row := sqlc.WorkflowRunStep{ID: a.ID, RunID: a.RunID, Seq: a.Seq, StepID: a.StepID, StepName: a.StepName, Status: RunWaiting, Request: a.Request, Branch: a.Branch, StepKind: kindApproval}
	m.steps[a.RunID] = append(m.steps[a.RunID], row)
	m.outbox = append(m.outbox, a.Payload) // the same statement in Postgres
	return sqlc.InsertWaitingWorkflowRunStepRow(row), nil
}

// answerGate is the answer route's write, in memory: the first answer wins.
func (f *noticeFix) answerGate(run pgtype.UUID, snap WorkflowRunSnapshot, step, label, comment string, fields map[string]any) bool {
	f.t.Helper()
	var st *RunSnapshotStep
	for i := range snap.Steps {
		if snap.Steps[i].Name == step {
			st = &snap.Steps[i]
		}
	}
	var aid pgtype.UUID
	for _, a := range st.Answers {
		if a.Label == label {
			_ = aid.Scan(a.ID)
		}
	}
	out, err := gateOutput(st.OutputFields, label, comment, fields, "andrew")
	if err != nil {
		f.t.Fatal(err)
	}
	f.store.mu.Lock()
	won := false
	for i := range f.store.steps[run] {
		r := &f.store.steps[run][i]
		if r.StepName == step && r.Status == RunWaiting {
			r.Status, r.AnswerID, r.Answer, r.Output, r.AnsweredBy = RunFinished, aid, label, out, "andrew"
			won = true
		}
	}
	f.store.mu.Unlock()
	f.eng.Answered(context.Background(), run)
	return won
}

func (f *noticeFix) waitRows(run pgtype.UUID, want ...string) {
	f.t.Helper()
	waitUntil(f.t, "rows "+strings.Join(want, ","), func() bool {
		got := f.rowsOf(run)
		if len(got) != len(want) {
			return false
		}
		for i := range got {
			if got[i] != want[i] {
				return false
			}
		}
		return true
	})
}

func (f *noticeFix) waitStatus(run pgtype.UUID, status string) {
	f.t.Helper()
	waitUntil(f.t, "run "+status, func() bool { return f.status(run).Status == status })
}

// gateFlow is A, then the gate G, which Approve sends to B and Rework
// back to A.
func gateFlow() flowSpec {
	return flowSpec{
		names:   []string{"A", "G", "B"},
		kinds:   map[string]string{"G": kindApproval},
		answers: map[string][]string{"G": {"Approve", "Rework"}},
		prompts: map[string]string{"G": "Review {{steps.a.output.note}} for {{ticket}}"},
		links:   []string{"G:Approve>B", "G:Rework>A", "A:*>G", "B:*>END"},
		inputs:  []WorkflowDeclaredInput{{Name: "ticket", Label: "Ticket"}},
	}
}

func newGateFix(t *testing.T) *noticeFix {
	f := newNoticeFix(t, answers(nil))
	f.eng.gatePollOverride = 20 * time.Millisecond
	return f
}

func TestApprovalGateWaitsWithoutASessionThenFollowsTheAnswer(t *testing.T) {
	t.Parallel()
	f := newGateFix(t)
	id, snap := f.insertRun(gateFlow(), map[string]string{"ticket": "T-1"}, RunPending)
	if err := f.eng.Start(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	f.waitStatus(id, RunWaiting)
	f.waitRows(id, "A@:finished:Any", "G@:waiting:")
	// No session and no provider call for the gate: only A launched.
	if n := len(f.sess.launches); n != 1 {
		t.Fatalf("%d sessions launched, want 1 (the gate holds none)", n)
	}
	f.store.mu.Lock()
	gate := f.store.steps[id][1]
	outbox := append([][]byte(nil), f.store.outbox...)
	f.store.mu.Unlock()
	if gate.SessionID.Valid || gate.StepKind != kindApproval {
		t.Fatalf("gate has session %v kind %q", gate.SessionID.Valid, gate.StepKind)
	}
	var req gateRequest
	if err := json.Unmarshal(gate.Request, &req); err != nil || req.Message != "Review n-Ok for T-1" {
		t.Fatalf("request %s (%v)", gate.Request, err)
	}
	// The notice is in the previous step's session, and one outbox row says so.
	f.want(f.session(id, 0), "run_started", "step_started", "step_answered", "approval_needed")
	if len(outbox) != 1 || !strings.Contains(string(outbox[0]), `"step":"G"`) {
		t.Fatalf("outbox %s", outbox)
	}
	if !f.answerGate(id, snap, "G", "Approve", "ship it", nil) {
		t.Fatal("the first answer did not win")
	}
	f.eng.Wait()
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "G@:finished:Approve", "B@:finished:Any"})
	f.want(f.session(id, 0), "run_started", "step_started", "step_answered", "approval_needed", "approval_answered")
	// B sees the gate's output, comment included, as context.
	b := f.sess.launches[len(f.sess.launches)-1]
	if b.Title != "flow: B" || !strings.Contains(b.Prompt, "### G (answered: Approve)") || !strings.Contains(b.Prompt, `"comment":"ship it"`) {
		t.Fatalf("B's prompt:\n%s", b.Prompt)
	}
}

func TestApprovalGateRequestChangesLoopsWithTheComment(t *testing.T) {
	t.Parallel()
	f := newGateFix(t)
	id, snap := f.insertRun(gateFlow(), map[string]string{"ticket": "T-1"}, RunPending)
	if err := f.eng.Start(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	f.waitRows(id, "A@:finished:Any", "G@:waiting:")
	f.answerGate(id, snap, "G", "Rework", "use a queue", nil)
	f.waitRows(id, "A@:finished:Any", "G@:finished:Rework", "A@:finished:Any", "G@:waiting:")
	// The second A sees the gate's comment in its context.
	a2 := f.sess.launches[1]
	if !strings.Contains(a2.Prompt, `"comment":"use a queue"`) {
		t.Fatalf("second A's prompt lacks the comment:\n%s", a2.Prompt)
	}
	f.answerGate(id, snap, "G", "Approve", "", nil)
	f.eng.Wait()
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
}

func TestApprovalGateLoopCapFailsTheFourthRound(t *testing.T) {
	t.Parallel()
	f := newGateFix(t)
	id, snap := f.insertRun(gateFlow(), map[string]string{"ticket": "T-1"}, RunPending)
	if err := f.eng.Start(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	for round := 1; round <= 3; round++ {
		waitUntil(f.t, "a waiting gate", func() bool {
			rows := f.rowsOf(id)
			return len(rows) > 0 && rows[len(rows)-1] == "G@:waiting:"

		})
		f.answerGate(id, snap, "G", "Rework", "again", nil)
	}
	f.eng.Wait()
	r := f.status(id)
	if r.Status != RunFailed || !strings.Contains(r.Error, "fourth time") {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
}

func TestApprovalGateSecondAnswerLoses(t *testing.T) {
	t.Parallel()
	f := newGateFix(t)
	id, snap := f.insertRun(gateFlow(), map[string]string{"ticket": "T-1"}, RunPending)
	if err := f.eng.Start(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	f.waitRows(id, "A@:finished:Any", "G@:waiting:")
	if !f.answerGate(id, snap, "G", "Approve", "", nil) {
		t.Fatal("first answer lost")
	}
	if f.answerGate(id, snap, "G", "Rework", "", nil) {
		t.Fatal("a second answer won")
	}
	f.eng.Wait()
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "G@:finished:Approve", "B@:finished:Any"})
}

func TestApprovalGateInOneBranchLetsTheOtherRun(t *testing.T) {
	t.Parallel()
	f := newGateFix(t)
	spec := flowSpec{
		names:   []string{"A", "G", "C", "D"},
		kinds:   map[string]string{"G": kindApproval},
		answers: map[string][]string{"G": {"Approve"}},
		links:   []string{"A:*>G", "A:*>C", "G:Approve>D", "C:*>END", "D:*>END"},
	}
	id, snap := f.insertRun(spec, nil, RunPending)
	if err := f.eng.Start(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	// C finishes while G waits, and the run stays waiting until G is answered.
	f.waitRows(id, "A@:finished:Any", "G@0.0:waiting:", "C@0.1:finished:Any")
	f.waitStatus(id, RunWaiting)
	f.answerGate(id, snap, "G", "Approve", "", nil)
	f.eng.Wait()
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "G@0.0:finished:Approve", "C@0.1:finished:Any", "D@0.0:finished:Any"})
}

func TestApprovalGateAtTheStartHasNoSessionToNotify(t *testing.T) {
	t.Parallel()
	f := newGateFix(t)
	spec := flowSpec{names: []string{"G", "B"}, kinds: map[string]string{"G": kindApproval}, answers: map[string][]string{"G": {"Go"}}, links: []string{"G:Go>B"}}
	id, snap := f.insertRun(spec, nil, RunPending)
	if err := f.eng.Start(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	f.waitStatus(id, RunWaiting)
	if n := len(f.sess.launches); n != 0 {
		t.Fatalf("%d sessions, want none", n)
	}
	f.answerGate(id, snap, "G", "Go", "", nil)
	f.eng.Wait()
	eq(t, f.rowsOf(id), []string{"G@:finished:Go", "B@:finished:Any"})
}

func TestApprovalGateCancelWhileWaiting(t *testing.T) {
	t.Parallel()
	f := newGateFix(t)
	id, _ := f.insertRun(gateFlow(), map[string]string{"ticket": "T-1"}, RunPending)
	if err := f.eng.Start(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	f.waitStatus(id, RunWaiting)
	if _, err := f.store.CancelWorkflowRunByEngine(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if err := f.eng.Cancel(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	f.eng.Wait()
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "G@:cancelled:"})
	if r := f.status(id); r.Status != RunCancelled {
		t.Fatalf("run is %s", r.Status)
	}
}

// A restart finds the waiting gate as a row, sends nothing again, and carries
// on when it is answered.
func TestApprovalGateSurvivesARestart(t *testing.T) {
	t.Parallel()
	f := newGateFix(t)
	id, snap := f.insertRun(gateFlow(), map[string]string{"ticket": "T-1"}, RunPending)
	if err := f.eng.Start(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	f.waitRows(id, "A@:finished:Any", "G@:waiting:")
	// Stop this engine without touching the rows, as a restart does.
	f.stop()
	f.eng.Wait()
	if st := f.status(id).Status; st != RunWaiting {
		t.Fatalf("run is %s after the engine stopped, want waiting", st)
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	t.Cleanup(cancel2)
	eng2 := &WorkflowEngine{
		q: f.store, steps: f.sess, log: zap.NewNop(), active: map[pgtype.UUID]context.CancelCauseFunc{}, noticed: map[pgtype.UUID]struct{}{},
		may: func(context.Context, string, pgtype.UUID, Permission) bool { return true }, gatePollOverride: 20 * time.Millisecond,
	}
	f.eng = eng2
	if err := eng2.Begin(ctx2); err != nil {
		t.Fatal(err)
	}
	f.waitStatus(id, RunWaiting)
	if n := len(f.sess.launches); n != 1 {
		t.Fatalf("%d sessions launched after the restart, want the 1 from before", n)
	}
	f.store.mu.Lock()
	n := len(f.store.outbox)
	f.store.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d outbox rows, want 1 (a restart sends nothing again)", n)
	}
	f.answerGate(id, snap, "G", "Approve", "", nil)
	eng2.Wait()
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
}

// An answer written while no engine was working (another server wrote it) is
// found on restart from the rows alone.
func TestApprovalGateAnsweredWhileDownIsFoundOnRestart(t *testing.T) {
	t.Parallel()
	f := newGateFix(t)
	id, snap := f.insertRun(gateFlow(), map[string]string{"ticket": "T-1"}, RunPending)
	if err := f.eng.Start(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	f.waitRows(id, "A@:finished:Any", "G@:waiting:")
	f.stop()
	f.eng.Wait()
	f.answerGate(id, snap, "G", "Approve", "", nil)
	ctx2, cancel2 := context.WithCancel(context.Background())
	t.Cleanup(cancel2)
	f.eng = &WorkflowEngine{
		q: f.store, steps: f.sess, log: zap.NewNop(), active: map[pgtype.UUID]context.CancelCauseFunc{}, noticed: map[pgtype.UUID]struct{}{},
		may: func(context.Context, string, pgtype.UUID, Permission) bool { return true },
	}
	if err := f.eng.Begin(ctx2); err != nil {
		t.Fatal(err)
	}
	f.eng.Wait()
	eq(t, f.rowsOf(id), []string{"A@:finished:Any", "G@:finished:Approve", "B@:finished:Any"})
}

func TestGateOutputFillsEmptyFieldsAndChecksTypes(t *testing.T) {
	t.Parallel()
	fields := []OutputField{{Name: "decision", Label: "Decision", Type: fieldText}, {Name: "score", Label: "Score", Type: fieldNumber}, {Name: "tags", Label: "Tags", Type: fieldText, List: true}}
	raw, err := gateOutput(fields, "Approve", "fine", map[string]any{"decision": "go"}, "u1")
	if err != nil {
		t.Fatal(err)
	}
	var o struct {
		Answer     string
		Output     map[string]any
		AnsweredBy string `json:"answered_by"`
	}
	if err := json.Unmarshal(raw, &o); err != nil {
		t.Fatal(err)
	}
	if o.Answer != "Approve" || o.AnsweredBy != "u1" || o.Output["comment"] != "fine" || o.Output["decision"] != "go" || o.Output["score"] != float64(0) {
		t.Fatalf("output %s", raw)
	}
	if tags, ok := o.Output["tags"].([]any); !ok || len(tags) != 0 {
		t.Fatalf("tags %v", o.Output["tags"])
	}
	for name, given := range map[string]map[string]any{
		"unknown field": {"nope": "x"},
		"wrong type":    {"score": "high"},
	} {
		if _, err := gateOutput(fields, "Approve", "", given, "u1"); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestShowOutputsAreCheckedAndCleaned(t *testing.T) {
	t.Parallel()
	ok, err := cleanShowOutputs([]string{" steps.design.output ", "steps.design.output.plan"})
	if err != nil || len(ok) != 2 || ok[0] != "steps.design.output" {
		t.Fatalf("%v %v", ok, err)
	}
	for name, in := range map[string][]string{
		"not an output": {"steps.design.answer"},
		"not a path":    {"Design"}, // a bare lowercase name is a variable (IMM-3233)
		"twice":         {"steps.a.output", "steps.a.output"},
		"too many":      {"steps.a.output.1", "steps.a.output.2", "steps.a.output.3", "steps.a.output.4", "steps.a.output.5", "steps.a.output.6", "steps.a.output.7", "steps.a.output.8", "steps.a.output.9", "steps.a.output.10", "steps.a.output.11"},
		"with braces":   {"{{steps.a.output}}"},
	} {
		if _, err := cleanShowOutputs(in); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestGateWarnings(t *testing.T) {
	t.Parallel()
	steps := []graphStep{
		{ID: "1", Name: "Design", OutputFields: []OutputField{{Name: "plan", Label: "Plan", Type: fieldText}}},
		{ID: "2", Name: "Review", Kind: kindApproval, Prompt: "See {{steps.design.output.plan}} and {{steps.ghost.output}}", ShowOutputs: []string{"steps.design.output.nope"}, OutputFields: graphFields(kindApproval, nil)},
	}
	got := map[string]int{}
	for _, w := range validateGraph(steps, nil, nil) {
		got[w.Kind]++
	}
	if got[warnGateWithoutAnswers] != 1 || got[warnUnknownStepRef] != 1 || got[warnUnknownField] != 1 {
		t.Fatalf("warnings %v", got)
	}
	if blocking := blockingWarnings(validateGraph(steps, nil, nil)); len(blocking) == 0 {
		t.Fatal("a gate with no answer must block a run")
	}
}

func TestGateOutputErrorsSpeakToAPerson(t *testing.T) {
	t.Parallel()
	fields := []OutputField{{Name: "score", Label: "Score", Type: fieldNumber}}
	_, err := gateOutput(fields, "Approve", "", map[string]any{"score": "high"}, "u1")
	if err == nil || strings.Contains(err.Error(), "reply") || strings.Contains(err.Error(), "`") || !strings.Contains(err.Error(), "Score") || !strings.Contains(err.Error(), "must be a number") {
		t.Fatalf("error %v", err)
	}
	if _, err := gateOutput(fields, "Approve", "", map[string]any{"nope": 1}, "u1"); err == nil || strings.Contains(err.Error(), "output:") {
		t.Fatalf("error %v", err)
	}
}
