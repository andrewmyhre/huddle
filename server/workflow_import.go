package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The workflow YAML routes (IMM-3082, part of IMM-3080): export one workflow
// as a file and import a file as a new workflow. The format and its checks are
// workflow_yaml.go's (IMM-3081); this file is the HTTP and the writes.
//
// Import never updates in place. It validates the whole file first (the
// format's checks, then the names of the called workflows, which only the
// importing organization can resolve), and only then writes the workflow, its
// steps, answers, links and canvas places in ONE transaction, so a refused
// file writes nothing and a failure half way leaves nothing behind. A name the
// organization already has gets " (2)", " (3)" and so on.
//
// A step that calls a workflow (sub_workflow, for_each) names it by name. The
// name of the workflow being imported means the new workflow itself, a
// self-call (ADR 0005 D14), even when the new workflow is renamed to avoid a
// clash. Any other name must be a workflow of the organization.

// importStep is one step of an import, with every id minted ahead so the
// store only inserts.
type importStep struct {
	In createStepIn
	// Answers are the ids of In.Answers, in order.
	AnswerIDs []pgtype.UUID
	// Canvas is the step's place, when the file gave one.
	Canvas *[2]float64
}

// importLink is one link, by the ids minted for the steps and answers.
type importLink struct {
	ID, From, Answer, To pgtype.UUID
}

// importPlan is a whole workflow ready to write.
type importPlan struct {
	Workflow sqlc.InsertWorkflowParams
	Steps    []importStep
	Links    []importLink
	Actor    string
}

