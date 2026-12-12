package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// For-each fan-out (IMM-3167, ADR 0005 sections 6.2, 6.3, 6.4 and 7).
//
// A for-each step reads the list at its list_path in an earlier step's stored
// output and starts one child run of the workflow it calls per item, the item
// bound to the child's inputs through the step's input map ({{item}},
// {{item.<field>}}, {{item_index}}). At most the step's concurrency (1 to 4)
// children run at once, and they are created in list order as slots free, so
// concurrency 1 is a strict burn-down. When a child fails or is cancelled no
// further item is started (D7): the running ones finish, the rest are recorded
// as skipped, and the step fails with every item's result. When all finish the
// step finishes with {items, count, finished, failed, skipped}.
//
// Like a sub-workflow step, the step's execution is a row of its own that stays
// running (step_kind for_each, no session) and a helper goroutine does the
// waiting, so a restart rebuilds "in flight" from the row and finds the
// children again by (execution, item index); only the items with no child yet
// are started.
//
// A for-each with an inline body (IMM-3220, ADR 0006 section 3.3) runs the same
// way: each item is a child run of the SAME workflow whose snapshot is the body
// (bodySnapshot), whose inputs are the parent run's values, and whose
// workflow_runs.item holds the item. The fan-out, D7, cancel, restart and the
// caps are the call form's; a body costs one depth level per item, as a call
// does, and each item run has its own branch and execution limits.
//
// A body's result is its yields (IMM-3222, ADR 0006 section 3.5), not items:
// when the fan-out ends, each item run's finished executions of the body steps
// marked yield are read back, by item index and then seq, failed and cancelled
// items included, and the step stores {yields, count, finished, failed,
// skipped}. They are read from the rows, so a restart rebuilds them the same.

// maxForEachItems is how many items one for-each may run over (D14).
const maxForEachItems = 50

// maxForEachItemBytes is the most one item of a body for-each may take, as
// pg_column_size measures it: the workflow_runs_item_check cap. An item over it
// fails the step before any child starts (IMM-3241), rather than failing the
// child's insert and leaving the run open. An item is part of a stored output,
// which has the same cap, so this is a guard: nothing promises that a part's
// jsonb size is under its whole's.
const maxForEachItemBytes = 64 * 1024

// forEachPlan is what a for-each step runs: one child run per item, worked out
// before any child starts, so a mapping that fails to fit fails the step with no
// child created. In the call form each spec is the callee as it was when the top
// run began with that item's inputs; with a body (IMM-3220) it is the body's
// snapshot with the parent's inputs and the item.
type forEachPlan struct {
	specs []subSpec
	// body is whether the step runs its inline body. A body's output is its
	// yields (IMM-3222); the call form keeps its items.
	body        bool
	concurrency int
}

// bodySnapshot is the snapshot a body's child run walks (IMM-3220, ADR 0006
// section 3.3): the body's steps and links as its own, under the workflow's id,
// name and declared inputs, so the child takes the parent's input values. It has
// no called map, as no child does: calls resolve through the top run's (D6). It
// declares no outputs, so an item's result is the body's last finished
// execution (finalRunOutput), as a called workflow's fallback is.
func (w *runWalk) bodySnapshot(step *RunSnapshotStep) WorkflowRunSnapshot {
	return WorkflowRunSnapshot{
		WorkflowID: w.snap.WorkflowID, Name: w.snap.Name, Description: w.snap.Description, Inputs: w.snap.Inputs,
		Steps: step.Body.Steps, Links: step.Body.Links,
	}
}

// maxFrozenScope is the most a body for-each's frozen outer scope may take, as
// pg_column_size measures it: the workflow_run_steps_scope_check cap (IMM-3221).
const maxFrozenScope = 256 * 1024

