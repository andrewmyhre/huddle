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
			// Wait until the PATCH is blocked on a lock, so it started before
			// the step write committed.
			waitFor(t, d.ctx, func() (bool, error) {
				var n int
				err := d.pool.QueryRow(d.ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&n)
				return n > 0, err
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
