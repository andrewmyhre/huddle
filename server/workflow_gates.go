package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Approval gates (IMM-3179, epic IMM-3162, ADR 0005 section 4.7, D15).
//
// A step of kind approval pauses its branch until a person answers. Its prompt
// is the message (a template); show_outputs are up to 10 earlier outputs shown
// beside it; its answers branch like a prompt step's; its output fields are
// values the person may fill in. When the walk reaches one it stores an
// execution with status waiting, no session and the request rendered at that
// moment, and the run is waiting while any gate waits. The answer route writes
// the answer with one conditional UPDATE (the first answer wins) and wakes the
// run's goroutine, which follows the chosen answer's links; a poll every
// gatePoll is the backstop for an answer another server wrote.
//
// This file holds the gate's definition rules, the graph advice, the engine's
// waiting state and the answer route, so the branch walk (workflow_branches.go)
// only calls into it.

const (
	// maxShowOutputs is how many earlier outputs a gate shows.
	maxShowOutputs = 10
	// maxGateComment is the longest comment an answer carries, in characters.
	maxGateComment = 10000
	// gateCommentField is the name of the comment in a gate's output; a gate
	// may not declare a field of that name.
	gateCommentField = "comment"
	// gatePoll is how often a walk with a waiting gate re-reads its rows, for an
	// answer written by another server.
	gatePoll = 15 * time.Second
	// maxGateMessagePayload is the longest message the outbox payload carries.
	maxGateMessagePayload = 500

	warnGateWithoutAnswers = "gate_without_answers"

	// The gate's notices (ADR 0005 4.7), stored in the session stream of the
	// step before it.
	NoticeWorkflowApprovalNeeded   = "workflow_approval_needed"
	NoticeWorkflowApprovalAnswered = "workflow_approval_answered"
)

// ---- definition ----

func showOutputsJSON(p []string) []byte {
	if p == nil {
		p = []string{}
	}
	b, _ := json.Marshal(p) // a list of strings cannot fail
	return b
}

func showOutputsOf(raw []byte) []string {
	out := []string{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &out)
	}
	if out == nil {
		out = []string{}
	}
	return out
}

// cleanShowOutputs checks a gate's shown outputs: at most 10 bare paths, each
// steps.<step>.output or a field of it, none twice.
func cleanShowOutputs(in []string) ([]string, error) {
	if len(in) > maxShowOutputs {
		return nil, huma.Error422UnprocessableEntity("show_outputs takes at most 10 paths")
	}
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, p := range in {
		p = strings.TrimSpace(p)
		switch {
		case hasNULChar(p):
			return nil, huma.Error422UnprocessableEntity("show_outputs: a path must not contain a NUL character")
		case utf8.RuneCountInString(p) > maxListPath:
			return nil, huma.Error422UnprocessableEntity("show_outputs: a path must be at most 500 characters")
		case seen[p]:
			return nil, huma.Error422UnprocessableEntity("show_outputs: " + quote(p) + " is listed twice")
		}
		r, err := parseListPath(p)
		if err != nil {
			return nil, huma.Error422UnprocessableEntity("show_outputs: " + quote(p) + ": " + err.Error())
		}
		if len(r.Path) == 0 || r.Path[0] != "output" {
			return nil, huma.Error422UnprocessableEntity("show_outputs: " + quote(p) + " must be steps.<step>.output or a field of it")
		}
		seen[p] = true
		out = append(out, p)
	}
	return out, nil
}

// checkMessage refuses an approval message that is not a well-formed template.
func checkMessage(kind, prompt string) error {
	if kind != kindApproval {
		return nil
	}
	if _, err := parseTemplate(prompt); err != nil {
		return huma.Error422UnprocessableEntity("prompt (the gate's message): " + err.Error())
	}
	return nil
}