// bodyStepRefs adds to into the step slugs the templates of a body read, nested
// bodies included (IMM-3221): prompts and gate messages, shown outputs, input
// maps and list paths. hidden holds the slugs of the enclosing body scopes; a
// slug a scope's own steps carry is that scope's step, never an outer one, so
// it is left out.
func bodyStepRefs(steps []RunSnapshotStep, hidden map[string]bool, into map[string]bool) {
	h := make(map[string]bool, len(hidden)+len(steps))
	for k := range hidden {
		h[k] = true
	}
	for i := range steps {
		h[stepSlugOf(steps[i].Name)] = true
	}
	add := func(r templateRef) {
		if r.Kind == refStep && !h[r.Name] {
			into[r.Name] = true
		}
	}
	for i := range steps {
		s := &steps[i]
		// A prompt step substitutes by promptPlaceholder, a gate by the
		// template parser; either may name a step.
		for _, m := range promptPlaceholder.FindAllStringSubmatch(s.Prompt, -1) {
			if r, err := parseListPath(m[1]); err == nil {
				add(r)
			}
		}
		texts := []string{s.Prompt}
		for _, v := range s.InputMap {
			texts = append(texts, v)
		}
		for _, t := range texts {
			refs, _ := templateRefs(t)
			for _, r := range refs {
				add(r)
			}
		}
		for _, p := range append([]string{s.ListPath}, s.ShowOutputs...) {
			if r, err := parseForEachListPath(strings.TrimSpace(p)); err == nil {
				add(r)
			}
		}
		if s.Body != nil {
			bodyStepRefs(s.Body.Steps, h, into)
		}
	}
}

// freezeScope is the outer scope a body for-each hands its items (IMM-3221,
// ADR 0006 section 3.4): by slug, the stored output ({answer, output}) of each
// outer step the body's templates read, as b sees it now. In a body's own item
// run that view already holds the run's frozen scope, so a nested body inherits
// it with its parent's outputs merged in. A slug that names nothing is left
// out. It is an object even when empty, which tells it from a row stored before
// IMM-3221. Over maxFrozenScope a reason fails the step.
func (w *runWalk) freezeScope(ctx context.Context, b *runBranch) (json.RawMessage, string, error) {
	step := b.step
	refs := map[string]bool{}
	bodyStepRefs(step.Body.Steps, nil, refs)
	steps := w.stepOutputs(b)
	frozen := make(map[string]json.RawMessage, len(refs))
	for slug := range refs {
		if v, ok := steps(slug); ok {
			frozen[slug] = v
		}
	}
	// The outer variables the body reads, as "var:<name>" (IMM-3233).
	w.freezeVariables(b, step.Body.Steps, frozen)
	raw, err := json.Marshal(frozen)
	if err != nil {
		return nil, fmt.Sprintf("the outputs of earlier steps its body reads could not be stored: %s", err), nil
	}
	size, err := w.e.q.WorkflowOutputSize(ctx, raw)
	if err != nil {
		return nil, "", fmt.Errorf("measure the frozen scope: %w", err)
	}
	if size > maxFrozenScope {
		return nil, fmt.Sprintf("the outputs of earlier steps its body reads take %d KiB, over the %d KiB a for-each body may carry in; read fewer or smaller outputs", (size+1023)/1024, maxFrozenScope/1024), nil
	}
	return raw, "", nil
}

// loadBodyScope reads what a for-each body's item run resolves templates with
// besides its own executions (IMM-3221): the item from workflow_runs.item, its
// index, and the outer scope its for-each froze, read back from the starting
// execution's row on every walk, so a restart sees the same values. Any other
// run has no item and no outer scope. A row stored before IMM-3221 has no
// scope, and its body reads no outer step.
func (w *runWalk) loadBodyScope(ctx context.Context) error {
	if len(w.run.Item) == 0 {
		return nil
	}
	if err := json.Unmarshal(w.run.Item, &w.item); err != nil {
		return stepFailure{"the run's item could not be read: " + err.Error()}
	}
	w.hasItem, w.itemIndex = true, int(w.run.ItemIndex.Int32)
	w.own = make(map[string]bool, len(w.snap.Steps))
	for i := range w.snap.Steps {
		w.own[stepSlugOf(w.snap.Steps[i].Name)] = true
	}
	if !w.run.ParentStepExecutionID.Valid {
		return nil
	}
	raw, err := w.e.q.GetWorkflowRunStepScope(ctx, w.run.ParentStepExecutionID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && len(raw) == 0) {
		return nil
	} else if err != nil {
		return fmt.Errorf("read the for-each's frozen scope: %w", err)
	}
	outer := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &outer); err != nil {
		return stepFailure{"the for-each's frozen scope could not be read: " + err.Error()}
	}
	w.outer = outer
	return nil
}

