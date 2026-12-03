package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// Idempotency keys (IMM-2218, migration 000027). The server's in-memory
// fake (server/sessionidempotency_test.go) follows these queries; this
// is the race against real Postgres that the fake cannot prove, and the
// partial unique indexes and checks the fake only imitates.

const keyRetention = 7 * 24 * 3600.0

func keyHash(s string) []byte {
	h := sha256.Sum256([]byte(s))
	return h[:]
}

func keyText(k string) pgtype.Text { return pgtype.Text{String: k, Valid: true} }

func keyedCreateParams(project, id pgtype.UUID, by, key string) sqlc.CreateSessionWithIdempotencyKeyParams {
	return sqlc.CreateSessionWithIdempotencyKeyParams{
		ID: id, ProjectID: project, CreatedBy: by, HarnessKind: "h", ProviderName: "p", Model: "m", Status: "running",
		IdempotencyKey: keyText(key), RequestHash: keyHash("create"),
	}
}

func newTestUUID(t *testing.T, i int) pgtype.UUID {
	t.Helper()
	return testUUID(t, fmt.Sprintf("44444444-4444-4444-8444-%012d", i))
}

func keyedMessage(conv pgtype.UUID, n int32, key string) sqlc.InsertSessionMessageParams {
	return sqlc.InsertSessionMessageParams{
		SessionID: conv, Generation: 1, N: n, PromptID: fmt.Sprintf("p-%d", n), Prompt: "hi",
		SentAt: pgtype.Timestamptz{Time: time.Now(), Valid: true}, CreatedBy: "u1",
		IdempotencyKey: keyText(key), RequestHash: keyHash("m"),
	}
}

// constraintOf is the constraint a Postgres error names, or "".
func constraintOf(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.ConstraintName
	}
	return ""
}