// checkGateFields holds what is particular to approval steps: show_outputs
// belong to them alone, they need at least one answer, and their output may not
// declare the comment, which every gate's output has.
func checkGateFields(kind string, f stepKindFields, answers int) error {
	if kind != kindApproval {
		if len(f.ShowOutputs) > 0 {
			return huma.Error422UnprocessableEntity("a " + kind + " step has no show_outputs")
		}
		return nil
	}
	if answers < 1 {
		return huma.Error422UnprocessableEntity("an approval step needs at least one answer for the person to choose, such as Approve")
	}
	for _, of := range f.OutputFields {
		if of.Name == gateCommentField {
			return huma.Error422UnprocessableEntity("an approval step's output already has a comment: name the field something else")
		}
	}
	return nil
}

// graphFields are the fields a step's output has for the graph check: an
// approval gate's output also has the comment.
func graphFields(kind string, f []OutputField) []OutputField {
	if kind != kindApproval {
		return f
	}
	return append([]OutputField{{Name: gateCommentField, Label: "Comment", Type: fieldText}}, f...)
}

// gateWarnings is the advice on approval steps: no answer to choose, and
// references (in the message and the shown outputs) to a step the workflow does
// not have or to a field it does not declare.
func gateWarnings(steps []graphStep) []GraphWarning {
	slugs := map[string]int{}
	for _, s := range steps {
		slugs[stepSlugOf(s.Name)]++
	}
	var out []GraphWarning
	for _, s := range steps {
		if s.Kind != kindApproval {
			continue
		}
		if len(s.Answers) == 0 {
			out = append(out, GraphWarning{Kind: warnGateWithoutAnswers, StepID: s.ID,
				Message: "approval step " + quote(s.Name) + " has no answer for the person to choose: add one, such as Approve"})
		}
		// The message and the shown paths as a mapping, so the field check of
		// the for-each and sub-workflow steps applies to them unchanged.
		m := map[string]string{"message": s.Prompt}
		for i, p := range s.ShowOutputs {
			m[fmt.Sprintf("show_%02d", i)] = "{{" + p + "}}"
		}
		names := make([]string, 0, len(m))
		for n := range m {
			names = append(names, n)
		}
		sort.Strings(names)
		var refs []templateRef
		for _, n := range names {
			if rs, err := templateRefs(m[n]); err == nil {
				refs = append(refs, rs...)
			}
		}
		out = append(out, fieldWarnings(graphStep{ID: s.ID, Name: s.Name, Kind: s.Kind, InputMap: m}, steps, slugs, names)...)
		seen := map[string]bool{}
		for _, r := range refs {
			if r.Kind != refStep || seen[r.Name] {
				continue
			}
			seen[r.Name] = true
			switch slugs[r.Name] {
			case 0:
				out = append(out, GraphWarning{Kind: warnUnknownStepRef, StepID: s.ID,
					Message: "step " + quote(s.Name) + " refers to a step " + quote(r.Name) + " that this workflow does not have"})
			case 1:
			default:
				out = append(out, GraphWarning{Kind: warnAmbiguousStepRef, StepID: s.ID,
					Message: "step " + quote(s.Name) + " refers to " + quote(r.Name) + ", which more than one step is called: rename one of them"})
			}
		}
	}
	return out
}

// ---- the engine's waiting state ----

// gateStore is the part of the database a gate needs beyond engineStore, which
// *sqlc.Queries has. A store without it cannot run a gate, and the branch fails
// saying so.
type gateStore interface {
	MarkWorkflowRunWaiting(ctx context.Context, id pgtype.UUID) (int64, error)
	InsertWaitingWorkflowRunStep(ctx context.Context, arg sqlc.InsertWaitingWorkflowRunStepParams) (sqlc.InsertWaitingWorkflowRunStepRow, error)
}

// gateRequest is what a person sees at a gate, rendered when it is reached and
// stored on the execution (workflow_run_steps.request).
type gateRequest struct {
	Message string          `json:"message"`
	Outputs []gateShownItem `json:"outputs"`
	// Truncated says the shown values were cut to fit the stored size.
	Truncated bool `json:"truncated,omitempty"`
}

