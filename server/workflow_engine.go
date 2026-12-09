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
	FinishWorkflowRunStep(ctx context.Context, arg sqlc.FinishWorkflowRunStepParams) (int64, error)
	WorkflowOutputSize(ctx context.Context, output []byte) (int32, error)
}

// WorkflowEngine runs workflow runs.
type WorkflowEngine struct {
	q     engineStore
	steps StepSessions
	may   PermissionCheck
	log   *zap.Logger

	mu     sync.Mutex
	base   context.Context
	active map[pgtype.UUID]context.CancelCauseFunc
	// noticed holds the runs whose end notice this process has claimed, so a
	// run gets one end notice however execute and Cancel race. The API writes
	// the cancelled row before it calls Cancel, so the row cannot say who owns
	// the notice. In memory: one replica works a run (see Start).
	noticed map[pgtype.UUID]struct{}
	wg      sync.WaitGroup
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
		}()
		e.execute(ctx, run)
	}()
	return nil
}

// Cancel implements WorkflowRunner: the current step's session is stopped and
// the run is marked cancelled. A run this server is not working on is cleaned
// up in place.
func (e *WorkflowEngine) Cancel(_ context.Context, run pgtype.UUID) error {
	e.mu.Lock()
	cancel, ok := e.active[run]
	e.mu.Unlock()
	if ok {
		cancel(errRunCancelled)
		return nil
	}
	e.cancelled(run)
	return nil
}