// forEachPlanOf resolves the step. A reason is worded for the person who reads
// the run.
func (w *runWalk) forEachPlanOf(ctx context.Context, b *runBranch) (forEachPlan, string, error) {
	step := b.step
	body := step.Body != nil
	var callee WorkflowRunSnapshot
	if body {
		// A body's item is a child run, so it costs a depth level (IMM-3220).
		if int(w.run.Depth) >= maxRunDepth {
			return forEachPlan{}, fmt.Sprintf("the body of step %q would run %d levels deep; runs nest at most %d deep", step.Name, w.run.Depth+1, maxRunDepth), nil
		}
	} else {
		called, err := w.calledMap(ctx)
		if err != nil {
			return forEachPlan{}, "", err
		}
		c, ok := called[step.CallWorkflowID]
		if step.CallWorkflowID == "" || !ok {
			return forEachPlan{}, fmt.Sprintf("step %q calls a workflow that is not in the run's snapshot", step.Name), nil
		}
		if int(w.run.Depth) >= maxRunDepth {
			return forEachPlan{}, fmt.Sprintf("workflow %q would run %d levels deep; runs nest at most %d deep", c.Name, w.run.Depth+1, maxRunDepth), nil
		}
		callee = c
	}
	slugs := map[string]int{}
	for i := range w.snap.Steps {
		slugs[stepSlugOf(w.snap.Steps[i].Name)]++
	}
	// In a body the list may be item.<path>, a field of the item (IMM-3221).
	listRef, err := parseForEachListPath(strings.TrimSpace(step.ListPath))
	if err != nil {
		return forEachPlan{}, fmt.Sprintf("the list path %q is not valid: %s", step.ListPath, err), nil
	}
	if listRef.Kind == refStep && slugs[listRef.Name] > 1 {
		return forEachPlan{}, fmt.Sprintf("the list path refers to steps.%s, but more than one step has that name as a path", listRef.Name), nil
	}
	keys := make([]string, 0, len(step.InputMap))
	for k := range step.InputMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		refs, err := templateRefs(step.InputMap[k])
		if err != nil {
			return forEachPlan{}, fmt.Sprintf("the mapping of input %q is not a valid template: %s", k, err), nil
		}
		for _, r := range refs {
			if r.Kind == refStep && slugs[r.Name] > 1 {
				return forEachPlan{}, fmt.Sprintf("the mapping of input %q refers to steps.%s, but more than one step has that name as a path", k, r.Name), nil
			}
		}
	}
	sc := w.scopeOf(b)
	list, err := resolveListPath(step.ListPath, sc)
	if err != nil {
		return forEachPlan{}, fmt.Sprintf("%s is not a list", step.ListPath), nil
	}
	if len(list) > maxForEachItems {
		return forEachPlan{}, fmt.Sprintf("the list %s has %d items, and a for-each may run over at most %d", step.ListPath, len(list), maxForEachItems), nil
	}
	plan := forEachPlan{body: body, concurrency: step.Concurrency}
	if plan.concurrency < 1 {
		plan.concurrency = 1
	}
	if plan.concurrency > maxConcurrency {
		plan.concurrency = maxConcurrency
	}
	if body {
		snap := w.bodySnapshot(step)
		name := w.run.WorkflowName + " › " + step.Name
		raws := make([]json.RawMessage, len(list))
		for i, item := range list {
			raw, err := json.Marshal(item)
			if err != nil {
				return forEachPlan{}, fmt.Sprintf("item %d could not be stored: %s", i, err), nil
			}
			raws[i] = raw
		}
		// Every item is measured in one query (IMM-3240).
		all, err := json.Marshal(raws)
		if err != nil {
			return forEachPlan{}, fmt.Sprintf("the items could not be stored: %s", err), nil
		}
		sizes, err := w.e.q.WorkflowItemSizes(ctx, all)
		if err != nil {
			return forEachPlan{}, "", fmt.Errorf("measure the items: %w", err)
		}
		if len(sizes) != len(raws) {
			return forEachPlan{}, "", fmt.Errorf("measure the items: %d sizes for %d items", len(sizes), len(raws))
		}
		for i, raw := range raws {
			if size := sizes[i]; size > maxForEachItemBytes {
				return forEachPlan{}, fmt.Sprintf("item %d takes %d KiB, over the %d KiB one item of a for-each body may take; run over smaller items, such as ids or names", i, (size+1023)/1024, maxForEachItemBytes/1024), nil
			}
			plan.specs = append(plan.specs, subSpec{calleeID: w.snap.WorkflowID, callee: snap, inputs: w.inputs, name: name, item: raw})
		}
		return plan, "", nil
	}
	for i, item := range list {
		isc := sc
		isc.HasItem, isc.Item, isc.ItemIndex = true, item, i
		given := make(map[string]string, len(keys))
		for _, k := range keys {
			v, err := renderTemplate(step.InputMap[k], isc)
			if err != nil {
				return forEachPlan{}, fmt.Sprintf("the mapping of input %q failed for item %d: %s", k, i, err), nil
			}
			given[k] = v
		}
		in, err := cleanRunInputs(callee.Inputs, given)
		if err != nil {
			return forEachPlan{}, fmt.Sprintf("the inputs for workflow %q are not accepted for item %d: %s", callee.Name, i, err), nil
		}
		plan.specs = append(plan.specs, subSpec{calleeID: step.CallWorkflowID, callee: callee, inputs: in})
	}
	return plan, "", nil
}