// TestIdempotentCreateRace: creates racing with one key store exactly one
// conversation; every loser gets no rows and stores nothing. Another
// creator's create with the key is its own.
func TestIdempotentCreateRace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	project := testUUID(t, "99999999-9999-4999-8999-999999999990")
	newProject(t, pool, project, "keys")
	const n = 8
	var wg sync.WaitGroup
	start := make(chan struct{})
	won := make([]bool, n)
	errs := make([]error, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := q.CreateSessionWithIdempotencyKey(ctx, keyedCreateParams(project, newTestUUID(t, i+1), "u1", "race"))
			switch {
			case err == nil:
				won[i] = true
			case !errors.Is(err, pgx.ErrNoRows):
				errs[i] = err
			}
		}()
	}
	close(start)
	wg.Wait()
	winners := 0
	var winner pgtype.UUID
	for i := range n {
		if errs[i] != nil {
			t.Errorf("create %d: %v", i, errs[i])
		}
		if won[i] {
			winners++
			winner = newTestUUID(t, i+1)
		}
	}
	if winners != 1 {
		t.Errorf("%d creates won, want 1", winners)
	}
	var convs int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM sessions WHERE project_id = $1`, project).Scan(&convs); err != nil {
		t.Fatal(err)
	}
	if convs != 1 {
		t.Errorf("%d conversations stored, want 1", convs)
	}
	got, err := q.GetSessionByIdempotencyKey(ctx, sqlc.GetSessionByIdempotencyKeyParams{
		ProjectID: project, CreatedBy: "u1", IdempotencyKey: keyText("race"), RetentionSeconds: keyRetention,
	})
	if err != nil || got.ID != winner || !bytes.Equal(got.RequestHash, keyHash("create")) {
		t.Errorf("by key = %v %v, want the winner %v", got.ID, err, winner)
	}
	if _, err := q.CreateSessionWithIdempotencyKey(ctx, keyedCreateParams(project, newTestUUID(t, 50), "u2", "race")); err != nil {
		t.Errorf("another creator's create with the key: %v", err)
	}
}

// TestIdempotentMessageIndex: the backstop index refuses a second message
// with one key in a conversation (23505 on
// session_messages_idempotency_key), not in another conversation, and
// never an unkeyed message; a key goes with its hash and is printable
// ASCII.
func TestIdempotentMessageIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	project := testUUID(t, "99999999-9999-4999-8999-999999999991")
	newProject(t, pool, project, "msgkeys")
	a, b := newTestUUID(t, 900), newTestUUID(t, 901)
	createConversation(t, q, pool, a, project, "running")
	createConversation(t, q, pool, b, project, "running")
	if _, err := q.InsertSessionMessage(ctx, keyedMessage(a, 1, "k")); err != nil {
		t.Fatal(err)
	}
	_, err := q.InsertSessionMessage(ctx, keyedMessage(a, 2, "k"))
	if sqlState(err) != "23505" || constraintOf(err) != "session_messages_idempotency_key" {
		t.Errorf("a second message with the key = %v, want the unique index's 23505", err)
	}
	if _, err := q.InsertSessionMessage(ctx, keyedMessage(b, 1, "k")); err != nil {
		t.Errorf("the key in another conversation: %v", err)
	}
	for n := int32(3); n <= 4; n++ {
		m := keyedMessage(a, n, "")
		m.IdempotencyKey, m.RequestHash = pgtype.Text{}, nil
		if _, err := q.InsertSessionMessage(ctx, m); err != nil {
			t.Errorf("unkeyed message %d: %v", n, err)
		}
	}
	half := keyedMessage(a, 5, "h")
	half.RequestHash = nil
	if _, err := q.InsertSessionMessage(ctx, half); sqlState(err) != "23514" {
		t.Errorf("a key with no hash = %v, want a check violation", err)
	}
	if _, err := q.InsertSessionMessage(ctx, keyedMessage(a, 6, "a b")); sqlState(err) != "23514" {
		t.Errorf("a key with a space = %v, want a check violation", err)
	}
	m, err := q.GetSessionMessageByIdempotencyKey(ctx, sqlc.GetSessionMessageByIdempotencyKeyParams{
		SessionID: a, IdempotencyKey: keyText("k"), RetentionSeconds: keyRetention,
	})
	if err != nil || m.N != 1 || !bytes.Equal(m.RequestHash, keyHash("m")) {
		t.Errorf("by key = %+v %v, want message 1", m, err)
	}
}

// TestIdempotencyKeyRetention: a key older than the retention is ignored by
// the lookups, still holds its index until cleared, is cleared by the
// single expiries so a new row can take it, and by the sweeps; a younger
// one is kept by all of them.
func TestIdempotencyKeyRetention(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	project := testUUID(t, "99999999-9999-4999-8999-999999999992")
	newProject(t, pool, project, "retention")
	oldConv, newConv, third := newTestUUID(t, 1), newTestUUID(t, 2), newTestUUID(t, 3)
	for i, c := range []pgtype.UUID{oldConv, newConv} {
		if _, err := q.CreateSessionWithIdempotencyKey(ctx, keyedCreateParams(project, c, "u1", fmt.Sprintf("c%d", i))); err != nil {
			t.Fatal(err)
		}
		if _, err := q.InsertSessionMessage(ctx, keyedMessage(c, 1, "m")); err != nil {
			t.Fatal(err)
		}
	}
	age(t, pool, oldConv)

	if _, err := q.GetSessionByIdempotencyKey(ctx, sqlc.GetSessionByIdempotencyKeyParams{
		ProjectID: project, CreatedBy: "u1", IdempotencyKey: keyText("c0"), RetentionSeconds: keyRetention,
	}); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("an expired create key was found: %v", err)
	}
	if _, err := q.GetSessionMessageByIdempotencyKey(ctx, sqlc.GetSessionMessageByIdempotencyKeyParams{
		SessionID: oldConv, IdempotencyKey: keyText("m"), RetentionSeconds: keyRetention,
	}); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("an expired message key was found: %v", err)
	}
	if _, err := q.CreateSessionWithIdempotencyKey(ctx, keyedCreateParams(project, third, "u1", "c0")); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("a create over an uncleared expired key = %v, want no rows", err)
	}
	for key, want := range map[string]int64{"c0": 1, "c1": 0} {
		n, err := q.ExpireSessionKey(ctx, sqlc.ExpireSessionKeyParams{ProjectID: project, CreatedBy: "u1", IdempotencyKey: keyText(key), RetentionSeconds: keyRetention})
		if err != nil || n != want {
			t.Errorf("expire %s = %d %v, want %d", key, n, err, want)
		}
	}
	if _, err := q.CreateSessionWithIdempotencyKey(ctx, keyedCreateParams(project, third, "u1", "c0")); err != nil {
		t.Errorf("a create over a cleared key: %v", err)
	}
	for c, want := range map[pgtype.UUID]int64{oldConv: 1, newConv: 0} {
		n, err := q.ExpireMessageKey(ctx, sqlc.ExpireMessageKeyParams{SessionID: c, IdempotencyKey: keyText("m"), RetentionSeconds: keyRetention})
		if err != nil || n != want {
			t.Errorf("expire message key = %d %v, want %d", n, err, want)
		}
	}
	if _, err := q.InsertSessionMessage(ctx, keyedMessage(oldConv, 2, "m")); err != nil {
		t.Errorf("a message over a cleared key: %v", err)
	}

	// The sweeps: age the third conversation and old message 2.
	age(t, pool, oldConv)
	age(t, pool, third)
	if n, err := q.ExpireSessionKeys(ctx, keyRetention); err != nil || n != 1 {
		t.Errorf("conversation sweep = %d %v, want 1 (the third conversation)", n, err)
	}
	if n, err := q.ExpireMessageKeys(ctx, keyRetention); err != nil || n != 1 {
		t.Errorf("message sweep = %d %v, want 1 (old message 2)", n, err)
	}
	var keys int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM sessions WHERE idempotency_key IS NOT NULL OR request_hash IS NOT NULL)
		+ (SELECT count(*) FROM session_messages WHERE idempotency_key IS NOT NULL OR request_hash IS NOT NULL)`).Scan(&keys); err != nil {
		t.Fatal(err)
	}
	if keys != 2 {
		t.Errorf("%d rows keep a key, want 2 (newConv and its message)", keys)
	}
	if n, err := q.ClearSessionKey(ctx, newConv); err != nil || n != 1 {
		t.Errorf("clear = %d %v, want 1", n, err)
	}
}

// age moves conversation id's created_at and its messages' sent_at back
// past retention.
func age(t *testing.T, pool *pgxpool.Pool, id pgtype.UUID) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `UPDATE sessions SET created_at = created_at - interval '8 days' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE session_messages SET sent_at = sent_at - interval '8 days' WHERE session_id = $1`, id); err != nil {
		t.Fatal(err)
	}
}
