package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/harness/runtime"
)

// The workflow run engine (IMM-3035, epic IMM-3032; docs/workflows.md, "The
// engine"). It implements WorkflowRunner: it walks a run's snapshot one step
// at a time, each step a session of its own in the run's project, started as
// the person who started the run and given only the structured outputs of the
// steps before it. The answer a step gives picks the link to follow.
//
// The engine owns its context. Start and Cancel are handed the request's
// context, which ends with the request, so the run goroutines use the one
// Begin was given (the server's) and nothing of the request but the run id.
// Begin also scans for open runs, which is what recovers a pending run whose
// Start was lost and resumes a running one after a restart.

const (
	// maxStepExecutions is how many times one step may execute in one run. A
	// step about to execute a fourth time fails the run: a review loop that
	// never converges ends instead of spending without limit.
	maxStepExecutions = 3
	// maxStepOutputBytes is the cap workflow_run_steps_output_check enforces,
	// by pg_column_size of the jsonb value. The engine checks the same
	// measure first so an over-cap output fails the step readably.
	maxStepOutputBytes = 65536
	// maxPriorContextBytes bounds the earlier steps' outputs in one prompt.
	maxPriorContextBytes = 64 * 1024
)

// StepLaunch is what the engine asks of the session layer for one execution
// of one step.
type StepLaunch struct {
	// SessionID is minted by the engine and stored on the execution before the
	// session exists, so StartStep must be idempotent on it: a session that
	// already exists is not started again.
	SessionID pgtype.UUID
	Project   pgtype.UUID
	// StartedBy is the subject the session is created as.
	StartedBy string
	Title     string
	// Profile and Skill are names, resolved through the project's tiers; empty
	// is the project default and no skill.
	Profile string
	Skill   string
	// Resources are the step's own pod limits (IMM-3094), empty fields unset;
	// they override the profile's, which override the image's.
	Resources runtime.Resources
	Prompt    string
	// Schema is the JSON Schema the final reply must match.
	Schema json.RawMessage
	// Notices are stored in the new session's stream before it starts
	// (IMM-3093): the run's start and the step's start.
	Notices []SessionNotice
	// PermissionMode is the run's chosen mode (IMM-3235), copied down its run
	// tree; "" is inherit: the session takes the project's effective default.
	PermissionMode string
}

// StepResult is how a step's session ended.
type StepResult struct {
	// Succeeded is whether its turn completed.
	Succeeded bool
	// Output is the structured reply, empty when it gave none.
	Output json.RawMessage
	// Reply is the plain text of the reply.
	Reply string
	// Error says why a turn failed or the session ended without answering.
	Error string
}

// StepSessions is the session layer as the engine uses it. SessionStepRunner
// is the real one; the tests use a fake, so no model is called.
type StepSessions interface {
	// StartStep starts the step's session, once per SessionID.
	StartStep(ctx context.Context, l StepLaunch) error
	// AwaitStep waits for the session's turn to end and says how. It returns
	// ctx's error if ctx ends first. A session that is already over answers at
	// once, which is how a restarted engine collects a step it had started.
	AwaitStep(ctx context.Context, session pgtype.UUID) (StepResult, error)
	// StopStep stops the session; stopping one that is over is no error.
	StopStep(ctx context.Context, session pgtype.UUID) error
}

// StepNoticer is the optional part of StepSessions that stores a notice in a
// step's session (IMM-3093); a layer without it shows no workflow progress.
type StepNoticer interface {
	NoticeStep(ctx context.Context, session pgtype.UUID, n SessionNotice)
}

// PermissionCheck says whether sub holds p in project.
type PermissionCheck func(ctx context.Context, sub string, project pgtype.UUID, p Permission) bool

var (
	runStartPermission = Permission{Resource: Workflows, Verb: Run}
	runSendPermission  = Permission{Resource: AgentMessages, Verb: Create}
	runConvPermission  = Permission{Resource: AgentConversations, Verb: Create}

	errEngineNotStarted = errors.New("the workflow engine has not started; the run stays pending and is picked up when it does")
	errRunCancelled     = errors.New("workflow run cancelled")
	// errRunClosed: the run reached a final status while the engine worked on
	// it (a cancel), so nothing more is written.
	errRunClosed = errors.New("workflow run already ended")
)

// stepFailure is an expected reason a run fails, worded for the person who
// reads the run.
type stepFailure struct{ reason string }

func (f stepFailure) Error() string { return f.reason }

