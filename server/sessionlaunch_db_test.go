package server

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// TestRestartKeepsTheLaunchLineOverPostgres (IMM-2438) runs the two queries
// a restart rebuilds the line from against the real schema: the sweep keeps
// a single-reply session that was queued with its message unsent (it
// had no pod) as interrupted and fails the ones it cannot resume, and the
// listing of sessions to resume is in the order their oldest queued
// message was accepted. It needs HUDDLE_TEST_DATABASE_URL.
// Kills: sweeping a queued single-reply session to failed leaves it out
// of the list (assertion); ordering the list by id (the old ORDER BY c.id)
// breaks the order assertion (seven rows, so by chance in 1 of 5040 runs).
func TestRestartKeepsTheLaunchLineOverPostgres(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := testDBPool(t)
	q := sqlc.New(pool)
	project, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id)
		VALUES ($1, 'launch-line', 'Line', 'u1', false, $2)`, project, db.DefaultOrganization()); err != nil {
		t.Fatalf("insert project: %v", err)
	}
	base := time.Now().Add(-time.Hour).Truncate(time.Microsecond)
	mk := func(status string, single bool, msgAt time.Duration, queued bool) pgtype.UUID {
		t.Helper()
		id, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := q.CreateSession(ctx, sqlc.CreateSessionParams{
			ID: id, ProjectID: project, CreatedBy: "u1", HarnessKind: LabHarnessClaude,
			ProviderName: "p", Model: "claude-test", Status: status, SingleReply: single,
		}); err != nil {
			t.Fatal(err)
		}
		if msgAt >= 0 {
			if _, err := pool.Exec(ctx, `INSERT INTO session_messages (session_id, n, prompt_id, prompt, sent_at, created_by, queued)
				VALUES ($1, 1, $2, 'work', $3, 'u1', $4)`, id, "conv-"+uuidString(id)+"-1", base.Add(msgAt), queued); err != nil {
				t.Fatal(err)
			}
		}
		return id
	}
	// Eight sessions accepted a minute apart (the order of their ids
	// is random), each swept to the status its row says.
	type spec struct {
		status string
		single bool
		want   string
	}
	specs := []spec{
		{SessionQueued, true, SessionInterrupted}, // waited for its pod: kept
		{SessionQueued, false, SessionInterrupted},
		{SessionRunning, false, SessionInterrupted},
		{SessionQueued, true, SessionInterrupted},
		{SessionQueued, false, SessionInterrupted},
		{SessionRunning, true, SessionFailed}, // may have had a pod: failed as before
		{SessionQueued, true, SessionInterrupted},
		{SessionRunning, false, SessionInterrupted},
	}
	var line []pgtype.UUID
	for i, sp := range specs {
		line = append(line, mk(sp.status, sp.single, time.Duration(i)*time.Minute, true))
	}
	// Single-reply and queued, but its message was taken in: it ran.
	ran := mk(SessionQueued, true, 11*time.Minute, false)
	// A child, queued with a message: its parent's run is gone.
	child := mk(SessionQueued, true, 12*time.Minute, true)
	parent := mk(SessionIdle, false, -1, false)
	if _, err := pool.Exec(ctx, `UPDATE sessions SET parent_session_id = $1, depth = 1 WHERE id = $2`, parent, child); err != nil {
		t.Fatal(err)
	}

	runner := newSessionRunner(q, nil)
	if err := runner.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	status := func(id pgtype.UUID) string {
		t.Helper()
		c, err := q.GetSession(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return c.Status
	}
	for i, id := range line {
		if got := status(id); got != specs[i].want {
			t.Errorf("session %d (%s, single-reply %v) is %s after the sweep, want %s", i, specs[i].status, specs[i].single, got, specs[i].want)
		}
	}
	for name, id := range map[string]pgtype.UUID{"single-reply that ran": ran, "child": child} {
		if got := status(id); got != SessionFailed {
			t.Errorf("%s is %s after the sweep, want failed", name, got)
		}
	}

	got, err := q.ListSessionsWithQueuedMessages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var want []pgtype.UUID
	for i, id := range line {
		if specs[i].want == SessionInterrupted {
			want = append(want, id)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("%d sessions listed, want %d: %v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("listed #%d is %s, want %s: the line is ordered by the oldest queued message, not by id", i, uuidString(got[i]), uuidString(want[i]))
		}
	}
}
