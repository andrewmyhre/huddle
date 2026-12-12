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
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The workflow step groups API (IMM-3170, ADR 0005 section 4.4, epic
// IMM-3162): a group is a labelled box on the graph editor's canvas around some
// of a workflow's steps, under /orgs/{orgID}/workflows/{workflowID}/groups.
// Groups are visual only: the engine never reads them. The run snapshot
// carries the ones its steps are in, for the run page to draw (IMM-3262). No geometry is stored (the box is the bounding box of its
// members) and collapsed or expanded is a browser preference.
//
// Membership is the step's group_id, set through the step's PATCH. A step is in
// at most one group and groups do not nest. Deleting a group keeps its steps.
//
// The permissions are the steps': WorkflowSteps Read, Create, Patch and Delete,
// in the organization, and every handler refuses a token.

const (
	maxGroupLabel = 100
	// maxWorkflowGroups bounds the groups of one workflow.
	maxWorkflowGroups = 50
	defaultGroupColor = "gray"
)

// groupColors are the colours a group may take: names the UI maps to its
// tokens, so no hex value is stored.
var groupColors = []string{"gray", "blue", "green", "amber", "red", "purple", "teal", "pink"}

var (
	errGroupNotFound = errors.New("workflow group not found")
	errGroupLimit    = errors.New("workflow group limit reached")
)

type createGroupIn struct {
	ID, Organization, Workflow pgtype.UUID
	Label, Color, Actor        string
}

type changeGroupIn struct {
	ID, Organization, Workflow pgtype.UUID
	Label, Color, Actor        string
}

// workflowGroupStore is the group half of workflowStepStore.
type workflowGroupStore interface {
	ListGroups(ctx context.Context, org, workflow pgtype.UUID) ([]sqlc.WorkflowStepGroup, error)
	// CreateGroup adds a group, or errGroupLimit at 50.
	CreateGroup(ctx context.Context, in createGroupIn) (sqlc.WorkflowStepGroup, error)
	UpdateGroup(ctx context.Context, in changeGroupIn) (sqlc.WorkflowStepGroup, error)
	// DeleteGroup removes the group and keeps its steps, now in no group.
	DeleteGroup(ctx context.Context, org, workflow, id pgtype.UUID, actor string) error
}

func (s pgWorkflowStepStore) ListGroups(ctx context.Context, org, workflow pgtype.UUID) ([]sqlc.WorkflowStepGroup, error) {
	return s.Queries.ListWorkflowStepGroups(ctx, sqlc.ListWorkflowStepGroupsParams{WorkflowID: workflow, OrganizationID: org})
}

func (s pgWorkflowStepStore) CreateGroup(ctx context.Context, in createGroupIn) (sqlc.WorkflowStepGroup, error) {
	var out sqlc.WorkflowStepGroup
	err := s.locked(ctx, in.Organization, in.Workflow, func(q *sqlc.Queries) error {
		n, err := q.CountWorkflowStepGroups(ctx, in.Workflow)
		if err != nil {
			return err
		}
		if n >= maxWorkflowGroups {
			return errGroupLimit
		}
		if out, err = q.InsertWorkflowStepGroup(ctx, sqlc.InsertWorkflowStepGroupParams{ID: in.ID, WorkflowID: in.Workflow, OrganizationID: in.Organization, Label: in.Label, Color: in.Color, CreatedBy: in.Actor}); err != nil {
			return err
		}
		return q.TouchWorkflow(ctx, sqlc.TouchWorkflowParams{ID: in.Workflow, OrganizationID: in.Organization, UpdatedBy: in.Actor})
	})
	return out, groupErr(err)
}

func (s pgWorkflowStepStore) UpdateGroup(ctx context.Context, in changeGroupIn) (sqlc.WorkflowStepGroup, error) {
	var out sqlc.WorkflowStepGroup
	err := s.locked(ctx, in.Organization, in.Workflow, func(q *sqlc.Queries) error {
		var err error
		if out, err = q.UpdateWorkflowStepGroup(ctx, sqlc.UpdateWorkflowStepGroupParams{ID: in.ID, WorkflowID: in.Workflow, OrganizationID: in.Organization, Label: in.Label, Color: in.Color, UpdatedBy: in.Actor}); err != nil {
			return err
		}
		return q.TouchWorkflow(ctx, sqlc.TouchWorkflowParams{ID: in.Workflow, OrganizationID: in.Organization, UpdatedBy: in.Actor})
	})
	return out, groupErr(err)
}

func (s pgWorkflowStepStore) DeleteGroup(ctx context.Context, org, workflow, id pgtype.UUID, actor string) error {
	return groupErr(s.locked(ctx, org, workflow, func(q *sqlc.Queries) error {
		n, err := q.DeleteWorkflowStepGroup(ctx, sqlc.DeleteWorkflowStepGroupParams{ID: id, WorkflowID: workflow, OrganizationID: org})
		if err != nil {
			return err
		}
		if n == 0 {
			return errGroupNotFound
		}
		return q.TouchWorkflow(ctx, sqlc.TouchWorkflowParams{ID: workflow, OrganizationID: org, UpdatedBy: actor})
	}))
}

// groupErr maps a store error to the package's own.
func groupErr(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return errGroupNotFound
	}
	return err
}

