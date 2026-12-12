package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The workflow runs API (IMM-3034, epic IMM-3032): start, list, read and
// cancel a run of an organization's workflow in a project. This story stores
// runs and nothing more: a started run stays "pending" until the engine
// (IMM-3035) picks it up through WorkflowRunner, which here is a no-op.
//
// These are PROJECT routes, because a project runs its organization's
// workflows (docs/workflows.md). Starting and cancelling need Workflows: Run
// in the project, reading and listing need WorkflowRuns: Read in the project (the
// Contributor and above, never the organization-scoped Workflow Manager), so
// everyone who may read agents in the project sees every run of the project
// and its step sessions (owner decision 2026-12-04), not only the person who
// started it. A run is found only through its project: every query names the
// project, so another project's run is a 404.
//
// Starting refuses a workflow the engine could not finish: one with a no_exit
// warning (a loop with no way out) or no steps, with the warnings in the 422.
// An unreachable step does not stop a run. It also refuses a missing required
// input, and any input the workflow does not declare.
//
// The run keeps a SNAPSHOT of the workflow (name, inputs, steps with their
// answers, links) taken in the same transaction that reads it, so editing or
// deleting the workflow, or one of its steps, never changes a run that has
// started. The engine walks the snapshot, not the live workflow.

// Run statuses.
const (
	RunPending   = "pending"
	RunRunning   = "running"
	RunWaiting   = "waiting"
	RunFinished  = "finished"
	RunFailed    = "failed"
	RunCancelled = "cancelled"
)

const (
	defaultRunListLimit = 50
	maxRunListLimit     = 200
)

// WorkflowRunner is what executes a run. The engine (IMM-3035) implements it;
// until then the API is wired to a no-op, so a started run stays pending.
// Both calls are best effort from the API's side: the run is already stored
// (or cancelled) when they are made, so an error is logged and does not fail
// the request. The engine must also pick up runs that are pending when it
// starts, which covers a Start that was lost.
type WorkflowRunner interface {
	// Start is told a run was stored as pending.
	Start(ctx context.Context, run pgtype.UUID) error
	// Cancel is told a run was cancelled, so it can stop the current step.
	Cancel(ctx context.Context, run pgtype.UUID) error
}

type noopWorkflowRunner struct{}

func (noopWorkflowRunner) Start(context.Context, pgtype.UUID) error  { return nil }
func (noopWorkflowRunner) Cancel(context.Context, pgtype.UUID) error { return nil }

var (
	errRunNotFound = errors.New("workflow run not found")
	// errCalleeNotInOrganization is a called workflow the project's organization
	// does not have (the save-time check makes this rare: a deleted callee is null).
	errCalleeNotInOrganization = errors.New("a called workflow is not in the project's organization")
	// errRunFinished is a cancel of a run that already ended.
	errRunFinished = errors.New("workflow run already ended")
	// errRunIsChild is a cancel of a child run, which only its top run may do.
	errRunIsChild = errors.New("workflow run is a child run")
)

// RunSnapshotStep is a step as it was when the run started.
type RunSnapshotStep struct {
	ID      string `json:"id" format:"uuid"`
	Name    string `json:"name"`
	Prompt  string `json:"prompt" doc:"With its {{name}} placeholders unsubstituted."`
	Skill   string `json:"skill"`
	Profile string `json:"profile"`
	// The step's pod limits (IMM-3094), empty when unset.
	MemoryLimit   string       `json:"memory_limit,omitempty"`
	MemoryRequest string       `json:"memory_request,omitempty"`
	CPULimit      string       `json:"cpu_limit,omitempty"`
	Position      int          `json:"position"`
	Answers       []StepAnswer `json:"answers"`
	// The step's kind and what belongs to it (IMM-3164, ADR 0005). Kind is
	// always set on a run that starts now; a run stored before it is a prompt.
	Kind             string            `json:"kind,omitempty" required:"false" enum:"prompt,join,sub_workflow,for_each,approval" doc:"The step's kind; absent in a run stored before kinds, which is a prompt step."`
	CallWorkflowID   string            `json:"call_workflow_id,omitempty" required:"false" format:"uuid" doc:"The workflow a sub_workflow or for_each step runs; a key of the run's called map."`
	CallWorkflowName string            `json:"call_workflow_name,omitempty" required:"false" doc:"That workflow's name when the run started."`
	InputMap         map[string]string `json:"input_map,omitempty" required:"false" doc:"The callee's inputs mapped to templates."`
	ListPath         string            `json:"list_path,omitempty" required:"false" doc:"A for_each step's list path."`
	Concurrency      int               `json:"concurrency,omitempty" required:"false" doc:"A for_each step's concurrency, 1 to 4."`
	JoinRule         string            `json:"join_rule,omitempty" required:"false" enum:"all_succeed,all_finish,first" doc:"A join step's fan-in rule (IMM-3193); absent is all_succeed, as in a run stored before join rules."`
	OutputFields     []OutputField     `json:"output_fields,omitempty" required:"false" doc:"The structured output a prompt step declared when the run started; absent for free output, and in a run stored before declared outputs."`
	// The step card's place on the canvas when the run started (IMM-3164), so
	// the run page can draw the graph as the editor does. Absent when the step
	// had not been placed, and in a run stored before this.
	ShowOutputs []string `json:"show_outputs,omitempty" required:"false" doc:"An approval step's shown outputs: bare paths to earlier outputs."`
	GroupID     string   `json:"group_id,omitempty" required:"false" format:"uuid" doc:"The visual group the step was in when the run started (IMM-3262), an id in the snapshot's groups; absent when in none, and in a run stored before this. Groups never change how a run executes."`
	CanvasX     *float64 `json:"canvas_x,omitempty" required:"false" doc:"The step card's x on the editor's canvas when the run started; absent when unplaced or in an older run."`
	CanvasY     *float64 `json:"canvas_y,omitempty" required:"false" doc:"The step card's y; absent exactly when canvas_x is."`
	// Body is a for_each step's inline body (IMM-3219, ADR 0006 section 3.3):
	// its steps and links, nested bodies inside their own for_each. Absent when
	// the step has no body, and in a run stored before bodies.
	Body *RunSnapshotBody `json:"body,omitempty" required:"false" doc:"A for_each step's inline body: its steps and links, run once per item. Absent when the step has none, and in a run stored before bodies."`
	// Yield marks a body step whose finished executions append to its
	// for-each's yields (IMM-3222, ADR 0006 section 3.5).
	Yield bool `json:"yield,omitempty" required:"false" doc:"A body step that yields: each finished execution appends an entry to its for_each's yields. Absent when false, and in a run stored before yields."`
}

// RunSnapshotBody is one for-each body as the run walks it (IMM-3219): the
// steps and links of that scope only, in the shape of a snapshot's own steps
// and links, so a body's child run (IMM-3220) takes them as its snapshot.
type RunSnapshotBody struct {
	Steps []RunSnapshotStep `json:"steps" doc:"The body's steps in the workflow's order; the first is where an item starts."`
	Links []RunSnapshotLink `json:"links" doc:"The body's links, ordered as the snapshot's links are."`
}

// RunSnapshotLink is a link as it was when the run started. AnswerID absent is
// the Any output; ToStepID absent is End.
type RunSnapshotLink struct {
	FromStepID string `json:"from_step_id" format:"uuid"`
	AnswerID   string `json:"answer_id,omitempty" required:"false" format:"uuid"`
	ToStepID   string `json:"to_step_id,omitempty" required:"false" format:"uuid"`
}

// RunSnapshotGroup is a visual step group as it was when the run started
// (IMM-3262): the label and colour the run page draws its frame with.
type RunSnapshotGroup struct {
	ID    string `json:"id" format:"uuid"`
	Label string `json:"label"`
	Color string `json:"color"`
}