// gateShownItem is one earlier output the gate shows: the path that was picked
// and its value then (null when the step had not produced it).
type gateShownItem struct {
	Path  string          `json:"path"`
	Value json.RawMessage `json:"value"`
}

// Answered wakes the walk of run: an answer was written to one of its gates.
// The send never blocks; a poll covers a lost one.
func (e *WorkflowEngine) Answered(_ context.Context, run pgtype.UUID) {
	// Only a run walked on this server has an entry: another server's run finds its answer by polling.
	e.mu.Lock()
	c := e.wakes[run]
	e.mu.Unlock()
	if c == nil {
		return
	}
	select {
	case c <- struct{}{}:
	default:
	}
}

func (e *WorkflowEngine) wakeFor(run pgtype.UUID) chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.wakes == nil {
		e.wakes = map[pgtype.UUID]chan struct{}{}
	}
	c, ok := e.wakes[run]
	if !ok {
		c = make(chan struct{}, 1)
		e.wakes[run] = c
	}
	return c
}

func (e *WorkflowEngine) dropWake(run pgtype.UUID) {
	e.mu.Lock()
	delete(e.wakes, run)
	e.mu.Unlock()
}

func (e *WorkflowEngine) gatePollEvery() time.Duration {
	if e.gatePollOverride > 0 {
		return e.gatePollOverride
	}
	return gatePoll
}

// gatesWaiting is how many branches wait at a gate.
func (w *runWalk) gatesWaiting() int {
	n := 0
	for _, b := range w.order {
		if b.state == brGate {
			n++
		}
	}
	return n
}

// syncRunStatus keeps the run's own status in step with its gates: waiting
// while any waits, running again when none does.
func (w *runWalk) syncRunStatus(ctx context.Context) error {
	waiting := w.gatesWaiting() > 0 || w.childWaiting(ctx)
	if waiting == w.runWaiting {
		return nil
	}
	if waiting {
		gs, ok := w.e.q.(gateStore)
		if !ok {
			return nil
		}
		n, err := gs.MarkWorkflowRunWaiting(ctx, w.run.ID)
		if err != nil {
			return fmt.Errorf("mark the run waiting: %w", err)
		}
		if n == 0 {
			// Already waiting (another engine) or final.
			if r, gerr := w.e.q.GetWorkflowRunForEngine(ctx, w.run.ID); gerr != nil || r.Status != RunWaiting {
				return errRunClosed
			}
		}
	} else {
		n, err := w.e.q.MarkWorkflowRunRunning(ctx, w.run.ID)
		if err != nil {
			return fmt.Errorf("mark the run running: %w", err)
		}
		if n == 0 {
			return errRunClosed
		}
	}
	w.runWaiting = waiting
	w.e.tree.wake() // a parent waiting for this run shows it too
	return nil
}

// treeGateCounter is the store's count of gates waiting under a run (the Postgres store has it).
type treeGateCounter interface {
	CountWaitingGatesInTree(ctx context.Context, runID pgtype.UUID) (int32, error)
}

// childWaiting is whether a run a sub-workflow step of this run is waiting for
// holds a gate: the step, and so this run, then shows waiting too (ADR 0005 4.7).
func (w *runWalk) childWaiting(ctx context.Context) bool {
	c, ok := w.e.q.(treeGateCounter)
	if !ok || w.inflight == 0 {
		return false
	}
	subs := false
	for _, b := range w.order {
		if b.state == brRunning && b.step != nil && (b.step.Kind == kindSubWorkflow || b.step.Kind == kindForEach) {
			subs = true
			break
		}
	}
	if !subs {
		return false
	}
	n, err := c.CountWaitingGatesInTree(ctx, w.run.ID)
	return err == nil && n > 0
}

