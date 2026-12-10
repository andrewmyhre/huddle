package server

import (
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// For-each over Postgres (IMM-3167, ADR 0005): the child runs' unique
// (execution, item) and tree cap in the insert, and the engine's rebuild from
// rows. workflow_foreach_test.go runs the same scenarios in memory.

func dbIDs(ids ...string) func(StepLaunch) StepResult {
	return func(l StepLaunch) StepResult {
		if strings.HasSuffix(l.Title, "Split") {
			b, _ := json.Marshal(map[string]any{"answer": "Ok", "output": map[string]any{"ids": ids}})
			return StepResult{Succeeded: true, Output: b}
		}
		return answerWith("Ok")
	}
}

func TestForEachOverPostgres(t *testing.T) {
	t.Parallel()
	f := newEngineFix(t, dbIDs("a", "b", "c"))
	top, _ := forEachFlow(1)
	id := f.insertRun(top, nil, RunPending)
	f.run(id)
	okRun(t, f.get(id), RunFinished)
	eq(t, f.trail(id), []string{"Split:finished:Any", "Each:finished:Any", "After:finished:Any"})
	var n, finished int
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*), count(*) FILTER (WHERE status = 'finished') FROM workflow_runs WHERE parent_run_id = $1`, id).Scan(&n, &finished); err != nil || n != 3 || finished != 3 {
		t.Fatalf("%d children, %d finished: %v", n, finished, err)
	}
	var idx []int
	rows, err := f.pool.Query(f.ctx, `SELECT item_index FROM workflow_runs WHERE parent_run_id = $1 ORDER BY created_at, item_index`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var i int
		if err := rows.Scan(&i); err != nil {
			t.Fatal(err)
		}
		idx = append(idx, i)
	}
	if len(idx) != 3 || idx[0] != 0 || idx[1] != 1 || idx[2] != 2 {
		t.Fatalf("item indexes in creation order = %v", idx)
	}
}

func TestForEachFailureOverPostgres(t *testing.T) {
	t.Parallel()
	var w atomic.Int32
	script := dbIDs("a", "b", "c", "d")
	f := newEngineFix(t, func(l StepLaunch) StepResult {
		if strings.HasSuffix(l.Title, "W") && w.Add(1) == 2 {
			return StepResult{Error: "boom"}
		}
		return script(l)
	})
	top, _ := forEachFlow(1)
	id := f.insertRun(top, nil, RunPending)
	f.run(id)
	r := f.get(id)
	okRun(t, r, RunFailed)
	if !strings.Contains(r.Error, "boom") || !strings.Contains(r.Error, "2 later item(s) were skipped") {
		t.Fatalf("error %q", r.Error)
	}
	eq(t, f.trail(id), []string{"Split:finished:Any", "Each:failed:"})
	var n int
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM workflow_runs WHERE parent_run_id = $1`, id).Scan(&n); err != nil || n != 2 {
		t.Fatalf("%d children, want 2: %v", n, err)
	}
}

func TestForEachConcurrencyOverPostgres(t *testing.T) {
	t.Parallel()
	var cur, peak atomic.Int32
	script := dbIDs("a", "b", "c", "d", "e", "f")
	f := newEngineFix(t, func(l StepLaunch) StepResult {
		if strings.HasSuffix(l.Title, "W") {
			n := cur.Add(1)
			for {
				p := peak.Load()
				if n <= p || peak.CompareAndSwap(p, n) {
					break
				}
			}
			time.Sleep(30 * time.Millisecond)
			cur.Add(-1)
		}
		return script(l)
	})
	top, _ := forEachFlow(3)
	id := f.insertRun(top, nil, RunPending)
	f.run(id)
	okRun(t, f.get(id), RunFinished)
	if p := peak.Load(); p > 3 || p < 2 {
		t.Fatalf("peak %d children at once, want 2 or 3", p)
	}
}