// WorkflowRunSnapshot is the workflow as the run walks it.
type WorkflowRunSnapshot struct {
	WorkflowID  string                   `json:"workflow_id" format:"uuid"`
	Name        string                   `json:"name"`
	Description string                   `json:"description"`
	Inputs      []WorkflowDeclaredInput  `json:"inputs"`
	Outputs     []WorkflowDeclaredOutput `json:"outputs,omitempty" required:"false" doc:"The outputs the workflow declared when the run started; the run's output holds their values. Absent when none, and in a run stored before outputs."`
	Steps       []RunSnapshotStep        `json:"steps" doc:"The top-level steps in the workflow's order; the first is where the run starts. A for_each's body steps are in its body."`
	Links       []RunSnapshotLink        `json:"links" doc:"Every top-level link, the links of one output in the order the engine numbers its branches: by the target step's position, then by link id. A body's links are in its body."`
	// Groups are the visual groups the snapshot's steps (bodies too) are in,
	// each once, in the order the steps first use them (IMM-3262). Only the
	// groups in use; absent when no step is in a group, and in a run stored
	// before this, so such a snapshot is byte-identical to one without it.
	Groups []RunSnapshotGroup `json:"groups,omitempty" required:"false" doc:"The visual groups the steps are in, each once, in the order the steps first use them (IMM-3262); the groups no step is in are left out. Absent when no step is in a group, and in a run stored before groups."`
	// Called is every workflow the run can call, keyed by workflow id, each
	// once however many steps call it, taken in the same transaction as the run
	// (D6): through sub_workflow and for_each steps, and through theirs in turn.
	// A workflow that calls itself is in it once. A callee's entry has no called
	// map of its own. Absent when nothing is called.
	Called map[string]WorkflowRunSnapshot `json:"called,omitempty" required:"false" doc:"The workflows this run can call, by workflow id, each once; the top workflow too when something calls it back. An entry has no called map of its own."`
	// Unplaced names the body steps the snapshot could not place because their
	// chain of for-eachs never reaches the top level (a parent cycle, which the
	// step handler refuses on write). Not stored: the start route refuses a run
	// with any (IMM-3220), so a body step is never silently left out.
	Unplaced []string `json:"-"`
}

// storedSnapshot is the snapshot in the form written to the database: its
// declared fields and outputs, and those of every body and called workflow, go
// through storedType so a previous-version pod reads them (a rolling deploy).
// The snapshot given is not changed.
func storedSnapshot(s WorkflowRunSnapshot) WorkflowRunSnapshot {
	s.Outputs = storedOutputs(s.Outputs)
	s.Steps = storedSnapshotSteps(s.Steps)
	if s.Called != nil {
		called := make(map[string]WorkflowRunSnapshot, len(s.Called))
		for id, c := range s.Called {
			called[id] = storedSnapshot(c)
		}
		s.Called = called
	}
	return s
}

func storedSnapshotSteps(in []RunSnapshotStep) []RunSnapshotStep {
	if in == nil {
		return nil
	}
	out := make([]RunSnapshotStep, len(in))
	for i, st := range in {
		st.OutputFields = storedOutputFields(st.OutputFields)
		if st.Body != nil {
			b := *st.Body
			b.Steps = storedSnapshotSteps(b.Steps)
			st.Body = &b
		}
		out[i] = st
	}
	return out
}

// WorkflowRun is a run as the list shows it.
type WorkflowRun struct {
	ID           string            `json:"id" format:"uuid"`
	ProjectID    string            `json:"project_id" format:"uuid"`
	WorkflowID   string            `json:"workflow_id,omitempty" required:"false" format:"uuid" doc:"The workflow the run was started from; absent once that workflow is deleted (the run stays)."`
	WorkflowName string            `json:"workflow_name" doc:"The workflow's name when the run started."`
	Status       string            `json:"status" enum:"pending,running,waiting,finished,failed,cancelled" doc:"pending until the engine picks the run up. waiting while at least one approval gate waits for a person (the run is still open: it can be cancelled). finished, failed and cancelled are final."`
	WaitingGates int               `json:"waiting_gates" doc:"How many approval gates of the run wait for an answer now; 0 when none."`
	Inputs       map[string]string `json:"inputs" doc:"The values the person gave, by input name."`
	Error        string            `json:"error" doc:"Why a failed run failed; empty otherwise."`
	StartedBy    string            `json:"started_by" doc:"The OIDC subject of the person who started it."`
	CancelledBy  string            `json:"cancelled_by,omitempty" required:"false" doc:"The OIDC subject of the person who cancelled it."`
	CreatedAt    time.Time         `json:"created_at"`
	UpdatedAt    time.Time         `json:"updated_at"`
	FinishedAt   *time.Time        `json:"finished_at,omitempty" required:"false" doc:"When it reached a final status."`
	// The run's place in a run tree (IMM-3166, ADR 0005 5.3): a top run has none of the ids and depth 0.
	ParentRunID           string `json:"parent_run_id,omitempty" required:"false" format:"uuid" doc:"The run whose sub-workflow step started this one; absent on a top run."`
	ParentStepExecutionID string `json:"parent_step_execution_id,omitempty" required:"false" format:"uuid" doc:"The execution (a row of the parent's steps) of the step that started this run; absent on a top run."`
	RootRunID             string `json:"root_run_id,omitempty" required:"false" format:"uuid" doc:"The top run of the tree this run belongs to; absent on a top run."`
	Depth                 int    `json:"depth" doc:"How far down its run tree the run is: 0 for a top run, at most 5."`
	ItemIndex             *int   `json:"item_index,omitempty" required:"false" doc:"0 for the child run of a sub-workflow step; absent on a top run."`
	// PermissionMode is the mode the run's step sessions start in (IMM-3235); nil is inherit.
	PermissionMode *string `json:"permission_mode" nullable:"true" enum:"ask,accept_edits,auto" doc:"The permission mode every step session of the run, and of the runs under it, starts in, as chosen when the top run started (a child run copies its parent's). Null means inherit: each step session takes the project's effective default, as a new session does."`
}

// WorkflowRunChild is a child run as its parent's detail lists it, so the run view can draw it.
type WorkflowRunChild struct {
	ID                    string     `json:"id" format:"uuid"`
	WorkflowID            string     `json:"workflow_id,omitempty" required:"false" format:"uuid" doc:"The workflow it runs; absent once that workflow is deleted (the run stays)."`
	WorkflowName          string     `json:"workflow_name" doc:"The called workflow's name when the top run started."`
	Status                string     `json:"status" enum:"pending,running,waiting,finished,failed,cancelled"`
	Error                 string     `json:"error" doc:"Why a failed child failed; empty otherwise."`
	ParentStepExecutionID string     `json:"parent_step_execution_id" format:"uuid" doc:"The execution of the parent's step that started it."`
	ItemIndex             int        `json:"item_index" doc:"0 for a sub-workflow step."`
	Item                  *string    `json:"item,omitempty" required:"false" doc:"The item a for-each body's child runs for: a string as it is, any other value as compact JSON, cut to 500 characters. Absent on a called workflow's child."`
	Depth                 int        `json:"depth"`
	CreatedAt             time.Time  `json:"created_at"`
	FinishedAt            *time.Time `json:"finished_at,omitempty" required:"false"`
}