// stepsScope is what a gate's message and shown paths are resolved against: the
// run's inputs and the latest finished execution of each step the branch can
// see (5.6).
func (w *runWalk) stepsScope(b *runBranch) templateScope {
	vis := w.visible(b)
	return templateScope{Inputs: w.inputs, Steps: func(slug string) (json.RawMessage, bool) {
		for i := len(vis) - 1; i >= 0; i-- {
			x := vis[i]
			if x.Status == RunFinished && len(x.Output) > 0 && stepSlugOf(x.StepName) == slug {
				return json.RawMessage(x.Output), true
			}
		}
		return nil, false
	}}
}

// gateRequestFor renders the gate's message and shown outputs now. It is
// stored whole: over the 64 KiB cap the shown values are cut and marked, and as
// a last resort the message is.
func (w *runWalk) gateRequestFor(ctx context.Context, b *runBranch, step *RunSnapshotStep) gateRequest {
	sc := w.stepsScope(b)
	msg, err := renderTemplate(step.Prompt, sc)
	if err != nil {
		msg = step.Prompt
	}
	req := gateRequest{Message: msg, Outputs: []gateShownItem{}}
	for _, p := range step.ShowOutputs {
		item := gateShownItem{Path: p, Value: json.RawMessage("null")}
		if ref, err := parseListPath(p); err == nil {
			if v, ok := sc.resolveRef(ref); ok && v != nil {
				if raw, err := json.Marshal(v); err == nil {
					item.Value = raw
				}
			}
		}
		req.Outputs = append(req.Outputs, item)
	}
	fits := func(r gateRequest) bool {
		b, err := json.Marshal(r)
		if err != nil {
			return false
		}
		size, err := w.e.q.WorkflowOutputSize(ctx, b)
		return err == nil && size <= maxStepOutputBytes
	}
	if fits(req) {
		return req
	}
	req.Truncated = true
	for i := range req.Outputs {
		req.Outputs[i].Value = json.RawMessage(`"(too large to show here)"`)
	}
	if !fits(req) {
		req.Message = cutRunes(req.Message, 10000)
		req.Outputs = []gateShownItem{}
	}
	return req
}

// beginGate stores the gate as a waiting execution and tells the person.
func (w *runWalk) beginGate(ctx context.Context, b *runBranch) error {
	e, step := w.e, b.step
	gs, ok := e.q.(gateStore)
	if !ok {
		w.failBranch(b, fmt.Sprintf("step %q is an approval gate, which this engine's store cannot wait on", step.Name))
		return nil
	}
	if len(step.Answers) == 0 {
		w.failBranch(b, fmt.Sprintf("approval step %q has no answer for a person to choose", step.Name))
		return nil
	}
	id, err := newUUID()
	if err != nil {
		return err
	}
	stepID := stepUUID(step.ID)
	if !stepID.Valid {
		return stepFailure{fmt.Sprintf("step %q has no valid id in the snapshot", step.Name)}
	}
	req := w.gateRequestFor(ctx, b, step)
	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	payload, _ := json.Marshal(map[string]any{
		"run_id": uuidString(w.run.ID), "project_id": uuidString(w.run.ProjectID), "workflow": w.snap.Name,
		"step": step.Name, "step_execution_id": uuidString(id), "message": cutRunes(req.Message, maxGateMessagePayload),
	})
	// The gate and its outbox row are one statement.
	gateRow, err := gs.InsertWaitingWorkflowRunStep(ctx, sqlc.InsertWaitingWorkflowRunStepParams{
		ID: id, RunID: w.run.ID, Seq: w.count, StepID: stepID, StepName: step.Name, Request: body, Branch: b.path, Payload: payload})
	if err != nil {
		return e.insertLost(ctx, w.run.ID, err, "store the approval gate")
	}
	row := sqlc.WorkflowRunStep(gateRow)
	w.count++
	b.state, b.exec = brGate, &row
	// Tell the person in the session before the gate; the outbox row is written with the gate.
	e.notice(ctx, w.sessionBefore(b), SessionNotice{
		Code: NoticeWorkflowApprovalNeeded, Text: "Waiting for approval: " + step.Name,
		Workflow: &WorkflowNotice{Workflow: w.snap.Name, Step: step.Name, Message: cutRunes(req.Message, maxNoticeMessage), Branch: b.path},
	})
	return nil
}

