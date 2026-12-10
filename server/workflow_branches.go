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

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Parallel branches (IMM-3165, ADR 0005 sections 4.3, 5.1, 5.2, 5.5, 5.6 and 7).
//
// A run is a tree of branches. The root branch is "" and walks the workflow
// from its first step. When a finished step's output follows two or more links
// the step's branch splits: it opens one child branch per link and waits, and
// the children carry on at their targets. A child that reaches a join waits
// there; when every child of the split has settled (waiting at a join, ended
// or failed) the join runs once, in the parent branch, and the parent carries
// on from the join's Any links.
//
// One goroutine per run (runWalk.walk) owns every decision and every write of
// the run's executions, so seq stays unique without a lock. A prompt step in
// flight has a small helper goroutine that starts the session and awaits it
// (WorkflowEngine.runStep) and sends the result back on a channel.
//
// The state is a pure function of the rows: replay builds the tree from the
// executions in seq order with the same transitions the live walk makes, so a
// restart (or another engine that took a seq first) rebuilds the frontier from
// the rows alone and carries on.

// The state of a branch.
const (
	// brReady: at a step it has yet to begin.
	brReady = iota
	// brRunning: its prompt step is in flight.
	brRunning
	// brWaiting: at a join, waiting for the rest of its split.
	brWaiting
	// brSplit: it split; its children carry on and it waits for them.
	brSplit
	brEnded
	brFailed
	// brGate: at an approval gate, waiting for a person's answer (IMM-3179,
	// workflow_gates.go). No session runs; the row says waiting.
	brGate
)

// maxBranchPath is the longest branch path (workflow_run_steps_branch_check).
// A run whose splits nest so deep that a path would pass it fails the branch.
const maxBranchPath = 500

// Limits of one run. The session cap is the ADR's 6.3: 8 prompt sessions at
// once in the whole run tree (IMM-3166, treeState). A split that would pass the
// branch cap fails its branch.
const (
	maxRunSessions = 8
	maxRunBranches = 100
	// maxSeqLosses is how many lost seqs in a row, with no new row between,
	// make the engine leave the run to the one that keeps winning.
	maxSeqLosses  = 5
	seqRetryDelay = 200 * time.Millisecond
)

// errSeqLost is an insert that lost on (run_id, seq) in a run that is still
// open: another engine is walking the run, so this one rebuilds from the rows.
var errSeqLost = errors.New("another engine wrote this execution first")

type runSplit struct {
	// seq is the execution that split; children are in link order.
	seq      int32
	children []*runBranch
}

type runBranch struct {
	path   string
	parent *runBranch
	state  int
	// step is the step to begin (brReady), the step in flight (brRunning) or
	// the join it waits at (brWaiting).
	step *RunSnapshotStep
	exec *sqlc.WorkflowRunStep
	// execs are the branch's own executions that ended, in seq order: its
	// prompt steps and the joins that ran in it.
	execs []sqlc.WorkflowRunStep
	// split is the open split (brSplit); closed are the ones already settled,
	// whose branches' executions the branch can see (5.6).
	split  *runSplit
	closed []*runSplit
	// reason is why the branch failed.
	reason string
}

// runWalk is the walk of one run.
type runWalk struct {
	e      *WorkflowEngine
	run    sqlc.WorkflowRun
	snap   WorkflowRunSnapshot
	inputs map[string]string
	steps  map[string]*RunSnapshotStep

	root   *runBranch
	byPath map[string]*runBranch
	// order is every branch in the order it was opened, which is the order
	// ready branches are begun in.
	order []*runBranch
	// count is the executions stored so far, the next seq.
	count int32

	wctx     context.Context
	wg       sync.WaitGroup
	results  chan stepOutcome
	inflight int
	// wake says a gate of this run was answered; runWaiting is whether the
	// run's own status is waiting (workflow_gates.go).
	wake       <-chan struct{}
	runWaiting bool
	// starved is set when a ready prompt step found every session slot of the
	// run tree taken: the walk waits for a slot to free (treeState.signal).
	starved bool
	// called caches the top run's called map for a child run (calledMap).
	called     map[string]WorkflowRunSnapshot
	calledRead bool
}

// stepOutcome is how a prompt step in flight ended.
type stepOutcome struct {
	b      *runBranch
	exec   sqlc.WorkflowRunStep
	answer pgtype.UUID
	err    error
}