// WorkflowRunStep is one execution of one step of a run.
type WorkflowRunStep struct {
	ID       string `json:"id" format:"uuid"`
	Seq      int    `json:"seq" doc:"0 for the first execution; a step in a loop runs more than once, and the branches of a split number theirs in the order they began."`
	StepID   string `json:"step_id" format:"uuid" doc:"The step in the run's snapshot (the live step may be gone)."`
	StepName string `json:"step_name"`
	// Branch is the parallel branch the execution ran in (IMM-3165, ADR 0005 5.2): "" is
	// the root branch, a split at seq 9 opens 9.0, 9.1, and inside branch 4.1 they are 4.1/9.0.
	Branch     string          `json:"branch" doc:"The parallel branch the execution ran in: empty for the root branch, otherwise a path such as 9.0 (the split's seq, then the link's place) or 4.1/9.0 inside another branch. A join's execution is in the branch that split."`
	StepKind   string          `json:"step_kind" enum:"prompt,join,sub_workflow,for_each,approval" doc:"The step's kind, copied from the run's snapshot. A join and an approval gate have no session."`
	Status     string          `json:"status" enum:"pending,running,waiting,finished,failed,cancelled" doc:"waiting: an approval gate that has not been answered."`
	Request    json.RawMessage `json:"request,omitempty" required:"false" doc:"An approval gate's request, rendered when it was reached: {message, outputs: [{path, value}], truncated?}." type:"object"`
	AnsweredBy string          `json:"answered_by,omitempty" required:"false" doc:"The OIDC subject of the person who answered an approval gate."`
	AnsweredAt *time.Time      `json:"answered_at,omitempty" required:"false" doc:"When the gate was answered."`
	AnswerID   string          `json:"answer_id,omitempty" required:"false" format:"uuid" doc:"The declared answer the agent chose."`
	Answer     string          `json:"answer" doc:"The chosen answer's label, Any when none matched, empty until the step has answered."`
	Output     json.RawMessage `json:"output,omitempty" required:"false" doc:"The structured output the agent returned." type:"object"`
	SessionID  string          `json:"session_id,omitempty" required:"false" format:"uuid" doc:"The step's own session, which holds its full log. It may since have been deleted."`
	Error      string          `json:"error"`
	CreatedAt  time.Time       `json:"created_at"`
	StartedAt  *time.Time      `json:"started_at,omitempty" required:"false"`
	FinishedAt *time.Time      `json:"finished_at,omitempty" required:"false"`
}

// WorkflowRunDetail is one run with its snapshot and its step executions.
type WorkflowRunDetail struct {
	WorkflowRun
	Snapshot WorkflowRunSnapshot `json:"snapshot"`
	Steps    []WorkflowRunStep   `json:"steps" doc:"The executions in the order they ran; empty until the engine starts."`
	Children []WorkflowRunChild  `json:"children" doc:"The runs this run's sub-workflow steps started, in the order they began; empty when none."`
	Output   json.RawMessage     `json:"output,omitempty" required:"false" type:"object" doc:"The run's final output, {answer, output}, once it finished: what a calling step takes as its result."`
}

func tsPtr(t pgtype.Timestamptz) *time.Time {
	if !t.Valid {
		return nil
	}
	v := t.Time
	return &v
}

func runUUID(u pgtype.UUID) string {
	if !u.Valid {
		return ""
	}
	return uuidString(u)
}

func runInputsOf(raw []byte) map[string]string {
	out := map[string]string{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &out)
	}
	return out
}

func runOut(r sqlc.WorkflowRun) WorkflowRun {
	out := withTree(runFields(r.ID, r.ProjectID, r.WorkflowID, r.WorkflowName, r.Status, r.Inputs, r.Error, r.StartedBy, r.CancelledBy, r.CreatedAt, r.UpdatedAt, r.FinishedAt, 0),
		r.ParentRunID, r.ParentStepExecutionID, r.RootRunID, r.Depth, r.ItemIndex)
	out.PermissionMode = runPermissionModeOut(r.PermissionMode)
	return out
}

// runPermissionModeOut is a run's stored mode for its read (IMM-3235): nil is inherit.
func runPermissionModeOut(m pgtype.Text) *string {
	if !m.Valid {
		return nil
	}
	v := m.String
	return &v
}

// withTree sets the run's place in its run tree.
func withTree(r WorkflowRun, parent, parentStep, root pgtype.UUID, depth int32, item pgtype.Int4) WorkflowRun {
	r.ParentRunID, r.ParentStepExecutionID, r.RootRunID, r.Depth = runUUID(parent), runUUID(parentStep), runUUID(root), int(depth)
	if item.Valid {
		n := int(item.Int32)
		r.ItemIndex = &n
	}
	return r
}

func runFields(id, project, workflow pgtype.UUID, name, status string, inputs []byte, errText, startedBy, cancelledBy string, created, updated, finished pgtype.Timestamptz, waitingGates int) WorkflowRun {
	return WorkflowRun{WaitingGates: waitingGates,
		ID: uuidString(id), ProjectID: uuidString(project), WorkflowID: runUUID(workflow), WorkflowName: name, Status: status,
		Inputs: runInputsOf(inputs), Error: errText, StartedBy: startedBy, CancelledBy: cancelledBy,
		CreatedAt: created.Time, UpdatedAt: updated.Time, FinishedAt: tsPtr(finished),
	}
}

func runStepOut(s sqlc.WorkflowRunStep) WorkflowRunStep {
	return WorkflowRunStep{
		ID: uuidString(s.ID), Seq: int(s.Seq), StepID: uuidString(s.StepID), StepName: s.StepName, Branch: s.Branch, StepKind: s.StepKind, Status: s.Status,
		AnswerID: runUUID(s.AnswerID), Answer: s.Answer, Output: json.RawMessage(s.Output), SessionID: runUUID(s.SessionID),
		Error: s.Error, CreatedAt: s.CreatedAt.Time, StartedAt: tsPtr(s.StartedAt), FinishedAt: tsPtr(s.FinishedAt),
		Request: json.RawMessage(s.Request), AnsweredBy: s.AnsweredBy, AnsweredAt: tsPtr(s.AnsweredAt),
	}
}

// runRow is a stored run with its executions.
type runRow struct {
	Run      sqlc.WorkflowRun
	Steps    []sqlc.WorkflowRunStep
	Children []sqlc.ListChildWorkflowRunsRow
	// WaitingGates counts the approval gates waiting in the run and in every run under it (IMM-3179).
	WaitingGates int32
}

func runDetailOut(r runRow) WorkflowRunDetail {
	var snap WorkflowRunSnapshot
	_ = json.Unmarshal(r.Run.Snapshot, &snap)
	if snap.Inputs == nil {
		snap.Inputs = []WorkflowDeclaredInput{}
	}
	if snap.Steps == nil {
		snap.Steps = []RunSnapshotStep{}
	}
	if snap.Links == nil {
		snap.Links = []RunSnapshotLink{}
	}
	steps := make([]WorkflowRunStep, 0, len(r.Steps))
	for _, s := range r.Steps {
		steps = append(steps, runStepOut(s))
	}
	children := make([]WorkflowRunChild, 0, len(r.Children))
	for _, c := range r.Children {
		children = append(children, WorkflowRunChild{
			ID: uuidString(c.ID), WorkflowID: runUUID(c.WorkflowID), WorkflowName: c.WorkflowName, Status: c.Status, Error: c.Error,
			ParentStepExecutionID: runUUID(c.ParentStepExecutionID), ItemIndex: int(c.ItemIndex.Int32), Item: childItemLabel(c.Item), Depth: int(c.Depth),
			CreatedAt: c.CreatedAt.Time, FinishedAt: tsPtr(c.FinishedAt),
		})
	}
	run := runOut(r.Run)
	run.WaitingGates = int(r.WaitingGates)
	if run.WaitingGates == 0 { // a row built without the tree count: its own executions
		for _, s := range r.Steps {
			if s.Status == RunWaiting {
				run.WaitingGates++
			}
		}
	}
	return WorkflowRunDetail{WorkflowRun: run, Snapshot: snap, Steps: steps, Children: children, Output: json.RawMessage(r.Run.Output)}
}

// maxChildItemLabel is how many characters of a body child's item the run read
// shows (IMM-3220): enough to tell items apart.
const maxChildItemLabel = 500

