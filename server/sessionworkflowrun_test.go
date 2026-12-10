package server

import (
	"context"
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

// denyWorkflowRunsIn grants what inner does except WorkflowRuns: Read in one project.
type denyWorkflowRunsIn struct {
	inner   Authorizer
	project string
}

func (d denyWorkflowRunsIn) Authorize(sub string, scope db.Scope, object, action string) (bool, error) {
	if object == string(WorkflowRuns) && scope.Project == d.project {
		return false, nil
	}
	return d.inner.Authorize(sub, scope, object, action)
}

// Killed by: checking the permission once for the page, or in the wrong
// project, instead of in each session's own project.
func TestWorkflowRunIsFilledPerSessionProject(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	rig.bindAs(t, db.Binding{Role: "Contributor", Domain: rig.project}, db.Binding{Role: "Contributor", Domain: rig.other})
	a := rig.stored(t, rig.project, SessionRunning, "m", activityT0)
	b := rig.stored(t, rig.other, SessionRunning, "m", activityT0.Add(time.Minute))
	rows := map[pgtype.UUID]sqlc.ListSessionWorkflowRunsRow{}
	for i, x := range []struct{ id, project string }{{a, rig.project}, {b, rig.other}} {
		rows[mustUUID(t, x.id)] = sqlc.ListSessionWorkflowRunsRow{SessionID: mustUUID(t, x.id), ProjectID: mustUUID(t, x.project),
			RunID: mustUUID(t, "11111111-1111-4111-8111-11111111111"+string(rune('1'+i))), WorkflowName: "Flow", RunStatus: RunRunning, StepName: "s"}
	}
	rig.db.mu.Lock()
	rig.db.workflowRuns = rows
	rig.db.mu.Unlock()
	rig.api.activity.Authorizer = denyWorkflowRunsIn{inner: rig.api.activity.Authorizer, project: rig.other}
	for _, s := range rig.list(t, "") {
		if has := s.WorkflowRun != nil; has != (s.ID == a) {
			t.Errorf("session %s has workflow_run = %v, want only the one in the allowed project", s.ID, has)
		}
	}
}

// A project token never gets workflow_run, even with a permissive authorizer.
func TestWorkflowRunIsNeverFilledForAToken(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	rig.bindAs(t, db.Binding{Role: "Contributor", Domain: rig.project})
	id := rig.stored(t, rig.project, SessionRunning, "m", activityT0)
	rig.db.mu.Lock()
	rig.db.workflowRuns = map[pgtype.UUID]sqlc.ListSessionWorkflowRunsRow{
		mustUUID(t, id): {SessionID: mustUUID(t, id), ProjectID: mustUUID(t, rig.project), RunID: mustUUID(t, "11111111-1111-4111-8111-111111111111"), WorkflowName: "Flow", RunStatus: RunRunning},
	}
	rig.db.mu.Unlock()
	ctx := context.WithValue(context.Background(), tokenKey{}, &Token{})
	got, err := rig.api.workflowRunsOf(ctx, []pgtype.UUID{mustUUID(t, id)})
	if err != nil || len(got) != 0 {
		t.Fatalf("a token got %v, %v", got, err)
	}
}

// A child run's step session lists under the top run's line, with the child run named (IMM-3181).
func TestWorkflowRunOfAChildStepNamesTheChildRun(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	rig.bindAs(t, db.Binding{Role: "Contributor", Domain: rig.project})
	id := rig.stored(t, rig.project, SessionRunning, "m", activityT0)
	top := mustUUID(t, "11111111-1111-4111-8111-111111111111")
	child := mustUUID(t, "22222222-2222-4222-8222-222222222222")
	rig.db.mu.Lock()
	rig.db.workflowRuns = map[pgtype.UUID]sqlc.ListSessionWorkflowRunsRow{
		mustUUID(t, id): {SessionID: mustUUID(t, id), ProjectID: mustUUID(t, rig.project), RunID: top, WorkflowName: "Deliver", RunStatus: RunRunning, StepName: "Plan", StepRunID: child, StepWorkflowName: "Issue flow", StepAt: pgtype.Timestamptz{Time: activityT0, Valid: true}},
	}
	rig.db.mu.Unlock()
	for _, s := range rig.listProject(t) {
		if s.ID != id {
			continue
		}
		w := s.WorkflowRun
		if w == nil || w.RunID != uuidString(top) || w.WorkflowName != "Deliver" || w.StepRunID != uuidString(child) || w.StepWorkflowName != "Issue flow" || w.At == "" {
			t.Errorf("a child run's step shows %+v", w)
		}
	}
}
