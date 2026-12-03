package db

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// IMM-2786: CancelQueuedSessionMessage is fenced against ResumeSession's
// claim like PrioritizeSessionMessage, so of a cancel and a resume racing on
// the same idle session (two servers) exactly one view wins. The waits are
// seen in pg_stat_activity (waitOnLock), not inferred from a sleep.

func cancelFenceSetup(t *testing.T, id, project string) (pgtype.UUID, *sqlc.Queries, func(ctx context.Context) []sqlc.SessionMessage, func(q *sqlc.Queries, n int32) (int64, error), *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	projectID := testUUID(t, project)
	newProject(t, pool, projectID, "test")
	conv := testUUID(t, id)
	createConversation(t, q, pool, conv, projectID, "idle")
	sent := pgtype.Timestamptz{Time: time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC), Valid: true}
	if _, err := q.InsertSessionMessage(ctx, sqlc.InsertSessionMessageParams{
		SessionID: conv, Generation: 1, N: 1, PromptID: fmt.Sprintf("conv-f-%d", 1), Prompt: "x", SentAt: sent,
	}); err != nil {
		t.Fatal(err)
	}
	list := func(ctx context.Context) []sqlc.SessionMessage {
		ms, err := q.ListSessionMessages(ctx, conv)
		if err != nil {
			t.Fatal(err)
		}
		return ms
	}
	cancel := func(q *sqlc.Queries, n int32) (int64, error) {
		return q.CancelQueuedSessionMessage(ctx, sqlc.CancelQueuedSessionMessageParams{
			SessionID: conv, N: n, CompletedAt: sent, Error: "cancelled before it was sent",
		})
	}
	return conv, q, list, cancel, pool
}

// A cancel that arrives while the resume's claim is uncommitted waits on the
// row lock, re-reads the session as running and changes nothing: the resume
// sends the message.
func TestCancelQueuedWaitsForAClaimAndLosesToIt(t *testing.T) {
	t.Parallel()
	conv, _, list, cancel, pool := cancelFenceSetup(t, "33333333-3333-4333-8333-3333333333a1", "99999999-9999-4999-8999-9999999999a1")
	n, err := staleWriteRacesClaim(t, pool, conv, func(q *sqlc.Queries) (int64, error) { return cancel(q, 1) })
	if err != nil || n != 0 {
		t.Fatalf("cancel after the claim committed = %d rows, %v; want 0", n, err)
	}
	m := list(context.Background())[0]
	if !m.Queued || m.CompletedAt.Valid || m.Failure != "" {
		t.Errorf("message after the lost cancel = queued %v completed %v failure %q, want untouched and queued", m.Queued, m.CompletedAt.Valid, m.Failure)
	}
}

// The reverse order: the cancel's transaction is open, the resume's claim
// waits on the session row the cancel share-locked, and when the cancel
// commits the claim succeeds on a message that is already settled, so the
// resume has nothing queued to send for it.
func TestResumeClaimWaitsForACancelAndWinsAfterIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conv, _, list, cancel, pool := cancelFenceSetup(t, "33333333-3333-4333-8333-3333333333a2", "99999999-9999-4999-8999-9999999999a2")
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if n, err := cancel(sqlc.New(pool).WithTx(tx), 1); err != nil || n != 1 {
		t.Fatalf("cancel = %d rows, %v; want 1", n, err)
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	var pid uint32
	if err := conn.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	var (
		claimed sqlc.Session
		cerr    error
	)
	done := make(chan struct{})
	go func() {
		defer close(done)
		claimed, cerr = sqlc.New(conn).ResumeSession(ctx, conv)
	}()
	waitOnLock(t, pool, pid, done)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the claim never finished after the cancel committed")
	}
	if cerr != nil || claimed.Generation != 2 || claimed.Status != "running" {
		t.Errorf("claim = generation %d status %q, %v; want generation 2, running", claimed.Generation, claimed.Status, cerr)
	}
	m := list(ctx)[0]
	if m.Queued || !m.CompletedAt.Valid || m.Failure != "cancelled" {
		t.Errorf("message = queued %v completed %v failure %q, want settled as cancelled", m.Queued, m.CompletedAt.Valid, m.Failure)
	}
}
