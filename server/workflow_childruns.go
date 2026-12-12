package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Child runs: the sub-workflow step (IMM-3166, ADR 0005 sections 5.3, 5.4, 5.5, 6.3,
// 6.4, 6.5 and 7).
//
// A sub-workflow step starts a child run of the workflow it calls: an ordinary
// workflow_runs row in the same project, started by the root run's starter, with
// the callee's definition copied from the TOP run's called map (D6), never from
// the live tables. The step waits for it and takes its final answer and output
// as its own. The child is walked by a goroutine of its own, so a parent only
// ever waits: it holds no session slot while it does.
//
// The step's execution is a row of its own (step_kind sub_workflow, no session)
// that stays running while the child runs, so a restart rebuilds "the step is in
// flight" from the rows like any other step, and the child is found again by the
// (parent_step_execution_id, item_index) the table keeps unique.

const (
	// maxRunDepth is how deep runs nest: a top run is depth 0, a child of it 1,
	// and a sub-workflow step in a run at depth 5 fails its branch (6.5).
	maxRunDepth = 5
	// maxTreeChildren is how many child runs one run tree may start, at every
	// depth (D14).
	maxTreeChildren = 200
	// childPollInterval is how often a parent looks for its child's end when no
	// signal came: another server may have ended it (5.3).
	childPollInterval = 15 * time.Second
)

// treeState is what the engine shares between the runs of one process: the
// prompt sessions running in each run tree (an in-memory semaphore keyed by the
// top run, one replica as today) and the signal sent when a run ends or a slot
// frees, which wakes the walks that wait for either. The zero value is ready.
type treeState struct {
	mu       sync.Mutex
	sessions map[pgtype.UUID]int
	changed  chan struct{}
}

// signal is a channel closed the next time something changes. Take it before
// looking at the state, so a change after the look is not missed.
func (t *treeState) signal() <-chan struct{} {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.changed == nil {
		t.changed = make(chan struct{})
	}
	return t.changed
}

// wake tells every waiter that something changed.
func (t *treeState) wake() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.changed != nil {
		close(t.changed)
	}
	t.changed = make(chan struct{})
}

// acquire takes one session slot of the tree when fewer than limit are taken.
func (t *treeState) acquire(root pgtype.UUID, limit int) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sessions[root] >= limit {
		return false
	}
	t.take(root)
	return true
}

// force takes a slot without the limit: a step already in flight before a
// restart is awaited whatever the cap says.
func (t *treeState) force(root pgtype.UUID) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.take(root)
}

func (t *treeState) take(root pgtype.UUID) {
	if t.sessions == nil {
		t.sessions = map[pgtype.UUID]int{}
	}
	t.sessions[root]++
}

// release gives a slot back and wakes the walks that wait for one.
func (t *treeState) release(root pgtype.UUID) {
	t.mu.Lock()
	if t.sessions[root] <= 1 {
		delete(t.sessions, root)
	} else {
		t.sessions[root]--
	}
	t.mu.Unlock()
	t.wake()
}

// held is how many session slots the tree holds, for tests.
func (t *treeState) held(root pgtype.UUID) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.sessions[root]
}

// needsSession is whether a step of this kind runs a session of its own, and so
// holds a slot of the tree's session cap while it does.
func needsSession(kind string) bool { return kind == "" || kind == kindPrompt }

// treeRoot is the top run of the run's tree: itself when it is the top run.
func (w *runWalk) treeRoot() pgtype.UUID {
	if w.run.RootRunID.Valid {
		return w.run.RootRunID
	}
	return w.run.ID
}

// calledMap is the workflows the run tree can call, from the TOP run's snapshot
// (D6, 5.4): a child run holds its own workflow only, and a grandchild resolves
// its calls through the same frozen set.
func (w *runWalk) calledMap(ctx context.Context) (map[string]WorkflowRunSnapshot, error) {
	if !w.run.RootRunID.Valid {
		return w.snap.Called, nil
	}
	// Read once per walk: the top run's snapshot is frozen (D6).
	if w.calledRead {
		return w.called, nil
	}
	root, err := w.e.q.GetWorkflowRunForEngine(ctx, w.run.RootRunID)
	if err != nil {
		return nil, fmt.Errorf("read the top run of the tree: %w", err)
	}
	var top WorkflowRunSnapshot
	if err := json.Unmarshal(root.Snapshot, &top); err != nil {
		return nil, stepFailure{"the top run's snapshot could not be read: " + err.Error()}
	}
	w.called, w.calledRead = top.Called, true
	return top.Called, nil
}

