package server

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// denyWorkflowRuns is an authorizer that grants everything inner does except
// WorkflowRuns: Read.
type denyWorkflowRuns struct{ inner Authorizer }

func (d denyWorkflowRuns) Authorize(sub string, scope db.Scope, object, action string) (bool, error) {
	if object == string(WorkflowRuns) {
		return false, nil
	}
	return d.inner.Authorize(sub, scope, object, action)
}

// Killed by: dropping WorkflowRun from Conversation or ActivitySession, from
// the project listing's fill or the Activity fill, filling an ordinary
// session, or filling for a caller who lacks WorkflowRuns: Read (IMM-3173).
func TestSessionListsGroupAWorkflowStepSession(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	rig.bindAs(t, db.Binding{Role: "Contributor", Domain: rig.project})
	step := rig.stored(t, rig.project, SessionRunning, "m", activityT0)
	plain := rig.stored(t, rig.project, SessionIdle, "m", activityT0.Add(time.Minute))
	run := mustUUID(t, "11111111-1111-4111-8111-111111111111")
	rig.db.mu.Lock()
	rig.db.workflowRuns = map[pgtype.UUID]sqlc.ListSessionWorkflowRunsRow{
		mustUUID(t, step): {SessionID: mustUUID(t, step), ProjectID: mustUUID(t, rig.project), RunID: run, WorkflowName: "Issue flow", RunStatus: RunRunning, StepName: "Implement", Seq: 2},
	}
	rig.db.mu.Unlock()

	check := func(where string, got *SessionWorkflowRun) {
		t.Helper()
		if got == nil || got.RunID != uuidString(run) || got.WorkflowName != "Issue flow" || got.Status != RunRunning || got.StepName != "Implement" || got.Seq != 2 {
			t.Errorf("%s shows %+v", where, got)
		}
	}
	for _, s := range rig.listProject(t) {
		if s.ID == step {
			check("the project listing", s.WorkflowRun)
		} else if s.WorkflowRun != nil {
			t.Errorf("the project listing shows an ordinary session as a step: %+v", s.WorkflowRun)
		}
	}
	for _, s := range rig.list(t, "") {
		if s.ID == step {
			check("the Activity listing", s.WorkflowRun)
		} else if s.ID == plain && s.WorkflowRun != nil {
			t.Errorf("the Activity listing shows an ordinary session as a step: %+v", s.WorkflowRun)
		}
	}

	// A caller who may read sessions but not runs sees an ordinary session.
	rig.api.activity.Authorizer = denyWorkflowRuns{inner: rig.api.activity.Authorizer}
	for _, s := range rig.listProject(t) {
		if s.WorkflowRun != nil {
			t.Errorf("the project listing leaks the run to a caller without WorkflowRuns: Read: %+v", s.WorkflowRun)
		}
	}
	got := rig.list(t, "")
	if len(got) != 2 {
		t.Fatalf("activity = %v", sessionIDs(got))
	}
	for _, s := range got {
		if s.WorkflowRun != nil {
			t.Errorf("the Activity listing leaks the run to a caller without WorkflowRuns: Read: %+v", s.WorkflowRun)
		}
	}
}
