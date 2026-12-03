package db

import (
	"context"
	"fmt"
	"sort"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// attachmentRig is a migrated schema with one project and two
// conversations, A and B, for the IMM-2220 attachment queries.
type attachmentRig struct {
	pool *pgxpool.Pool
	q    *sqlc.Queries
	a, b pgtype.UUID
	n    map[pgtype.UUID]int32
}

func newAttachmentRig(t *testing.T) *attachmentRig {
	t.Helper()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	project := testUUID(t, "99999999-9999-4999-8999-999999999999")
	newProject(t, pool, project, "test")
	r := &attachmentRig{pool: pool, q: q,
		a: testUUID(t, "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"),
		b: testUUID(t, "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"),
		n: map[pgtype.UUID]int32{}}
	createConversation(t, q, pool, r.a, project, "running")
	createConversation(t, q, pool, r.b, project, "running")
	return r
}

// attachment stores an attachment of conv with size bytes, age old.
func (r *attachmentRig) attachment(t *testing.T, conv pgtype.UUID, id string, size int, age time.Duration) pgtype.UUID {
	t.Helper()
	u := testUUID(t, id)
	if err := r.q.InsertSessionAttachment(context.Background(), sqlc.InsertSessionAttachmentParams{
		ID: u, SessionID: conv, MediaType: "application/zip", Data: make([]byte, size),
	}); err != nil {
		t.Fatalf("InsertConversationAttachment: %v", err)
	}
	if age > 0 {
		if _, err := r.pool.Exec(context.Background(),
			`UPDATE session_attachments SET created_at = now() - $2::interval WHERE id = $1`,
			u, fmt.Sprintf("%d seconds", int(age.Seconds()))); err != nil {
			t.Fatalf("age attachment: %v", err)
		}
	}
	return u
}

// message stores a message of conv naming ids, queued or already taken in.
func (r *attachmentRig) message(t *testing.T, conv pgtype.UUID, queued bool, ids ...pgtype.UUID) {
	t.Helper()
	r.n[conv]++
	n := r.n[conv]
	js := "["
	for i, id := range ids {
		if i > 0 {
			js += ","
		}
		// Other fields as the server writes them: containment matches on id.
		js += fmt.Sprintf(`{"id":%q,"url":"https://files.example/x","media_type":"application/zip","size_bytes":1}`, uuidText(id))
	}
	js += "]"
	if _, err := r.q.InsertSessionMessage(context.Background(), sqlc.InsertSessionMessageParams{
		SessionID: conv, Generation: 1, N: n, PromptID: fmt.Sprintf("conv-x-%d", n), Prompt: "look",
		SentAt: pgtype.Timestamptz{Time: time.Now(), Valid: true}, Attachments: []byte(js),
	}); err != nil {
		t.Fatalf("InsertConversationMessage: %v", err)
	}
	if !queued {
		if _, err := r.pool.Exec(context.Background(),
			`UPDATE session_messages SET queued = false WHERE session_id = $1 AND n = $2`, conv, n); err != nil {
			t.Fatalf("unqueue message: %v", err)
		}
	}
}

// kept is the attachment ids still stored, sorted.
func (r *attachmentRig) kept(t *testing.T) []string {
	t.Helper()
	rows, err := r.pool.Query(context.Background(), `SELECT id FROM session_attachments`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id pgtype.UUID
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out = append(out, uuidText(id))
	}
	sort.Strings(out)
	return out
}

// TestDeleteSpentConversationAttachments (IMM-2220): of one conversation,
// an attachment only taken-in messages name is deleted, one a queued
// message names is kept however old, one no message names is kept while
// younger than an hour and deleted after; another conversation's are
// untouched. With no conversation (the start sweep) every conversation's
// spent ones go.
func TestDeleteSpentConversationAttachments(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newAttachmentRig(t)
	const (
		queuedOld   = "00000000-0000-4000-8000-000000000001"
		takenIn     = "00000000-0000-4000-8000-000000000002"
		youngLoose  = "00000000-0000-4000-8000-000000000003"
		oldLoose    = "00000000-0000-4000-8000-000000000004"
		both        = "00000000-0000-4000-8000-000000000005"
		otherTaken  = "00000000-0000-4000-8000-000000000006"
		otherNamesA = "00000000-0000-4000-8000-000000000007"
	)
	q1 := r.attachment(t, r.a, queuedOld, 3, 2*time.Hour)
	t1 := r.attachment(t, r.a, takenIn, 3, 0)
	r.attachment(t, r.a, youngLoose, 3, 50*time.Minute)
	r.attachment(t, r.a, oldLoose, 3, 70*time.Minute)
	bo := r.attachment(t, r.a, both, 3, 0)
	ot := r.attachment(t, r.b, otherTaken, 3, 0)
	// Named only by a taken-in message of the OTHER conversation, and old:
	// that message does not keep it, and it is unnamed in its own.
	on := r.attachment(t, r.a, otherNamesA, 3, 2*time.Hour)

	r.message(t, r.a, true, q1)
	r.message(t, r.a, false, t1)
	// A taken-in message and a queued one both name it: still needed.
	r.message(t, r.a, false, bo)
	r.message(t, r.a, true, bo)
	r.message(t, r.b, false, ot)
	r.message(t, r.b, true, on)

	n, err := r.q.DeleteSpentSessionAttachments(ctx, r.a)
	if err != nil {
		t.Fatalf("DeleteSpentSessionAttachments(A): %v", err)
	}
	want := []string{queuedOld, youngLoose, both, otherTaken}
	sort.Strings(want)
	if got := r.kept(t); n != 3 || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("after the sweep of A: deleted %d, kept %v; want 3 deleted (taken-in, old unnamed, named only from B), kept %v", n, got, want)
	}

	n, err = r.q.DeleteSpentSessionAttachments(ctx, pgtype.UUID{})
	if err != nil {
		t.Fatalf("DeleteSpentSessionAttachments(NULL): %v", err)
	}
	want = []string{queuedOld, youngLoose, both}
	sort.Strings(want)
	if got := r.kept(t); n != 1 || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("after the start sweep: deleted %d, kept %v; want B's taken-in one deleted, kept %v", n, got, want)
	}
}

