package server

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
)

// A run's permission mode over Postgres (IMM-3235): migration 000129's column
// and CHECK, the start route storing and reading it, InsertChildWorkflowRun
// copying it from the parent, and the engine launching every step session of
// the tree in it. workflow_run_mode_test.go runs the same rules in memory.

func (f *engineFix) setRunMode(id pgtype.UUID, mode string) {
	f.t.Helper()
	if _, err := f.pool.Exec(f.ctx, `UPDATE workflow_runs SET permission_mode = $2 WHERE id = $1`, id, pgtype.Text{String: mode, Valid: mode != ""}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *engineFix) launchModes() map[string]string {
	f.fake.mu.Lock()
	defer f.fake.mu.Unlock()
	out := map[string]string{}
	for _, l := range f.fake.launches {
		out[l.Title] = l.PermissionMode
	}
	return out
}

// TestRunPermissionModeOverPostgres: the CHECK takes the three modes and null
// and refuses anything else; a start naming auto stores it and the read
// returns it, one naming none reads null, and a personal token's naming none
// stores ask (IMM-3242).
func TestRunPermissionModeOverPostgres(t *testing.T) {
	t.Parallel()
	f := newEngineFix(t, always("Ok"))
	id := f.insertRun(f.snapshot(flowSpec{names: []string{"A"}}), nil, RunPending)
	for _, m := range []string{"ask", "accept_edits", "auto", ""} {
		f.setRunMode(id, m)
	}
	if _, err := f.pool.Exec(f.ctx, `UPDATE workflow_runs SET permission_mode = 'yolo' WHERE id = $1`, id); err == nil {
		t.Fatal("the CHECK took an unknown mode")
	}

	// The start route over the real store.
	sctx := noteRequestSession(context.Background(), &Session{UserID: testSub})
	org, err := f.q.GetProject(f.ctx, f.project)
	if err != nil {
		t.Fatal(err)
	}
	wfIn := &CreateWorkflowInput{OrgID: uuidString(org.OrganizationID)}
	wfIn.Body.Name = "moded"
	w, err := NewWorkflowAPI(f.pool, nil).Create(sctx, wfIn)
	if err != nil {
		t.Fatal(err)
	}
	stIn := &CreateWorkflowStepInput{OrgID: uuidString(org.OrganizationID), WorkflowID: w.Body.Workflow.ID}
	stIn.Body.Name, stIn.Body.Prompt = "A", "do it"
	if _, err := NewWorkflowStepAPI(f.pool, nil).Create(sctx, stIn); err != nil {
		t.Fatal(err)
	}
	api := NewWorkflowRunAPI(f.pool, nil).WithRunner(&recordingRunner{}).
		WithPermissionCheck(func(context.Context, string, pgtype.UUID, Permission) bool { return true })
	for _, m := range []string{"auto", ""} {
		in := &StartWorkflowRunInput{ProjectID: uuidString(f.project)}
		in.Body.WorkflowID, in.Body.PermissionMode = w.Body.Workflow.ID, m
		out, err := api.Start(sctx, in)
		if err != nil {
			t.Fatalf("start %q: %v", m, err)
		}
		got, err := api.Get(sctx, &WorkflowRunInput{ProjectID: uuidString(f.project), RunID: out.Body.Run.ID})
		if err != nil {
			t.Fatal(err)
		}
		pm := got.Body.Run.PermissionMode
		if m == "" && pm != nil || m != "" && (pm == nil || *pm != m) {
			t.Errorf("start %q: read %v", m, pm)
		}
		list, err := api.List(sctx, &WorkflowRunsInput{ProjectID: uuidString(f.project)})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range list.Body.Runs {
			if r.ID == out.Body.Run.ID && (m == "" && r.PermissionMode != nil || m != "" && (r.PermissionMode == nil || *r.PermissionMode != m)) {
				t.Errorf("start %q: list read %v", m, r.PermissionMode)
			}
		}
	}

	// A personal token's start naming no mode stores ask (IMM-3242), so its
	// steps and child runs never inherit the project's Auto default.
	ptok := notePersonalToken(sctx, &PersonalToken{User: testSub})
	in := &StartWorkflowRunInput{ProjectID: uuidString(f.project)}
	in.Body.WorkflowID = w.Body.Workflow.ID
	out, err := api.Start(ptok, in)
	if err != nil {
		t.Fatalf("personal token start: %v", err)
	}
	var stored pgtype.Text
	if err := f.pool.QueryRow(f.ctx, `SELECT permission_mode FROM workflow_runs WHERE id = $1`, mustUUID(t, out.Body.Run.ID)).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored.String != PermissionModeAsk || !stored.Valid {
		t.Errorf("personal token start with no mode stored %+v, want ask", stored)
	}
}

// TestRunPermissionModeTreeOverPostgres: the engine over Postgres launches
// every step session of a sub-workflow run and a for-each body run in the
// top run's mode, each child row has it from the SQL insert, and a starter
// without PermissionRules: Create does not fail the run (the cap is per step
// session, in the session layer). No mode: every launch inherits.
func TestRunPermissionModeTreeOverPostgres(t *testing.T) {
	t.Parallel()
	sub, _ := parentAndChild()
	for _, c := range []struct {
		name   string
		snap   WorkflowRunSnapshot
		script func(StepLaunch) StepResult
		mode   string
	}{
		{"sub_workflow", sub, always("Ok"), PermissionModeAuto},
		{"for-each body", bodyFlow(2), dbIDs("a", "b"), PermissionModeAcceptEdits},
		{"inherit", sub, always("Ok"), ""},
		{"ask on the row", sub, always("Ok"), PermissionModeAsk}, // as a personal token's start stores it (IMM-3242)
	} {
		f := newEngineFix(t, c.script)
		f.allow = func(_ string, p Permission) bool { return p != rulesCreatePermission }
		id := f.insertRun(c.snap, map[string]string{"repo": "huddle"}, RunPending)
		f.setRunMode(id, c.mode)
		f.run(id)
		okRun(t, f.get(id), RunFinished)
		rows, err := f.pool.Query(f.ctx, `SELECT permission_mode FROM workflow_runs WHERE root_run_id = $1`, id)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for rows.Next() {
			var m pgtype.Text
			if err := rows.Scan(&m); err != nil {
				t.Fatal(err)
			}
			n++
			if m.String != c.mode || m.Valid != (c.mode != "") {
				t.Errorf("%s: child run's mode %+v, want %q", c.name, m, c.mode)
			}
		}
		rows.Close()
		if n == 0 {
			t.Fatalf("%s: no child runs", c.name)
		}
		modes := f.launchModes()
		if len(modes) < 3 {
			t.Errorf("%s: launches %v", c.name, modes)
		}
		for title, m := range modes {
			if m != c.mode {
				t.Errorf("%s: step %q launched in %q, want %q", c.name, title, m, c.mode)
			}
		}
	}
}