// cancelled marks the run and its open executions cancelled, and stops the
// session of the last execution, whichever status the API already gave it.
func (e *WorkflowEngine) cancelled(run pgtype.UUID) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(e.baseCtx()), 30*time.Second)
	defer cancel()
	if _, err := e.q.CancelWorkflowRunByEngine(ctx, run); err != nil {
		e.log.Warn("workflow run: mark cancelled failed", zap.String("run", uuidString(run)), zap.Error(err))
	}
	execs, err := e.q.ListWorkflowRunStepsForEngine(ctx, run)
	if err != nil {
		e.log.Warn("workflow run: read the steps to cancel failed", zap.String("run", uuidString(run)), zap.Error(err))
		return
	}
	if len(execs) > 0 {
		if last := execs[len(execs)-1]; last.SessionID.Valid {
			if err := e.steps.StopStep(ctx, last.SessionID); err != nil {
				e.log.Warn("workflow run: stop the step's session failed", zap.String("run", uuidString(run)), zap.Error(err))
			}
		}
	}
	e.runEndNotice(ctx, run, RunCancelled, "cancelled")
	if err := e.q.CancelOpenWorkflowRunSteps(ctx, run); err != nil {
		e.log.Warn("workflow run: cancel the open steps failed", zap.String("run", uuidString(run)), zap.Error(err))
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
	status, reason := RunFinished, ""
	if err != nil {
		status = RunFailed
		var f stepFailure
		if errors.As(err, &f) {
			reason = f.reason
		} else {
			e.log.Error("workflow run: the engine could not continue", zap.String("run", uuidString(id)), zap.Error(err))
			reason = "the engine could not continue: " + err.Error()
		}
	}
	// Detached: a failure to record the end must not depend on a context that
	// may have just ended.
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	n, err := e.q.FinishWorkflowRun(wctx, sqlc.FinishWorkflowRunParams{ID: id, Status: status, Error: reason})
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

// walk runs the steps. It returns nil when the run reaches its end (finished)
// and an error otherwise: a stepFailure for an expected reason.
func (e *WorkflowEngine) walk(ctx context.Context, id pgtype.UUID) error {
	run, err := e.q.GetWorkflowRunForEngine(ctx, id)
	if err != nil {
		return fmt.Errorf("read the run: %w", err)
	}
	if run.Status != RunPending && run.Status != RunRunning {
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
	stepOf := func(stepID string) *RunSnapshotStep {
		for i := range snap.Steps {
			if snap.Steps[i].ID == stepID {
				return &snap.Steps[i]
			}
		}
		return nil
	}

	// Where the run is: the first step; or the execution a restart interrupted;
	// or the step after the last finished one (a restart between two steps).
	cur := &snap.Steps[0]
	var inFlight *sqlc.WorkflowRunStep
	if len(execs) > 0 {
		last := execs[len(execs)-1]
		step := stepOf(uuidString(last.StepID))
		if step == nil {
			return stepFailure{fmt.Sprintf("step %q is not in the run's snapshot", last.StepName)}
		}
		switch last.Status {
		case RunRunning, RunPending:
			cur, inFlight = step, &execs[len(execs)-1]
		case RunFinished:
			to := nextStepID(snap, step.ID, uuidString(last.AnswerID))
			if to == "" {
				return nil
			}
			if cur = stepOf(to); cur == nil {
				return stepFailure{"a link leads to a step that is not in the run's snapshot"}
			}
		default:
			return stepFailure{fmt.Sprintf("step %q ended %s: %s", last.StepName, last.Status, last.Error)}
		}
	}

	for {
		var exec sqlc.WorkflowRunStep
		if inFlight != nil {
			exec, inFlight = *inFlight, nil
		} else {
			seen := 0
			for _, x := range execs {
				if uuidString(x.StepID) == cur.ID {
					seen++
				}
			}
			if seen >= maxStepExecutions {
				return stepFailure{fmt.Sprintf("step %q would run a %s time: a step may run %d times in a run, so the run stops here (a loop that never ends)", cur.Name, ordinal(seen+1), maxStepExecutions)}
			}
			if missing, ok := e.missingPermission(ctx, run); !ok {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return stepFailure{fmt.Sprintf("the person who started the run no longer holds %s in the project, so step %q was not started", missing, cur.Name)}
			}
			exec, err = e.beginExecution(ctx, id, len(execs), cur)
			if err != nil {
				return err
			}
			execs = append(execs, exec)
		}
		answerID, err := e.runStep(ctx, run, snap, inputs, cur, &exec, execs)
		if err != nil {
			return err
		}
		execs[len(execs)-1].Status = RunFinished
		execs[len(execs)-1].AnswerID = answerID
		execs[len(execs)-1].Output = exec.Output
		execs[len(execs)-1].Answer = exec.Answer
		to := nextStepID(snap, cur.ID, uuidString(answerID))
		next := stepOf(to)
		e.notice(ctx, exec.SessionID, stepAnsweredNotice(snap, cur, exec.Answer, next))
		if to == "" {
			return nil
		}
		if cur = next; cur == nil {
			return stepFailure{"a link leads to a step that is not in the run's snapshot"}
		}
	}
}

// notice stores n in the step's session when the session layer can. It never
// takes ctx's cancellation: a notice about a stop or an end is stored while
// ctx is being cancelled.
func (e *WorkflowEngine) notice(ctx context.Context, session pgtype.UUID, n SessionNotice) {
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
	if len(execs) == 0 || !execs[len(execs)-1].SessionID.Valid {
		return
	}
	var name string
	if r, err := e.q.GetWorkflowRunForEngine(ctx, run); err == nil {
		var snap WorkflowRunSnapshot
		if json.Unmarshal(r.Snapshot, &snap) == nil {
			name = snap.Name
		}
	}
	e.notice(ctx, execs[len(execs)-1].SessionID, runFinishedNotice(name, status, reason, len(execs)))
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

// beginExecution stores the next execution of step with its session id
// already chosen, before any session exists: a restart that finds the row
// awaits that session (or starts it, if the crash came first) instead of
// starting a second one.
func (e *WorkflowEngine) beginExecution(ctx context.Context, run pgtype.UUID, seq int, step *RunSnapshotStep) (sqlc.WorkflowRunStep, error) {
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
		ID: execID, RunID: run, Seq: int32(seq), StepID: stepID, StepName: step.Name, SessionID: sessionID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		// The run ended (a cancel) or another worker took this seq.
		return sqlc.WorkflowRunStep{}, errRunClosed
	}
	if err != nil {
		return sqlc.WorkflowRunStep{}, fmt.Errorf("store the step: %w", err)
	}
	return row, nil
}

// runStep runs one execution to its end: starts (or finds) its session, waits
// for the answer, picks the answer and stores the result. It returns the
// chosen answer's id, the zero value for Any. It updates exec's answer and
// output so the caller sees what was stored.
func (e *WorkflowEngine) runStep(ctx context.Context, run sqlc.WorkflowRun, snap WorkflowRunSnapshot, inputs map[string]string, step *RunSnapshotStep, exec *sqlc.WorkflowRunStep, execs []sqlc.WorkflowRunStep) (pgtype.UUID, error) {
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
		Prompt:    buildStepPrompt(step, inputs, declaredInputs(snap), prior), Schema: schema,
		Notices: stepStartNotices(snap, inputs, step, exec.Seq == 0),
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
	if len(step.OutputFields) > 0 {
		// The reply is checked here, whatever the schema asked: a missing or
		// mistyped field fails the step, and what was not declared is dropped.
		cleaned, err := validateOutput(step.OutputFields, output)
		if err != nil {
			return fail("its output is not what the step declares: " + err.Error())
		}
		output = cleaned
	}
	answerID, label := chooseAnswer(step, output)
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

// nextStepID follows the link of the answer chosen (answerID empty is Any):
// the answer's own link wins, then the step's Any link, then the run ends. ""
// is the end, whether it is an explicit End link or none at all.
func nextStepID(snap WorkflowRunSnapshot, stepID, answerID string) string {
	if answerID != "" {
		for _, l := range snap.Links {
			if l.FromStepID == stepID && l.AnswerID == answerID {
				return l.ToStepID
			}
		}
	}
	for _, l := range snap.Links {
		if l.FromStepID == stepID && l.AnswerID == "" {
			return l.ToStepID
		}
	}
	return ""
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
		// Declared fields (IMM-3176): the output is required and has exactly them.
		return json.Marshal(map[string]any{
			"type":       "object",
			"properties": map[string]any{"answer": answer, "output": declaredOutputSchema(step.OutputFields)},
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

// substitute replaces each {{name}} of a declared input with its value, the
// empty string when the run was not given one. In one pass, so a value that
// itself contains a placeholder is not expanded. A name that is not declared
// is left as written.
func substitute(prompt string, declared []WorkflowDeclaredInput, values map[string]string) string {
	known := make(map[string]bool, len(declared))
	for _, d := range declared {
		known[d.Name] = true
	}
	return placeholder.ReplaceAllStringFunc(prompt, func(m string) string {
		name := placeholder.FindStringSubmatch(m)[1]
		if !known[name] {
			return m
		}
		return values[name]
	})
}

// buildStepPrompt is the message of a step's session: its prompt with the
// inputs in, the structured outputs of the executions before it (never their
// logs), and how to finish.
func buildStepPrompt(step *RunSnapshotStep, values map[string]string, declared []WorkflowDeclaredInput, prior []sqlc.WorkflowRunStep) string {
	var b strings.Builder
	if step.Skill != "" {
		fmt.Fprintf(&b, "Use the %q skill for this step.\n\n", step.Skill)
	}
	b.WriteString(substitute(step.Prompt, declared, values))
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
		b.WriteString("\nThe \"output\" object must have every one of these fields, and no others. An empty string or an empty list is fine when there is nothing to say:\n")
		for _, f := range step.OutputFields {
			fmt.Fprintf(&b, "- %q (%s): %s\n", f.Name, typeName(f.Type), fieldHint(f.Label, f.Description))
			for _, sf := range f.Fields {
				fmt.Fprintf(&b, "  - each item has %q (%s): %s\n", sf.Name, typeName(sf.Type), fieldHint(sf.Label, sf.Description))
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
