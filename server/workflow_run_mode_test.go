package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// A workflow run started in a chosen permission mode (IMM-3235), without
// Postgres: the start route's rights and validation, the engine passing the
// run's mode to every step session of its tree, and the session layer
// starting a step in it (capped to Ask for a starter who lost the right).
// workflow_run_mode_db_test.go runs the store and the engine over Postgres.

// modeRunStore is a workflowRunStore with one runnable workflow; Insert keeps
// what it was given.
type modeRunStore struct {
	workflowRunStore
	inserted []insertRunIn
}

func (s *modeRunStore) GetProject(_ context.Context, id pgtype.UUID) (sqlc.Project, error) {
	return sqlc.Project{ID: id}, nil
}

func (s *modeRunStore) Snapshot(context.Context, pgtype.UUID, pgtype.UUID) (WorkflowRunSnapshot, error) {
	return wf(flowSpec{names: []string{"A"}}), nil
}

func (s *modeRunStore) Insert(_ context.Context, in insertRunIn) (sqlc.WorkflowRun, error) {
	s.inserted = append(s.inserted, in)
	return sqlc.WorkflowRun{ID: in.ID, ProjectID: in.Project, WorkflowID: in.Workflow, Status: RunPending, StartedBy: in.Actor,
		Inputs: []byte(`{}`), Snapshot: []byte(`{}`), PermissionMode: pgtype.Text{String: in.PermissionMode, Valid: in.PermissionMode != ""}}, nil
}

// TestStartWorkflowRunInAPermissionMode: absent stores inherit and reads null;
// ask needs nothing more; accept_edits and auto need PermissionRules: Create
// (403 without it, and with no check wired, before anything is stored); a
// personal token may name only ask, and one naming none stores ask
// (IMM-3242); anything else is 422.
// Kills: storing the mode unchecked (the 403 cases store a run); checking the
// right for ask (the ask case is refused); letting a personal token through
// on its user's right; dropping the mode on insert or read; skipping the
// check for accept_edits (its 201 cases assert the check); letting a
// personal token's run inherit the default (its absent case stores "").
func TestStartWorkflowRunInAPermissionMode(t *testing.T) {
	t.Parallel()
	p := "a0000000-0000-4000-8000-000000000001"
	sctx := noteRequestSession(context.Background(), &Session{UserID: testSub})
	ptok := notePersonalToken(sctx, &PersonalToken{User: testSub})
	for _, c := range []struct {
		name   string
		ctx    context.Context
		mode   string
		rights bool
		noMay  bool
		want   int
		stored string // the mode stored and read, when it is not mode
	}{
		{"absent", sctx, "", false, false, http.StatusCreated, ""},
		{"ask without the right", sctx, "ask", false, false, http.StatusCreated, ""},
		{"accept_edits with the right", sctx, "accept_edits", true, false, http.StatusCreated, ""},
		{"auto with the right", sctx, "auto", true, false, http.StatusCreated, ""},
		{"accept_edits without the right", sctx, "accept_edits", false, false, http.StatusForbidden, ""},
		{"auto without the right", sctx, "auto", false, false, http.StatusForbidden, ""},
		{"auto with no check wired", sctx, "auto", true, true, http.StatusForbidden, ""},
		{"auto by a personal token", ptok, "auto", true, false, http.StatusForbidden, ""},
		{"accept_edits by a personal token", ptok, "accept_edits", true, false, http.StatusForbidden, ""},
		{"ask by a personal token", ptok, "ask", true, false, http.StatusCreated, ""},
		{"absent by a personal token", ptok, "", true, false, http.StatusCreated, PermissionModeAsk},
		{"unknown", sctx, "yolo", true, false, http.StatusUnprocessableEntity, ""},
		{"wrong case", sctx, "Auto", true, false, http.StatusUnprocessableEntity, ""},
	} {
		store := &modeRunStore{}
		api := NewWorkflowRunAPI(nil, nil)
		api.store = store
		var asked []Permission
		if !c.noMay {
			rights := c.rights
			api.WithPermissionCheck(func(_ context.Context, sub string, _ pgtype.UUID, perm Permission) bool {
				asked = append(asked, perm)
				return rights && sub == testSub
			})
		}
		in := &StartWorkflowRunInput{ProjectID: p}
		in.Body.WorkflowID, in.Body.PermissionMode = p, c.mode
		out, err := api.Start(c.ctx, in)
		if got := wrStatus(err); got != c.want && !(got == http.StatusOK && c.want == http.StatusCreated) {
			t.Errorf("%s: %v, want %d", c.name, err, c.want)
			continue
		}
		if c.want != http.StatusCreated {
			if len(store.inserted) != 0 {
				t.Errorf("%s: a refused start stored a run", c.name)
			}
			continue
		}
		want := c.mode
		if c.stored != "" {
			want = c.stored
		}
		if len(store.inserted) != 1 || store.inserted[0].PermissionMode != want {
			t.Errorf("%s: stored %+v, want mode %q", c.name, store.inserted, want)
			continue
		}
		got := out.Body.Run.PermissionMode
		if want == "" && got != nil || want != "" && (got == nil || *got != want) {
			t.Errorf("%s: read permission_mode %v, want %q (nil for inherit)", c.name, got, want)
		}
		if (c.mode == "" || c.mode == PermissionModeAsk) && len(asked) != 0 {
			t.Errorf("%s: checked %v, want no rights check", c.name, asked)
		}
		if (c.mode == PermissionModeAuto || c.mode == PermissionModeAcceptEdits) && (len(asked) != 1 || asked[0] != rulesCreatePermission) {
			t.Errorf("%s: checked %v, want PermissionRules: Create", c.name, asked)
		}
	}
}