// subSpec is what a sub-workflow step starts: the callee as it was when the top
// run began, and the inputs its map gives it. A for-each body's item (IMM-3220)
// is a spec too: the body as callee, under the run's own workflow.
type subSpec struct {
	calleeID string
	callee   WorkflowRunSnapshot
	inputs   map[string]string
	// name is the child's workflow_name when it is not the callee's: a body
	// item's is "<run's name> › <for-each name>" (IMM-3220).
	name string
	// item is the item a body's child runs for, stored as workflow_runs.item.
	item json.RawMessage
}

// stepOutputs is the scope's view of the executions b can see (5.6): the stored
// output of the latest finished one of the step with that slug. An execution
// that stored none still answers, so {{steps.x.answer}} works.
//
// In a for-each body's item run (IMM-3221, ADR 0006 section 3.4) a slug that
// names none of the run's own steps is then read from the frozen outer scope.
// A slug the body's own steps carry reads the body's executions only, even
// before that step has run, as the graph check resolves names (IMM-3218: an
// inner name hides an outer one).
func (w *runWalk) stepOutputs(b *runBranch) func(string) (json.RawMessage, bool) {
	own := latestStepOutput(w.visible(b))
	if w.outer == nil {
		return own
	}
	return func(slug string) (json.RawMessage, bool) {
		if v, ok := own(slug); ok || w.own[slug] {
			return v, ok
		}
		v, ok := w.outer[slug]
		return v, ok
	}
}

// scopeOf is what a template of b's step is resolved against: the run's
// inputs, the steps b can see (stepOutputs), the variables (IMM-3233) and, in a
// body's item run, the item (IMM-3221). Inside a body the item hides an input
// named item.
func (w *runWalk) scopeOf(b *runBranch) templateScope {
	return templateScope{Inputs: w.inputs, Steps: w.stepOutputs(b), Vars: w.variables(b), HasItem: w.hasItem, Item: w.item, ItemIndex: w.itemIndex}
}

// latestStepOutput reads the stored output of the latest finished execution of
// the step with that slug among execs. An execution that stored none still
// answers with {"answer": ...}. Gates, child-run mappings and prompts share it.
func latestStepOutput(execs []sqlc.WorkflowRunStep) func(string) (json.RawMessage, bool) {
	return func(slug string) (json.RawMessage, bool) {
		for i := len(execs) - 1; i >= 0; i-- {
			x := execs[i]
			if x.Status != RunFinished || stepSlugOf(x.StepName) != slug {
				continue
			}
			if len(x.Output) > 0 {
				return json.RawMessage(x.Output), true
			}
			out, _ := json.Marshal(map[string]string{"answer": x.Answer})
			return out, true
		}
		return nil, false
	}
}

// subSpecOf resolves the step: the callee from the called map, the depth, and
// every input of its map rendered with the shared resolver (6.1). A reason is
// worded for the person who reads the run.
func (w *runWalk) subSpecOf(ctx context.Context, b *runBranch) (subSpec, string, error) {
	step := b.step
	called, err := w.calledMap(ctx)
	if err != nil {
		return subSpec{}, "", err
	}
	callee, ok := called[step.CallWorkflowID]
	if step.CallWorkflowID == "" || !ok {
		return subSpec{}, fmt.Sprintf("step %q calls a workflow that is not in the run's snapshot", step.Name), nil
	}
	if int(w.run.Depth) >= maxRunDepth {
		return subSpec{}, fmt.Sprintf("workflow %q would run %d levels deep; runs nest at most %d deep", callee.Name, w.run.Depth+1, maxRunDepth), nil
	}
	// A step name two steps share as a slug is ambiguous (6.1): referring to it fails the step.
	slugs := map[string]int{}
	for i := range w.snap.Steps {
		slugs[stepSlugOf(w.snap.Steps[i].Name)]++
	}
	keys := make([]string, 0, len(step.InputMap))
	for k := range step.InputMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		refs, err := templateRefs(step.InputMap[k])
		if err != nil {
			return subSpec{}, fmt.Sprintf("the mapping of input %q is not a valid template: %s", k, err), nil
		}
		for _, r := range refs {
			if r.Kind == refStep && slugs[r.Name] > 1 {
				return subSpec{}, fmt.Sprintf("the mapping of input %q refers to steps.%s, but more than one step has that name as a path", k, r.Name), nil
			}
		}
	}
	sc := w.scopeOf(b)
	given := make(map[string]string, len(step.InputMap))
	for _, k := range keys {
		v, err := renderTemplate(step.InputMap[k], sc)
		if err != nil {
			return subSpec{}, fmt.Sprintf("the mapping of input %q failed: %s", k, err), nil
		}
		given[k] = v
	}
	// The values go through the start route's rules for the child.
	inputs, err := cleanRunInputs(callee.Inputs, given)
	if err != nil {
		return subSpec{}, fmt.Sprintf("the inputs for workflow %q are not accepted: %s", callee.Name, err), nil
	}
	return subSpec{calleeID: step.CallWorkflowID, callee: callee, inputs: inputs}, "", nil
}

