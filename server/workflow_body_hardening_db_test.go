package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// For-each body hardening (IMM-3241) over Postgres: the item cut of
// ListChildWorkflowRuns, a crash inside a body's item run, and a crash right
// after the for-each's execution began. workflow_body_hardening_test.go runs
// these and more in memory.

// dbSetSplitTitle rewrites Split's stored output, as nothing in a run does: a
// restart that worked the scope out again would see it.
func (f *engineFix) dbSetSplitTitle(run pgtype.UUID, title string) {
	f.t.Helper()
	out := `{"answer":"Ok","output":{"title":"` + title + `","ids":["i0","i1"]}}`
	if _, err := f.pool.Exec(f.ctx, `UPDATE workflow_run_steps SET output = $2::jsonb WHERE run_id = $1 AND seq = 0`, run, out); err != nil {
		f.t.Fatal(err)
	}
}

// dbRestart begins a new engine on the same database and sessions, the old
// one stopped.
func (f *engineFix) dbRestart() {
	f.t.Helper()
	f.eng = NewWorkflowEngine(f.pool, f.fake, func(_ context.Context, sub string, _ pgtype.UUID, p Permission) bool { return f.allow(sub, p) }, nil)
	if err := f.eng.Begin(f.ctx); err != nil {
		f.t.Fatal(err)
	}
}

// dbTitled answers Split with a title and two ids, and every other step Ok.
func dbTitled(title string) func(StepLaunch) StepResult {
	return func(l StepLaunch) StepResult {
		if strings.HasSuffix(l.Title, "Split") {
			b, _ := json.Marshal(map[string]any{"answer": "Ok", "output": map[string]any{"title": title, "ids": []string{"i0", "i1"}}})
			return StepResult{Succeeded: true, Output: b}
		}
		return answerWith("Ok")
	}
}

// dbFrozenScope is the scope stored on the run's for-each execution, ""
// while there is none.
func (f *engineFix) dbFrozenScope(run pgtype.UUID) string {
	f.t.Helper()
	var scope string
	if err := f.pool.QueryRow(f.ctx, `SELECT coalesce((SELECT scope::text FROM workflow_run_steps WHERE run_id = $1 AND step_name = 'Each'), '')`, run).Scan(&scope); err != nil {
		f.t.Fatal(err)
	}
	return scope
}

