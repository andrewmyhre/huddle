package db

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// TestListConversationEventsBefore (IMM-2585): against Postgres, a stretch is
// the events within the window of the newest event before before_seq, newest
// first, capped by row_limit, scoped to its conversation, and an idle gap is
// skipped because the anchor is the newest event before before_seq.
func TestListConversationEventsBefore(t *testing.T) {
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
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	// Minutes after start: a cluster, an idle gap, then a busy stretch. The
	// other conversation holds events inside the same windows.
	minutes := []int{0, 50, 100, 1000, 1001, 1080, 1130, 1190, 1200}
	for _, c := range []pgtype.UUID{convID, otherID} {
		var seqs []int64
		var ats []pgtype.Timestamptz
		var kinds, events []string
		for i, m := range minutes {
			seqs = append(seqs, int64(i+1))
			ats = append(ats, pgtype.Timestamptz{Time: start.Add(time.Duration(m) * time.Minute), Valid: true})
			kinds = append(kinds, "notice")
			events = append(events, `{}`)
		}
		n, err := q.AppendSessionEvents(ctx, sqlc.AppendSessionEventsParams{
			SessionID: c, Generation: 1, Seqs: seqs, ReceivedAts: ats, Kinds: kinds, Events: events})
		if err != nil || n != int64(len(minutes)) {
			t.Fatalf("AppendConversationEvents = %d, %v", n, err)
		}
	}
	list := func(before int64, window int64, limit int32) string {
		t.Helper()
		rows, err := q.ListSessionEventsBefore(ctx, sqlc.ListSessionEventsBeforeParams{
			SessionID: convID, BeforeSeq: before, WindowSeconds: window, RowLimit: limit})
		if err != nil {
			t.Fatalf("ListConversationEventsBefore: %v", err)
		}
		var seqs []int64
		for _, r := range rows {
			if r.SessionID != convID {
				t.Fatalf("row of another conversation: %+v", r)
			}
			seqs = append(seqs, r.Seq)
		}
		return fmt.Sprint(seqs)
	}
	for _, c := range []struct {
		name   string
		before int64
		window int64
		limit  int32
		want   string
	}{
		// Newest first. The event at exactly anchor - window (seq 6) is out.
		{"last two hours", 10, 7200, 1000, "[9 8 7]"},
		{"next stretch skips the gap", 7, 7200, 1000, "[6 5 4]"},
		{"the oldest", 4, 7200, 1000, "[3 2 1]"},
		{"capped to the newest", 10, 7200, 2, "[9 8]"},
		{"nothing before the first", 1, 7200, 1000, "[]"},
		{"a wide window", 10, 14400, 1000, "[9 8 7 6 5 4]"},
	} {
		if got := list(c.before, c.window, c.limit); got != c.want {
			t.Errorf("%s: before %d window %d limit %d = %s, want %s", c.name, c.before, c.window, c.limit, got, c.want)
		}
	}
	for _, c := range []struct {
		before int64
		want   bool
	}{{10, true}, {2, true}, {1, false}} {
		got, err := q.SessionHasEventsBefore(ctx, sqlc.SessionHasEventsBeforeParams{SessionID: convID, BeforeSeq: c.before})
		if err != nil || got != c.want {
			t.Errorf("SessionHasEventsBefore(%d) = %v, %v, want %v", c.before, got, err, c.want)
		}
	}
}

// TestListConversationEventsBeforeOutOfOrderEdge (IMM-2585): received_at not
// rising with seq at the window's edge. The floor is the newest event by
// received_at at or before anchor - window, so seq 3 (stored with an older
// time than seq 2) is still returned, no event is skipped, and the stretch is
// a contiguous seq range the next read can continue before.
func TestListConversationEventsBeforeOutOfOrderEdge(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	projectID := testUUID(t, "99999999-9999-4999-8999-999999999999")
	newProject(t, pool, projectID, "test")
	convID := testUUID(t, "66666666-6666-4666-8666-666666666666")
	createConversation(t, q, pool, convID, projectID, "running")
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	var seqs []int64
	var ats []pgtype.Timestamptz
	var kinds, events []string
	for i, m := range []int{0, 1000, 500, 1200} {
		seqs = append(seqs, int64(i+1))
		ats = append(ats, pgtype.Timestamptz{Time: start.Add(time.Duration(m) * time.Minute), Valid: true})
		kinds = append(kinds, "notice")
		events = append(events, `{}`)
	}
	if _, err := q.AppendSessionEvents(ctx, sqlc.AppendSessionEventsParams{
		SessionID: convID, Generation: 1, Seqs: seqs, ReceivedAts: ats, Kinds: kinds, Events: events}); err != nil {
		t.Fatalf("AppendConversationEvents: %v", err)
	}
	rows, err := q.ListSessionEventsBefore(ctx, sqlc.ListSessionEventsBeforeParams{
		SessionID: convID, BeforeSeq: 5, WindowSeconds: 7200, RowLimit: 1000})
	if err != nil {
		t.Fatalf("ListConversationEventsBefore: %v", err)
	}
	var got []int64
	for _, r := range rows {
		got = append(got, r.Seq)
	}
	if fmt.Sprint(got) != "[4 3]" {
		t.Errorf("out-of-order edge = %v, want [4 3] (newest first; floor is seq 2)", got)
	}
}

