package server

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The workflows API (IMM-2028, epic IMM-1997): list, read, create, edit and
// delete an organization's workflows. A workflow here is a name and a
// description; its steps (IMM-2029) and the links between them (IMM-2030) are
// later issues and add routes under .../workflows/{workflowID}.
//
// A workflow belongs to an organization, not a project and not the
// installation: docs/roles.md scopes the Workflow Manager role to an
// organization (IMM-2254) and says why, so the routes are under /orgs/{orgID}
// and need Workflows in that organization. The roles that hold them:
//
//   - Read: the Workflow Manager, the Organization Owner, and the Organization
//     Manager and Admin (which inherit Contributor's Workflows: Read).
//   - Create, Patch and Delete: the Workflow Manager and the Owner alone.
//
// A Contributor bound in a project holds Workflows: Read and Run only for
// that project's later run routes, so it cannot read this list.
//
// Every route is for people: a token is refused by every handler, since no
// token allow-list holds a workflow permission and this keeps it that way if
// one ever does.

const (
	maxWorkflowName        = 100
	maxWorkflowDescription = 2000
)

var (
	errWorkflowNameTaken = errors.New("workflow name taken")
	errWorkflowNotFound  = errors.New("workflow not found")
)

// workflowStore is what the API reads and writes through. pgWorkflowStore is
// Postgres; a test uses a fake.
type workflowStore interface {
	GetOrganization(ctx context.Context, id pgtype.UUID) (sqlc.Organization, error)
	List(ctx context.Context, org pgtype.UUID) ([]sqlc.Workflow, error)
	Get(ctx context.Context, org, id pgtype.UUID) (sqlc.Workflow, error)
	Create(ctx context.Context, p sqlc.InsertWorkflowParams) (sqlc.Workflow, error)
	// Update changes the name and description of the workflow in org, the
	// values to keep included.
	Update(ctx context.Context, p sqlc.UpdateWorkflowParams) (sqlc.Workflow, error)
	// UpdateLocked is Update under the workflow's row lock, which every step
	// write takes too: it reads the steps in that transaction and calls check
	// with them, which may refuse the change or fill p in, then writes p. So an
	// input named like a variable a step promotes (IMM-3233), or an output
	// taken from a step a concurrent delete or rename removes (IMM-3249),
	// cannot commit beside that step write. get reads another workflow of the
	// organization in the same transaction (a called workflow's outputs).
	// With p.SetSections it replaces the sections in the same transaction
	// (IMM-3258), and it returns the sections as they are when it commits.
	UpdateLocked(ctx context.Context, p workflowUpdate, check workflowUpdateCheck) (sqlc.Workflow, []sqlc.WorkflowSection, error)
	Delete(ctx context.Context, org, id pgtype.UUID) error
	// Sections are the workflow's sections in order (IMM-3258).
	Sections(ctx context.Context, org, workflow pgtype.UUID) ([]sqlc.WorkflowSection, error)
	// OrganizationSections are the sections of every workflow of org, by workflow.
	OrganizationSections(ctx context.Context, org pgtype.UUID) (map[pgtype.UUID][]sqlc.WorkflowSection, error)
	// Graph reads a workflow's steps and links from one snapshot (export).
	Graph(ctx context.Context, org, workflow pgtype.UUID) (workflowGraph, error)
	// Import writes a whole workflow in one transaction (IMM-3082).
	Import(ctx context.Context, p importPlan) (sqlc.Workflow, error)
}

// workflowUpdate is a workflow change: the row's columns and, when
// SetSections, the whole new list of sections (IMM-3258).
type workflowUpdate struct {
	sqlc.UpdateWorkflowParams
	SetSections bool
	Sections    []sectionIn
}

// workflowUpdateCheck checks a workflow change against its steps and sections
// (g holds only those), read under the workflow's lock, and may fill p in. get
// reads a workflow of the organization from the same transaction
// (IMM-3249).
type workflowUpdateCheck func(g workflowGraph, get workflowGetter, p *workflowUpdate) error

// workflowGetter reads the workflow id of org; errWorkflowNotFound when none.
type workflowGetter func(ctx context.Context, org, id pgtype.UUID) (sqlc.Workflow, error)

type pgWorkflowStore struct {
	pool *pgxpool.Pool
	*sqlc.Queries
}

func (s pgWorkflowStore) List(ctx context.Context, org pgtype.UUID) ([]sqlc.Workflow, error) {
	return s.Queries.ListWorkflows(ctx, org)
}

