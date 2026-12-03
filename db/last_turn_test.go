package db

import (
	"context"
	"testing"
	"time"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// TestListActivityLastTurn (IMM-2867): the listing's last_turn columns read
// the latest completed, non-queued turn of an idle session (highest n), a
// message cancelled before it was sent or still open is not a turn, and a
// session that is not idle carries none. ListActivity and ListOpenActivity
// agree, ListRunningActivity never has one, and LastEndedSessionTurn (the
// session read's query) answers the same turn.
func TestListActivityLastTurn(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	ctx := context.Background()
	msg := func(id pgtype.UUID, n int, turn string, completed, queued bool, success any, failure, errText string) {
		t.Helper()
		var done any
		if completed {
			done = f.t0.Add(time.Minute)
		}
		if _, err := f.pool.Exec(ctx,
			`INSERT INTO session_messages (session_id, n, prompt_id, prompt, sent_at, turn_id, completed_at, success, failure, error, queued)
			 VALUES ($1, $2, $3, 'hi', $4, $5, $6, $7, $8, $9, $10)`,
			id, n, "p"+turn+string(rune('a'+n)), f.t0, turn, done, success, failure, errText, queued); err != nil {
			t.Fatalf("insert message: %v", err)
		}
	}
	failed := f.add(t, 1, f.pa1, "idle", "m", 1)
	msg(failed, 1, "t1", true, false, true, "", "")
	msg(failed, 2, "t2", true, false, false, "", "Prompt is too long")
	cleared := f.add(t, 2, f.pa1, "idle", "m", 2)
	msg(cleared, 1, "t1", true, false, false, "", "boom")
	msg(cleared, 2, "t2", true, false, true, "", "")
	stopped := f.add(t, 3, f.pa1, "idle", "m", 3)
	msg(stopped, 1, "t1", true, false, false, "stopped", "stopped")
	cancelled := f.add(t, 4, f.pa1, "idle", "m", 4)
	msg(cancelled, 1, "t1", true, false, false, "cancelled", "cancelled")
	cut := f.add(t, 5, f.pa1, "idle", "m", 5)
	msg(cut, 1, "t1", true, false, false, "turn_interrupted", "cut")
	// Later rows that are not turns: a queued message, one cancelled before
	// it was sent (no turn id), and one whose turn is still open.
	notTurns := f.add(t, 6, f.pa1, "idle", "m", 6)
	msg(notTurns, 1, "t1", true, false, false, "", "boom")
	msg(notTurns, 2, "", false, true, nil, "", "")
	msg(notTurns, 3, "", true, false, false, "cancelled", "cancelled before it was sent")
	msg(notTurns, 4, "t4", false, false, nil, "", "")
	fresh := f.add(t, 7, f.pa1, "idle", "m", 7)
	failedStatus := f.add(t, 8, f.pa1, "failed", "m", 8)
	msg(failedStatus, 1, "t1", true, false, false, "", "boom")
	running := f.add(t, 9, f.pa1, "running", "m", 9)
	msg(running, 1, "t1", true, false, false, "", "boom")

	type want struct {
		failed bool
		errTxt string
	}
	wants := map[pgtype.UUID]want{
		failed: {true, "Prompt is too long"}, cleared: {}, stopped: {}, cancelled: {}, cut: {},
		notTurns: {true, "boom"}, fresh: {}, failedStatus: {}, running: {},
	}
	// The same rule the server applies to the columns: ended, and not
	// successful, and not a person's stop.
	failedOf := func(ended bool, ok pgtype.Bool, failure string) bool {
		return ended && !(ok.Valid && ok.Bool) && failure != "stopped" && failure != "cancelled" && failure != "turn_interrupted"
	}
	check := func(label string, id pgtype.UUID, ended bool, ok pgtype.Bool, failure, errText string) {
		t.Helper()
		w, known := wants[id]
		if !known {
			return
		}
		got := failedOf(ended, ok, failure)
		if got != w.failed || (got && errText != w.errTxt) {
			t.Errorf("%s: %v failed = %v error %q, want %v and %q", label, id.Bytes[15], got, errText, w.failed, w.errTxt)
		}
	}
	rows, err := f.q.ListActivity(ctx, sqlc.ListActivityParams{Statuses: activityStatuses, AllProjects: true, RowLimit: 100, Viewer: "u1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatal("ListActivity listed nothing")
	}
	for _, r := range rows {
		check("ListActivity", r.ID, r.LastTurnEnded, r.LastTurnSuccess, r.LastTurnFailure, r.LastTurnError)
	}
	// The project page's listing carries the same columns.
	byProject, err := f.q.ListSessionsByProject(ctx, sqlc.ListSessionsByProjectParams{ProjectID: f.pa1, RowLimit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(byProject) == 0 {
		t.Fatal("ListSessionsByProject listed nothing")
	}
	for _, r := range byProject {
		check("ListSessionsByProject", r.ID, r.LastTurnEnded, r.LastTurnSuccess, r.LastTurnFailure, r.LastTurnError)
	}
	none := []pgtype.UUID{}
	open, err := f.q.ListOpenActivity(ctx, sqlc.ListOpenActivityParams{Viewer: "u1", AllProjects: true, ReadableOrganizationIds: none, ReadableProjectIds: none, RowLimit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(open) == 0 {
		t.Fatal("ListOpenActivity listed nothing")
	}
	for _, r := range open {
		check("ListOpenActivity", r.ID, r.LastTurnEnded, r.LastTurnSuccess, r.LastTurnFailure, r.LastTurnError)
	}
	run, err := f.q.ListRunningActivity(ctx, sqlc.ListRunningActivityParams{Viewer: "u1", AllProjects: true, ReadableOrganizationIds: none, ReadableProjectIds: none, RowLimit: 100})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range run {
		if r.LastTurnEnded {
			t.Errorf("ListRunningActivity: running session %v has a last turn", r.ID.Bytes[15])
		}
	}
	// The read's query: the same turn, and no row for a session with none.
	for id := range wants {
		if id == failedStatus || id == running {
			continue
		}
		row, err := f.q.LastEndedSessionTurn(ctx, id)
		if id == fresh {
			if err != pgx.ErrNoRows {
				t.Errorf("LastEndedSessionTurn of a session with no turn = %v, want ErrNoRows", err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("LastEndedSessionTurn: %v", err)
		}
		check("LastEndedSessionTurn", id, true, row.Success, row.Failure, row.Error)
	}
}
