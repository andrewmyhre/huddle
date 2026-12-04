package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// recordingRunner is the WorkflowRunner of a test: it notes what the API told
// the engine.
type recordingRunner struct {
	mu            sync.Mutex
	started, gone []string
}

func (r *recordingRunner) Start(_ context.Context, id pgtype.UUID) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.started = append(r.started, uuidString(id))
	return nil
}

func (r *recordingRunner) Cancel(_ context.Context, id pgtype.UUID) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.gone = append(r.gone, uuidString(id))
	return nil
}

func (r *recordingRunner) counts() (int, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.started), len(r.gone)
}

// The workflow runs over the real test Postgres (IMM-3034): migration 000098's
// tables and CHECKs, start (the no_exit, no_steps and input refusals), the
// snapshot a run keeps, the project predicate of every run query, cancel and
// the runner calls. Runs only where HUDDLE_TEST_DATABASE_URL is set (CI).
func TestWorkflowRunsOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	newID := func() pgtype.UUID {
		u, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	mkOrg := func(slug string) pgtype.UUID {
		o := newID()
		if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: o, Slug: slug, Name: slug, CreatedBy: testSub}); err != nil {
			t.Fatal(err)
		}
		return o
	}
	mkProject := func(org pgtype.UUID, slug string) pgtype.UUID {
		p := newID()
		if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: p, Slug: slug, Name: slug, CreatedBy: testSub, OrganizationID: org}); err != nil {
			t.Fatal(err)
		}
		return p
	}
	orgA, orgB := mkOrg("wr-a"), mkOrg("wr-b")
	projA, projA2, projB := mkProject(orgA, "wr-pa"), mkProject(orgA, "wr-pa2"), mkProject(orgB, "wr-pb")
	sctx := noteRequestSession(ctx, &Session{UserID: testSub})
	status := func(err error) int {
		var se interface{ GetStatus() int }
		if errors.As(err, &se) {
			return se.GetStatus()
		}
		if err == nil {
			return http.StatusOK
		}
		return -1
	}
	wfAPI, stepAPI := NewWorkflowAPI(pool, nil), NewWorkflowStepAPI(pool, nil)
	runner := &recordingRunner{}
	api := NewWorkflowRunAPI(pool, nil).WithRunner(runner)

	mkFlow := func(org pgtype.UUID, name string, inputs ...WorkflowDeclaredInputIn) string {
		in := &CreateWorkflowInput{OrgID: uuidString(org)}
		in.Body.Name, in.Body.Inputs = name, inputs
		out, err := wfAPI.Create(sctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return out.Body.Workflow.ID
	}
	mkStep := func(org pgtype.UUID, wf, name, prompt, profile string, answers ...string) WorkflowStep {
		in := &CreateWorkflowStepInput{OrgID: uuidString(org), WorkflowID: wf}
		in.Body.Name, in.Body.Prompt, in.Body.Profile = name, prompt, profile
		for _, l := range answers {
			in.Body.Answers = append(in.Body.Answers, AnswerInput{Label: l})
		}
		out, err := stepAPI.Create(sctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return out.Body.Step
	}
	link := func(org pgtype.UUID, wf, from, answer, to string) {
		in := &CreateWorkflowLinkInput{OrgID: uuidString(org), WorkflowID: wf}
		in.Body.FromStepID, in.Body.AnswerID, in.Body.ToStepID = from, answer, to
		if _, err := stepAPI.CreateLink(sctx, in); err != nil {
			t.Fatal(err)
		}
	}
	start := func(project pgtype.UUID, wf string, inputs map[string]string) (*WorkflowRunOutput, error) {
		in := &StartWorkflowRunInput{ProjectID: uuidString(project)}
		in.Body.WorkflowID, in.Body.Inputs = wf, inputs
		return api.Start(sctx, in)
	}
	get := func(project pgtype.UUID, run string) (*WorkflowRunOutput, error) {
		return api.Get(sctx, &WorkflowRunInput{ProjectID: uuidString(project), RunID: run})
	}
	runCount := func() int {
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM workflow_runs`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// An issue-flow shaped workflow: Code -> Review, Review's "blocking" back
	// to Fix and Fix to Review (a loop that can leave: Review's Any is unlinked,
	// so it ends the run). An orphan step is unreachable, which does not stop a
	// run.
	flow := mkFlow(orgA, "Issue flow",
		WorkflowDeclaredInputIn{Name: "issue", Label: "Issue", Required: true},
		WorkflowDeclaredInputIn{Name: "note", Label: "Note"})
	code := mkStep(orgA, flow, "Code", "Do {{issue}}", "coder", "done", "stuck")
	review := mkStep(orgA, flow, "Review", "Review it", "reviewer", "blocking")
	fix := mkStep(orgA, flow, "Fix", "Fix it", "")
	mkStep(orgA, flow, "Orphan", "", "")
	link(orgA, flow, code.ID, code.Answers[0].ID, review.ID)
	link(orgA, flow, review.ID, review.Answers[0].ID, fix.ID)
	link(orgA, flow, fix.ID, "", review.ID)

	// Start refusals: nothing is stored.
	before := runCount()
	for name, c := range map[string]struct {
		inputs map[string]string
		want   string
	}{
		"missing required": {nil, "issue"},
		"blank required":   {map[string]string{"issue": "  "}, "issue"},
		"unknown input":    {map[string]string{"issue": "1", "bogus": "x"}, "bogus"},
		"NUL":              {map[string]string{"issue": "a\x00b"}, "NUL"},
		"too long":         {map[string]string{"issue": strings.Repeat("x", maxWorkflowInputValue+1)}, "10000"},
	} {
		_, err := start(projA, flow, c.inputs)
		if status(err) != http.StatusUnprocessableEntity || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want 422 naming %q", name, err, c.want)
		}
	}
	// A workflow with no exit and an empty one are refused, with the warning in the details.
	loopFlow := mkFlow(orgA, "Loop")
	loop := mkStep(orgA, loopFlow, "Spin", "", "")
	link(orgA, loopFlow, loop.ID, "", loop.ID)
	_, err := start(projA, loopFlow, nil)
	var em *huma.ErrorModel
	if status(err) != http.StatusUnprocessableEntity || !errors.As(err, &em) || !strings.Contains(err.Error(), warnNoExit) {
		t.Fatalf("no_exit start: %v, want 422 naming no_exit", err)
	}
	if len(em.Errors) != 1 || em.Errors[0].Location != warnNoExit+":"+loop.ID || !strings.Contains(em.Errors[0].Message, "Spin") {
		t.Errorf("no_exit details = %+v, want the warning for the step", em.Errors)
	}
	emptyFlow := mkFlow(orgA, "Empty")
	if _, err := start(projA, emptyFlow, nil); status(err) != http.StatusUnprocessableEntity || !strings.Contains(err.Error(), warnNoSteps) {
		t.Errorf("empty workflow start: %v, want 422 naming no_steps", err)
	}
	if runCount() != before {
		t.Errorf("a refused start stored %d runs", runCount()-before)
	}

	// Another organization's workflow, and a project that does not exist, are 404.
	flowB := mkFlow(orgB, "Theirs")
	mkStep(orgB, flowB, "Only", "", "")
	if _, err := start(projA, flowB, nil); status(err) != http.StatusNotFound {
		t.Errorf("start of another organization's workflow: %v, want 404", err)
	}
	if _, err := start(projB, flow, map[string]string{"issue": "1"}); status(err) != http.StatusNotFound {
		t.Errorf("start of organization A's workflow in a project of B: %v, want 404", err)
	}
	if _, err := start(newID(), flow, map[string]string{"issue": "1"}); status(err) != http.StatusNotFound {
		t.Errorf("start in no project: %v, want 404", err)
	}
	if runCount() != before {
		t.Errorf("a 404 start stored %d runs", runCount()-before)
	}
	if n, _ := runner.counts(); n != 0 {
		t.Fatalf("the runner was started %d times by refused starts", n)
	}

	// A good start.
	out, err := start(projA, flow, map[string]string{"issue": "IMM-1"})
	if err != nil {
		t.Fatal(err)
	}
	run := out.Body.Run
	if run.Status != RunPending || run.ProjectID != uuidString(projA) || run.WorkflowID != flow || run.WorkflowName != "Issue flow" ||
		run.StartedBy != testSub || run.Inputs["issue"] != "IMM-1" || run.FinishedAt != nil || len(run.Steps) != 0 {
		t.Fatalf("started run = %+v", run.WorkflowRun)
	}
	if n, _ := runner.counts(); n != 1 || runner.started[0] != run.ID {
		t.Errorf("runner starts = %v, want exactly [%s]", runner.started, run.ID)
	}
	snap := run.Snapshot
	if len(snap.Steps) != 4 || snap.Steps[0].Name != "Code" || snap.Steps[0].Prompt != "Do {{issue}}" || snap.Steps[0].Profile != "coder" ||
		len(snap.Steps[0].Answers) != 2 || len(snap.Links) != 3 || len(snap.Inputs) != 2 || snap.Inputs[0].Name != "issue" || !snap.Inputs[0].Required {
		t.Fatalf("snapshot = %+v", snap)
	}

	// Another project of the same organization, and another organization's
	// project, never see the run, whichever route asks.
	for name, proj := range map[string]pgtype.UUID{"same-organization project": projA2, "other organization": projB} {
		if _, err := get(proj, run.ID); status(err) != http.StatusNotFound {
			t.Errorf("get through the %s: %v, want 404", name, err)
		}
		l, err := api.List(sctx, &WorkflowRunsInput{ProjectID: uuidString(proj)})
		if err != nil || len(l.Body.Runs) != 0 {
			t.Errorf("list through the %s = %v, %v, want none", name, l, err)
		}
		if _, err := api.Cancel(sctx, &WorkflowRunInput{ProjectID: uuidString(proj), RunID: run.ID}); status(err) != http.StatusNotFound {
			t.Errorf("cancel through the %s: %v, want 404", name, err)
		}
	}
	if _, g := runner.counts(); g != 0 {
		t.Errorf("a refused cancel told the runner %d times", g)
	}
	if again, _ := get(projA, run.ID); again.Body.Run.Status != RunPending {
		t.Errorf("run status after refused cancels = %s, want pending", again.Body.Run.Status)
	}

	// The snapshot does not follow the workflow: edit a step, rename the
	// workflow and its inputs, delete a step, then read the run.
	psteps := &PatchWorkflowStepInput{OrgID: uuidString(orgA), WorkflowID: flow, StepID: code.ID}
	psteps.Body.Prompt.Sent, psteps.Body.Prompt.Value = true, "CHANGED"
	psteps.Body.Profile.Sent, psteps.Body.Profile.Value = true, "other"
	if _, err := stepAPI.Patch(sctx, psteps); err != nil {
		t.Fatal(err)
	}
	if _, err := stepAPI.Delete(sctx, &WorkflowStepInput{OrgID: uuidString(orgA), WorkflowID: flow, StepID: fix.ID}); err != nil {
		t.Fatal(err)
	}
	pw := &PatchWorkflowInput{OrgID: uuidString(orgA), WorkflowID: flow}
	pw.Body.Name.Sent, pw.Body.Name.Value = true, "Renamed"
	pw.Body.Inputs.Sent, pw.Body.Inputs.Value = true, []WorkflowDeclaredInputIn{}
	if _, err := wfAPI.Patch(sctx, pw); err != nil {
		t.Fatal(err)
	}
	checkSnapshot := func(when string) {
		t.Helper()
		g, err := get(projA, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		s := g.Body.Run.Snapshot
		if s.Name != "Issue flow" || len(s.Steps) != 4 || s.Steps[0].Prompt != "Do {{issue}}" || s.Steps[0].Profile != "coder" ||
			s.Steps[2].Name != "Fix" || len(s.Links) != 3 || len(s.Inputs) != 2 {
			t.Errorf("snapshot %s = %+v, want what it was at start", when, s)
		}
		if g.Body.Run.WorkflowName != "Issue flow" {
			t.Errorf("workflow_name %s = %q", when, g.Body.Run.WorkflowName)
		}
	}
	checkSnapshot("after edits")
	// A new run snapshots the new state.
	if _, err := start(projA, flow, nil); err != nil {
		t.Fatalf("start after the input was removed: %v", err)
	}

	// The executions come back in the order they ran, with every field.
	step1, step2, sess := newID(), newID(), newID()
	for _, s := range []struct {
		id    pgtype.UUID
		seq   int
		step  string
		state string
		ans   string
		extra string
	}{
		{step2, 1, review.ID, "running", "", ""},
		{step1, 0, code.ID, "finished", "done", `{"summary":"ok"}`},
	} {
		var output any
		if s.extra != "" {
			output = s.extra
		}
		if _, err := pool.Exec(ctx, `INSERT INTO workflow_run_steps (id, run_id, seq, step_id, step_name, status, answer_id, answer, output, session_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9::jsonb, $10)`,
			s.id, run.ID, s.seq, s.step, "n"+s.state, s.state, nilUnless(s.ans != "", code.Answers[0].ID), s.ans, output, sess); err != nil {
			t.Fatal(err)
		}
	}
	g, _ := get(projA, run.ID)
	if len(g.Body.Run.Steps) != 2 || g.Body.Run.Steps[0].Seq != 0 || g.Body.Run.Steps[1].Seq != 1 ||
		g.Body.Run.Steps[0].Answer != "done" || g.Body.Run.Steps[0].AnswerID != code.Answers[0].ID ||
		string(g.Body.Run.Steps[0].Output) != `{"summary": "ok"}` || g.Body.Run.Steps[0].SessionID != uuidString(sess) ||
		g.Body.Run.Steps[1].Status != "running" {
		t.Fatalf("steps = %+v", g.Body.Run.Steps)
	}

	// Cancel: the run and its unfinished executions, not the finished one.
	c, err := api.Cancel(sctx, &WorkflowRunInput{ProjectID: uuidString(projA), RunID: run.ID})
	if err != nil {
		t.Fatal(err)
	}
	cr := c.Body.Run
	if cr.Status != RunCancelled || cr.CancelledBy != testSub || cr.FinishedAt == nil || cr.Steps[0].Status != "finished" || cr.Steps[1].Status != "cancelled" || cr.Steps[1].FinishedAt == nil {
		t.Fatalf("cancelled run = %+v steps %+v", cr.WorkflowRun, cr.Steps)
	}
	if _, g := runner.counts(); g != 1 || runner.gone[0] != run.ID {
		t.Errorf("runner cancels = %v, want exactly [%s]", runner.gone, run.ID)
	}
	if _, err := api.Cancel(sctx, &WorkflowRunInput{ProjectID: uuidString(projA), RunID: run.ID}); status(err) != http.StatusConflict {
		t.Errorf("second cancel: %v, want 409", err)
	}
	if _, g := runner.counts(); g != 1 {
		t.Errorf("a refused second cancel told the runner (%d)", g)
	}

	// The list: newest first, filtered, bounded; no snapshot cost.
	l, err := api.List(sctx, &WorkflowRunsInput{ProjectID: uuidString(projA)})
	if err != nil || len(l.Body.Runs) != 2 || l.Body.Runs[0].ID == run.ID {
		t.Fatalf("list = %+v, %v, want the newer run first", l, err)
	}
	if l, _ := api.List(sctx, &WorkflowRunsInput{ProjectID: uuidString(projA), Limit: 1}); len(l.Body.Runs) != 1 {
		t.Errorf("limit 1 listed %d", len(l.Body.Runs))
	}
	if l, _ := api.List(sctx, &WorkflowRunsInput{ProjectID: uuidString(projA), WorkflowID: uuidString(newID())}); len(l.Body.Runs) != 0 {
		t.Errorf("another workflow's filter listed %d", len(l.Body.Runs))
	}
	if l, _ := api.List(sctx, &WorkflowRunsInput{ProjectID: uuidString(projA), WorkflowID: flow}); len(l.Body.Runs) != 2 {
		t.Errorf("the workflow's own filter listed %d, want 2", len(l.Body.Runs))
	}

	// A run is history: deleting the workflow keeps it, with its snapshot.
	if _, err := wfAPI.Delete(sctx, &WorkflowInput{OrgID: uuidString(orgA), WorkflowID: flow}); err != nil {
		t.Fatal(err)
	}
	checkSnapshot("after the workflow was deleted")
	if g, _ := get(projA, run.ID); g.Body.Run.WorkflowID != "" {
		t.Errorf("workflow_id after the delete = %q, want none", g.Body.Run.WorkflowID)
	}
	// Deleting a project takes its runs.
	if _, err := pool.Exec(ctx, `DELETE FROM projects WHERE id = $1`, projA); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM workflow_runs WHERE project_id = $1) + (SELECT count(*) FROM workflow_run_steps WHERE run_id = $2)`, projA, run.ID).Scan(&left); err != nil || left != 0 {
		t.Errorf("runs and executions left after deleting the project = %d, %v", left, err)
	}
}

func nilUnless(ok bool, id string) any {
	if !ok {
		return nil
	}
	return id
}

// Every run query called directly with the wrong project finds nothing and
// changes nothing (IMM-3034): the project is the only scope a run has.
func TestWorkflowRunQueriesNameTheProject(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	newID := func() pgtype.UUID {
		u, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	org, orgB := newID(), newID()
	for i, o := range []pgtype.UUID{org, orgB} {
		if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: o, Slug: "wq-" + string(rune('a'+i)), Name: "o", CreatedBy: testSub}); err != nil {
			t.Fatal(err)
		}
	}
	proj, other, otherOrg := newID(), newID(), newID()
	for _, p := range []struct {
		id  pgtype.UUID
		org pgtype.UUID
		s   string
	}{{proj, org, "wq-p"}, {other, org, "wq-o"}, {otherOrg, orgB, "wq-x"}} {
		if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: p.id, Slug: p.s, Name: p.s, CreatedBy: testSub, OrganizationID: p.org}); err != nil {
			t.Fatal(err)
		}
	}
	wf := newID()
	if _, err := q.InsertWorkflow(ctx, sqlc.InsertWorkflowParams{ID: wf, OrganizationID: org, Name: "w", CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	run := newID()
	if _, err := q.InsertWorkflowRun(ctx, sqlc.InsertWorkflowRunParams{ID: run, ProjectID: proj, WorkflowID: wf, Inputs: []byte(`{}`), Snapshot: []byte(`{}`), StartedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workflow_run_steps (id, run_id, seq, step_id, step_name, status) VALUES ($1, $2, 0, $3, 's', 'running')`, newID(), run, newID()); err != nil {
		t.Fatal(err)
	}
	// The workflow is in organization A: a project of organization B cannot run it.
	if _, err := q.InsertWorkflowRun(ctx, sqlc.InsertWorkflowRunParams{ID: newID(), ProjectID: otherOrg, WorkflowID: wf, Inputs: []byte(`{}`), Snapshot: []byte(`{}`), StartedBy: testSub}); err == nil {
		t.Error("InsertWorkflowRun across organizations stored a run")
	}
	if _, err := q.GetWorkflowForProject(ctx, sqlc.GetWorkflowForProjectParams{WorkflowID: wf, ProjectID: otherOrg}); err == nil {
		t.Error("GetWorkflowForProject found a workflow through another organization's project")
	}
	if _, err := q.GetWorkflowForProject(ctx, sqlc.GetWorkflowForProjectParams{WorkflowID: wf, ProjectID: other}); err != nil {
		t.Errorf("GetWorkflowForProject through a project of the organization: %v", err)
	}
	// Any other project of the organization: same organization, different project.
	if _, err := q.GetWorkflowRun(ctx, sqlc.GetWorkflowRunParams{ID: run, ProjectID: other}); err == nil {
		t.Error("GetWorkflowRun found the run through another project")
	}
	if rows, err := q.ListWorkflowRuns(ctx, sqlc.ListWorkflowRunsParams{ProjectID: other, RowLimit: 10}); err != nil || len(rows) != 0 {
		t.Errorf("ListWorkflowRuns through another project = %d, %v", len(rows), err)
	}
	if rows, err := q.ListWorkflowRunSteps(ctx, sqlc.ListWorkflowRunStepsParams{RunID: run, ProjectID: other}); err != nil || len(rows) != 0 {
		t.Errorf("ListWorkflowRunSteps through another project = %d, %v", len(rows), err)
	}
	if _, err := q.CancelWorkflowRun(ctx, sqlc.CancelWorkflowRunParams{ID: run, ProjectID: other, CancelledBy: "x"}); err == nil {
		t.Error("CancelWorkflowRun cancelled through another project")
	}
	if err := q.CancelWorkflowRunSteps(ctx, sqlc.CancelWorkflowRunStepsParams{RunID: run, ProjectID: other}); err != nil {
		t.Fatal(err)
	}
	var runStatus, stepStatus string
	if err := pool.QueryRow(ctx, `SELECT (SELECT status FROM workflow_runs WHERE id = $1), (SELECT status FROM workflow_run_steps WHERE run_id = $1)`, run).Scan(&runStatus, &stepStatus); err != nil {
		t.Fatal(err)
	}
	if runStatus != RunPending || stepStatus != "running" {
		t.Errorf("after the wrong-project calls: run %s, step %s; want pending and running", runStatus, stepStatus)
	}
	// And the table refuses what the handler never sends.
	for name, stmt := range map[string]string{
		"a final status without finished_at": `UPDATE workflow_runs SET status = 'failed' WHERE id = $1`,
		"an unknown status":                  `UPDATE workflow_runs SET status = 'done', finished_at = now() WHERE id = $1`,
		"a non-object inputs":                `UPDATE workflow_runs SET inputs = '[]' WHERE id = $1`,
	} {
		if _, err := pool.Exec(ctx, stmt, run); err == nil {
			t.Errorf("the table accepted %s", name)
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workflow_run_steps (id, run_id, seq, step_id, step_name) VALUES ($1, $2, 0, $3, 'dup')`, newID(), run, newID()); err == nil {
		t.Error("the table accepted a second execution at the same seq")
	}
}

// The declared inputs and the step profile through the API (IMM-3034).
func TestWorkflowInputsAndStepProfileOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	org, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: org, Slug: "wi-a", Name: "o", CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	sctx := noteRequestSession(ctx, &Session{UserID: testSub})
	wfAPI, stepAPI := NewWorkflowAPI(pool, nil), NewWorkflowStepAPI(pool, nil)
	status := func(err error) int {
		var se interface{ GetStatus() int }
		if errors.As(err, &se) {
			return se.GetStatus()
		}
		if err == nil {
			return http.StatusOK
		}
		return -1
	}
	create := func(name string, inputs []WorkflowDeclaredInputIn) (*WorkflowOutput, error) {
		in := &CreateWorkflowInput{OrgID: uuidString(org)}
		in.Body.Name, in.Body.Inputs = name, inputs
		return wfAPI.Create(sctx, in)
	}

	// Bad lists are 422 and store nothing.
	many := make([]WorkflowDeclaredInputIn, 21)
	for i := range many {
		many[i] = WorkflowDeclaredInputIn{Name: "n" + strings.Repeat("a", i), Label: "l"}
	}
	for name, in := range map[string][]WorkflowDeclaredInputIn{
		"21 inputs":      many,
		"duplicate":      {{Name: "a", Label: "l"}, {Name: "a", Label: "m"}},
		"upper case":     {{Name: "Issue", Label: "l"}},
		"leading digit":  {{Name: "1a", Label: "l"}},
		"hyphen":         {{Name: "a-b", Label: "l"}},
		"41 characters":  {{Name: "a" + strings.Repeat("b", 40), Label: "l"}},
		"empty name":     {{Name: "", Label: "l"}},
		"blank label":    {{Name: "a", Label: "  "}},
		"label too long": {{Name: "a", Label: strings.Repeat("x", 101)}},
		"description":    {{Name: "a", Label: "l", Description: strings.Repeat("x", 501)}},
		"NUL name":       {{Name: "a\x00", Label: "l"}},
		"NUL label":      {{Name: "a", Label: "l\x00"}},
		"NUL desc":       {{Name: "a", Label: "l", Description: "\x00"}},
	} {
		if _, err := create("bad "+name, in); status(err) != http.StatusUnprocessableEntity {
			t.Errorf("%s: %v, want 422", name, err)
		}
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM workflows WHERE organization_id = $1`, org).Scan(&n); err != nil || n != 0 {
		t.Fatalf("refused creates stored %d workflows, %v", n, err)
	}
	// 20 and a 40-character name are the limits and are fine.
	max := make([]WorkflowDeclaredInputIn, 20)
	for i := range max {
		max[i] = WorkflowDeclaredInputIn{Name: "n" + strings.Repeat("a", i), Label: "l"}
	}
	max[0].Name = "a" + strings.Repeat("b", 39)
	w, err := create("max", max)
	if err != nil || len(w.Body.Workflow.Inputs) != 20 {
		t.Fatalf("20 inputs: %v", err)
	}

	w, err = create("flow", []WorkflowDeclaredInputIn{{Name: "issue", Label: " Issue ", Required: true, Description: "the id"}, {Name: "note", Label: "Note"}})
	if err != nil {
		t.Fatal(err)
	}
	id := w.Body.Workflow.ID
	got := w.Body.Workflow.Inputs
	if len(got) != 2 || got[0] != (WorkflowDeclaredInput{Name: "issue", Label: "Issue", Required: true, Description: "the id"}) || got[1].Required {
		t.Fatalf("created inputs = %+v", got)
	}
	// A workflow created without inputs reads back an empty list, not null.
	if w, err := create("plain", nil); err != nil || w.Body.Workflow.Inputs == nil || len(w.Body.Workflow.Inputs) != 0 {
		t.Fatalf("no inputs: %+v, %v", w, err)
	}
	patch := func(f func(*PatchWorkflowInput)) (*WorkflowOutput, error) {
		in := &PatchWorkflowInput{OrgID: uuidString(org), WorkflowID: id}
		f(in)
		return wfAPI.Patch(sctx, in)
	}
	// Omitted keeps; a new list replaces; null is 422; an empty list clears.
	if o, err := patch(func(in *PatchWorkflowInput) { in.Body.Description.Sent, in.Body.Description.Value = true, "d" }); err != nil || len(o.Body.Workflow.Inputs) != 2 {
		t.Errorf("patch without inputs: %+v, %v, want the inputs kept", o, err)
	}
	if _, err := patch(func(in *PatchWorkflowInput) { in.Body.Inputs.Sent, in.Body.Inputs.Null = true, true }); status(err) != http.StatusUnprocessableEntity {
		t.Errorf("null inputs: %v, want 422", err)
	}
	if _, err := patch(func(in *PatchWorkflowInput) {
		in.Body.Inputs.Sent, in.Body.Inputs.Value = true, []WorkflowDeclaredInputIn{{Name: "x", Label: "l"}, {Name: "x", Label: "l"}}
	}); status(err) != http.StatusUnprocessableEntity {
		t.Errorf("duplicate on patch: %v, want 422", err)
	}
	o, err := patch(func(in *PatchWorkflowInput) {
		in.Body.Inputs.Sent, in.Body.Inputs.Value = true, []WorkflowDeclaredInputIn{{Name: "ticket", Label: "Ticket"}}
	})
	if err != nil || len(o.Body.Workflow.Inputs) != 1 || o.Body.Workflow.Inputs[0].Name != "ticket" {
		t.Fatalf("replaced inputs: %+v, %v", o, err)
	}
	if o, err := patch(func(in *PatchWorkflowInput) { in.Body.Inputs.Sent, in.Body.Inputs.Value = true, nil }); err != nil || len(o.Body.Workflow.Inputs) != 0 {
		t.Errorf("empty list: %+v, %v, want none", o, err)
	}

	// The step profile: kept by name like skill.
	mk := func(profile string) (*WorkflowStepOutput, error) {
		in := &CreateWorkflowStepInput{OrgID: uuidString(org), WorkflowID: id}
		in.Body.Name, in.Body.Profile = "s"+profile, profile
		return stepAPI.Create(sctx, in)
	}
	for _, bad := range []string{"Coder", "a b", "-a", "a--b", strings.Repeat("a", 65), "a\x00"} {
		if _, err := mk(bad); status(err) != http.StatusUnprocessableEntity {
			t.Errorf("profile %q: %v, want 422", bad, err)
		}
	}
	s, err := mk(" coder ")
	if err != nil || s.Body.Step.Profile != "coder" {
		t.Fatalf("create with a profile: %+v, %v", s, err)
	}
	pstep := func(f func(*PatchWorkflowStepInput)) (*WorkflowStepOutput, error) {
		in := &PatchWorkflowStepInput{OrgID: uuidString(org), WorkflowID: id, StepID: s.Body.Step.ID}
		f(in)
		return stepAPI.Patch(sctx, in)
	}
	if o, err := pstep(func(in *PatchWorkflowStepInput) { in.Body.Prompt.Sent, in.Body.Prompt.Value = true, "p" }); err != nil || o.Body.Step.Profile != "coder" {
		t.Errorf("patch without profile: %+v, %v, want coder kept", o, err)
	}
	if o, err := pstep(func(in *PatchWorkflowStepInput) { in.Body.Profile.Sent, in.Body.Profile.Value = true, "reviewer" }); err != nil || o.Body.Step.Profile != "reviewer" {
		t.Errorf("patch to reviewer: %+v, %v", o, err)
	}
	if _, err := pstep(func(in *PatchWorkflowStepInput) { in.Body.Profile.Sent, in.Body.Profile.Value = true, "Bad Name" }); status(err) != http.StatusUnprocessableEntity {
		t.Errorf("bad profile on patch: %v, want 422", err)
	}
	if o, err := pstep(func(in *PatchWorkflowStepInput) { in.Body.Profile.Sent, in.Body.Profile.Null = true, true }); err != nil || o.Body.Step.Profile != "" {
		t.Errorf("null profile: %+v, %v, want the default", o, err)
	}
	if o, err := stepAPI.Get(sctx, &WorkflowStepInput{OrgID: uuidString(org), WorkflowID: id, StepID: s.Body.Step.ID}); err != nil || o.Body.Step.Profile != "" {
		t.Errorf("read back: %+v, %v", o, err)
	}
	// The table's CHECK is the second wall.
	if _, err := pool.Exec(ctx, `UPDATE workflow_steps SET profile_name = 'Bad Name' WHERE id = $1`, s.Body.Step.ID); err == nil {
		t.Error("the table accepted a profile name that is not a name")
	}
	if _, err := pool.Exec(ctx, `UPDATE workflows SET inputs = '{}' WHERE id = $1`, id); err == nil {
		t.Error("the table accepted inputs that are not an array")
	}
}

// The run list pages by a keyset cursor over (created_at, id) and filters by
// status (IMM-3034 review), and a step's output is capped by the table.
func TestWorkflowRunListPagingAndOutputCap(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	newID := func() pgtype.UUID {
		u, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	org, proj, other := newID(), newID(), newID()
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: org, Slug: "wp-a", Name: "o", CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	for i, p := range []pgtype.UUID{proj, other} {
		if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: p, Slug: "wp-p" + string(rune('a'+i)), Name: "p", CreatedBy: testSub, OrganizationID: org}); err != nil {
			t.Fatal(err)
		}
	}
	wf := newID()
	if _, err := q.InsertWorkflow(ctx, sqlc.InsertWorkflowParams{ID: wf, OrganizationID: org, Name: "w", CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	// Seven runs at four distinct times: three share the newest instant, so the
	// cursor must break the tie by id and never skip or repeat one.
	var ids []pgtype.UUID
	for i := 0; i < 7; i++ {
		id := newID()
		ids = append(ids, id)
		if _, err := q.InsertWorkflowRun(ctx, sqlc.InsertWorkflowRunParams{ID: id, ProjectID: proj, WorkflowID: wf, Inputs: []byte(`{}`), Snapshot: []byte(`{}`), StartedBy: testSub}); err != nil {
			t.Fatal(err)
		}
		hours := []int{0, 1, 1, 1, 2, 3, 4}[i]
		if _, err := pool.Exec(ctx, `UPDATE workflow_runs SET created_at = timestamptz '2026-12-01 00:00:00+00' - make_interval(hours => $2) WHERE id = $1`, id, hours); err != nil {
			t.Fatal(err)
		}
	}
	// A run of another project never appears.
	if _, err := q.InsertWorkflowRun(ctx, sqlc.InsertWorkflowRunParams{ID: newID(), ProjectID: other, WorkflowID: wf, Inputs: []byte(`{}`), Snapshot: []byte(`{}`), StartedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	// Two are failed.
	if _, err := pool.Exec(ctx, `UPDATE workflow_runs SET status = 'failed', finished_at = now() WHERE id = ANY($1)`, []pgtype.UUID{ids[1], ids[5]}); err != nil {
		t.Fatal(err)
	}
	sctx := noteRequestSession(ctx, &Session{UserID: testSub})
	api := NewWorkflowRunAPI(pool, nil)
	page := func(limit int, before, status string) *ListWorkflowRunsOutput {
		t.Helper()
		out, err := api.List(sctx, &WorkflowRunsInput{ProjectID: uuidString(proj), Limit: limit, Before: before, Status: status})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	var seen []string
	before, pages := "", 0
	for {
		out := page(3, before, "")
		pages++
		for _, r := range out.Body.Runs {
			seen = append(seen, r.ID)
		}
		if out.Body.NextBefore == "" {
			if len(out.Body.Runs) == 0 || pages != 3 {
				t.Fatalf("last page after %d pages with %d runs, want 3 pages", pages, len(out.Body.Runs))
			}
			break
		}
		if len(out.Body.Runs) != 3 {
			t.Fatalf("page %d has %d runs with a next cursor, want 3", pages, len(out.Body.Runs))
		}
		before = out.Body.NextBefore
		if pages > 5 {
			t.Fatal("paging does not end")
		}
	}
	if len(seen) != 7 {
		t.Fatalf("paged over %d runs, want 7: %v", len(seen), seen)
	}
	uniq := map[string]bool{}
	for _, s := range seen {
		uniq[s] = true
	}
	if len(uniq) != 7 {
		t.Errorf("a run was repeated across pages: %v", seen)
	}
	// Newest first: ids[0] (the newest instant) is first, ids[6] last; the
	// three tied runs come in id order.
	if seen[0] != uuidString(ids[0]) || seen[6] != uuidString(ids[6]) {
		t.Errorf("order = %v, want the newest first and the oldest last", seen)
	}
	tied := []string{seen[1], seen[2], seen[3]}
	if !(tied[0] < tied[1] && tied[1] < tied[2]) {
		t.Errorf("runs at one instant = %v, want id order", tied)
	}
	// Exactly a full page is the last page: no next cursor.
	if out := page(7, "", ""); len(out.Body.Runs) != 7 || out.Body.NextBefore != "" {
		t.Errorf("a page of exactly all the runs = %d with cursor %q, want 7 and none", len(out.Body.Runs), out.Body.NextBefore)
	}
	// The status filter composes with paging.
	f := page(1, "", "failed")
	if len(f.Body.Runs) != 1 || f.Body.Runs[0].Status != RunFailed || f.Body.NextBefore == "" {
		t.Fatalf("first failed page = %+v", f.Body)
	}
	f2 := page(1, f.Body.NextBefore, "failed")
	if len(f2.Body.Runs) != 1 || f2.Body.Runs[0].Status != RunFailed || f2.Body.Runs[0].ID == f.Body.Runs[0].ID || f2.Body.NextBefore != "" {
		t.Fatalf("second failed page = %+v", f2.Body)
	}
	if out := page(10, "", "running"); len(out.Body.Runs) != 0 {
		t.Errorf("running filter listed %d", len(out.Body.Runs))
	}
	for _, bad := range []string{"x", "1_x", "x_" + uuidString(ids[0]), "9999999999999999999_" + uuidString(ids[0])} {
		if _, err := api.List(sctx, &WorkflowRunsInput{ProjectID: uuidString(proj), Before: bad}); wrStatus(err) != http.StatusUnprocessableEntity {
			t.Errorf("cursor %q: %v, want 422", bad, err)
		}
	}

	// The output cap: 64 KiB as stored. Random-ish content does not compress.
	run := ids[0]
	step := newID()
	if _, err := pool.Exec(ctx, `INSERT INTO workflow_run_steps (id, run_id, seq, step_id, step_name, output)
		SELECT $1, $2, 100, $3, 's', jsonb_build_object('v', string_agg(md5(i::text), '')) FROM generate_series(1, 100) i`, newID(), run, step); err != nil {
		t.Fatalf("a small output: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workflow_run_steps (id, run_id, seq, step_id, step_name, output) VALUES ($1, $2, 1, $3, 's', NULL)`, newID(), run, step); err != nil {
		t.Fatalf("a NULL output: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workflow_run_steps (id, run_id, seq, step_id, step_name, output)
		SELECT $1, $2, 2, $3, 's', jsonb_build_object('v', string_agg(md5(i::text), '')) FROM generate_series(1, 4000) i`, newID(), run, step); err == nil {
		t.Error("a 128 KB output was accepted")
	}
}

// TestListProjectWorkflowsOverPostgres (IMM-3036): the project's Run form list
// holds the project's own organization's workflows only, with their declared
// inputs and no steps, and a project that is not there is 404.
func TestListProjectWorkflowsOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	newID := func() pgtype.UUID {
		u, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	mkOrg := func(slug string) pgtype.UUID {
		o := newID()
		if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: o, Slug: slug, Name: slug, CreatedBy: testSub}); err != nil {
			t.Fatal(err)
		}
		return o
	}
	orgA, orgB := mkOrg("lpw-a"), mkOrg("lpw-b")
	projA := newID()
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: projA, Slug: "lpw-pa", Name: "lpw-pa", CreatedBy: testSub, OrganizationID: orgA}); err != nil {
		t.Fatal(err)
	}
	sctx := noteRequestSession(ctx, &Session{UserID: testSub})
	wfAPI := NewWorkflowAPI(pool, nil)
	mk := func(org pgtype.UUID, name string, inputs ...WorkflowDeclaredInputIn) {
		in := &CreateWorkflowInput{OrgID: uuidString(org)}
		in.Body.Name, in.Body.Inputs = name, inputs
		if _, err := wfAPI.Create(sctx, in); err != nil {
			t.Fatal(err)
		}
	}
	mk(orgA, "B flow", WorkflowDeclaredInputIn{Name: "issue", Label: "Issue", Required: true})
	mk(orgA, "A flow")
	mk(orgB, "Other org flow")
	api := NewWorkflowRunAPI(pool, nil)
	out, err := api.ListWorkflows(sctx, &ListProjectWorkflowsInput{ProjectID: uuidString(projA)})
	if err != nil {
		t.Fatal(err)
	}
	got := out.Body.Workflows
	if len(got) != 2 || got[0].Name != "A flow" || got[1].Name != "B flow" {
		t.Fatalf("workflows = %+v, want A flow then B flow of the project's organization only", got)
	}
	if len(got[0].Inputs) != 0 || len(got[1].Inputs) != 1 || got[1].Inputs[0].Name != "issue" || !got[1].Inputs[0].Required {
		t.Errorf("inputs = %+v / %+v", got[0].Inputs, got[1].Inputs)
	}
	// An unknown project is 404.
	_, err = api.ListWorkflows(sctx, &ListProjectWorkflowsInput{ProjectID: uuidString(newID())})
	var se interface{ GetStatus() int }
	if !errors.As(err, &se) || se.GetStatus() != http.StatusNotFound {
		t.Errorf("unknown project: %v, want 404", err)
	}
}
