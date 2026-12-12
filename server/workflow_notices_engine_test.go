package server

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// memEngineStore is the engine's database (engineStore) in memory, so the notice
// tests drive the real walk without Postgres (IMM-3093). It keeps the row
// rules the engine relies on: only an open run or execution can end, and a
// repeated seq is no row.
type memEngineStore struct {
	mu    sync.Mutex
	runs  map[pgtype.UUID]*sqlc.WorkflowRun
	steps map[pgtype.UUID][]sqlc.WorkflowRunStep
	// beforeInsert, when set, runs inside the next InsertWorkflowRunStep with
	// the lock held: a test seam for another engine writing a seq first.
	beforeInsert func(sqlc.InsertWorkflowRunStepParams)
	// rejectInserts makes every InsertWorkflowRunStep lose its seq (no row).
	rejectInserts bool
	// outbox holds the payloads of the approval notifications enqueued (IMM-3179).
	outbox [][]byte
	// beforeCancelStep, when set, runs inside CancelWorkflowRunStep with the
	// lock held, before the row is looked at: a test seam for a step that ends
	// on its own as a first join cancels it (IMM-3193).
	beforeCancelStep func(id pgtype.UUID)
	// beforeChild, when set, runs at the start of InsertChildWorkflowRun
	// without the lock: a test seam for a child inserted late (IMM-3193).
	beforeChild func(sqlc.InsertChildWorkflowRunParams)
	// failChild, when set, runs after beforeChild; an error it returns is
	// InsertChildWorkflowRun's, with no row made: a test seam for a crash
	// right after a for-each's execution began (IMM-3241).
	failChild func(sqlc.InsertChildWorkflowRunParams) error
}

func newMemEngineStore() *memEngineStore {
	return &memEngineStore{runs: map[pgtype.UUID]*sqlc.WorkflowRun{}, steps: map[pgtype.UUID][]sqlc.WorkflowRunStep{}}
}

func isOpen(status string) bool {
	return status == RunPending || status == RunRunning || status == RunWaiting
}

func (m *memEngineStore) ListOpenWorkflowRuns(context.Context) ([]sqlc.WorkflowRun, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []sqlc.WorkflowRun
	for _, r := range m.runs {
		if isOpen(r.Status) {
			out = append(out, *r)
		}
	}
	return out, nil
}

func (m *memEngineStore) CancelWorkflowRunByEngine(_ context.Context, id pgtype.UUID) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r := m.runs[id]; r != nil && isOpen(r.Status) {
		r.Status = RunCancelled
		r.FinishedAt = pgtype.Timestamptz{Time: time.Now(), Valid: true}
		return 1, nil
	}
	return 0, nil
}

func (m *memEngineStore) ListWorkflowRunStepsForEngine(_ context.Context, id pgtype.UUID) ([]sqlc.WorkflowRunStep, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]sqlc.WorkflowRunStep(nil), m.steps[id]...), nil
}

func (m *memEngineStore) CancelOpenWorkflowRunSteps(_ context.Context, id pgtype.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.steps[id] {
		if isOpen(m.steps[id][i].Status) {
			m.steps[id][i].Status = RunCancelled
			m.steps[id][i].FinishedAt = memNow()
		}
	}
	return nil
}

func (m *memEngineStore) FinishWorkflowRun(_ context.Context, a sqlc.FinishWorkflowRunParams) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r := m.runs[a.ID]; r != nil && isOpen(r.Status) {
		r.Status, r.Error, r.Output = a.Status, a.Error, a.Output
		r.FinishedAt = pgtype.Timestamptz{Time: time.Now(), Valid: true}
		return 1, nil
	}
	return 0, nil
}

func (m *memEngineStore) GetWorkflowRunForEngine(_ context.Context, id pgtype.UUID) (sqlc.WorkflowRun, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r := m.runs[id]; r != nil {
		return *r, nil
	}
	return sqlc.WorkflowRun{}, pgx.ErrNoRows
}

func (m *memEngineStore) MarkWorkflowRunRunning(_ context.Context, id pgtype.UUID) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r := m.runs[id]; r != nil && isOpen(r.Status) {
		r.Status = RunRunning
		return 1, nil
	}
	return 0, nil
}

