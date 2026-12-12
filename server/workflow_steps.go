package server

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/skills"
)

// The workflow steps API (IMM-2029, epic IMM-1997): list, read, create, edit,
// reorder and delete the steps of an organization's workflow, under
// /orgs/{orgID}/workflows/{workflowID}/steps. A step sends one prompt to an
// agent harness and returns one of the answers it declares; the links between
// steps (IMM-2030) are workflow_links.go.
//
// A step belongs to a workflow and so, through it, to the organization: every
// store call names both, so another organization's workflow, or another
// workflow of the same organization, never yields a step. The permissions are
// WorkflowSteps in the organization (docs/roles.md): Read is the Workflow
// Manager's, the Owner's and what the Organization Manager and Admin inherit
// from Contributor; Create, Patch and Delete are the Workflow Manager's and
// the Owner's alone. No token holds any of it and every handler refuses one.
//
// Every step has an implicit "Any" output, the fall-through when no declared
// answer is chosen. It is not stored, so a declared answer may not be named
// "Any" (in any case): it would be a second output of the same name.
//
// Steps have a kind (IMM-3164, ADR 0005 section 4.1): prompt (the default, a
// session per execution), join, sub_workflow and for_each. The kind is fixed at
// create. A join and a for_each step have no answers, only the implicit Any. A
// sub_workflow or for_each step names the workflow it calls (in the same
// organization, checked at save; a workflow may call itself, nothing refuses a
// cycle), the mapping of the callee's inputs, and for_each also the list it runs
// over and its concurrency. The engine does not run these kinds yet, so
// starting a run of a workflow that has one is refused (workflow_runs.go).
//
// A for-each step may hold an inline body (IMM-3217, ADR 0006 section 3.1):
// ordinary steps whose parent_step_id names it. A scope is the top level or one
// body; links and group members stay within one scope (checkStepScope,
// checkLinkEnds). Positions stay global; each scope starts at its
// lowest-positioned step. The engine does not run bodies yet, so starting a run
// of a workflow that has one is refused (workflow_runs.go).
//
// A step may name a skill, by name, and the name is resolved when the workflow
// runs, against the running project's skill tiers. The server cannot check
// that a skill of that name exists: no project is in context while a workflow
// is edited, and the skill may be one a project adds later.

const (
	maxStepName      = 100
	maxStepPrompt    = 20000
	maxStepAnswers   = 20
	maxStepAnswerLen = 50
	// maxAnswerCondition is the longest condition (IMM-3037), in characters.
	maxAnswerCondition = 1000
	// maxCanvas bounds a step's canvas place: -maxCanvas to maxCanvas (IMM-3037).
	maxCanvas = 100000
	// maxLayoutSteps caps one layout write.
	maxLayoutSteps = 500
	// anyAnswer is the implicit output every step has.
	anyAnswer = "Any"
	// maxConcurrency is the most for-each children that run at once (D10).
	maxConcurrency = 4
)

// A join step's fan-in rule (IMM-3193, ADR 0005 section 4.3): when it releases
// and whether a failed branch fails it.
const (
	// joinAllSucceed waits for every branch of the split and fails if any
	// failed (D3). The default, and the rule of every join before IMM-3193.
	joinAllSucceed = "all_succeed"
	// joinAllFinish waits for every branch and carries on even if some failed.
	joinAllFinish = "all_finish"
	// joinFirst releases when one branch reaches the join and cancels the rest.
	joinFirst = "first"
)

// joinRules are the rules a join may have.
var joinRules = map[string]bool{joinAllSucceed: true, joinAllFinish: true, joinFirst: true}

// cleanJoinRule checks a join rule a caller sent; empty is the default.
func cleanJoinRule(r string) (string, error) {
	if r != "" && !joinRules[r] {
		return "", huma.Error422UnprocessableEntity("join_rule must be one of all_succeed, all_finish, first")
	}
	return r, nil
}

var (
	errStepNameTaken = errors.New("workflow step name taken")
	errStepNotFound  = errors.New("workflow step not found")
	// errStepPosition is a move to a place the workflow does not have.
	errStepPosition = errors.New("workflow step position out of range")
	// errAnswerID is an answer id that is not one of the step's answers.
	errAnswerID = errors.New("answer id is not an answer of this step")
	// errCalleeGone is a called workflow deleted between the save-time check and
	// the write (the foreign key on call_workflow_id refused it).
	errCalleeGone = errors.New("the called workflow no longer exists")
	// errLayoutStep is a layout entry naming a step that is not in the workflow.
	errLayoutStep = errors.New("layout names a step that is not in this workflow")
	// The body rules of ADR 0006 section 3.1 (IMM-3217), checked under the
	// workflow's lock by checkStepScope.
	errParentNotFound   = errors.New("parent_step_id is not a step of this workflow")
	errParentNotForEach = errors.New("parent_step_id is not a for_each step")
	errParentCalls      = errors.New("parent_step_id is a for_each that calls a workflow")
	errParentCycle      = errors.New("a step cannot be moved into its own body")
	errBodyAndCall      = errors.New("a for_each with body steps cannot call a workflow")
	errGroupScope       = errors.New("a group's members must share a scope")
	// errBodyTooDeep is a write that would nest bodies deeper than
	// maxBodyDepth (IMM-3240): the editor and the importer refuse the same.
	errBodyTooDeep = errors.New("for-each bodies nest at most 4 deep")
	// errYieldTopLevel is yield on a step that is not in a for-each body
	// (IMM-3222, ADR 0006 section 3.5): only a body step can yield.
	errYieldTopLevel = errors.New("only a step inside a for-each body can yield")
	// errBodyChanged is a replace_body whose expect_body is not the for-each's
	// body as it is under the lock (IMM-3239): the caller read a stale body.
	errBodyChanged = errors.New("the for_each's body changed since it was read")
)

// answerIn is one entry of a step's answers as the caller sends them: an entry
// with an id keeps that answer (its label and place may change), one without
// is new.
type answerIn struct {
	ID    pgtype.UUID
	Label string
	// Condition is the text telling the agent when to pick the answer. nil is
	// "not sent": a kept answer keeps its stored condition and a new one has
	// none. A pointer to "" clears it.
	Condition *string
}

// layoutIn is one step's canvas place.
type layoutIn struct {
	ID   pgtype.UUID
	X, Y float64
}

// stepRow is a step with its answers in order.
type stepRow struct {
	sqlc.WorkflowStep
	Answers []sqlc.WorkflowStepAnswer
}

// stepKindFields are the fields that belong to some step kinds only
// (IMM-3164). The zero value is "none set".
type stepKindFields struct {
	// CallWorkflow is the called workflow (sub_workflow and for_each).
	CallWorkflow pgtype.UUID
	// InputMap maps the callee's input names to templates (sub_workflow and for_each).
	InputMap map[string]string
	// ListPath and Concurrency are the for_each's. Concurrency 0 means 1.
	ListPath    string
	Concurrency int
	// JoinRule is a join's fan-in rule (IMM-3193); "" means all_succeed.
	JoinRule string
	// OutputFields are the structured output a prompt step declares (IMM-3176),
	// or the values a person may fill in at an approval gate (IMM-3179).
	OutputFields []OutputField
	// ShowOutputs are the earlier outputs an approval gate shows, as bare paths
	// (IMM-3179).
	ShowOutputs []string
}

type createStepIn struct {
	ID, Organization, Workflow          pgtype.UUID
	Kind                                string
	Name, Prompt, Skill, Profile, Actor string
	stepKindFields
	// Resources are the step's pod limits (IMM-3094), empty fields unset.
	Resources runtime.Resources
	Answers   []answerIn
	// Parent is the for-each whose body the step joins, invalid for top level
	// (IMM-3217).
	Parent pgtype.UUID
	// Yield marks a body step whose finished executions append to its
	// for-each's yields (IMM-3222); errYieldTopLevel without a Parent.
	Yield bool
}

type changeStepIn struct {
	ID, Organization, Workflow          pgtype.UUID
	Name, Prompt, Skill, Profile, Actor string
	Resources                           runtime.Resources
	stepKindFields
	// SetAnswers replaces the answers with Answers; false keeps them.
	SetAnswers bool
	Answers    []answerIn
	// SetOutputFields says the caller sent OutputFields; otherwise they are
	// the stored ones. Either way the store drops the fields of an answer that
	// is gone when the lock is held (IMM-3195).
	SetOutputFields bool
	// ReadAnswerIDs are the step's answer ids when the caller read it
	// (IMM-3198). A sent field naming one that is gone when the lock is held
	// was raced by another patch's removal: it is pruned, not refused.
	ReadAnswerIDs []string
	// Group is the step's group, invalid for none (IMM-3170); the caller sends
	// the value to keep. errGroupNotFound if it is not a group of the workflow.
	Group pgtype.UUID
	// SetGroup says Group is to be written; otherwise the step keeps the group
	// it has when the lock is held, so a name edit cannot undo a regroup that
	// landed after the caller read the step.
	SetGroup bool
	// Position, when not nil, moves the step to that place.
	Position *int
	// Parent is the for-each whose body the step is in, invalid for top level
	// (IMM-3217). SetParent says it is to be written; otherwise the step keeps
	// the parent it has when the lock is held. A move to another scope drops the
	// step's links that would cross scopes.
	Parent    pgtype.UUID
	SetParent bool
	// Yield is the step's yield flag to write (IMM-3222): the caller sends the
	// value to keep. With the parent the step has when the lock is held, a
	// top-level step that would yield is errYieldTopLevel.
	Yield bool
	// ReplaceBody deletes the for-each's body steps (their nested bodies,
	// answers and links cascade, as on delete) in the same transaction, before
	// the rest of the change is checked and written (IMM-3239). With CallWorkflow
	// set it turns a body into a call atomically: no state between the two
	// lacks both. The caller sends it only for a for_each with a callee.
	ReplaceBody bool
	// ExpectBody are the direct body step ids the caller believes the for-each
	// has (IMM-3239). With ReplaceBody, a body under the lock that is not this
	// set is errBodyChanged and nothing is written, so a stale editor cannot
	// delete a step someone else added.
	ExpectBody []pgtype.UUID
}

// workflowStepStore is what the API reads and writes through. Every write of
// positions (create, update, delete) runs under the workflow's row lock, so two
// of them never interleave. pgWorkflowStepStore is Postgres; a test uses a fake.
type workflowStepStore interface {
	GetOrganization(ctx context.Context, id pgtype.UUID) (sqlc.Organization, error)
	// GetWorkflow finds the workflow in the organization, or errWorkflowNotFound.
	GetWorkflow(ctx context.Context, org, id pgtype.UUID) (sqlc.Workflow, error)
	// List is the workflow's steps in order.
	List(ctx context.Context, org, workflow pgtype.UUID) ([]stepRow, error)
	Get(ctx context.Context, org, workflow, id pgtype.UUID) (stepRow, error)
	// Create appends the step with its answers (all new).
	Create(ctx context.Context, in createStepIn) (stepRow, error)
	// Update changes the step, moves it and replaces its answers as asked, in
	// one transaction. errStepPosition and errAnswerID are the caller's mistakes.
	Update(ctx context.Context, in changeStepIn) (stepRow, error)
	// Delete removes the step and closes the gap it leaves in the positions.
	Delete(ctx context.Context, org, workflow, id pgtype.UUID, actor string) error
	// SetLayout places the steps on the canvas and returns the workflow's steps
	// in order. All or nothing: errLayoutStep if any is not a step of the
	// workflow. It changes neither updated_at nor the order, so takes no lock.
	SetLayout(ctx context.Context, org, workflow pgtype.UUID, in []layoutIn) ([]stepRow, error)
	// The links between the steps (workflow_links.go).
	workflowLinkStore
	// The visual groups of the steps (workflow_groups.go).
	workflowGroupStore
}

