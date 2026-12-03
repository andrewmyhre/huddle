package db

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// oneEvent is a one-event batch at seq for conv.
func oneEvent(conv pgtype.UUID, seq int64) []sqlc.SessionEvent {
	return []sqlc.SessionEvent{{
		SessionID: conv, Seq: seq, Kind: "message", Event: []byte(`{}`),
		ReceivedAt: pgtype.Timestamptz{Time: time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC), Valid: true},
	}}
}

// TestConversationGenerationFence (IMM-2129): a new conversation is at
// generation 1, a claim and a sweep each take the next one, and every write
// of a run launched under an earlier generation is refused without
// touching anything: its status (no rows), its message insert and
// completion and its events (0 rows). The current generation's writes go
// through, so the new run's events take the seqs the stale run tried.
func TestConversationGenerationFence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)

	projectID := testUUID(t, "99999999-9999-4999-8999-999999999999")
	newProject(t, pool, projectID, "test")
	conv := testUUID(t, "22222222-2222-4222-8222-222222222222")
	created, err := q.CreateSession(ctx, sqlc.CreateSessionParams{
		ID: conv, ProjectID: projectID, CreatedBy: "u1", HarnessKind: "h", ProviderName: "p", Model: "m", Status: "running",
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.Generation != 1 {
		t.Fatalf("new conversation generation = %d, want 1", created.Generation)
	}
	sent := pgtype.Timestamptz{Time: time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC), Valid: true}
	if n, err := q.InsertSessionMessage(ctx, sqlc.InsertSessionMessageParams{
		SessionID: conv, Generation: 1, N: 1, PromptID: "conv-x-1", Prompt: "one", SentAt: sent,
	}); err != nil || n != 1 {
		t.Fatalf("message 1 at generation 1 = %d, %v; want 1 row", n, err)
	}
	if n, err := q.AppendSessionEvents(ctx, appendParams(conv, 1, oneEvent(conv, 1))); err != nil || n != 1 {
		t.Fatalf("event 1 at generation 1 = %d, %v; want 1 row", n, err)
	}
	if _, err := q.SetSessionStatus(ctx, sqlc.SetSessionStatusParams{ID: conv, Generation: 1, Status: "idle", Summary: []byte(`{"prompts":1}`)}); err != nil {
		t.Fatalf("idle at generation 1: %v", err)
	}

	// Another launch claims it: generation 2.
	claimed, err := q.ResumeSession(ctx, conv)
	if err != nil || claimed.Generation != 2 || claimed.Status != "running" {
		t.Fatalf("claim = gen %d status %q, %v; want gen 2 running", claimed.Generation, claimed.Status, err)
	}

	// The superseded run (generation 1) writes nothing.
	if _, err := q.SetSessionStatus(ctx, sqlc.SetSessionStatusParams{ID: conv, Generation: 1, Status: "failed", Summary: []byte(`{"prompts":9}`)}); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("stale status write = %v, want no rows", err)
	}
	if n, err := q.AppendSessionEvents(ctx, appendParams(conv, 1, oneEvent(conv, 2))); err != nil || n != 0 {
		t.Errorf("stale event = %d, %v; want 0 rows", n, err)
	}
	if n, err := q.InsertSessionMessage(ctx, sqlc.InsertSessionMessageParams{
		SessionID: conv, Generation: 1, N: 2, PromptID: "conv-x-2", Prompt: "stale", SentAt: sent,
	}); err != nil || n != 0 {
		t.Errorf("stale message insert = %d, %v; want 0 rows", n, err)
	}
	if n, err := q.CompleteSessionMessage(ctx, sqlc.CompleteSessionMessageParams{
		SessionID: conv, Generation: 1, N: 1, TurnID: "stale-turn", CompletedAt: sent, Success: pgtype.Bool{Bool: false, Valid: true},
	}); err != nil || n != 0 {
		t.Errorf("stale completion = %d, %v; want 0 rows", n, err)
	}
	row, err := q.GetSession(ctx, conv)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != "running" || row.Generation != 2 || string(row.Summary) != `{"prompts": 1}` {
		t.Errorf("row after the stale writes = status %q gen %d summary %s; want the claim's running, gen 2, the stored summary", row.Status, row.Generation, row.Summary)
	}
	ms, err := q.ListSessionMessages(ctx, conv)
	if err != nil || len(ms) != 1 || ms[0].TurnID != "" {
		t.Errorf("messages after the stale writes = %+v, %v; want message 1 alone, uncompleted", ms, err)
	}
	if last, err := q.LastSessionEventSeq(ctx, conv); err != nil || last != 1 {
		t.Errorf("last seq after the stale event = %d, %v; want 1", last, err)
	}

	// The current run (generation 2) takes seq 2 without a key conflict.
	if n, err := q.AppendSessionEvents(ctx, appendParams(conv, 2, oneEvent(conv, 2))); err != nil || n != 1 {
		t.Errorf("event 2 at generation 2 = %d, %v; want 1 row", n, err)
	}
	if _, err := q.SetSessionStatus(ctx, sqlc.SetSessionStatusParams{ID: conv, Generation: 2, Status: "running"}); err != nil {
		t.Errorf("status at generation 2: %v", err)
	}

	// A sweep takes the next generation too, so the run it swept can no
	// longer overwrite interrupted.
	if n, err := q.MarkRunningSessionsInterrupted(ctx); err != nil || n != 1 {
		t.Fatalf("sweep = %d, %v; want 1", n, err)
	}
	if _, err := q.SetSessionStatus(ctx, sqlc.SetSessionStatusParams{ID: conv, Generation: 2, Status: "failed"}); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("status write of the swept run = %v, want no rows", err)
	}
	if row, err := q.GetSession(ctx, conv); err != nil || row.Status != "interrupted" || row.Generation != 3 {
		t.Errorf("after the sweep = status %q gen %d, %v; want interrupted at 3", row.Status, row.Generation, err)
	}
}