// engineStore is the part of the database the engine uses. *sqlc.Queries is
// the real one; the notice tests give it an in-memory one, so the walk can be
// driven without Postgres (IMM-3093).
type engineStore interface {
	ListOpenWorkflowRuns(ctx context.Context) ([]sqlc.WorkflowRun, error)
	CancelWorkflowRunByEngine(ctx context.Context, id pgtype.UUID) (int64, error)
	ListWorkflowRunStepsForEngine(ctx context.Context, runID pgtype.UUID) ([]sqlc.WorkflowRunStep, error)
	CancelOpenWorkflowRunSteps(ctx context.Context, runID pgtype.UUID) error
	FinishWorkflowRun(ctx context.Context, arg sqlc.FinishWorkflowRunParams) (int64, error)
	GetWorkflowRunForEngine(ctx context.Context, id pgtype.UUID) (sqlc.WorkflowRun, error)
	MarkWorkflowRunRunning(ctx context.Context, id pgtype.UUID) (int64, error)
	InsertWorkflowRunStep(ctx context.Context, arg sqlc.InsertWorkflowRunStepParams) (sqlc.WorkflowRunStep, error)
	InsertSettledWorkflowRunStep(ctx context.Context, arg sqlc.InsertSettledWorkflowRunStepParams) (sqlc.WorkflowRunStep, error)
	FinishWorkflowRunStep(ctx context.Context, arg sqlc.FinishWorkflowRunStepParams) (int64, error)
	WorkflowOutputSize(ctx context.Context, output []byte) (int32, error)
	WorkflowItemSizes(ctx context.Context, list []byte) ([]int32, error)
	// Child runs (IMM-3166, workflow_childruns.go).
	InsertChildWorkflowRun(ctx context.Context, arg sqlc.InsertChildWorkflowRunParams) (sqlc.WorkflowRun, error)
	GetChildWorkflowRun(ctx context.Context, arg sqlc.GetChildWorkflowRunParams) (sqlc.WorkflowRun, error)
	CountWorkflowRunTreeChildren(ctx context.Context, rootRunID pgtype.UUID) (int32, error)
	ListWorkflowRunTreeToCancel(ctx context.Context, runID pgtype.UUID) ([]pgtype.UUID, error)
	// Cancelling the branches a first join released without (IMM-3193,
	// workflow_branches.go). In the interface, not asserted, so a store that
	// lacks them does not compile rather than skipping every cancel.
	CancelWorkflowRunStep(ctx context.Context, id pgtype.UUID) (int64, error)
	ListChildWorkflowRunsOfStep(ctx context.Context, parentStepExecutionID pgtype.UUID) ([]pgtype.UUID, error)
	SetWorkflowJoinOutput(ctx context.Context, arg sqlc.SetWorkflowJoinOutputParams) (int64, error)
	// The frozen outer scope a body's item run reads (IMM-3221).
	GetWorkflowRunStepScope(ctx context.Context, id pgtype.UUID) ([]byte, error)
}

// WorkflowEngine runs workflow runs.
type WorkflowEngine struct {
	q     engineStore
	steps StepSessions
	may   PermissionCheck
	log   *zap.Logger

	// Limits that tests lower; zero is the default (maxRunSessions,
	// maxRunBranches, seqRetryDelay).
	maxSessions int
	maxBranches int
	retryDelay  time.Duration
	// gatePollOverride is how often a waiting gate is re-read; zero is gatePoll.
	gatePollOverride time.Duration
	// maxChildren and childPoll are the tree's child run cap and the poll for a
	// child's end (IMM-3166); tree is the state the runs of the process share.
	maxChildren int
	childPoll   time.Duration
	tree        treeState

	mu     sync.Mutex
	base   context.Context
	active map[pgtype.UUID]context.CancelCauseFunc
	// noticed holds the runs whose end notice this process has claimed, so a
	// run gets one end notice however execute and Cancel race. The API writes
	// the cancelled row before it calls Cancel, so the row cannot say who owns
	// the notice. In memory: one replica works a run (see Start).
	noticed map[pgtype.UUID]struct{}
	// wakes tell a run's walk that a gate of it was answered (workflow_gates.go).
	wakes map[pgtype.UUID]chan struct{}
	// finals holds the declared outputs of runs whose walk ended well, until
	// execute stores them with the run (IMM-3177).
	finals sync.Map
	wg     sync.WaitGroup
}

// NewWorkflowEngine returns an engine that is not running until Begin.
func NewWorkflowEngine(pool *pgxpool.Pool, steps StepSessions, may PermissionCheck, log *zap.Logger) *WorkflowEngine {
	if log == nil {
		log = zap.NewNop()
	}
	return &WorkflowEngine{
		q: sqlc.New(pool), steps: steps, may: may,
		log:     log.With(zap.String("scope", logging.ScopeAPI), zap.String("component", "workflow-engine")),
		active:  map[pgtype.UUID]context.CancelCauseFunc{},
		noticed: map[pgtype.UUID]struct{}{},
	}
}

// Begin gives the engine its lifetime (runs stop when base ends, and are
// resumed by the next Begin) and picks up every pending and running run.
func (e *WorkflowEngine) Begin(base context.Context) error {
	e.mu.Lock()
	e.base = base
	e.mu.Unlock()
	runs, err := e.q.ListOpenWorkflowRuns(base)
	if err != nil {
		return fmt.Errorf("list open workflow runs: %w", err)
	}
	for _, r := range runs {
		if err := e.Start(base, r.ID); err != nil {
			return err
		}
	}
	if len(runs) > 0 {
		e.log.Info("workflow runs resumed", zap.Int("runs", len(runs)))
	}
	return nil
}