type pgWorkflowStepStore struct {
	pool *pgxpool.Pool
	*sqlc.Queries
}

// locked runs f in a transaction that holds the workflow's row lock, which
// every write of the workflow's step positions takes first.
func (s pgWorkflowStepStore) locked(ctx context.Context, org, workflow pgtype.UUID, f func(q *sqlc.Queries) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	q := sqlc.New(tx)
	if _, err := q.LockWorkflowForUpdate(ctx, sqlc.LockWorkflowForUpdateParams{WorkflowID: workflow, OrganizationID: org}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return errWorkflowNotFound
		}
		return err
	}
	if err := f(q); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// isCalleeViolation is a foreign key violation on call_workflow_id: checkCallee
// runs outside the write's transaction, so the callee can be deleted in between.
func isCalleeViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23503" && pgErr.ConstraintName == "workflow_steps_call_workflow_id_fkey"
}

// stepErr maps a store error to the package's own.
func stepErr(err error) error {
	switch {
	case err == nil:
		return nil
	case isUniqueViolation(err):
		return errStepNameTaken
	case isCalleeViolation(err):
		return errCalleeGone
	case errors.Is(err, pgx.ErrNoRows):
		return errStepNotFound
	}
	return err
}

func (s pgWorkflowStepStore) GetWorkflow(ctx context.Context, org, id pgtype.UUID) (sqlc.Workflow, error) {
	w, err := s.Queries.GetWorkflow(ctx, sqlc.GetWorkflowParams{ID: id, OrganizationID: org})
	if errors.Is(err, pgx.ErrNoRows) {
		return w, errWorkflowNotFound
	}
	return w, err
}

// rows joins steps to their answers.
func rows(steps []sqlc.WorkflowStep, answers []sqlc.WorkflowStepAnswer) []stepRow {
	by := map[pgtype.UUID][]sqlc.WorkflowStepAnswer{}
	for _, a := range answers {
		by[a.StepID] = append(by[a.StepID], a)
	}
	out := make([]stepRow, 0, len(steps))
	for _, st := range steps {
		out = append(out, stepRow{WorkflowStep: st, Answers: by[st.ID]})
	}
	return out
}

func readSteps(ctx context.Context, q *sqlc.Queries, org, workflow pgtype.UUID) ([]stepRow, error) {
	steps, err := q.ListWorkflowSteps(ctx, sqlc.ListWorkflowStepsParams{WorkflowID: workflow, OrganizationID: org})
	if err != nil {
		return nil, err
	}
	answers, err := q.ListWorkflowStepAnswers(ctx, sqlc.ListWorkflowStepAnswersParams{WorkflowID: workflow, OrganizationID: org})
	if err != nil {
		return nil, err
	}
	return rows(steps, answers), nil
}

func readStep(ctx context.Context, q *sqlc.Queries, org, workflow, id pgtype.UUID) (stepRow, error) {
	all, err := readSteps(ctx, q, org, workflow)
	if err != nil {
		return stepRow{}, err
	}
	for _, r := range all {
		if r.ID == id {
			return r, nil
		}
	}
	return stepRow{}, errStepNotFound
}

func (s pgWorkflowStepStore) List(ctx context.Context, org, workflow pgtype.UUID) ([]stepRow, error) {
	return readSteps(ctx, s.Queries, org, workflow)
}

func (s pgWorkflowStepStore) Get(ctx context.Context, org, workflow, id pgtype.UUID) (stepRow, error) {
	return readStep(ctx, s.Queries, org, workflow, id)
}

// moveOrder is ids with id taken out and put back at place to, the others
// keeping their order: errStepPosition if to is not a place of the list.
func moveOrder(ids []pgtype.UUID, id pgtype.UUID, to int) ([]pgtype.UUID, error) {
	if to < 0 || to >= len(ids) {
		return nil, errStepPosition
	}
	rest := make([]pgtype.UUID, 0, len(ids))
	found := false
	for _, x := range ids {
		if x == id {
			found = true
			continue
		}
		rest = append(rest, x)
	}
	if !found {
		return nil, errStepNotFound
	}
	return append(rest[:to], append([]pgtype.UUID{id}, rest[to:]...)...), nil
}

// checkStepScope holds the body rules of ADR 0006 section 3.1 (IMM-3217) over
// all, the workflow's steps as read under its lock. id is the step written (not
// in all yet on create); kind, callee, parent and group are what it will have.
// The parent must be a for_each of this workflow with no called workflow, and
// not the step itself or one of the step's descendants; a for_each with body
// steps calls no workflow; and the other members of the step's group are in its
// scope. A workflow with no body steps passes every rule as before. A step that
// yields must be in a body (IMM-3222), whatever its kind.
//
// Bodies nest at most maxBodyDepth deep (IMM-3240), as the editor and the
// importer hold, so every saved workflow exports to a file that imports: a
// write that puts the step, or the deepest step of its own body, deeper than
// that is refused. A row saved before the cap that is already deeper can still
// be changed, as long as the write does not make it deeper (deep_body warns
// about it).
func checkStepScope(all []stepRow, id pgtype.UUID, kind string, callee, parent, group pgtype.UUID, yield bool) error {
	if yield && !parent.Valid {
		return errYieldTopLevel
	}
	by := make(map[pgtype.UUID]*stepRow, len(all))
	for i := range all {
		by[all[i].ID] = &all[i]
	}
	if parent.Valid {
		p := by[parent]
		switch {
		case parent == id:
			return errParentCycle
		case p == nil:
			return errParentNotFound
		case p.Kind != kindForEach:
			return errParentNotForEach
		case p.CallWorkflowID.Valid:
			return errParentCalls
		}
		// Walk up from the parent: meeting the step means the move puts it
		// under its own body.
		seen := map[pgtype.UUID]bool{}
		for at := parent; at.Valid && !seen[at]; {
			if at == id {
				return errParentCycle
			}
			seen[at] = true
			r := by[at]
			if r == nil {
				break
			}
			at = r.ParentStepID
		}
		if d := bodyDepth(by, parent) + 1 + bodyHeight(all, id); d > maxBodyDepth {
			cur := 0
			if r := by[id]; r != nil && r.ParentStepID.Valid {
				cur = bodyDepth(by, r.ParentStepID) + 1 + bodyHeight(all, id)
			}
			if d > cur {
				return errBodyTooDeep
			}
		}
	}
	if kind == kindForEach && callee.Valid {
		for _, r := range all {
			if r.ParentStepID == id {
				return errBodyAndCall
			}
		}
	}
	if group.Valid {
		for _, r := range all {
			if r.ID != id && r.GroupID == group && r.ParentStepID != parent {
				return errGroupScope
			}
		}
	}
	return nil
}

// bodyDepth is how many for-each bodies hold the step id (IMM-3240): 0 for a
// top-level step. A parent cycle, which the store refuses, stops the walk.
func bodyDepth(by map[pgtype.UUID]*stepRow, id pgtype.UUID) int {
	d := 0
	seen := map[pgtype.UUID]bool{}
	for r := by[id]; r != nil && r.ParentStepID.Valid && !seen[r.ID]; r = by[r.ParentStepID] {
		seen[r.ID] = true
		d++
	}
	return d
}

// bodyHeight is how many bodies deep the steps under id go (IMM-3240): 0 for
// a step with no body steps.
func bodyHeight(all []stepRow, id pgtype.UUID) int {
	kids := map[pgtype.UUID][]pgtype.UUID{}
	for _, r := range all {
		if r.ParentStepID.Valid {
			kids[r.ParentStepID] = append(kids[r.ParentStepID], r.ID)
		}
	}
	seen := map[pgtype.UUID]bool{}
	var height func(pgtype.UUID) int
	height = func(at pgtype.UUID) int {
		if seen[at] {
			return 0
		}
		seen[at] = true
		h := 0
		for _, k := range kids[at] {
			h = max(h, 1+height(k))
		}
		return h
	}
	return height(id)
}

func (s pgWorkflowStepStore) Create(ctx context.Context, in createStepIn) (stepRow, error) {
	var out stepRow
	err := s.locked(ctx, in.Organization, in.Workflow, func(q *sqlc.Queries) error {
		if in.Parent.Valid || in.Yield || len(promotedFields(in.OutputFields)) > 0 {
			all, err := readSteps(ctx, q, in.Organization, in.Workflow)
			if err != nil {
				return err
			}
			if err := checkStepScope(all, in.ID, in.Kind, in.CallWorkflow, in.Parent, pgtype.UUID{}, in.Yield); err != nil {
				return err
			}
			if err := lockedStepVariables(ctx, q, in.Organization, in.Workflow, all, in.ID, in.OutputFields, in.Yield); err != nil {
				return err
			}
		}
		ml, mr, cl := resourceText(in.Resources)
		st, err := q.InsertWorkflowStep(ctx, sqlc.InsertWorkflowStepParams{ID: in.ID, WorkflowID: in.Workflow, OrganizationID: in.Organization,
			Kind: in.Kind, Name: in.Name, Prompt: in.Prompt, SkillName: in.Skill, ProfileName: in.Profile, MemoryLimit: ml, MemoryRequest: mr, CpuLimit: cl,
			CallWorkflowID: in.CallWorkflow, InputMap: inputMapJSON(in.InputMap), ListPath: in.ListPath, Concurrency: concurrencyOf(in.Concurrency), JoinRule: joinRuleOf(in.JoinRule), OutputFields: outputFieldsJSON(in.OutputFields), ShowOutputs: showOutputsJSON(in.ShowOutputs), ParentStepID: in.Parent, Yield: in.Yield, CreatedBy: in.Actor})
		if err != nil {
			return err
		}
		if err := insertAnswers(ctx, q, in.Organization, in.Workflow, st.ID, in.Answers, 0); err != nil {
			return err
		}
		if err := q.TouchWorkflow(ctx, sqlc.TouchWorkflowParams{ID: in.Workflow, OrganizationID: in.Organization, UpdatedBy: in.Actor}); err != nil {
			return err
		}
		out, err = readStep(ctx, q, in.Organization, in.Workflow, st.ID)
		return err
	})
	return out, stepErr(err)
}

// concurrencyOf is the stored concurrency: 0 (not given) is 1.
func concurrencyOf(n int) int16 {
	if n < 1 {
		return 1
	}
	return int16(n)
}

// joinRuleOf is the stored join rule: "" (not given) is all_succeed (IMM-3193).
func joinRuleOf(r string) string {
	if r == "" {
		return joinAllSucceed
	}
	return r
}

// inputMapJSON is the stored form of a step's input mapping.
func inputMapJSON(m map[string]string) []byte {
	if m == nil {
		m = map[string]string{}
	}
	b, _ := json.Marshal(m) // a map of strings cannot fail
	return b
}