func newRunWalk(e *WorkflowEngine, ctx context.Context, run sqlc.WorkflowRun, snap WorkflowRunSnapshot, inputs map[string]string) *runWalk {
	w := &runWalk{e: e, run: run, snap: snap, inputs: inputs, steps: map[string]*RunSnapshotStep{}, byPath: map[string]*runBranch{},
		wctx: ctx, results: make(chan stepOutcome), wake: e.wakeFor(run.ID)}
	for i := range snap.Steps {
		w.steps[snap.Steps[i].ID] = &snap.Steps[i]
	}
	w.root = w.open("", nil)
	return w
}

func (w *runWalk) open(path string, parent *runBranch) *runBranch {
	b := &runBranch{path: path, parent: parent}
	w.byPath[path] = b
	w.order = append(w.order, b)
	return b
}

func childPath(parent string, seq int32, i int) string {
	p := fmt.Sprintf("%d.%d", seq, i)
	if parent == "" {
		return p
	}
	return parent + "/" + p
}

// outputTargets are the steps an answer's output leads to, in link order: the
// answer's own links when it has any, else the step's Any links (4.2). An End
// link is no target, so an output that ends has none.
func outputTargets(snap WorkflowRunSnapshot, stepID, answerID string) []string {
	var own, any []string
	hasOwn := false
	for _, l := range snap.Links {
		if l.FromStepID != stepID {
			continue
		}
		switch {
		case answerID != "" && l.AnswerID == answerID:
			hasOwn = true
			if l.ToStepID != "" {
				own = append(own, l.ToStepID)
			}
		case l.AnswerID == "":
			if l.ToStepID != "" {
				any = append(any, l.ToStepID)
			}
		}
	}
	if hasOwn {
		return own
	}
	return any
}

// failBranch ends the branch failed.
func (w *runWalk) failBranch(b *runBranch, reason string) {
	b.state, b.reason, b.exec = brFailed, reason, nil
}

// place sets where the branch goes next: a join its split has yet to settle
// at is waited at; anywhere else it is ready to begin.
func (w *runWalk) place(b *runBranch, stepID string) {
	st := w.steps[stepID]
	if st == nil {
		w.failBranch(b, "a link leads to a step that is not in the run's snapshot")
		return
	}
	b.step = st
	if st.Kind == kindJoin && b.parent != nil {
		b.state = brWaiting
	} else {
		b.state = brReady
	}
}

// advance follows the links of an ended execution of step in b: none ends the
// branch, one carries it on, several split it into one child branch each.
func (w *runWalk) advance(b *runBranch, step *RunSnapshotStep, x sqlc.WorkflowRunStep) {
	targets := outputTargets(w.snap, step.ID, uuidString(x.AnswerID))
	switch len(targets) {
	case 0:
		b.state, b.step = brEnded, nil
	case 1:
		w.place(b, targets[0])
	default:
		limit := w.e.maxBranches
		if limit == 0 {
			limit = maxRunBranches
		}
		if len(w.order)+len(targets) > limit {
			w.failBranch(b, fmt.Sprintf("the split after step %q would open %d branches, and a run may have at most %d", step.Name, len(targets), limit))
			return
		}
		sp := &runSplit{seq: x.Seq}
		for i := range targets {
			if len(childPath(b.path, x.Seq, i)) > maxBranchPath {
				w.failBranch(b, "the run's branches nest too deeply to follow")
				return
			}
		}
		for i, t := range targets {
			c := w.open(childPath(b.path, x.Seq, i), b)
			w.place(c, t)
			sp.children = append(sp.children, c)
		}
		b.split, b.state, b.step = sp, brSplit, nil
	}
}

// replay rebuilds the tree from the stored executions, in seq order.
func (w *runWalk) replay(rows []sqlc.WorkflowRunStep) error {
	for _, r := range rows {
		if r.Seq >= w.count {
			w.count = r.Seq + 1
		}
		b := w.byPath[r.Branch]
		if b == nil {
			return stepFailure{fmt.Sprintf("step %q ran in a branch (%q) the run never opened", r.StepName, r.Branch)}
		}
		step := w.steps[uuidString(r.StepID)]
		if step == nil {
			return stepFailure{fmt.Sprintf("step %q is not in the run's snapshot", r.StepName)}
		}
		if r.StepKind == kindJoin {
			if b.state == brSplit {
				b.closed = append(b.closed, b.split)
				b.split = nil
			}
			if r.Status == RunFinished {
				b.execs = append(b.execs, r)
				w.advance(b, step, r)
			} else {
				b.execs = append(b.execs, r)
				w.failBranch(b, r.Error)
			}
			continue
		}
		switch r.Status {
		case RunWaiting:
			x := r
			b.state, b.step, b.exec = brGate, step, &x
		case RunRunning, RunPending:
			x := r
			b.state, b.step, b.exec = brRunning, step, &x
		case RunFinished:
			b.execs = append(b.execs, r)
			w.advance(b, step, r)
		default:
			b.execs = append(b.execs, r)
			w.failBranch(b, fmt.Sprintf("step %q ended %s: %s", r.StepName, r.Status, r.Error))
		}
	}
	return nil
}