func (s pgWorkflowStore) Get(ctx context.Context, org, id pgtype.UUID) (sqlc.Workflow, error) {
	w, err := s.Queries.GetWorkflow(ctx, sqlc.GetWorkflowParams{ID: id, OrganizationID: org})
	if errors.Is(err, pgx.ErrNoRows) {
		return w, errWorkflowNotFound
	}
	return w, err
}

func (s pgWorkflowStore) Create(ctx context.Context, p sqlc.InsertWorkflowParams) (sqlc.Workflow, error) {
	w, err := s.Queries.InsertWorkflow(ctx, p)
	if isUniqueViolation(err) {
		return w, errWorkflowNameTaken
	}
	return w, err
}

func (s pgWorkflowStore) Update(ctx context.Context, p sqlc.UpdateWorkflowParams) (sqlc.Workflow, error) {
	w, err := s.Queries.UpdateWorkflow(ctx, p)
	switch {
	case isUniqueViolation(err):
		return w, errWorkflowNameTaken
	case errors.Is(err, pgx.ErrNoRows):
		return w, errWorkflowNotFound
	}
	return w, err
}

func (s pgWorkflowStore) UpdateLocked(ctx context.Context, p workflowUpdate, check workflowUpdateCheck) (sqlc.Workflow, []sqlc.WorkflowSection, error) {
	var w sqlc.Workflow
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return w, nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	q := sqlc.New(tx)
	if _, err := q.LockWorkflowForUpdate(ctx, sqlc.LockWorkflowForUpdateParams{WorkflowID: p.ID, OrganizationID: p.OrganizationID}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return w, nil, errWorkflowNotFound
		}
		return w, nil, err
	}
	steps, err := readSteps(ctx, q, p.OrganizationID, p.ID)
	if err != nil {
		return w, nil, err
	}
	sections, err := q.ListWorkflowSections(ctx, sqlc.ListWorkflowSectionsParams{WorkflowID: p.ID, OrganizationID: p.OrganizationID})
	if err != nil {
		return w, nil, err
	}
	get := func(ctx context.Context, org, id pgtype.UUID) (sqlc.Workflow, error) {
		w, err := q.GetWorkflow(ctx, sqlc.GetWorkflowParams{ID: id, OrganizationID: org})
		if errors.Is(err, pgx.ErrNoRows) {
			return w, errWorkflowNotFound
		}
		return w, err
	}
	if err := check(workflowGraph{Steps: steps, Sections: sections}, get, &p); err != nil {
		return w, nil, err
	}
	w, err = q.UpdateWorkflow(ctx, p.UpdateWorkflowParams)
	switch {
	case isUniqueViolation(err):
		return w, nil, errWorkflowNameTaken
	case errors.Is(err, pgx.ErrNoRows):
		return w, nil, errWorkflowNotFound
	case err != nil:
		return w, nil, err
	}
	if p.SetSections {
		if err := writeSections(ctx, q, p.ID, p.Sections); err != nil {
			return w, nil, err
		}
		if sections, err = q.ListWorkflowSections(ctx, sqlc.ListWorkflowSectionsParams{WorkflowID: p.ID, OrganizationID: p.OrganizationID}); err != nil {
			return w, nil, err
		}
	}
	return w, sections, tx.Commit(ctx)
}

func (s pgWorkflowStore) Sections(ctx context.Context, org, workflow pgtype.UUID) ([]sqlc.WorkflowSection, error) {
	return s.Queries.ListWorkflowSections(ctx, sqlc.ListWorkflowSectionsParams{WorkflowID: workflow, OrganizationID: org})
}

func (s pgWorkflowStore) OrganizationSections(ctx context.Context, org pgtype.UUID) (map[pgtype.UUID][]sqlc.WorkflowSection, error) {
	rows, err := s.Queries.ListOrganizationWorkflowSections(ctx, org)
	if err != nil {
		return nil, err
	}
	out := map[pgtype.UUID][]sqlc.WorkflowSection{}
	for _, r := range rows {
		out[r.WorkflowID] = append(out[r.WorkflowID], r)
	}
	return out, nil
}

func (s pgWorkflowStore) Delete(ctx context.Context, org, id pgtype.UUID) error {
	n, err := s.Queries.DeleteWorkflow(ctx, sqlc.DeleteWorkflowParams{ID: id, OrganizationID: org})
	if err == nil && n == 0 {
		return errWorkflowNotFound
	}
	return err
}

