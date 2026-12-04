package db

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// TestSessionGoal (IMM-3057): set is an upsert that returns the goal to
// active with no evidence or reason, an outcome lands only on an active goal,
// clear keeps the objective, the CHECKs hold the API's lengths, and deleting
// the session deletes the goal.
func TestSessionGoal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	project := testUUID(t, "99999999-9999-4999-8999-999999999991")
	newProject(t, pool, project, "goalproj")
	id := testUUID(t, "22222222-2222-4222-8222-222222222291")
	createConversation(t, q, pool, id, project, "idle")

	if _, err := q.GetSessionGoal(ctx, id); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("goal before any set: %v, want no rows", err)
	}
	if _, err := q.ClearSessionGoal(ctx, sqlc.ClearSessionGoalParams{SessionID: id, UpdatedBy: "u1"}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("clear with no goal: %v, want no rows", err)
	}
	g, err := q.SetSessionGoal(ctx, sqlc.SetSessionGoalParams{SessionID: id, Objective: "ship it", Criteria: "tests green", UpdatedBy: "u1"})
	if err != nil || g.Status != "active" || g.Objective != "ship it" {
		t.Fatalf("set = %+v, %v", g, err)
	}
	// An outcome for another version of the goal finds no row.
	stale := g.UpdatedAt
	stale.Time = stale.Time.Add(-time.Second)
	if _, err := q.RecordSessionGoalOutcome(ctx, sqlc.RecordSessionGoalOutcomeParams{SessionID: id, Status: "met", Evidence: "x", UpdatedBy: "agent", ExpectedUpdatedAt: stale}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("outcome with a stale version: %v, want no rows", err)
	}
	met, err := q.RecordSessionGoalOutcome(ctx, sqlc.RecordSessionGoalOutcomeParams{SessionID: id, Status: "met", Evidence: "PR merged", UpdatedBy: "agent", ExpectedUpdatedAt: g.UpdatedAt})
	if err != nil || met.Status != "met" || met.Evidence != "PR merged" {
		t.Fatalf("outcome = %+v, %v", met, err)
	}
	// A second outcome finds no active goal.
	if _, err := q.RecordSessionGoalOutcome(ctx, sqlc.RecordSessionGoalOutcomeParams{SessionID: id, Status: "blocked", Reason: "x", UpdatedBy: "agent", ExpectedUpdatedAt: met.UpdatedAt}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("outcome on a met goal: %v, want no rows", err)
	}
	// An edit resets status, evidence and reason.
	g, err = q.SetSessionGoal(ctx, sqlc.SetSessionGoalParams{SessionID: id, Objective: "ship it v2", UpdatedBy: "u2"})
	if err != nil || g.Status != "active" || g.Evidence != "" || g.Reason != "" || g.Criteria != "" || g.UpdatedBy != "u2" {
		t.Fatalf("edit = %+v, %v", g, err)
	}
	cl, err := q.ClearSessionGoal(ctx, sqlc.ClearSessionGoalParams{SessionID: id, UpdatedBy: "u2"})
	if err != nil || cl.Status != "cleared" || cl.Objective != "ship it v2" {
		t.Fatalf("clear = %+v, %v", cl, err)
	}
	if _, err := q.RecordSessionGoalOutcome(ctx, sqlc.RecordSessionGoalOutcomeParams{SessionID: id, Status: "met", Evidence: "late", UpdatedBy: "agent", ExpectedUpdatedAt: cl.UpdatedAt}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("outcome on a cleared goal: %v, want no rows", err)
	}

	// The CHECKs.
	bad := []sqlc.SetSessionGoalParams{
		{SessionID: id, Objective: "", UpdatedBy: "u"},
		{SessionID: id, Objective: strings.Repeat("o", 301), UpdatedBy: "u"},
		{SessionID: id, Objective: "o", Criteria: strings.Repeat("c", 4001), UpdatedBy: "u"},
		{SessionID: id, Objective: "o", UpdatedBy: ""},
	}
	for i, p := range bad {
		if _, err := q.SetSessionGoal(ctx, p); err == nil {
			t.Errorf("bad set %d was accepted", i)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE session_goals SET status = 'bogus' WHERE session_id = $1`, id); err == nil {
		t.Error("a status outside the four was accepted")
	}
	if _, err := pool.Exec(ctx, `UPDATE session_goals SET evidence = repeat('e', 4001) WHERE session_id = $1`, id); err == nil {
		t.Error("evidence over 4000 characters was accepted")
	}
	if _, err := pool.Exec(ctx, `UPDATE session_goals SET reason = repeat('r', 4001) WHERE session_id = $1`, id); err == nil {
		t.Error("a reason over 4000 characters was accepted")
	}

	if _, err := pool.Exec(ctx, `DELETE FROM sessions WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := q.GetSessionGoal(ctx, id); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("goal after deleting the session: %v, want no rows (the cascade is gone)", err)
	}
}