// childItemLabel is a body child's item as the run read shows it (IMM-3220): a
// string as it is, any other value as compact JSON, as a template writes it,
// cut to maxChildItemLabel characters. Nil when the child has no item.
func childItemLabel(raw []byte) *string {
	if len(raw) == 0 {
		return nil
	}
	var v any
	label := string(raw)
	if json.Unmarshal(raw, &v) == nil {
		if str, ok := v.(string); ok {
			label = str
		} else if b, err := json.Marshal(v); err == nil {
			label = string(b)
		}
	}
	if utf8.RuneCountInString(label) > maxChildItemLabel {
		label = string([]rune(label)[:maxChildItemLabel])
	}
	return &label
}

// snapshotOf reads a workflow's steps and links into the run's snapshot. The
// top level's steps and links are the snapshot's own; a for-each's body steps
// and links go in its body, nested bodies in theirs (IMM-3219), each scope in
// the workflow's order.
func snapshotOf(w sqlc.Workflow, g workflowGraph) WorkflowRunSnapshot {
	snap := WorkflowRunSnapshot{
		WorkflowID: uuidString(w.ID), Name: w.Name, Description: w.Description, Inputs: inputsOf(w.Inputs), Outputs: outputsOfOrNil(w.Outputs),
	}
	known := make(map[pgtype.UUID]bool, len(g.Steps))
	for _, s := range g.Steps {
		known[s.ID] = true
	}
	// scope is each step's parent (the zero UUID for the top level); a parent
	// that is not in the workflow (never, by the foreign key) reads as the top.
	scope := make(map[pgtype.UUID]pgtype.UUID, len(g.Steps))
	type scoped struct {
		id   pgtype.UUID
		step RunSnapshotStep
	}
	stepsIn := map[pgtype.UUID][]scoped{}
	place := map[pgtype.UUID]int{}
	for _, s := range g.Steps {
		out := workflowStepOut(s)
		place[s.ID] = int(s.Position)
		var parent pgtype.UUID
		if s.ParentStepID.Valid && known[s.ParentStepID] {
			parent = s.ParentStepID
		}
		scope[s.ID] = parent
		rs := RunSnapshotStep{
			ID: out.ID, Name: out.Name, Prompt: out.Prompt, Skill: out.Skill, Profile: out.Profile, MemoryLimit: out.MemoryLimit, MemoryRequest: out.MemoryRequest, CPULimit: out.CPULimit, Position: out.Position, Answers: out.Answers,
			Kind: out.Kind, ListPath: out.ListPath, CanvasX: out.CanvasX, CanvasY: out.CanvasY,
		}
		if out.CallWorkflowID != nil {
			rs.CallWorkflowID = *out.CallWorkflowID
		}
		if len(out.InputMap) > 0 {
			rs.InputMap = out.InputMap
		}
		if len(out.OutputFields) > 0 {
			rs.OutputFields = out.OutputFields
		}
		if len(out.ShowOutputs) > 0 {
			rs.ShowOutputs = out.ShowOutputs
		}
		if rs.Kind == kindForEach {
			rs.Concurrency = out.Concurrency
		}
		if rs.Kind == kindJoin && out.JoinRule != joinAllSucceed {
			rs.JoinRule = out.JoinRule
		}
		// Only a body step yields (IMM-3222); the flag on a step the snapshot
		// reads as top level is dropped.
		rs.Yield = out.Yield && parent.Valid
		if out.GroupID != nil {
			rs.GroupID = *out.GroupID
		}
		stepsIn[parent] = append(stepsIn[parent], scoped{id: s.ID, step: rs})
	}
	// The links of an output are ordered by the target's position, then by link
	// id (ADR 0005 section 4.2), so the engine numbers branches the same way
	// after a restart. End has no target and sorts first (it is alone anyway).
	links := append([]sqlc.WorkflowStepLink(nil), g.Links...)
	sort.SliceStable(links, func(i, j int) bool {
		pi, pj := -1, -1
		if links[i].ToStepID.Valid {
			pi = place[links[i].ToStepID]
		}
		if links[j].ToStepID.Valid {
			pj = place[links[j].ToStepID]
		}
		if pi != pj {
			return pi < pj
		}
		return uuidString(links[i].ID) < uuidString(links[j].ID)
	})
	// A link is in its from step's scope (links never cross scopes, IMM-3217).
	linksIn := map[pgtype.UUID][]RunSnapshotLink{}
	for _, l := range links {
		at := scope[l.FromStepID]
		linksIn[at] = append(linksIn[at], RunSnapshotLink{FromStepID: uuidString(l.FromStepID), AnswerID: runUUID(l.AnswerID), ToStepID: runUUID(l.ToStepID)})
	}
	// Each scope is built once, from the top down, so a parent cycle (refused
	// on write) cannot loop here; its steps are not placed, and Unplaced names
	// them so the start refuses the run (IMM-3220).
	built := map[pgtype.UUID]bool{}
	placed := make(map[pgtype.UUID]bool, len(g.Steps))
	var build func(parent pgtype.UUID) ([]RunSnapshotStep, []RunSnapshotLink)
	build = func(parent pgtype.UUID) ([]RunSnapshotStep, []RunSnapshotLink) {
		built[parent] = true
		steps := make([]RunSnapshotStep, 0, len(stepsIn[parent]))
		for _, sc := range stepsIn[parent] {
			placed[sc.id] = true
			st := sc.step
			if len(stepsIn[sc.id]) > 0 && !built[sc.id] {
				bs, bl := build(sc.id)
				st.Body = &RunSnapshotBody{Steps: bs, Links: bl}
			}
			steps = append(steps, st)
		}
		out := linksIn[parent]
		if out == nil {
			out = []RunSnapshotLink{}
		}
		return steps, out
	}
	snap.Steps, snap.Links = build(pgtype.UUID{})
	for _, s := range g.Steps {
		if !placed[s.ID] {
			snap.Unplaced = append(snap.Unplaced, uuidString(s.ID))
		}
	}
	// IMM-3262: the groups the placed steps use, by first use, depth first.
	byID := make(map[string]sqlc.WorkflowStepGroup, len(g.Groups))
	for _, gr := range g.Groups {
		byID[uuidString(gr.ID)] = gr
	}
	used := map[string]bool{}
	eachSnapshotStep(snap.Steps, "", func(st *RunSnapshotStep, _ string) {
		if gr, ok := byID[st.GroupID]; ok && st.GroupID != "" && !used[st.GroupID] {
			used[st.GroupID] = true
			snap.Groups = append(snap.Groups, RunSnapshotGroup{ID: st.GroupID, Label: gr.Label, Color: gr.Color})
		}
	})
	return snap
}

// eachSnapshotStep calls f on every step of steps and, depth first, of their
// bodies (IMM-3219), with the for-each a body step is in ("" at the top level).
func eachSnapshotStep(steps []RunSnapshotStep, parent string, f func(st *RunSnapshotStep, parent string)) {
	for i := range steps {
		f(&steps[i], parent)
		if b := steps[i].Body; b != nil {
			eachSnapshotStep(b.Steps, steps[i].ID, f)
		}
	}
}

// withCalleeNames fills in the called workflows' names on the steps that call
// them, from the snapshot's called map.
func withCalleeNames(s *WorkflowRunSnapshot, called map[string]WorkflowRunSnapshot) {
	eachSnapshotStep(s.Steps, "", func(st *RunSnapshotStep, _ string) {
		if c, ok := called[st.CallWorkflowID]; ok {
			st.CallWorkflowName = c.Name
		}
	})
}

// snapshotWarnings is the graph check over a snapshot (the same check the
// links list shows), with its called workflows read from the snapshot's own map.
func snapshotWarnings(s WorkflowRunSnapshot) []GraphWarning {
	return snapshotWarningsIn(s, s.Called)
}