// Wait waits for every run goroutine, which end when the context given to
// Begin does.
func (e *WorkflowEngine) Wait() { e.wg.Wait() }

// Start implements WorkflowRunner. ctx is the request's and is not used past
// this call. A run already being worked on here is left alone.
func (e *WorkflowEngine) Start(_ context.Context, run pgtype.UUID) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.base == nil {
		return errEngineNotStarted
	}
	if _, ok := e.active[run]; ok || e.base.Err() != nil {
		return nil
	}
	ctx, cancel := context.WithCancelCause(e.base)
	e.active[run] = cancel
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		defer func() {
			e.mu.Lock()
			delete(e.active, run)
			e.mu.Unlock()
			cancel(nil)
			// A run that waits for this one (a parent) is told it ended.
			e.tree.wake()
		}()
		defer e.dropWake(run)
		e.execute(ctx, run)
	}()
	return nil
}

// Cancel implements WorkflowRunner: the current step's session is stopped and
// the run is marked cancelled. A run this server is not working on is cleaned
// up in place.
func (e *WorkflowEngine) Cancel(_ context.Context, run pgtype.UUID) error {
	e.cancelOne(run)
	// Cancelling a run cancels the child runs of its tree (IMM-3166).
	e.cancelTree(run)
	return nil
}

// cancelOne cancels one run: its goroutine when this server works on it, else
// the rows in place.
func (e *WorkflowEngine) cancelOne(run pgtype.UUID) {
	e.mu.Lock()
	cancel, ok := e.active[run]
	e.mu.Unlock()
	if ok {
		cancel(errRunCancelled)
		return
	}
	e.cancelled(run)
}

// cancelled marks the run and its open executions cancelled, and stops the
// session of every open execution (a run with parallel branches has several),
// whichever status the API already gave the run.
func (e *WorkflowEngine) cancelled(run pgtype.UUID) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(e.baseCtx()), 30*time.Second)
	defer cancel()
	if _, err := e.q.CancelWorkflowRunByEngine(ctx, run); err != nil {
		e.log.Warn("workflow run: mark cancelled failed", zap.String("run", uuidString(run)), zap.Error(err))
	}
	e.stopOpen(ctx, run)
	e.runEndNotice(ctx, run, RunCancelled, "cancelled")
	if err := e.q.CancelOpenWorkflowRunSteps(ctx, run); err != nil {
		e.log.Warn("workflow run: cancel the open steps failed", zap.String("run", uuidString(run)), zap.Error(err))
	}
}

// stopOpen stops the session of every execution of the run still open.
func (e *WorkflowEngine) stopOpen(ctx context.Context, run pgtype.UUID) {
	execs, err := e.q.ListWorkflowRunStepsForEngine(ctx, run)
	if err != nil {
		e.log.Warn("workflow run: read the steps to stop failed", zap.String("run", uuidString(run)), zap.Error(err))
		return
	}
	for _, x := range execs {
		// A cancelled execution too: the API cancels a run's rows (and a
		// tree's) before it tells the engine, and its session is still up.
		if (x.Status == RunRunning || x.Status == RunPending || x.Status == RunCancelled) && x.SessionID.Valid {
			if err := e.steps.StopStep(ctx, x.SessionID); err != nil {
				e.log.Warn("workflow run: stop the step's session failed", zap.String("run", uuidString(run)), zap.Error(err))
			}
		}
	}
}

func (e *WorkflowEngine) baseCtx() context.Context {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.base == nil {
		return context.Background()
	}
	return e.base
}