// beginSubWorkflow starts the sub-workflow step a ready branch is at: it checks
// what can be checked before the step has a row (permission, depth, the tree's
// child cap, the mapping), writes a failed row if one fails, and otherwise
// stores the running execution and waits for the child on a helper goroutine.
func (w *runWalk) beginSubWorkflow(ctx context.Context, b *runBranch) error {
	e, step := w.e, b.step
	if missing, ok := e.missingPermission(ctx, w.run); !ok {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return w.failSubStep(ctx, b, fmt.Sprintf("the person who started the run no longer holds %s in the project, so step %q was not started", missing, step.Name))
	}
	spec, reason, err := w.subSpecOf(ctx, b)
	if err != nil {
		return err
	}
	if reason != "" {
		return w.failSubStep(ctx, b, reason)
	}
	limit := e.maxChildren
	if limit == 0 {
		limit = maxTreeChildren
	}
	if n, err := e.q.CountWorkflowRunTreeChildren(ctx, w.treeRoot()); err != nil {
		return fmt.Errorf("count the tree's child runs: %w", err)
	} else if int(n) >= limit {
		return w.failSubStep(ctx, b, treeCapReason(limit))
	}
	exec, err := e.beginSubExecution(ctx, w.run.ID, w.count, step, b.path)
	if err != nil {
		return err
	}
	w.count++
	b.state, b.exec = brRunning, &exec
	w.startSub(b, exec, spec, "")
	return nil
}

func treeCapReason(limit int) string {
	return fmt.Sprintf("this run has started %d workflows, the most one run may", limit)
}

// failSubStep records a sub-workflow step that failed before it started, and
// fails the branch with the same words a failed prompt step gives.
func (w *runWalk) failSubStep(ctx context.Context, b *runBranch, reason string) error {
	x, err := w.e.insertSettledKind(ctx, w, b.path, b.step, kindSubWorkflow, RunFailed, "", nil, reason)
	if err != nil {
		return err
	}
	b.execs = append(b.execs, x)
	w.failBranch(b, fmt.Sprintf("step %q failed: %s", b.step.Name, reason))
	return nil
}

// resumeSub awaits a sub-workflow step that was in flight when the engine
// stopped: its child is found by (execution, 0), or created if the crash came
// first, from the same snapshot and the same visible executions.
func (w *runWalk) resumeSub(ctx context.Context, b *runBranch) error {
	spec, reason, err := w.subSpecOf(ctx, b)
	if err != nil {
		return err
	}
	w.startSub(b, *b.exec, spec, reason)
	return nil
}

// startSub runs the wait on a helper goroutine, which reports back as a prompt
// step's helper does.
func (w *runWalk) startSub(b *runBranch, exec sqlc.WorkflowRunStep, spec subSpec, reason string) {
	step, e := b.step, w.e
	// Cancelled when a first join releases without b (IMM-3193).
	ctx, cancel := w.stepCtx(b)
	w.inflight++
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		defer cancel(nil)
		x := exec
		var answer pgtype.UUID
		var err error
		if reason != "" {
			err = e.failSubExecution(w.wctx, step, &x, reason)
		} else {
			answer, err = e.runSubWorkflow(ctx, w.run, w.treeRoot(), step, &x, spec)
		}
		w.cancelOrphans(ctx, x)
		select {
		case w.results <- stepOutcome{b: b, exec: x, answer: answer, err: err}:
		case <-w.wctx.Done():
		}
	}()
}