// snapshotWarningsIn is the check over one workflow of a run's set, its calls
// resolved through called.
func snapshotWarningsIn(s WorkflowRunSnapshot, called map[string]WorkflowRunSnapshot) []GraphWarning {
	// The check sees every scope's steps and links, flattened with each body
	// step's parent, as the links list does (IMM-3219).
	steps := make([]graphStep, 0, len(s.Steps))
	links := make([]graphLink, 0, len(s.Links))
	addLinks := func(ls []RunSnapshotLink) {
		for _, l := range ls {
			links = append(links, graphLink{From: l.FromStepID, Answer: l.AnswerID, To: l.ToStepID})
		}
	}
	addLinks(s.Links)
	pos := map[string]int{}
	eachSnapshotStep(s.Steps, "", func(st *RunSnapshotStep, parent string) {
		pos[st.ID] = st.Position
		gs := graphStep{ID: st.ID, Name: st.Name, Kind: st.Kind, CallWorkflow: st.CallWorkflowID, InputMap: st.InputMap, ListPath: st.ListPath, OutputFields: graphFields(st.Kind, st.OutputFields), Prompt: st.Prompt, ShowOutputs: st.ShowOutputs, Parent: parent}
		if c, ok := called[st.CallWorkflowID]; ok && st.CallWorkflowID != "" {
			gs.Callee = &graphCallee{Name: c.Name, Inputs: c.Inputs, Outputs: c.Outputs}
		}
		for _, a := range st.Answers {
			gs.Answers = append(gs.Answers, graphAnswer{ID: a.ID, Label: a.Label})
		}
		steps = append(steps, gs)
		if st.Body != nil {
			addLinks(st.Body.Links)
		}
	})
	// The flattening is depth first; the links list reads the steps by
	// position, then id, so sort them the same way and the run's details come
	// in the editor's order.
	sort.SliceStable(steps, func(i, j int) bool {
		if a, b := pos[steps[i].ID], pos[steps[j].ID]; a != b {
			return a < b
		}
		return steps[i].ID < steps[j].ID
	})
	return validateGraph(steps, links, s.Inputs)
}

// runWarnings is the blocking advice over the whole set of workflows a run can
// reach: the top workflow's, and each called workflow's, whose messages name it.
func runWarnings(top WorkflowRunSnapshot) []GraphWarning {
	out := blockingWarnings(snapshotWarnings(top))
	ids := make([]string, 0, len(top.Called))
	for id := range top.Called {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		c := top.Called[id]
		for _, w := range blockingWarnings(snapshotWarningsIn(c, top.Called)) {
			w.Message = "in workflow " + quote(c.Name) + ": " + w.Message
			out = append(out, w)
		}
	}
	return out
}

// errUnplacedSteps refuses a run of a workflow, or of one it calls, whose
// snapshot left body steps out because their for-each chain never reaches the
// top level (IMM-3220): the run would silently skip them.
func errUnplacedSteps(top WorkflowRunSnapshot) error {
	n := len(top.Unplaced)
	for _, c := range top.Called {
		n += len(c.Unplaced)
	}
	if n == 0 {
		return nil
	}
	return huma.Error422UnprocessableEntity(fmt.Sprintf("the workflow cannot run: %d body step(s) are in a for-each that is not reached from the top level (the workflow, or one it calls, has a parent cycle)", n))
}

// blockingWarnings are the warnings that refuse a start: nowhere to start, a
// loop with no way out, and a sub-workflow or for-each step that cannot run (no
// workflow, no list, a mapping that does not fit the called workflow's inputs).
// An unreachable step, and the advice on joins and references, is only advice.
func blockingWarnings(all []GraphWarning) []GraphWarning {
	var out []GraphWarning
	for _, w := range all {
		switch w.Kind {
		case warnNoExit, warnNoSteps, warnMissingWorkflow, warnNoListPath, warnMissingInput, warnUndeclaredInput, warnGateWithoutAnswers,
			warnCrossScopeLink, warnEmptyBody, warnBodyAndCall: // IMM-3218

			out = append(out, w)
		}
	}
	return out
}

// cleanRunInputs checks the values a person gave against the declared inputs:
// every key declared, no NUL, at most 10000 characters, every required input
// present and not blank. A run keeps the values as given.
func cleanRunInputs(declared []WorkflowDeclaredInput, given map[string]string) (map[string]string, error) {
	known := map[string]WorkflowDeclaredInput{}
	for _, d := range declared {
		known[d.Name] = d
	}
	keys := make([]string, 0, len(given))
	for k := range given {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := given[k]
		switch {
		case hasNULChar(k) || hasNULChar(v):
			return nil, huma.Error422UnprocessableEntity("inputs must not contain a NUL character")
		}
		if _, ok := known[k]; !ok {
			return nil, huma.Error422UnprocessableEntity("this workflow declares no input " + quote(k))
		}
		if utf8.RuneCountInString(v) > maxWorkflowInputValue {
			return nil, huma.Error422UnprocessableEntity("input " + quote(k) + " must be at most 10000 characters")
		}
	}
	var missing []string
	for _, d := range declared {
		if d.Required && strings.TrimSpace(given[d.Name]) == "" {
			missing = append(missing, d.Name)
		}
	}
	if len(missing) > 0 {
		return nil, huma.Error422UnprocessableEntity("required inputs are missing: " + strings.Join(missing, ", "))
	}
	out := make(map[string]string, len(given))
	for k, v := range given {
		out[k] = v
	}
	return out, nil
}

type insertRunIn struct {
	ID, Project, Workflow pgtype.UUID
	Inputs                map[string]string
	Snapshot              WorkflowRunSnapshot
	Actor                 string
	// PermissionMode is the mode the starter chose (IMM-3235); "" is inherit.
	PermissionMode string
}

// workflowRunStore is what the run API reads and writes through.
type workflowRunStore interface {
	GetProject(ctx context.Context, id pgtype.UUID) (sqlc.Project, error)
	// Snapshot reads the workflow and its steps and links from one snapshot of
	// the database; errWorkflowNotFound when the project's organization has no
	// such workflow.
	Snapshot(ctx context.Context, project, workflow pgtype.UUID) (WorkflowRunSnapshot, error)
	Insert(ctx context.Context, in insertRunIn) (sqlc.WorkflowRun, error)
	// ListWorkflows is the organization's workflows by name.
	ListWorkflows(ctx context.Context, org pgtype.UUID) ([]sqlc.Workflow, error)
	List(ctx context.Context, p sqlc.ListWorkflowRunsParams) ([]sqlc.ListWorkflowRunsRow, error)
	Get(ctx context.Context, project, id pgtype.UUID) (runRow, error)
	Cancel(ctx context.Context, project, id pgtype.UUID, actor string) (sqlc.WorkflowRun, error)
}

type pgWorkflowRunStore struct {
	pool *pgxpool.Pool
	*sqlc.Queries
}