// The run read's children carry their item cut to 500 characters by the
// query: a string as its cut text, a short object whole (the handler writes it
// compact), a long one as its text cut. An item whose jsonb text is over 500
// characters but at most 1000 comes whole too (IMM-3240), so the handler cuts
// its compact form: whole when that fits, cut to 500 when not, never with
// jsonb's spacing.
func TestListChildWorkflowRunsCutsTheItemOverPostgres(t *testing.T) {
	t.Parallel()
	f := newEngineFix(t, dbIDs())
	top := bodyFlow(1)
	id := f.insertRun(top, nil, RunRunning)
	exec, _ := newUUID()
	if _, err := f.q.InsertWorkflowRunStep(f.ctx, sqlc.InsertWorkflowRunStepParams{ID: exec, RunID: id, Seq: 0, StepID: stepUUID(top.Steps[1].ID), StepName: "Each", StepKind: kindForEach}); err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("é", 1000)
	bigObject, _ := json.Marshal(map[string]string{"text": strings.Repeat("x", 1000)})
	ones := func(n int) string { return "[" + strings.TrimSuffix(strings.Repeat("1,", n), ",") + "]" }
	// 200 ones: 401 compact, 600 as jsonb text. 300 ones: 601 and 900.
	items := []string{`"short"`, `"` + long + `"`, `{"b": 2, "a": [1, 2]}`, string(bigObject), ones(200), ones(300)}
	for i, item := range items {
		spec := subSpec{calleeID: top.WorkflowID, callee: WorkflowRunSnapshot{Name: "flow"}, inputs: map[string]string{}, name: "flow › Each", item: []byte(item)}
		if _, err := f.eng.childRunAt(f.ctx, f.get(id), &sqlc.WorkflowRunStep{ID: exec}, spec, int32(i)); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := f.q.ListChildWorkflowRuns(f.ctx, sqlc.ListChildWorkflowRunsParams{ParentRunID: id, ProjectID: f.project})
	if err != nil || len(rows) != len(items) {
		t.Fatalf("%d children (%v)", len(rows), err)
	}
	labels := map[int32]string{}
	for _, r := range rows {
		if len(r.Item) > 2100 {
			t.Errorf("item %d read %d bytes", r.ItemIndex.Int32, len(r.Item))
		}
		labels[r.ItemIndex.Int32] = *childItemLabel(r.Item)
	}
	want := []string{"short", strings.Repeat("é", 500), `{"a":[1,2],"b":2}`, `{"text": "` + strings.Repeat("x", 500-len(`{"text": "`)), ones(200), ones(300)[:500]}
	for i, w := range want {
		if labels[int32(i)] != w {
			t.Errorf("item %d label = %.60q (%d runes), want %.60q", i, labels[int32(i)], len([]rune(labels[int32(i)])), w)
		}
	}
}

// A crash inside a body's item run, with its prompt step running: on boot the
// step is resumed in the session it had, with no second launch, and the items
// still read the scope the for-each froze before the crash.
func TestBodyItemCrashResumesTheRunningStepOverPostgres(t *testing.T) {
	t.Parallel()
	f := newEngineFix(t, dbTitled("LIVE"))
	f.fake.mu.Lock()
	f.fake.block["B"] = true
	f.fake.mu.Unlock()
	base, stop := context.WithCancel(f.ctx)
	f.eng.base = base
	id := f.insertRun(scopedBodyFlow(), nil, RunPending)
	if err := f.eng.Start(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	f.waitFor("item 0's B is in its session", func() bool { return len(f.dbHeads("B")) == 1 })
	stop()
	f.eng.Wait()
	var item0 pgtype.UUID
	if err := f.pool.QueryRow(f.ctx, `SELECT id FROM workflow_runs WHERE parent_run_id = $1 AND item_index = 0`, id).Scan(&item0); err != nil {
		t.Fatal(err)
	}
	eq(t, f.trail(item0), []string{"B:running:"})
	f.dbSetSplitTitle(id, "CHANGED")
	f.fake.mu.Lock()
	delete(f.fake.block, "B")
	f.fake.mu.Unlock()
	f.dbRestart()
	f.wait(id)
	okRun(t, f.get(id), RunFinished)
	eq(t, f.trail(id), []string{"Split:finished:Any", "Each:finished:Any"})
	eq(t, f.trail(item0), []string{"B:finished:Any"})
	eq(t, f.dbHeads("B"), []string{"i0 of LIVE", "i1 of LIVE"})
	if s := f.dbFrozenScope(id); !strings.Contains(s, "LIVE") {
		t.Fatalf("scope = %s", s)
	}
}

// A crash right after the for-each's execution began: the engine stops while
// the first child's insert waits (a trigger in this test's database sleeps),
// so the rows are as a crash leaves them, and on boot the items are made and
// read the scope the real beginKindExecution stored, not a scope worked out
// again.
func TestBodyCrashAfterTheForEachBeganRestartsOverPostgres(t *testing.T) {
	t.Parallel()
	f := newEngineFix(t, dbTitled("LIVE"))
	if _, err := f.pool.Exec(f.ctx, `
		CREATE FUNCTION imm3241_no_child() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN PERFORM pg_sleep(30); RETURN NEW; END $$;
		CREATE TRIGGER imm3241_no_child BEFORE INSERT ON workflow_runs FOR EACH ROW WHEN (NEW.parent_run_id IS NOT NULL) EXECUTE FUNCTION imm3241_no_child();`); err != nil {
		t.Fatal(err)
	}
	// The trigger and its function go however the test ends (IMM-3240), so a
	// failure before the DROP below leaves neither in the database.
	t.Cleanup(func() {
		if _, err := f.pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS imm3241_no_child ON workflow_runs; DROP FUNCTION IF EXISTS imm3241_no_child();`); err != nil {
			t.Errorf("drop the test trigger: %v", err)
		}
	})
	base, stop := context.WithCancel(f.ctx)
	f.eng.base = base
	id := f.insertRun(scopedBodyFlow(), nil, RunPending)
	if err := f.eng.Start(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	f.waitFor("the first child's insert waits", func() bool {
		var n int
		if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event = 'PgSleep'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n > 0
	})
	stop()
	f.eng.Wait()
	eq(t, f.trail(id), []string{"Split:finished:Any", "Each:running:"})
	var n int
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM workflow_runs WHERE parent_run_id = $1`, id).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d children before the restart (%v), want none", n, err)
	}
	if s := f.dbFrozenScope(id); !strings.Contains(s, "LIVE") || !strings.Contains(s, `"split"`) {
		t.Fatalf("scope = %s", s)
	}
	if _, err := f.pool.Exec(f.ctx, `DROP TRIGGER imm3241_no_child ON workflow_runs`); err != nil {
		t.Fatal(err)
	}
	f.dbSetSplitTitle(id, "CHANGED")
	f.dbRestart()
	f.wait(id)
	okRun(t, f.get(id), RunFinished)
	eq(t, f.trail(id), []string{"Split:finished:Any", "Each:finished:Any"})
	eq(t, f.dbHeads("B"), []string{"i0 of LIVE", "i1 of LIVE"})
}

// Cancelling the top run with a body inside a body ends every run of the tree,
// both levels of items included, closes their steps and stops the session in
// flight.
func TestForEachNestedBodyCancelOverPostgres(t *testing.T) {
	t.Parallel()
	f := newEngineFix(t, func(l StepLaunch) StepResult {
		switch {
		case strings.HasSuffix(l.Title, "Split"):
			return dbIDs("a", "b")(l)
		case strings.HasSuffix(l.Title, "Sub"):
			b, _ := json.Marshal(map[string]any{"answer": "Ok", "output": map[string]any{"ids": []string{"x", "y"}}})
			return StepResult{Succeeded: true, Output: b}
		}
		return answerWith("Ok")
	})
	f.fake.block["Leaf"] = true
	top := wf(flowSpec{names: []string{"Split", "Each", "After"}, links: []string{"Split:*>Each", "Each:*>After"}})
	outer := wf(flowSpec{names: []string{"Sub", "Inner"}, links: []string{"Sub:*>Inner"}})
	withBody(&outer, "Inner", wf(flowSpec{names: []string{"Leaf"}}), "steps.sub.output.ids", 1)
	withBody(&top, "Each", outer, "steps.split.output.ids", 1)
	id := f.insertRun(top, nil, RunPending)
	if err := f.eng.Start(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	f.waitFor("the inner item's Leaf began", func() bool { return len(f.dbHeads("Leaf")) == 1 })
	if err := f.eng.Cancel(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	f.wait(id)
	f.eng.Wait()
	okRun(t, f.get(id), RunCancelled)
	var depths []int32
	rows, err := f.pool.Query(f.ctx, `SELECT depth, status FROM workflow_runs WHERE id = $1 OR root_run_id = $1 ORDER BY depth`, id)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var d int32
		var status string
		if err := rows.Scan(&d, &status); err != nil {
			t.Fatal(err)
		}
		depths = append(depths, d)
		if status != RunCancelled {
			t.Errorf("the run at depth %d is %s", d, status)
		}
	}
	rows.Close()
	if len(depths) != 3 || depths[0] != 0 || depths[1] != 1 || depths[2] != 2 {
		t.Fatalf("runs at depths %v, want the top, one outer item and one inner item", depths)
	}
	var open int
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM workflow_run_steps s JOIN workflow_runs r ON r.id = s.run_id
		WHERE (r.id = $1 OR r.root_run_id = $1) AND s.status IN ('pending', 'running', 'waiting')`, id).Scan(&open); err != nil || open != 0 {
		t.Fatalf("%d open steps in the tree (%v)", open, err)
	}
	f.fake.mu.Lock()
	defer f.fake.mu.Unlock()
	if len(f.fake.stopped) == 0 {
		t.Fatal("the Leaf session in flight was not stopped")
	}
}

// Yields over the output CHECK even without their outputs fail the step with
// a reason and no output, where the write used to fail on the CHECK. The 50
// item runs and their 600 yielding executions (four steps of 90 characters,
// three rounds) are written by hand, as a crash after they finished leaves
// them, and a restart reads them back.
func TestYieldsOverTheCapFailTheStepOverPostgres(t *testing.T) {
	t.Parallel()
	f := newEngineFix(t, dbIDs())
	long := func(c string) string { return c + strings.Repeat("y", 89) }
	names := []string{long("A"), long("B"), long("C"), long("D")}
	top := wf(flowSpec{names: []string{"Split", "Each"}, links: []string{"Split:*>Each"}})
	body := wf(flowSpec{names: names, links: []string{names[0] + ":*>" + names[1], names[1] + ":*>" + names[2], names[2] + ":*>" + names[3]}})
	markYield(&body, names...)
	withBody(&top, "Each", body, "steps.split.output.ids", 1)
	id := f.insertRun(top, nil, RunRunning)
	ids := make([]string, maxForEachItems)
	for i := range ids {
		ids[i] = "i"
	}
	split, _ := newUUID()
	if _, err := f.q.InsertWorkflowRunStep(f.ctx, sqlc.InsertWorkflowRunStepParams{ID: split, RunID: id, Seq: 0, StepID: stepUUID(top.Steps[0].ID), StepName: "Split", StepKind: kindPrompt}); err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(map[string]any{"answer": "Ok", "output": map[string]any{"ids": ids}})
	if _, err := f.q.FinishWorkflowRunStep(f.ctx, sqlc.FinishWorkflowRunStepParams{ID: split, Status: RunFinished, Answer: anyAnswer, Output: out}); err != nil {
		t.Fatal(err)
	}
	exec, _ := newUUID()
	if _, err := f.q.InsertWorkflowRunStep(f.ctx, sqlc.InsertWorkflowRunStepParams{ID: exec, RunID: id, Seq: 1, StepID: stepUUID(top.Steps[1].ID), StepName: "Each", StepKind: kindForEach, Scope: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	snap := WorkflowRunSnapshot{WorkflowID: top.WorkflowID, Name: top.Name, Steps: body.Steps, Links: body.Links}
	for i := range ids {
		spec := subSpec{calleeID: top.WorkflowID, callee: snap, inputs: map[string]string{}, name: "flow › Each", item: []byte(`"i"`)}
		if _, err := f.eng.childRunAt(f.ctx, f.get(id), &sqlc.WorkflowRunStep{ID: exec}, spec, int32(i)); err != nil {
			t.Fatal(err)
		}
	}
	stepIDs := make([]pgtype.UUID, len(names))
	for i := range names {
		stepIDs[i] = stepUUID(body.Steps[i].ID)
	}
	if _, err := f.pool.Exec(f.ctx, `INSERT INTO workflow_run_steps (id, run_id, seq, step_id, step_name, status, answer, started_at, finished_at, step_kind)
		SELECT gen_random_uuid(), r.id, g, ($2::uuid[])[g % 4 + 1], ($3::text[])[g % 4 + 1], 'finished', 'Ok', now(), now(), 'prompt'
		FROM workflow_runs r, generate_series(0, 11) g WHERE r.parent_run_id = $1`, id, stepIDs, names); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(f.ctx, `UPDATE workflow_runs SET status = 'finished', finished_at = now(), output = '{"answer":"Ok","output":{}}' WHERE parent_run_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	f.eng.base = nil
	if err := f.eng.Begin(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.wait(id)
	r := f.get(id)
	okRun(t, r, RunFailed)
	if !strings.Contains(r.Error, "its 600 yields take") || !strings.Contains(r.Error, "even without their outputs") {
		t.Fatalf("error = %q", r.Error)
	}
	eq(t, f.trail(id), []string{"Split:finished:Any", "Each:failed:"})
	var hasOutput bool
	if err := f.pool.QueryRow(f.ctx, `SELECT output IS NOT NULL FROM workflow_run_steps WHERE run_id = $1 AND step_name = 'Each'`, id).Scan(&hasOutput); err != nil || hasOutput {
		t.Fatalf("the failed step has an output: %v (%v)", hasOutput, err)
	}
}

// WorkflowItemSizes gives each item the size WorkflowOutputSize gives it on
// its own (IMM-3240), in the list's order, so measuring the items of a body in
// one query refuses the same items as one query per item did. A short item
// (under 127 bytes) has a 1-byte header in the list, 3 bytes less.
func TestWorkflowItemSizesMatchOneByOneOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	q := sqlc.New(pool)
	ctx := context.Background()
	items := []string{`"short"`, `{"b": 2, "a": [1, 2]}`, `"` + strings.Repeat("x", 70000) + `"`, `null`, `[1, "é", {"k": true}]`, `12.5`, `"` + strings.Repeat("y", 300) + `"`}
	sizes, err := q.WorkflowItemSizes(ctx, []byte("["+strings.Join(items, ",")+"]"))
	if err != nil || len(sizes) != len(items) {
		t.Fatalf("%d sizes for %d items (%v)", len(sizes), len(items), err)
	}
	for i, it := range items {
		one, err := q.WorkflowOutputSize(ctx, []byte(it))
		if err != nil {
			t.Fatal(err)
		}
		if sizes[i] != one && (one >= 127 || sizes[i] != one-3) {
			t.Errorf("item %d: %d in the list, %d alone", i, sizes[i], one)
		}
	}
	if sizes[2] <= maxForEachItemBytes {
		t.Errorf("the 70000-character item measures %d, not over the cap", sizes[2])
	}
	if empty, err := q.WorkflowItemSizes(ctx, []byte("[]")); err != nil || len(empty) != 0 {
		t.Errorf("an empty list: %v (%v)", empty, err)
	}
}