// TestUnclaimConversation (IMM-2129): a claim given back restores the
// status and the generation before it, so a run still holding that
// generation keeps writing, and leaves the summary as the row has it; only
// the claim's own generation can give it back, once.
func TestUnclaimConversation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)

	projectID := testUUID(t, "99999999-9999-4999-8999-999999999999")
	newProject(t, pool, projectID, "test")
	conv := testUUID(t, "22222222-2222-4222-8222-222222222222")
	createConversation(t, q, pool, conv, projectID, "idle")
	if _, err := q.SetSessionStatus(ctx, sqlc.SetSessionStatusParams{ID: conv, Generation: 1, Status: "idle", Summary: []byte(`{"prompts":1}`)}); err != nil {
		t.Fatal(err)
	}
	claimed, err := q.ResumeSession(ctx, conv)
	if err != nil || claimed.Generation != 2 {
		t.Fatalf("claim = gen %d, %v; want 2", claimed.Generation, err)
	}
	if n, err := q.UnclaimSession(ctx, sqlc.UnclaimSessionParams{ID: conv, Generation: 1, Status: "idle"}); err != nil || n != 0 {
		t.Errorf("unclaim with another generation = %d, %v; want 0 rows", n, err)
	}
	if n, err := q.UnclaimSession(ctx, sqlc.UnclaimSessionParams{ID: conv, Generation: 2, Status: "idle"}); err != nil || n != 1 {
		t.Fatalf("unclaim = %d, %v; want 1 row", n, err)
	}
	row, err := q.GetSession(ctx, conv)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != "idle" || row.Generation != 1 || string(row.Summary) != `{"prompts": 1}` {
		t.Errorf("after the unclaim = status %q gen %d summary %s; want idle, gen 1, the summary kept", row.Status, row.Generation, row.Summary)
	}
	if _, err := q.SetSessionStatus(ctx, sqlc.SetSessionStatusParams{ID: conv, Generation: 1, Status: "idle"}); err != nil {
		t.Errorf("the generation-1 run's write after the unclaim: %v", err)
	}
	if n, err := q.UnclaimSession(ctx, sqlc.UnclaimSessionParams{ID: conv, Generation: 2, Status: "idle"}); err != nil || n != 0 {
		t.Errorf("a second unclaim = %d, %v; want 0 rows", n, err)
	}
}