func (s pgWorkflowRunStore) Snapshot(ctx context.Context, project, workflow pgtype.UUID) (WorkflowRunSnapshot, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return WorkflowRunSnapshot{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	q := sqlc.New(tx)
	w, err := q.GetWorkflowForProject(ctx, sqlc.GetWorkflowForProjectParams{WorkflowID: workflow, ProjectID: project})
	if errors.Is(err, pgx.ErrNoRows) {
		return WorkflowRunSnapshot{}, errWorkflowNotFound
	} else if err != nil {
		return WorkflowRunSnapshot{}, err
	}
	steps, err := readSteps(ctx, q, w.OrganizationID, w.ID)
	if err != nil {
		return WorkflowRunSnapshot{}, err
	}
	links, err := q.ListWorkflowStepLinks(ctx, sqlc.ListWorkflowStepLinksParams{WorkflowID: w.ID, OrganizationID: w.OrganizationID})
	if err != nil {
		return WorkflowRunSnapshot{}, err
	}
	groups, err := q.ListWorkflowStepGroups(ctx, sqlc.ListWorkflowStepGroupsParams{WorkflowID: w.ID, OrganizationID: w.OrganizationID})
	if err != nil {
		return WorkflowRunSnapshot{}, err
	}
	snap := snapshotOf(w, workflowGraph{Steps: steps, Links: links, Groups: groups})
	// Every workflow the run can call, each once, from the same transaction: a
	// workflow that calls itself, or two that call each other, are read once.
	var queue []string
	// It visits body steps at any depth (IMM-3219), so a Workflow step or a
	// for-each callee inside a body has its callee read too.
	push := func(s WorkflowRunSnapshot) {
		eachSnapshotStep(s.Steps, "", func(st *RunSnapshotStep, _ string) {
			if st.CallWorkflowID != "" {
				queue = append(queue, st.CallWorkflowID)
			}
		})
	}
	push(snap)
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if _, done := snap.Called[id]; done {
			continue
		}
		cid, err := parseUUID(id)
		if err != nil || !cid.Valid {
			continue
		}
		// The query joins the workflow to the project's organization: a callee
		// of another organization is no row.
		cw, err := q.GetWorkflowForProject(ctx, sqlc.GetWorkflowForProjectParams{WorkflowID: cid, ProjectID: project})
		if errors.Is(err, pgx.ErrNoRows) {
			return WorkflowRunSnapshot{}, errCalleeNotInOrganization
		} else if err != nil {
			return WorkflowRunSnapshot{}, err
		}
		csteps, err := readSteps(ctx, q, cw.OrganizationID, cw.ID)
		if err != nil {
			return WorkflowRunSnapshot{}, err
		}
		clinks, err := q.ListWorkflowStepLinks(ctx, sqlc.ListWorkflowStepLinksParams{WorkflowID: cw.ID, OrganizationID: cw.OrganizationID})
		if err != nil {
			return WorkflowRunSnapshot{}, err
		}
		cgroups, err := q.ListWorkflowStepGroups(ctx, sqlc.ListWorkflowStepGroupsParams{WorkflowID: cw.ID, OrganizationID: cw.OrganizationID})
		if err != nil {
			return WorkflowRunSnapshot{}, err
		}
		c := snapshotOf(cw, workflowGraph{Steps: csteps, Links: clinks, Groups: cgroups})
		if snap.Called == nil {
			snap.Called = map[string]WorkflowRunSnapshot{}
		}
		snap.Called[id] = c
		push(c)
	}
	withCalleeNames(&snap, snap.Called)
	for id, c := range snap.Called {
		withCalleeNames(&c, snap.Called)
		snap.Called[id] = c
	}
	return snap, nil
}

func (s pgWorkflowRunStore) Insert(ctx context.Context, in insertRunIn) (sqlc.WorkflowRun, error) {
	snap, err := json.Marshal(storedSnapshot(in.Snapshot))
	if err != nil {
		return sqlc.WorkflowRun{}, err
	}
	inputs, err := json.Marshal(in.Inputs)
	if err != nil {
		return sqlc.WorkflowRun{}, err
	}
	r, err := s.Queries.InsertWorkflowRun(ctx, sqlc.InsertWorkflowRunParams{
		ID: in.ID, ProjectID: in.Project, WorkflowID: in.Workflow, Inputs: inputs, Snapshot: snap, StartedBy: in.Actor,
		PermissionMode: pgtype.Text{String: in.PermissionMode, Valid: in.PermissionMode != ""}})
	if errors.Is(err, pgx.ErrNoRows) {
		return r, errWorkflowNotFound
	}
	return r, err
}

func (s pgWorkflowRunStore) List(ctx context.Context, p sqlc.ListWorkflowRunsParams) ([]sqlc.ListWorkflowRunsRow, error) {
	return s.Queries.ListWorkflowRuns(ctx, p)
}

func (s pgWorkflowRunStore) Get(ctx context.Context, project, id pgtype.UUID) (runRow, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return runRow{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	q := sqlc.New(tx)
	r, err := q.GetWorkflowRun(ctx, sqlc.GetWorkflowRunParams{ID: id, ProjectID: project})
	if errors.Is(err, pgx.ErrNoRows) {
		return runRow{}, errRunNotFound
	} else if err != nil {
		return runRow{}, err
	}
	steps, err := q.ListWorkflowRunSteps(ctx, sqlc.ListWorkflowRunStepsParams{RunID: id, ProjectID: project})
	if err != nil {
		return runRow{}, err
	}
	children, err := q.ListChildWorkflowRuns(ctx, sqlc.ListChildWorkflowRunsParams{ParentRunID: id, ProjectID: project})
	if err != nil {
		return runRow{}, err
	}
	gates, err := q.CountWaitingGatesInTree(ctx, id)
	if err != nil {
		return runRow{}, err
	}
	return runRow{Run: r, Steps: steps, Children: children, WaitingGates: gates}, nil
}

func (s pgWorkflowRunStore) Cancel(ctx context.Context, project, id pgtype.UUID, actor string) (sqlc.WorkflowRun, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return sqlc.WorkflowRun{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	q := sqlc.New(tx)
	// A child run is cancelled with the run that started it, never alone: its
	// parent would read that as a failure (ADR 0005 section 7).
	if cur, err := q.GetWorkflowRun(ctx, sqlc.GetWorkflowRunParams{ID: id, ProjectID: project}); err == nil && cur.ParentRunID.Valid {
		return cur, errRunIsChild
	}
	r, err := q.CancelWorkflowRun(ctx, sqlc.CancelWorkflowRunParams{ID: id, ProjectID: project, CancelledBy: actor})
	if errors.Is(err, pgx.ErrNoRows) {
		// Either no such run in the project, or it already ended.
		if _, gerr := q.GetWorkflowRun(ctx, sqlc.GetWorkflowRunParams{ID: id, ProjectID: project}); errors.Is(gerr, pgx.ErrNoRows) {
			return r, errRunNotFound
		} else if gerr != nil {
			return r, gerr
		}
		return r, errRunFinished
	} else if err != nil {
		return r, err
	}
	if err := q.CancelWorkflowRunSteps(ctx, sqlc.CancelWorkflowRunStepsParams{RunID: id, ProjectID: project}); err != nil {
		return r, err
	}
	// Every open run under it, and their open steps, in the same transaction.
	if _, err := q.CancelWorkflowRunTree(ctx, sqlc.CancelWorkflowRunTreeParams{RootRunID: id, ProjectID: project, CancelledBy: actor}); err != nil {
		return r, err
	}
	if err := q.CancelWorkflowRunTreeSteps(ctx, sqlc.CancelWorkflowRunTreeStepsParams{RootRunID: id, ProjectID: project}); err != nil {
		return r, err
	}
	return r, tx.Commit(ctx)
}

// WorkflowRunAPI serves the run routes.
type WorkflowRunAPI struct {
	store  workflowRunStore
	runner WorkflowRunner
	log    *zap.Logger
	// may checks the starter's rights for a chosen permission mode (IMM-3235).
	// Nil refuses every mode but ask, the safe side.
	may PermissionCheck
}

// NewWorkflowRunAPI returns the handlers, with a runner that does nothing.
// pool is used only when a handler runs, so the OpenAPI command passes nil.
func NewWorkflowRunAPI(pool *pgxpool.Pool, log *zap.Logger) *WorkflowRunAPI {
	if log == nil {
		log = zap.NewNop()
	}
	a := &WorkflowRunAPI{runner: noopWorkflowRunner{}, log: log.With(zap.String("scope", logging.ScopeAPI))}
	if pool != nil {
		a.store = pgWorkflowRunStore{pool: pool, Queries: sqlc.New(pool)}
	}
	return a
}

// WithRunner sets what executes a started run (the engine, IMM-3035).
func (a *WorkflowRunAPI) WithRunner(r WorkflowRunner) *WorkflowRunAPI {
	if r != nil {
		a.runner = r
	}
	return a
}

// WithPermissionCheck sets the rights check a start naming a permission mode
// makes (IMM-3235): the same one a session create naming a mode makes.
func (a *WorkflowRunAPI) WithPermissionCheck(may PermissionCheck) *WorkflowRunAPI {
	a.may = may
	return a
}

// WorkflowRunsInput names a project's runs.
type WorkflowRunsInput struct {
	ProjectID  string `path:"projectID" doc:"The project's id or its slug."`
	WorkflowID string `query:"workflow_id" required:"false" format:"uuid" doc:"Only the runs of this workflow."`
	Status     string `query:"status" required:"false" enum:"pending,running,waiting,finished,failed,cancelled" doc:"Only the runs in this status."`
	Limit      int    `query:"limit" required:"false" minimum:"1" maximum:"200" default:"50" doc:"At most this many runs, newest first."`
	Before     string `query:"before" required:"false" doc:"The next_before of the previous page: only runs older than it. An opaque value; 422 if it is not one this API returned."`
}

// WorkflowRunInput names one run.
type WorkflowRunInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	RunID     string `path:"runID" format:"uuid" doc:"The run's id."`
}

// StartWorkflowRunInput is the request of POST .../workflow-runs.
type StartWorkflowRunInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	Body      struct {
		WorkflowID string            `json:"workflow_id" format:"uuid" doc:"The workflow to run: one of the project's organization. 404 for another organization's."`
		Inputs     map[string]string `json:"inputs,omitempty" required:"false" doc:"A value for each input the workflow declares, by name. An input the workflow does not declare is 422, and so is a required one that is missing or blank."`
		// PermissionMode is the mode every step session starts in (IMM-3235).
		PermissionMode string `json:"permission_mode,omitempty" required:"false" enum:"ask,accept_edits,auto" doc:"The permission mode every step session of the run, and of its child runs, starts in (IMM-3235). Omit it for the effective default, read per step session as a new session reads it; a personal token that omits it gets ask (IMM-3242), as a token-created session never inherits the default. A mode named here wins over every default, including ask over an inherited auto. accept_edits and auto need PermissionRules: Create in the project, as turning them on for a session does (403 otherwise), and a personal token can name only ask (403 otherwise), as a token creating a session can. The right is checked again as each step session starts: a starter who has lost it gets ask for that step, and the run goes on."`
	}
}