// WorkflowGroup is a group as the API shows it.
type WorkflowGroup struct {
	ID         string    `json:"id" format:"uuid"`
	WorkflowID string    `json:"workflow_id" format:"uuid" doc:"The workflow the group belongs to."`
	Label      string    `json:"label" doc:"The group's heading: 1 to 100 characters, no leading or trailing space."`
	Color      string    `json:"color" doc:"The colour of the group's box, one of gray, blue, green, amber, red, purple, teal or pink."`
	CreatedBy  string    `json:"created_by" doc:"The OIDC subject of the person who created it."`
	UpdatedBy  string    `json:"updated_by" doc:"The OIDC subject of the person who last changed it."`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

func workflowGroupOut(g sqlc.WorkflowStepGroup) WorkflowGroup {
	return WorkflowGroup{ID: uuidString(g.ID), WorkflowID: uuidString(g.WorkflowID), Label: g.Label, Color: g.Color,
		CreatedBy: g.CreatedBy, UpdatedBy: g.UpdatedBy, CreatedAt: g.CreatedAt.Time, UpdatedAt: g.UpdatedAt.Time}
}

// WorkflowGroupOutput is one group.
type WorkflowGroupOutput struct {
	Status int
	Body   struct {
		Group WorkflowGroup `json:"group"`
	}
}

// ListWorkflowGroupsOutput is a workflow's groups, oldest first.
type ListWorkflowGroupsOutput struct {
	Body struct {
		Groups []WorkflowGroup `json:"groups"`
	}
}

// WorkflowGroupInput names one group.
type WorkflowGroupInput struct {
	OrgID      string `path:"orgID" doc:"The organization's id or its slug."`
	WorkflowID string `path:"workflowID" format:"uuid" doc:"The workflow's id."`
	GroupID    string `path:"groupID" format:"uuid" doc:"The group's id."`
}

// CreateWorkflowGroupInput is the request of POST .../workflows/{workflowID}/groups.
type CreateWorkflowGroupInput struct {
	OrgID      string `path:"orgID" doc:"The organization's id or its slug."`
	WorkflowID string `path:"workflowID" format:"uuid" doc:"The workflow's id."`
	Body       struct {
		Label string `json:"label" doc:"The group's heading: 1 to 100 characters once trimmed, no NUL character."`
		Color string `json:"color,omitempty" required:"false" doc:"The colour of the box: gray, blue, green, amber, red, purple, teal or pink. Omitted is gray."`
	}
}

// PatchWorkflowGroupInput is the request of PATCH .../groups/{groupID}.
type PatchWorkflowGroupInput struct {
	OrgID      string `path:"orgID" doc:"The organization's id or its slug."`
	WorkflowID string `path:"workflowID" format:"uuid" doc:"The workflow's id."`
	GroupID    string `path:"groupID" format:"uuid" doc:"The group's id."`
	Body       struct {
		Label Omittable[string] `json:"label,omitempty" required:"false" doc:"Omit to keep. Not null; the same rules as on create."`
		Color Omittable[string] `json:"color,omitempty" required:"false" doc:"Omit to keep. Not null; one of gray, blue, green, amber, red, purple, teal or pink."`
	}
}

func errNoSuchWorkflowGroup() error { return huma.Error404NotFound("no such workflow group") }

func cleanGroupLabel(label string) (string, error) {
	label = strings.TrimSpace(label)
	switch n := utf8.RuneCountInString(label); {
	case n == 0:
		return "", huma.Error422UnprocessableEntity("label must not be blank")
	case n > maxGroupLabel:
		return "", huma.Error422UnprocessableEntity("label must be at most 100 characters")
	case hasNULChar(label):
		return "", huma.Error422UnprocessableEntity("label must not contain a NUL character")
	}
	return label, nil
}

func cleanGroupColor(c string) (string, error) {
	for _, ok := range groupColors {
		if c == ok {
			return c, nil
		}
	}
	return "", huma.Error422UnprocessableEntity("color must be one of " + strings.Join(groupColors, ", "))
}

func (a *WorkflowStepAPI) groupErr(ctx context.Context, what string, err error) error {
	switch {
	case errors.Is(err, errGroupNotFound):
		return errNoSuchWorkflowGroup()
	case errors.Is(err, errGroupLimit):
		return huma.Error422UnprocessableEntity("a workflow may have at most 50 groups")
	case errors.Is(err, errWorkflowNotFound):
		return errNoSuchWorkflow()
	}
	return a.internal(ctx, what, err)
}

func parseGroupID(raw string) (pgtype.UUID, error) {
	u, err := parseUUID(raw)
	if err != nil || !u.Valid {
		return u, errNoSuchWorkflowGroup()
	}
	return u, nil
}

// ListGroups is GET .../workflows/{workflowID}/groups.
func (a *WorkflowStepAPI) ListGroups(ctx context.Context, in *WorkflowStepsInput) (*ListWorkflowGroupsOutput, error) {
	if err := refuseToken(ctx, "read workflow groups"); err != nil {
		return nil, err
	}
	org, wf, err := a.route(ctx, in.OrgID, in.WorkflowID)
	if err != nil {
		return nil, err
	}
	rows, err := a.store.ListGroups(ctx, org, wf)
	if err != nil {
		return nil, a.internal(ctx, "list workflow groups", err)
	}
	out := &ListWorkflowGroupsOutput{}
	out.Body.Groups = make([]WorkflowGroup, 0, len(rows))
	for _, g := range rows {
		out.Body.Groups = append(out.Body.Groups, workflowGroupOut(g))
	}
	return out, nil
}

// CreateGroup is POST .../workflows/{workflowID}/groups.
func (a *WorkflowStepAPI) CreateGroup(ctx context.Context, in *CreateWorkflowGroupInput) (*WorkflowGroupOutput, error) {
	actor, err := workflowActor(ctx, "create workflow groups")
	if err != nil {
		return nil, err
	}
	org, wf, err := a.route(ctx, in.OrgID, in.WorkflowID)
	if err != nil {
		return nil, err
	}
	label, err := cleanGroupLabel(in.Body.Label)
	if err != nil {
		return nil, err
	}
	color := in.Body.Color
	if color == "" {
		color = defaultGroupColor
	}
	if color, err = cleanGroupColor(color); err != nil {
		return nil, err
	}
	id, err := newUUID()
	if err != nil {
		return nil, a.internal(ctx, "mint workflow group id", err)
	}
	g, err := a.store.CreateGroup(ctx, createGroupIn{ID: id, Organization: org, Workflow: wf, Label: label, Color: color, Actor: actor})
	if err != nil {
		return nil, a.groupErr(ctx, "store workflow group", err)
	}
	a.log.Info("workflow group created", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("workflow", uuidString(wf)), zap.String("group", uuidString(g.ID)), zap.String("by", actor))
	out := &WorkflowGroupOutput{}
	out.Body.Group = workflowGroupOut(g)
	return out, nil
}

// PatchGroup is PATCH .../groups/{groupID}: a field left out is kept.
func (a *WorkflowStepAPI) PatchGroup(ctx context.Context, in *PatchWorkflowGroupInput) (*WorkflowGroupOutput, error) {
	actor, err := workflowActor(ctx, "change workflow groups")
	if err != nil {
		return nil, err
	}
	if in.Body.Label.Null || in.Body.Color.Null {
		return nil, huma.Error422UnprocessableEntity("label and color may be left out but not null")
	}
	org, wf, err := a.route(ctx, in.OrgID, in.WorkflowID)
	if err != nil {
		return nil, err
	}
	id, err := parseGroupID(in.GroupID)
	if err != nil {
		return nil, err
	}
	groups, err := a.store.ListGroups(ctx, org, wf)
	if err != nil {
		return nil, a.internal(ctx, "read workflow groups", err)
	}
	var cur *sqlc.WorkflowStepGroup
	for i := range groups {
		if groups[i].ID == id {
			cur = &groups[i]
		}
	}
	if cur == nil {
		return nil, errNoSuchWorkflowGroup()
	}
	c := changeGroupIn{ID: id, Organization: org, Workflow: wf, Label: cur.Label, Color: cur.Color, Actor: actor}
	if in.Body.Label.Sent {
		if c.Label, err = cleanGroupLabel(in.Body.Label.Value); err != nil {
			return nil, err
		}
	}
	if in.Body.Color.Sent {
		if c.Color, err = cleanGroupColor(in.Body.Color.Value); err != nil {
			return nil, err
		}
	}
	g, err := a.store.UpdateGroup(ctx, c)
	if err != nil {
		return nil, a.groupErr(ctx, "change workflow group", err)
	}
	a.log.Info("workflow group changed", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("workflow", uuidString(wf)), zap.String("group", uuidString(g.ID)), zap.String("by", actor))
	out := &WorkflowGroupOutput{}
	out.Body.Group = workflowGroupOut(g)
	return out, nil
}

// DeleteGroup is DELETE .../groups/{groupID}: the group's steps stay.
func (a *WorkflowStepAPI) DeleteGroup(ctx context.Context, in *WorkflowGroupInput) (*struct{}, error) {
	actor, err := workflowActor(ctx, "delete workflow groups")
	if err != nil {
		return nil, err
	}
	org, wf, err := a.route(ctx, in.OrgID, in.WorkflowID)
	if err != nil {
		return nil, err
	}
	id, err := parseGroupID(in.GroupID)
	if err != nil {
		return nil, err
	}
	if err := a.store.DeleteGroup(ctx, org, wf, id, actor); err != nil {
		return nil, a.groupErr(ctx, "delete workflow group", err)
	}
	a.log.Info("workflow group deleted", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("workflow", uuidString(wf)), zap.String("group", uuidString(id)), zap.String("by", actor))
	return &struct{}{}, nil
}