// inputMapOf reads the stored form; a damaged value is no mapping.
func inputMapOf(raw []byte) map[string]string {
	out := map[string]string{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &out)
	}
	if out == nil {
		out = map[string]string{}
	}
	return out
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// insertAnswers adds the entries as new answers, at their index in the list
// (first is the index of the first entry given).
func insertAnswers(ctx context.Context, q *sqlc.Queries, org, workflow, step pgtype.UUID, in []answerIn, first int) error {
	for i, a := range in {
		id, err := newUUID()
		if err != nil {
			return err
		}
		if _, err := q.InsertWorkflowStepAnswer(ctx, sqlc.InsertWorkflowStepAnswerParams{ID: id, StepID: step, WorkflowID: workflow, OrganizationID: org, Label: a.Label, Condition: deref(a.Condition), Position: int32(first + i)}); err != nil {
			return err
		}
	}
	return nil
}

func (s pgWorkflowStepStore) Update(ctx context.Context, in changeStepIn) (stepRow, error) {
	var out stepRow
	err := s.locked(ctx, in.Organization, in.Workflow, func(q *sqlc.Queries) error {
		// Read under the lock: the order a move is computed from is the one
		// nothing else can change before this commits.
		all, err := readSteps(ctx, q, in.Organization, in.Workflow)
		if err != nil {
			return err
		}
		var cur *stepRow
		ids := make([]pgtype.UUID, 0, len(all))
		for i := range all {
			ids = append(ids, all[i].ID)
			if all[i].ID == in.ID {
				cur = &all[i]
			}
		}
		if cur == nil {
			return errStepNotFound
		}
		if in.ReplaceBody {
			// Body to call form in one transaction (IMM-3239): the body goes
			// first, then the order and the rules are read again without it.
			if err := checkExpectBody(all, in.ID, in.ExpectBody); err != nil {
				return err
			}
			if all, err = dropBody(ctx, q, in.Organization, in.Workflow, all, in.ID); err != nil {
				return err
			}
			ids = ids[:0]
			for i := range all {
				ids = append(ids, all[i].ID)
				if all[i].ID == in.ID {
					cur = &all[i]
				}
			}
		}
		if in.Position != nil {
			order, err := moveOrder(ids, in.ID, *in.Position)
			if err != nil {
				return err
			}
			if _, err := q.ReorderWorkflowSteps(ctx, sqlc.ReorderWorkflowStepsParams{Ids: order, WorkflowID: in.Workflow, OrganizationID: in.Organization}); err != nil {
				return err
			}
		}
		group := cur.GroupID
		if in.SetGroup {
			group = in.Group
		}
		if group.Valid && group != cur.GroupID {
			if _, err := q.GetWorkflowStepGroup(ctx, sqlc.GetWorkflowStepGroupParams{ID: group, WorkflowID: in.Workflow, OrganizationID: in.Organization}); err != nil {
				return groupErr(err)
			}
		}
		parent := cur.ParentStepID
		if in.SetParent {
			parent = in.Parent
		}
		if err := checkStepScope(all, in.ID, cur.Kind, in.CallWorkflow, parent, group, in.Yield); err != nil {
			return err
		}
		if !cur.ParentStepID.Valid && parent.Valid {
			// A top-level step moving into a body hands on the section it
			// starts, or drops it (IMM-3258).
			if err := reanchorSections(ctx, q, in.Organization, in.Workflow, all, func(id pgtype.UUID) bool { return id == in.ID }); err != nil {
				return err
			}
		}
		// The fields' answers are settled again against the answers as they
		// are under the lock (IMM-3195): one removed since the caller read the
		// step takes its fields with it (IMM-3198).
		if in.OutputFields, err = lockedFieldAnswers(*cur, in); err != nil {
			return err
		}
		if err := lockedStepVariables(ctx, q, in.Organization, in.Workflow, all, in.ID, in.OutputFields, in.Yield); err != nil {
			return err
		}
		ml, mr, cl := resourceText(in.Resources)
		if _, err := q.UpdateWorkflowStep(ctx, sqlc.UpdateWorkflowStepParams{ID: in.ID, WorkflowID: in.Workflow, OrganizationID: in.Organization,
			Name: in.Name, Prompt: in.Prompt, SkillName: in.Skill, ProfileName: in.Profile, MemoryLimit: ml, MemoryRequest: mr, CpuLimit: cl, GroupID: group,
			CallWorkflowID: in.CallWorkflow, InputMap: inputMapJSON(in.InputMap), ListPath: in.ListPath, Concurrency: concurrencyOf(in.Concurrency), JoinRule: joinRuleOf(in.JoinRule), OutputFields: outputFieldsJSON(in.OutputFields), ShowOutputs: showOutputsJSON(in.ShowOutputs), ParentStepID: parent, Yield: in.Yield, UpdatedBy: in.Actor}); err != nil {
			return err
		}
		if parent != cur.ParentStepID {
			// A move to another scope drops the links that would now cross
			// scopes, in the same transaction (ADR 0006 section 3.2).
			if _, err := q.DeleteWorkflowStepLinksAcrossScopes(ctx, sqlc.DeleteWorkflowStepLinksAcrossScopesParams{StepID: in.ID, WorkflowID: in.Workflow, OrganizationID: in.Organization}); err != nil {
				return err
			}
		}
		if in.SetAnswers {
			if err := setAnswers(ctx, q, in.Organization, in.Workflow, *cur, in.Answers); err != nil {
				return err
			}
		}
		if err := q.TouchWorkflow(ctx, sqlc.TouchWorkflowParams{ID: in.Workflow, OrganizationID: in.Organization, UpdatedBy: in.Actor}); err != nil {
			return err
		}
		out, err = readStep(ctx, q, in.Organization, in.Workflow, in.ID)
		return err
	})
	return out, stepErr(err)
}

// checkExpectBody is errBodyChanged unless the direct body step ids of the
// for-each id in all are exactly expect, in any order (IMM-3239). Nested steps
// go with their parents, so only the direct body is compared.
func checkExpectBody(all []stepRow, id pgtype.UUID, expect []pgtype.UUID) error {
	want := map[pgtype.UUID]bool{}
	for _, e := range expect {
		want[e] = true
	}
	have := 0
	for _, r := range all {
		if r.ParentStepID != id {
			continue
		}
		if !want[r.ID] {
			return errBodyChanged
		}
		have++
	}
	if have != len(want) {
		return errBodyChanged
	}
	return nil
}

// dropBody deletes the direct body steps of the for-each id, which takes their
// nested bodies, answers and links with them by the foreign keys' cascade (as
// Delete does), closes the gaps in the positions, and returns the workflow's
// steps read again (IMM-3239). The caller holds the workflow's lock. A for-each
// with no body is left as it is, so a retried PATCH is harmless.
func dropBody(ctx context.Context, q *sqlc.Queries, org, workflow pgtype.UUID, all []stepRow, id pgtype.UUID) ([]stepRow, error) {
	dropped := false
	for _, r := range all {
		if r.ParentStepID != id {
			continue
		}
		if _, err := q.DeleteWorkflowStep(ctx, sqlc.DeleteWorkflowStepParams{ID: r.ID, WorkflowID: workflow, OrganizationID: org}); err != nil {
			return nil, err
		}
		dropped = true
	}
	if !dropped {
		return all, nil
	}
	if err := q.CompactWorkflowSteps(ctx, sqlc.CompactWorkflowStepsParams{WorkflowID: workflow, OrganizationID: org}); err != nil {
		return nil, err
	}
	return readSteps(ctx, q, org, workflow)
}

// lockedStepVariables holds the variable rules (IMM-3233) for the step id
// about to have fields and yield, against all, the steps read under the
// workflow's lock, and the workflow's inputs read in the same transaction. A
// step that promotes nothing and yields nothing reads no inputs.
func lockedStepVariables(ctx context.Context, q *sqlc.Queries, org, workflow pgtype.UUID, all []stepRow, id pgtype.UUID, fields []OutputField, yield bool) error {
	if len(promotedFields(fields)) == 0 {
		return nil
	}
	w, err := q.GetWorkflow(ctx, sqlc.GetWorkflowParams{ID: workflow, OrganizationID: org})
	if err != nil {
		return err
	}
	return checkStepVariables(all, inputsOf(w.Inputs), id, fields, yield)
}

// keptAnswerIDs are the ids of cur's answers (before) and of those the change
// leaves it (after): the kept ids of in.Answers when it sets them, otherwise
// all of cur's (IMM-3195).
func keptAnswerIDs(cur stepRow, in changeStepIn) (before, after []string) {
	for _, a := range cur.Answers {
		before = append(before, uuidString(a.ID))
	}
	if !in.SetAnswers {
		return before, before
	}
	for _, a := range in.Answers {
		if a.ID.Valid {
			after = append(after, uuidString(a.ID))
		}
	}
	return before, after
}

// lockedFieldAnswers settles in's fields against cur, the step as read under
// the workflow's lock (IMM-3198). An id is known if it is one of cur's answers
// or was one when the caller read the step (in.ReadAnswerIDs), so a sent field
// naming an answer another patch removed in between is pruned with it, and
// only an id that was never one of the step's answers is a 422.
func lockedFieldAnswers(cur stepRow, in changeStepIn) ([]OutputField, error) {
	before, after := keptAnswerIDs(cur, in)
	known := append(append(make([]string, 0, len(before)+len(in.ReadAnswerIDs)), before...), in.ReadAnswerIDs...)
	return settleFieldAnswers(in.OutputFields, known, after, in.SetOutputFields, cur.Kind == kindApproval)
}

// schemaAnswers are answers as a run's snapshot has them, for building the
// step's reply schema before it is stored (IMM-3195). A new answer has no id.
func schemaAnswers(in []answerIn) []StepAnswer {
	out := make([]StepAnswer, 0, len(in))
	for _, a := range in {
		id := ""
		if a.ID.Valid {
			id = uuidString(a.ID)
		}
		out = append(out, StepAnswer{ID: id, Label: a.Label})
	}
	return out
}

// setAnswers makes the step's answers the list given: an entry with an id keeps
// that answer under a new label and place, one without is added, and an answer
// the list leaves out is removed. An id that is not one of the step's is
// errAnswerID.
func setAnswers(ctx context.Context, q *sqlc.Queries, org, workflow pgtype.UUID, step stepRow, in []answerIn) error {
	have := map[pgtype.UUID]bool{}
	for _, a := range step.Answers {
		have[a.ID] = true
	}
	var keep []pgtype.UUID
	var labels []string
	var places []int32
	var conds []string
	var sets []bool
	var added []answerIn
	var addedAt []int
	for i, a := range in {
		if !a.ID.Valid {
			added, addedAt = append(added, a), append(addedAt, i)
			continue
		}
		if !have[a.ID] {
			return errAnswerID
		}
		keep, labels, places = append(keep, a.ID), append(labels, a.Label), append(places, int32(i))
		conds, sets = append(conds, deref(a.Condition)), append(sets, a.Condition != nil)
	}
	if keep == nil {
		keep = []pgtype.UUID{}
	}
	if err := q.DeleteWorkflowStepAnswersExcept(ctx, sqlc.DeleteWorkflowStepAnswersExceptParams{StepID: step.ID, Keep: keep, WorkflowID: workflow, OrganizationID: org}); err != nil {
		return err
	}
	if len(keep) > 0 {
		// The label index is checked per row, so park the labels first: two
		// answers may swap names.
		if err := q.ParkWorkflowStepAnswers(ctx, sqlc.ParkWorkflowStepAnswersParams{StepID: step.ID, WorkflowID: workflow, OrganizationID: org}); err != nil {
			return err
		}
		if _, err := q.SetWorkflowStepAnswers(ctx, sqlc.SetWorkflowStepAnswersParams{StepID: step.ID, WorkflowID: workflow, OrganizationID: org, Ids: keep, Labels: labels, Positions: places, Conditions: conds, SetConditions: sets}); err != nil {
			return err
		}
	}
	for j, a := range added {
		if err := insertAnswers(ctx, q, org, workflow, step.ID, []answerIn{a}, addedAt[j]); err != nil {
			return err
		}
	}
	return nil
}