// ListWorkflowRunsOutput is a project's runs, newest first.
type ListWorkflowRunsOutput struct {
	Body struct {
		Runs       []WorkflowRun `json:"runs"`
		NextBefore string        `json:"next_before,omitempty" required:"false" doc:"Present when there may be older runs: pass it as before for the next page. Absent on the last page."`
	}
}

// WorkflowRunOutput is one run.
type WorkflowRunOutput struct {
	Status int
	Body   struct {
		Run WorkflowRunDetail `json:"run"`
	}
}

func errNoSuchWorkflowRun() error { return huma.Error404NotFound("no such workflow run") }

func (a *WorkflowRunAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the workflow store failed; try again")
}

func (a *WorkflowRunAPI) project(ctx context.Context, raw string) (pgtype.UUID, error) {
	id, err := parseProjectID(raw)
	if err != nil {
		return id, err
	}
	if _, err := a.store.GetProject(ctx, id); errors.Is(err, pgx.ErrNoRows) {
		return id, errNoSuchProject()
	} else if err != nil {
		return id, a.internal(ctx, "read project", err)
	}
	return id, nil
}

// runCursor is the keyset cursor of a list: the created_at (microseconds, as
// Postgres keeps it) and id of the last run of a page.
func runCursor(t time.Time, id pgtype.UUID) string {
	return strconv.FormatInt(t.UnixMicro(), 10) + "_" + uuidString(id)
}

func parseRunCursor(s string) (pgtype.Timestamptz, pgtype.UUID, error) {
	us, id, ok := strings.Cut(s, "_")
	n, err := strconv.ParseInt(us, 10, 64)
	u, uerr := parseUUID(id)
	if !ok || err != nil || uerr != nil || !u.Valid {
		return pgtype.Timestamptz{}, pgtype.UUID{}, errors.New("bad cursor")
	}
	return pgtype.Timestamptz{Time: time.UnixMicro(n).UTC(), Valid: true}, u, nil
}

func parseRunID(raw string) (pgtype.UUID, error) {
	u, err := parseUUID(raw)
	if err != nil || !u.Valid {
		return u, errNoSuchWorkflowRun()
	}
	return u, nil
}

// List is GET /api/v1/projects/{projectID}/workflow-runs.
func (a *WorkflowRunAPI) List(ctx context.Context, in *WorkflowRunsInput) (*ListWorkflowRunsOutput, error) {
	if err := refuseToken(ctx, "read workflow runs"); err != nil {
		return nil, err
	}
	project, err := a.project(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	var workflow pgtype.UUID
	if in.WorkflowID != "" {
		if workflow, err = parseUUID(in.WorkflowID); err != nil || !workflow.Valid {
			return nil, huma.Error422UnprocessableEntity("workflow_id must be a uuid")
		}
	}
	limit := in.Limit
	if limit <= 0 {
		limit = defaultRunListLimit
	} else if limit > maxRunListLimit {
		limit = maxRunListLimit
	}
	p := sqlc.ListWorkflowRunsParams{ProjectID: project, WorkflowID: workflow, RowLimit: int32(limit) + 1}
	if in.Status != "" {
		p.Status = pgtype.Text{String: in.Status, Valid: true}
	}
	if in.Before != "" {
		if p.BeforeCreatedAt, p.BeforeID, err = parseRunCursor(in.Before); err != nil {
			return nil, huma.Error422UnprocessableEntity("before is not a cursor this API returned")
		}
	}
	// One more than asked for says whether there is an older page.
	rows, err := a.store.List(ctx, p)
	if err != nil {
		return nil, a.internal(ctx, "list workflow runs", err)
	}
	out := &ListWorkflowRunsOutput{}
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		out.Body.NextBefore = runCursor(last.CreatedAt.Time, last.ID)
	}
	out.Body.Runs = make([]WorkflowRun, 0, len(rows))
	for _, r := range rows {
		run := withTree(runFields(r.ID, r.ProjectID, r.WorkflowID, r.WorkflowName, r.Status, r.Inputs, r.Error, r.StartedBy, r.CancelledBy, r.CreatedAt, r.UpdatedAt, r.FinishedAt, int(r.WaitingGates)),
			r.ParentRunID, r.ParentStepExecutionID, r.RootRunID, r.Depth, r.ItemIndex)
		run.PermissionMode = runPermissionModeOut(r.PermissionMode)
		out.Body.Runs = append(out.Body.Runs, run)
	}
	return out, nil
}