// WorkflowAPI serves the workflow routes.
type WorkflowAPI struct {
	store workflowStore
	log   *zap.Logger
}

// NewWorkflowAPI returns the handlers. pool is used only when a handler runs,
// so the OpenAPI command passes nil.
func NewWorkflowAPI(pool *pgxpool.Pool, log *zap.Logger) *WorkflowAPI {
	if log == nil {
		log = zap.NewNop()
	}
	a := &WorkflowAPI{log: log.With(zap.String("scope", logging.ScopeAPI))}
	if pool != nil {
		a.store = pgWorkflowStore{pool: pool, Queries: sqlc.New(pool)}
	}
	return a
}

// Workflow is a workflow as the API shows it.
type Workflow struct {
	ID             string                   `json:"id" format:"uuid"`
	OrganizationID string                   `json:"organization_id" format:"uuid" doc:"The organization the workflow belongs to."`
	Name           string                   `json:"name" doc:"A human name such as \"Issue flow\": 1 to 100 characters, no leading or trailing space. Unique in the organization, ignoring case."`
	Description    string                   `json:"description" doc:"What the workflow is for, at most 2000 characters; empty when none."`
	Inputs         []WorkflowDeclaredInput  `json:"inputs" doc:"The inputs a run takes, in order: a step's prompt uses {{name}} for each (IMM-3034)."`
	Outputs        []WorkflowDeclaredOutput `json:"outputs" doc:"The outputs a run produces, in order, each taken from a step's field (IMM-3177). A workflow that calls this one reads them as steps.<step>.output.<name>."`
	Sections       []WorkflowSection        `json:"sections" doc:"The named sections of the top-level steps, in step order (IMM-3258). Each runs from its first step to the next section's; the steps above the first are the unnamed default section. Annotation only: runs ignore them."`
	CreatedBy      string                   `json:"created_by" doc:"The OIDC subject of the person who created it."`
	UpdatedBy      string                   `json:"updated_by" doc:"The OIDC subject of the person who last changed it."`
	CreatedAt      time.Time                `json:"created_at"`
	UpdatedAt      time.Time                `json:"updated_at"`
}

func workflowOut(w sqlc.Workflow) Workflow {
	return Workflow{
		ID: uuidString(w.ID), OrganizationID: uuidString(w.OrganizationID), Name: w.Name, Description: w.Description, Inputs: inputsOf(w.Inputs), Outputs: outputsOf(w.Outputs), Sections: []WorkflowSection{},
		CreatedBy: w.CreatedBy, UpdatedBy: w.UpdatedBy, CreatedAt: w.CreatedAt.Time, UpdatedAt: w.UpdatedAt.Time,
	}
}

// WorkflowOutput is one workflow.
type WorkflowOutput struct {
	Status int
	Body   struct {
		Workflow Workflow `json:"workflow"`
	}
}

// ListWorkflowsOutput is an organization's workflows by name.
type ListWorkflowsOutput struct {
	Body struct {
		Workflows []Workflow `json:"workflows"`
	}
}

// WorkflowsInput names an organization's workflows.
type WorkflowsInput struct {
	OrgID string `path:"orgID" doc:"The organization's id or its slug."`
}

// WorkflowInput names one workflow.
type WorkflowInput struct {
	OrgID      string `path:"orgID" doc:"The organization's id or its slug."`
	WorkflowID string `path:"workflowID" format:"uuid" doc:"The workflow's id."`
}

// CreateWorkflowInput is the request of POST .../workflows.
type CreateWorkflowInput struct {
	OrgID string `path:"orgID" doc:"The organization's id or its slug."`
	Body  struct {
		Name        string                    `json:"name" doc:"The workflow's name: 1 to 100 characters once trimmed. 409 if the organization already has one of that name, ignoring case."`
		Description string                    `json:"description,omitempty" required:"false" doc:"At most 2000 characters. Omitted is empty."`
		Inputs      []WorkflowDeclaredInputIn `json:"inputs,omitempty" required:"false" doc:"The inputs a run takes: at most 20, unique names. Omitted is none."`
	}
}