// waitOnLock polls, up to 5 seconds, until the backend pid is waiting on
// a lock (pg_stat_activity.wait_event_type 'Lock'). It fails the test if
// done closes first: the statement finished without waiting.
func waitOnLock(t *testing.T, pool *pgxpool.Pool, pid uint32, done <-chan struct{}) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		select {
		case <-done:
			t.Fatal("the statement finished without waiting on the lock")
		default:
		}
		var waiting bool
		if err := pool.QueryRow(context.Background(),
			`SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE pid = $1 AND wait_event_type = 'Lock')`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the statement never waited on a lock")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// staleWriteRacesClaim claims conv in a transaction it leaves open, runs
// write (a write at generation 1, on its own connection) and requires it to
// wait on the claim's row lock, then commits the claim and returns the
// write's result.
func staleWriteRacesClaim(t *testing.T, pool *pgxpool.Pool, conv pgtype.UUID, write func(q *sqlc.Queries) (int64, error)) (int64, error) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := sqlc.New(pool).WithTx(tx).ResumeSession(ctx, conv); err != nil {
		t.Fatalf("claim: %v", err)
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
		n    int64
		werr error
	)
	done := make(chan struct{})
	go func() {
		defer close(done)
		n, werr = write(sqlc.New(conn))
	}()
	waitOnLock(t, pool, pid, done)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the write never finished after the claim committed")
	}
	return n, werr
}

// TestConversationEventsWaitForAClaim (IMM-2129): an event batch of the
// claimed-from generation that arrives while the claim is still
// uncommitted waits on the row lock (seen in pg_stat_activity, not
// inferred from a sleep), then re-reads the row and stores nothing. This is
// the FOR SHARE lock: without it the batch would read the generation the
// claim has not yet replaced and store its seqs after the claimer read the
// last one.
func TestConversationEventsWaitForAClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	projectID := testUUID(t, "99999999-9999-4999-8999-999999999999")
	newProject(t, pool, projectID, "test")
	conv := testUUID(t, "22222222-2222-4222-8222-222222222222")
	createConversation(t, q, pool, conv, projectID, "idle")

	n, err := staleWriteRacesClaim(t, pool, conv, func(q *sqlc.Queries) (int64, error) {
		return q.AppendSessionEvents(ctx, appendParams(conv, 1, oneEvent(conv, 1)))
	})
	if err != nil || n != 0 {
		t.Errorf("batch after the claim committed = %d rows, %v; want 0", n, err)
	}
	if last, err := q.LastSessionEventSeq(ctx, conv); err != nil || last != 0 {
		t.Errorf("last seq = %d, %v; want 0", last, err)
	}
}

// TestConversationMessagesWaitForAClaim (IMM-2129): a message insert and a
// completion of the claimed-from generation that race an uncommitted claim
// wait on its row lock and then store nothing, so the resumed run, which
// numbers its messages after the ones it read once the claim committed,
// never meets a stale (conversation_id, n).
func TestConversationMessagesWaitForAClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	projectID := testUUID(t, "99999999-9999-4999-8999-999999999999")
	newProject(t, pool, projectID, "test")
	conv := testUUID(t, "22222222-2222-4222-8222-222222222222")
	createConversation(t, q, pool, conv, projectID, "idle")
	sent := pgtype.Timestamptz{Time: time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC), Valid: true}
	if n, err := q.InsertSessionMessage(ctx, sqlc.InsertSessionMessageParams{
		SessionID: conv, Generation: 1, N: 1, PromptID: "conv-x-1", Prompt: "one", SentAt: sent,
	}); err != nil || n != 1 {
		t.Fatalf("message 1 = %d, %v", n, err)
	}

	n, err := staleWriteRacesClaim(t, pool, conv, func(q *sqlc.Queries) (int64, error) {
		return q.InsertSessionMessage(ctx, sqlc.InsertSessionMessageParams{
			SessionID: conv, Generation: 1, N: 2, PromptID: "conv-x-2", Prompt: "stale", SentAt: sent,
		})
	})
	if err != nil || n != 0 {
		t.Errorf("stale insert after the claim committed = %d rows, %v; want 0", n, err)
	}
	// The claim is at generation 2 now; give it back so the next race
	// claims from generation 1 again.
	if n, err := q.UnclaimSession(ctx, sqlc.UnclaimSessionParams{ID: conv, Generation: 2, Status: "idle"}); err != nil || n != 1 {
		t.Fatalf("unclaim = %d, %v", n, err)
	}
	n, err = staleWriteRacesClaim(t, pool, conv, func(q *sqlc.Queries) (int64, error) {
		return q.CompleteSessionMessage(ctx, sqlc.CompleteSessionMessageParams{
			SessionID: conv, Generation: 1, N: 1, TurnID: "stale-turn", CompletedAt: sent, Success: pgtype.Bool{Bool: true, Valid: true},
		})
	})
	if err != nil || n != 0 {
		t.Errorf("stale completion after the claim committed = %d rows, %v; want 0", n, err)
	}
	ms, err := q.ListSessionMessages(ctx, conv)
	if err != nil || len(ms) != 1 || ms[0].TurnID != "" {
		t.Errorf("messages = %+v, %v; want message 1 alone, uncompleted", ms, err)
	}
}