// execute works one run to its end. Its context ends for one of two reasons:
// the run was cancelled (errRunCancelled as the cause), or the server is
// shutting down, in which case nothing is written and the next Begin resumes.
func (e *WorkflowEngine) execute(ctx context.Context, id pgtype.UUID) {
	err := e.walk(ctx, id)
	if errors.Is(context.Cause(ctx), errRunCancelled) {
		e.cancelled(id)
		return
	}
	if ctx.Err() != nil || errors.Is(err, errRunClosed) {
		return
	}
	if errors.Is(err, errLeftToOtherEngine) {
		// Nothing is stopped, closed or marked: the run belongs to the engine
		// whose rows keep appearing, and a restart's Begin resumes it if not.
		e.log.Warn("workflow run: another engine is writing this run's steps; leaving it to that engine", zap.String("run", uuidString(id)))
		return
	}
	status, reason := RunFinished, ""
	if err != nil {
		status = RunFailed
		var f stepFailure
		if errors.As(err, &f) {
			reason = f.reason
		} else {
			e.log.Error("workflow run: the engine could not continue", zap.String("run", uuidString(id)), zap.Error(err))
			reason = "the engine could not continue: " + err.Error()
			// Branches may still hold sessions: stop them and close their rows.
			sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			e.stopOpen(sctx, id)
			if cerr := e.q.CancelOpenWorkflowRunSteps(sctx, id); cerr != nil {
				e.log.Warn("workflow run: cancel the open steps failed", zap.String("run", uuidString(id)), zap.Error(cerr))
			}
			scancel()
		}
		// Whatever ended the run, no child run it started may be left open
		// (IMM-3166 review).
		e.cancelTree(id)
	}
	// Detached: a failure to record the end must not depend on a context that
	// may have just ended.
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	var output json.RawMessage
	if status == RunFinished {
		output = e.finalRunOutput(wctx, id)
	}
	n, err := e.q.FinishWorkflowRun(wctx, sqlc.FinishWorkflowRunParams{ID: id, Status: status, Error: reason, Output: output})
	if err != nil {
		e.log.Error("workflow run: record the end failed", zap.String("run", uuidString(id)), zap.Error(err))
		return
	}
	// Only the engine that ended the run says so: 0 rows is a run already
	// final (a cancel), which has its own notice.
	if n > 0 {
		e.runEndNotice(wctx, id, status, reason)
	} else if r, err := e.q.GetWorkflowRunForEngine(wctx, id); err == nil && r.Status == RunCancelled {
		// The API cancelled the run just before this walk ended, and the
		// cancel signal came too late to reach cancelled(): say so here.
		e.runEndNotice(wctx, id, RunCancelled, "cancelled")
	}
	e.log.Info("workflow run ended", zap.String("run", uuidString(id)), zap.String("status", status), zap.String("reason", reason))
}

// errLeftToOtherEngine: this engine lost the seq of its next write to another
// engine over and over with no row appearing in between, so it stops walking and
// leaves the run, and every session the other engine started, alone.
var errLeftToOtherEngine = errors.New("another engine is walking this run")