// descendantExecs are the executions of every branch under a split.
func descendantExecs(sp *runSplit) []sqlc.WorkflowRunStep {
	var out []sqlc.WorkflowRunStep
	for _, c := range sp.children {
		out = append(out, c.execs...)
		for _, s := range c.closed {
			out = append(out, descendantExecs(s)...)
		}
		if c.split != nil {
			out = append(out, descendantExecs(c.split)...)
		}
	}
	return out
}

// visible are the executions b can see (5.6): its own, its ancestors', and
// those of branches already joined into them, never a sibling still running.
// In seq order.
func (w *runWalk) visible(b *runBranch) []sqlc.WorkflowRunStep {
	var out []sqlc.WorkflowRunStep
	for n := b; n != nil; n = n.parent {
		out = append(out, n.execs...)
		for _, sp := range n.closed {
			out = append(out, descendantExecs(sp)...)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	return out
}

// priorOf are the executions a prompt step in b is given as context: the
// finished prompt steps it can see before it. A join's output repeats what its
// branches gave, which are visible themselves.
func (w *runWalk) priorOf(b *runBranch, exec sqlc.WorkflowRunStep) []sqlc.WorkflowRunStep {
	var out []sqlc.WorkflowRunStep
	for _, x := range w.visible(b) {
		if x.Seq < exec.Seq && x.Status == RunFinished && x.StepKind != kindJoin {
			out = append(out, x)
		}
	}
	return append(out, exec)
}

// walk drives the run: it begins ready branches, settles splits and collects
// the prompt steps in flight until the root branch ends or fails.
func (w *runWalk) walk(ctx context.Context) error {
	poll := time.NewTicker(w.e.gatePollEvery())
	defer poll.Stop()
	for {
		// Taken before the state is looked at, so a slot that frees, or a run
		// that ends, after the look wakes the select below.
		changed := w.e.tree.signal()
		for {
			progressed, err := w.progress(ctx)
			if err != nil {
				return err
			}
			if !progressed {
				break
			}
		}
		switch w.root.state {
		case brEnded:
			return nil
		case brFailed:
			return stepFailure{w.root.reason}
		}
		if err := w.syncRunStatus(ctx); err != nil {
			return err
		}
		if w.inflight == 0 && w.gatesWaiting() == 0 && !w.starved {
			return stepFailure{"the run cannot go on: no branch is running or ready to begin"}
		}
		select {
		case o := <-w.results:
			w.inflight--
			if err := w.finished(ctx, o); err != nil {
				return err
			}
		case <-w.wake:
			if err := w.collectGates(ctx); err != nil {
				return err
			}
		case <-poll.C:
			if err := w.collectGates(ctx); err != nil {
				return err
			}
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// progress settles every split that can be and begins every ready branch. It
// says whether anything changed.
func (w *runWalk) progress(ctx context.Context) (bool, error) {
	progressed := false
	w.starved = false
	for i := 0; i < len(w.order); i++ {
		b := w.order[i]
		switch b.state {
		case brSplit:
			ok, err := w.settle(ctx, b)
			if err != nil {
				return progressed, err
			}
			progressed = progressed || ok
		case brReady:
			held := false
			if needsSession(b.step.Kind) {
				if !w.e.tree.acquire(w.treeRoot(), w.sessionCap()) {
					// Every session slot of the run tree is taken: the branch waits its turn.
					w.starved = true
					continue
				}
				held = true
			}
			err := w.begin(ctx, b)
			if held && (err != nil || b.state != brRunning) {
				// The step did not start a session (it failed first): give the slot back.
				w.e.tree.release(w.treeRoot())
			}
			if err != nil {
				return progressed, err
			}
			progressed = true
		}
	}
	return progressed, nil
}

// sessionCap is how many prompt sessions the whole run tree may have at once.
func (w *runWalk) sessionCap() int {
	if w.e.maxSessions > 0 {
		return w.e.maxSessions
	}
	return maxRunSessions
}

// begin starts the step a ready branch is at.
func (w *runWalk) begin(ctx context.Context, b *runBranch) error {
	e, step := w.e, b.step
	seen := 0
	for _, x := range w.visible(b) {
		if x.StepID == stepUUID(step.ID) {
			seen++
		}
	}
	if seen >= maxStepExecutions {
		w.failBranch(b, fmt.Sprintf("step %q would run a %s time: a step may run %d times in a run, so the run stops here (a loop that never ends)", step.Name, ordinal(seen+1), maxStepExecutions))
		return nil
	}
	switch step.Kind {
	case "", kindPrompt:
	case kindJoin:
		return w.passThrough(ctx, b)
	case kindApproval:
		return w.beginGate(ctx, b)
	case kindSubWorkflow:
		return w.beginSubWorkflow(ctx, b)
	case kindForEach:
		return w.beginForEach(ctx, b)
	default:
		w.failBranch(b, fmt.Sprintf("step %q is a %s step, which the engine cannot run yet", step.Name, step.Kind))
		return nil
	}
	if missing, ok := e.missingPermission(ctx, w.run); !ok {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		w.failBranch(b, fmt.Sprintf("the person who started the run no longer holds %s in the project, so step %q was not started", missing, step.Name))
		return nil
	}
	exec, err := e.beginExecution(ctx, w.run.ID, w.count, step, b.path)
	if err != nil {
		return err
	}
	w.count++
	b.state, b.exec = brRunning, &exec
	w.spawn(b, exec)
	return nil
}

// resume awaits a step that was in flight when the engine stopped: its
// session is found by id (started if the crash came before it), never twice.
func (w *runWalk) resume(b *runBranch) error {
	if b.step.Kind == kindSubWorkflow {
		return w.resumeSub(w.wctx, b)
	}
	if b.step.Kind == kindForEach {
		return w.resumeForEach(w.wctx, b)
	}
	// The session it holds counts against the tree's cap, whatever the cap says.
	w.e.tree.force(w.treeRoot())
	w.spawn(b, *b.exec)
	return nil
}

// spawn runs one execution of b's step on a helper goroutine: it starts the
// session (once, by its id) and awaits it, then reports back.
func (w *runWalk) spawn(b *runBranch, exec sqlc.WorkflowRunStep) {
	step, e := b.step, w.e
	prior := w.priorOf(b, exec)
	// What {{steps...}} in the prompt reads: every visible finished execution, a join's included.
	steps := w.stepOutputs(b)
	w.inflight++
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		// The slot taken for this step goes back when it ends, whoever reads the result.
		defer e.tree.release(w.treeRoot())
		x := exec
		answer, err := e.runStep(w.wctx, w.run, w.snap, w.inputs, step, &x, prior, steps)
		select {
		case w.results <- stepOutcome{b: b, exec: x, answer: answer, err: err}:
		case <-w.wctx.Done():
		}
	}()
}

// finished takes the result of a prompt step: the branch carries on from the
// answer it chose, or fails (the step's own failure fails the branch only;
// anything else stops the run).
func (w *runWalk) finished(ctx context.Context, o stepOutcome) error {
	b := o.b
	step := b.step
	if o.err != nil {
		var f stepFailure
		if !errors.As(o.err, &f) {
			return o.err
		}
		x := o.exec
		x.Status = RunFailed
		b.execs = append(b.execs, x)
		w.failBranch(b, f.reason)
		return nil
	}
	x := o.exec
	x.Status, x.AnswerID = RunFinished, o.answer
	b.execs = append(b.execs, x)
	b.exec = nil
	var next []*RunSnapshotStep
	for _, t := range outputTargets(w.snap, step.ID, uuidString(o.answer)) {
		if st := w.steps[t]; st != nil {
			next = append(next, st)
		} else {
			// The branch fails at it (place); the notice says so too.
			next = append(next, &RunSnapshotStep{Name: "(a step that is not in the run's snapshot)"})
		}
	}
	w.e.notice(ctx, x.SessionID, branchAnsweredNotice(w.snap, step, x.Answer, next, b.path))
	w.advance(b, step, x)
	return nil
}

// joinBranch is one branch's result in a join's output.
type joinBranch struct {
	Branch string          `json:"branch"`
	Step   string          `json:"step"`
	Status string          `json:"status"`
	Answer string          `json:"answer"`
	Output json.RawMessage `json:"output,omitempty"`
}

// joinOutput is a join's stored output, {answer, output: {branches}}: the
// result of every branch of the split in branch order. Over the output cap the
// per-branch outputs are dropped and truncated is set, rather than failing a
// run whose work all succeeded (6.4).
func (w *runWalk) joinOutput(ctx context.Context, children []*runBranch) json.RawMessage {
	build := func(withOutput bool) json.RawMessage {
		list := make([]joinBranch, 0, len(children))
		for _, c := range children {
			// A branch that ended before the join does not contribute (4.3).
			if c.state != brWaiting && c.state != brFailed {
				continue
			}
			jb := joinBranch{Branch: c.path, Status: "finished"}
			if c.state == brFailed {
				jb.Status = "failed"
			}
			if n := len(c.execs); n > 0 {
				last := c.execs[n-1]
				jb.Step, jb.Answer = last.StepName, last.Answer
				if withOutput && len(last.Output) > 0 {
					jb.Output = json.RawMessage(last.Output)
				}
				if last.Status == RunFailed {
					jb.Status = "failed"
				}
			}
			list = append(list, jb)
		}
		out := map[string]any{"branches": list}
		if !withOutput {
			out["truncated"] = true
		}
		b, _ := json.Marshal(map[string]any{"answer": anyAnswer, "output": out})
		return b
	}
	full := build(true)
	if size, err := w.e.q.WorkflowOutputSize(ctx, full); err == nil && size <= maxStepOutputBytes {
		return full
	}
	return build(false)
}

// settle closes b's split when every one of its children has settled: it ran
// out (ended), failed, or waits at a join. A join with waiting branches then
// runs in b, which carries on from it; with no join the split itself ends b.
// Any failed branch fails b (D3): the siblings have finished by now.
func (w *runWalk) settle(ctx context.Context, b *runBranch) (bool, error) {
	sp := b.split
	var failed []string
	joins := map[string]*RunSnapshotStep{}
	var joinOrder []string
	for _, c := range sp.children {
		switch c.state {
		case brWaiting:
			if _, ok := joins[c.step.ID]; !ok {
				joins[c.step.ID] = c.step
				joinOrder = append(joinOrder, c.step.ID)
			}
		case brFailed:
			failed = append(failed, "branch "+c.path+": "+c.reason)
		case brEnded:
		default:
			return false, nil
		}
	}
	closeSplit := func() {
		b.closed = append(b.closed, sp)
		b.split = nil
	}
	reason := strings.Join(failed, "; ")
	switch len(joinOrder) {
	case 0:
		closeSplit()
		if len(failed) > 0 {
			w.failBranch(b, reason)
		} else {
			b.state, b.step = brEnded, nil
		}
		return true, nil
	case 1:
		join := joins[joinOrder[0]]
		status, answer, errText := RunFinished, anyAnswer, ""
		if len(failed) > 0 {
			status, answer, errText = RunFailed, "", reason
		}
		x, err := w.e.insertSettled(ctx, w, b.path, join, status, answer, w.joinOutput(ctx, sp.children), errText)
		if err != nil {
			return false, err
		}
		closeSplit()
		b.execs = append(b.execs, x)
		if status == RunFailed {
			w.failBranch(b, reason)
		} else {
			w.advance(b, join, x)
		}
		return true, nil
	}
	names := make([]string, 0, len(joinOrder))
	for _, id := range joinOrder {
		names = append(names, fmt.Sprintf("%q", joins[id].Name))
	}
	msg := "the branches of one split meet at different joins (" + strings.Join(names, ", ") + ")"
	if len(failed) > 0 {
		msg += "; " + reason
	}
	closeSplit()
	w.failBranch(b, msg)
	return true, nil
}

// passThrough runs a join in a branch that is not inside any split (the root
// branch): there is nothing to wait for.
func (w *runWalk) passThrough(ctx context.Context, b *runBranch) error {
	out, _ := json.Marshal(map[string]any{"answer": anyAnswer, "output": map[string]any{"branches": []joinBranch{}}})
	x, err := w.e.insertSettled(ctx, w, b.path, b.step, RunFinished, anyAnswer, out, "")
	if err != nil {
		return err
	}
	b.execs = append(b.execs, x)
	w.advance(b, b.step, x)
	return nil
}

func stepUUID(id string) pgtype.UUID {
	var u pgtype.UUID
	_ = u.Scan(id)
	return u
}

// insertSettled stores an execution that needs no session (a join) already
// ended, at the next seq.
func (e *WorkflowEngine) insertSettled(ctx context.Context, w *runWalk, branch string, step *RunSnapshotStep, status, answer string, output json.RawMessage, errText string) (sqlc.WorkflowRunStep, error) {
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
		Output: output, Error: errText, Branch: branch, StepKind: kindJoin,
	})
	if err != nil {
		return sqlc.WorkflowRunStep{}, e.insertLost(ctx, w.run.ID, err, "store the join")
	}
	w.count++
	return row, nil
}