// beginSubExecution stores the running execution of a sub-workflow step: no
// session, so a restart finds the step by its row and the child by its id.
func (e *WorkflowEngine) beginSubExecution(ctx context.Context, run pgtype.UUID, seq int32, step *RunSnapshotStep, branch string) (sqlc.WorkflowRunStep, error) {
	return e.beginKindExecution(ctx, run, seq, step, branch, kindSubWorkflow, nil)
}

// beginKindExecution stores the running execution of a step with no session of
// its own (a sub-workflow or for-each step). scope is a body for-each's frozen
// outer scope (IMM-3221), nil otherwise.
func (e *WorkflowEngine) beginKindExecution(ctx context.Context, run pgtype.UUID, seq int32, step *RunSnapshotStep, branch, kind string, scope json.RawMessage) (sqlc.WorkflowRunStep, error) {
	execID, err := newUUID()
	if err != nil {
		return sqlc.WorkflowRunStep{}, err
	}
	stepID := stepUUID(step.ID)
	if !stepID.Valid {
		return sqlc.WorkflowRunStep{}, stepFailure{fmt.Sprintf("step %q has no valid id in the snapshot", step.Name)}
	}
	row, err := e.q.InsertWorkflowRunStep(ctx, sqlc.InsertWorkflowRunStepParams{
		ID: execID, RunID: run, Seq: seq, StepID: stepID, StepName: step.Name, Branch: branch, StepKind: kind, Scope: scope,
	})
	if err != nil {
		return sqlc.WorkflowRunStep{}, e.insertLost(ctx, run, err, "store the step")
	}
	return row, nil
}

// insertSettledKind stores an execution of the given kind that needs no wait,
// already ended, at the next seq (a sub-workflow step that failed to start).
func (e *WorkflowEngine) insertSettledKind(ctx context.Context, w *runWalk, branch string, step *RunSnapshotStep, kind, status, answer string, output json.RawMessage, errText string) (sqlc.WorkflowRunStep, error) {
	execID, err := newUUID()
	if err != nil {
		return sqlc.WorkflowRunStep{}, err
	}
	stepID := stepUUID(step.ID)
	if !stepID.Valid {
		return sqlc.WorkflowRunStep{}, stepFailure{fmt.Sprintf("step %q has no valid id in the snapshot", step.Name)}
	}
	row, err := e.q.InsertSettledWorkflowRunStep(ctx, sqlc.InsertSettledWorkflowRunStepParams{
		ID: execID, RunID: w.run.ID, Seq: w.count, StepID: stepID, StepName: step.Name, Status: status, Answer: answer,
		Output: output, Error: errText, Branch: branch, StepKind: kind,
	})
	if err != nil {
		return sqlc.WorkflowRunStep{}, e.insertLost(ctx, w.run.ID, err, "store the step")
	}
	w.count++
	return row, nil
}

// failSubExecution ends a running sub-workflow execution as failed and says why
// as the failure of its branch. It returns ctx's error when ctx ended first,
// which is a stop and not a failure.
func (e *WorkflowEngine) failSubExecution(ctx context.Context, step *RunSnapshotStep, exec *sqlc.WorkflowRunStep, reason string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if n, err := e.q.FinishWorkflowRunStep(context.WithoutCancel(ctx), sqlc.FinishWorkflowRunStepParams{ID: exec.ID, Status: RunFailed, Error: reason}); err != nil {
		return fmt.Errorf("record the failed step: %w", err)
	} else if n == 0 {
		return errRunClosed
	}
	return stepFailure{fmt.Sprintf("step %q failed: %s", step.Name, reason)}
}