// PatchWorkflowInput is the request of PATCH .../workflows/{workflowID}.
type PatchWorkflowInput struct {
	OrgID      string `path:"orgID" doc:"The organization's id or its slug."`
	WorkflowID string `path:"workflowID" format:"uuid" doc:"The workflow's id."`
	Body       struct {
		Name        Omittable[string]                     `json:"name,omitempty" required:"false" doc:"Omit to keep. Not null; the same rules as on create."`
		Description Omittable[string]                     `json:"description,omitempty" required:"false" doc:"Omit to keep. Null or an empty string clears it."`
		Inputs      Omittable[[]WorkflowDeclaredInputIn]  `json:"inputs,omitempty" required:"false" doc:"Omit to keep. Not null; the whole new list (an empty list removes every input), validated as on create. 422 for a name a step's output field promotes as a variable (IMM-3233)."`
		Outputs     Omittable[[]WorkflowDeclaredOutputIn] `json:"outputs,omitempty" required:"false" doc:"Omit to keep. Not null; the whole new list (an empty list removes every output). Each is taken from a field of one of the workflow's steps: 422 for an unknown step or field, or a type that does not match."`
		Sections    Omittable[[]WorkflowSectionIn]        `json:"sections,omitempty" required:"false" doc:"Omit to keep. Not null; the whole new list of sections (IMM-3258), at most 50 (an empty list removes every section). An entry with an id keeps that section; one without adds a section. 422 for a first step that is not a top-level step of this workflow, two sections at one step, or a colour outside the palette."`
	}
}

func errNoSuchWorkflow() error { return huma.Error404NotFound("no such workflow") }

func (a *WorkflowAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the workflow store failed; try again")
}

// workflowOrg resolves an organization route's id, as the profiles' orgRealm
// does: the install organization is no organization to a workflow route.
func (a *WorkflowAPI) workflowOrg(ctx context.Context, raw string) (pgtype.UUID, error) {
	id, err := parseUUID(raw)
	if err != nil || !id.Valid || uuidString(id) == db.InstallOrganizationID {
		return id, errNoSuchOrganization()
	}
	if _, err := a.store.GetOrganization(ctx, id); errors.Is(err, pgx.ErrNoRows) {
		return id, errNoSuchOrganization()
	} else if err != nil {
		return id, a.internal(ctx, "read organization", err)
	}
	return id, nil
}

func parseWorkflowID(raw string) (pgtype.UUID, error) {
	u, err := parseUUID(raw)
	if err != nil || !u.Valid {
		return u, errNoSuchWorkflow()
	}
	return u, nil
}

// workflowActor is the signed-in person, or the refusal.
func workflowActor(ctx context.Context, what string) (string, error) {
	if err := refuseToken(ctx, what); err != nil {
		return "", err
	}
	s, ok := SessionFromContext(ctx)
	if !ok {
		return "", huma.Error403Forbidden("only a signed-in user can " + what)
	}
	return s.UserID, nil
}

// hasNULChar reports a NUL character, which a Postgres text value cannot hold:
// it would be a 500 from the driver, so it is the caller's 422.
func hasNULChar(s string) bool { return strings.ContainsRune(s, 0) }

// cleanWorkflowName trims name and refuses a blank or over-long one.
func cleanWorkflowName(name string) (string, error) {
	name = strings.TrimSpace(name)
	switch n := utf8.RuneCountInString(name); {
	case n == 0:
		return "", huma.Error422UnprocessableEntity("name must not be blank")
	case n > maxWorkflowName:
		return "", huma.Error422UnprocessableEntity("name must be at most 100 characters")
	case hasNULChar(name):
		return "", huma.Error422UnprocessableEntity("name must not contain a NUL character")
	}
	return name, nil
}

func cleanWorkflowDescription(d string) (string, error) {
	switch {
	case utf8.RuneCountInString(d) > maxWorkflowDescription:
		return "", huma.Error422UnprocessableEntity("description must be at most 2000 characters")
	case hasNULChar(d):
		return "", huma.Error422UnprocessableEntity("description must not contain a NUL character")
	}
	return d, nil
}

func (a *WorkflowAPI) storeErr(ctx context.Context, what string, err error) error {
	var se huma.StatusError
	switch {
	case errors.As(err, &se):
		// A rule the store checks under its lock (UpdateLocked).
		return err
	case errors.Is(err, errWorkflowNameTaken):
		return huma.Error409Conflict("a workflow with that name already exists in this organization")
	case errors.Is(err, errWorkflowNotFound):
		return errNoSuchWorkflow()
	}
	return a.internal(ctx, what, err)
}