func (m *memEngineStore) InsertWorkflowRunStep(_ context.Context, a sqlc.InsertWorkflowRunStepParams) (sqlc.WorkflowRunStep, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.beforeInsert != nil {
		m.beforeInsert(a)
	}
	if m.rejectInserts {
		return sqlc.WorkflowRunStep{}, pgx.ErrNoRows
	}
	if r := m.runs[a.RunID]; r == nil || !isOpen(r.Status) {
		return sqlc.WorkflowRunStep{}, pgx.ErrNoRows
	}
	for _, s := range m.steps[a.RunID] {
		if s.Seq == a.Seq {
			return sqlc.WorkflowRunStep{}, pgx.ErrNoRows
		}
	}
	kind := a.StepKind
	if kind == "" {
		kind = kindPrompt
	}
	row := sqlc.WorkflowRunStep{ID: a.ID, RunID: a.RunID, Seq: a.Seq, StepID: a.StepID, StepName: a.StepName, SessionID: a.SessionID, Status: RunRunning, Branch: a.Branch, StepKind: kind, Scope: a.Scope}
	m.steps[a.RunID] = append(m.steps[a.RunID], row)
	return row, nil
}

func (m *memEngineStore) InsertSettledWorkflowRunStep(_ context.Context, a sqlc.InsertSettledWorkflowRunStepParams) (sqlc.WorkflowRunStep, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r := m.runs[a.RunID]; r == nil || !isOpen(r.Status) {
		return sqlc.WorkflowRunStep{}, pgx.ErrNoRows
	}
	for _, s := range m.steps[a.RunID] {
		if s.Seq == a.Seq {
			return sqlc.WorkflowRunStep{}, pgx.ErrNoRows
		}
	}
	row := sqlc.WorkflowRunStep{ID: a.ID, RunID: a.RunID, Seq: a.Seq, StepID: a.StepID, StepName: a.StepName, Status: a.Status, Answer: a.Answer,
		Output: a.Output, Error: a.Error, Branch: a.Branch, StepKind: a.StepKind, FinishedAt: memNow()}
	m.steps[a.RunID] = append(m.steps[a.RunID], row)
	return row, nil
}

func (m *memEngineStore) FinishWorkflowRunStep(_ context.Context, a sqlc.FinishWorkflowRunStepParams) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for run := range m.steps {
		for i := range m.steps[run] {
			if s := &m.steps[run][i]; s.ID == a.ID && isOpen(s.Status) {
				s.Status, s.AnswerID, s.Answer, s.Output, s.Error = a.Status, a.AnswerID, a.Answer, a.Output, a.Error
				s.FinishedAt = memNow()
				return 1, nil
			}
		}
	}
	return 0, nil
}

// CancelWorkflowRunStep ends one open execution cancelled (IMM-3193).
func (m *memEngineStore) CancelWorkflowRunStep(_ context.Context, id pgtype.UUID) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.beforeCancelStep != nil {
		m.beforeCancelStep(id)
	}
	for run := range m.steps {
		for i := range m.steps[run] {
			if s := &m.steps[run][i]; s.ID == id && isOpen(s.Status) {
				s.Status, s.FinishedAt = RunCancelled, memNow()
				return 1, nil
			}
		}
	}
	return 0, nil
}

// ListChildWorkflowRunsOfStep is the child runs one execution started (IMM-3193).
func (m *memEngineStore) ListChildWorkflowRunsOfStep(_ context.Context, exec pgtype.UUID) ([]pgtype.UUID, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []pgtype.UUID
	for id, r := range m.runs {
		if r.ParentStepExecutionID == exec {
			out = append(out, id)
		}
	}
	return out, nil
}

// SetWorkflowJoinOutput rewrites a finished join's output in its own run (IMM-3193).
func (m *memEngineStore) SetWorkflowJoinOutput(_ context.Context, a sqlc.SetWorkflowJoinOutputParams) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for run := range m.steps {
		for i := range m.steps[run] {
			if s := &m.steps[run][i]; run == a.RunID && s.ID == a.ID && s.StepKind == kindJoin && s.Status == RunFinished {
				s.Output = a.Output
				return 1, nil
			}
		}
	}
	return 0, nil
}

// GetWorkflowRunStepScope is an execution's frozen outer scope (IMM-3221).
func (m *memEngineStore) GetWorkflowRunStepScope(_ context.Context, id pgtype.UUID) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for run := range m.steps {
		for _, s := range m.steps[run] {
			if s.ID == id {
				return s.Scope, nil
			}
		}
	}
	return nil, pgx.ErrNoRows
}

// memNow is a row's finished_at, as the SQL's now() sets it.
func memNow() pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: time.Now(), Valid: true}
}

