package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// For-each bodies over the real test Postgres (IMM-3217, ADR 0006): migration
// 000126's foreign key and its cascade, the parent rules under the workflow's
// lock, the scoped links, the crossing-link delete on a move, group scope and
// the run refusal. Runs only where HUDDLE_TEST_DATABASE_URL is set (CI).
func TestWorkflowBodiesOverPostgres(t *testing.T) {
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
	org := newID()
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: org, Slug: "wfb-a", Name: "wfb-a", CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	project := newID()
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: project, Slug: "wfb-p", Name: "wfb-p", CreatedBy: testSub, OrganizationID: org}); err != nil {
		t.Fatal(err)
	}
	sctx := noteRequestSession(ctx, &Session{UserID: testSub})
	wfAPI, api := NewWorkflowAPI(pool, nil), NewWorkflowStepAPI(pool, nil)
	runs := NewWorkflowRunAPI(pool, nil).WithRunner(&recordingRunner{})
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
	want := func(what string, err error, code int, detail string) {
		t.Helper()
		if status(err) != code || (err != nil && !strings.Contains(err.Error(), detail)) {
			t.Fatalf("%s: %v (status %d), want %d with %q", what, err, status(err), code, detail)
		}
	}
	mkFlow := func(name string) string {
		in := &CreateWorkflowInput{OrgID: uuidString(org)}
		in.Body.Name = name
		out, err := wfAPI.Create(sctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return out.Body.Workflow.ID
	}
	create := func(wf, name, kind, parent string, answers ...string) (WorkflowStep, error) {
		in := &CreateWorkflowStepInput{OrgID: uuidString(org), WorkflowID: wf}
		in.Body.Name, in.Body.Kind, in.Body.ParentStepID = name, kind, parent
		if kind == "" {
			in.Body.Prompt = "do " + name
		}
		for _, l := range answers {
			in.Body.Answers = append(in.Body.Answers, AnswerInput{Label: l})
		}
		out, err := api.Create(sctx, in)
		if err != nil {
			return WorkflowStep{}, err
		}
		return out.Body.Step, nil
	}
	mk := func(wf, name, kind, parent string, answers ...string) WorkflowStep {
		t.Helper()
		s, err := create(wf, name, kind, parent, answers...)
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		return s
	}
	patch := func(wf, id string, set func(*PatchWorkflowStepInput)) (WorkflowStep, error) {
		in := &PatchWorkflowStepInput{OrgID: uuidString(org), WorkflowID: wf, StepID: id}
		set(in)
		out, err := api.Patch(sctx, in)
		if err != nil {
			return WorkflowStep{}, err
		}
		return out.Body.Step, nil
	}
	moveTo := func(parent string) func(*PatchWorkflowStepInput) {
		return func(in *PatchWorkflowStepInput) {
			in.Body.ParentStepID.Sent = true
			if parent == "" {
				in.Body.ParentStepID.Null = true
			} else {
				in.Body.ParentStepID.Value = parent
			}
		}
	}
	link := func(wf, from, answer, to string) error {
		in := &CreateWorkflowLinkInput{OrgID: uuidString(org), WorkflowID: wf}
		in.Body.FromStepID, in.Body.AnswerID, in.Body.ToStepID = from, answer, to
		_, err := api.CreateLink(sctx, in)
		return err
	}
	links := func(wf string) []WorkflowStepLink {
		out, err := api.ListLinks(sctx, &WorkflowStepsInput{OrgID: uuidString(org), WorkflowID: wf})
		if err != nil {
			t.Fatal(err)
		}
		return out.Body.Links
	}
	names := func(wf string) string {
		out, err := api.List(sctx, &WorkflowStepsInput{OrgID: uuidString(org), WorkflowID: wf})
		if err != nil {
			t.Fatal(err)
		}
		var n []string
		for i, s := range out.Body.Steps {
			if s.Position != i {
				t.Errorf("%s has position %d at index %d", s.Name, s.Position, i)
			}
			n = append(n, s.Name)
		}
		return strings.Join(n, ",")
	}

	flow, other := mkFlow("bodies"), mkFlow("bodies other")
	top := mk(flow, "Top", "", "", "yes")
	each := mk(flow, "Each", kindForEach, "")
	plan := mk(flow, "Plan", "", each.ID, "ok")
	build := mk(flow, "Build", "", each.ID)
	if plan.ParentStepID == nil || *plan.ParentStepID != each.ID || top.ParentStepID != nil {
		t.Fatalf("parents: plan %v, top %v", plan.ParentStepID, top.ParentStepID)
	}
	otherEach := mk(other, "Other each", kindForEach, "")
	caller := mk(flow, "Caller", kindForEach, "")
	if _, err := patch(flow, caller.ID, func(in *PatchWorkflowStepInput) {
		in.Body.CallWorkflowID.Sent, in.Body.CallWorkflowID.Value = true, other
	}); err != nil {
		t.Fatal(err)
	}

	// The parent rules.
	_, err := create(flow, "x", "", top.ID)
	want("parent not a for-each", err, http.StatusUnprocessableEntity, "must be a for_each")
	_, err = create(flow, "x", "", otherEach.ID)
	want("parent in another workflow", err, http.StatusUnprocessableEntity, "not a step of this workflow")
	_, err = create(flow, "x", "", caller.ID)
	want("parent calls a workflow", err, http.StatusUnprocessableEntity, "either a called workflow or a body")
	_, err = patch(flow, each.ID, func(in *PatchWorkflowStepInput) {
		in.Body.CallWorkflowID.Sent, in.Body.CallWorkflowID.Value = true, other
	})
	want("callee on a for-each with a body", err, http.StatusUnprocessableEntity, "has body steps")

	// The foreign key holds even without the handler: a parent of another
	// workflow, or the step itself, is refused by the table.
	if _, err := pool.Exec(ctx, `UPDATE workflow_steps SET parent_step_id = $1 WHERE id = $2`, otherEach.ID, plan.ID); sqlState(err) != "23503" {
		t.Errorf("a parent in another workflow through SQL: %v, want a foreign key violation", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE workflow_steps SET parent_step_id = id WHERE id = $1`, each.ID); sqlState(err) != "23514" {
		t.Errorf("a step its own parent through SQL: %v, want a check violation", err)
	}

	// A cycle: a for-each cannot move into its own body or a descendant's.
	inner := mk(flow, "Inner", kindForEach, each.ID)
	for _, target := range []string{each.ID, inner.ID} {
		_, err = patch(flow, each.ID, moveTo(target))
		want("cycle", err, http.StatusUnprocessableEntity, "its own body")
	}

	// Links stay within a scope, Any and answer links alike.
	want("top to body", link(flow, top.ID, "", plan.ID), http.StatusUnprocessableEntity, "different scopes")
	want("answer top to body", link(flow, top.ID, top.Answers[0].ID, plan.ID), http.StatusUnprocessableEntity, "different scopes")
	want("body to top", link(flow, plan.ID, "", top.ID), http.StatusUnprocessableEntity, "different scopes")
	want("for-each to its body", link(flow, each.ID, "", plan.ID), http.StatusUnprocessableEntity, "different scopes")
	for _, l := range [][3]string{{top.ID, "", each.ID}, {plan.ID, "", build.ID}, {plan.ID, plan.Answers[0].ID, ""}, {build.ID, "", ""}} {
		if err := link(flow, l[0], l[1], l[2]); err != nil {
			t.Fatalf("link in scope %v: %v", l, err)
		}
	}

	// A move to the top level drops Build's links that now cross scopes (Plan
	// -> Build) and keeps its End link.
	if _, err := patch(flow, build.ID, moveTo("")); err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, l := range links(flow) {
		to := "End"
		if l.ToStepID != nil {
			to = *l.ToStepID
		}
		kept = append(kept, l.FromStepID+">"+to)
	}
	got := strings.Join(kept, " ")
	if strings.Contains(got, plan.ID+">"+build.ID) || !strings.Contains(got, build.ID+">End") || !strings.Contains(got, top.ID+">"+each.ID) || len(kept) != 3 {
		t.Errorf("links after the move = %s, want Top>Each, Plan>End (answer) and Build>End", got)
	}

	// Group members share a scope.
	gin := &CreateWorkflowGroupInput{OrgID: uuidString(org), WorkflowID: flow}
	gin.Body.Label = "G"
	g, err := api.CreateGroup(sctx, gin)
	if err != nil {
		t.Fatal(err)
	}
	group := func(gid string) func(*PatchWorkflowStepInput) {
		return func(in *PatchWorkflowStepInput) { in.Body.GroupID.Sent, in.Body.GroupID.Value = true, gid }
	}
	for _, id := range []string{top.ID, caller.ID} {
		if _, err := patch(flow, id, group(g.Body.Group.ID)); err != nil {
			t.Fatal(err)
		}
	}
	_, err = patch(flow, plan.ID, group(g.Body.Group.ID))
	want("body step into a top-level group", err, http.StatusUnprocessableEntity, "one scope")
	_, err = patch(flow, top.ID, moveTo(each.ID))
	want("grouped step into a body", err, http.StatusUnprocessableEntity, "one scope")

	// A body is runnable since IMM-3220, but this workflow's Inner is a
	// for-each with neither body nor callee: a run of it is refused for that
	// (empty_body), and so is one calling it.
	var n0 int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM workflow_runs WHERE project_id = $1`, project).Scan(&n0); err != nil {
		t.Fatal(err)
	}
	start := func(wf string) error {
		in := &StartWorkflowRunInput{ProjectID: uuidString(project)}
		in.Body.WorkflowID = wf
		_, err := runs.Start(sctx, in)
		return err
	}
	want("start with a body", start(flow), http.StatusUnprocessableEntity, "empty_body")
	outer := mkFlow("calls bodies")
	sub := mk(outer, "Sub", kindSubWorkflow, "")
	if _, err := patch(outer, sub.ID, func(in *PatchWorkflowStepInput) {
		in.Body.CallWorkflowID.Sent, in.Body.CallWorkflowID.Value = true, flow
	}); err != nil {
		t.Fatal(err)
	}
	want("start calling a body", start(outer), http.StatusUnprocessableEntity, "empty_body")
	var n1 int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM workflow_runs WHERE project_id = $1`, project).Scan(&n1); err != nil {
		t.Fatal(err)
	}
	if n1 != n0 {
		t.Errorf("a refused start stored %d runs", n1-n0)
	}

	// Deleting a for-each deletes its body, nested bodies included, and the
	// positions close up.
	mk(flow, "Deep", "", inner.ID)
	if _, err := api.Delete(sctx, &WorkflowStepInput{OrgID: uuidString(org), WorkflowID: flow, StepID: each.ID}); err != nil {
		t.Fatal(err)
	}
	if got := names(flow); got != "Top,Build,Caller" {
		t.Errorf("after deleting the for-each = %s, want its body gone", got)
	}
	if l := links(flow); len(l) != 1 || l[0].FromStepID != build.ID {
		t.Errorf("links after the delete = %+v, want only Build's End link", l)
	}
}