// List is GET /api/v1/orgs/{orgID}/workflows.
func (a *WorkflowAPI) List(ctx context.Context, in *WorkflowsInput) (*ListWorkflowsOutput, error) {
	if err := refuseToken(ctx, "read workflows"); err != nil {
		return nil, err
	}
	org, err := a.workflowOrg(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	rows, err := a.store.List(ctx, org)
	if err != nil {
		return nil, a.internal(ctx, "list workflows", err)
	}
	sections, err := a.store.OrganizationSections(ctx, org)
	if err != nil {
		return nil, a.internal(ctx, "list workflow sections", err)
	}
	out := &ListWorkflowsOutput{}
	out.Body.Workflows = make([]Workflow, 0, len(rows))
	for _, w := range rows {
		o := workflowOut(w)
		o.Sections = sectionsOut(sections[w.ID])
		out.Body.Workflows = append(out.Body.Workflows, o)
	}
	return out, nil
}

// Get is GET /api/v1/orgs/{orgID}/workflows/{workflowID}.
func (a *WorkflowAPI) Get(ctx context.Context, in *WorkflowInput) (*WorkflowOutput, error) {
	if err := refuseToken(ctx, "read workflows"); err != nil {
		return nil, err
	}
	org, err := a.workflowOrg(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	id, err := parseWorkflowID(in.WorkflowID)
	if err != nil {
		return nil, err
	}
	w, err := a.store.Get(ctx, org, id)
	if err != nil {
		return nil, a.storeErr(ctx, "read workflow", err)
	}
	sections, err := a.store.Sections(ctx, org, id)
	if err != nil {
		return nil, a.internal(ctx, "read workflow sections", err)
	}
	out := &WorkflowOutput{}
	out.Body.Workflow = workflowOut(w)
	out.Body.Workflow.Sections = sectionsOut(sections)
	return out, nil
}

// Create is POST /api/v1/orgs/{orgID}/workflows.
func (a *WorkflowAPI) Create(ctx context.Context, in *CreateWorkflowInput) (*WorkflowOutput, error) {
	actor, err := workflowActor(ctx, "create workflows")
	if err != nil {
		return nil, err
	}
	org, err := a.workflowOrg(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	name, err := cleanWorkflowName(in.Body.Name)
	if err != nil {
		return nil, err
	}
	desc, err := cleanWorkflowDescription(in.Body.Description)
	if err != nil {
		return nil, err
	}
	inputs, err := cleanWorkflowInputs(in.Body.Inputs)
	if err != nil {
		return nil, err
	}
	id, err := newUUID()
	if err != nil {
		return nil, a.internal(ctx, "mint workflow id", err)
	}
	w, err := a.store.Create(ctx, sqlc.InsertWorkflowParams{ID: id, OrganizationID: org, Name: name, Description: desc, Inputs: inputsJSON(inputs), CreatedBy: actor})
	if err != nil {
		return nil, a.storeErr(ctx, "store workflow", err)
	}
	a.log.Info("workflow created", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("workflow", uuidString(w.ID)), zap.String("by", actor))
	out := &WorkflowOutput{}
	out.Body.Workflow = workflowOut(w)
	return out, nil
}

// Patch is PATCH /api/v1/orgs/{orgID}/workflows/{workflowID}: the name, the
// description, the inputs, the outputs and the sections (IMM-3258), each kept
// when omitted.
func (a *WorkflowAPI) Patch(ctx context.Context, in *PatchWorkflowInput) (*WorkflowOutput, error) {
	actor, err := workflowActor(ctx, "change workflows")
	if err != nil {
		return nil, err
	}
	if in.Body.Name.Null {
		return nil, huma.Error422UnprocessableEntity("name may be left out but not null")
	}
	if in.Body.Inputs.Null {
		return nil, huma.Error422UnprocessableEntity("inputs may be left out but not null")
	}
	if in.Body.Outputs.Null {
		return nil, huma.Error422UnprocessableEntity("outputs may be left out but not null")
	}
	if in.Body.Sections.Null {
		return nil, huma.Error422UnprocessableEntity("sections may be left out but not null")
	}
	org, err := a.workflowOrg(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	id, err := parseWorkflowID(in.WorkflowID)
	if err != nil {
		return nil, err
	}
	// A field not sent is read from the stored row under the workflow's lock
	// (below), so two PATCHes of different fields cannot overwrite each other
	// (IMM-3253).
	var name, desc string
	if in.Body.Name.Sent {
		if name, err = cleanWorkflowName(in.Body.Name.Value); err != nil {
			return nil, err
		}
	}
	if in.Body.Description.Sent {
		d := in.Body.Description.Value
		if in.Body.Description.Null {
			d = ""
		}
		if desc, err = cleanWorkflowDescription(d); err != nil {
			return nil, err
		}
	}
	var inputs []byte // nil keeps the stored inputs
	var inputList []WorkflowDeclaredInput
	if in.Body.Inputs.Sent {
		if inputList, err = cleanWorkflowInputs(in.Body.Inputs.Value); err != nil {
			return nil, err
		}
		inputs = inputsJSON(inputList)
	}
	var sections []sectionIn
	if in.Body.Sections.Sent {
		if sections, err = cleanSections(in.Body.Sections.Value); err != nil {
			return nil, err
		}
	}
	// p.Outputs nil keeps the stored outputs.
	p := workflowUpdate{UpdateWorkflowParams: sqlc.UpdateWorkflowParams{ID: id, OrganizationID: org, Name: name, Description: desc, Inputs: inputs, UpdatedBy: actor},
		SetSections: in.Body.Sections.Sent, Sections: sections}
	// Every PATCH is a read-modify-write under the workflow's lock (IMM-3253).
	// An input may not take a variable's name (IMM-3233), and an output's
	// source must exist (IMM-3249): both checked against the steps under the
	// lock, so a step write cannot slip in between.
	w, stored, err := a.store.UpdateLocked(ctx, p, func(g workflowGraph, get workflowGetter, p *workflowUpdate) error {
		cur, err := get(ctx, org, id)
		if err != nil {
			return err
		}
		if !in.Body.Name.Sent {
			p.Name = cur.Name
		}
		if !in.Body.Description.Sent {
			p.Description = cur.Description
		}
		if in.Body.Inputs.Sent {
			if err := checkInputVariables(inputList, g.Steps); err != nil {
				return err
			}
		}
		if in.Body.Outputs.Sent {
			callees, err := outputCallees(ctx, org, g, get)
			if err != nil {
				return err
			}
			steps, _ := graphOf(g, callees)
			list, err := cleanWorkflowOutputs(in.Body.Outputs.Value, steps)
			if err != nil {
				return err
			}
			p.Outputs = outputsJSON(list)
		}
		if p.SetSections {
			// Each first step is a top-level step as the steps are under the
			// lock, so a step delete or a move into a body cannot slip in
			// between (IMM-3258).
			if err := checkSections(p.Sections, g.Steps, g.Sections); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, a.storeErr(ctx, "change workflow", err)
	}
	a.log.Info("workflow changed", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("workflow", uuidString(w.ID)), zap.String("by", actor))
	out := &WorkflowOutput{}
	out.Body.Workflow = workflowOut(w)
	out.Body.Workflow.Sections = sectionsOut(stored)
	return out, nil
}

// Delete is DELETE /api/v1/orgs/{orgID}/workflows/{workflowID}.
func (a *WorkflowAPI) Delete(ctx context.Context, in *WorkflowInput) (*struct{}, error) {
	actor, err := workflowActor(ctx, "delete workflows")
	if err != nil {
		return nil, err
	}
	org, err := a.workflowOrg(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	id, err := parseWorkflowID(in.WorkflowID)
	if err != nil {
		return nil, err
	}
	if err := a.store.Delete(ctx, org, id); err != nil {
		return nil, a.storeErr(ctx, "delete workflow", err)
	}
	a.log.Info("workflow deleted", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("workflow", uuidString(id)), zap.String("by", actor))
	return &struct{}{}, nil
}

// outputCallees reads the workflows the steps of g call, so an output may be
// taken from a field they declare; one that is gone is left out.
func outputCallees(ctx context.Context, org pgtype.UUID, g workflowGraph, get workflowGetter) (map[string]*graphCallee, error) {
	out := map[string]*graphCallee{}
	for _, st := range g.Steps {
		if !st.CallWorkflowID.Valid {
			continue
		}
		id := uuidString(st.CallWorkflowID)
		if _, done := out[id]; done {
			continue
		}
		w, err := get(ctx, org, st.CallWorkflowID)
		if errors.Is(err, errWorkflowNotFound) {
			continue
		} else if err != nil {
			return nil, err
		}
		out[id] = &graphCallee{Name: w.Name, Inputs: inputsOf(w.Inputs), Outputs: outputsOf(w.Outputs)}
	}
	return out, nil
}
