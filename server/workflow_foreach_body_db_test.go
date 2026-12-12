package server

import (
	"strings"
	"sync/atomic"
	"testing"
)

// For-each bodies over Postgres (IMM-3220, ADR 0006 section 3.3): the item
// column, the child's name and snapshot, D7 and the run read's item labels.
// workflow_foreach_body_test.go runs the same scenarios in memory.

func TestForEachBodyOverPostgres(t *testing.T) {
	t.Parallel()
	f := newEngineFix(t, dbIDs("a", "b", "c"))
	top := bodyFlow(2)
	id := f.insertRun(top, map[string]string{"repo": "huddle"}, RunPending)
	f.run(id)
	okRun(t, f.get(id), RunFinished)
	eq(t, f.trail(id), []string{"Split:finished:Any", "Each:finished:Any", "After:finished:Any"})
	rows, err := f.pool.Query(f.ctx, `SELECT item_index, item::text, workflow_name, status, depth, inputs->>'repo', snapshot->'steps'->0->>'name'
		FROM workflow_runs WHERE parent_run_id = $1 ORDER BY item_index`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var idx, depth int
		var item, name, status, repo, first string
		if err := rows.Scan(&idx, &item, &name, &status, &depth, &repo, &first); err != nil {
			t.Fatal(err)
		}
		if name != "flow › Each" || status != RunFinished || depth != 1 || repo != "huddle" || first != "B1" {
			t.Errorf("item %d: %s %s depth %d repo %q first step %q", idx, name, status, depth, repo, first)
		}
		got = append(got, item)
	}
	eq(t, got, []string{`"a"`, `"b"`, `"c"`})
	// The run read labels each child with its item.
	r, err := pgWorkflowRunStore{pool: f.pool, Queries: f.q}.Get(f.ctx, f.project, id)
	if err != nil {
		t.Fatal(err)
	}
	d := runDetailOut(r)
	if len(d.Children) != 3 {
		t.Fatalf("%d children in the read", len(d.Children))
	}
	labels := map[int]string{}
	for _, c := range d.Children {
		if c.Item == nil {
			t.Fatalf("child %d has no item", c.ItemIndex)
		}
		labels[c.ItemIndex] = *c.Item
	}
	if labels[0] != "a" || labels[1] != "b" || labels[2] != "c" {
		t.Errorf("item labels = %v", labels)
	}
}

func TestForEachBodyFailureOverPostgres(t *testing.T) {
	t.Parallel()
	var b2 atomic.Int32
	script := dbIDs("a", "b", "c", "d")
	f := newEngineFix(t, func(l StepLaunch) StepResult {
		if strings.HasSuffix(l.Title, "B2") && b2.Add(1) == 2 {
			return StepResult{Error: "boom"}
		}
		return script(l)
	})
	id := f.insertRun(bodyFlow(1), nil, RunPending)
	f.run(id)
	r := f.get(id)
	okRun(t, r, RunFailed)
	if !strings.Contains(r.Error, "boom") || !strings.Contains(r.Error, "2 later item(s) were skipped") {
		t.Fatalf("error %q", r.Error)
	}
	eq(t, f.trail(id), []string{"Split:finished:Any", "Each:failed:"})
	var n int
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM workflow_runs WHERE parent_run_id = $1 AND item IS NOT NULL`, id).Scan(&n); err != nil || n != 2 {
		t.Fatalf("%d children with an item, want 2: %v", n, err)
	}
}

// Only a child run may hold an item, and a scope must be a small object.
func TestBodyRunColumnsChecksOverPostgres(t *testing.T) {
	t.Parallel()
	f := newEngineFix(t, dbIDs())
	id := f.insertRun(bodyFlow(1), nil, RunPending)
	if _, err := f.pool.Exec(f.ctx, `UPDATE workflow_runs SET item = '"x"' WHERE id = $1`, id); sqlState(err) != "23514" {
		t.Errorf("an item on a top run: %v, want a check violation", err)
	}
	if _, err := f.pool.Exec(f.ctx, `INSERT INTO workflow_run_steps (id, run_id, seq, step_id, step_name, scope) VALUES (gen_random_uuid(), $1, 0, gen_random_uuid(), 'x', '[]')`, id); sqlState(err) != "23514" {
		t.Errorf("a scope that is not an object: %v, want a check violation", err)
	}
}