// walk runs the steps of the run: a tree of branches (workflow_branches.go).
// It returns nil when the run reaches its end (finished) and an error
// otherwise: a stepFailure for an expected reason. Another engine taking a seq
// first means this one rebuilds from the rows and carries on. Only
// consecutive losses count: an attempt that found more rows than the one before
// it saw the other engine make progress, so the count starts again.
func (e *WorkflowEngine) walk(ctx context.Context, id pgtype.UUID) error {
	delay := e.retryDelay
	if delay == 0 {
		delay = seqRetryDelay
	}
	lost, seen := 0, -1
	for {
		rows := 0
		err := e.walkOnce(ctx, id, &rows)
		if !errors.Is(err, errSeqLost) {
			return err
		}
		if rows > seen {
			lost = 0
		}
		seen = rows
		if lost++; lost > maxSeqLosses {
			return errLeftToOtherEngine
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
}

func (e *WorkflowEngine) walkOnce(ctx context.Context, id pgtype.UUID, rows *int) error {
	run, err := e.q.GetWorkflowRunForEngine(ctx, id)
	if err != nil {
		return fmt.Errorf("read the run: %w", err)
	}
	if run.Status != RunPending && run.Status != RunRunning && run.Status != RunWaiting {
		return errRunClosed
	}
	var snap WorkflowRunSnapshot
	if err := json.Unmarshal(run.Snapshot, &snap); err != nil {
		return stepFailure{"the run's snapshot could not be read: " + err.Error()}
	}
	var inputs map[string]string
	if err := json.Unmarshal(run.Inputs, &inputs); err != nil {
		return stepFailure{"the run's inputs could not be read: " + err.Error()}
	}
	if len(snap.Steps) == 0 {
		return stepFailure{"the workflow has no steps"}
	}
	if n, err := e.q.MarkWorkflowRunRunning(ctx, id); err != nil {
		return fmt.Errorf("mark the run running: %w", err)
	} else if n == 0 {
		return errRunClosed
	}
	execs, err := e.q.ListWorkflowRunStepsForEngine(ctx, id)
	if err != nil {
		return fmt.Errorf("read the run's steps: %w", err)
	}
	*rows = len(execs)
	// The helper goroutines of the in-flight steps end with wctx; the walk
	// returns only once they have, so nothing writes after it.
	wctx, stop := context.WithCancel(ctx)
	w := newRunWalk(e, wctx, run, snap, inputs)
	defer func() {
		stop()
		w.wg.Wait()
	}()
	if err := w.loadBodyScope(ctx); err != nil {
		return err
	}
	w.place(w.root, snap.Steps[0].ID)
	if err := w.replay(execs); err != nil {
		return err
	}
	// Branches a first join released without, still open when the engine
	// stopped, are cancelled now (IMM-3193).
	w.stopCancelled(wctx)
	// Steps that were running when the engine stopped are awaited again: the
	// session is found by its id, never started twice.
	for _, b := range w.order {
		if b.state == brRunning {
			if err := w.resume(b); err != nil {
				return err
			}
		}
	}
	if err := w.walk(wctx); err != nil {
		return err
	}
	e.rememberFinalOutput(id, w)
	return nil
}

// notice stores n in the step's session when the session layer can. It never
// takes ctx's cancellation: a notice about a stop or an end is stored while
// ctx is being cancelled.
func (e *WorkflowEngine) notice(ctx context.Context, session pgtype.UUID, n SessionNotice) {
	if !session.Valid {
		// A step with no session of its own (a sub-workflow) has no stream.
		return
	}
	if nt, ok := e.steps.(StepNoticer); ok {
		nt.NoticeStep(context.WithoutCancel(ctx), session, n)
	}
}

// runEndNotice stores the run's end (outcome finished, failed or cancelled,
// with a reason for the last two) in the session of the last step the run
// began: the step that failed or was cancelled, or the one that ended it. A
// run with no step session, a cancel before any step began, has no notice.
func (e *WorkflowEngine) runEndNotice(ctx context.Context, run pgtype.UUID, status, reason string) {
	if _, ok := e.steps.(StepNoticer); !ok {
		return
	}
	e.mu.Lock()
	_, done := e.noticed[run]
	e.noticed[run] = struct{}{}
	e.mu.Unlock()
	if done {
		return
	}
	execs, err := e.q.ListWorkflowRunStepsForEngine(ctx, run)
	if err != nil {
		e.log.Warn("workflow run: read the steps for the end notice failed", zap.String("run", uuidString(run)), zap.Error(err))
		return
	}
	// The last execution that has a session: a join has none.
	last := -1
	for i := len(execs) - 1; i >= 0; i-- {
		if execs[i].SessionID.Valid {
			last = i
			break
		}
	}
	if last < 0 {
		return
	}
	var name string
	if r, err := e.q.GetWorkflowRunForEngine(ctx, run); err == nil {
		var snap WorkflowRunSnapshot
		if json.Unmarshal(r.Snapshot, &snap) == nil {
			name = snap.Name
		}
	}
	e.notice(ctx, execs[last].SessionID, runFinishedNotice(name, status, reason, len(execs)))
}

// missingPermission is the first permission the run's starter no longer holds.
func (e *WorkflowEngine) missingPermission(ctx context.Context, run sqlc.WorkflowRun) (Permission, bool) {
	for _, p := range []Permission{runStartPermission, runSendPermission, runConvPermission} {
		if !e.may(ctx, run.StartedBy, run.ProjectID, p) {
			return p, false
		}
	}
	return Permission{}, true
}

func ordinal(n int) string {
	switch n {
	case 1:
		return "first"
	case 2:
		return "second"
	case 3:
		return "third"
	case 4:
		return "fourth"
	}
	return fmt.Sprintf("%dth", n)
}

// beginExecution stores the next execution of step, in branch, with its
// session id already chosen, before any session exists: a restart that finds
// the row awaits that session (or starts it, if the crash came first) instead
// of starting a second one.
func (e *WorkflowEngine) beginExecution(ctx context.Context, run pgtype.UUID, seq int32, step *RunSnapshotStep, branch string) (sqlc.WorkflowRunStep, error) {
	execID, err := newUUID()
	if err != nil {
		return sqlc.WorkflowRunStep{}, err
	}
	sessionID, err := newUUID()
	if err != nil {
		return sqlc.WorkflowRunStep{}, err
	}
	var stepID pgtype.UUID
	if err := stepID.Scan(step.ID); err != nil {
		return sqlc.WorkflowRunStep{}, stepFailure{fmt.Sprintf("step %q has no valid id in the snapshot", step.Name)}
	}
	row, err := e.q.InsertWorkflowRunStep(ctx, sqlc.InsertWorkflowRunStepParams{
		ID: execID, RunID: run, Seq: seq, StepID: stepID, StepName: step.Name, SessionID: sessionID, Branch: branch, StepKind: kindPrompt,
	})
	if err != nil {
		return sqlc.WorkflowRunStep{}, e.insertLost(ctx, run, err, "store the step")
	}
	return row, nil
}

// insertLost is the error of an insert that stored no row: the run ended (a
// cancel), or the seq was taken by another engine walking the run, which makes
// this one rebuild from the rows (errSeqLost).
func (e *WorkflowEngine) insertLost(ctx context.Context, run pgtype.UUID, err error, what string) error {
	if !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%s: %w", what, err)
	}
	if r, gerr := e.q.GetWorkflowRunForEngine(ctx, run); gerr == nil && (r.Status == RunPending || r.Status == RunRunning || r.Status == RunWaiting) {
		return errSeqLost
	}
	return errRunClosed
}

// runStep runs one execution to its end: starts (or finds) its session, waits
// for the answer, picks the answer and stores the result. It returns the
// chosen answer's id, the zero value for Any. It updates exec's answer and
// output so the caller sees what was stored.
func (e *WorkflowEngine) runStep(ctx context.Context, run sqlc.WorkflowRun, snap WorkflowRunSnapshot, inputs map[string]string, step *RunSnapshotStep, exec *sqlc.WorkflowRunStep, execs []sqlc.WorkflowRunStep, sc templateScope) (pgtype.UUID, error) {
	fail := func(reason string) (pgtype.UUID, error) {
		if ctx.Err() != nil {
			return pgtype.UUID{}, ctx.Err()
		}
		if n, err := e.q.FinishWorkflowRunStep(context.WithoutCancel(ctx), sqlc.FinishWorkflowRunStepParams{ID: exec.ID, Status: RunFailed, Error: reason}); err != nil {
			return pgtype.UUID{}, fmt.Errorf("record the failed step: %w", err)
		} else if n == 0 {
			return pgtype.UUID{}, errRunClosed
		}
		return pgtype.UUID{}, stepFailure{fmt.Sprintf("step %q failed: %s", step.Name, reason)}
	}
	schema, err := stepSchema(step)
	if err != nil {
		return fail(err.Error())
	}
	// Only the executions before this one: a loop sees its earlier rounds.
	prior := execs
	if len(prior) > 0 && prior[len(prior)-1].ID == exec.ID {
		prior = prior[:len(prior)-1]
	}
	launch := StepLaunch{
		SessionID: exec.SessionID, Project: run.ProjectID, StartedBy: run.StartedBy,
		Title:   snap.Name + ": " + step.Name,
		Profile: step.Profile, Skill: step.Skill,
		Resources: runtime.Resources{MemoryLimit: step.MemoryLimit, MemoryRequest: step.MemoryRequest, CPULimit: step.CPULimit},
		Prompt:    buildStepPromptIn(step, inputs, declaredInputs(snap), prior, sc), Schema: schema,
		Notices:        withBranch(stepStartNotices(snap, inputs, step, exec.Seq == 0), exec.Branch),
		PermissionMode: run.PermissionMode.String,
	}
	if err := e.steps.StartStep(ctx, launch); err != nil {
		return fail("could not start its session: " + err.Error())
	}
	res, err := e.steps.AwaitStep(ctx, exec.SessionID)
	if err != nil {
		if ctx.Err() != nil {
			return pgtype.UUID{}, ctx.Err()
		}
		return fail("waiting for its session failed: " + err.Error())
	}
	if !res.Succeeded {
		msg := strings.TrimSpace(res.Error)
		if msg == "" {
			msg = "its session ended without an answer"
		}
		return fail(msg)
	}
	output := res.Output
	if len(bytes.TrimSpace(output)) == 0 {
		output = replyObject(res.Reply)
	}
	// The answer is read first: when fields belong to answers (IMM-3195), it
	// picks the outcome whose fields the reply must have.
	answerID, label := chooseAnswer(step, output)
	if len(step.OutputFields) > 0 {
		// The reply is checked here, whatever the schema asked: a missing or
		// mistyped field fails the step, and what was not declared (or belongs
		// to an answer not chosen) is dropped.
		cleaned, err := validateOutcome(step.OutputFields, uuidString(answerID), output)
		if err != nil {
			return fail("its output is not what the step declares: " + err.Error())
		}
		output = cleaned
	}
	if len(output) > 0 {
		size, err := e.q.WorkflowOutputSize(ctx, output)
		if err != nil {
			return fail("its output is not valid JSON: " + err.Error())
		}
		if size > maxStepOutputBytes {
			return fail(fmt.Sprintf("its structured output is %d bytes, over the %d byte limit", size, maxStepOutputBytes))
		}
	}
	if n, err := e.q.FinishWorkflowRunStep(context.WithoutCancel(ctx), sqlc.FinishWorkflowRunStepParams{
		ID: exec.ID, Status: RunFinished, AnswerID: answerID, Answer: label, Output: output,
	}); err != nil {
		return pgtype.UUID{}, fmt.Errorf("record the step's answer: %w", err)
	} else if n == 0 {
		return pgtype.UUID{}, errRunClosed
	}
	exec.Answer, exec.Output = label, output
	return answerID, nil
}

func declaredInputs(s WorkflowRunSnapshot) []WorkflowDeclaredInput { return s.Inputs }

// replyObject is the reply text as a JSON object when it is one, for a
// harness that answered in text rather than through structured output.
func replyObject(reply string) json.RawMessage {
	t := strings.TrimSpace(reply)
	if !strings.HasPrefix(t, "{") {
		return nil
	}
	var m map[string]json.RawMessage
	if json.Unmarshal([]byte(t), &m) != nil {
		return nil
	}
	return json.RawMessage(t)
}

// chooseAnswer reads the answer a step named from its output. A missing,
// unknown or non-string answer is Any (zero id), and so is the literal Any.
func chooseAnswer(step *RunSnapshotStep, output json.RawMessage) (pgtype.UUID, string) {
	var o struct {
		Answer json.RawMessage `json:"answer"`
	}
	var name string
	if len(output) == 0 || json.Unmarshal(output, &o) != nil || json.Unmarshal(o.Answer, &name) != nil {
		return pgtype.UUID{}, anyAnswer
	}
	name = strings.TrimSpace(name)
	pick := -1
	for i, a := range step.Answers {
		if a.Label == name {
			pick = i
			break
		}
		if pick < 0 && strings.EqualFold(a.Label, name) {
			pick = i
		}
	}
	if pick < 0 {
		return pgtype.UUID{}, anyAnswer
	}
	var id pgtype.UUID
	if err := id.Scan(step.Answers[pick].ID); err != nil {
		return pgtype.UUID{}, anyAnswer
	}
	return id, step.Answers[pick].Label
}

// stepSchema is the JSON Schema of a step's reply: an object whose answer is
// one of the declared labels or Any.
func stepSchema(step *RunSnapshotStep) (json.RawMessage, error) {
	labels := make([]string, 0, len(step.Answers)+1)
	for _, a := range step.Answers {
		labels = append(labels, a.Label)
	}
	labels = append(labels, anyAnswer)
	answer := map[string]any{"enum": labels, "description": "Which output of this step applies."}
	if len(step.OutputFields) > 0 {
		// Declared fields (IMM-3176): the output is required and has exactly
		// them, or, when fields belong to answers, exactly those of one outcome
		// (IMM-3195).
		output := declaredOutputSchema(step.OutputFields)
		if hasAnswerFields(step.OutputFields) {
			output = outcomesOutputSchema(step.OutputFields, step.Answers)
		}
		return json.Marshal(map[string]any{
			"type":       "object",
			"properties": map[string]any{"answer": answer, "output": output},
			"required":   []string{"answer", "output"},
		})
	}
	return json.Marshal(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"answer": answer,
			"output": map[string]any{"type": "object", "description": "Anything the next steps should know."},
		},
		"required": []string{"answer"},
	})
}