// beginForEach starts the for-each step a ready branch is at. An empty list
// finishes the step at once with no child runs.
func (w *runWalk) beginForEach(ctx context.Context, b *runBranch) error {
	e, step := w.e, b.step
	if missing, ok := e.missingPermission(ctx, w.run); !ok {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return w.failSubStepKind(ctx, b, kindForEach, fmt.Sprintf("the person who started the run no longer holds %s in the project, so step %q was not started", missing, step.Name))
	}
	plan, reason, err := w.forEachPlanOf(ctx, b)
	if err != nil {
		return err
	}
	if reason != "" {
		return w.failSubStepKind(ctx, b, kindForEach, reason)
	}
	limit := e.maxChildren
	if limit == 0 {
		limit = maxTreeChildren
	}
	if n, err := e.q.CountWorkflowRunTreeChildren(ctx, w.treeRoot()); err != nil {
		return fmt.Errorf("count the tree's child runs: %w", err)
	} else if int(n)+len(plan.specs) > limit {
		return w.failSubStepKind(ctx, b, kindForEach, treeCapReason(limit))
	}
	// A body's outer scope is frozen now, before any child starts, and stored
	// with the execution, so a restart reads it back (IMM-3221).
	var scope json.RawMessage
	if plan.body && len(plan.specs) > 0 {
		var reason string
		if scope, reason, err = w.freezeScope(ctx, b); err != nil {
			return err
		} else if reason != "" {
			return w.failSubStepKind(ctx, b, kindForEach, reason)
		}
	}
	if len(plan.specs) == 0 {
		var out json.RawMessage
		if plan.body {
			// No yields, so it is never over the cap.
			out, _ = forEachBodyOutput(e, ctx, nil, nil)
		} else {
			out = forEachOutput(e, ctx, nil)
		}
		x, err := e.insertSettledKind(ctx, w, b.path, step, kindForEach, RunFinished, anyAnswer, out, "")
		if err != nil {
			return err
		}
		b.execs = append(b.execs, x)
		w.advance(b, step, x)
		return nil
	}
	exec, err := e.beginKindExecution(ctx, w.run.ID, w.count, step, b.path, kindForEach, scope)
	if err != nil {
		return err
	}
	w.count++
	b.state, b.exec = brRunning, &exec
	w.startForEach(b, exec, plan, "")
	return nil
}

// resumeForEach awaits a for-each step that was in flight when the engine
// stopped: the items that have a child are awaited, the ones that do not are
// started.
func (w *runWalk) resumeForEach(ctx context.Context, b *runBranch) error {
	plan, reason, err := w.forEachPlanOf(ctx, b)
	if err != nil {
		return err
	}
	w.startForEach(b, *b.exec, plan, reason)
	return nil
}