// WorkflowItemSizes is WorkflowOutputSize of each element (IMM-3240).
func (m *memEngineStore) WorkflowItemSizes(ctx context.Context, b []byte) ([]int32, error) {
	var items []json.RawMessage
	if err := json.Unmarshal(b, &items); err != nil {
		return nil, err
	}
	out := make([]int32, 0, len(items))
	for _, it := range items {
		n, err := m.WorkflowOutputSize(ctx, it)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, nil
}

func (m *memEngineStore) WorkflowOutputSize(_ context.Context, b []byte) (int32, error) {
	if !json.Valid(b) {
		return 0, pgx.ErrNoRows
	}
	return int32(len(b)), nil
}

// noticeSessions is the session layer with notices: StartStep stores a
// launch's notices only the first time it sees the session (as the real one
// does when the session exists), NoticeStep appends to the session's stream.
type noticeSessions struct {
	mu      sync.Mutex
	started map[pgtype.UUID]bool
	title   map[pgtype.UUID]string
	streams map[pgtype.UUID][]SessionNotice
	// cancelledCtx counts notices stored with an ended context.
	cancelledCtx int
	script       func(step string, n int) StepResult
	calls        map[string]int
	block        string
	// blocked and launches serve the parallel tests: several steps held until
	// the run ends, and every launch (its prompt) in order.
	blocked  map[string]bool
	launches []StepLaunch
	stopped  []pgtype.UUID
}

func newNoticeSessions(script func(step string, n int) StepResult) *noticeSessions {
	return &noticeSessions{started: map[pgtype.UUID]bool{}, title: map[pgtype.UUID]string{}, streams: map[pgtype.UUID][]SessionNotice{}, script: script, calls: map[string]int{}}
}

func (s *noticeSessions) StartStep(_ context.Context, l StepLaunch) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.title[l.SessionID] = strings.TrimPrefix(l.Title, "flow: ")
	if s.started[l.SessionID] {
		return nil
	}
	s.launches = append(s.launches, l)
	s.started[l.SessionID] = true
	s.streams[l.SessionID] = append(s.streams[l.SessionID], l.Notices...)
	return nil
}

func (s *noticeSessions) AwaitStep(ctx context.Context, id pgtype.UUID) (StepResult, error) {
	s.mu.Lock()
	step := s.title[id]
	s.calls[step]++
	n := s.calls[step]
	block := s.block == step || s.blocked[step]
	s.mu.Unlock()
	if block {
		<-ctx.Done()
		return StepResult{}, ctx.Err()
	}
	return s.script(step, n), nil
}

func (s *noticeSessions) StopStep(_ context.Context, id pgtype.UUID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopped = append(s.stopped, id)
	return nil
}

func (s *noticeSessions) NoticeStep(ctx context.Context, id pgtype.UUID, n SessionNotice) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil {
		s.cancelledCtx++
		return
	}
	s.streams[id] = append(s.streams[id], n)
}

func (s *noticeSessions) codes(id pgtype.UUID) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, n := range s.streams[id] {
		out = append(out, strings.TrimPrefix(n.Code, "workflow_"))
	}
	return out
}

type noticeFix struct {
	t     *testing.T
	store *memEngineStore
	sess  *noticeSessions
	eng   *WorkflowEngine
	ctx   context.Context
	// stop ends the engine's context without touching a row, as a restart does.
	stop context.CancelFunc
}

func newNoticeFix(t *testing.T, script func(step string, n int) StepResult) *noticeFix {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	f := &noticeFix{t: t, store: newMemEngineStore(), sess: newNoticeSessions(script), ctx: ctx, stop: cancel}
	f.eng = &WorkflowEngine{
		q: f.store, steps: f.sess, log: zap.NewNop(), base: ctx, active: map[pgtype.UUID]context.CancelCauseFunc{}, noticed: map[pgtype.UUID]struct{}{},
		may: func(context.Context, string, pgtype.UUID, Permission) bool { return true },
	}
	t.Cleanup(func() { cancel(); f.eng.Wait() })
	return f
}

func (f *noticeFix) insertRun(spec flowSpec, inputs map[string]string, status string) (pgtype.UUID, WorkflowRunSnapshot) {
	snap := (&engineFix{}).snapshot(spec)
	id, _ := newUUID()
	raw, _ := json.Marshal(snap)
	in, _ := json.Marshal(inputs)
	f.store.runs[id] = &sqlc.WorkflowRun{ID: id, Status: status, Snapshot: raw, Inputs: in, StartedBy: testSub}
	return id, snap
}