var placeholder = regexp.MustCompile(`\{\{\s*([a-z][a-z0-9_]*)\s*\}\}`)

// promptPlaceholder is a placeholder of a prompt: an input or variable name (IMM-3233), or a path into
// an earlier step's stored output, {{steps.<step>.output.<field>}} (IMM-3178),
// or in a for-each body a path into the item, {{item.<path>}} (IMM-3221).
var promptPlaceholder = regexp.MustCompile(`\{\{\s*([a-z][a-z0-9_]*|steps\.[A-Za-z0-9_.-]+|item\.[A-Za-z0-9_.-]+)\s*\}\}`)

// maxPromptStepValue caps one {{steps...}} value written into a prompt, so an
// earlier step's long output cannot swamp the prompt.
const maxPromptStepValue = 8 * 1024

// capPromptValue cuts v to maxPromptStepValue bytes (on a rune boundary) and marks the cut.
func capPromptValue(v string) string {
	if len(v) <= maxPromptStepValue {
		return v
	}
	cut := maxPromptStepValue
	for cut > 0 && !utf8.RuneStart(v[cut]) {
		cut--
	}
	return v[:cut] + " [truncated]"
}

// substitute replaces each {{name}} of a declared input with its value, the
// empty string when the run was not given one. In one pass, so a value that
// itself contains a placeholder is not expanded. A name that is not declared
// is left as written. A {{steps.<step>.<path>}} is read from steps (the latest
// finished execution the step can see, ADR 0005 5.6) by the template resolver
// and is the empty string when it leads nowhere, as a gate's message does.
//
// In a for-each body (sc.HasItem, IMM-3221) {{item}}, {{item.<path>}} and
// {{item_index}} are the item, written as a template writes it and cut as a
// step value is; there the item wins over an input of the same name. Outside a
// body they are left to the input rules ({{item.<path>}} as written).
//
// A name that is not a declared input but is a variable in scope (IMM-3233)
// is the variable's value, written as a template writes it and cut as a step
// value is, and empty before its step has run. A declared input wins.
func substitute(prompt string, declared []WorkflowDeclaredInput, values map[string]string, sc templateScope) string {
	known := make(map[string]bool, len(declared))
	for _, d := range declared {
		known[d.Name] = true
	}
	return promptPlaceholder.ReplaceAllStringFunc(prompt, func(m string) string {
		name := promptPlaceholder.FindStringSubmatch(m)[1]
		if name == "item" || name == "item_index" || strings.HasPrefix(name, "item.") {
			if ref, err := parseExpression(name); err == nil && sc.HasItem {
				return capPromptValue(renderValue(sc.resolveRef(*ref)))
			}
			if strings.HasPrefix(name, "item.") {
				return m
			}
		}
		if strings.HasPrefix(name, "steps.") {
			ref, err := parseListPath(name)
			if err != nil {
				return m
			}
			return capPromptValue(renderValue(sc.resolveRef(ref)))
		}
		if !known[name] {
			if sc.Vars != nil {
				if v, ok, isVar := sc.Vars(name); isVar {
					return capPromptValue(renderValue(v, ok))
				}
			}
			return m
		}
		return values[name]
	})
}