// failSubStepKind records a step of the kind that failed before it started and
// fails the branch with the words a failed prompt step gives.
func (w *runWalk) failSubStepKind(ctx context.Context, b *runBranch, kind, reason string) error {
	x, err := w.e.insertSettledKind(ctx, w, b.path, b.step, kind, RunFailed, "", nil, reason)
	if err != nil {
		return err
	}
	b.execs = append(b.execs, x)
	w.failBranch(b, fmt.Sprintf("step %q failed: %s", b.step.Name, reason))
	return nil
}

// startForEach runs the fan-out on a helper goroutine, which reports back as a
// prompt step's helper does.
func (w *runWalk) startForEach(b *runBranch, exec sqlc.WorkflowRunStep, plan forEachPlan, reason string) {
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
			err = e.runForEach(ctx, w.run, step, &x, plan)
		}
		w.cancelOrphans(ctx, x)
		select {
		case w.results <- stepOutcome{b: b, exec: x, answer: answer, err: err}:
		case <-w.wctx.Done():
		}
	}()
}

// forEachItem is one item's result in the step's output (6.4).
type forEachItem struct {
	Index  int             `json:"index"`
	RunID  string          `json:"run_id,omitempty"`
	Status string          `json:"status"`
	Answer string          `json:"answer"`
	Output json.RawMessage `json:"output,omitempty"`
	// reason is why a failed item failed, for the step's error.
	reason string
}

// The statuses of an item.
const (
	itemFinished  = "finished"
	itemFailed    = "failed"
	itemCancelled = "cancelled"
	itemSkipped   = "skipped"
)

// forEachOutput is the step's stored output, {answer, output: {items, count,
// finished, failed, skipped}}. Over the output cap the per-item outputs are
// dropped and truncated is set, rather than failing a run whose work all
// succeeded.
func forEachOutput(e *WorkflowEngine, ctx context.Context, items []forEachItem) json.RawMessage {
	build := func(withOutput bool) json.RawMessage {
		list := make([]forEachItem, len(items))
		copy(list, items)
		counts := map[string]int{}
		for i := range list {
			counts[list[i].Status]++
			if !withOutput {
				list[i].Output = nil
			}
		}
		out := map[string]any{
			"items": list, "count": len(list), "finished": counts[itemFinished],
			"failed": counts[itemFailed] + counts[itemCancelled], "skipped": counts[itemSkipped],
		}
		if !withOutput {
			out["truncated"] = true
		}
		b, _ := json.Marshal(map[string]any{"answer": anyAnswer, "output": out})
		return b
	}
	full := build(true)
	if size, err := e.q.WorkflowOutputSize(ctx, full); err == nil && size <= maxStepOutputBytes {
		return full
	}
	return build(false)
}

// forEachYield is one entry of a body for-each's yields (IMM-3222, ADR 0006
// section 3.5): one finished execution of a body step marked yield, with the
// item it ran for and the step's slug, so entries of several steps can be told
// apart. Output is the step's own output (steps.<slug>.output in a template).
type forEachYield struct {
	ItemIndex int             `json:"item_index"`
	Step      string          `json:"step"`
	Answer    string          `json:"answer"`
	Output    json.RawMessage `json:"output,omitempty"`
}

// yieldingSteps are the ids of the body steps marked yield (IMM-3222). Only the
// body's own steps: a step of a nested body yields into its own for-each.
func yieldingSteps(step *RunSnapshotStep) map[string]bool {
	out := map[string]bool{}
	if step.Body == nil {
		return out
	}
	for i := range step.Body.Steps {
		if step.Body.Steps[i].Yield {
			out[step.Body.Steps[i].ID] = true
		}
	}
	return out
}

