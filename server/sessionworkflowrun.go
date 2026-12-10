package server

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
)

// SessionWorkflowRun is the workflow run a session is a step of (IMM-3173),
// for the sessions lists to group a run's step sessions under one line.
type SessionWorkflowRun struct {
	RunID        string `json:"run_id" format:"uuid" doc:"The run the session is a step of. Its page is the run's own."`
	WorkflowName string `json:"workflow_name" doc:"The workflow's name when the run started (a run keeps it after the workflow is renamed or deleted)."`
	Status       string `json:"status" enum:"pending,running,waiting,finished,failed,cancelled" doc:"The run's status; waiting when an approval gate of the run waits for a person."`
	StepName     string `json:"step_name" doc:"The step the session runs, as the run's snapshot names it."`
	Seq          int    `json:"seq" doc:"The step's place in its own run, 0-based, in the order the steps ran."`
	// IMM-3181: a child run's step sessions group under the TOP run's line, so
	// run_id, workflow_name and status above are the top run's. These name the run
	// the step actually ran in, set only when that is a child run.
	StepRunID        string `json:"step_run_id,omitempty" format:"uuid" doc:"The child run the step ran in (IMM-3181), when it is not the run above; absent for a step of the top run."`
	StepWorkflowName string `json:"step_workflow_name,omitempty" doc:"The child run's workflow name; absent when step_run_id is."`
	At               string `json:"at,omitempty" format:"date-time" doc:"When the step started, to order the steps of a run tree under one line (seq is per run)."`
}

var workflowRunsRead = Permission{Resource: WorkflowRuns, Verb: Read}

// workflowRunsOf is the run of each of ids that is a workflow step session, by
// session id, for the sessions the caller may read runs of: one read for a
// page. A session whose project does not grant the caller WorkflowRuns: Read
// has no entry, so it lists as an ordinary session without the workflow's
// name. A project token never has it (runs are for people, as on the runs
// routes), and an error in the permission check is a denial.
func (a *SessionAPI) workflowRunsOf(ctx context.Context, ids []pgtype.UUID) (map[string]*SessionWorkflowRun, error) {
	if len(ids) == 0 || a.activity.Authorizer == nil {
		return nil, nil
	}
	if _, isToken := TokenFromContext(ctx); isToken {
		return nil, nil
	}
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, nil
	}
	rows, err := a.q.ListSessionWorkflowRuns(ctx, ids)
	if err != nil {
		return nil, a.internal(ctx, "list session workflow runs", err)
	}
	allowed := map[string]bool{}
	out := make(map[string]*SessionWorkflowRun, len(rows))
	for _, r := range rows {
		project := uuidString(r.ProjectID)
		may, seen := allowed[project]
		if !seen {
			var err error
			may, err = a.activity.Authorizer.Authorize(s.UserID, db.Scope{Project: project}, string(workflowRunsRead.Resource), string(workflowRunsRead.Verb))
			if err != nil {
				a.log.Warn("workflow runs rbac check failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("project", project), zap.Error(err))
				may = false
			}
			allowed[project] = may
		}
		if !may {
			continue
		}
		out[uuidString(r.SessionID)] = &SessionWorkflowRun{
			RunID: uuidString(r.RunID), WorkflowName: r.WorkflowName, Status: r.RunStatus, StepName: r.StepName, Seq: int(r.Seq),
		}
		if r.StepRunID.Valid && r.StepRunID != r.RunID {
			w := out[uuidString(r.SessionID)]
			w.StepRunID, w.StepWorkflowName = uuidString(r.StepRunID), r.StepWorkflowName
		}
		if r.StepAt.Valid {
			out[uuidString(r.SessionID)].At = r.StepAt.Time.UTC().Format(time.RFC3339Nano)
		}
	}
	return out, nil
}

// fillWorkflowRuns sets WorkflowRun on each of a project listing's sessions.
func (a *SessionAPI) fillWorkflowRuns(ctx context.Context, cs []Conversation) error {
	ids := make([]pgtype.UUID, 0, len(cs))
	for i := range cs {
		if id, err := parseUUID(cs[i].ID); err == nil {
			ids = append(ids, id)
		}
	}
	runs, err := a.workflowRunsOf(ctx, ids)
	if err != nil {
		return err
	}
	for i := range cs {
		cs[i].WorkflowRun = runs[cs[i].ID]
	}
	return nil
}
