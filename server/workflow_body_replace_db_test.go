package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// replace_body over the real test Postgres (IMM-3239): the body, its nested
// bodies, answers and links deleted by the foreign keys' cascade in the same
// transaction that sets the call, under the workflow's lock. Runs only where
// HUDDLE_TEST_DATABASE_URL is set (CI).
func TestWorkflowReplaceBodyOverPostgres(t *testing.T) {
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
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: org, Slug: "wfr-a", Name: "wfr-a", CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	sctx := noteRequestSession(ctx, &Session{UserID: testSub})
	wfAPI, api := NewWorkflowAPI(pool, nil), NewWorkflowStepAPI(pool, nil)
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
	replace := func(wf, id, callee string, flag bool) (WorkflowStep, error) {
		in := &PatchWorkflowStepInput{OrgID: uuidString(org), WorkflowID: wf, StepID: id}
		in.Body.CallWorkflowID.Sent, in.Body.CallWorkflowID.Value = true, callee
		in.Body.InputMap.Sent, in.Body.InputMap.Value = true, map[string]string{"issue": "{{item}}"}
		in.Body.ReplaceBody = flag
		out, err := api.Patch(sctx, in)
		if err != nil {
			return WorkflowStep{}, err
		}
		return out.Body.Step, nil
	}
	link := func(wf, from, answer, to string) {
		t.Helper()
		in := &CreateWorkflowLinkInput{OrgID: uuidString(org), WorkflowID: wf}
		in.Body.FromStepID, in.Body.AnswerID, in.Body.ToStepID = from, answer, to
		if _, err := api.CreateLink(sctx, in); err != nil {
			t.Fatalf("link %s > %s: %v", from, to, err)
		}
	}
	steps := func(wf string) []WorkflowStep {
		out, err := api.List(sctx, &WorkflowStepsInput{OrgID: uuidString(org), WorkflowID: wf})
		if err != nil {
			t.Fatal(err)
		}
		return out.Body.Steps
	}
	names := func(wf string) string {
		var n []string
		for i, s := range steps(wf) {
			if s.Position != i {
				t.Errorf("%s has position %d at index %d", s.Name, s.Position, i)
			}
			n = append(n, s.Name)
		}
		return strings.Join(n, ",")
	}
	count := func(sql string, args ...any) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	flow, callee := mkFlow("replace"), mkFlow("replace callee")
	top := mk(flow, "Top", "", "")
	each := mk(flow, "Each", kindForEach, "")
	a := mk(flow, "A", "", each.ID, "ok")
	b := mk(flow, "B", "", each.ID)
	inner := mk(flow, "Inner", kindForEach, each.ID)
	deep := mk(flow, "Deep", "", inner.ID, "yes")
	deep2 := mk(flow, "Deep2", "", inner.ID)
	last := mk(flow, "Last", "", "")
	link(flow, top.ID, "", each.ID)
	link(flow, each.ID, "", last.ID)
	link(flow, a.ID, a.Answers[0].ID, b.ID)
	link(flow, b.ID, "", "")
	link(flow, deep.ID, deep.Answers[0].ID, deep2.ID)

	// Without the flag the refusal stays, and nothing is written.
	if _, err := replace(flow, each.ID, callee, false); status(err) != http.StatusUnprocessableEntity || !strings.Contains(err.Error(), "has body steps") {
		t.Fatalf("a callee without replace_body: %v, want 422 has body steps", err)
	}
	if n := names(flow); n != "Top,Each,A,B,Inner,Deep,Deep2,Last" {
		t.Fatalf("after the refusal = %s", n)
	}

	got, err := replace(flow, each.ID, callee, true)
	if err != nil {
		t.Fatalf("replace_body: %v", err)
	}
	if got.CallWorkflowID == nil || *got.CallWorkflowID != callee || got.InputMap["issue"] != "{{item}}" {
		t.Errorf("the step after replace_body = %+v, want the call and its mapping", got)
	}
	if n := names(flow); n != "Top,Each,Last" {
		t.Errorf("after replace_body = %s, want Top,Each,Last", n)
	}
	gone := []string{a.ID, b.ID, inner.ID, deep.ID, deep2.ID}
	if n := count(`SELECT count(*) FROM workflow_step_answers WHERE step_id = ANY($1::uuid[])`, gone); n != 0 {
		t.Errorf("%d answers of the dropped body remain", n)
	}
	if n := count(`SELECT count(*) FROM workflow_step_links WHERE workflow_id = $1`, flow); n != 2 {
		t.Errorf("links after replace_body = %d, want Top's and Each's", n)
	}
	// A retry with no body left succeeds and changes nothing.
	if _, err := replace(flow, each.ID, callee, true); err != nil {
		t.Fatalf("a retried replace_body: %v", err)
	}
	if n := names(flow); n != "Top,Each,Last" {
		t.Errorf("after the retry = %s", n)
	}

	// Under the lock: a body step created while the body is replaced either
	// lands first and goes with the body, or comes after and is refused (the
	// for-each calls a workflow). Never a call and a body both.
	for round := 0; round < 8; round++ {
		wf := mkFlow(fmt.Sprintf("replace race %d", round))
		fe := mk(wf, "Each", kindForEach, "")
		mk(wf, "Old", "", fe.ID)
		var wg sync.WaitGroup
		var errReplace, errCreate error
		wg.Add(2)
		go func() { defer wg.Done(); _, errReplace = replace(wf, fe.ID, callee, true) }()
		go func() { defer wg.Done(); _, errCreate = create(wf, "New", "", fe.ID) }()
		wg.Wait()
		if errReplace != nil {
			t.Fatalf("round %d: replace_body: %v", round, errReplace)
		}
		if errCreate != nil && (status(errCreate) != http.StatusUnprocessableEntity || !strings.Contains(errCreate.Error(), "calls a workflow")) {
			t.Fatalf("round %d: the racing create: %v, want success or 422", round, errCreate)
		}
		if n := names(wf); n != "Each" {
			t.Errorf("round %d: steps = %s, want the for-each alone (create err %v)", round, n, errCreate)
		}
		for _, s := range steps(wf) {
			if s.CallWorkflowID == nil || *s.CallWorkflowID != callee {
				t.Errorf("round %d: the for-each lost its call", round)
			}
		}
	}
}