// launchModes are the permission modes of every step session launched, by title.
func (f *noticeFix) launchModes() map[string]string {
	f.sess.mu.Lock()
	defer f.sess.mu.Unlock()
	out := map[string]string{}
	for _, l := range f.sess.launches {
		out[l.Title] = l.PermissionMode
	}
	return out
}

func (f *noticeFix) setRunMode(id pgtype.UUID, mode string) {
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	f.store.runs[id].PermissionMode = pgtype.Text{String: mode, Valid: mode != ""}
}

// TestRunPermissionModeReachesEveryStepSessionOfTheTree: a top run's mode is on
// every step launch, including those of a sub-workflow's child run, of a
// for-each's called-workflow children and of a for-each body's item runs, and
// each child run stores it; a run with none launches with none (inherit).
// Kills: not copying the mode to a child (its launches read ""); reading it
// from the top run only (a child's own row stays null).
func TestRunPermissionModeReachesEveryStepSessionOfTheTree(t *testing.T) {
	t.Parallel()
	sub, _ := parentAndChild()
	each, _ := forEachFlow(2)
	for _, c := range []struct {
		name   string
		snap   WorkflowRunSnapshot
		script func(string, int) StepResult
		mode   string
		steps  int
	}{
		{"sub_workflow", sub, answers(nil), PermissionModeAuto, 4},
		{"for-each", each, splitWith([]string{"a", "b"}, answers(nil)), PermissionModeAcceptEdits, 0},
		{"for-each body", bodyFlow(2), splitWith([]string{"a", "b"}, answers(nil)), PermissionModeAuto, 0},
		{"inherit", sub, answers(nil), "", 4},
		// Ask set on the row, as a personal token's start with no mode
		// stores it (IMM-3242): the children copy it, so none of their steps
		// inherits Auto. TestPersonalTokenStartLaunchesChildStepsInAsk starts
		// through api.Start.
		{"ask on the row", sub, answers(nil), PermissionModeAsk, 4},
	} {
		f := newNoticeFix(t, c.script)
		id := f.insertSnap(c.snap, map[string]string{"repo": "huddle"}, RunPending)
		f.setRunMode(id, c.mode)
		f.run(id)
		if r := f.status(id); r.Status != RunFinished {
			t.Fatalf("%s: run is %s: %s", c.name, r.Status, r.Error)
		}
		kids := f.childrenOf(id)
		if len(kids) == 0 {
			t.Fatalf("%s: no child runs", c.name)
		}
		for _, k := range kids {
			if k.PermissionMode.String != c.mode || k.PermissionMode.Valid != (c.mode != "") {
				t.Errorf("%s: child run's mode %+v, want %q", c.name, k.PermissionMode, c.mode)
			}
		}
		modes := f.launchModes()
		if len(modes) < 3 || c.steps > 0 && len(modes) != c.steps {
			t.Errorf("%s: %d step launches: %v", c.name, len(modes), modes)
		}
		for title, m := range modes {
			if m != c.mode {
				t.Errorf("%s: step %q launched in %q, want %q", c.name, title, m, c.mode)
			}
		}
	}
}