// itemYields are the yields of one item run (IMM-3222): each finished execution
// of a yielding step, in seq order, whatever the run's status, so a failed or
// cancelled item keeps what it yielded before it stopped. A step inside a
// Repeat yields once per round.
func (e *WorkflowEngine) itemYields(ctx context.Context, index int, run pgtype.UUID, yielding map[string]bool) ([]forEachYield, error) {
	execs, err := e.q.ListWorkflowRunStepsForEngine(ctx, run)
	if err != nil {
		return nil, fmt.Errorf("read the item run's steps: %w", err)
	}
	sort.SliceStable(execs, func(i, j int) bool { return execs[i].Seq < execs[j].Seq })
	var out []forEachYield
	for _, x := range execs {
		if x.Status != RunFinished || !yielding[uuidString(x.StepID)] {
			continue
		}
		var stored struct {
			Output json.RawMessage `json:"output"`
		}
		_ = json.Unmarshal(x.Output, &stored)
		y := forEachYield{ItemIndex: index, Step: stepSlugOf(x.StepName), Answer: x.Answer, Output: stored.Output}
		if y.Answer == "" {
			y.Answer = anyAnswer
		}
		if len(y.Output) == 0 || string(y.Output) == "null" {
			y.Output = json.RawMessage(`{}`)
		}
		out = append(out, y)
	}
	return out, nil
}

// forEachBodyOutput is a body for-each's stored output (IMM-3222), {answer,
// output: {yields, count, finished, failed, skipped}}, the counts over items as
// the call form's are. Over the output cap the entries' outputs are dropped and
// truncated is set, as the call form drops its items' outputs, rather than
// failing a run whose work all succeeded.
//
// The entries alone can still be over the cap (IMM-3241): up to 50 items, each
// yielding steps, each up to 3 rounds of a Repeat. Then a reason is returned
// and no output, and the step fails with it, rather than the write failing on
// the output CHECK. The entries are not capped: a later step that reads the
// yields would get some of them with nothing to say which are gone.
func forEachBodyOutput(e *WorkflowEngine, ctx context.Context, items []forEachItem, yields []forEachYield) (json.RawMessage, string) {
	counts := map[string]int{}
	for i := range items {
		counts[items[i].Status]++
	}
	build := func(withOutput bool) json.RawMessage {
		list := make([]forEachYield, len(yields))
		copy(list, yields)
		if !withOutput {
			for i := range list {
				list[i].Output = nil
			}
		}
		out := map[string]any{
			"yields": list, "count": len(items), "finished": counts[itemFinished],
			"failed": counts[itemFailed] + counts[itemCancelled], "skipped": counts[itemSkipped],
		}
		if !withOutput {
			out["truncated"] = true
		}
		b, _ := json.Marshal(map[string]any{"answer": anyAnswer, "output": out})
		return b
	}
	full := build(true)
	if size, err := e.q.WorkflowOutputSize(ctx, full); err == nil && size <= maxStepOutputBytes {
		return full, ""
	}
	short := build(false)
	if size, err := e.q.WorkflowOutputSize(ctx, short); err == nil && size > maxStepOutputBytes {
		return nil, fmt.Sprintf("its %d yields take %d KiB even without their outputs, over the %d KiB a step's output may hold; mark fewer body steps yield, or run over fewer items", len(yields), (size+1023)/1024, maxStepOutputBytes/1024)
	}
	return short, ""
}

