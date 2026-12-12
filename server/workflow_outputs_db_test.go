package server

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The workflow outputs PATCH checks its sources under the workflow's row lock
// (IMM-3249). A step delete or rename holds that lock, uncommitted, while the
// PATCH naming the step starts: the PATCH waits for the lock, then reads the
// steps the other write committed and refuses the gone source, rather than
// checking the old steps and storing a dangling one. Postgres only.
func TestWorkflowOutputsPatchWaitsForAStepWrite(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]string{
		"delete": `DELETE FROM workflow_steps WHERE id = $1`,
		"rename": `UPDATE workflow_steps SET name = 'Renamed' WHERE id = $1`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newStepDB(t, "wfo-lock-"+name)
			wfAPI := NewWorkflowAPI(d.pool, nil)
			st, err := d.add("Plan", "Yes", "No")
			if err != nil {
				t.Fatal(err)
			}
			tx, err := d.pool.Begin(d.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(d.ctx) //nolint:errcheck
			var holder int
			if err := tx.QueryRow(d.ctx, `SELECT pg_backend_pid()`).Scan(&holder); err != nil {
				t.Fatal(err)
			}
			if _, err := sqlc.New(tx).LockWorkflowForUpdate(d.ctx, sqlc.LockWorkflowForUpdateParams{WorkflowID: d.flow, OrganizationID: d.org}); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(d.ctx, change, st.ID); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				in := &PatchWorkflowInput{OrgID: uuidString(d.org), WorkflowID: uuidString(d.flow)}
				in.Body.Outputs.Sent, in.Body.Outputs.Value = true, []WorkflowDeclaredOutputIn{{Name: "verdict", Label: "Verdict", From: "steps.plan.answer"}}
				_, err := wfAPI.Patch(d.ctx, in)
				done <- err
			}()
			// Wait until a backend is blocked by this test's own transaction
			// (not any lock wait in the shared database, IMM-3253), so the
			// PATCH started before the step write committed.
			waitFor(t, d.ctx, func() (bool, error) {
				var n int
				err := d.pool.QueryRow(d.ctx, `SELECT count(*) FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))`, holder).Scan(&n)
				return n >= 1, err
			})
			if err := tx.Commit(d.ctx); err != nil {
				t.Fatal(err)
			}
			err = <-done
			var se interface{ GetStatus() int }
			if !errors.As(err, &se) || se.GetStatus() != http.StatusUnprocessableEntity {
				t.Fatalf("PATCH after a concurrent step %s: %v, want a 422", name, err)
			}
			w, err := d.q.GetWorkflow(d.ctx, sqlc.GetWorkflowParams{ID: d.flow, OrganizationID: d.org})
			if err != nil {
				t.Fatal(err)
			}
			if outs := outputsOf(w.Outputs); len(outs) != 0 {
				t.Fatalf("stored outputs %+v, want none", outs)
			}
		})
	}
}

// waitFor polls blocked until it is true, for at most 10 seconds.
func waitFor(t *testing.T, ctx context.Context, blocked func() (bool, error)) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		ok, err := blocked()
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	t.Fatal("the PATCH never waited on the workflow's lock")
}

// Two PATCHes that send different fields must both survive (IMM-3253): each
// reads the fields it did not send under the workflow's row lock, so neither
// writes back a stale copy. The first PATCH's change is held behind the lock
// until the second has started.
func TestWorkflowPatchKeepsConcurrentNameAndDescription(t *testing.T) {
	t.Parallel()
	d := newStepDB(t, "wf-patch-fields")
	wfAPI := NewWorkflowAPI(d.pool, nil)
	tx, err := d.pool.Begin(d.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(d.ctx) //nolint:errcheck
	var holder int
	if err := tx.QueryRow(d.ctx, `SELECT pg_backend_pid()`).Scan(&holder); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlc.New(tx).LockWorkflowForUpdate(d.ctx, sqlc.LockWorkflowForUpdateParams{WorkflowID: d.flow, OrganizationID: d.org}); err != nil {
		t.Fatal(err)
	}
	// Both PATCHes start while the lock is held, so both would have read the
	// old row before it under the earlier code.
	done := make(chan error, 2)
	go func() {
		in := &PatchWorkflowInput{OrgID: uuidString(d.org), WorkflowID: uuidString(d.flow)}
		in.Body.Name.Sent, in.Body.Name.Value = true, "Renamed"
		_, err := wfAPI.Patch(d.ctx, in)
		done <- err
	}()
	go func() {
		in := &PatchWorkflowInput{OrgID: uuidString(d.org), WorkflowID: uuidString(d.flow)}
		in.Body.Description.Sent, in.Body.Description.Value = true, "Described"
		_, err := wfAPI.Patch(d.ctx, in)
		done <- err
	}()
	waitFor(t, d.ctx, func() (bool, error) {
		var n int
		err := d.pool.QueryRow(d.ctx, `WITH RECURSIVE waiting(pid) AS (
			SELECT pid FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))
			UNION
			SELECT a.pid FROM pg_stat_activity a, waiting w WHERE w.pid = ANY(pg_blocking_pids(a.pid))
		) SELECT count(*) FROM waiting`, holder).Scan(&n)
		// The second PATCH queues behind the first, not behind the holder.
		return n >= 2, err
	})
	if err := tx.Commit(d.ctx); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	w, err := d.q.GetWorkflow(d.ctx, sqlc.GetWorkflowParams{ID: d.flow, OrganizationID: d.org})
	if err != nil {
		t.Fatal(err)
	}
	if w.Name != "Renamed" || w.Description != "Described" {
		t.Fatalf("after two concurrent PATCHes: name %q, description %q, want both changes", w.Name, w.Description)
	}
}
