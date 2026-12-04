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

// TestSessionGoalProposal (IMM-3060): one pending proposal per session that a
// new one replaces, a decision that names a version other than the pending
// one finds no row and changes nothing, approve writes the goal as a set does
// and deletes the proposal in one statement, and the CHECKs hold the lengths.
func TestSessionGoalProposal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	project := testUUID(t, "99999999-9999-4999-8999-999999999992")
	newProject(t, pool, project, "goalpropproj")
	id := testUUID(t, "22222222-2222-4222-8222-222222222292")
	createConversation(t, q, pool, id, project, "idle")

	if _, err := q.GetSessionGoalProposal(ctx, id); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("proposal before any: %v, want no rows", err)
	}
	g, err := q.SetSessionGoal(ctx, sqlc.SetSessionGoalParams{SessionID: id, Objective: "ship", Criteria: "tests", UpdatedBy: "u1"})
	if err != nil {
		t.Fatal(err)
	}
	p1, err := q.SetSessionGoalProposal(ctx, sqlc.SetSessionGoalProposalParams{SessionID: id, Objective: "ship v2", Criteria: "more", Note: "why", ProposedBy: "agent"})
	if err != nil || p1.Objective != "ship v2" || p1.Note != "why" {
		t.Fatalf("propose = %+v, %v", p1, err)
	}
	// Proposing does not touch the goal.
	if cur, err := q.GetSessionGoal(ctx, id); err != nil || cur.Objective != "ship" || !cur.UpdatedAt.Time.Equal(g.UpdatedAt.Time) {
		t.Fatalf("goal after a proposal = %+v, %v", cur, err)
	}
	// A new proposal replaces the pending one, with a newer version.
	p2, err := q.SetSessionGoalProposal(ctx, sqlc.SetSessionGoalProposalParams{SessionID: id, Objective: "ship v3", ProposedBy: "agent"})
	if err != nil || p2.Objective != "ship v3" || p2.Note != "" || !p2.ProposedAt.Time.After(p1.ProposedAt.Time) {
		t.Fatalf("replace = %+v, %v", p2, err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM session_goal_proposals WHERE session_id = $1`, id).Scan(&n); err != nil || n != 1 {
		t.Fatalf("proposals held = %d, %v, want 1", n, err)
	}
	// The replaced version decides nothing.
	if _, err := q.ApproveSessionGoalProposal(ctx, sqlc.ApproveSessionGoalProposalParams{SessionID: id, ProposedAt: p1.ProposedAt, UpdatedBy: "u1"}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("approve of a replaced version: %v, want no rows", err)
	}
	if _, err := q.DeleteSessionGoalProposal(ctx, sqlc.DeleteSessionGoalProposalParams{SessionID: id, ProposedAt: p1.ProposedAt}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("reject of a replaced version: %v, want no rows", err)
	}
	if cur, err := q.GetSessionGoal(ctx, id); err != nil || cur.Objective != "ship" {
		t.Fatalf("goal after a refused approve = %+v, %v", cur, err)
	}
	if _, err := q.GetSessionGoalProposal(ctx, id); err != nil {
		t.Fatalf("a refused decision removed the proposal: %v", err)
	}
	// Approve over a met goal: active again, no evidence, a new version.
	if _, err := q.RecordSessionGoalOutcome(ctx, sqlc.RecordSessionGoalOutcomeParams{SessionID: id, Status: "met", Evidence: "done", UpdatedBy: "agent", ExpectedUpdatedAt: g.UpdatedAt}); err != nil {
		t.Fatal(err)
	}
	ap, err := q.ApproveSessionGoalProposal(ctx, sqlc.ApproveSessionGoalProposalParams{SessionID: id, ProposedAt: p2.ProposedAt, UpdatedBy: "u2"})
	if err != nil || ap.Objective != "ship v3" || ap.Criteria != "" || ap.Status != "active" || ap.Evidence != "" || ap.UpdatedBy != "u2" || !ap.UpdatedAt.Time.After(g.UpdatedAt.Time) {
		t.Fatalf("approve = %+v, %v", ap, err)
	}
	if _, err := q.GetSessionGoalProposal(ctx, id); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("proposal after approve: %v, want no rows", err)
	}
	// Approve with no goal row writes one.
	id2 := testUUID(t, "22222222-2222-4222-8222-222222222293")
	createConversation(t, q, pool, id2, project, "idle")
	p3, err := q.SetSessionGoalProposal(ctx, sqlc.SetSessionGoalProposalParams{SessionID: id2, Objective: "first goal", ProposedBy: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	if ap, err = q.ApproveSessionGoalProposal(ctx, sqlc.ApproveSessionGoalProposalParams{SessionID: id2, ProposedAt: p3.ProposedAt, UpdatedBy: "u2"}); err != nil || ap.Objective != "first goal" || ap.Status != "active" {
		t.Fatalf("approve with no goal = %+v, %v", ap, err)
	}
	// Reject deletes and returns it.
	p4, err := q.SetSessionGoalProposal(ctx, sqlc.SetSessionGoalProposalParams{SessionID: id2, Objective: "nope", ProposedBy: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	if d, err := q.DeleteSessionGoalProposal(ctx, sqlc.DeleteSessionGoalProposalParams{SessionID: id2, ProposedAt: p4.ProposedAt}); err != nil || d.Objective != "nope" {
		t.Fatalf("reject = %+v, %v", d, err)
	}
	if cur, err := q.GetSessionGoal(ctx, id2); err != nil || cur.Objective != "first goal" {
		t.Fatalf("goal after a reject = %+v, %v", cur, err)
	}

	// The CHECKs.
	bad := []sqlc.SetSessionGoalProposalParams{
		{SessionID: id, Objective: "", ProposedBy: "a"},
		{SessionID: id, Objective: strings.Repeat("o", 301), ProposedBy: "a"},
		{SessionID: id, Objective: "o", Criteria: strings.Repeat("c", 4001), ProposedBy: "a"},
		{SessionID: id, Objective: "o", Note: strings.Repeat("n", 1001), ProposedBy: "a"},
		{SessionID: id, Objective: "o", ProposedBy: ""},
	}
	for i, p := range bad {
		if _, err := q.SetSessionGoalProposal(ctx, p); err == nil {
			t.Errorf("bad proposal %d was accepted", i)
		}
	}
	if _, err := q.SetSessionGoalProposal(ctx, sqlc.SetSessionGoalProposalParams{SessionID: id, Objective: "last", ProposedBy: "a"}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM sessions WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := q.GetSessionGoalProposal(ctx, id); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("proposal after deleting the session: %v, want no rows (the cascade is gone)", err)
	}
}