// Get is GET /api/v1/projects/{projectID}/workflow-runs/{runID}.
func (a *WorkflowRunAPI) Get(ctx context.Context, in *WorkflowRunInput) (*WorkflowRunOutput, error) {
	if err := refuseToken(ctx, "read workflow runs"); err != nil {
		return nil, err
	}
	project, err := a.project(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	id, err := parseRunID(in.RunID)
	if err != nil {
		return nil, err
	}
	r, err := a.store.Get(ctx, project, id)
	if errors.Is(err, errRunNotFound) {
		return nil, errNoSuchWorkflowRun()
	} else if err != nil {
		return nil, a.internal(ctx, "read workflow run", err)
	}
	out := &WorkflowRunOutput{}
	out.Body.Run = runDetailOut(r)
	return out, nil
}

// Start is POST /api/v1/projects/{projectID}/workflow-runs.
func (a *WorkflowRunAPI) Start(ctx context.Context, in *StartWorkflowRunInput) (*WorkflowRunOutput, error) {
	actor, err := workflowActor(ctx, "start workflow runs")
	if err != nil {
		return nil, err
	}
	project, err := a.project(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	if err := a.checkRunPermissionMode(ctx, actor, project, in.Body.PermissionMode); err != nil {
		return nil, err
	}
	mode := tokenRunPermissionMode(ctx, in.Body.PermissionMode)
	wf, err := parseWorkflowID(in.Body.WorkflowID)
	if err != nil {
		return nil, err
	}
	snap, err := a.store.Snapshot(ctx, project, wf)
	if errors.Is(err, errWorkflowNotFound) {
		return nil, errNoSuchWorkflow()
	} else if errors.Is(err, errCalleeNotInOrganization) {
		return nil, huma.Error422UnprocessableEntity("the workflow cannot run: a step calls a workflow that is not in this organization")
	} else if err != nil {
		return nil, a.internal(ctx, "read workflow", err)
	}
	if err := errUnplacedSteps(snap); err != nil {
		return nil, err
	}
	if block := runWarnings(snap); len(block) > 0 {
		details := make([]error, 0, len(block))
		kinds := map[string]bool{}
		for _, w := range block {
			kinds[w.Kind] = true
			// Location is kind:step_id (a no_steps warning has no step); this
			// API drops ErrorDetail.Value from every error (router.go).
			details = append(details, &huma.ErrorDetail{Message: w.Message, Location: w.Kind + ":" + w.StepID})
		}
		var names []string
		for k := range kinds {
			names = append(names, k)
		}
		sort.Strings(names)
		return nil, huma.Error422UnprocessableEntity(fmt.Sprintf("the workflow cannot run: %s (fix the workflow, see its links' validation)", strings.Join(names, ", ")), details...)
	}
	inputs, err := cleanRunInputs(snap.Inputs, in.Body.Inputs)
	if err != nil {
		return nil, err
	}
	id, err := newUUID()
	if err != nil {
		return nil, a.internal(ctx, "mint run id", err)
	}
	r, err := a.store.Insert(ctx, insertRunIn{ID: id, Project: project, Workflow: wf, Inputs: inputs, Snapshot: snap, Actor: actor, PermissionMode: mode})
	if errors.Is(err, errWorkflowNotFound) {
		return nil, errNoSuchWorkflow()
	} else if err != nil {
		return nil, a.internal(ctx, "store workflow run", err)
	}
	a.log.Info("workflow run started", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("run", uuidString(r.ID)), zap.String("project", uuidString(project)), zap.String("by", actor))
	if err := a.runner.Start(ctx, r.ID); err != nil {
		a.log.Warn("workflow runner start failed; the run stays pending", zap.String("run", uuidString(r.ID)), zap.Error(err))
	}
	out := &WorkflowRunOutput{Status: 201}
	out.Body.Run = runDetailOut(runRow{Run: r})
	return out, nil
}

// checkRunPermissionMode is the start's check of a chosen permission mode
// (IMM-3235), before anything is stored: the rules a session create naming a
// mode follows. "" (inherit) and ask need nothing more. accept_edits and auto
// need PermissionRules: Create in the project, and a personal token is refused
// them outright, as any token is on a session create (IMM-2591): it acts as
// the person who minted it, so a leaked one must not start agents running
// tools with nobody watching.
func (a *WorkflowRunAPI) checkRunPermissionMode(ctx context.Context, actor string, project pgtype.UUID, mode string) error {
	if mode == "" {
		return nil
	}
	if !validPermissionMode(mode) {
		return huma.Error422UnprocessableEntity("permission_mode must be ask, accept_edits or auto")
	}
	if mode == PermissionModeAsk {
		return nil
	}
	if _, viaToken := PersonalTokenFromContext(ctx); viaToken {
		return huma.Error403Forbidden("starting a workflow run in Auto or Auto-accept edits needs a signed-in person, not a token")
	}
	if a.may == nil || !a.may(ctx, actor, project, rulesCreatePermission) {
		return huma.Error403Forbidden("starting a workflow run in Auto or Auto-accept edits needs " + rulesCreatePermission.String() + " in the project, as turning that mode on for a session does")
	}
	return nil
}

// tokenRunPermissionMode is the mode a run stores (IMM-3242): the one its
// start named, except that a personal token naming none gets ask. A personal
// token cannot create a session at all, and a session a project token creates
// never inherits the project's default (IMM-2591), so a token-started run must
// not either: a leaked token must not start agents running tools with nobody
// watching. Storing ask, rather than a flag the step start reads, keeps the
// rule on the run's row, where its read shows it and every child run copies it.
func tokenRunPermissionMode(ctx context.Context, mode string) string {
	if _, viaToken := PersonalTokenFromContext(ctx); viaToken && mode == "" {
		return PermissionModeAsk
	}
	return mode
}

// Cancel is POST /api/v1/projects/{projectID}/workflow-runs/{runID}/cancel.
func (a *WorkflowRunAPI) Cancel(ctx context.Context, in *WorkflowRunInput) (*WorkflowRunOutput, error) {
	actor, err := workflowActor(ctx, "cancel workflow runs")
	if err != nil {
		return nil, err
	}
	project, err := a.project(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	id, err := parseRunID(in.RunID)
	if err != nil {
		return nil, err
	}
	if _, err := a.store.Cancel(ctx, project, id, actor); errors.Is(err, errRunNotFound) {
		return nil, errNoSuchWorkflowRun()
	} else if errors.Is(err, errRunIsChild) {
		return nil, huma.Error409Conflict("this run was started by a sub-workflow step: cancel the run that started it")
	} else if errors.Is(err, errRunFinished) {
		return nil, huma.Error409Conflict("the run has already ended")
	} else if err != nil {
		return nil, a.internal(ctx, "cancel workflow run", err)
	}
	a.log.Info("workflow run cancelled", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("run", uuidString(id)), zap.String("by", actor))
	if err := a.runner.Cancel(ctx, id); err != nil {
		a.log.Warn("workflow runner cancel failed", zap.String("run", uuidString(id)), zap.Error(err))
	}
	r, err := a.store.Get(ctx, project, id)
	if err != nil {
		return nil, a.internal(ctx, "read workflow run", err)
	}
	out := &WorkflowRunOutput{}
	out.Body.Run = runDetailOut(r)
	return out, nil
}

// ProjectWorkflow is a workflow as the project's Run form needs it: what to
// call it and what to ask for, without its steps or prompts.
type ProjectWorkflow struct {
	ID          string                  `json:"id" format:"uuid"`
	Name        string                  `json:"name"`
	Description string                  `json:"description" doc:"What the workflow is for; empty when none."`
	Inputs      []WorkflowDeclaredInput `json:"inputs" doc:"The inputs a run takes, in order."`
}

// ListProjectWorkflowsInput names a project.
type ListProjectWorkflowsInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
}

// ListProjectWorkflowsOutput is the project's organization's workflows by name.
type ListProjectWorkflowsOutput struct {
	Body struct {
		Workflows []ProjectWorkflow `json:"workflows"`
	}
}

// ListWorkflows is GET /api/v1/projects/{projectID}/workflows: the workflows a
// member of the project may run, so the Run form works for a person bound in
// the project only (the organization route is reached only by an organization
// binding).
func (a *WorkflowRunAPI) ListWorkflows(ctx context.Context, in *ListProjectWorkflowsInput) (*ListProjectWorkflowsOutput, error) {
	if err := refuseToken(ctx, "read workflows"); err != nil {
		return nil, err
	}
	id, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	p, err := a.store.GetProject(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchProject()
	} else if err != nil {
		return nil, a.internal(ctx, "read project", err)
	}
	rows, err := a.store.ListWorkflows(ctx, p.OrganizationID)
	if err != nil {
		return nil, a.internal(ctx, "list workflows", err)
	}
	out := &ListProjectWorkflowsOutput{}
	out.Body.Workflows = make([]ProjectWorkflow, 0, len(rows))
	for _, w := range rows {
		out.Body.Workflows = append(out.Body.Workflows, ProjectWorkflow{ID: uuidString(w.ID), Name: w.Name, Description: w.Description, Inputs: inputsOf(w.Inputs)})
	}
	return out, nil
}