// TestDeleteConversationAttachmentsSparesNamed (IMM-2220): deleting a
// refused send's attachments deletes only the ids given, of that
// conversation, and never one a stored message names.
func TestDeleteConversationAttachmentsSparesNamed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newAttachmentRig(t)
	named := r.attachment(t, r.a, "00000000-0000-4000-8000-000000000011", 3, 0)
	loose := r.attachment(t, r.a, "00000000-0000-4000-8000-000000000012", 3, 0)
	notGiven := r.attachment(t, r.a, "00000000-0000-4000-8000-000000000013", 3, 0)
	otherConv := r.attachment(t, r.b, "00000000-0000-4000-8000-000000000014", 3, 0)
	r.message(t, r.a, false, named)
	n, err := r.q.DeleteSessionAttachments(ctx, sqlc.DeleteSessionAttachmentsParams{
		SessionID: r.a, Ids: []pgtype.UUID{named, loose, otherConv},
	})
	if err != nil {
		t.Fatalf("DeleteConversationAttachments: %v", err)
	}
	want := []string{uuidText(named), uuidText(notGiven), uuidText(otherConv)}
	sort.Strings(want)
	if got := r.kept(t); n != 1 || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("deleted %d, kept %v; want only the unnamed one given deleted, kept %v", n, got, want)
	}
}

// TestConversationAttachmentBytes (IMM-2220): the bytes one conversation
// keeps, 0 for none.
func TestConversationAttachmentBytes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newAttachmentRig(t)
	if n, err := r.q.SessionAttachmentBytes(ctx, r.a); err != nil || n != 0 {
		t.Errorf("ConversationAttachmentBytes with none = %d, %v; want 0", n, err)
	}
	r.attachment(t, r.a, "00000000-0000-4000-8000-000000000021", 5, 0)
	r.attachment(t, r.a, "00000000-0000-4000-8000-000000000022", 7, 0)
	r.attachment(t, r.b, "00000000-0000-4000-8000-000000000023", 11, 0)
	if n, err := r.q.SessionAttachmentBytes(ctx, r.a); err != nil || n != 12 {
		t.Errorf("SessionAttachmentBytes(A) = %d, %v; want 12", n, err)
	}
}