// TestListSessionEventsBeforeSkipsHeartbeats (IMM-2830): heartbeats are not
// history. They are left out of the rows, the anchor and the "is anything
// older" probe, so a session whose newest events are thousands of heartbeats
// still returns its messages, and heartbeats before the first message are no
// older history.
func TestListSessionEventsBeforeSkipsHeartbeats(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	projectID := testUUID(t, "99999999-9999-4999-8999-999999999999")
	newProject(t, pool, projectID, "test")
	convID := testUUID(t, "77777777-7777-4777-8777-777777777777")
	createConversation(t, q, pool, convID, projectID, "running")
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	// seq 1 heartbeat, 2 and 3 messages, then a heartbeat every 30 minutes (4 to 27).
	kinds := []string{"heartbeat", "message", "usage"}
	minutes := []int{0, 1, 2}
	for m := 30; m <= 720; m += 30 {
		kinds, minutes = append(kinds, "heartbeat"), append(minutes, m)
	}
	var seqs []int64
	var ats []pgtype.Timestamptz
	var events []string
	for i, m := range minutes {
		seqs = append(seqs, int64(i+1))
		ats = append(ats, pgtype.Timestamptz{Time: start.Add(time.Duration(m) * time.Minute), Valid: true})
		events = append(events, `{}`)
	}
	if _, err := q.AppendSessionEvents(ctx, sqlc.AppendSessionEventsParams{
		SessionID: convID, Generation: 1, Seqs: seqs, ReceivedAts: ats, Kinds: kinds, Events: events}); err != nil {
		t.Fatalf("AppendSessionEvents: %v", err)
	}
	rows, err := q.ListSessionEventsBefore(ctx, sqlc.ListSessionEventsBeforeParams{
		SessionID: convID, BeforeSeq: 28, WindowSeconds: 7200, RowLimit: 1000})
	if err != nil {
		t.Fatalf("ListSessionEventsBefore: %v", err)
	}
	var got []int64
	for _, r := range rows {
		got = append(got, r.Seq)
	}
	if fmt.Sprint(got) != "[3 2]" {
		t.Errorf("newest stretch = %v, want [3 2] (newest first, no heartbeats)", got)
	}
	for _, c := range []struct {
		before int64
		want   bool
	}{{28, true}, {3, true}, {2, false}} {
		older, err := q.SessionHasEventsBefore(ctx, sqlc.SessionHasEventsBeforeParams{SessionID: convID, BeforeSeq: c.before})
		if err != nil || older != c.want {
			t.Errorf("SessionHasEventsBefore(%d) = %v, %v, want %v", c.before, older, err, c.want)
		}
	}
}

// TestListSessionEventsBeforeHeartbeatCannotBeTheFloor (IMM-2830): as the
// server test of the same name, against the real query. seq 3 is a heartbeat
// received at minute 500, at or before anchor (seq 4, minute 1200) - 7200s,
// but stored after seq 2 (a message at minute 1150). The floor must be seq 1,
// so seq 2 is returned; a heartbeat floor would cut it off.
func TestListSessionEventsBeforeHeartbeatCannotBeTheFloor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	projectID := testUUID(t, "99999999-9999-4999-8999-999999999999")
	newProject(t, pool, projectID, "test")
	convID := testUUID(t, "88888888-8888-4888-8888-888888888888")
	createConversation(t, q, pool, convID, projectID, "running")
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	var ats []pgtype.Timestamptz
	for _, m := range []int{0, 1150, 500, 1200} {
		ats = append(ats, pgtype.Timestamptz{Time: start.Add(time.Duration(m) * time.Minute), Valid: true})
	}
	if _, err := q.AppendSessionEvents(ctx, sqlc.AppendSessionEventsParams{
		SessionID: convID, Generation: 1, Seqs: []int64{1, 2, 3, 4}, ReceivedAts: ats,
		Kinds: []string{"message", "message", "heartbeat", "message"}, Events: []string{`{}`, `{}`, `{}`, `{}`}}); err != nil {
		t.Fatalf("AppendSessionEvents: %v", err)
	}
	rows, err := q.ListSessionEventsBefore(ctx, sqlc.ListSessionEventsBeforeParams{
		SessionID: convID, BeforeSeq: 5, WindowSeconds: 7200, RowLimit: 1000})
	if err != nil {
		t.Fatalf("ListSessionEventsBefore: %v", err)
	}
	var got []int64
	for _, r := range rows {
		got = append(got, r.Seq)
	}
	if fmt.Sprint(got) != "[4 2]" {
		t.Errorf("stretch = %v, want [4 2] (newest first)", got)
	}
}