// run starts the run and waits for its goroutine to end.
func (f *noticeFix) run(id pgtype.UUID) {
	f.t.Helper()
	if err := f.eng.Start(context.Background(), id); err != nil {
		f.t.Fatal(err)
	}
	f.eng.Wait()
}

// session is the session id of the execution seq of the run.
func (f *noticeFix) session(run pgtype.UUID, seq int) pgtype.UUID {
	f.t.Helper()
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	if seq >= len(f.store.steps[run]) {
		f.t.Fatalf("no execution %d", seq)
	}
	return f.store.steps[run][seq].SessionID
}

func (f *noticeFix) want(id pgtype.UUID, want ...string) {
	f.t.Helper()
	eq(f.t, f.sess.codes(id), want)
}

func (f *noticeFix) last(id pgtype.UUID) *WorkflowNotice {
	f.t.Helper()
	f.sess.mu.Lock()
	defer f.sess.mu.Unlock()
	s := f.sess.streams[id]
	return s[len(s)-1].Workflow
}

func answers(m map[string][]string) func(string, int) StepResult {
	return func(step string, n int) StepResult {
		a := m[step]
		if len(a) == 0 {
			return answerWith("Ok")
		}
		return answerWith(a[min(n, len(a))-1])
	}
}

func TestWorkflowNoticesBranchRun(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(map[string][]string{"A": {"Yes"}}))
	id, _ := f.insertRun(flowSpec{
		names:   []string{"A", "B", "C"},
		answers: map[string][]string{"A": {"Yes", "No"}},
		links:   []string{"A:Yes>B", "A:No>C", "B:*>END", "C:*>END"},
		inputs:  []WorkflowDeclaredInput{{Name: "repo", Label: "Repository"}},
	}, map[string]string{"repo": "huddle"}, RunPending)
	f.run(id)
	if r := f.store.runs[id]; r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	a, b := f.session(id, 0), f.session(id, 1)
	f.want(a, "run_started", "step_started", "step_answered")
	f.want(b, "step_started", "step_answered", "run_finished")
	if w := f.last(b); w.Outcome != "finished" || w.StepsRun != 2 {
		t.Fatalf("finished = %+v", w)
	}
	f.sess.mu.Lock()
	defer f.sess.mu.Unlock()
	if w := f.sess.streams[a][0].Workflow; len(w.Inputs) != 1 || w.Inputs[0].Value != "huddle" {
		t.Fatalf("start = %+v", w)
	}
	// B is the second of three in the definition, whatever the execution count.
	if w := f.sess.streams[b][0].Workflow; w.Step != "B" || w.StepNumber != 2 || w.StepCount != 3 {
		t.Fatalf("step start = %+v", w)
	}
	if w := f.sess.streams[a][2].Workflow; w.Answer != "Yes" || w.NextStep != "B" {
		t.Fatalf("answered = %+v", w)
	}
	if f.sess.cancelledCtx != 0 {
		t.Fatalf("%d notices came with an ended context", f.sess.cancelledCtx)
	}
}

func TestWorkflowNoticesLoopReentersInNewSession(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(map[string][]string{"A": {"Again", "Ok"}}))
	id, _ := f.insertRun(flowSpec{
		names: []string{"A"}, answers: map[string][]string{"A": {"Again", "Ok"}},
		links: []string{"A:Again>A", "A:Ok>END"},
	}, nil, RunPending)
	f.run(id)
	s0, s1 := f.session(id, 0), f.session(id, 1)
	if s0 == s1 {
		t.Fatal("a loop reused a session")
	}
	f.want(s0, "run_started", "step_started", "step_answered")
	f.want(s1, "step_started", "step_answered", "run_finished")
	if w := f.last(s1); w.StepsRun != 2 {
		t.Fatalf("steps run = %d", w.StepsRun)
	}
}

func TestWorkflowNoticesFailedStep(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, func(step string, _ int) StepResult {
		if step == "B" {
			return StepResult{Error: "boom"}
		}
		return answerWith("Ok")
	})
	id, _ := f.insertRun(flowSpec{names: []string{"A", "B"}, answers: map[string][]string{"A": {"Ok"}}, links: []string{"A:Ok>B"}}, nil, RunPending)
	f.run(id)
	if r := f.store.runs[id]; r.Status != RunFailed {
		t.Fatalf("run is %s", r.Status)
	}
	f.want(f.session(id, 0), "run_started", "step_started", "step_answered")
	b := f.session(id, 1)
	f.want(b, "step_started", "run_finished")
	if w := f.last(b); w.Outcome != "failed" || !strings.Contains(w.Reason, "boom") {
		t.Fatalf("failed = %+v", w)
	}
}