// runSubWorkflow runs one execution of a sub-workflow step to its end: the child
// is created (once), started and awaited, and its final answer and output become
// the step's. It returns the chosen declared answer's id, the zero value for Any.
func (e *WorkflowEngine) runSubWorkflow(ctx context.Context, run sqlc.WorkflowRun, root pgtype.UUID, step *RunSnapshotStep, exec *sqlc.WorkflowRunStep, spec subSpec) (pgtype.UUID, error) {
	fail := func(reason string) (pgtype.UUID, error) {
		return pgtype.UUID{}, e.failSubExecution(ctx, step, exec, reason)
	}
	child, err := e.childRun(ctx, run, exec, spec)
	if err != nil {
		if ctx.Err() != nil {
			return pgtype.UUID{}, ctx.Err()
		}
		var f stepFailure
		if errors.As(err, &f) {
			return fail(f.reason)
		}
		return pgtype.UUID{}, err
	}
	// Idempotent: a child already being walked here is left alone.
	if err := e.Start(ctx, child.ID); err != nil && !errors.Is(err, errEngineNotStarted) {
		return pgtype.UUID{}, err
	}
	end, err := e.awaitRun(ctx, child.ID)
	if err != nil {
		if ctx.Err() != nil {
			return pgtype.UUID{}, ctx.Err()
		}
		return pgtype.UUID{}, err
	}
	name := spec.callee.Name
	switch end.Status {
	case RunFinished:
	case RunCancelled:
		return fail(fmt.Sprintf("workflow %q was cancelled (run %s)", name, uuidString(end.ID)))
	default:
		reason := strings.TrimSpace(end.Error)
		if reason == "" {
			reason = "it did not say why"
		}
		return fail(fmt.Sprintf("workflow %q failed (run %s): %s", name, uuidString(end.ID), reason))
	}
	output := e.subStepOutput(ctx, end)
	answerID, label := chooseAnswer(step, output)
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

// childRun is the child run of the step execution, created when it does not
// exist yet: from the callee's entry of the top run's called map, in the same
// project, as the root's starter. The insert is idempotent on (execution, 0), so
// a restart that comes back finds the child it made.
func (e *WorkflowEngine) childRun(ctx context.Context, run sqlc.WorkflowRun, exec *sqlc.WorkflowRunStep, spec subSpec) (sqlc.WorkflowRun, error) {
	return e.childRunAt(ctx, run, exec, spec, 0)
}

// childRunAt is childRun for the item at the index: 0 for a sub-workflow, the
// item's index for a for-each (IMM-3167).
func (e *WorkflowEngine) childRunAt(ctx context.Context, run sqlc.WorkflowRun, exec *sqlc.WorkflowRunStep, spec subSpec, at int32) (sqlc.WorkflowRun, error) {
	index := pgtype.Int4{Int32: at, Valid: true}
	if c, err := e.q.GetChildWorkflowRun(ctx, sqlc.GetChildWorkflowRunParams{ParentStepExecutionID: exec.ID, ItemIndex: index}); err == nil {
		return c, nil
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return sqlc.WorkflowRun{}, fmt.Errorf("look for the child run: %w", err)
	}
	snap, err := json.Marshal(storedSnapshot(spec.callee))
	if err != nil {
		return sqlc.WorkflowRun{}, err
	}
	inputs, err := json.Marshal(spec.inputs)
	if err != nil {
		return sqlc.WorkflowRun{}, err
	}
	id, err := newUUID()
	if err != nil {
		return sqlc.WorkflowRun{}, err
	}
	limit := e.maxChildren
	if limit == 0 {
		limit = maxTreeChildren
	}
	name := spec.callee.Name
	if spec.name != "" {
		name = spec.name
	}
	c, err := e.q.InsertChildWorkflowRun(ctx, sqlc.InsertChildWorkflowRunParams{
		ID: id, WorkflowID: stepUUID(spec.calleeID), WorkflowName: name, Inputs: inputs, Snapshot: snap,
		ParentStepExecutionID: exec.ID, ItemIndex: index, ParentRunID: run.ID, MaxChildren: int32(limit), Item: spec.item,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		// Either another engine made it just now, or the tree is full, or the
		// parent ended.
		if c, gerr := e.q.GetChildWorkflowRun(ctx, sqlc.GetChildWorkflowRunParams{ParentStepExecutionID: exec.ID, ItemIndex: index}); gerr == nil {
			return c, nil
		}
		if r, gerr := e.q.GetWorkflowRunForEngine(ctx, run.ID); gerr == nil && !isOpenRun(r.Status) {
			return sqlc.WorkflowRun{}, errRunClosed
		}
		return sqlc.WorkflowRun{}, stepFailure{treeCapReason(limit)}
	} else if err != nil {
		return sqlc.WorkflowRun{}, fmt.Errorf("create the child run: %w", err)
	}
	e.log.Info("workflow child run started", zap.String("run", uuidString(c.ID)), zap.String("parent", uuidString(run.ID)), zap.Int32("depth", c.Depth))
	return c, nil
}

func isOpenRun(status string) bool {
	return status == RunPending || status == RunRunning || status == RunWaiting
}

// awaitRun waits until the run has a final status and returns its row: woken by
// the engine's signal when any run ends here, and by a poll in case another
// server ended it (5.3).
func (e *WorkflowEngine) awaitRun(ctx context.Context, id pgtype.UUID) (sqlc.WorkflowRun, error) {
	poll := e.childPoll
	if poll == 0 {
		poll = childPollInterval
	}
	for {
		// Taken before the read, so an end between the read and the wait is seen.
		changed := e.tree.signal()
		r, err := e.q.GetWorkflowRunForEngine(ctx, id)
		if err != nil {
			return sqlc.WorkflowRun{}, fmt.Errorf("read the child run: %w", err)
		}
		if !isOpenRun(r.Status) {
			return r, nil
		}
		timer := time.NewTimer(poll)
		select {
		case <-changed:
			timer.Stop()
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return sqlc.WorkflowRun{}, ctx.Err()
		}
	}
}

// subStepOutput is a sub-workflow step's stored output (6.4): {answer, output,
// run_id}, the child's last answer label, its final output and its id. Over the
// output cap the child's output is dropped and truncated is set, rather than
// failing a run whose work all succeeded.
func (e *WorkflowEngine) subStepOutput(ctx context.Context, child sqlc.WorkflowRun) json.RawMessage {
	var final struct {
		Answer string          `json:"answer"`
		Output json.RawMessage `json:"output"`
	}
	_ = json.Unmarshal(child.Output, &final)
	if final.Answer == "" {
		final.Answer = anyAnswer
	}
	if len(final.Output) == 0 {
		final.Output = json.RawMessage(`{}`)
	}
	build := func(truncated bool) json.RawMessage {
		m := map[string]any{"answer": final.Answer, "output": final.Output, "run_id": uuidString(child.ID)}
		if truncated {
			m["output"] = map[string]any{}
			m["truncated"] = true
		}
		b, _ := json.Marshal(m)
		return b
	}
	full := build(false)
	if size, err := e.q.WorkflowOutputSize(ctx, full); err == nil && size <= maxStepOutputBytes {
		return full
	}
	return build(true)
}

// finalRunOutput is the output a finished run is stored with (4.6, 6.4): the
// last finished execution by seq, as {answer, output}: its answer label and the
// output object it stored. A workflow that declares its own outputs (IMM-3177)
// has them resolved by the walk instead (workflow_outputs.go).
func (e *WorkflowEngine) finalRunOutput(ctx context.Context, run pgtype.UUID) json.RawMessage {
	if out, ok := e.takeFinalOutput(run, func(b json.RawMessage) bool {
		size, err := e.q.WorkflowOutputSize(ctx, b)
		return err == nil && size <= maxStepOutputBytes
	}); ok {
		return out
	}
	execs, err := e.q.ListWorkflowRunStepsForEngine(ctx, run)
	if err != nil {
		e.log.Warn("workflow run: read the steps for the final output failed", zap.String("run", uuidString(run)), zap.Error(err))
		return nil
	}
	answer, inner := anyAnswer, json.RawMessage(`{}`)
	for i := len(execs) - 1; i >= 0; i-- {
		x := execs[i]
		if x.Status != RunFinished {
			continue
		}
		if x.Answer != "" {
			answer = x.Answer
		}
		var o struct {
			Output json.RawMessage `json:"output"`
		}
		if json.Unmarshal(x.Output, &o) == nil && len(o.Output) > 0 && o.Output[0] == '{' {
			inner = o.Output
		}
		break
	}
	build := func(withOutput bool) json.RawMessage {
		m := map[string]any{"answer": answer, "output": inner}
		if !withOutput {
			m["output"] = map[string]any{}
			m["truncated"] = true
		}
		b, _ := json.Marshal(m)
		return b
	}
	full := build(true)
	if size, err := e.q.WorkflowOutputSize(ctx, full); err == nil && size <= maxStepOutputBytes {
		return full
	}
	return build(false)
}

// cancelTree ends the child runs of a top run that was cancelled: every run of
// its tree that is still open, and the ones the API already marked cancelled
// whose goroutines and sessions still run, shallowest first so a parent stops
// before its children and does not read their end as its own step's failure.
func (e *WorkflowEngine) cancelTree(top pgtype.UUID) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(e.baseCtx()), 30*time.Second)
	defer cancel()
	ids, err := e.q.ListWorkflowRunTreeToCancel(ctx, top)
	if err != nil {
		e.log.Warn("workflow run: list the tree to cancel failed", zap.String("run", uuidString(top)), zap.Error(err))
		return
	}
	for _, id := range ids {
		e.cancelOne(id)
	}
}
