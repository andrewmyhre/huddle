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

var (
	errLinkNotFound = errors.New("workflow link not found")
	// errLinkFrom, errLinkAnswer and errLinkTarget are the caller's mistakes.
	errLinkFrom   = errors.New("from step is not a step of this workflow")
	errLinkAnswer = errors.New("answer is not an answer of the from step")
	errLinkTarget = errors.New("target is not a step of this workflow")
)

type createLinkIn struct {
	ID, Organization, Workflow pgtype.UUID
	From                       pgtype.UUID
	// Answer is the declared answer, or invalid for the Any output.
	Answer pgtype.UUID
	// To is the next step, or invalid for End.
	To    pgtype.UUID
	Actor string
}

// workflowGraph is a workflow's steps and links, read together.
type workflowGraph struct {
	Steps []stepRow
	Links []sqlc.WorkflowStepLink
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
		if err := q.ClearWorkflowStepLinkOutput(ctx, sqlc.ClearWorkflowStepLinkOutputParams{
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
	return out, err
}

// checkLinkEnds is the caller's mistakes in a link: a from step, an answer or a
// target that is not of this workflow. The foreign keys say the same; this
// says which.
func checkLinkEnds(steps []stepRow, in createLinkIn) error {
	var from *stepRow
	to := !in.To.Valid
	for i := range steps {
		if steps[i].ID == in.From {
			from = &steps[i]
		}
		if in.To.Valid && steps[i].ID == in.To {
			to = true
		}
	}
	if from == nil {
		return errLinkFrom
	}
	if !to {
		return errLinkTarget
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
		ToStepID   string `json:"to_step_id,omitempty" required:"false" format:"uuid" doc:"The step that runs next. Omit for End. 422 if it is not a step of this workflow (a link never crosses workflows)."`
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
	case errors.Is(err, errLinkNotFound):
		return errNoSuchWorkflowLink()
	case errors.Is(err, errWorkflowNotFound):
		return errNoSuchWorkflow()
	}
	return a.internal(ctx, what, err)
}

// graphOf is the checker's view of a workflow's steps and links.
func graphOf(g workflowGraph) ([]graphStep, []graphLink) {
	steps := make([]graphStep, 0, len(g.Steps))
	for _, s := range g.Steps {
		gs := graphStep{ID: uuidString(s.ID), Name: s.Name}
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
	steps, links := graphOf(g)
	warnings := validateGraph(steps, links)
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
	c := createLinkIn{Organization: org, Workflow: wf, Actor: actor}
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