func (s pgWorkflowStepStore) SetLayout(ctx context.Context, org, workflow pgtype.UUID, in []layoutIn) ([]stepRow, error) {
	ids, xs, ys := make([]pgtype.UUID, 0, len(in)), make([]float64, 0, len(in)), make([]float64, 0, len(in))
	for _, e := range in {
		ids, xs, ys = append(ids, e.ID), append(xs, e.X), append(ys, e.Y)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	q := sqlc.New(tx)
	n, err := q.SetWorkflowStepLayout(ctx, sqlc.SetWorkflowStepLayoutParams{WorkflowID: workflow, OrganizationID: org, Ids: ids, Xs: xs, Ys: ys})
	if err != nil {
		return nil, err
	}
	if int(n) != len(in) {
		return nil, errLayoutStep
	}
	out, err := readSteps(ctx, q, org, workflow)
	if err != nil {
		return nil, err
	}
	return out, tx.Commit(ctx)
}

func (s pgWorkflowStepStore) Delete(ctx context.Context, org, workflow, id pgtype.UUID, actor string) error {
	return stepErr(s.locked(ctx, org, workflow, func(q *sqlc.Queries) error {
		// The section the step starts moves to the next top-level step, or is
		// dropped, before the step goes (IMM-3258).
		all, err := readSteps(ctx, q, org, workflow)
		if err != nil {
			return err
		}
		if err := reanchorSections(ctx, q, org, workflow, all, func(x pgtype.UUID) bool { return x == id }); err != nil {
			return err
		}
		n, err := q.DeleteWorkflowStep(ctx, sqlc.DeleteWorkflowStepParams{ID: id, WorkflowID: workflow, OrganizationID: org})
		if err != nil {
			return err
		}
		if n == 0 {
			return errStepNotFound
		}
		if err := q.CompactWorkflowSteps(ctx, sqlc.CompactWorkflowStepsParams{WorkflowID: workflow, OrganizationID: org}); err != nil {
			return err
		}
		return q.TouchWorkflow(ctx, sqlc.TouchWorkflowParams{ID: workflow, OrganizationID: org, UpdatedBy: actor})
	}))
}

// WorkflowStepAPI serves the workflow step routes.
type WorkflowStepAPI struct {
	store workflowStepStore
	// options reads the skill and profile names the step editor offers (IMM-3107).
	options stepOptionStore
	log     *zap.Logger
	// bounds is what a save's pod limits are held to (IMM-3094); nil holds
	// them to the driver's defaults.
	bounds ResourceBounds
}

// WithResourceBounds holds the pod limits a step sets to the image's and the
// install ceiling (ResourceCeilingAPI.Bounds).
func (a *WorkflowStepAPI) WithResourceBounds(b ResourceBounds) *WorkflowStepAPI {
	a.bounds = b
	return a
}

// NewWorkflowStepAPI returns the handlers. pool is used only when a handler
// runs, so the OpenAPI command passes nil.
func NewWorkflowStepAPI(pool *pgxpool.Pool, log *zap.Logger) *WorkflowStepAPI {
	if log == nil {
		log = zap.NewNop()
	}
	a := &WorkflowStepAPI{log: log.With(zap.String("scope", logging.ScopeAPI))}
	if pool != nil {
		a.store = pgWorkflowStepStore{pool: pool, Queries: sqlc.New(pool)}
		a.options = pgStepOptionStore{sqlc.New(pool)}
	}
	return a
}

// WorkflowStep is a step as the API shows it.
type WorkflowStep struct {
	ID             string            `json:"id" format:"uuid"`
	WorkflowID     string            `json:"workflow_id" format:"uuid" doc:"The workflow the step belongs to."`
	Kind           string            `json:"kind" enum:"prompt,join,sub_workflow,for_each,approval" doc:"What the step does: prompt (a session sends the prompt to an agent), join (waits for the parallel branches of a split), sub_workflow (runs the called workflow as a step), for_each (runs the called workflow once per item of a list) or approval (waits for a person to answer; its prompt is the message they see). Fixed when the step is created."`
	Name           string            `json:"name" doc:"The step's name: 1 to 100 characters, no leading or trailing space. Unique in the workflow, ignoring case."`
	Prompt         string            `json:"prompt" doc:"The prompt the step sends to the agent harness, at most 20000 characters; empty while the step is a draft."`
	Answers        []StepAnswer      `json:"answers" doc:"The answers the step declares, in order. Every step also has an implicit Any output, the fall-through when no declared answer is chosen; it is not listed here and may not be declared."`
	Skill          string            `json:"skill" doc:"The name of a skill the step's prompt invokes, or empty for none. Resolved when the workflow runs, against the running project's skills (project, then organization, then install); the server does not check that it exists."`
	Profile        string            `json:"profile" doc:"The name of the profile the step runs on, or empty for the project default. Resolved when the workflow runs, through the running project's profiles (project, then organization, then install); the server does not check that it exists."`
	MemoryLimit    string            `json:"memory_limit" doc:"The memory limit of the step's pod, a Kubernetes quantity such as 6Gi. Empty means the profile's, else the image's (or the driver's default)."`
	MemoryRequest  string            `json:"memory_request" doc:"The memory request of the step's pod. Empty means the profile's, else the image's (or the driver's default)."`
	CPULimit       string            `json:"cpu_limit" doc:"The cpu limit of the step's pod, a Kubernetes quantity such as 2 or 1500m. Empty means the profile's, else the image's (or the driver's default)."`
	CallWorkflowID *string           `json:"call_workflow_id" nullable:"true" format:"uuid" doc:"The workflow a sub_workflow or for_each step runs; null when none is set, or when the workflow it called was deleted (the step then blocks a run). Always null on the other kinds."`
	InputMap       map[string]string `json:"input_map" doc:"For sub_workflow and for_each: each input name of the called workflow mapped to a template, text with {{input}}, {{steps.<step>.<path>}}, and in a for_each {{item}}, {{item.<path>}} and {{item_index}} expressions. Empty on the other kinds."`
	ListPath       string            `json:"list_path" doc:"For for_each: the bare path of the list to run over, such as steps.split.output.children, or a variable's name (IMM-3233); empty on the other kinds."`
	Concurrency    int               `json:"concurrency" doc:"For for_each: how many items run at once, 1 to 4 (1 runs them in list order); 1 on the other kinds."`
	JoinRule       string            `json:"join_rule" enum:"all_succeed,all_finish,first" doc:"For join: when it releases (IMM-3193). all_succeed waits for every branch of the split and fails the run if any failed; all_finish waits for every branch and carries on even if some failed; first carries on as soon as one branch reaches the join and cancels the branches still running. all_succeed on the other kinds."`
	ShowOutputs    []string          `json:"show_outputs" doc:"For approval steps: up to 10 bare paths to earlier outputs (steps.<step>.output, or one field of it), or a variable's name (IMM-3233), shown to the person beside the message. Empty on the other kinds."`
	OutputFields   []OutputField     `json:"output_fields" doc:"For prompt steps: the structured output the step declares, in order. Empty means free output: the agent may return any object. With fields, the engine asks the agent for exactly these, checks the reply and fails the step naming the field that is missing or of the wrong type. For an approval step: the values the person may fill in when answering (the output also holds their comment). Always empty on the other kinds."`
	GroupID        *string           `json:"group_id" format:"uuid" nullable:"true" doc:"The visual group the step is in (IMM-3170), or null for none. Groups do not change how a run executes."`
	ParentStepID   *string           `json:"parent_step_id" format:"uuid" nullable:"true" doc:"The for_each step whose inline body this step is in (IMM-3217, ADR 0006), or null for a top-level step. A scope is the top level or one body: links and group members stay within one scope."`
	Yield          bool              `json:"yield" doc:"Whether each finished execution of this body step appends an entry, {item_index, step, answer, output}, to its for_each's yields output (IMM-3222, ADR 0006 section 3.5). Any kind may yield; always false on a top-level step."`
	Position       int               `json:"position" doc:"The step's place in the workflow, counting from 0 with no gaps, across every scope. Each scope starts at its lowest-positioned step: a run starts at the lowest top-level step."`
	CanvasX        *float64          `json:"canvas_x" nullable:"true" doc:"The step card's x on the graph editor's canvas, from -100000 to 100000, or null when it has not been placed (the editor lays it out). Separate from position, which is the order and marks the first step."`
	CanvasY        *float64          `json:"canvas_y" nullable:"true" doc:"The step card's y on the canvas; null exactly when canvas_x is."`
	CreatedBy      string            `json:"created_by" doc:"The OIDC subject of the person who created it."`
	UpdatedBy      string            `json:"updated_by" doc:"The OIDC subject of the person who last changed it."`
	CreatedAt      time.Time         `json:"created_at"`
	UpdatedAt      time.Time         `json:"updated_at"`
}

// StepAnswer is one declared answer. Its id is stable: a rename keeps it, and
// the links between steps (IMM-2030) refer to it.
type StepAnswer struct {
	ID        string `json:"id" format:"uuid"`
	Label     string `json:"label" doc:"1 to 50 characters, no leading or trailing space, never Any (in any case), unique in the step ignoring case."`
	Condition string `json:"condition" doc:"The text telling the agent when to pick this answer: at most 1000 characters, empty when there is none."`
}

// AnswerInput is one entry of the answers a caller sends.
type AnswerInput struct {
	ID        string                    `json:"id,omitempty" required:"false" format:"uuid" doc:"The id of an existing answer of this step, to keep it under this label and at this place in the list; 422 for an id that is not one of the step's. Omit for a new answer."`
	Label     string                    `json:"label" doc:"The answer's label: 1 to 50 characters once trimmed, never Any (in any case), no two alike in the list ignoring case."`
	Condition OmittableNullable[string] `json:"condition,omitempty" required:"false" doc:"When to pick this answer, for the agent: at most 1000 characters once trimmed, no NUL character. Omitted keeps the stored condition of an answer that has an id, and is none for a new answer. Null or an empty string clears it."`
}

func workflowStepOut(s stepRow) WorkflowStep {
	answers := make([]StepAnswer, 0, len(s.Answers))
	for _, a := range s.Answers {
		answers = append(answers, StepAnswer{ID: uuidString(a.ID), Label: a.Label, Condition: a.Condition})
	}
	var cx, cy *float64
	if s.CanvasX.Valid && s.CanvasY.Valid {
		cx, cy = &s.CanvasX.Float64, &s.CanvasY.Float64
	}
	var callee *string
	if s.CallWorkflowID.Valid {
		c := uuidString(s.CallWorkflowID)
		callee = &c
	}
	var gid *string
	if s.GroupID.Valid {
		g := uuidString(s.GroupID)
		gid = &g
	}
	var parent *string
	if s.ParentStepID.Valid {
		p := uuidString(s.ParentStepID)
		parent = &p
	}
	return WorkflowStep{
		GroupID: gid, ParentStepID: parent, Yield: s.Yield, CanvasX: cx, CanvasY: cy,
		Kind: s.Kind, CallWorkflowID: callee, InputMap: inputMapOf(s.InputMap), ListPath: s.ListPath, Concurrency: int(s.Concurrency), JoinRule: joinRuleOf(s.JoinRule), OutputFields: outputFieldsOf(s.OutputFields), ShowOutputs: showOutputsOf(s.ShowOutputs),
		ID: uuidString(s.ID), WorkflowID: uuidString(s.WorkflowID), Name: s.Name, Prompt: s.Prompt, Answers: answers,
		Skill: s.SkillName, Profile: s.ProfileName, MemoryLimit: s.MemoryLimit.String, MemoryRequest: s.MemoryRequest.String, CPULimit: s.CpuLimit.String, Position: int(s.Position), CreatedBy: s.CreatedBy, UpdatedBy: s.UpdatedBy,
		CreatedAt: s.CreatedAt.Time, UpdatedAt: s.UpdatedAt.Time,
	}
}

// WorkflowStepOutput is one step.
type WorkflowStepOutput struct {
	Status int
	Body   struct {
		Step WorkflowStep `json:"step"`
	}
}

// ListWorkflowStepsOutput is a workflow's steps in order.
type ListWorkflowStepsOutput struct {
	Body struct {
		Steps []WorkflowStep `json:"steps"`
	}
}

// WorkflowStepsInput names a workflow's steps.
type WorkflowStepsInput struct {
	OrgID      string `path:"orgID" doc:"The organization's id or its slug."`
	WorkflowID string `path:"workflowID" format:"uuid" doc:"The workflow's id."`
}

// WorkflowStepInput names one step.
type WorkflowStepInput struct {
	OrgID      string `path:"orgID" doc:"The organization's id or its slug."`
	WorkflowID string `path:"workflowID" format:"uuid" doc:"The workflow's id."`
	StepID     string `path:"stepID" format:"uuid" doc:"The step's id."`
}

// CreateWorkflowStepInput is the request of POST .../workflows/{workflowID}/steps.
type CreateWorkflowStepInput struct {
	OrgID      string `path:"orgID" doc:"The organization's id or its slug."`
	WorkflowID string `path:"workflowID" format:"uuid" doc:"The workflow's id."`
	Body       struct {
		Kind           string            `json:"kind,omitempty" required:"false" enum:"prompt,join,sub_workflow,for_each,approval" doc:"The step's kind, fixed from now on. Omitted is prompt. A join and a for_each step take no prompt, skill, profile, resources or answers; a join takes no called workflow, mapping or list either. An approval step takes a prompt (its message), at least one answer, show_outputs and output_fields, and no skill, profile or resources."`
		Name           string            `json:"name" doc:"The step's name: 1 to 100 characters once trimmed. 409 if the workflow already has a step of that name, ignoring case."`
		Prompt         string            `json:"prompt,omitempty" required:"false" doc:"At most 20000 characters. Omitted is empty."`
		Answers        []AnswerInput     `json:"answers,omitempty" required:"false" doc:"The answers the step declares, in order: at most 20, each a new answer (an id is 422 on a new step), none named Any (any case), no two alike ignoring case. Omitted is none."`
		Skill          string            `json:"skill,omitempty" required:"false" doc:"The name of a skill the step invokes: lowercase letters, digits and single hyphens, at most 64 characters. Omitted is none."`
		Profile        string            `json:"profile,omitempty" required:"false" doc:"The name of the profile the step runs on: lowercase letters, digits and single hyphens, at most 64 characters. Omitted is the project default."`
		MemoryLimit    string            `json:"memory_limit,omitempty" required:"false" maxLength:"32" doc:"Optional memory limit of the step's pod, a Kubernetes quantity at most 8Gi (IMM-3094). It overrides the profile's, which overrides the image's. Omitted keeps those."`
		MemoryRequest  string            `json:"memory_request,omitempty" required:"false" maxLength:"32" doc:"Optional memory request of the step's pod, a Kubernetes quantity no more than the memory limit (the driver's default, 2Gi, when none is set on the step)."`
		CPULimit       string            `json:"cpu_limit,omitempty" required:"false" maxLength:"32" doc:"Optional cpu limit of the step's pod, a Kubernetes quantity at most 4."`
		CallWorkflowID string            `json:"call_workflow_id,omitempty" required:"false" format:"uuid" doc:"sub_workflow and for_each only: the workflow to run. It must be a workflow of this organization (422 otherwise). It may be this workflow itself or any other; nothing refuses a cycle, a run-time depth cap of 5 bounds it."`
		InputMap       map[string]string `json:"input_map,omitempty" required:"false" doc:"sub_workflow and for_each only: at most 20 entries, each key an input name (a lowercase letter, then lowercase letters, digits and underscores), each value a template of at most 2000 characters. 422 for a template that is not well formed."`
		ListPath       string            `json:"list_path,omitempty" required:"false" maxLength:"500" doc:"for_each only: the bare path of the list, steps.<step>.<path> with the step named as a slug (Assess size is assess_size), or a variable's name (IMM-3233), no braces."`
		Concurrency    int               `json:"concurrency,omitempty" required:"false" minimum:"1" maximum:"4" doc:"for_each only: how many items run at once, 1 to 4. Omitted is 1."`
		JoinRule       string            `json:"join_rule,omitempty" required:"false" doc:"join only (422 on the other kinds, unless all_succeed): all_succeed, all_finish or first (IMM-3193); 422 for another value. Omitted is all_succeed."`
		OutputFields   []OutputField     `json:"output_fields,omitempty" required:"false" doc:"Prompt and approval steps only (422 on the other kinds): the structured output the step declares, or the values a person fills in at the gate, at most 20 fields; see the field's own rules. A gate may not declare a field named comment (its output has one already). Omitted is none, which keeps the free output."`
		ShowOutputs    []string          `json:"show_outputs,omitempty" required:"false" doc:"Approval steps only (422 on the other kinds): at most 10 bare paths to earlier outputs, steps.<step>.output or one field of it, or a variable's name (IMM-3233), shown beside the message."`
		ParentStepID   string            `json:"parent_step_id,omitempty" required:"false" format:"uuid" doc:"The for_each step whose inline body the step joins (IMM-3217, ADR 0006). Omitted is top level. 422 if it is not a step of this workflow, not a for_each, or a for_each that calls a workflow (call_workflow_id set), and 422 if the step would be nested more than 4 bodies deep (IMM-3240). The step goes last in the workflow's order, like any new step."`
		Yield          bool              `json:"yield,omitempty" required:"false" doc:"Mark the step yield (IMM-3222): each finished execution appends an entry to its for_each's yields. Any kind may yield. 422 without parent_step_id: only a step inside a for-each body can yield. Omitted is false."`
	}
}

// PatchWorkflowStepInput is the request of PATCH .../steps/{stepID}.
type PatchWorkflowStepInput struct {
	OrgID      string `path:"orgID" doc:"The organization's id or its slug."`
	WorkflowID string `path:"workflowID" format:"uuid" doc:"The workflow's id."`
	StepID     string `path:"stepID" format:"uuid" doc:"The step's id."`
	Body       struct {
		Kind           Omittable[string]            `json:"kind,omitempty" required:"false" enum:"prompt,join,sub_workflow,for_each,approval" doc:"Omit to keep. A kind cannot change: sending the step's own kind is accepted, any other is 422 (delete the step and add a new one)."`
		Name           Omittable[string]            `json:"name,omitempty" required:"false" doc:"Omit to keep. Not null; the same rules as on create."`
		Prompt         OmittableNullable[string]    `json:"prompt,omitempty" required:"false" doc:"Omit to keep. Null or an empty string clears it."`
		Answers        Omittable[[]AnswerInput]     `json:"answers,omitempty" required:"false" doc:"Omit to keep. Not null; the whole new list, in order. An entry with an id keeps that answer (a rename or a move keeps its id), one without is added, and an answer of the step left out is removed. An id that is not one of the step's, or listed twice, is 422. An empty list removes every answer. Otherwise the rules are those of create."`
		Skill          OmittableNullable[string]    `json:"skill,omitempty" required:"false" doc:"Omit to keep. Null or an empty string clears it."`
		Profile        OmittableNullable[string]    `json:"profile,omitempty" required:"false" doc:"Omit to keep. Null or an empty string clears it (the project default)."`
		MemoryLimit    OmittableNullable[string]    `json:"memory_limit,omitempty" required:"false" maxLength:"32" doc:"Omit to keep. Null or an empty string clears it (the profile's, else the image's). Otherwise as on create. It applies to runs started afterwards."`
		MemoryRequest  OmittableNullable[string]    `json:"memory_request,omitempty" required:"false" maxLength:"32" doc:"Omit to keep. Null or an empty string clears it."`
		CPULimit       OmittableNullable[string]    `json:"cpu_limit,omitempty" required:"false" maxLength:"32" doc:"Omit to keep. Null or an empty string clears it."`
		CallWorkflowID OmittableNullable[string]    `json:"call_workflow_id,omitempty" required:"false" format:"uuid" doc:"Omit to keep. Null clears it (the step then blocks a run). Otherwise as on create."`
		InputMap       Omittable[map[string]string] `json:"input_map,omitempty" required:"false" doc:"Omit to keep. Not null; the whole new mapping. Otherwise as on create."`
		ListPath       OmittableNullable[string]    `json:"list_path,omitempty" required:"false" maxLength:"500" doc:"Omit to keep. Null or an empty string clears it. Otherwise as on create."`
		Concurrency    Omittable[int]               `json:"concurrency,omitempty" required:"false" minimum:"1" maximum:"4" doc:"Omit to keep. Not null. Otherwise as on create."`
		JoinRule       Omittable[string]            `json:"join_rule,omitempty" required:"false" doc:"Omit to keep. Not null. Otherwise as on create. It applies to runs started afterwards."`
		OutputFields   Omittable[[]OutputField]     `json:"output_fields,omitempty" required:"false" doc:"Omit to keep. Not null; the whole new declaration, in order (an empty list goes back to free output). Otherwise as on create. It applies to runs started afterwards."`
		ShowOutputs    Omittable[[]string]          `json:"show_outputs,omitempty" required:"false" doc:"Omit to keep. Not null; the whole new list. Approval steps only. Otherwise as on create."`
		GroupID        OmittableNullable[string]    `json:"group_id,omitempty" required:"false" format:"uuid" doc:"Omit to keep. Null puts the step in no group; otherwise the id of a group of this workflow (422 if it is not one). Groups are visual only (IMM-3170)."`
		Position       Omittable[int]               `json:"position,omitempty" required:"false" doc:"Omit to keep. Moves the step to this place in the list (0 is first); the steps it passes shift by one. 422 if it is not one of the workflow's places."`
		ParentStepID   OmittableNullable[string]    `json:"parent_step_id,omitempty" required:"false" format:"uuid" doc:"Omit to keep. Null moves the step to the top level; otherwise the for_each step whose body it moves into (IMM-3217). The rules of create apply, and 422 if the target is the step itself or in its own body. A move to another scope drops, in the same transaction, the step's links whose other end is now in another scope; its own body moves with it, and counts toward the depth cap of 4 (IMM-3240). 422 if the step is in a group whose other members are in another scope (send group_id null with the move)."`
		Yield          Omittable[bool]              `json:"yield,omitempty" required:"false" doc:"Omit to keep. Not null. true marks the step yield (IMM-3222); 422 if the step is not in a for-each body, including a move to the top level in this patch that does not also send yield false."`
		ReplaceBody    bool                         `json:"replace_body,omitempty" required:"false" doc:"Turn a for_each's body into a call in one transaction (IMM-3239). true deletes the for_each's body steps (their nested bodies, answers and links go with them, as on delete) and sets call_workflow_id, and whatever else the patch sends, under the workflow's lock; it fails or succeeds whole. 422 unless the step is a for_each and the patch sends a non-null call_workflow_id and expect_body. 409, with nothing changed, if the body under the lock is not expect_body. A for_each with no body is changed as without it, so a retry is safe. A position in the same patch is a place in the list without the body. Omitted or false keeps the rule that a for_each with body steps cannot call a workflow (422)."`
		ExpectBody     []string                     `json:"expect_body,omitempty" required:"false" doc:"With replace_body, required: the ids of the for_each's direct body steps the caller means to delete, [] for none (IMM-3239). Under the workflow's lock, if the for_each's direct body steps are not exactly these (in any order), the patch is 409 and nothing changes, so an editor that loaded the workflow before someone else added a body step cannot delete it. Nested steps go with their parents and are not listed. Ignored without replace_body."`
	}
}

func errNoSuchWorkflowStep() error { return huma.Error404NotFound("no such workflow step") }

func (a *WorkflowStepAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the workflow store failed; try again")
}

// route resolves an organization's workflow: the install organization is no
// organization to a workflow route, and a workflow of another organization is
// no workflow.
func (a *WorkflowStepAPI) route(ctx context.Context, rawOrg, rawWorkflow string) (org, workflow pgtype.UUID, err error) {
	org, err = parseUUID(rawOrg)
	if err != nil || !org.Valid || uuidString(org) == db.InstallOrganizationID {
		return org, workflow, errNoSuchOrganization()
	}
	if _, err := a.store.GetOrganization(ctx, org); errors.Is(err, pgx.ErrNoRows) {
		return org, workflow, errNoSuchOrganization()
	} else if err != nil {
		return org, workflow, a.internal(ctx, "read organization", err)
	}
	if workflow, err = parseWorkflowID(rawWorkflow); err != nil {
		return org, workflow, err
	}
	if _, err := a.store.GetWorkflow(ctx, org, workflow); errors.Is(err, errWorkflowNotFound) {
		return org, workflow, errNoSuchWorkflow()
	} else if err != nil {
		return org, workflow, a.internal(ctx, "read workflow", err)
	}
	return org, workflow, nil
}

func parseStepID(raw string) (pgtype.UUID, error) {
	u, err := parseUUID(raw)
	if err != nil || !u.Valid {
		return u, errNoSuchWorkflowStep()
	}
	return u, nil
}

func (a *WorkflowStepAPI) storeErr(ctx context.Context, what string, err error) error {
	switch {
	case errors.Is(err, errStepNameTaken):
		return huma.Error409Conflict("a step with that name already exists in this workflow")
	case errors.Is(err, errStepPosition):
		return huma.Error422UnprocessableEntity("position must be one of the workflow's places, from 0 to the number of steps less one")
	case errors.Is(err, errLayoutStep):
		return huma.Error422UnprocessableEntity("a layout entry names a step that is not in this workflow")
	case errors.Is(err, errAnswerID):
		return huma.Error422UnprocessableEntity("an answer id is not one of this step's answers")
	case errors.As(err, new(huma.StatusError)):
		// The store's own check of the fields' answers (IMM-3195).
		return err
	case errors.Is(err, errGroupNotFound):
		return huma.Error422UnprocessableEntity("group_id is not a group of this workflow")
	case errors.Is(err, errCalleeGone):
		return huma.Error422UnprocessableEntity("call_workflow_id is not a workflow of this organization")
	case errors.Is(err, errParentNotFound):
		return huma.Error422UnprocessableEntity("parent_step_id is not a step of this workflow")
	case errors.Is(err, errParentNotForEach):
		return huma.Error422UnprocessableEntity("parent_step_id must be a for_each step: only a for_each has a body")
	case errors.Is(err, errParentCalls):
		return huma.Error422UnprocessableEntity("parent_step_id is a for_each that calls a workflow: a for_each has either a called workflow or a body, not both")
	case errors.Is(err, errParentCycle):
		return huma.Error422UnprocessableEntity("a step cannot be moved into itself or into a step of its own body")
	case errors.Is(err, errBodyAndCall):
		return huma.Error422UnprocessableEntity("this for_each has body steps, so it cannot call a workflow: a for_each has either a called workflow or a body, not both")
	case errors.Is(err, errBodyChanged):
		return huma.Error409Conflict("the for_each's body changed since you loaded it (another step was added to it or removed from it): nothing was changed; reload the workflow and try again")
	case errors.Is(err, errYieldTopLevel):
		return huma.Error422UnprocessableEntity("only a step inside a for-each body can yield: send parent_step_id, or yield false")
	case errors.Is(err, errBodyTooDeep):
		return huma.Error422UnprocessableEntity("for-each bodies nest at most 4 deep: each body item is a child run, and a run tree has 5 depth levels; put this step in a shallower body, or have the for-each call a workflow")
	case errors.Is(err, errGroupScope):
		return huma.Error422UnprocessableEntity("a group's members must be in one scope (the top level or one for_each body): move the step out of its group, or the group's other steps with it")
	case errors.Is(err, errStepNotFound):
		return errNoSuchWorkflowStep()
	case errors.Is(err, errWorkflowNotFound):
		return errNoSuchWorkflow()
	}
	return a.internal(ctx, what, err)
}

// cleanStepName trims name and refuses a blank or over-long one.
func cleanStepName(name string) (string, error) {
	name = strings.TrimSpace(name)
	switch n := utf8.RuneCountInString(name); {
	case n == 0:
		return "", huma.Error422UnprocessableEntity("name must not be blank")
	case n > maxStepName:
		return "", huma.Error422UnprocessableEntity("name must be at most 100 characters")
	case hasNULChar(name):
		return "", huma.Error422UnprocessableEntity("name must not contain a NUL character")
	}
	return name, nil
}

func cleanStepPrompt(p string) (string, error) {
	switch {
	case utf8.RuneCountInString(p) > maxStepPrompt:
		return "", huma.Error422UnprocessableEntity("prompt must be at most 20000 characters")
	case hasNULChar(p):
		return "", huma.Error422UnprocessableEntity("prompt must not contain a NUL character")
	}
	return p, nil
}

// cleanStepAnswers trims each label and refuses the list if one is blank,
// over-long, "Any" in any case (every step already has that output) or
// repeats another ignoring case, if the list is over 20, or if an id is
// malformed or listed twice. The result is never nil. allowIDs false (a new
// step) refuses an id outright.
func cleanStepAnswers(raw []AnswerInput, allowIDs bool) ([]answerIn, error) {
	if len(raw) > maxStepAnswers {
		return nil, huma.Error422UnprocessableEntity("a step may declare at most 20 answers")
	}
	out := make([]answerIn, 0, len(raw))
	seen, ids := map[string]bool{}, map[pgtype.UUID]bool{}
	for _, in := range raw {
		a := strings.TrimSpace(in.Label)
		switch n := utf8.RuneCountInString(a); {
		case n == 0:
			return nil, huma.Error422UnprocessableEntity("an answer must not be blank")
		case n > maxStepAnswerLen:
			return nil, huma.Error422UnprocessableEntity("an answer must be at most 50 characters")
		case hasNULChar(a):
			return nil, huma.Error422UnprocessableEntity("an answer must not contain a NUL character")
		case strings.EqualFold(a, anyAnswer):
			return nil, huma.Error422UnprocessableEntity("\"Any\" is reserved: every step already has an Any output, so it is not declared as an answer")
		}
		key := strings.ToLower(a)
		if seen[key] {
			return nil, huma.Error422UnprocessableEntity("the answer " + a + " is declared twice (answers are compared ignoring case)")
		}
		seen[key] = true
		e := answerIn{Label: a}
		if in.Condition.Sent {
			c := ""
			if !in.Condition.Null {
				c = strings.TrimSpace(in.Condition.Value)
			}
			switch {
			case utf8.RuneCountInString(c) > maxAnswerCondition:
				return nil, huma.Error422UnprocessableEntity("an answer's condition must be at most 1000 characters")
			case hasNULChar(c):
				return nil, huma.Error422UnprocessableEntity("an answer's condition must not contain a NUL character")
			}
			e.Condition = &c
		}
		if in.ID != "" {
			id, err := parseUUID(in.ID)
			switch {
			case !allowIDs:
				return nil, huma.Error422UnprocessableEntity("a new step has no answers yet, so an answer id is not one of its answers")
			case err != nil || !id.Valid:
				return nil, huma.Error422UnprocessableEntity("an answer id is not a uuid")
			case ids[id]:
				return nil, huma.Error422UnprocessableEntity("an answer id is listed twice")
			}
			ids[id], e.ID = true, id
		}
		out = append(out, e)
	}
	return out, nil
}

// cleanStepProfile is cleanStepSkill for the profile name (IMM-3034): the same
// name rule, resolved by name when the workflow runs.
func cleanStepProfile(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s != "" && skills.ValidateName(s) != nil {
		return "", huma.Error422UnprocessableEntity("profile must be a profile name: 1 to 64 lowercase letters, digits and single hyphens, or empty for the project default")
	}
	return s, nil
}

// cleanStepSkill trims the skill name and refuses one that is not a skill name.
func cleanStepSkill(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s != "" && skills.ValidateName(s) != nil {
		return "", huma.Error422UnprocessableEntity("skill must be a skill name: 1 to 64 lowercase letters, digits and single hyphens, or empty for none")
	}
	return s, nil
}

// stepKinds are the kinds a step may be created with.
var stepKinds = map[string]bool{kindPrompt: true, kindJoin: true, kindSubWorkflow: true, kindForEach: true, kindApproval: true}

// cleanInputMap checks a step's input mapping: at most 20 entries, each key an
// input name, each value a well-formed template of at most 2000 characters.
func cleanInputMap(m map[string]string) (map[string]string, error) {
	if len(m) > maxInputMapEntries {
		return nil, huma.Error422UnprocessableEntity("input_map takes at most 20 entries")
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make(map[string]string, len(m))
	for _, k := range keys {
		v := m[k]
		switch {
		case len(k) > maxWorkflowInputName || !workflowInputName.MatchString(k):
			return nil, huma.Error422UnprocessableEntity("input_map: " + quote(k) + " is not an input name (a lowercase letter, then lowercase letters, digits or underscores, at most 40 characters)")
		case hasNULChar(v):
			return nil, huma.Error422UnprocessableEntity("input_map: the value of " + quote(k) + " must not contain a NUL character")
		case utf8.RuneCountInString(v) > maxInputMapValue:
			return nil, huma.Error422UnprocessableEntity("input_map: the value of " + quote(k) + " must be at most 2000 characters")
		}
		if _, err := parseTemplate(v); err != nil {
			return nil, huma.Error422UnprocessableEntity("input_map: the value of " + quote(k) + ": " + err.Error())
		}
		out[k] = v
	}
	return out, nil
}

// cleanListPath trims and checks a for-each's list path; empty is allowed (a
// draft: the graph check warns no_list_path). item.<path> is allowed for a
// for-each in a body (IMM-3218); at the top level it warns no_list_path, which
// refuses a run.
func cleanListPath(p string) (string, error) {
	p = strings.TrimSpace(p)
	switch {
	case utf8.RuneCountInString(p) > maxListPath:
		return "", huma.Error422UnprocessableEntity("list_path must be at most 500 characters")
	case hasNULChar(p):
		return "", huma.Error422UnprocessableEntity("list_path must not contain a NUL character")
	case p == "":
		return "", nil
	}
	if _, err := parseForEachListPath(p); err != nil {
		return "", huma.Error422UnprocessableEntity("list_path: " + err.Error())
	}
	return p, nil
}

// checkKindFields refuses a field the kind does not have, naming both: only a
// prompt step has a prompt, skill, profile or pod limits; only sub_workflow and
// for_each have a called workflow or a mapping; only for_each has a list path
// or a concurrency other than 1. answers is the number of answers it would have.
func checkKindFields(kind, prompt, skill, profile string, res runtime.Resources, f stepKindFields, answers int) error {
	bad := func(what string) error {
		return huma.Error422UnprocessableEntity("a " + kind + " step has no " + what)
	}
	if kind != kindPrompt && kind != kindApproval && prompt != "" {
		return bad("prompt")
	}
	if kind != kindPrompt {
		switch {
		case skill != "":
			return bad("skill")
		case profile != "":
			return bad("profile")
		case res != (runtime.Resources{}):
			return bad("pod limits")
		}
	}
	if kind == kindJoin || kind == kindForEach {
		if answers > 0 {
			return huma.Error422UnprocessableEntity("a " + kind + " step has no answers: it has only the implicit Any output")
		}
	}
	if kind != kindSubWorkflow && kind != kindForEach {
		switch {
		case f.CallWorkflow.Valid:
			return bad("called workflow")
		case len(f.InputMap) > 0:
			return bad("input_map")
		}
	}
	if kind != kindPrompt && kind != kindApproval && len(f.OutputFields) > 0 {
		return bad("output_fields")
	}
	if err := checkGateFields(kind, f, answers); err != nil {
		return err
	}
	if kind != kindForEach {
		switch {
		case f.ListPath != "":
			return bad("list_path")
		case f.Concurrency > 1:
			return bad("concurrency")
		}
	}
	if kind != kindJoin && f.JoinRule != "" && f.JoinRule != joinAllSucceed {
		return bad("join_rule")
	}
	return nil
}

// checkCallee refuses a called workflow that is not one of the organization.
func (a *WorkflowStepAPI) checkCallee(ctx context.Context, org, callee pgtype.UUID) error {
	if _, err := a.store.GetWorkflow(ctx, org, callee); errors.Is(err, errWorkflowNotFound) {
		return huma.Error422UnprocessableEntity("call_workflow_id is not a workflow of this organization")
	} else if err != nil {
		return a.internal(ctx, "read the called workflow", err)
	}
	return nil
}

// List is GET .../workflows/{workflowID}/steps.
func (a *WorkflowStepAPI) List(ctx context.Context, in *WorkflowStepsInput) (*ListWorkflowStepsOutput, error) {
	if err := refuseToken(ctx, "read workflow steps"); err != nil {
		return nil, err
	}
	org, wf, err := a.route(ctx, in.OrgID, in.WorkflowID)
	if err != nil {
		return nil, err
	}
	rows, err := a.store.List(ctx, org, wf)
	if err != nil {
		return nil, a.internal(ctx, "list workflow steps", err)
	}
	out := &ListWorkflowStepsOutput{}
	out.Body.Steps = make([]WorkflowStep, 0, len(rows))
	for _, s := range rows {
		out.Body.Steps = append(out.Body.Steps, workflowStepOut(s))
	}
	return out, nil
}

// Get is GET .../steps/{stepID}.
func (a *WorkflowStepAPI) Get(ctx context.Context, in *WorkflowStepInput) (*WorkflowStepOutput, error) {
	if err := refuseToken(ctx, "read workflow steps"); err != nil {
		return nil, err
	}
	org, wf, err := a.route(ctx, in.OrgID, in.WorkflowID)
	if err != nil {
		return nil, err
	}
	id, err := parseStepID(in.StepID)
	if err != nil {
		return nil, err
	}
	s, err := a.store.Get(ctx, org, wf, id)
	if err != nil {
		return nil, a.storeErr(ctx, "read workflow step", err)
	}
	out := &WorkflowStepOutput{}
	out.Body.Step = workflowStepOut(s)
	return out, nil
}

// Create is POST .../workflows/{workflowID}/steps: the step goes last.
func (a *WorkflowStepAPI) Create(ctx context.Context, in *CreateWorkflowStepInput) (*WorkflowStepOutput, error) {
	actor, err := workflowActor(ctx, "create workflow steps")
	if err != nil {
		return nil, err
	}
	org, wf, err := a.route(ctx, in.OrgID, in.WorkflowID)
	if err != nil {
		return nil, err
	}
	kind := in.Body.Kind
	if kind == "" {
		kind = kindPrompt
	}
	if !stepKinds[kind] {
		return nil, huma.Error422UnprocessableEntity("kind must be one of prompt, join, sub_workflow, for_each, approval")
	}
	name, err := cleanStepName(in.Body.Name)
	if err != nil {
		return nil, err
	}
	prompt, err := cleanStepPrompt(in.Body.Prompt)
	if err != nil {
		return nil, err
	}
	answers, err := cleanStepAnswers(in.Body.Answers, false)
	if err != nil {
		return nil, err
	}
	skill, err := cleanStepSkill(in.Body.Skill)
	if err != nil {
		return nil, err
	}
	id, err := newUUID()
	if err != nil {
		return nil, a.internal(ctx, "mint workflow step id", err)
	}
	profile, err := cleanStepProfile(in.Body.Profile)
	if err != nil {
		return nil, err
	}
	res, err := checkResources(ctx, a.bounds, "the step's", in.Body.MemoryLimit, in.Body.MemoryRequest, in.Body.CPULimit)
	if err != nil {
		return nil, err
	}
	var kf stepKindFields
	if in.Body.CallWorkflowID != "" {
		if kf.CallWorkflow, err = parseUUID(in.Body.CallWorkflowID); err != nil || !kf.CallWorkflow.Valid {
			return nil, huma.Error422UnprocessableEntity("call_workflow_id must be a uuid")
		}
	}
	if kf.InputMap, err = cleanInputMap(in.Body.InputMap); err != nil {
		return nil, err
	}
	if kf.ListPath, err = cleanListPath(in.Body.ListPath); err != nil {
		return nil, err
	}
	if kf.Concurrency = in.Body.Concurrency; kf.Concurrency != 0 && (kf.Concurrency < 1 || kf.Concurrency > maxConcurrency) {
		return nil, huma.Error422UnprocessableEntity("concurrency must be from 1 to 4")
	}
	if kf.JoinRule, err = cleanJoinRule(in.Body.JoinRule); err != nil {
		return nil, err
	}
	if kf.OutputFields, err = cleanOutputFields(in.Body.OutputFields); err != nil {
		return nil, err
	}
	if kf.ShowOutputs, err = cleanShowOutputs(in.Body.ShowOutputs); err != nil {
		return nil, err
	}
	if err := checkMessage(kind, prompt); err != nil {
		return nil, err
	}
	if err := checkKindFields(kind, prompt, skill, profile, res, kf, len(answers)); err != nil {
		return nil, err
	}
	// A new step's answers get their ids when it is stored, so no field can
	// name one yet (IMM-3195).
	if err := checkFieldAnswers(kf.OutputFields, nil, kind == kindApproval); err != nil {
		return nil, err
	}
	if err := checkStepSchema(ctx, kind, schemaAnswers(answers), kf.OutputFields); err != nil {
		return nil, err
	}
	if kf.CallWorkflow.Valid {
		if err := a.checkCallee(ctx, org, kf.CallWorkflow); err != nil {
			return nil, err
		}
	}
	// The parent's rules are the store's, under the workflow's lock (IMM-3217).
	parent, err := bodyUUID("parent_step_id", in.Body.ParentStepID)
	if err != nil {
		return nil, err
	}
	s, err := a.store.Create(ctx, createStepIn{ID: id, Organization: org, Workflow: wf, Kind: kind, Name: name, Prompt: prompt, Skill: skill, Profile: profile, Resources: res, Answers: answers, stepKindFields: kf, Parent: parent, Yield: in.Body.Yield, Actor: actor})
	if err != nil {
		return nil, a.storeErr(ctx, "store workflow step", err)
	}
	a.log.Info("workflow step created", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("workflow", uuidString(wf)), zap.String("step", uuidString(s.ID)), zap.String("by", actor))
	out := &WorkflowStepOutput{}
	out.Body.Step = workflowStepOut(s)
	return out, nil
}

// Patch is PATCH .../steps/{stepID}: each field is kept when omitted, and a
// position moves the step within the list. The kept fields are read first and
// written back with the changed ones, so two people patching different fields
// at once is last write wins for the fields the later one did not send: the
// answers and the position are decided inside the transaction and are not.
func (a *WorkflowStepAPI) Patch(ctx context.Context, in *PatchWorkflowStepInput) (*WorkflowStepOutput, error) {
	actor, err := workflowActor(ctx, "change workflow steps")
	if err != nil {
		return nil, err
	}
	for field, null := range map[string]bool{"show_outputs": in.Body.ShowOutputs.Null, "name": in.Body.Name.Null, "answers": in.Body.Answers.Null, "position": in.Body.Position.Null, "kind": in.Body.Kind.Null, "input_map": in.Body.InputMap.Null, "concurrency": in.Body.Concurrency.Null, "join_rule": in.Body.JoinRule.Null, "output_fields": in.Body.OutputFields.Null, "yield": in.Body.Yield.Null} {
		if null {
			return nil, huma.Error422UnprocessableEntity(field + " may be left out but not null")
		}
	}
	org, wf, err := a.route(ctx, in.OrgID, in.WorkflowID)
	if err != nil {
		return nil, err
	}
	id, err := parseStepID(in.StepID)
	if err != nil {
		return nil, err
	}
	cur, err := a.store.Get(ctx, org, wf, id)
	if err != nil {
		return nil, a.storeErr(ctx, "read workflow step", err)
	}
	c := changeStepIn{ID: id, Workflow: wf, Organization: org, Name: cur.Name, Prompt: cur.Prompt, Skill: cur.SkillName, Profile: cur.ProfileName, Actor: actor, Yield: cur.Yield,
		Resources:      resourcesOf(cur.MemoryLimit, cur.MemoryRequest, cur.CpuLimit),
		stepKindFields: stepKindFields{CallWorkflow: cur.CallWorkflowID, InputMap: inputMapOf(cur.InputMap), ListPath: cur.ListPath, Concurrency: int(cur.Concurrency), JoinRule: joinRuleOf(cur.JoinRule), OutputFields: outputFieldsOf(cur.OutputFields), ShowOutputs: showOutputsOf(cur.ShowOutputs)}}
	if in.Body.Kind.Sent && in.Body.Kind.Value != cur.Kind {
		return nil, huma.Error422UnprocessableEntity("a step's kind cannot change (it is " + cur.Kind + "): delete the step and add a new one")
	}
	// Body to call form in one write (IMM-3239): the store drops the body
	// under the lock before it sets the callee.
	if in.Body.ReplaceBody {
		if cur.Kind != kindForEach {
			return nil, huma.Error422UnprocessableEntity("replace_body is for a for_each step: only a for_each has a body")
		}
		if !in.Body.CallWorkflowID.Sent || in.Body.CallWorkflowID.Null {
			return nil, huma.Error422UnprocessableEntity("replace_body needs call_workflow_id: it replaces the for_each's body with a call")
		}
		if in.Body.ExpectBody == nil {
			return nil, huma.Error422UnprocessableEntity("replace_body needs expect_body: the ids of the for_each's body steps you mean to delete ([] for none)")
		}
		for _, raw := range in.Body.ExpectBody {
			u, err := parseUUID(raw)
			if err != nil || !u.Valid {
				return nil, huma.Error422UnprocessableEntity("expect_body must be a list of step ids")
			}
			c.ExpectBody = append(c.ExpectBody, u)
		}
		c.ReplaceBody = true
	}
	if in.Body.Name.Sent {
		if c.Name, err = cleanStepName(in.Body.Name.Value); err != nil {
			return nil, err
		}
	}
	if in.Body.Prompt.Sent {
		v := in.Body.Prompt.Value
		if in.Body.Prompt.Null {
			v = ""
		}
		if c.Prompt, err = cleanStepPrompt(v); err != nil {
			return nil, err
		}
	}
	if in.Body.Answers.Sent {
		c.SetAnswers = true
		if c.Answers, err = cleanStepAnswers(in.Body.Answers.Value, true); err != nil {
			return nil, err
		}
	}
	if in.Body.Skill.Sent {
		v := in.Body.Skill.Value
		if in.Body.Skill.Null {
			v = ""
		}
		if c.Skill, err = cleanStepSkill(v); err != nil {
			return nil, err
		}
	}
	if in.Body.Profile.Sent {
		v := in.Body.Profile.Value
		if in.Body.Profile.Null {
			v = ""
		}
		if c.Profile, err = cleanStepProfile(v); err != nil {
			return nil, err
		}
	}
	for _, f := range []struct {
		in  OmittableNullable[string]
		dst *string
	}{{in.Body.MemoryLimit, &c.Resources.MemoryLimit}, {in.Body.MemoryRequest, &c.Resources.MemoryRequest}, {in.Body.CPULimit, &c.Resources.CPULimit}} {
		if f.in.Sent {
			*f.dst = ""
			if !f.in.Null {
				*f.dst = f.in.Value
			}
		}
	}
	if in.Body.MemoryLimit.Sent || in.Body.MemoryRequest.Sent || in.Body.CPULimit.Sent {
		if c.Resources, err = checkResources(ctx, a.bounds, "the step's", c.Resources.MemoryLimit, c.Resources.MemoryRequest, c.Resources.CPULimit); err != nil {
			return nil, err
		}
	}
	if in.Body.CallWorkflowID.Sent {
		c.CallWorkflow = pgtype.UUID{}
		if !in.Body.CallWorkflowID.Null {
			if c.CallWorkflow, err = parseUUID(in.Body.CallWorkflowID.Value); err != nil || !c.CallWorkflow.Valid {
				return nil, huma.Error422UnprocessableEntity("call_workflow_id must be a uuid")
			}
			if err := a.checkCallee(ctx, org, c.CallWorkflow); err != nil {
				return nil, err
			}
		}
	}
	if in.Body.InputMap.Sent {
		if c.InputMap, err = cleanInputMap(in.Body.InputMap.Value); err != nil {
			return nil, err
		}
	}
	if in.Body.ListPath.Sent {
		v := in.Body.ListPath.Value
		if in.Body.ListPath.Null {
			v = ""
		}
		if c.ListPath, err = cleanListPath(v); err != nil {
			return nil, err
		}
	}
	if in.Body.Concurrency.Sent {
		if c.Concurrency = in.Body.Concurrency.Value; c.Concurrency < 1 || c.Concurrency > maxConcurrency {
			return nil, huma.Error422UnprocessableEntity("concurrency must be from 1 to 4")
		}
	}
	if in.Body.JoinRule.Sent {
		if c.JoinRule, err = cleanJoinRule(in.Body.JoinRule.Value); err != nil {
			return nil, err
		}
	}
	if in.Body.OutputFields.Sent {
		if c.OutputFields, err = cleanOutputFields(in.Body.OutputFields.Value); err != nil {
			return nil, err
		}
	}
	if in.Body.ShowOutputs.Sent {
		if c.ShowOutputs, err = cleanShowOutputs(in.Body.ShowOutputs.Value); err != nil {
			return nil, err
		}
	}
	if err := checkMessage(cur.Kind, c.Prompt); err != nil {
		return nil, err
	}
	answerCount := len(cur.Answers)
	if c.SetAnswers {
		answerCount = len(c.Answers)
	}
	if err := checkKindFields(cur.Kind, c.Prompt, c.Skill, c.Profile, c.Resources, c.stepKindFields, answerCount); err != nil {
		return nil, err
	}
	// Fields that belong to an answer (IMM-3195) name one the step keeps: a
	// patch that removes an answer removes its fields, whether or not it sends
	// output_fields, and a sent field may not name an id that was never one of
	// the step's answers. A new answer has no id yet, so no field can name it
	// in the same patch. The store does this again under the workflow's lock,
	// knowing the ids read here (IMM-3198).
	c.SetOutputFields = in.Body.OutputFields.Sent
	before, after := keptAnswerIDs(cur, c)
	c.ReadAnswerIDs = before
	if c.OutputFields, err = settleFieldAnswers(c.OutputFields, before, after, c.SetOutputFields, cur.Kind == kindApproval); err != nil {
		return nil, err
	}
	answers := schemaAnswers(c.Answers)
	if !c.SetAnswers {
		answers = answers[:0]
		for _, a := range cur.Answers {
			answers = append(answers, StepAnswer{ID: uuidString(a.ID), Label: a.Label})
		}
	}
	if err := checkStepSchema(ctx, cur.Kind, answers, c.OutputFields); err != nil {
		return nil, err
	}
	if in.Body.GroupID.Sent {
		c.SetGroup = true
		c.Group = pgtype.UUID{}
		if !in.Body.GroupID.Null {
			if c.Group, err = parseUUID(in.Body.GroupID.Value); err != nil || !c.Group.Valid {
				return nil, huma.Error422UnprocessableEntity("group_id is not a uuid")
			}
		}
	}
	if in.Body.Position.Sent {
		pos := in.Body.Position.Value
		c.Position = &pos
	}
	// A move to another scope (IMM-3217); the store checks it under the lock.
	if in.Body.ParentStepID.Sent {
		c.SetParent = true
		if !in.Body.ParentStepID.Null {
			if c.Parent, err = bodyUUID("parent_step_id", in.Body.ParentStepID.Value); err != nil {
				return nil, err
			}
		}
	}
	// Yield (IMM-3222); the store checks it against the parent under the lock.
	if in.Body.Yield.Sent {
		c.Yield = in.Body.Yield.Value
	}
	s, err := a.store.Update(ctx, c)
	if err != nil {
		return nil, a.storeErr(ctx, "change workflow step", err)
	}
	a.log.Info("workflow step changed", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("workflow", uuidString(wf)), zap.String("step", uuidString(s.ID)), zap.String("by", actor))
	out := &WorkflowStepOutput{}
	out.Body.Step = workflowStepOut(s)
	return out, nil
}

// Delete is DELETE .../steps/{stepID}.
func (a *WorkflowStepAPI) Delete(ctx context.Context, in *WorkflowStepInput) (*struct{}, error) {
	actor, err := workflowActor(ctx, "delete workflow steps")
	if err != nil {
		return nil, err
	}
	org, wf, err := a.route(ctx, in.OrgID, in.WorkflowID)
	if err != nil {
		return nil, err
	}
	id, err := parseStepID(in.StepID)
	if err != nil {
		return nil, err
	}
	if err := a.store.Delete(ctx, org, wf, id, actor); err != nil {
		return nil, a.storeErr(ctx, "delete workflow step", err)
	}
	a.log.Info("workflow step deleted", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("workflow", uuidString(wf)), zap.String("step", uuidString(id)), zap.String("by", actor))
	return &struct{}{}, nil
}

// WorkflowLayoutStep is one step's place on the canvas.
type WorkflowLayoutStep struct {
	ID string  `json:"id" format:"uuid" doc:"A step of this workflow."`
	X  float64 `json:"x" minimum:"-100000" maximum:"100000" doc:"The card's x on the canvas."`
	Y  float64 `json:"y" minimum:"-100000" maximum:"100000" doc:"The card's y on the canvas."`
}

// SetWorkflowLayoutInput is the request of PUT .../steps/layout.
type SetWorkflowLayoutInput struct {
	OrgID      string `path:"orgID" doc:"The organization's id or its slug."`
	WorkflowID string `path:"workflowID" format:"uuid" doc:"The workflow's id."`
	Body       struct {
		Steps []WorkflowLayoutStep `json:"steps" doc:"The steps to place: 1 to 500, each once. A step left out keeps its place."`
	}
}

// SetLayout is PUT .../workflows/{workflowID}/steps/layout: the cheap write of a
// drag. It sets only the canvas place of the listed steps. It does not change
// the workflow's or any step's updated_at or updated_by (a card moved is not a
// content edit) or the order, so it takes no row lock. It is all or nothing: a
// step that is not in this workflow (or organization) is 422 and nothing moves.
func (a *WorkflowStepAPI) SetLayout(ctx context.Context, in *SetWorkflowLayoutInput) (*ListWorkflowStepsOutput, error) {
	actor, err := workflowActor(ctx, "place workflow steps")
	if err != nil {
		return nil, err
	}
	org, wf, err := a.route(ctx, in.OrgID, in.WorkflowID)
	if err != nil {
		return nil, err
	}
	if n := len(in.Body.Steps); n == 0 || n > maxLayoutSteps {
		return nil, huma.Error422UnprocessableEntity("steps must list 1 to 500 steps")
	}
	items, seen := make([]layoutIn, 0, len(in.Body.Steps)), map[pgtype.UUID]bool{}
	for _, e := range in.Body.Steps {
		id, err := parseUUID(e.ID)
		switch {
		case err != nil || !id.Valid:
			return nil, huma.Error422UnprocessableEntity("a layout entry's id is not a uuid")
		case seen[id]:
			return nil, huma.Error422UnprocessableEntity("a step is listed twice")
		case !(e.X >= -maxCanvas && e.X <= maxCanvas && e.Y >= -maxCanvas && e.Y <= maxCanvas):
			return nil, huma.Error422UnprocessableEntity("x and y must be numbers from -100000 to 100000")
		}
		seen[id] = true
		items = append(items, layoutIn{ID: id, X: e.X, Y: e.Y})
	}
	rows, err := a.store.SetLayout(ctx, org, wf, items)
	if err != nil {
		return nil, a.storeErr(ctx, "place workflow steps", err)
	}
	a.log.Info("workflow steps placed", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("workflow", uuidString(wf)), zap.Int("steps", len(items)), zap.String("by", actor))
	out := &ListWorkflowStepsOutput{}
	out.Body.Steps = make([]WorkflowStep, 0, len(rows))
	for _, r := range rows {
		out.Body.Steps = append(out.Body.Steps, workflowStepOut(r))
	}
	return out, nil
}