// sessionBefore is the session of the newest execution b can see that has one:
// where a notice about the gate is stored. None (a gate before any session ran)
// is the zero value, which notice ignores.
func (w *runWalk) sessionBefore(b *runBranch) pgtype.UUID {
	vis := w.visible(b)
	for i := len(vis) - 1; i >= 0; i-- {
		if vis[i].SessionID.Valid {
			return vis[i].SessionID
		}
	}
	return pgtype.UUID{}
}

// collectGates reads the run's rows and takes every answer written to a waiting
// gate: the branch carries on from the answer it chose.
func (w *runWalk) collectGates(ctx context.Context) error {
	if w.gatesWaiting() == 0 {
		return nil
	}
	rows, err := w.e.q.ListWorkflowRunStepsForEngine(ctx, w.run.ID)
	if err != nil {
		return fmt.Errorf("read the run's steps: %w", err)
	}
	byID := make(map[pgtype.UUID]sqlc.WorkflowRunStep, len(rows))
	for _, r := range rows {
		byID[r.ID] = r
	}
	for _, b := range w.order {
		if b.state != brGate {
			continue
		}
		r, ok := byID[b.exec.ID]
		if !ok {
			continue
		}
		step := b.step
		switch r.Status {
		case RunFinished:
			b.execs = append(b.execs, r)
			b.exec = nil
			w.e.notice(ctx, w.sessionBefore(b), SessionNotice{
				Code: NoticeWorkflowApprovalAnswered, Text: "Approval " + quoteAnswered(r.Answer, r.AnsweredBy),
				Workflow: &WorkflowNotice{Workflow: w.snap.Name, Step: step.Name, Answer: r.Answer, AnsweredBy: r.AnsweredBy, Branch: b.path},
			})
			w.advance(b, step, r)
		case RunFailed, RunCancelled:
			b.execs = append(b.execs, r)
			b.exec = nil
			w.failBranch(b, fmt.Sprintf("step %q ended %s: %s", r.StepName, r.Status, r.Error))
		}
	}
	return nil
}

func quoteAnswered(answer, by string) string {
	if by == "" {
		return "answered: " + answer
	}
	return "answered: " + answer + " (by " + by + ")"
}

// maxNoticeMessage is the longest gate message a notice carries.
const maxNoticeMessage = 500

// ---- the answer route ----

// AnswerWorkflowGateInput is the request of
// POST .../workflow-runs/{runID}/steps/{executionID}/answer.
type AnswerWorkflowGateInput struct {
	ProjectID   string `path:"projectID" doc:"The project's id or its slug."`
	RunID       string `path:"runID" format:"uuid" doc:"The run's id."`
	ExecutionID string `path:"executionID" format:"uuid" doc:"The gate's execution (a step of the run with status waiting and step_kind approval)."`
	Body        struct {
		AnswerID string         `json:"answer_id" format:"uuid" doc:"One of the gate's declared answers, by id (the id of an answer of the gate's step in the run's snapshot). Any is not offered."`
		Comment  string         `json:"comment,omitempty" required:"false" doc:"Feedback for the steps after the gate: at most 10000 characters, no NUL. Stored as output.comment."`
		Output   map[string]any `json:"output,omitempty" required:"false" doc:"A value for each field the gate declares, by name; a field left out is stored as its type's empty value (an empty string, 0, false or an empty list). A name the gate does not declare, or a value of the wrong type, is 422."`
	}
}

// gateAnswerStore is what the answer route needs beyond workflowRunStore;
// *sqlc.Queries has it, so the Postgres store satisfies it.
type gateAnswerStore interface {
	GetWorkflowRunStepForProject(ctx context.Context, arg sqlc.GetWorkflowRunStepForProjectParams) (sqlc.WorkflowRunStep, error)
	GetWorkflowRun(ctx context.Context, arg sqlc.GetWorkflowRunParams) (sqlc.WorkflowRun, error)
	AnswerWorkflowGate(ctx context.Context, arg sqlc.AnswerWorkflowGateParams) (sqlc.WorkflowRunStep, error)
	WorkflowOutputSize(ctx context.Context, output []byte) (int32, error)
}

