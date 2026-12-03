package db

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// TestListConversationMessagesSince (IMM-2456): since=<prompt id> lists
// exactly that message onward, in order, and nothing of another
// conversation; a prompt id of no message here, another conversation's
// among them, lists no rows (the API's 422).
func TestListConversationMessagesSince(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)

	projectID := testUUID(t, "99999999-9999-4999-8999-999999999999")
	newProject(t, pool, projectID, "test")
	convID := testUUID(t, "44444444-4444-4444-8444-444444444444")
	otherID := testUUID(t, "55555555-5555-4555-8555-555555555555")
	createConversation(t, q, pool, convID, projectID, "running")
	createConversation(t, q, pool, otherID, projectID, "running")
	sent := pgtype.Timestamptz{Time: time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC), Valid: true}
	const turns = 8
	for _, c := range []struct {
		id     pgtype.UUID
		prefix string
	}{{convID, "x"}, {otherID, "y"}} {
		// Inserted out of order, so the ORDER BY is what sorts them.
		for _, n := range []int32{5, 1, 8, 3, 2, 7, 4, 6} {
			m := sqlc.InsertSessionMessageParams{SessionID: c.id, Generation: 1, N: n,
				PromptID: fmt.Sprintf("conv-%s-%d", c.prefix, n), Prompt: fmt.Sprintf("%s turn %d", c.prefix, n), SentAt: sent}
			if _, err := q.InsertSessionMessage(ctx, m); err != nil {
				t.Fatalf("InsertConversationMessage: %v", err)
			}
		}
	}

	for from := int32(1); from <= turns; from++ {
		got, err := q.ListSessionMessagesSince(ctx, sqlc.ListSessionMessagesSinceParams{
			SessionID: convID, Since: fmt.Sprintf("conv-x-%d", from)})
		if err != nil {
			t.Fatalf("ListConversationMessagesSince: %v", err)
		}
		if len(got) != int(turns-from+1) {
			t.Fatalf("since conv-x-%d = %d rows, want %d: %+v", from, len(got), turns-from+1, got)
		}
		for i, m := range got {
			if m.SessionID != convID || m.N != from+int32(i) || m.Prompt != fmt.Sprintf("x turn %d", m.N) {
				t.Errorf("since conv-x-%d row %d = conversation %v n %d %q, want this conversation's n %d",
					from, i, m.SessionID, m.N, m.Prompt, from+int32(i))
			}
		}
	}
	for _, since := range []string{"conv-y-3", "conv-x-9", ""} {
		got, err := q.ListSessionMessagesSince(ctx, sqlc.ListSessionMessagesSinceParams{SessionID: convID, Since: since})
		if err != nil {
			t.Fatalf("ListConversationMessagesSince: %v", err)
		}
		if len(got) != 0 {
			t.Errorf("since %q = %d rows, want none", since, len(got))
		}
	}
}
