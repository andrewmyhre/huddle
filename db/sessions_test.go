package db

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// The Sessions dashboard's listing (IMM-2495) is ListActivity asked for
// the running and queued conversations. These pin, against Postgres, the
// image each row carries and that the listing reads the status index
// (migration 000015) rather than the whole table.

// TestListActivityImage: a conversation's image is its catalog row's name;
// one started before images (image_id NULL) runs the stock image, so it
// reads the builtin row's name; one whose catalog row was deleted keeps its
// id and has an empty name. Each conversation is listed exactly once: the
// builtin row joins only a conversation with no image.
func TestListActivityImage(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	ctx := context.Background()
	golang := testUUID(t, "c0000000-0000-4000-8000-0000000000c0")
	gone := testUUID(t, "d0000000-0000-4000-8000-0000000000d0")
	if _, err := f.pool.Exec(ctx, `INSERT INTO harness_images (id, name, reference, created_by, updated_by)
		VALUES ($1, 'golang', 'registry.example/golang@sha256:`+strings.Repeat("a", 64)+`', 'u1', 'u1')`, golang); err != nil {
		t.Fatalf("insert image: %v", err)
	}
	none := f.add(t, 1, f.pa1, "running", "m", 1)
	withImage := f.add(t, 2, f.pa1, "running", "m", 2)
	stock := f.add(t, 3, f.pa1, "queued", "m", 3)
	deleted := f.add(t, 4, f.pb1, "running", "m", 4)
	for id, image := range map[pgtype.UUID]pgtype.UUID{withImage: golang, stock: testUUID(t, stockImage), deleted: gone} {
		if _, err := f.pool.Exec(ctx, `UPDATE sessions SET image_id = $2 WHERE id = $1`, id, image); err != nil {
			t.Fatalf("set image: %v", err)
		}
	}
	rows, err := f.q.ListActivity(ctx, sqlc.ListActivityParams{Statuses: []string{"running", "queued"}, RowLimit: 100, AllProjects: true,
		ReadableOrganizationIds: []pgtype.UUID{}, ReadableProjectIds: []pgtype.UUID{}})
	if err != nil {
		t.Fatalf("ListActivity: %v", err)
	}
	got := map[pgtype.UUID]sqlc.ListActivityRow{}
	for _, r := range rows {
		if _, dup := got[r.ID]; dup {
			t.Fatalf("conversation %v listed twice", r.ID)
		}
		got[r.ID] = r
	}
	if len(rows) != 4 {
		t.Fatalf("rows = %d, want 4", len(rows))
	}
	for _, c := range []struct {
		id    pgtype.UUID
		image pgtype.UUID
		name  string
	}{
		{none, pgtype.UUID{}, "stock"},
		{withImage, golang, "golang"},
		{stock, testUUID(t, stockImage), "stock"},
		{deleted, gone, ""},
	} {
		r := got[c.id]
		if r.ImageID != c.image || r.ImageName != c.name {
			t.Errorf("conversation %v: image %v %q, want %v %q", c.id, r.ImageID, r.ImageName, c.image, c.name)
		}
	}
}

// sqlCapture records the SQL and arguments of the queries run through its
// pool, so a test can EXPLAIN exactly what sqlc sends.
type sqlCapture struct {
	mu   sync.Mutex
	sql  string
	args []any
}

func (c *sqlCapture) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sql, c.args = d.SQL, d.Args
	return ctx
}

