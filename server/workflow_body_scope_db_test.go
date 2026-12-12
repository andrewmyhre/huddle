package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Body template scope over Postgres (IMM-3221, ADR 0006 section 3.4): the item
// and the frozen outer scope in a body's prompts, workflow_run_steps.scope as
// stored, and a restart that reads it back. workflow_body_scope_test.go runs
// these and more in memory.

// dbHeads is the prompt text of each launch of the step, without what
// buildStepPrompt adds after it.
func (f *engineFix) dbHeads(step string) []string {
	f.fake.mu.Lock()
	defer f.fake.mu.Unlock()
	var out []string
	for _, l := range f.fake.launches {
		if strings.HasSuffix(l.Title, ": "+step) {
			head, _, _ := strings.Cut(l.Prompt, "\n\n")
			out = append(out, head)
		}
	}
	return out
}

func TestBodyScopeOverPostgres(t *testing.T) {
	t.Parallel()
	f := newEngineFix(t, func(l StepLaunch) StepResult {
		if strings.HasSuffix(l.Title, "Split") {
			b, _ := json.Marshal(map[string]any{"answer": "Ok", "output": map[string]any{"title": "T", "ids": []string{"a", "b"}}})
			return StepResult{Succeeded: true, Output: b}
		}
		if strings.HasSuffix(l.Title, "B1") {
			return StepResult{Succeeded: true, Output: []byte(`{"answer":"Ok","output":{"list":["x"]}}`)}
		}
		return answerWith("Ok")
	})
	top := wf(flowSpec{names: []string{"Split", "Each"}, links: []string{"Split:*>Each"}, inputs: []WorkflowDeclaredInput{{Name: "item", Label: "Item"}}})
	withBody(&top, "Each", wf(flowSpec{names: []string{"B1", "Inner"}, links: []string{"B1:*>Inner"},
		prompts: map[string]string{"B1": "{{item}} #{{item_index}} of {{steps.split.output.title}}"}}), "steps.split.output.ids", 1)
	// Inner runs over B1's list: a nested body inherits the scope.
	body := top.Steps[1].Body
	inner := WorkflowRunSnapshot{Steps: body.Steps, Links: body.Links}
	withBody(&inner, "Inner", wf(flowSpec{names: []string{"Leaf"}, prompts: map[string]string{"Leaf": "leaf {{item}} {{steps.split.output.title}} {{steps.b1.answer}}"}}), "steps.b1.output.list", 1)
	body.Steps = inner.Steps
	id := f.insertRun(top, map[string]string{"item": "INPUT"}, RunPending)
	f.run(id)
	okRun(t, f.get(id), RunFinished)
	eq(t, f.dbHeads("B1"), []string{"a #0 of T", "b #1 of T"})
	eq(t, f.dbHeads("Leaf"), []string{"leaf x T Ok", "leaf x T Ok"})
	var scope string
	if err := f.pool.QueryRow(f.ctx, `SELECT scope::text FROM workflow_run_steps WHERE run_id = $1 AND step_name = 'Each'`, id).Scan(&scope); err != nil {
		t.Fatal(err)
	}
	var sc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(scope), &sc); err != nil || len(sc) != 1 || !strings.Contains(string(sc["split"]), `"title": "T"`) {
		t.Fatalf("scope = %s (%v)", scope, err)
	}
	// Each item's Inner froze split (inherited) and b1 (its body's own step).
	rows, err := f.pool.Query(f.ctx, `SELECT s.scope::text FROM workflow_run_steps s JOIN workflow_runs r ON r.id = s.run_id
		WHERE r.parent_run_id = $1 AND s.step_name = 'Inner' ORDER BY r.item_index`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(s, `"split"`) || !strings.Contains(s, `"b1"`) {
			t.Errorf("inner scope = %s", s)
		}
		n++
	}
	if n != 2 {
		t.Fatalf("%d inner executions, want 2", n)
	}
	// Other executions store no scope.
	var withScope int
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM workflow_run_steps WHERE run_id = $1 AND scope IS NOT NULL`, id).Scan(&withScope); err != nil || withScope != 1 {
		t.Fatalf("%d top executions with a scope, want 1: %v", withScope, err)
	}
}

// After a restart the items read the scope the for-each stored, not one worked
// out again from Split's row.
func TestBodyScopeRestartOverPostgres(t *testing.T) {
	t.Parallel()
	f := newEngineFix(t, dbIDs())
	top := wf(flowSpec{names: []string{"Split", "Each"}, links: []string{"Split:*>Each"}})
	withBody(&top, "Each", wf(flowSpec{names: []string{"B"}, prompts: map[string]string{"B": "{{item}} of {{steps.split.output.title}}"}}), "steps.split.output.ids", 1)
	id := f.insertRun(top, nil, RunRunning)
	split, _ := newUUID()
	if _, err := f.q.InsertWorkflowRunStep(f.ctx, sqlc.InsertWorkflowRunStepParams{ID: split, RunID: id, Seq: 0, StepID: stepUUID(top.Steps[0].ID), StepName: "Split", StepKind: kindPrompt}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.q.FinishWorkflowRunStep(f.ctx, sqlc.FinishWorkflowRunStepParams{ID: split, Status: RunFinished, Answer: anyAnswer, Output: []byte(`{"answer":"Ok","output":{"title":"LIVE","ids":["i0","i1"]}}`)}); err != nil {
		t.Fatal(err)
	}
	each, _ := newUUID()
	if _, err := f.q.InsertWorkflowRunStep(f.ctx, sqlc.InsertWorkflowRunStepParams{ID: each, RunID: id, Seq: 1, StepID: stepUUID(top.Steps[1].ID), StepName: "Each", StepKind: kindForEach,
		Scope: []byte(`{"split":{"answer":"Ok","output":{"title":"FROZEN"}}}`)}); err != nil {
		t.Fatal(err)
	}
	f.eng.base = nil
	if err := f.eng.Begin(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.wait(id)
	okRun(t, f.get(id), RunFinished)
	eq(t, f.dbHeads("B"), []string{"i0 of FROZEN", "i1 of FROZEN"})
}

// The scope column refuses more than 256 KiB, the cap freezeScope checks first.
func TestBodyScopeCapCheckOverPostgres(t *testing.T) {
	t.Parallel()
	f := newEngineFix(t, dbIDs())
	id := f.insertRun(bodyFlow(1), nil, RunPending)
	big, _ := json.Marshal(map[string]string{"s": strings.Repeat("x", maxFrozenScope)})
	var size int32
	if err := f.pool.QueryRow(f.ctx, `SELECT pg_column_size($1::jsonb)`, big).Scan(&size); err != nil || size <= maxFrozenScope {
		t.Fatalf("size %d: %v", size, err)
	}
	if _, err := f.pool.Exec(f.ctx, `INSERT INTO workflow_run_steps (id, run_id, seq, step_id, step_name, scope) VALUES (gen_random_uuid(), $1, 0, gen_random_uuid(), 'x', $2::jsonb)`, id, big); sqlState(err) != "23514" {
		t.Errorf("a scope over the cap: %v, want a check violation", err)
	}
}
