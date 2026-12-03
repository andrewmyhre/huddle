package db

import (
	"cmp"
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// The read marker and the unread column (IMM-2505) against Postgres. Each
// term of the unread test and of the upsert has its own case, so deleting
// any one of them fails one.

// addEvents stores events of the given kinds for id, seqs 1.. in order.
func (f *activityFixture) addEvents(t *testing.T, id pgtype.UUID, kinds ...string) {
	t.Helper()
	var base int64
	if err := f.pool.QueryRow(context.Background(), `SELECT COALESCE(MAX(seq), 0) FROM session_events WHERE session_id = $1`, id).Scan(&base); err != nil {
		t.Fatalf("max seq: %v", err)
	}
	for i, k := range kinds {
		if _, err := f.pool.Exec(context.Background(),
			`INSERT INTO session_events (session_id, seq, received_at, kind, event) VALUES ($1, $2, now(), $3, '{}')`,
			id, base+int64(i)+1, k); err != nil {
			t.Fatalf("insert event: %v", err)
		}
	}
}

func (f *activityFixture) mark(t *testing.T, user string, id pgtype.UUID, seq int64) int64 {
	t.Helper()
	got, err := f.q.UpsertSessionRead(context.Background(), sqlc.UpsertSessionReadParams{UserID: user, SessionID: id, Seq: seq})
	if err != nil {
		t.Fatalf("UpsertSessionRead(%s, %d): %v", user, seq, err)
	}
	return got
}

func (f *activityFixture) unread(t *testing.T, viewer string) map[pgtype.UUID]bool {
	t.Helper()
	rows, err := f.q.ListActivity(context.Background(), sqlc.ListActivityParams{Statuses: activityStatuses, Viewer: viewer,
		RowLimit: 100, AllProjects: true, ReadableOrganizationIds: []pgtype.UUID{}, ReadableProjectIds: []pgtype.UUID{}})
	if err != nil {
		t.Fatalf("ListActivity: %v", err)
	}
	out := map[pgtype.UUID]bool{}
	for _, r := range rows {
		out[r.ID] = r.Unread
	}
	return out
}

// TestUpsertConversationRead: the first write creates the marker, a larger
// seq advances it, a smaller or equal one changes neither the seq nor
// updated_at, and one past the last event is capped at it.
func TestUpsertConversationRead(t *testing.T) {
	f := newActivityFixture(t)
	id := f.add(t, 1, f.pa1, "idle", "m", 1)
	f.addEvents(t, id, "message", "message", "message", "message", "message")
	for _, c := range []struct{ send, want int64 }{{2, 2}, {4, 4}, {3, 4}, {0, 4}, {4, 4}, {99, 5}, {1, 5}} {
		if got := f.mark(t, "u1", id, c.send); got != c.want {
			t.Errorf("seq %d: marker = %d, want %d", c.send, got, c.want)
		}
	}
	// updated_at moves only when the marker does.
	past := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := f.pool.Exec(context.Background(), `UPDATE session_reads SET updated_at = $1`, past); err != nil {
		t.Fatal(err)
	}
	f.mark(t, "u1", id, 2) // no-op
	var at time.Time
	if err := f.pool.QueryRow(context.Background(), `SELECT updated_at FROM session_reads`).Scan(&at); err != nil {
		t.Fatal(err)
	}
	if !at.Equal(past) {
		t.Errorf("a no-op write moved updated_at to %v", at)
	}
	// A conversation with no events: the marker is 0, not an error.
	empty := f.add(t, 2, f.pa1, "idle", "m", 2)
	if got := f.mark(t, "u1", empty, 7); got != 0 {
		t.Errorf("marker on a conversation with no events = %d, want 0", got)
	}
	// Per person: u2's first write is unaffected by u1's marker.
	if got := f.mark(t, "u2", id, 3); got != 3 {
		t.Errorf("u2 marker = %d, want 3", got)
	}
	if got := f.mark(t, "u1", id, 1); got != 5 {
		t.Errorf("u1 marker = %d, want 5 (u2's write moved it?)", got)
	}
	// The marker goes with the conversation.
	if _, err := f.pool.Exec(context.Background(), `DELETE FROM sessions WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM session_reads WHERE session_id = $1`, id).Scan(&n); err != nil || n != 0 {
		t.Errorf("markers left after the conversation was deleted: %d, %v", n, err)
	}
}

// TestListActivityUnread: unread is a content event after the viewer's
// marker. Heartbeats and the like never count; each content kind does; the
// marker is the viewer's own.
func TestListActivityUnread(t *testing.T) {
	f := newActivityFixture(t)
	none := f.add(t, 1, f.pa1, "idle", "m", 1)
	quiet := f.add(t, 2, f.pa1, "idle", "m", 2)
	f.addEvents(t, quiet, "hello", "heartbeat", "usage", "state_changed", "context_usage", "tool_started", "prompt_consumed")
	kinds := map[string]pgtype.UUID{}
	n := 10
	for _, k := range []string{"message", "turn_completed", "permission_requested", "question_asked", "provider_error"} {
		n++
		kinds[k] = f.add(t, n, f.pa1, "idle", "m", n)
		f.addEvents(t, kinds[k], "heartbeat", k)
	}
	loud := f.add(t, 3, f.pa2, "running", "m", 3)
	f.addEvents(t, loud, "message", "heartbeat", "heartbeat")

	got := f.unread(t, "u1")
	if got[none] || got[quiet] || !got[loud] {
		t.Errorf("unread none %v quiet %v loud %v; want false false true", got[none], got[quiet], got[loud])
	}
	for k, id := range kinds {
		if !got[id] {
			t.Errorf("a %s event after the marker is not unread", k)
		}
	}
	// The marker at the message (seq 1) reads the loud one although two
	// heartbeats follow it; a marker before the message (0) does not.
	f.mark(t, "u1", loud, 1)
	if got := f.unread(t, "u1"); got[loud] {
		t.Error("still unread with the marker at the message")
	}
	if got := f.unread(t, "u2"); !got[loud] {
		t.Error("u1's marker cleared u2's unread")
	}
	if got := f.unread(t, ""); !got[loud] {
		t.Error("a viewer with no marker sees it read")
	}
	// A content event stored after the marker makes it unread again.
	f.addEvents(t, loud, "turn_completed")
	if got := f.unread(t, "u1"); !got[loud] {
		t.Error("an event after the marker is not unread")
	}
	// Marking the last event reads it, by the comparison being strict.
	f.mark(t, "u1", loud, 4)
	if got := f.unread(t, "u1"); got[loud] {
		t.Error("unread with the marker at the last event")
	}
}

// TestListOpenActivityMatchesListActivity: ListOpenActivity is ListActivity
// with statuses running, queued and idle, row for row (unread included),
// under every filter, the readable set and paging, except for the order:
// the live rows come first (IMM-2538), so the expected rows are
// ListActivity's with the idle ones moved after the live ones, then paged.
func TestListOpenActivityMatchesListActivity(t *testing.T) {
	f := newActivityFixture(t)
	ctx := context.Background()
	n := 0
	for _, p := range []pgtype.UUID{f.pa1, f.pa2, f.pb1} {
		for _, st := range activityStatuses {
			n++
			id := f.add(t, n, p, st, []string{"m", "q"}[n%2], n)
			if n%2 == 0 {
				f.addEvents(t, id, "message")
			}
		}
	}
	none := []pgtype.UUID{}
	all := func(m func(*sqlc.ListOpenActivityParams)) sqlc.ListOpenActivityParams {
		p := sqlc.ListOpenActivityParams{Viewer: "u1", AllProjects: true, ReadableOrganizationIds: none, ReadableProjectIds: none, RowLimit: 100}
		if m != nil {
			m(&p)
		}
		return p
	}
	cases := []sqlc.ListOpenActivityParams{
		all(nil),
		all(func(p *sqlc.ListOpenActivityParams) {
			p.AllProjects, p.ReadableOrganizationIds = false, []pgtype.UUID{f.orgA}
		}),
		all(func(p *sqlc.ListOpenActivityParams) {
			p.AllProjects, p.ReadableProjectIds = false, []pgtype.UUID{f.pb1}
		}),
		all(func(p *sqlc.ListOpenActivityParams) { p.AllProjects = false }),
		all(func(p *sqlc.ListOpenActivityParams) { p.RowLimit, p.RowOffset = 2, 1 }),
		all(func(p *sqlc.ListOpenActivityParams) { p.OrganizationID = f.orgB }),
		all(func(p *sqlc.ListOpenActivityParams) { p.ProjectID = f.pa2 }),
		all(func(p *sqlc.ListOpenActivityParams) { p.Model = pgtype.Text{String: "q", Valid: true} }),
		all(func(p *sqlc.ListOpenActivityParams) {
			p.UpdatedSince = pgtype.Timestamptz{Time: f.t0.Add(10 * time.Minute), Valid: true}
		}),
	}
	for i, p := range cases {
		open, err := f.q.ListOpenActivity(ctx, p)
		if err != nil {
			t.Fatalf("case %d: ListOpenActivity: %v", i, err)
		}
		want, err := f.q.ListActivity(ctx, sqlc.ListActivityParams{Statuses: []string{"running", "queued", "idle"}, Viewer: p.Viewer,
			AllProjects: p.AllProjects, ReadableOrganizationIds: p.ReadableOrganizationIds, ReadableProjectIds: p.ReadableProjectIds,
			OrganizationID: p.OrganizationID, ProjectID: p.ProjectID, SessionID: p.SessionID, Model: p.Model,
			UpdatedSince: p.UpdatedSince, RowOffset: 0, RowLimit: 1000})
		if err != nil {
			t.Fatalf("case %d: ListActivity: %v", i, err)
		}
		// Live first, each in ListActivity's order; then the page.
		slices.SortStableFunc(want, func(a, b sqlc.ListActivityRow) int {
			return cmp.Compare(b2i(a.Status == "idle"), b2i(b.Status == "idle"))
		})
		lo := min(int(p.RowOffset), len(want))
		want = want[lo:min(lo+int(p.RowLimit), len(want))]
		got := make([]sqlc.ListActivityRow, len(open))
		for j, r := range open {
			got[j] = sqlc.ListActivityRow(r)
		}
		if len(got) != len(want) || (len(want) > 0 && !reflect.DeepEqual(got, want)) {
			t.Errorf("case %d: open %d rows, ListActivity %d rows, or they differ", i, len(got), len(want))
		}
		if i == 0 && len(want) != 9 {
			t.Errorf("case 0: %d rows, want the 9 running, queued and idle", len(want))
		}
	}
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// TestListOpenActivityKeepsLiveRowsOnTheList (IMM-2538): a running and a
// queued conversation whose updated_at is older than more idle ones than
// the cap holds are still listed, first, and the idle part is bounded at
// the 200 most recent, newest first. Each term has its own check: without
// the live part's own bound the stale ones fall behind the idle ones; without
// the idle bound the idle count passes 200; without the outer order the
// live rows are not first.
func TestListOpenActivityKeepsLiveRowsOnTheList(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO sessions (id, project_id, created_by, harness_kind, provider_name, model, status, updated_at)
		SELECT gen_random_uuid(), $1::uuid, 'u1', 'h', 'p', 'm',
		       CASE n WHEN 1 THEN 'running' WHEN 2 THEN 'queued' ELSE 'idle' END,
		       CASE WHEN n <= 2 THEN now() - interval '90 days' ELSE now() - n * interval '1 second' END
		FROM generate_series(1, 260) AS n`, f.pa1); err != nil {
		t.Fatalf("seed: %v", err)
	}
	none := []pgtype.UUID{}
	p := sqlc.ListOpenActivityParams{Viewer: "u1", AllProjects: true, ReadableOrganizationIds: none, ReadableProjectIds: none, RowLimit: 200}
	page, err := f.q.ListOpenActivity(ctx, p)
	if err != nil {
		t.Fatalf("ListOpenActivity: %v", err)
	}
	if len(page) != 200 {
		t.Fatalf("page = %d rows, want 200", len(page))
	}
	if page[0].Status == "idle" || page[1].Status == "idle" || page[0].Status == page[1].Status {
		t.Errorf("first rows %q, %q: want the running and the queued one first", page[0].Status, page[1].Status)
	}
	for i := 2; i < len(page); i++ {
		if page[i].Status != "idle" {
			t.Fatalf("row %d is %q, want idle after the live ones", i, page[i].Status)
		}
		if i > 2 && page[i].UpdatedAt.Time.After(page[i-1].UpdatedAt.Time) {
			t.Errorf("idle rows %d and %d are not newest first", i-1, i)
		}
	}
	// Paging past the page reaches the rest of the idle part and then
	// stops: 2 live + the 200 most recent idle = 202 rows, not 260.
	p.RowOffset = 200
	rest, err := f.q.ListOpenActivity(ctx, p)
	if err != nil {
		t.Fatalf("ListOpenActivity offset: %v", err)
	}
	if len(rest) != 2 {
		t.Errorf("second page = %d rows, want 2: the idle part is bounded at 200", len(rest))
	}
}

// TestUnreadCountsOnlyEventsAfterTheCutoff (IMM-2538, the default pending
// the owner's answer): activity from before read markers existed counts as
// read. An event stored at or before session_read_cutoff (migration
// 000017) never makes a conversation unread, one stored after it does, a
// marker still clears the later one, and all three listing queries agree.
func TestUnreadCountsOnlyEventsAfterTheCutoff(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	ctx := context.Background()
	cut := f.t0
	if _, err := f.pool.Exec(ctx, `UPDATE session_read_cutoff SET cutoff = $1`, cut); err != nil {
		t.Fatalf("set cutoff: %v", err)
	}
	old := f.add(t, 1, f.pa1, "idle", "m", 1)        // an event before the cutoff
	edge := f.add(t, 2, f.pa1, "idle", "m", 2)       // an event exactly at it
	newer := f.add(t, 3, f.pa1, "idle", "m", 3)      // an event after it
	mixed := f.add(t, 4, f.pa1, "idle", "m", 4)      // one before and one after
	running := f.add(t, 5, f.pa1, "running", "m", 5) // the other queries
	at := func(id pgtype.UUID, seq int64, when time.Time) {
		t.Helper()
		if _, err := f.pool.Exec(ctx,
			`INSERT INTO session_events (session_id, seq, received_at, kind, event) VALUES ($1, $2, $3, 'message', '{}')`, id, seq, when); err != nil {
			t.Fatalf("insert event: %v", err)
		}
	}
	at(old, 1, cut.Add(-time.Minute))
	at(edge, 1, cut)
	at(newer, 1, cut.Add(time.Minute))
	at(mixed, 1, cut.Add(-time.Minute))
	at(mixed, 2, cut.Add(time.Minute))
	at(running, 1, cut.Add(-time.Minute))
	want := map[pgtype.UUID]bool{old: false, edge: false, newer: true, mixed: true, running: false}
	check := func(label string, got map[pgtype.UUID]bool) {
		t.Helper()
		for id, w := range want {
			if got[id] != w {
				t.Errorf("%s: %v unread = %v, want %v", label, id.Bytes, got[id], w)
			}
		}
	}
	check("ListActivity", f.unread(t, "u1"))
	none := []pgtype.UUID{}
	open, err := f.q.ListOpenActivity(ctx, sqlc.ListOpenActivityParams{Viewer: "u1", AllProjects: true, ReadableOrganizationIds: none, ReadableProjectIds: none, RowLimit: 100})
	if err != nil {
		t.Fatal(err)
	}
	got := map[pgtype.UUID]bool{}
	for _, r := range open {
		got[r.ID] = r.Unread
	}
	check("ListOpenActivity", got)
	live, err := f.q.ListRunningActivity(ctx, sqlc.ListRunningActivityParams{Viewer: "u1", AllProjects: true, ReadableOrganizationIds: none, ReadableProjectIds: none, RowLimit: 100})
	if err != nil {
		t.Fatal(err)
	}
	got = map[pgtype.UUID]bool{}
	for _, r := range live {
		got[r.ID] = r.Unread
	}
	if len(live) != 1 || got[running] {
		t.Errorf("ListRunningActivity: %d rows, running unread %v; want 1 row, read", len(live), got[running])
	}
	// A marker at the last event still clears an event after the cutoff.
	f.mark(t, "u1", newer, 1)
	if f.unread(t, "u1")[newer] {
		t.Error("newer is still unread with the marker at its event")
	}
}

// TestReadCutoffIsOneRow: migration 000017 leaves exactly one cutoff row,
// taken when it ran (so not in the future), and the key refuses a second.
func TestReadCutoffIsOneRow(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	var n int
	var future bool
	if err := pool.QueryRow(ctx, `SELECT count(*), bool_or(cutoff > now()) FROM session_read_cutoff`).Scan(&n, &future); err != nil {
		t.Fatal(err)
	}
	if n != 1 || future {
		t.Errorf("cutoff rows = %d, in the future = %v; want 1 row, taken at migration time", n, future)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO session_read_cutoff (cutoff) VALUES (now())`); err == nil {
		t.Error("a second cutoff row was accepted")
	}
	if _, err := pool.Exec(ctx, `INSERT INTO session_read_cutoff (only_row, cutoff) VALUES (false, now())`); err == nil {
		t.Error("a cutoff row with only_row false was accepted")
	}
}

// TestListOpenActivityIdleCapCountsOnlyReadableRows (IMM-2538): the idle
// part's cap is applied to what the caller may read, per project then
// overall, so 250 newer idle conversations in a project the caller cannot
// read use none of it, and one busy project cannot hold more than the cap.
func TestListOpenActivityIdleCapCountsOnlyReadableRows(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO sessions (id, project_id, created_by, harness_kind, provider_name, model, status, updated_at)
		SELECT gen_random_uuid(), CASE WHEN n <= 250 THEN $1::uuid WHEN n <= 260 THEN $2::uuid ELSE $3::uuid END,
		       'u1', 'h', 'p', 'm', 'idle',
		       CASE WHEN n <= 250 THEN now() - n * interval '1 second' ELSE now() - interval '1 day' - n * interval '1 second' END
		FROM generate_series(1, 300) AS n`, f.pb1, f.pa1, f.pa2); err != nil {
		t.Fatalf("seed: %v", err)
	}
	none := []pgtype.UUID{}
	// The caller reads organization A only: 10 + 40 rows, all older than
	// the 250 of project B's.
	rows, err := f.q.ListOpenActivity(ctx, sqlc.ListOpenActivityParams{Viewer: "u1", ReadableOrganizationIds: []pgtype.UUID{f.orgA}, ReadableProjectIds: none, RowLimit: 200})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 50 {
		t.Errorf("rows = %d, want the 50 idle conversations of organization A", len(rows))
	}
	for _, r := range rows {
		if r.ProjectID == f.pb1 {
			t.Fatal("a row of a project the caller cannot read")
		}
	}
	// Everything readable: the 200 newest of 300, whichever projects.
	all, err := f.q.ListOpenActivity(ctx, sqlc.ListOpenActivityParams{Viewer: "u1", AllProjects: true, ReadableOrganizationIds: none, ReadableProjectIds: none, RowLimit: 200})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 200 {
		t.Errorf("all = %d rows, want the 200 newest idle", len(all))
	}
	// A project filter narrows before the cap too.
	one, err := f.q.ListOpenActivity(ctx, sqlc.ListOpenActivityParams{Viewer: "u1", AllProjects: true, ReadableOrganizationIds: none, ReadableProjectIds: none, ProjectID: f.pa1, RowLimit: 200})
	if err != nil {
		t.Fatal(err)
	}
	if len(one) != 10 {
		t.Errorf("project filter = %d rows, want 10", len(one))
	}
}