// TestConversationClaimWaitsForABatch (IMM-2129), the other direction: a
// batch that locked the row first holds the claim off until it commits, so
// the claimer's last seq, read after the claim, includes it.
func TestConversationClaimWaitsForABatch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	projectID := testUUID(t, "99999999-9999-4999-8999-999999999999")
	newProject(t, pool, projectID, "test")
	conv := testUUID(t, "22222222-2222-4222-8222-222222222222")
	createConversation(t, q, pool, conv, projectID, "idle")

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if n, err := q.WithTx(tx).AppendSessionEvents(ctx, appendParams(conv, 1, oneEvent(conv, 1))); err != nil || n != 1 {
		t.Fatalf("batch = %d, %v", n, err)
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
		t.Fatal("the claim never finished after the batch committed")
	}
	if cerr != nil || claimed.Generation != 2 {
		t.Fatalf("claim = gen %d, %v; want 2", claimed.Generation, cerr)
	}
	if last, err := q.LastSessionEventSeq(ctx, conv); err != nil || last != 1 {
		t.Errorf("last seq read after the claim = %d, %v; want the batch's 1", last, err)
	}
}

// TestStopDormantConversation (IMM-2466): StopDormantConversation stops an
// idle or interrupted conversation at the generation read, taking the next
// one; it refuses one read at another generation (the generation term) and
// one running, queued or ended (the status term), and leaves each as it
// was. A claim racing it wins: the stop waits on its row lock and then
// stops nothing.
func TestStopDormantConversation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	projectID := testUUID(t, "99999999-9999-4999-8999-999999999999")
	newProject(t, pool, projectID, "test")
	conv := func(n int, status string) pgtype.UUID {
		t.Helper()
		id := testUUID(t, "22222222-2222-4222-8222-22222222222"+string(rune('0'+n)))
		createConversation(t, q, pool, id, projectID, status)
		// One queued message, which a stop unqueues and a refused stop
		// leaves queued.
		if n, err := q.InsertSessionMessage(ctx, sqlc.InsertSessionMessageParams{
			SessionID: id, Generation: 1, N: 1, PromptID: "p1", Prompt: "waiting",
			SentAt: pgtype.Timestamptz{Time: time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC), Valid: true},
		}); err != nil || n != 1 {
			t.Fatalf("InsertConversationMessage = %d, %v", n, err)
		}
		return id
	}
	queued := func(id pgtype.UUID) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM session_messages WHERE session_id = $1 AND queued`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	stop := func(id pgtype.UUID, gen int64) (sqlc.StopDormantSessionRow, error) {
		return q.StopDormantSession(ctx, sqlc.StopDormantSessionParams{ID: id, Generation: gen, Summary: []byte(`{"end_reason":"stopped"}`)})
	}
	stored := func(id pgtype.UUID) (string, int64) {
		t.Helper()
		row, err := q.GetSession(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return row.Status, row.Generation
	}
	for i, status := range []string{"idle", "interrupted"} {
		id := conv(i, status)
		if _, err := stop(id, 2); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("stop of %s at another generation: %v, want no rows", status, err)
		}
		if s, g := stored(id); s != status || g != 1 || queued(id) != 1 {
			t.Errorf("%s after the refused stop: %s at %d, %d queued; want it unchanged with 1 queued", status, s, g, queued(id))
		}
		row, err := stop(id, 1)
		if err != nil {
			t.Fatalf("stop of %s: %v", status, err)
		}
		if row.Status != "stopped" || row.Generation != 2 || string(row.Summary) != `{"end_reason": "stopped"}` {
			t.Errorf("stopped %s = %s at %d summary %s", status, row.Status, row.Generation, row.Summary)
		}
		if n := queued(id); n != 0 {
			t.Errorf("stopped %s still has %d queued", status, n)
		}
	}
	for i, status := range []string{"running", "queued", "stopped", "failed"} {
		id := conv(2+i, status)
		if _, err := stop(id, 1); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("stop of %s: %v, want no rows", status, err)
		}
		if s, g := stored(id); s != status || g != 1 || queued(id) != 1 {
			t.Errorf("%s after the refused stop: %s at %d, %d queued; want it unchanged with 1 queued", status, s, g, queued(id))
		}
	}
	raced := conv(6, "idle")
	n, err := staleWriteRacesClaim(t, pool, raced, func(q *sqlc.Queries) (int64, error) {
		_, err := q.StopDormantSession(ctx, sqlc.StopDormantSessionParams{ID: raced, Generation: 1})
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, nil
		}
		return 1, err
	})
	if err != nil || n != 0 {
		t.Errorf("stop after the claim committed = %d rows, %v; want 0", n, err)
	}
	if s, g := stored(raced); s != "running" || g != 2 {
		t.Errorf("after the race: %s at %d, want the claim's running at 2", s, g)
	}
	if n := queued(raced); n != 1 {
		t.Errorf("after the race: %d queued, want the claim's message left queued", n)
	}
}

// TestReopenStoppedConversation (IMM-2552): ReopenStoppedConversation moves
// a stopped conversation to idle at the next generation, only at the
// generation read, never for a single-reply one, and refuses every other
// status. Only one of two reopens gets the row.
func TestReopenStoppedConversation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	projectID := testUUID(t, "99999999-9999-4999-8999-999999999998")
	newProject(t, pool, projectID, "test-reopen")
	reopen := func(id pgtype.UUID, gen int64) (sqlc.Session, error) {
		return q.ReopenStoppedSession(ctx, sqlc.ReopenStoppedSessionParams{ID: id, Generation: gen, Summary: []byte(`{"end_reason":""}`)})
	}
	stored := func(id pgtype.UUID) (string, int64) {
		t.Helper()
		row, err := q.GetSession(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return row.Status, row.Generation
	}
	id := testUUID(t, "33333333-3333-4333-8333-333333333330")
	createConversation(t, q, pool, id, projectID, "stopped")
	if _, err := reopen(id, 2); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("reopen at another generation: %v, want no rows", err)
	}
	row, err := reopen(id, 1)
	if err != nil || row.Status != "idle" || row.Generation != 2 {
		t.Fatalf("reopen = %s at %d, %v; want idle at 2", row.Status, row.Generation, err)
	}
	if _, err := reopen(id, 1); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("second reopen: %v, want no rows", err)
	}
	if s, g := stored(id); s != "idle" || g != 2 {
		t.Errorf("after two reopens: %s at %d, want idle at 2", s, g)
	}
	for i, status := range []string{"idle", "interrupted", "running", "queued", "failed"} {
		other := testUUID(t, "33333333-3333-4333-8333-33333333333"+string(rune('1'+i)))
		createConversation(t, q, pool, other, projectID, status)
		if _, err := reopen(other, 1); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("reopen of %s: %v, want no rows", status, err)
		}
		if s, g := stored(other); s != status || g != 1 {
			t.Errorf("%s after the refused reopen: %s at %d, want it unchanged", status, s, g)
		}
	}
	single := testUUID(t, "33333333-3333-4333-8333-333333333340")
	createConversation(t, q, pool, single, projectID, "stopped")
	if _, err := pool.Exec(ctx, `UPDATE sessions SET single_reply = true WHERE id = $1`, single); err != nil {
		t.Fatal(err)
	}
	if _, err := reopen(single, 1); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("reopen of a single-reply: %v, want no rows", err)
	}
}