// TestStepSessionStartsInTheRunsMode is the session layer: a step session of
// a run that chose a mode starts in it, set by "workflow run" and audited as
// the run's starter (started_by); a
// starter who has since lost PermissionRules: Create gets ask, marked capped,
// and nothing fails; ask is no row; a run that chose none takes the effective
// default exactly as a new session does (here the organization's auto).
// Kills: skipping the per-step re-check (the capped case reads auto);
// inheriting when a mode was chosen (the explicit ask reads the default);
// writing the run's mode with no audit row; auditing "workflow run" as the
// actor instead of the starter.
func TestStepSessionStartsInTheRunsMode(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.api.WithActivityAccess(ActivityAccess{Authorizer: rig.authz}) // as newPermissionRig wires it
	project := mustUUID(t, rig.project)
	full := grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, promptAnswer, rulesRead, rulesCreate)
	limited := grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, promptAnswer, rulesRead)
	step := func(mode string) pgtype.UUID {
		t.Helper()
		id, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		rig.api.stepPermissionMode(context.Background(), id, project, testSub, mode)
		return id
	}
	stored := func(id pgtype.UUID) (string, string, bool) {
		t.Helper()
		rig.db.mu.Lock()
		row, ok := rig.db.modes[id]
		rig.db.mu.Unlock()
		mode, capped, err := rig.api.storedPermissionModeCapped(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			return mode, "", capped
		}
		return mode, row.SetBy, capped
	}

	rig.authz.set(full)
	for _, m := range []string{PermissionModeAuto, PermissionModeAcceptEdits} {
		id := step(m)
		if mode, by, capped := stored(id); mode != m || by != "workflow run" || capped {
			t.Errorf("%s with the right: %s set by %q capped %v", m, mode, by, capped)
		}
		want := testSub + "|permission_mode|set|conversation " + uuidString(id) + ": ask -> " + m
		audits := rig.modeAudits()
		if len(audits) == 0 || audits[len(audits)-1] != want {
			t.Errorf("%s: audits %v, want last %q", m, audits, want)
		}
	}
	// Mid-run the starter loses the right: the next step is capped to ask.
	rig.authz.set(limited)
	before := len(rig.modeAudits())
	id := step(PermissionModeAuto)
	if mode, by, capped := stored(id); mode != PermissionModeAsk || by != "workflow run (capped: needs permission)" || !capped {
		t.Errorf("capped step: %s set by %q capped %v, want ask, capped", mode, by, capped)
	}
	if len(rig.modeAudits()) != before {
		t.Errorf("a capped step wrote an audit row: %v", rig.modeAudits())
	}
	// An explicit ask wins over an inherited auto, and needs nothing.
	rig.setTierDefaults(PermissionModeAuto, "")
	rig.authz.set(full)
	if mode, by, _ := stored(step(PermissionModeAsk)); mode != PermissionModeAsk || by != "" {
		t.Errorf("explicit ask over an auto default: %s set by %q", mode, by)
	}
	// No mode chosen: today's behaviour, the effective default (and its cap).
	if mode, by, _ := stored(step("")); mode != PermissionModeAuto || by != "organization default" {
		t.Errorf("inherit: %s set by %q, want the organization's auto", mode, by)
	}
	rig.authz.set(limited)
	if mode, by, capped := stored(step("")); mode != PermissionModeAsk || by != "organization default (capped: needs permission)" || !capped {
		t.Errorf("inherit, limited starter: %s set by %q capped %v", mode, by, capped)
	}
}

// noSessionDB is a sqlc.DBTX whose every read finds no row: StartStep's own
// GetSession (on its *sqlc.Queries) reads "no such session yet", and the rest
// of the launch goes through the rig's SessionAPI store.
type noSessionDB struct{}

func (noSessionDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errors.New("noSessionDB: no writes")
}

func (noSessionDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("noSessionDB: no queries")
}

func (noSessionDB) QueryRow(context.Context, string, ...any) pgx.Row { return noRow{} }

type noRow struct{}

func (noRow) Scan(...any) error { return pgx.ErrNoRows }

