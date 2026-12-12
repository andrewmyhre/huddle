package server

import (
	"context"
	"errors"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The workflow links API (IMM-2030, epic IMM-1997): list, create and delete the
// links between a workflow's steps, under /orgs/{orgID}/workflows/{workflowID}/links.
// A link joins one output of a step (a declared answer, or the implicit Any)
// to the step that runs next, or to End. The graph rules are in
// workflow_graph.go; the table rules (one link per output, nothing across
// workflows) are migration 000082's.
//
// Permissions: creating and deleting a link need WorkflowLink in the
// organization (the Workflow Manager's and the Owner's); reading them needs
// WorkflowSteps: Read, because the roles table has no WorkflowLink read verb
// and a link is part of the workflow's steps. Every handler refuses a token.
//
// Creating a link for an output that already has one REPLACES it, in one
// transaction under the workflow's lock, so changing a target is one request.
// With add: true (IMM-3164, ADR 0005 section 4.2) it ADDS one more target to the
// output instead: a parallel split. An output holds at most 10 links, a target
// is linked from an output once, and an End link never shares an output with
// step links.

var (
	errLinkNotFound = errors.New("workflow link not found")
	// errLinkFrom, errLinkAnswer and errLinkTarget are the caller's mistakes.
	errLinkFrom   = errors.New("from step is not a step of this workflow")
	errLinkAnswer = errors.New("answer is not an answer of the from step")
	errLinkTarget = errors.New("target is not a step of this workflow")
	// The rules of a parallel split (add: true).
	errLinkDuplicate = errors.New("the output already links to that target")
	errLinkCap       = errors.New("an output holds at most 10 links")
	errLinkEndMix    = errors.New("an End link may not share an output with step links")
	// errLinkScope is a link between two scopes (IMM-3217, ADR 0006 section 3.2).
	errLinkScope = errors.New("a link joins steps of different scopes")
)

// maxLinksPerOutput is the most links one output may hold.
const maxLinksPerOutput = 10

type createLinkIn struct {
	ID, Organization, Workflow pgtype.UUID
	From                       pgtype.UUID
	// Answer is the declared answer, or invalid for the Any output.
	Answer pgtype.UUID
	// To is the next step, or invalid for End.
	To    pgtype.UUID
	Actor string
	// Add adds the link to the output's others; false replaces them all.
	Add bool
}

// workflowGraph is a workflow's steps and links, read together.
type workflowGraph struct {
	Steps []stepRow
	Links []sqlc.WorkflowStepLink
	// Groups are read by the export (IMM-3171) and the run snapshot (IMM-3262).
	Groups []sqlc.WorkflowStepGroup
	// Sections are read by the export and the workflow PATCH (IMM-3258).
	Sections []sqlc.WorkflowSection
}

// workflowLinkStore is the link half of workflowStepStore.
type workflowLinkStore interface {
	// Graph reads the steps and links from one snapshot.
	Graph(ctx context.Context, org, workflow pgtype.UUID) (workflowGraph, error)
	// CreateLink sets the link of the output, replacing any.
	CreateLink(ctx context.Context, in createLinkIn) (sqlc.WorkflowStepLink, error)
	DeleteLink(ctx context.Context, org, workflow, id pgtype.UUID, actor string) error
}

func (s pgWorkflowStepStore) Graph(ctx context.Context, org, workflow pgtype.UUID) (workflowGraph, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return workflowGraph{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	q := sqlc.New(tx)
	steps, err := readSteps(ctx, q, org, workflow)
	if err != nil {
		return workflowGraph{}, err
	}
	links, err := q.ListWorkflowStepLinks(ctx, sqlc.ListWorkflowStepLinksParams{WorkflowID: workflow, OrganizationID: org})
	if err != nil {
		return workflowGraph{}, err
	}
	return workflowGraph{Steps: steps, Links: links}, nil
}

func (s pgWorkflowStepStore) CreateLink(ctx context.Context, in createLinkIn) (sqlc.WorkflowStepLink, error) {
	var out sqlc.WorkflowStepLink
	err := s.locked(ctx, in.Organization, in.Workflow, func(q *sqlc.Queries) error {
		steps, err := readSteps(ctx, q, in.Organization, in.Workflow)
		if err != nil {
			return err
		}
		if err := checkLinkEnds(steps, in); err != nil {
			return err
		}
		if in.Add {
			have, err := q.ListWorkflowStepLinksOfOutput(ctx, sqlc.ListWorkflowStepLinksOfOutputParams{
				FromStepID: in.From, AnswerID: in.Answer, WorkflowID: in.Workflow, OrganizationID: in.Organization})
			if err != nil {
				return err
			}
			if err := checkAddLink(have, in.To); err != nil {
				return err
			}
		} else if err := q.ClearWorkflowStepLinkOutput(ctx, sqlc.ClearWorkflowStepLinkOutputParams{
			FromStepID: in.From, AnswerID: in.Answer, WorkflowID: in.Workflow, OrganizationID: in.Organization}); err != nil {
			return err
		}
		out, err = q.InsertWorkflowStepLink(ctx, sqlc.InsertWorkflowStepLinkParams{
			ID: in.ID, WorkflowID: in.Workflow, OrganizationID: in.Organization, FromStepID: in.From,
			AnswerID: in.Answer, ToStepID: in.To, CreatedBy: in.Actor})
		if err != nil {
			return err
		}
		return q.TouchWorkflow(ctx, sqlc.TouchWorkflowParams{ID: in.Workflow, OrganizationID: in.Organization, UpdatedBy: in.Actor})
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return out, errLinkFrom
	}
	if isUniqueViolation(err) {
		return out, errLinkDuplicate
	}
	return out, err
}

// checkAddLink holds the rules of adding a target to an output that already has
// the links have: not a target it links already (409 by the caller), not more
// than 10, and End (to not valid) only on an output with no other link, with no
// step link added to an output that ends.
func checkAddLink(have []sqlc.WorkflowStepLink, to pgtype.UUID) error {
	for _, l := range have {
		if l.ToStepID == to {
			return errLinkDuplicate
		}
	}
	switch {
	case len(have) >= maxLinksPerOutput:
		return errLinkCap
	case len(have) > 0 && !to.Valid:
		return errLinkEndMix
	}
	for _, l := range have {
		if !l.ToStepID.Valid {
			return errLinkEndMix
		}
	}
	return nil
}

// checkLinkEnds is the caller's mistakes in a link: a from step, an answer or a
// target that is not of this workflow, which the foreign keys say too (this
// says which), and a target in another scope than the from step (IMM-3217): the
// top level and each for-each body are separate graphs. End is in every scope.
func checkLinkEnds(steps []stepRow, in createLinkIn) error {
	var from, to *stepRow
	for i := range steps {
		if steps[i].ID == in.From {
			from = &steps[i]
		}
		if in.To.Valid && steps[i].ID == in.To {
			to = &steps[i]
		}
	}
	if from == nil {
		return errLinkFrom
	}
	if in.To.Valid && to == nil {
		return errLinkTarget
	}
	if to != nil && to.ParentStepID != from.ParentStepID {
		return errLinkScope
	}
	if in.Answer.Valid {
		for _, a := range from.Answers {
			if a.ID == in.Answer {
				return nil
			}
		}
		return errLinkAnswer
	}
	return nil
}

// callees reads the workflows the steps call (by id), for the graph check; one
// that is not in the organization is left out, as a deleted one is.
func (a *WorkflowStepAPI) callees(ctx context.Context, org pgtype.UUID, steps []stepRow) (map[string]*graphCallee, error) {
	out := map[string]*graphCallee{}
	for _, st := range steps {
		if !st.CallWorkflowID.Valid {
			continue
		}
		id := uuidString(st.CallWorkflowID)
		if _, done := out[id]; done {
			continue
		}
		w, err := a.store.GetWorkflow(ctx, org, st.CallWorkflowID)
		if errors.Is(err, errWorkflowNotFound) {
			continue
		} else if err != nil {
			return nil, err
		}
		out[id] = &graphCallee{Name: w.Name, Inputs: inputsOf(w.Inputs), Outputs: outputsOf(w.Outputs)}
	}
	return out, nil
}

func (s pgWorkflowStepStore) DeleteLink(ctx context.Context, org, workflow, id pgtype.UUID, actor string) error {
	return s.locked(ctx, org, workflow, func(q *sqlc.Queries) error {
		n, err := q.DeleteWorkflowStepLink(ctx, sqlc.DeleteWorkflowStepLinkParams{ID: id, WorkflowID: workflow, OrganizationID: org})
		if err != nil {
			return err
		}
		if n == 0 {
			return errLinkNotFound
		}
		return q.TouchWorkflow(ctx, sqlc.TouchWorkflowParams{ID: workflow, OrganizationID: org, UpdatedBy: actor})
	})
}

// WorkflowStepLink is a link as the API shows it.
type WorkflowStepLink struct {
	ID         string    `json:"id" format:"uuid"`
	WorkflowID string    `json:"workflow_id" format:"uuid"`
	FromStepID string    `json:"from_step_id" format:"uuid" doc:"The step whose output this links."`
	AnswerID   *string   `json:"answer_id" nullable:"true" format:"uuid" doc:"The declared answer of the from step this links, or null for the step's implicit Any output."`
	ToStepID   *string   `json:"to_step_id" nullable:"true" format:"uuid" doc:"The step that runs next, or null for End."`
	CreatedBy  string    `json:"created_by" doc:"The OIDC subject of the person who created it."`
	CreatedAt  time.Time `json:"created_at"`
}

func workflowLinkOut(l sqlc.WorkflowStepLink) WorkflowStepLink {
	opt := func(u pgtype.UUID) *string {
		if !u.Valid {
			return nil
		}
		s := uuidString(u)
		return &s
	}
	return WorkflowStepLink{ID: uuidString(l.ID), WorkflowID: uuidString(l.WorkflowID), FromStepID: uuidString(l.FromStepID),
		AnswerID: opt(l.AnswerID), ToStepID: opt(l.ToStepID), CreatedBy: l.CreatedBy, CreatedAt: l.CreatedAt.Time}
}

// WorkflowValidation is the advice on a workflow's graph. It never blocks a write.
type WorkflowValidation struct {
	OK       bool           `json:"ok" doc:"True when there is nothing to warn about. Advisory: a link write is never refused for a warning. Computed on each read, never stored."`
	Warnings []GraphWarning `json:"warnings" doc:"Unreachable steps and loops with no way out (and an empty workflow); empty when ok. The run step, a follow-up, must refuse a workflow with a no_exit warning."`
}

// ListWorkflowLinksOutput is a workflow's links and the advice on its graph.
type ListWorkflowLinksOutput struct {
	Body struct {
		Links      []WorkflowStepLink `json:"links"`
		Validation WorkflowValidation `json:"validation"`
	}
}

// WorkflowLinkOutput is one link.
type WorkflowLinkOutput struct {
	Status int
	Body   struct {
		Link WorkflowStepLink `json:"link"`
	}
}

// WorkflowLinkInput names one link.
type WorkflowLinkInput struct {
	OrgID      string `path:"orgID" doc:"The organization's id or its slug."`
	WorkflowID string `path:"workflowID" format:"uuid" doc:"The workflow's id."`
	LinkID     string `path:"linkID" format:"uuid" doc:"The link's id."`
}

// CreateWorkflowLinkInput is the request of POST .../workflows/{workflowID}/links.
type CreateWorkflowLinkInput struct {
	OrgID      string `path:"orgID" doc:"The organization's id or its slug."`
	WorkflowID string `path:"workflowID" format:"uuid" doc:"The workflow's id."`
	Body       struct {
		FromStepID string `json:"from_step_id" format:"uuid" doc:"The step whose output is linked. 422 if it is not a step of this workflow."`
		AnswerID   string `json:"answer_id,omitempty" required:"false" format:"uuid" doc:"One of the from step's declared answers. Omit for the step's implicit Any output, which is the fall-through when no answer link applies. 422 if it is not an answer of the from step."`
		ToStepID   string `json:"to_step_id,omitempty" required:"false" format:"uuid" doc:"The step that runs next. Omit for End. 422 if it is not a step of this workflow (a link never crosses workflows), or if it is in another scope than the from step (IMM-3217: a link stays within the top level or within one for_each body; inside a body, End ends the item)."`
		Add        bool   `json:"add,omitempty" required:"false" doc:"Omitted or false: the link replaces every link of the output (today's meaning). True: it adds one more target to the output, a parallel split. 409 if the output already links to that target, 422 if the output would hold more than 10 links, or if End would share an output with step links."`
	}
}

func errNoSuchWorkflowLink() error { return huma.Error404NotFound("no such workflow link") }

// bodyUUID parses an optional uuid of a request body: "" is not set.
func bodyUUID(field, raw string) (pgtype.UUID, error) {
	var u pgtype.UUID
	if raw == "" {
		return u, nil
	}
	if err := u.Scan(raw); err != nil || !u.Valid {
		return pgtype.UUID{}, huma.Error422UnprocessableEntity(field + " must be a uuid")
	}
	return u, nil
}

func (a *WorkflowStepAPI) linkErr(ctx context.Context, what string, err error) error {
	switch {
	case errors.Is(err, errLinkFrom):
		return huma.Error422UnprocessableEntity("from_step_id is not a step of this workflow")
	case errors.Is(err, errLinkAnswer):
		return huma.Error422UnprocessableEntity("answer_id is not an answer of the from step")
	case errors.Is(err, errLinkTarget):
		return huma.Error422UnprocessableEntity("to_step_id is not a step of this workflow")
	case errors.Is(err, errLinkDuplicate):
		return huma.Error409Conflict("the output already links to that target")
	case errors.Is(err, errLinkCap):
		return huma.Error422UnprocessableEntity("an output may hold at most 10 links")
	case errors.Is(err, errLinkScope):
		return huma.Error422UnprocessableEntity("from_step_id and to_step_id are in different scopes: a link stays within the top level or within one for_each body")
	case errors.Is(err, errLinkEndMix):
		return huma.Error422UnprocessableEntity("an End link may not share an output with step links: an output either ends the run or goes to steps")
	case errors.Is(err, errLinkNotFound):
		return errNoSuchWorkflowLink()
	case errors.Is(err, errWorkflowNotFound):
		return errNoSuchWorkflow()
	}
	return a.internal(ctx, what, err)
}

// graphOf is the checker's view of a workflow's steps and links.
func graphOf(g workflowGraph, callees map[string]*graphCallee) ([]graphStep, []graphLink) {
	steps := make([]graphStep, 0, len(g.Steps))
	for _, s := range g.Steps {
		gs := graphStep{ID: uuidString(s.ID), Name: s.Name, Kind: s.Kind, ListPath: s.ListPath, InputMap: inputMapOf(s.InputMap), OutputFields: graphFields(s.Kind, outputFieldsOf(s.OutputFields)), Prompt: s.Prompt, ShowOutputs: showOutputsOf(s.ShowOutputs), Parent: uuidString(s.ParentStepID)}
		if s.CallWorkflowID.Valid {
			gs.CallWorkflow = uuidString(s.CallWorkflowID)
			gs.Callee = callees[gs.CallWorkflow]
		}
		for _, a := range s.Answers {
			gs.Answers = append(gs.Answers, graphAnswer{ID: uuidString(a.ID), Label: a.Label})
		}
		steps = append(steps, gs)
	}
	links := make([]graphLink, 0, len(g.Links))
	for _, l := range g.Links {
		links = append(links, graphLink{From: uuidString(l.FromStepID), Answer: uuidString(l.AnswerID), To: uuidString(l.ToStepID)})
	}
	return steps, links
}

// ListLinks is GET .../workflows/{workflowID}/links: the links, and whether the
// graph they make with the steps is complete.
func (a *WorkflowStepAPI) ListLinks(ctx context.Context, in *WorkflowStepsInput) (*ListWorkflowLinksOutput, error) {
	if err := refuseToken(ctx, "read workflow links"); err != nil {
		return nil, err
	}
	org, wf, err := a.route(ctx, in.OrgID, in.WorkflowID)
	if err != nil {
		return nil, err
	}
	g, err := a.store.Graph(ctx, org, wf)
	if err != nil {
		return nil, a.internal(ctx, "read workflow links", err)
	}
	out := &ListWorkflowLinksOutput{}
	out.Body.Links = make([]WorkflowStepLink, 0, len(g.Links))
	for _, l := range g.Links {
		out.Body.Links = append(out.Body.Links, workflowLinkOut(l))
	}
	callees, err := a.callees(ctx, org, g.Steps)
	if err != nil {
		return nil, a.internal(ctx, "read the workflows the steps call", err)
	}
	steps, links := graphOf(g, callees)
	w, err := a.store.GetWorkflow(ctx, org, wf)
	if err != nil {
		return nil, a.internal(ctx, "read the workflow", err)
	}
	warnings := validateGraph(steps, links, inputsOf(w.Inputs))
	warnings = append(warnings, outputWarnings(steps, outputsOf(w.Outputs))...)
	if warnings == nil {
		warnings = []GraphWarning{}
	}
	out.Body.Validation = WorkflowValidation{OK: len(warnings) == 0, Warnings: warnings}
	return out, nil
}

// CreateLink is POST .../workflows/{workflowID}/links.
func (a *WorkflowStepAPI) CreateLink(ctx context.Context, in *CreateWorkflowLinkInput) (*WorkflowLinkOutput, error) {
	actor, err := workflowActor(ctx, "link workflow steps")
	if err != nil {
		return nil, err
	}
	org, wf, err := a.route(ctx, in.OrgID, in.WorkflowID)
	if err != nil {
		return nil, err
	}
	c := createLinkIn{Organization: org, Workflow: wf, Actor: actor, Add: in.Body.Add}
	if c.From, err = bodyUUID("from_step_id", in.Body.FromStepID); err != nil {
		return nil, err
	}
	if !c.From.Valid {
		return nil, huma.Error422UnprocessableEntity("from_step_id is required")
	}
	if c.Answer, err = bodyUUID("answer_id", in.Body.AnswerID); err != nil {
		return nil, err
	}
	if c.To, err = bodyUUID("to_step_id", in.Body.ToStepID); err != nil {
		return nil, err
	}
	if c.ID, err = newUUID(); err != nil {
		return nil, a.internal(ctx, "mint workflow link id", err)
	}
	l, err := a.store.CreateLink(ctx, c)
	if err != nil {
		return nil, a.linkErr(ctx, "store workflow link", err)
	}
	a.log.Info("workflow link set", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("workflow", uuidString(wf)), zap.String("link", uuidString(l.ID)), zap.String("by", actor))
	out := &WorkflowLinkOutput{}
	out.Body.Link = workflowLinkOut(l)
	return out, nil
}

// DeleteLink is DELETE .../workflows/{workflowID}/links/{linkID}.
func (a *WorkflowStepAPI) DeleteLink(ctx context.Context, in *WorkflowLinkInput) (*struct{}, error) {
	actor, err := workflowActor(ctx, "unlink workflow steps")
	if err != nil {
		return nil, err
	}
	org, wf, err := a.route(ctx, in.OrgID, in.WorkflowID)
	if err != nil {
		return nil, err
	}
	id, err := parseUUID(in.LinkID)
	if err != nil || !id.Valid {
		return nil, errNoSuchWorkflowLink()
	}
	if err := a.store.DeleteLink(ctx, org, wf, id, actor); err != nil {
		return nil, a.linkErr(ctx, "delete workflow link", err)
	}
	a.log.Info("workflow link deleted", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("workflow", uuidString(wf)), zap.String("link", uuidString(id)), zap.String("by", actor))
	return &struct{}{}, nil
}