// runForEach runs one execution of a for-each step to its end.
func (e *WorkflowEngine) runForEach(ctx context.Context, run sqlc.WorkflowRun, step *RunSnapshotStep, exec *sqlc.WorkflowRunStep, plan forEachPlan) error {
	n := len(plan.specs)
	poll := e.childPoll
	if poll == 0 {
		poll = childPollInterval
	}
	children := make([]*sqlc.WorkflowRun, n)
	open := map[int]bool{}
	stopped := false
	next := 0
	// A restart finds the children it made; the launch order is list order, so
	// the ones missing are a suffix.
	for i := 0; i < n; i++ {
		c, err := e.q.GetChildWorkflowRun(ctx, sqlc.GetChildWorkflowRunParams{ParentStepExecutionID: exec.ID, ItemIndex: pgtype.Int4{Int32: int32(i), Valid: true}})
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		} else if err != nil {
			return fmt.Errorf("look for the child run: %w", err)
		}
		children[i] = &c
		if i >= next {
			next = i + 1
		}
		open[i] = true
	}
	launchFailure := ""
	for {
		// Taken before the read, so an end between the read and the wait is seen.
		changed := e.tree.signal()
		for i := range open {
			r, err := e.q.GetWorkflowRunForEngine(ctx, children[i].ID)
			if err != nil {
				return fmt.Errorf("read the child run: %w", err)
			}
			children[i] = &r
			if isOpenRun(r.Status) {
				// Idempotent: a child already being walked here is left alone.
				if err := e.Start(ctx, r.ID); err != nil && !errors.Is(err, errEngineNotStarted) {
					return err
				}
				continue
			}
			delete(open, i)
			if r.Status != RunFinished {
				stopped = true
			}
		}
		for !stopped && next < n && len(open) < plan.concurrency {
			c, err := e.childRunAt(ctx, run, exec, plan.specs[next], int32(next))
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				var f stepFailure
				if errors.As(err, &f) {
					launchFailure = fmt.Sprintf("item %d could not start: %s", next, f.reason)
					stopped = true
					break
				}
				return err
			}
			children[next] = &c
			open[next] = true
			if err := e.Start(ctx, c.ID); err != nil && !errors.Is(err, errEngineNotStarted) {
				return err
			}
			next++
		}
		if len(open) == 0 && (stopped || next >= n) {
			break
		}
		timer := time.NewTimer(poll)
		select {
		case <-changed:
			timer.Stop()
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		}
	}
	items := make([]forEachItem, n)
	var problems []string
	skipped := 0
	for i := 0; i < n; i++ {
		it := forEachItem{Index: i, Status: itemSkipped}
		if c := children[i]; c != nil {
			it.RunID = uuidString(c.ID)
			var final struct {
				Answer string          `json:"answer"`
				Output json.RawMessage `json:"output"`
			}
			_ = json.Unmarshal(c.Output, &final)
			switch c.Status {
			case RunFinished:
				it.Status, it.Answer, it.Output = itemFinished, final.Answer, final.Output
				if it.Answer == "" {
					it.Answer = anyAnswer
				}
				if len(it.Output) == 0 {
					it.Output = json.RawMessage(`{}`)
				}
			case RunCancelled:
				it.Status = itemCancelled
				problems = append(problems, fmt.Sprintf("item %d (run %s) was cancelled", i, it.RunID))
			default:
				it.Status = itemFailed
				reason := strings.TrimSpace(c.Error)
				if reason == "" {
					reason = "it did not say why"
				}
				problems = append(problems, fmt.Sprintf("item %d (run %s) failed: %s", i, it.RunID, reason))
			}
		} else {
			skipped++
		}
		items[i] = it
	}
	if launchFailure != "" {
		problems = append(problems, launchFailure)
	}
	// A body's result is its yields (IMM-3222), read from every item run that
	// was made, by item index and then seq; the call form keeps its items.
	var output json.RawMessage
	if plan.body {
		yielding := yieldingSteps(step)
		yields := []forEachYield{}
		for i := 0; len(yielding) > 0 && i < n; i++ {
			if children[i] == nil {
				continue
			}
			ys, err := e.itemYields(ctx, i, children[i].ID, yielding)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return err
			}
			yields = append(yields, ys...)
		}
		var tooBig string
		if output, tooBig = forEachBodyOutput(e, ctx, items, yields); tooBig != "" {
			problems = append(problems, tooBig)
		}
	} else {
		output = forEachOutput(e, ctx, items)
	}
	if len(problems) > 0 {
		reason := strings.Join(problems, "; ")
		if skipped > 0 {
			reason += fmt.Sprintf("; %d later item(s) were skipped", skipped)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if rows, err := e.q.FinishWorkflowRunStep(context.WithoutCancel(ctx), sqlc.FinishWorkflowRunStepParams{ID: exec.ID, Status: RunFailed, Error: reason, Output: output}); err != nil {
			return fmt.Errorf("record the failed step: %w", err)
		} else if rows == 0 {
			return errRunClosed
		}
		return stepFailure{fmt.Sprintf("step %q failed: %s", step.Name, reason)}
	}
	if rows, err := e.q.FinishWorkflowRunStep(context.WithoutCancel(ctx), sqlc.FinishWorkflowRunStepParams{ID: exec.ID, Status: RunFinished, Answer: anyAnswer, Output: output}); err != nil {
		return fmt.Errorf("record the step's answer: %w", err)
	} else if rows == 0 {
		return errRunClosed
	}
	exec.Answer, exec.Output = anyAnswer, output
	e.log.Info("workflow for-each finished", zap.String("run", uuidString(run.ID)), zap.Int("items", n), zap.Bool("body", plan.body))
	return nil
}