// gateWaker is the part of a runner that can be told a gate was answered; the
// engine is one.
type gateWaker interface {
	Answered(ctx context.Context, run pgtype.UUID)
}

// emptyValue is the value a field has when the person left it out.
func emptyValue(typ string) json.RawMessage {
	switch typ {
	case fieldNumber:
		return json.RawMessage("0")
	case fieldYesNo:
		return json.RawMessage("false")
	case fieldTextList, fieldObjectList:
		return json.RawMessage("[]")
	}
	return json.RawMessage(`""`)
}

// gateOutput builds a gate's stored output, {answer, output: {comment, ...fields},
// answered_by}, from a person's answer: unknown fields and values of the wrong
// type are the returned error (422), and a field left out is empty.
func gateOutput(fields []OutputField, label, comment string, given map[string]any, by string) (json.RawMessage, error) {
	declared := make(map[string]bool, len(fields))
	for _, f := range fields {
		declared[f.Name] = true
	}
	names := make([]string, 0, len(given))
	for k := range given {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		if !declared[k] {
			return nil, fmt.Errorf("%s is not a field this gate asks for", quote(k))
		}
	}
	obj := map[string]json.RawMessage{}
	for _, f := range fields {
		v, ok := given[f.Name]
		if !ok || v == nil {
			obj[f.Name] = emptyValue(f.Type)
			continue
		}
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, fmt.Errorf("output field `%s` is not a JSON value", f.Name)
		}
		obj[f.Name] = raw
	}
	in, _ := json.Marshal(map[string]any{"output": obj})
	cleaned, err := validateOutput(fields, in)
	if err != nil {
		// validateOutput speaks of an agent's reply; this is a person's answer.
		msg := err.Error()
		for _, f := range fields {
			msg = strings.ReplaceAll(msg, "output field `"+f.Name+"`", "Field "+quote(f.Label))
			msg = strings.ReplaceAll(msg, "`"+f.Name+"`", quote(f.Label))
		}
		return nil, errors.New(msg)
	}
	var top struct {
		Output map[string]json.RawMessage `json:"output"`
	}
	if err := json.Unmarshal(cleaned, &top); err != nil {
		return nil, err
	}
	if top.Output == nil {
		top.Output = map[string]json.RawMessage{}
	}
	c, _ := json.Marshal(comment)
	top.Output[gateCommentField] = c
	return json.Marshal(map[string]any{"answer": label, "output": top.Output, "answered_by": by})
}