// TestStartStepStartsTheSessionInTheRunsMode drives SessionStepRunner.StartStep:
// a launch naming the run's mode stores the step session in it, set by
// "workflow run" and audited as the starter.
// Kills: StartStep inheriting the default instead of passing the launch's
// mode (the session reads ask with no row and no audit).
func TestStartStepStartsTheSessionInTheRunsMode(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.api.WithActivityAccess(ActivityAccess{Authorizer: rig.authz})
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, promptAnswer, rulesRead, rulesCreate))
	project := mustUUID(t, rig.project)
	rig.db.mu.Lock()
	pr := rig.db.projects[project]
	pr.DefaultProviderID, pr.DefaultModel = mustUUID(t, rig.provider), pgtype.Text{String: "claude-test", Valid: true}
	rig.db.projects[project] = pr
	rig.db.mu.Unlock()
	runner := &SessionStepRunner{api: rig.api, q: sqlc.New(noSessionDB{})}
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	if err := runner.StartStep(context.Background(), StepLaunch{
		SessionID: id, Project: project, StartedBy: testSub, Title: "step",
		Prompt: "do it", PermissionMode: PermissionModeAcceptEdits,
	}); err != nil {
		t.Fatalf("StartStep: %v", err)
	}
	mode, err := rig.api.storedPermissionMode(context.Background(), id)
	if err != nil || mode != PermissionModeAcceptEdits {
		t.Fatalf("step session mode %q, %v, want accept_edits", mode, err)
	}
	rig.db.mu.Lock()
	by := rig.db.modes[id].SetBy
	rig.db.mu.Unlock()
	if by != "workflow run" {
		t.Errorf("set_by %q, want workflow run", by)
	}
	want := testSub + "|permission_mode|set|conversation " + uuidString(id) + ": ask -> accept_edits"
	if audits := rig.modeAudits(); len(audits) != 1 || audits[0] != want {
		t.Errorf("audits %v, want [%q]", audits, want)
	}
}

// engineRunStore is modeRunStore whose Insert also puts the run, with the
// snapshot it reads, in a noticeFix's engine store, so api.Start hands the run
// to that engine as the real store and engine do (IMM-3240).
type engineRunStore struct {
	modeRunStore
	f    *noticeFix
	snap WorkflowRunSnapshot
}

func (s *engineRunStore) Snapshot(context.Context, pgtype.UUID, pgtype.UUID) (WorkflowRunSnapshot, error) {
	return s.snap, nil
}

func (s *engineRunStore) Insert(ctx context.Context, in insertRunIn) (sqlc.WorkflowRun, error) {
	r, err := s.modeRunStore.Insert(ctx, in)
	if err != nil {
		return r, err
	}
	raw, _ := json.Marshal(in.Snapshot)
	inputs, _ := json.Marshal(in.Inputs)
	s.f.store.mu.Lock()
	defer s.f.store.mu.Unlock()
	s.f.store.runs[in.ID] = &sqlc.WorkflowRun{ID: in.ID, Status: RunPending, Snapshot: raw, Inputs: inputs, StartedBy: in.Actor, WorkflowName: in.Snapshot.Name, PermissionMode: r.PermissionMode}
	return r, nil
}

// TestPersonalTokenStartLaunchesChildStepsInAsk: a run started through
// api.Start with a personal token and no mode (IMM-3242) launches every step
// session in Ask, the sub-workflow's child run's included, and the child row
// stores ask (IMM-3240). Kills: storing "" for a personal token (the launches
// read the inherited default); not copying the mode to a child run.
func TestPersonalTokenStartLaunchesChildStepsInAsk(t *testing.T) {
	t.Parallel()
	sub, _ := parentAndChild()
	f := newNoticeFix(t, answers(nil))
	store := &engineRunStore{f: f, snap: sub}
	api := NewWorkflowRunAPI(nil, nil).WithRunner(f.eng)
	api.store = store
	api.WithPermissionCheck(func(context.Context, string, pgtype.UUID, Permission) bool { return true })
	sctx := noteRequestSession(context.Background(), &Session{UserID: testSub})
	in := &StartWorkflowRunInput{ProjectID: "a0000000-0000-4000-8000-000000000001"}
	in.Body.WorkflowID = in.ProjectID
	out, err := api.Start(notePersonalToken(sctx, &PersonalToken{User: testSub}), in)
	if err != nil {
		t.Fatal(err)
	}
	f.eng.Wait()
	id := mustUUID(t, out.Body.Run.ID)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	kids := f.childrenOf(id)
	if len(kids) != 1 {
		t.Fatalf("%d child runs, want 1", len(kids))
	}
	if k := kids[0].PermissionMode; k.String != PermissionModeAsk || !k.Valid {
		t.Errorf("child run's mode %+v, want ask", k)
	}
	modes := f.launchModes()
	if _, ok := modes["flow: C1"]; !ok || len(modes) != 4 {
		t.Fatalf("launches %v, want the four steps with the child's C1", modes)
	}
	for title, m := range modes {
		if m != PermissionModeAsk {
			t.Errorf("step %q launched in %q, want ask", title, m)
		}
	}
}
