package server

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The workflow links over the real test Postgres (IMM-2030): migration 000082's
// unique outputs and cross-workflow keys, the organization and workflow
// predicate of every link query called directly, the cascades, the
// answer-removal rule of docs/workflows.md, and the lock. Runs only where
// HUDDLE_TEST_DATABASE_URL is set (CI).
func TestWorkflowLinksOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	id := func() pgtype.UUID {
		u, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	mkOrg := func(slug string) pgtype.UUID {
		o := id()
		if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: o, Slug: slug, Name: slug, CreatedBy: testSub}); err != nil {
			t.Fatal(err)
		}
		return o
	}
	mkFlow := func(org pgtype.UUID, name string) pgtype.UUID {
		w := id()
		if _, err := q.InsertWorkflow(ctx, sqlc.InsertWorkflowParams{ID: w, OrganizationID: org, Name: name, CreatedBy: testSub}); err != nil {
			t.Fatal(err)
		}
		return w
	}
	orgA, orgB := mkOrg("wfl-a"), mkOrg("wfl-b")
	flowA, flowA2, flowB := mkFlow(orgA, "one"), mkFlow(orgA, "two"), mkFlow(orgB, "three")
	api := NewWorkflowStepAPI(pool, nil)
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
	mkStep := func(org, wf pgtype.UUID, name string, answers ...string) WorkflowStep {
		in := &CreateWorkflowStepInput{OrgID: uuidString(org), WorkflowID: uuidString(wf)}
		in.Body.Name = name
		for _, l := range answers {
			in.Body.Answers = append(in.Body.Answers, AnswerInput{Label: l})
		}
		out, err := api.Create(sctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return out.Body.Step
	}
	u := func(s string) pgtype.UUID {
		v, err := parseUUID(s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	setLink := func(org, wf pgtype.UUID, from, answer, to string) (*WorkflowLinkOutput, error) {
		in := &CreateWorkflowLinkInput{OrgID: uuidString(org), WorkflowID: uuidString(wf)}
		in.Body.FromStepID, in.Body.AnswerID, in.Body.ToStepID = from, answer, to
		return api.CreateLink(sctx, in)
	}
	listed := func(org, wf pgtype.UUID) *ListWorkflowLinksOutput {
		out, err := api.ListLinks(sctx, &WorkflowStepsInput{OrgID: uuidString(org), WorkflowID: uuidString(wf)})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	code := mkStep(orgA, flowA, "Code", "done", "stuck")
	review := mkStep(orgA, flowA, "Review", "blocking")
	fix := mkStep(orgA, flowA, "Fix")
	foreign := mkStep(orgA, flowA2, "Foreign", "x")
	foreignB := mkStep(orgB, flowB, "Other org", "x")

	// A link write is a change to the workflow: its updated_at moves and updated_by is the actor.
	touched := func() sqlc.Workflow {
		w, err := q.GetWorkflow(ctx, sqlc.GetWorkflowParams{ID: flowA, OrganizationID: orgA})
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	if _, err := pool.Exec(ctx, `UPDATE workflows SET updated_by = 'someone-else', updated_at = now() - interval '1 hour' WHERE id = $1`, flowA); err != nil {
		t.Fatal(err)
	}
	stale := touched()

	// The API: set, replace, and the verdict.
	l1, err := setLink(orgA, flowA, code.ID, code.Answers[0].ID, review.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := setLink(orgA, flowA, code.ID, "", fix.ID); err != nil {
		t.Fatal(err)
	}
	if w := touched(); !w.UpdatedAt.Time.After(stale.UpdatedAt.Time) || w.UpdatedBy != testSub {
		t.Errorf("creating a link did not touch the workflow: %+v", w)
	}
	re, err := setLink(orgA, flowA, code.ID, code.Answers[0].ID, "")
	if err != nil || re.Body.Link.ID == l1.Body.Link.ID || re.Body.Link.ToStepID != nil {
		t.Fatalf("relink = %+v (%v)", re, err)
	}
	if n := len(listed(orgA, flowA).Body.Links); n != 2 {
		t.Errorf("links after a relink = %d, want 2 (one per output)", n)
	}
	// Refusals that the table also backs.
	for name, c := range map[string]struct{ from, ans, to string }{
		"target of another workflow": {code.ID, "", foreign.ID},
		"target of another org":      {code.ID, "", foreignB.ID},
		"from of another workflow":   {foreign.ID, "", ""},
		"answer of another step":     {review.ID, code.Answers[0].ID, ""},
	} {
		if _, err := setLink(orgA, flowA, c.from, c.ans, c.to); status(err) != http.StatusUnprocessableEntity {
			t.Errorf("%s: %v, want 422", name, err)
		}
	}
	if _, err := setLink(orgB, flowA, code.ID, "", ""); status(err) != http.StatusNotFound {
		t.Errorf("link through another organization: %v, want 404", err)
	}
	if n := len(listed(orgA, flowA).Body.Links); n != 2 {
		t.Errorf("refused links changed the table: %d", n)
	}

	// The table's own rules, bypassing the handler's prechecks.
	mk := func(wf, from, ans, to pgtype.UUID) error {
		_, err := pool.Exec(ctx, `INSERT INTO workflow_step_links (id, workflow_id, from_step_id, answer_id, to_step_id, created_by) VALUES ($1,$2,$3,$4,$5,'t')`, id(), wf, from, ans, to)
		return err
	}
	null := pgtype.UUID{}
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"second End link of an answer": {mk(flowA, u(code.ID), u(code.Answers[0].ID), null), "23505"},
		"same target twice from Any":   {mk(flowA, u(code.ID), null, u(fix.ID)), "23505"},
		"target of another workflow":   {mk(flowA, u(code.ID), u(code.Answers[1].ID), u(foreign.ID)), "23503"},
		"from of another workflow":     {mk(flowA2, u(review.ID), null, null), "23503"},
		"answer of another step":       {mk(flowA, u(review.ID), u(code.Answers[1].ID), null), "23503"},
		"workflow of another org too":  {mk(flowB, u(review.ID), null, null), "23503"},
	} {
		if sqlState(c.err) != c.want {
			t.Errorf("%s: %v, want SQLSTATE %s", name, c.err, c.want)
		}
	}
	if sqlState(mk(flowA, u(fix.ID), null, null)) != "" {
		t.Error("an Any link to End on a step without one must insert")
	}
	if sqlState(mk(flowA, u(review.ID), null, u(review.ID))) != "" {
		t.Error("a self link is allowed")
	}
	if _, err := pool.Exec(ctx, `UPDATE workflow_step_links SET created_by='' WHERE from_step_id=$1`, u(fix.ID)); sqlState(err) != "23514" {
		t.Errorf("empty created_by: %v, want a CHECK violation", err)
	}

	// Every query, called directly with the wrong pair, finds nothing and changes nothing.
	all := listed(orgA, flowA).Body.Links
	if len(all) != 4 {
		t.Fatalf("links = %d, want 4", len(all))
	}
	for _, c := range []struct{ org, wf pgtype.UUID }{{orgB, flowA}, {orgA, flowA2}, {orgB, flowB}} {
		if got, err := q.ListWorkflowStepLinks(ctx, sqlc.ListWorkflowStepLinksParams{WorkflowID: c.wf, OrganizationID: c.org}); err != nil || len(got) != 0 {
			t.Errorf("list with %v/%v = %d (%v)", c.org, c.wf, len(got), err)
		}
		if n, err := q.DeleteWorkflowStepLink(ctx, sqlc.DeleteWorkflowStepLinkParams{ID: u(all[0].ID), WorkflowID: c.wf, OrganizationID: c.org}); err != nil || n != 0 {
			t.Errorf("delete with the wrong pair = %d (%v), want 0", n, err)
		}
		if err := q.ClearWorkflowStepLinkOutput(ctx, sqlc.ClearWorkflowStepLinkOutputParams{FromStepID: u(code.ID), AnswerID: null, WorkflowID: c.wf, OrganizationID: c.org}); err != nil {
			t.Fatal(err)
		}
		if _, err := q.InsertWorkflowStepLink(ctx, sqlc.InsertWorkflowStepLinkParams{ID: id(), WorkflowID: c.wf, OrganizationID: c.org, FromStepID: u(fix.ID), CreatedBy: "t"}); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("insert with the wrong pair = %v, want no rows", err)
		}
		if _, err := q.LockWorkflowForUpdate(ctx, sqlc.LockWorkflowForUpdateParams{WorkflowID: c.wf, OrganizationID: c.org}); c.wf == flowA && !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("lock with the wrong org = %v", err)
		}
	}
	if n := len(listed(orgA, flowA).Body.Links); n != 4 {
		t.Errorf("wrong-pair calls changed the links: %d, want 4", n)
	}
	// IMM-3164: add: true adds a target to an output (a parallel split); the
	// unique index refuses the same target twice and a second End.
	addIn := &CreateWorkflowLinkInput{OrgID: uuidString(orgA), WorkflowID: uuidString(flowA)}
	addIn.Body.FromStepID, addIn.Body.ToStepID, addIn.Body.Add = code.ID, review.ID, true
	added, err := api.CreateLink(sctx, addIn)
	if err != nil {
		t.Fatalf("add a second target: %v", err)
	}
	if n := len(listed(orgA, flowA).Body.Links); n != 5 {
		t.Errorf("links after an add = %d, want 5", n)
	}
	if _, err := api.CreateLink(sctx, addIn); status(err) != http.StatusConflict {
		t.Errorf("the same target again: %v, want 409", err)
	}
	addIn.Body.ToStepID = ""
	if _, err := api.CreateLink(sctx, addIn); status(err) != http.StatusUnprocessableEntity {
		t.Errorf("End beside step links: %v, want 422", err)
	}
	if err := api.store.DeleteLink(ctx, orgA, flowA, u(added.Body.Link.ID), testSub); err != nil {
		t.Fatal(err)
	}
	// Deleting a link touches the workflow as well.
	if _, err := pool.Exec(ctx, `UPDATE workflows SET updated_by = 'someone-else', updated_at = now() - interval '1 hour' WHERE id = $1`, flowA); err != nil {
		t.Fatal(err)
	}
	stale = touched()
	if _, err := api.DeleteLink(sctx, &WorkflowLinkInput{OrgID: uuidString(orgA), WorkflowID: uuidString(flowA), LinkID: all[0].ID}); err != nil {
		t.Fatal(err)
	}
	if w := touched(); !w.UpdatedAt.Time.After(stale.UpdatedAt.Time) || w.UpdatedBy != testSub {
		t.Errorf("deleting a link did not touch the workflow: %+v", w)
	}
	if n := len(listed(orgA, flowA).Body.Links); n != 3 {
		t.Errorf("links after a delete = %d, want 3", n)
	}
	// The other organization reads none of it.
	if n := len(listed(orgB, flowB).Body.Links); n != 0 {
		t.Errorf("another organization sees %d links", n)
	}
	if _, err := api.ListLinks(sctx, &WorkflowStepsInput{OrgID: uuidString(orgB), WorkflowID: uuidString(flowA)}); status(err) != http.StatusNotFound {
		t.Errorf("list through another organization: %v, want 404", err)
	}
	if err := api.store.DeleteLink(ctx, orgB, flowA, u(all[0].ID), testSub); !errors.Is(err, errWorkflowNotFound) {
		t.Errorf("DeleteLink through another organization = %v", err)
	}
	if err := api.store.DeleteLink(ctx, orgA, flowA2, u(all[0].ID), testSub); !errors.Is(err, errLinkNotFound) {
		t.Errorf("DeleteLink through another workflow = %v", err)
	}

	// Removing a declared answer from its step removes its link (the cascade),
	// and the verdict then says so. docs/workflows.md records this choice.
	rv := mkStep(orgA, flowA2, "R", "keep", "drop")
	tail := mkStep(orgA, flowA2, "Tail")
	for _, a := range []string{rv.Answers[0].ID, rv.Answers[1].ID} {
		if _, err := setLink(orgA, flowA2, rv.ID, a, tail.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := setLink(orgA, flowA2, tail.ID, "", ""); err != nil {
		t.Fatal(err)
	}
	pin := &PatchWorkflowStepInput{OrgID: uuidString(orgA), WorkflowID: uuidString(flowA2), StepID: rv.ID}
	pin.Body.Answers.Sent = true
	pin.Body.Answers.Value = []AnswerInput{{ID: rv.Answers[0].ID, Label: "keep"}}
	if _, err := api.Patch(sctx, pin); err != nil {
		t.Fatalf("removing an answer that has a link must not be refused: %v", err)
	}
	var gone int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM workflow_step_links WHERE answer_id=$1`, u(rv.Answers[1].ID)).Scan(&gone); err != nil || gone != 0 {
		t.Errorf("links of the removed answer = %d (%v), want 0", gone, err)
	}
	kept := 0
	for _, l := range listed(orgA, flowA2).Body.Links {
		if l.FromStepID == rv.ID {
			kept++
		}
	}
	if kept != 1 {
		t.Errorf("links of the step after removing one answer = %d, want 1", kept)
	}
	// A rename keeps the answer id and so its link.
	pin.Body.Answers.Value = []AnswerInput{{ID: rv.Answers[0].ID, Label: "renamed"}}
	if _, err := api.Patch(sctx, pin); err != nil {
		t.Fatal(err)
	}
	var renamed int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM workflow_step_links WHERE answer_id=$1`, u(rv.Answers[0].ID)).Scan(&renamed); err != nil || renamed != 1 {
		t.Errorf("a rename lost the link: %d (%v)", renamed, err)
	}

	// Deleting a step removes the links to it and from it; the output it left is unlinked.
	if err := api.store.Delete(ctx, orgA, flowA, u(fix.ID), testSub); err != nil {
		t.Fatal(err)
	}
	for _, l := range listed(orgA, flowA).Body.Links {
		if l.FromStepID == fix.ID || (l.ToStepID != nil && *l.ToStepID == fix.ID) {
			t.Errorf("a link of the deleted step survived: %+v", l)
		}
	}
	// Deleting the workflow removes every link.
	if _, err := pool.Exec(ctx, `DELETE FROM workflows WHERE id=$1`, flowA); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM workflow_step_links WHERE workflow_id=$1`, flowA).Scan(&left); err != nil || left != 0 {
		t.Errorf("links left after deleting the workflow = %d (%v)", left, err)
	}
}

// Two people linking the same output at once leave exactly one link: the
// workflow lock serialises them and the second replaces the first.
func TestWorkflowLinkConcurrentSetsLeaveOneLink(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	org, wf := mustID(t), mustID(t)
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: org, Slug: "wfl-conc", Name: "c", CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.InsertWorkflow(ctx, sqlc.InsertWorkflowParams{ID: wf, OrganizationID: org, Name: "w", CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	api := NewWorkflowStepAPI(pool, nil)
	sctx := noteRequestSession(ctx, &Session{UserID: testSub})
	mk := func(name string) string {
		in := &CreateWorkflowStepInput{OrgID: uuidString(org), WorkflowID: uuidString(wf)}
		in.Body.Name = name
		out, err := api.Create(sctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return out.Body.Step.ID
	}
	a, b := mk("a"), mk("b")
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			in := &CreateWorkflowLinkInput{OrgID: uuidString(org), WorkflowID: uuidString(wf)}
			in.Body.FromStepID = a
			if i%2 == 0 {
				in.Body.ToStepID = b
			}
			_, err := api.CreateLink(sctx, in)
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("a concurrent link failed: %v", err)
		}
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM workflow_step_links WHERE from_step_id=$1`, mustParse(t, a)).Scan(&n); err != nil || n != 1 {
		t.Errorf("links of the output = %d (%v), want exactly 1", n, err)
	}
}

func mustID(t *testing.T) pgtype.UUID {
	t.Helper()
	u, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func mustParse(t *testing.T, s string) pgtype.UUID {
	t.Helper()
	u, err := parseUUID(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// sqlState is err's Postgres SQLSTATE, or "" when it is not a Postgres error.
func sqlState(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}