// buildStepPrompt is the message of a step's session: its prompt with the
// inputs in, the structured outputs of the executions before it (never their
// logs), and how to finish.
func buildStepPrompt(step *RunSnapshotStep, values map[string]string, declared []WorkflowDeclaredInput, prior []sqlc.WorkflowRunStep, steps func(slug string) (json.RawMessage, bool)) string {
	return buildStepPromptIn(step, values, declared, prior, templateScope{Steps: steps})
}

// buildStepPromptIn is buildStepPrompt with the whole template scope, so a
// for-each body's prompt reads its item (IMM-3221). sc.Inputs is not used:
// inputs come from values and declared, as before.
func buildStepPromptIn(step *RunSnapshotStep, values map[string]string, declared []WorkflowDeclaredInput, prior []sqlc.WorkflowRunStep, sc templateScope) string {
	var b strings.Builder
	if step.Skill != "" {
		fmt.Fprintf(&b, "Use the %q skill for this step.\n\n", step.Skill)
	}
	b.WriteString(substitute(step.Prompt, declared, values, sc))
	if len(prior) > 0 {
		b.WriteString("\n\n## Earlier steps of this workflow\n")
		// Newest first against a total budget, so the oldest are dropped
		// (with a marker) when the context would be too large.
		var parts []string
		used, dropped := 0, 0
		for i := len(prior) - 1; i >= 0; i-- {
			x := prior[i]
			var p strings.Builder
			fmt.Fprintf(&p, "\n### %s (answered: %s)\n", x.StepName, x.Answer)
			if len(x.Output) > 0 {
				fence := fenceFor(string(x.Output))
				p.WriteString(fence + "json\n" + string(x.Output) + "\n" + fence + "\n")
			} else {
				p.WriteString("It gave no structured output.\n")
			}
			if used+p.Len() > maxPriorContextBytes && len(parts) > 0 {
				dropped = i + 1
				break
			}
			used += p.Len()
			parts = append(parts, p.String())
		}
		if dropped > 0 {
			fmt.Fprintf(&b, "\n(The %d oldest executions are left out to keep this short.)\n", dropped)
		}
		for i := len(parts) - 1; i >= 0; i-- {
			b.WriteString(parts[i])
		}
	}
	b.WriteString("\n\n## How to finish this step\n")
	if len(step.OutputFields) > 0 {
		b.WriteString("Finish with a JSON object whose \"answer\" names exactly one of these outputs, and whose \"output\" object has exactly the fields listed below:\n")
	} else {
		b.WriteString("Finish with a JSON object whose \"answer\" names exactly one of these outputs, and whose optional \"output\" object carries what the next steps need:\n")
	}
	for _, a := range step.Answers {
		if a.Condition != "" {
			fmt.Fprintf(&b, "- %q: %s\n", a.Label, a.Condition)
		} else {
			fmt.Fprintf(&b, "- %q\n", a.Label)
		}
	}
	fmt.Fprintf(&b, "- %q: none of the above applies\n", anyAnswer)
	if len(step.OutputFields) > 0 {
		labels := map[string]string{}
		for _, a := range step.Answers {
			labels[a.ID] = a.Label
		}
		if hasAnswerFields(step.OutputFields) {
			// IMM-3195: a field marked with an answer is for that outcome only.
			b.WriteString("\nThe \"output\" object must have every one of these fields that applies to the answer you name, and no others: a field marked \"only when the answer is ...\" belongs to that answer alone. An empty string or an empty list is fine when there is nothing to say:\n")
		} else {
			b.WriteString("\nThe \"output\" object must have every one of these fields, and no others. An empty string or an empty list is fine when there is nothing to say:\n")
		}
		for _, f := range step.OutputFields {
			only := ""
			if f.AnswerID != "" {
				only = fmt.Sprintf(" (only when the answer is %q)", labels[f.AnswerID])
			}
			fmt.Fprintf(&b, "- %q (%s)%s: %s\n", f.Name, typeName(f.Type, f.List), only, fieldHint(f.Label, f.Description))
			for _, sf := range f.Fields {
				has := "it has"
				if f.List {
					has = "each item has"
				}
				fmt.Fprintf(&b, "  - %s %q (%s): %s\n", has, sf.Name, typeName(sf.Type, sf.List), fieldHint(sf.Label, sf.Description))
			}
		}
	}
	return b.String()
}

// fenceFor is a code fence longer than any run of backticks in content.
func fenceFor(content string) string {
	longest, run := 0, 0
	for _, r := range content {
		if r == '`' {
			run++
			if run > longest {
				longest = run
			}
		} else {
			run = 0
		}
	}
	if longest < 3 {
		longest = 2
	}
	return strings.Repeat("`", longest+1)
}