// Graph is the steps and links of a workflow, read from one snapshot.
func (s pgWorkflowStore) Graph(ctx context.Context, org, workflow pgtype.UUID) (workflowGraph, error) {
	if _, err := s.Get(ctx, org, workflow); err != nil {
		return workflowGraph{}, err
	}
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

// Import writes the plan in one transaction. A name the organization already
// has is errWorkflowNameTaken, which the caller answers by choosing the next
// suffix.
func (s pgWorkflowStore) Import(ctx context.Context, p importPlan) (sqlc.Workflow, error) {
	var out sqlc.Workflow
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	q := sqlc.New(tx)
	out, err = q.InsertWorkflow(ctx, p.Workflow)
	if isUniqueViolation(err) {
		return out, errWorkflowNameTaken
	} else if err != nil {
		return out, err
	}
	org, wf := p.Workflow.OrganizationID, p.Workflow.ID
	var ids []pgtype.UUID
	var xs, ys []float64
	for _, st := range p.Steps {
		in := st.In
		ml, mr, cl := resourceText(in.Resources)
		if _, err := q.InsertWorkflowStep(ctx, sqlc.InsertWorkflowStepParams{ID: in.ID, WorkflowID: wf, OrganizationID: org,
			Kind: in.Kind, Name: in.Name, Prompt: in.Prompt, SkillName: in.Skill, ProfileName: in.Profile, MemoryLimit: ml, MemoryRequest: mr, CpuLimit: cl,
			CallWorkflowID: in.CallWorkflow, InputMap: inputMapJSON(in.InputMap), ListPath: in.ListPath, Concurrency: concurrencyOf(in.Concurrency), OutputFields: outputFieldsJSON(in.OutputFields), ShowOutputs: showOutputsJSON(in.ShowOutputs), CreatedBy: p.Actor}); err != nil {
			if isUniqueViolation(err) {
				return out, errStepNameTaken
			}
			return out, err
		}
		for i, a := range in.Answers {
			if _, err := q.InsertWorkflowStepAnswer(ctx, sqlc.InsertWorkflowStepAnswerParams{ID: st.AnswerIDs[i], StepID: in.ID, WorkflowID: wf, OrganizationID: org,
				Label: a.Label, Condition: deref(a.Condition), Position: int32(i)}); err != nil {
				return out, err
			}
		}
		if st.Canvas != nil {
			ids, xs, ys = append(ids, in.ID), append(xs, st.Canvas[0]), append(ys, st.Canvas[1])
		}
	}
	if len(ids) > 0 {
		n, err := q.SetWorkflowStepLayout(ctx, sqlc.SetWorkflowStepLayoutParams{WorkflowID: wf, OrganizationID: org, Ids: ids, Xs: xs, Ys: ys})
		if err != nil {
			return out, err
		}
		if int(n) != len(ids) {
			return out, errLayoutStep
		}
	}
	for _, l := range p.Links {
		if _, err := q.InsertWorkflowStepLink(ctx, sqlc.InsertWorkflowStepLinkParams{ID: l.ID, WorkflowID: wf, OrganizationID: org,
			FromStepID: l.From, AnswerID: l.Answer, ToStepID: l.To, CreatedBy: p.Actor}); err != nil {
			return out, err
		}
	}
	return out, tx.Commit(ctx)
}

// ExportWorkflowInput names the workflow to export.
type ExportWorkflowInput = WorkflowInput

// ExportWorkflowOutput is the file.
type ExportWorkflowOutput struct {
	ContentType        string `header:"Content-Type"`
	ContentDisposition string `header:"Content-Disposition"`
	ContentLength      string `header:"Content-Length"`
	NoSniff            string `header:"X-Content-Type-Options"`
	Body               []byte
}

// ImportWorkflowInput is the request of POST .../workflows/import.
type ImportWorkflowInput struct {
	OrgID   string `path:"orgID" doc:"The organization's id or its slug."`
	RawBody []byte `contentType:"application/yaml" doc:"The workflow file (version 1), at most 1 MiB. See docs/workflows.md, YAML format."`
}

// exportFilename is <slug>.yaml, the slug being the workflow's name as the
// format's keys write it.
func exportFilename(name string) string {
	slug := stepSlugOf(name)
	if len(slug) > maxStepName {
		slug = strings.Trim(slug[:maxStepName], "_")
	}
	if slug == "" {
		slug = "workflow"
	}
	return slug + ".yaml"
}

// Export is GET .../workflows/{workflowID}/export.
func (a *WorkflowAPI) Export(ctx context.Context, in *ExportWorkflowInput) (*ExportWorkflowOutput, error) {
	if err := refuseToken(ctx, "export workflows"); err != nil {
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
	g, err := a.store.Graph(ctx, org, id)
	if err != nil {
		return nil, a.storeErr(ctx, "read workflow graph", err)
	}
	all, err := a.store.List(ctx, org)
	if err != nil {
		return nil, a.internal(ctx, "list workflows", err)
	}
	callee := make(map[pgtype.UUID]string, len(all))
	for _, o := range all {
		callee[o.ID] = o.Name
	}
	data, err := ExportWorkflowYAML(w, g.Steps, g.Links, callee)
	if err != nil {
		return nil, a.internal(ctx, "write workflow yaml", err)
	}
	return &ExportWorkflowOutput{ContentType: "application/yaml", ContentLength: strconv.Itoa(len(data)), NoSniff: "nosniff",
		ContentDisposition: mime.FormatMediaType("attachment", map[string]string{"filename": exportFilename(w.Name)}), Body: data}, nil
}

// importProblems is the 400 for a refused file: every problem with its path.
func importProblems(probs []Problem) error {
	details := make([]error, 0, len(probs))
	for _, p := range probs {
		msg := p.Message
		if p.Line > 0 {
			msg += " (line " + strconv.Itoa(p.Line) + ")"
		}
		loc := "body"
		if p.Path != "" {
			loc = "body." + p.Path
		}
		details = append(details, &huma.ErrorDetail{Location: loc, Message: msg})
	}
	noun := "problems"
	if len(probs) == 1 {
		noun = "problem"
	}
	return huma.NewError(http.StatusBadRequest, fmt.Sprintf("the workflow file has %d %s; nothing was imported", len(probs), noun), details...)
}

// clashName is name, or name with " (2)", " (3)" and so on until the
// organization has none of that name (ignoring case). The base is cut so the
// whole stays within the name limit.
func clashName(name string, taken map[string]bool) string {
	if !taken[strings.ToLower(name)] {
		return name
	}
	for n := 2; ; n++ {
		suffix := " (" + strconv.Itoa(n) + ")"
		base := name
		if utf8.RuneCountInString(base)+len(suffix) > maxWorkflowName {
			base = strings.TrimRight(string([]rune(base)[:maxWorkflowName-len(suffix)]), " ")
		}
		if c := base + suffix; !taken[strings.ToLower(c)] {
			return c
		}
	}
}

// planImport turns a valid document into a plan. existing is the
// organization's workflows by lowercase name; a callee naming the document's
// own workflow is the new one. Unknown callees are Problems.
func planImport(doc *WorkflowDoc, org pgtype.UUID, actor string, existing map[string]pgtype.UUID, name string) (*importPlan, []Problem, error) {
	wfID, err := newUUID()
	if err != nil {
		return nil, nil, err
	}
	inputs := make([]WorkflowDeclaredInputIn, 0, len(doc.Inputs))
	for _, in := range doc.Inputs {
		inputs = append(inputs, WorkflowDeclaredInputIn{Name: in.Name, Label: in.Label, Required: in.Required, Description: in.Description})
	}
	clean, err := cleanWorkflowInputs(inputs)
	if err != nil {
		return nil, []Problem{{Path: "inputs", Message: err.Error()}}, nil
	}
	plan := &importPlan{Actor: actor, Workflow: sqlc.InsertWorkflowParams{ID: wfID, OrganizationID: org, Name: name, Description: doc.Description, Inputs: inputsJSON(clean), CreatedBy: actor}}

	var probs []Problem
	own := strings.ToLower(doc.Name)
	stepIDs := map[string]pgtype.UUID{}
	for _, s := range doc.Steps {
		id, err := newUUID()
		if err != nil {
			return nil, nil, err
		}
		stepIDs[s.Key] = id
	}
	for i, s := range doc.Steps {
		in := createStepIn{ID: stepIDs[s.Key], Organization: org, Workflow: wfID, Kind: s.Kind, Name: s.Name, Prompt: s.Prompt, Skill: s.Skill, Profile: s.Profile, Actor: actor}
		if s.Workflow != "" {
			switch callee, ok := existing[strings.ToLower(s.Workflow)]; {
			case strings.ToLower(s.Workflow) == own:
				in.CallWorkflow = wfID
			case ok:
				in.CallWorkflow = callee
			default:
				probs = append(probs, Problem{Path: fmt.Sprintf("steps[%d].workflow", i), Message: "no workflow named " + quote(s.Workflow) + " in this organization (a workflow may call itself by its own name)"})
			}
		}
		in.InputMap = s.Inputs
		in.ListPath = s.List
		in.OutputFields = outputFieldsOfDoc(s.OutputFields)
		in.ShowOutputs = s.Show
		if s.Concurrency != nil {
			in.Concurrency = *s.Concurrency
		}
		st := importStep{In: in}
		answerIDs := map[string]pgtype.UUID{}
		for _, a := range s.Answers {
			id, err := newUUID()
			if err != nil {
				return nil, nil, err
			}
			c := a.Condition
			in.Answers = append(in.Answers, answerIn{ID: id, Label: a.Label, Condition: &c})
			st.AnswerIDs = append(st.AnswerIDs, id)
			answerIDs[a.Key] = id
		}
		st.In.Answers = in.Answers
		if s.Canvas != nil && s.Canvas.X != nil && s.Canvas.Y != nil {
			st.Canvas = &[2]float64{*s.Canvas.X, *s.Canvas.Y}
		}
		plan.Steps = append(plan.Steps, st)

		link := func(answer pgtype.UUID, t *Targets) error {
			if t == nil {
				return nil
			}
			targets := []pgtype.UUID{{}} // invalid: End
			if len(t.Keys) > 0 {
				targets = targets[:0]
				for _, k := range t.Keys {
					targets = append(targets, stepIDs[k])
				}
			}
			for _, to := range targets {
				id, err := newUUID()
				if err != nil {
					return err
				}
				plan.Links = append(plan.Links, importLink{ID: id, From: stepIDs[s.Key], Answer: answer, To: to})
			}
			return nil
		}
		if err := link(pgtype.UUID{}, s.Next); err != nil {
			return nil, nil, err
		}
		for _, a := range s.Answers {
			if err := link(answerIDs[a.Key], a.Next); err != nil {
				return nil, nil, err
			}
		}
	}
	if len(probs) > 0 {
		return nil, probs, nil
	}
	// Links are listed by created_at, then id, and one transaction gives
	// every row the same created_at: hand the ids out in ascending order so
	// the order of a parallel split's targets in the file is kept.
	ids := make([]pgtype.UUID, len(plan.Links))
	for i, l := range plan.Links {
		ids[i] = l.ID
	}
	sort.Slice(ids, func(i, j int) bool { return bytes.Compare(ids[i].Bytes[:], ids[j].Bytes[:]) < 0 })
	for i := range plan.Links {
		plan.Links[i].ID = ids[i]
	}
	return plan, nil, nil
}

// Import is POST .../workflows/import.
func (a *WorkflowAPI) Import(ctx context.Context, in *ImportWorkflowInput) (*WorkflowOutput, error) {
	actor, err := workflowActor(ctx, "import workflows")
	if err != nil {
		return nil, err
	}
	org, err := a.workflowOrg(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	doc, probs := ImportWorkflowYAML(in.RawBody)
	if len(probs) > 0 {
		return nil, importProblems(probs)
	}
	// A suffix chosen from a list can lose a race to another create: choose
	// again from a fresh list a few times before giving up with a 409.
	for attempt := 0; attempt < 3; attempt++ {
		all, err := a.store.List(ctx, org)
		if err != nil {
			return nil, a.internal(ctx, "list workflows", err)
		}
		existing := make(map[string]pgtype.UUID, len(all))
		taken := make(map[string]bool, len(all))
		for _, w := range all {
			existing[strings.ToLower(w.Name)] = w.ID
			taken[strings.ToLower(w.Name)] = true
		}
		plan, probs, err := planImport(doc, org, actor, existing, clashName(doc.Name, taken))
		if err != nil {
			return nil, a.internal(ctx, "plan workflow import", err)
		}
		if len(probs) > 0 {
			return nil, importProblems(probs)
		}
		w, err := a.store.Import(ctx, *plan)
		if errors.Is(err, errStepNameTaken) {
			// The file's names were checked unique, so this is a step name
			// the database folds differently: report it as the file's problem.
			return nil, importProblems([]Problem{{Path: "steps", Message: "two steps have the same name once the database compares them"}})
		}
		if errors.Is(err, errWorkflowNameTaken) {
			continue
		}
		if err != nil {
			return nil, a.storeErr(ctx, "import workflow", err)
		}
		a.log.Info("workflow imported", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("workflow", uuidString(w.ID)), zap.Int("steps", len(plan.Steps)), zap.String("by", actor))
		out := &WorkflowOutput{}
		out.Body.Workflow = workflowOut(w)
		return out, nil
	}
	return nil, huma.Error409Conflict("a workflow with that name already exists in this organization")
}
