package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// replace_body over the real test Postgres (IMM-3239): the body, its nested
// bodies, answers and links deleted by the foreign keys' cascade in the same
// transaction that sets the call, under the workflow's lock. It needs the test
// Postgres: without HUDDLE_TEST_DATABASE_URL it fails, it is not skipped (see
// deploy/test-services/README.md).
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
	// replace patches the call onto the for-each id, with replace_body flag and
	// expect_body expect (nil sends none); more sets anything else.
	replace := func(wf, id, callee string, flag bool, expect []string, more ...func(*PatchWorkflowStepInput)) (WorkflowStep, error) {
		in := &PatchWorkflowStepInput{OrgID: uuidString(org), WorkflowID: wf, StepID: id}
		in.Body.CallWorkflowID.Sent, in.Body.CallWorkflowID.Value = true, callee
		in.Body.InputMap.Sent, in.Body.InputMap.Value = true, map[string]string{"issue": "{{item}}"}
		in.Body.ReplaceBody, in.Body.ExpectBody = flag, expect
		for _, f := range more {
			f(in)
		}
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
	// state is every step of wf (id, name, place, parent, call) and the
	// workflow's answer and link counts: what a refused write must not touch.
	state := func(wf string) string {
		t.Helper()
		var b strings.Builder
		for _, s := range steps(wf) {
			parent, call := "", ""
			if s.ParentStepID != nil {
				parent = *s.ParentStepID
			}
			if s.CallWorkflowID != nil {
				call = *s.CallWorkflowID
			}
			fmt.Fprintf(&b, "%s %s %d %s %s %d\n", s.ID, s.Name, s.Position, parent, call, len(s.Answers))
		}
		fmt.Fprintf(&b, "answers %d links %d", count(`SELECT count(*) FROM workflow_step_answers a JOIN workflow_steps s ON s.id = a.step_id WHERE s.workflow_id = $1`, wf),
			count(`SELECT count(*) FROM workflow_step_links WHERE workflow_id = $1`, wf))
		return b.String()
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
	if _, err := replace(flow, each.ID, callee, false, nil); status(err) != http.StatusUnprocessableEntity || !strings.Contains(err.Error(), "has body steps") {
		t.Fatalf("a callee without replace_body: %v, want 422 has body steps", err)
	}
	if n := names(flow); n != "Top,Each,A,B,Inner,Deep,Deep2,Last" {
		t.Fatalf("after the refusal = %s", n)
	}
	before := state(flow)
	if !strings.Contains(before, "answers 2 links 5") {
		t.Fatalf("the fixture = %s, want 2 answers and 5 links", before)
	}
	body := []string{a.ID, b.ID, inner.ID}
	// A stale expect_body (a step missing, one extra, a nested one listed) is
	// 409 and changes nothing.
	for _, stale := range [][]string{{a.ID, b.ID}, {a.ID, b.ID, inner.ID, top.ID}, {a.ID, b.ID, inner.ID, deep.ID}, {}} {
		if _, err := replace(flow, each.ID, callee, true, stale); status(err) != http.StatusConflict || !strings.Contains(err.Error(), "body changed since you loaded it") {
			t.Fatalf("expect_body %v: %v, want 409", stale, err)
		}
		if got := state(flow); got != before {
			t.Fatalf("after a 409 the workflow is\n%s\nwant\n%s", got, before)
		}
	}
	// A replace refused after the body is dropped rolls the drop back: a place
	// outside the list, or another workflow's group.
	gin := &CreateWorkflowGroupInput{OrgID: uuidString(org), WorkflowID: callee}
	gin.Body.Label = "elsewhere"
	otherGroup, err := api.CreateGroup(sctx, gin)
	if err != nil {
		t.Fatal(err)
	}
	refusals := map[string]func(*PatchWorkflowStepInput){
		"position 99": func(in *PatchWorkflowStepInput) { in.Body.Position.Sent, in.Body.Position.Value = true, 99 },
		"another workflow's group": func(in *PatchWorkflowStepInput) {
			in.Body.GroupID.Sent, in.Body.GroupID.Value = true, otherGroup.Body.Group.ID
		},
	}
	for what, f := range refusals {
		if _, err := replace(flow, each.ID, callee, true, body, f); status(err) != http.StatusUnprocessableEntity {
			t.Fatalf("replace_body with %s: %v, want 422", what, err)
		}
		if got := state(flow); got != before {
			t.Fatalf("after replace_body with %s was refused the workflow is\n%s\nwant\n%s", what, got, before)
		}
	}

	got, err := replace(flow, each.ID, callee, true, []string{inner.ID, b.ID, a.ID})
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
	if _, err := replace(flow, each.ID, callee, true, []string{}); err != nil {
		t.Fatalf("a retried replace_body: %v", err)
	}
	if n := names(flow); n != "Top,Each,Last" {
		t.Errorf("after the retry = %s", n)
	}

	// Under the lock, both orderings forced: a test transaction holds the
	// workflow's lock while the two writes queue behind it in a known order.
	// A create that lands first changes the body, so the replace (expecting
	// the old body) is 409 and nothing is dropped; a replace that lands first
	// makes the for-each a call, so the create is 422. Never a call and a body
	// both, and never a step deleted that its editor did not know of.
	waitBlocked := func(n int) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			if count(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND cardinality(pg_blocking_pids(pid)) > 0`) >= n {
				return
			}
		}
		t.Fatalf("%d writes did not queue behind the held lock", n)
	}
	seen := map[bool]int{}
	for round := 0; round < 4; round++ {
		createFirst := round%2 == 0
		wf := mkFlow(fmt.Sprintf("replace race %d", round))
		fe := mk(wf, "Each", kindForEach, "")
		old := mk(wf, "Old", "", fe.ID)
		wfID, err := parseUUID(wf)
		if err != nil {
			t.Fatal(err)
		}
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx) //nolint:errcheck // a no-op once committed
		if _, err := sqlc.New(tx).LockWorkflowForUpdate(ctx, sqlc.LockWorkflowForUpdateParams{WorkflowID: wfID, OrganizationID: org}); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var errReplace, errCreate error
		doReplace := func() { defer wg.Done(); _, errReplace = replace(wf, fe.ID, callee, true, []string{old.ID}) }
		doCreate := func() { defer wg.Done(); _, errCreate = create(wf, "New", "", fe.ID) }
		first, second := doReplace, doCreate
		if createFirst {
			first, second = doCreate, doReplace
		}
		wg.Add(2)
		go first()
		waitBlocked(1)
		go second()
		waitBlocked(2)
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		wg.Wait()
		var call string
		for _, s := range steps(wf) {
			if s.ID == fe.ID && s.CallWorkflowID != nil {
				call = *s.CallWorkflowID
			}
		}
		if createFirst {
			if errCreate != nil || status(errReplace) != http.StatusConflict {
				t.Fatalf("round %d, create first: create %v, replace %v; want the create and a 409", round, errCreate, errReplace)
			}
			if n := names(wf); n != "Each,Old,New" || call != "" {
				t.Errorf("round %d, create first: steps = %s, call %q; want the body kept and no call", round, n, call)
			}
		} else {
			if errReplace != nil || status(errCreate) != http.StatusUnprocessableEntity || !strings.Contains(errCreate.Error(), "calls a workflow") {
				t.Fatalf("round %d, replace first: replace %v, create %v; want the replace and a 422", round, errReplace, errCreate)
			}
			if n := names(wf); n != "Each" || call != callee {
				t.Errorf("round %d, replace first: steps = %s, call %q; want the for-each alone with its call", round, n, call)
			}
		}
		seen[createFirst]++
	}
	if seen[true] == 0 || seen[false] == 0 {
		t.Errorf("orderings run = %v, want both", seen)
	}
}