func (c *sqlCapture) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestListActivityUsesTheStatusIndex: with many ended conversations and a
// few running ones, the dashboard's query (ListRunningActivity) reads
// conversations through
// sessions_status_updated_at (migration 000015), both as the custom
// plan Postgres makes for the first executions of a prepared statement and
// as the generic plan it may switch to after five. The plans are logged for
// the PR.
func TestListActivityUsesTheStatusIndex(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	ctx := context.Background()
	// The real shape of the table (IMM-2538): nothing ends an idle
	// conversation but a person, so idle is the MAJORITY of the open ones
	// and a large share of the table, while the live ones (30 running, 10
	// queued) are few and have the oldest updated_at of all (n runs from 1,
	// and a bigger n is older, so give the live ones the stalest times). The
	// rest, 8000, ended.
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO sessions (id, project_id, created_by, harness_kind, provider_name, model, status, updated_at)
		SELECT gen_random_uuid(), (ARRAY[$1::uuid, $2::uuid, $3::uuid])[1 + n % 3], 'u1', 'h', 'p', 'm',
		       CASE WHEN n <= 30 THEN 'running' WHEN n <= 40 THEN 'queued' WHEN n <= 12040 THEN 'idle'
		            ELSE (ARRAY['stopped', 'failed', 'interrupted'])[1 + n % 3] END,
		       CASE WHEN n <= 40 THEN now() - interval '30 days' - n * interval '1 minute'
		            ELSE now() - n * interval '1 minute' END
		FROM generate_series(1, 20040) AS n`, f.pa1, f.pa2, f.pb1); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if _, err := f.pool.Exec(ctx, `ANALYZE sessions`); err != nil {
		t.Fatalf("analyze: %v", err)
	}

	capture := &sqlCapture{}
	cfg := f.pool.Config().Copy()
	cfg.ConnConfig.Tracer = capture
	traced, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("traced pool: %v", err)
	}
	t.Cleanup(traced.Close)
	// Events for every open conversation and for the ended ones too, so the
	// unread test (IMM-2505) has a large table to scan if its plan is wrong:
	// the events table has more rows than the listing may read.
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO session_events (session_id, seq, received_at, kind, event)
		SELECT c.id, s, now(), (ARRAY['heartbeat', 'message', 'usage', 'turn_completed'])[1 + s % 4], '{}'::jsonb
		FROM sessions c, generate_series(1, 3) AS s`); err != nil {
		t.Fatalf("seed events: %v", err)
	}
	if _, err := f.pool.Exec(ctx, `ANALYZE session_events`); err != nil {
		t.Fatalf("analyze events: %v", err)
	}
	var open int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM sessions WHERE status IN ('running', 'queued', 'idle')`).Scan(&open); err != nil {
		t.Fatalf("count open: %v", err)
	}
	readable := []pgtype.UUID{f.orgA}
	one := []pgtype.UUID{f.pb1}
	for _, c := range []struct {
		name string
		call func(*sqlc.Queries) ([]string, error)
		want int
		live int
		// Further indexes the plans must read (IMM-2538).
		indexes []string
	}{
		{"ListRunningActivity", func(q *sqlc.Queries) ([]string, error) {
			rows, err := q.ListRunningActivity(ctx, sqlc.ListRunningActivityParams{RowLimit: 200, Viewer: "u1",
				ReadableOrganizationIds: readable, ReadableProjectIds: one})
			return statusesOf(rows, func(r sqlc.ListRunningActivityRow) string { return r.Status }), err
		}, 40, 40, nil},
		// 12040 are open and 12000 of them idle, so the page is full, and all
		// 40 live ones, the stalest rows of the table, are on it.
		{"ListOpenActivity", func(q *sqlc.Queries) ([]string, error) {
			rows, err := q.ListOpenActivity(ctx, sqlc.ListOpenActivityParams{RowLimit: 200, Viewer: "u1",
				ReadableOrganizationIds: readable, ReadableProjectIds: one})
			return statusesOf(rows, func(r sqlc.ListOpenActivityRow) string { return r.Status }), err
		}, min(open, 200), 40, []string{"sessions_status_project_updated_at"}},
	} {
		t.Run(c.name, func(t *testing.T) { checkStatusIndexPlans(t, f, c.call, c.want, c.live, c.indexes...) })
	}
}

// statusesOf lists the status of each row.
func statusesOf[R any](rows []R, status func(R) string) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = status(r)
	}
	return out
}

// checkStatusIndexPlans runs call through a traced pool, then EXPLAINs the
// SQL it sent as the custom plan and as the generic plan, and requires both
// to read the status index and neither to scan conversations or the events
// table whole.
func checkStatusIndexPlans(t *testing.T, f *activityFixture, call func(*sqlc.Queries) ([]string, error), wantRows, wantLive int, indexes ...string) {
	t.Helper()
	ctx := context.Background()
	capture := &sqlCapture{}
	cfg := f.pool.Config().Copy()
	cfg.ConnConfig.Tracer = capture
	traced, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("traced pool: %v", err)
	}
	t.Cleanup(traced.Close)
	statuses, err := call(sqlc.New(traced))
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(statuses) != wantRows {
		t.Fatalf("rows = %d, want %d", len(statuses), wantRows)
	}
	live := 0
	for _, st := range statuses {
		if st == "running" || st == "queued" {
			live++
		}
	}
	if live != wantLive {
		t.Fatalf("live rows = %d, want all %d: idle ones pushed live ones off the page", live, wantLive)
	}
	capture.mu.Lock()
	query, args := capture.sql, capture.args
	capture.mu.Unlock()
	if !strings.Contains(query, "FROM sessions c") {
		t.Fatalf("captured %q, not ListActivity", query)
	}

	conn, err := traced.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer conn.Release()
	explain := func(name, sql string, args ...any) string {
		t.Helper()
		rs, err := conn.Query(ctx, sql, args...)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		lines, err := pgx.CollectRows(rs, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		plan := strings.Join(lines, "\n")
		t.Logf("%s plan:\n%s", name, plan)
		return plan
	}
	custom := explain("custom", "EXPLAIN (ANALYZE, BUFFERS, TIMING OFF) "+query, args...)
	// The plan a prepared statement may switch to after five executions:
	// the same SQL prepared as a named statement, run with the generic plan
	// forced. EXPLAIN EXECUTE takes its arguments as literals, so it goes by
	// the simple protocol, which writes them into the SQL.
	if _, err := conn.Exec(ctx, "SET plan_cache_mode = force_generic_plan"); err != nil {
		t.Fatalf("plan_cache_mode: %v", err)
	}
	if _, err := conn.Conn().Prepare(ctx, "list_activity_generic", query); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	marks := make([]string, len(args))
	for i := range args {
		marks[i] = fmt.Sprintf("$%d", i+1)
	}
	generic := explain("generic", "EXPLAIN (ANALYZE, BUFFERS, TIMING OFF) EXECUTE list_activity_generic("+strings.Join(marks, ", ")+")",
		append([]any{pgx.QueryExecModeSimpleProtocol}, args...)...)
	if !strings.Contains(generic, "Execution Time") {
		t.Fatalf("generic plan was not run")
	}
	for name, plan := range map[string]string{"custom": custom, "generic": generic} {
		if !strings.Contains(plan, "sessions_status_updated_at") {
			t.Errorf("%s plan does not read sessions_status_updated_at", name)
		}
		for _, ix := range indexes {
			if !strings.Contains(plan, ix) {
				t.Errorf("%s plan does not read %s", name, ix)
			}
		}
		if strings.Contains(plan, "Seq Scan on sessions") {
			t.Errorf("%s plan scans the whole sessions table", name)
		}
		if strings.Contains(plan, "Seq Scan on session_events") {
			t.Errorf("%s plan scans the whole session_events table", name)
		}
	}
}

// TestListRunningActivityMatchesListActivity: ListRunningActivity is
// ListActivity with statuses running and queued, row for row, under every
// filter, the readable set and paging, so the two queries cannot drift.
func TestListRunningActivityMatchesListActivity(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	ctx := context.Background()
	n := 0
	for _, p := range []pgtype.UUID{f.pa1, f.pa2, f.pb1} {
		for _, st := range activityStatuses {
			n++
			f.add(t, n, p, st, []string{"m", "q"}[n%2], n)
		}
	}
	none := []pgtype.UUID{}
	cases := []sqlc.ListRunningActivityParams{
		{AllProjects: true, ReadableOrganizationIds: none, ReadableProjectIds: none, RowLimit: 100},
		{ReadableOrganizationIds: []pgtype.UUID{f.orgA}, ReadableProjectIds: none, RowLimit: 100},
		{ReadableOrganizationIds: none, ReadableProjectIds: []pgtype.UUID{f.pb1}, RowLimit: 100},
		{ReadableOrganizationIds: none, ReadableProjectIds: none, RowLimit: 100},
		{AllProjects: true, ReadableOrganizationIds: none, ReadableProjectIds: none, RowLimit: 2, RowOffset: 1},
		{AllProjects: true, ReadableOrganizationIds: none, ReadableProjectIds: none, RowLimit: 100, OrganizationID: f.orgB},
		{AllProjects: true, ReadableOrganizationIds: none, ReadableProjectIds: none, RowLimit: 100, ProjectID: f.pa2},
		{AllProjects: true, ReadableOrganizationIds: none, ReadableProjectIds: none, RowLimit: 100, Model: pgtype.Text{String: "q", Valid: true}},
		{AllProjects: true, ReadableOrganizationIds: none, ReadableProjectIds: none, RowLimit: 100,
			UpdatedSince: pgtype.Timestamptz{Time: f.t0.Add(10 * time.Minute), Valid: true}},
	}
	for i, p := range cases {
		running, err := f.q.ListRunningActivity(ctx, p)
		if err != nil {
			t.Fatalf("case %d: ListRunningActivity: %v", i, err)
		}
		all, err := f.q.ListActivity(ctx, sqlc.ListActivityParams{Statuses: []string{"running", "queued"},
			AllProjects: p.AllProjects, ReadableOrganizationIds: p.ReadableOrganizationIds, ReadableProjectIds: p.ReadableProjectIds,
			OrganizationID: p.OrganizationID, ProjectID: p.ProjectID, SessionID: p.SessionID, Model: p.Model,
			UpdatedSince: p.UpdatedSince, RowOffset: p.RowOffset, RowLimit: p.RowLimit})
		if err != nil {
			t.Fatalf("case %d: ListActivity: %v", i, err)
		}
		got := make([]sqlc.ListActivityRow, len(running))
		for j, r := range running {
			got[j] = sqlc.ListActivityRow(r)
		}
		if len(got) != len(all) || (len(all) > 0 && !reflect.DeepEqual(got, all)) {
			t.Errorf("case %d: running %d rows, ListActivity %d rows, or they differ", i, len(got), len(all))
		}
		if i == 0 && len(all) != 6 {
			t.Errorf("case 0: %d rows, want the 6 running and queued", len(all))
		}
	}
}