func TestWorkflowNoticesCancelled(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	f.sess.block = "A"
	id, _ := f.insertRun(flowSpec{names: []string{"A"}, answers: map[string][]string{"A": {"Ok"}}}, nil, RunPending)
	if err := f.eng.Start(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		f.sess.mu.Lock()
		began := f.sess.calls["A"] > 0
		f.sess.mu.Unlock()
		if began {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("step never began")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// The API cancels the run's row first, then tells the engine.
	if _, err := f.store.CancelWorkflowRunByEngine(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if err := f.eng.Cancel(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	f.eng.Wait()
	a := f.session(id, 0)
	f.want(a, "run_started", "step_started", "run_finished")
	if w := f.last(a); w.Outcome != "cancelled" || w.Reason == "" {
		t.Fatalf("cancelled = %+v", w)
	}
	if f.sess.cancelledCtx != 0 {
		t.Fatalf("%d notices came with an ended context", f.sess.cancelledCtx)
	}
}

func TestWorkflowNoticesCancelBeforeAnyStepHasNone(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	id, _ := f.insertRun(flowSpec{names: []string{"A"}}, nil, RunPending)
	if err := f.eng.Cancel(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if r := f.store.runs[id]; r.Status != RunCancelled || len(f.sess.streams) != 0 {
		t.Fatalf("run %s, streams %v", r.Status, f.sess.streams)
	}
}

func TestWorkflowNoticesResumeDoesNotRepeatStart(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	id, snap := f.insertRun(flowSpec{names: []string{"A", "B"}, answers: map[string][]string{"A": {"Ok"}}, links: []string{"A:Ok>B"}}, nil, RunRunning)
	// A was begun and its session started (with its two start notices) before
	// the restart.
	sid, _ := newUUID()
	eid, _ := newUUID()
	var stepID pgtype.UUID
	_ = stepID.Scan(snap.Steps[0].ID)
	if _, err := f.store.InsertWorkflowRunStep(f.ctx, sqlc.InsertWorkflowRunStepParams{ID: eid, RunID: id, Seq: 0, StepID: stepID, StepName: "A", SessionID: sid}); err != nil {
		t.Fatal(err)
	}
	f.sess.started[sid] = true
	f.sess.streams[sid] = stepStartNotices(snap, nil, &snap.Steps[0], true)
	f.run(id)
	if r := f.store.runs[id]; r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	f.want(sid, "run_started", "step_started", "step_answered")
	f.want(f.session(id, 1), "step_started", "step_answered", "run_finished")
}

// The API cancelled the row and the walk ended before the engine's cancel
// signal: FinishWorkflowRun changes no row, and the cancelled notice is still
// stored.
func TestWorkflowNoticesCancelLostRaceStillNotices(t *testing.T) {
	t.Parallel()
	var f *noticeFix
	var id pgtype.UUID
	f = newNoticeFix(t, func(step string, n int) StepResult {
		f.store.CancelWorkflowRunByEngine(context.Background(), id)
		return answerWith("Ok")
	})
	id, _ = f.insertRun(flowSpec{names: []string{"A"}, answers: map[string][]string{"A": {"Ok"}}}, nil, RunPending)
	f.run(id)
	a := f.session(id, 0)
	if w := f.last(a); w == nil || w.Outcome != "cancelled" {
		t.Fatalf("last notice = %+v, codes %v", w, f.sess.codes(a))
	}
}

// Production order: the API cancels the row, the walk ends (Finish changes no
// row) and the run is no longer active, and only then does Cancel arrive. The
// run has exactly one cancelled notice.
func TestWorkflowNoticesCancelAfterWalkEndedNoticesOnce(t *testing.T) {
	t.Parallel()
	var f *noticeFix
	var id pgtype.UUID
	f = newNoticeFix(t, func(step string, n int) StepResult {
		f.store.CancelWorkflowRunByEngine(context.Background(), id)
		return answerWith("Ok")
	})
	id, _ = f.insertRun(flowSpec{names: []string{"A"}, answers: map[string][]string{"A": {"Ok"}}}, nil, RunPending)
	f.run(id)
	if err := f.eng.Cancel(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, c := range f.sess.codes(f.session(id, 0)) {
		if c == "run_finished" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d end notices, codes %v", n, f.sess.codes(f.session(id, 0)))
	}
	if w := f.last(f.session(id, 0)); w == nil || w.Outcome != "cancelled" {
		t.Fatalf("last notice = %+v", w)
	}
}