// AnswerGate is POST /api/v1/projects/{projectID}/workflow-runs/{runID}/steps/{executionID}/answer.
func (a *WorkflowRunAPI) AnswerGate(ctx context.Context, in *AnswerWorkflowGateInput) (*WorkflowRunOutput, error) {
	actor, err := workflowActor(ctx, "answer workflow approval gates")
	if err != nil {
		return nil, err
	}
	gs, ok := a.store.(gateAnswerStore)
	if !ok {
		return nil, a.internal(ctx, "answer workflow gate", errors.New("the store cannot answer a gate"))
	}
	project, err := a.project(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	runID, err := parseRunID(in.RunID)
	if err != nil {
		return nil, err
	}
	execID, err := parseUUID(in.ExecutionID)
	if err != nil || !execID.Valid {
		return nil, errNoSuchWorkflowRun()
	}
	exec, err := gs.GetWorkflowRunStepForProject(ctx, sqlc.GetWorkflowRunStepForProjectParams{ID: execID, RunID: runID, ProjectID: project})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchWorkflowRun()
	} else if err != nil {
		return nil, a.internal(ctx, "read workflow gate", err)
	}
	run, err := gs.GetWorkflowRun(ctx, sqlc.GetWorkflowRunParams{ID: runID, ProjectID: project})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchWorkflowRun()
	} else if err != nil {
		return nil, a.internal(ctx, "read workflow run", err)
	}
	if exec.StepKind != kindApproval || exec.Status != RunWaiting || (run.Status != RunPending && run.Status != RunRunning && run.Status != RunWaiting) {
		return nil, huma.Error409Conflict("this is not a gate waiting for an answer")
	}
	var snap WorkflowRunSnapshot
	if err := json.Unmarshal(run.Snapshot, &snap); err != nil {
		return nil, a.internal(ctx, "read the run's snapshot", err)
	}
	var step *RunSnapshotStep
	for i := range snap.Steps {
		if snap.Steps[i].ID == uuidString(exec.StepID) {
			step = &snap.Steps[i]
		}
	}
	if step == nil {
		return nil, a.internal(ctx, "find the gate in the snapshot", errors.New("the gate's step is not in the run's snapshot"))
	}
	answerID, err := parseUUID(in.Body.AnswerID)
	if err != nil || !answerID.Valid {
		return nil, huma.Error422UnprocessableEntity("answer_id must be a uuid")
	}
	var label string
	for _, ans := range step.Answers {
		if ans.ID == uuidString(answerID) {
			label = ans.Label
		}
	}
	if label == "" {
		return nil, huma.Error422UnprocessableEntity("answer_id is not one of this gate's answers")
	}
	comment := in.Body.Comment
	switch {
	case hasNULChar(comment):
		return nil, huma.Error422UnprocessableEntity("comment must not contain a NUL character")
	case utf8.RuneCountInString(comment) > maxGateComment:
		return nil, huma.Error422UnprocessableEntity("comment must be at most 10000 characters")
	}
	output, err := gateOutput(step.OutputFields, label, comment, in.Body.Output, actor)
	if err != nil {
		return nil, huma.Error422UnprocessableEntity(err.Error())
	}
	if !json.Valid(output) || bytes.IndexByte(output, 0) >= 0 {
		return nil, huma.Error422UnprocessableEntity("the answer is not valid JSON text")
	}
	if size, serr := gs.WorkflowOutputSize(ctx, output); serr != nil {
		return nil, huma.Error422UnprocessableEntity("the answer is not valid JSON text")
	} else if size > maxStepOutputBytes {
		return nil, huma.Error422UnprocessableEntity(fmt.Sprintf("the answer is %d bytes, over the %d byte limit", size, maxStepOutputBytes))
	}
	_, err = gs.AnswerWorkflowGate(ctx, sqlc.AnswerWorkflowGateParams{
		ID: execID, RunID: runID, ProjectID: project, AnswerID: answerID, Answer: label, Output: output, AnsweredBy: actor})
	if errors.Is(err, pgx.ErrNoRows) {
		// Another answer, a cancel or the run's end got there first.
		return nil, huma.Error409Conflict("this gate has already been answered, or its run has ended")
	} else if err != nil {
		return nil, a.internal(ctx, "answer workflow gate", err)
	}
	a.log.Info("workflow gate answered", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("run", uuidString(runID)), zap.String("execution", uuidString(execID)), zap.String("by", actor))
	if w, ok := a.runner.(gateWaker); ok {
		w.Answered(ctx, runID)
	}
	r, err := a.store.Get(ctx, project, runID)
	if err != nil {
		return nil, a.internal(ctx, "read workflow run", err)
	}
	out := &WorkflowRunOutput{}
	out.Body.Run = runDetailOut(r)
	return out, nil
}

// The Postgres queries must satisfy the optional gate interfaces: a failed type
// assertion at run time would quietly make every gate fail.
var (
	_ gateStore       = (*sqlc.Queries)(nil)
	_ treeGateCounter = (*sqlc.Queries)(nil)
	_ gateAnswerStore = pgWorkflowRunStore{}
)
