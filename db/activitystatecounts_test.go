package db

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"context"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// CountActivityByStatus and ListLiveActivityIDs (IMM-2947) against Postgres:
// the sessions pane's counts, over the same readable set and filters as
// ListActivity. Each WHERE term has its own assertion, and the readable set is
// checked against ListActivity itself so the two cannot drift apart.

func (f *activityFixture) joined(t *testing.T, id pgtype.UUID, user string) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `INSERT INTO session_participants (session_id, user_id, role, state, joined_at) VALUES ($1, $2, 'participant', 'joined', now())`, id, user); err != nil {
		t.Fatalf("join: %v", err)
	}
}

func (f *activityFixture) dismiss(t *testing.T, id pgtype.UUID) {
	t.Helper()
	if _, err := f.q.DismissSession(context.Background(), id); err != nil {
		t.Fatalf("DismissSession: %v", err)
	}
}

// statusCounts runs CountActivityByStatus, lifting the readable set unless the
// params name one (non-nil slices, however empty), and maps status to total.
func (f *activityFixture) statusCounts(t *testing.T, p sqlc.CountActivityByStatusParams) map[string]int64 {
	t.Helper()
	if p.ReadableOrganizationIds == nil && p.ReadableProjectIds == nil {
		p.AllProjects = true
	}
	rows, err := f.q.CountActivityByStatus(context.Background(), p)
	if err != nil {
		t.Fatalf("CountActivityByStatus: %v", err)
	}
	out := map[string]int64{}
	for _, r := range rows {
		out[r.Status] = r.Total
	}
	return out
}

func (f *activityFixture) liveIDs(t *testing.T, p sqlc.ListLiveActivityIDsParams) []pgtype.UUID {
	t.Helper()
	if p.ReadableOrganizationIds == nil && p.ReadableProjectIds == nil {
		p.AllProjects = true
	}
	ids, err := f.q.ListLiveActivityIDs(context.Background(), p)
	if err != nil {
		t.Fatalf("ListLiveActivityIDs: %v", err)
	}
	return ids
}

// TestCountActivityByStatusTerms: each filter narrows the counts on its own,
// by one session that differs from the rest in that respect only.
func TestCountActivityByStatusTerms(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	f.add(t, 1, f.pa1, "running", "m1", 100)
	f.add(t, 2, f.pa1, "running", "m2", 100)
	f.add(t, 3, f.pa2, "running", "m1", 100)
	f.add(t, 4, f.pb1, "running", "m1", 100)
	f.add(t, 5, f.pa1, "running", "m1", 1) // old
	f1 := f.add(t, 6, f.pa1, "failed", "m1", 100)
	f.add(t, 7, f.pa1, "failed", "m1", 100)
	f.add(t, 8, f.pa1, "stopped", "m1", 100)
	mine := f.add(t, 9, f.pa1, "idle", "m1", 100)
	f.joined(t, mine, "viewer")
	f.dismiss(t, f1)
	since := pgtype.Timestamptz{Time: f.t0.Add(50 * time.Minute), Valid: true}
	for _, c := range []struct {
		name string
		p    sqlc.CountActivityByStatusParams
		want map[string]int64
	}{
		{"no filter", sqlc.CountActivityByStatusParams{}, map[string]int64{"running": 5, "idle": 1, "failed": 2, "stopped": 1}},
		{"organization", sqlc.CountActivityByStatusParams{OrganizationID: f.orgB}, map[string]int64{"running": 1}},
		{"project", sqlc.CountActivityByStatusParams{ProjectID: f.pa2}, map[string]int64{"running": 1}},
		{"model", sqlc.CountActivityByStatusParams{Model: pgtype.Text{String: "m2", Valid: true}}, map[string]int64{"running": 1}},
		{"updated_since", sqlc.CountActivityByStatusParams{UpdatedSince: since}, map[string]int64{"running": 4, "idle": 1, "failed": 2, "stopped": 1}},
		{"mine", sqlc.CountActivityByStatusParams{Mine: true, Viewer: "viewer"}, map[string]int64{"idle": 1}},
		{"mine, another viewer", sqlc.CountActivityByStatusParams{Mine: true, Viewer: "other"}, map[string]int64{}},
		{"dismissed false", sqlc.CountActivityByStatusParams{Dismissed: pgtype.Bool{Bool: false, Valid: true}}, map[string]int64{"running": 5, "idle": 1, "failed": 1, "stopped": 1}},
		{"dismissed true", sqlc.CountActivityByStatusParams{Dismissed: pgtype.Bool{Bool: true, Valid: true}}, map[string]int64{"failed": 1}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := f.statusCounts(t, c.p); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("counts = %v, want %v", got, c.want)
			}
		})
	}
}

// TestCountActivityByStatusReadableSet: permission and isolation. The counts
// cover the readable set and no session outside it, whatever its status:
// an organization read in full, a project read alone, nothing, and everything
// (a global grant). Stopped history is counted under the same rule.
func TestCountActivityByStatusReadableSet(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	f.add(t, 1, f.pa1, "running", "m", 1)
	f.add(t, 2, f.pa1, "stopped", "m", 2)
	f.add(t, 3, f.pa2, "stopped", "m", 3)
	f.add(t, 4, f.pa2, "failed", "m", 4)
	f.add(t, 5, f.pb1, "running", "m", 5)
	f.add(t, 6, f.pb1, "stopped", "m", 6)
	f.add(t, 7, f.pb1, "stopped", "m", 7)
	empty := []pgtype.UUID{}
	for _, c := range []struct {
		name string
		p    sqlc.CountActivityByStatusParams
		want map[string]int64
	}{
		{"nothing readable", sqlc.CountActivityByStatusParams{ReadableOrganizationIds: empty, ReadableProjectIds: empty}, map[string]int64{}},
		{"all projects", sqlc.CountActivityByStatusParams{AllProjects: true}, map[string]int64{"running": 2, "stopped": 4, "failed": 1}},
		{"org A in full", sqlc.CountActivityByStatusParams{ReadableOrganizationIds: []pgtype.UUID{f.orgA}, ReadableProjectIds: empty}, map[string]int64{"running": 1, "stopped": 2, "failed": 1}},
		{"project pb1 alone", sqlc.CountActivityByStatusParams{ReadableOrganizationIds: empty, ReadableProjectIds: []pgtype.UUID{f.pb1}}, map[string]int64{"running": 1, "stopped": 2}},
		{"org A and project pb1", sqlc.CountActivityByStatusParams{ReadableOrganizationIds: []pgtype.UUID{f.orgA}, ReadableProjectIds: []pgtype.UUID{f.pb1}}, map[string]int64{"running": 2, "stopped": 4, "failed": 1}},
		{"a readable set does not widen a filter to another organization", sqlc.CountActivityByStatusParams{ReadableOrganizationIds: []pgtype.UUID{f.orgA}, ReadableProjectIds: empty, OrganizationID: f.orgB}, map[string]int64{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := f.statusCounts(t, c.p); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("counts = %v, want %v", got, c.want)
			}
			// The counts are the size of the list the same set reads, status by status.
			list := sqlc.ListActivityParams{
				Statuses: activityStatuses, AllProjects: c.p.AllProjects, ReadableOrganizationIds: c.p.ReadableOrganizationIds,
				ReadableProjectIds: c.p.ReadableProjectIds, OrganizationID: c.p.OrganizationID, RowLimit: 100,
			}
			if list.ReadableOrganizationIds == nil {
				list.ReadableOrganizationIds, list.ReadableProjectIds = empty, empty
			}
			var total int64
			for _, n := range c.want {
				total += n
			}
			rows, err := f.q.ListActivity(context.Background(), list)
			if err != nil || int64(len(rows)) != total {
				t.Fatalf("ListActivity rows = %d (%v), counts total %d", len(rows), err, total)
			}
		})
	}
}

// TestListLiveActivityIDsTerms: the ids are the live sessions in the counts'
// scope, term by term, and never an ended one.
func TestListLiveActivityIDsTerms(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	a1 := f.add(t, 1, f.pa1, "running", "m1", 100)
	a2 := f.add(t, 2, f.pa2, "idle", "m2", 100)
	b1 := f.add(t, 3, f.pb1, "queued", "m1", 100)
	old := f.add(t, 4, f.pa1, "running", "m1", 1)
	f.add(t, 5, f.pa1, "stopped", "m1", 100)
	f.add(t, 6, f.pa1, "failed", "m1", 100)
	f.joined(t, a2, "viewer")
	set := func(ids ...pgtype.UUID) map[pgtype.UUID]bool {
		m := map[pgtype.UUID]bool{}
		for _, id := range ids {
			m[id] = true
		}
		return m
	}
	asSet := func(ids []pgtype.UUID) map[pgtype.UUID]bool { return set(ids...) }
	since := pgtype.Timestamptz{Time: f.t0.Add(50 * time.Minute), Valid: true}
	empty := []pgtype.UUID{}
	for _, c := range []struct {
		name string
		p    sqlc.ListLiveActivityIDsParams
		want map[pgtype.UUID]bool
	}{
		{"every live session, no ended one", sqlc.ListLiveActivityIDsParams{}, set(a1, a2, b1, old)},
		{"organization", sqlc.ListLiveActivityIDsParams{OrganizationID: f.orgB}, set(b1)},
		{"project", sqlc.ListLiveActivityIDsParams{ProjectID: f.pa2}, set(a2)},
		{"model", sqlc.ListLiveActivityIDsParams{Model: pgtype.Text{String: "m2", Valid: true}}, set(a2)},
		{"updated_since", sqlc.ListLiveActivityIDsParams{UpdatedSince: since}, set(a1, a2, b1)},
		{"mine", sqlc.ListLiveActivityIDsParams{Mine: true, Viewer: "viewer"}, set(a2)},
		{"nothing readable", sqlc.ListLiveActivityIDsParams{ReadableOrganizationIds: empty, ReadableProjectIds: empty}, set()},
		{"org A in full", sqlc.ListLiveActivityIDsParams{ReadableOrganizationIds: []pgtype.UUID{f.orgA}, ReadableProjectIds: empty}, set(a1, a2, old)},
		{"project pb1 alone", sqlc.ListLiveActivityIDsParams{ReadableOrganizationIds: empty, ReadableProjectIds: []pgtype.UUID{f.pb1}}, set(b1)},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := asSet(f.liveIDs(t, c.p)); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("ids = %v, want %v", got, c.want)
			}
		})
	}
	// Dismissed is read as ListActivity reads it: only ended sessions are ever dismissed, and these are live.
	if got := f.liveIDs(t, sqlc.ListLiveActivityIDsParams{Dismissed: pgtype.Bool{Bool: true, Valid: true}}); len(got) != 0 {
		t.Fatalf("dismissed true: %v, want none of the live ones", got)
	}
	if got := asSet(f.liveIDs(t, sqlc.ListLiveActivityIDsParams{Dismissed: pgtype.Bool{Bool: false, Valid: true}})); !reflect.DeepEqual(got, set(a1, a2, b1, old)) {
		t.Fatalf("dismissed false: %v", got)
	}
}

// TestListActivityStoppedHistoryPages: the stopped history pages by offset
// over the readable set, newest first, with no row repeated or skipped across
// pages, and a session outside the set never fills a page.
func TestListActivityStoppedHistoryPages(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	var mine []pgtype.UUID
	for i := 1; i <= 5; i++ {
		mine = append(mine, f.add(t, i, f.pa1, "stopped", "m", i))
		f.add(t, 10+i, f.pb1, "stopped", "m", 100+i) // newer, unreadable: must not use up a page
	}
	f.add(t, 30, f.pa1, "running", "m", 200) // not stopped history
	page := func(offset int32) []pgtype.UUID {
		return f.list(t, sqlc.ListActivityParams{
			Statuses: []string{"stopped"}, RowLimit: 2, RowOffset: offset,
			ReadableOrganizationIds: []pgtype.UUID{f.orgA}, ReadableProjectIds: []pgtype.UUID{},
		})
	}
	wantIDs(t, page(0), mine[4], mine[3])
	wantIDs(t, page(2), mine[2], mine[1])
	wantIDs(t, page(4), mine[0])
	wantIDs(t, page(6))
}

// The three edges the term tests above do not reach: a window that starts exactly at a session's update, a
// dismissal stamped exactly at it (still a dismissal: it holds until updated_at moves PAST it), and a participant
// who was invited and has not joined (not "mine"). Both queries share them, so each is read through both.
func TestActivityCountsEdges(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	exact := f.add(t, 1, f.pa1, "failed", "m", 100)
	invited := f.add(t, 2, f.pa1, "running", "m", 100)
	// A live session with a dismissal row: only the live query's own dismissed term can tell it from the rest.
	marked := f.add(t, 3, f.pa1, "idle", "m", 100)
	for _, id := range []pgtype.UUID{exact, marked} {
		if _, err := f.pool.Exec(context.Background(), `INSERT INTO session_dismissals (session_id, dismissed_at) VALUES ($1, $2)`, id, f.t0.Add(100*time.Minute)); err != nil {
			t.Fatalf("dismiss at the update: %v", err)
		}
	}
	if _, err := f.pool.Exec(context.Background(), `INSERT INTO session_participants (session_id, user_id, role, state) VALUES ($1, 'viewer', 'participant', 'invited')`, invited); err != nil {
		t.Fatalf("invite: %v", err)
	}
	at := pgtype.Timestamptz{Time: f.t0.Add(100 * time.Minute), Valid: true}
	yes, no := pgtype.Bool{Bool: true, Valid: true}, pgtype.Bool{Bool: false, Valid: true}
	if got := f.statusCounts(t, sqlc.CountActivityByStatusParams{UpdatedSince: at}); !reflect.DeepEqual(got, map[string]int64{"failed": 1, "running": 1, "idle": 1}) {
		t.Fatalf("a window starting exactly at the update: counts = %v, want all three", got)
	}
	if got := f.statusCounts(t, sqlc.CountActivityByStatusParams{Dismissed: yes}); !reflect.DeepEqual(got, map[string]int64{"failed": 1, "idle": 1}) {
		t.Fatalf("dismissed exactly at the update: dismissed=true counts = %v, want the failed and the idle one", got)
	}
	if got := f.statusCounts(t, sqlc.CountActivityByStatusParams{Dismissed: no}); !reflect.DeepEqual(got, map[string]int64{"running": 1}) {
		t.Fatalf("dismissed=false counts = %v, want the running one", got)
	}
	if got := f.statusCounts(t, sqlc.CountActivityByStatusParams{Mine: true, Viewer: "viewer"}); len(got) != 0 {
		t.Fatalf("an invitation not joined is not mine: counts = %v", got)
	}
	live := func(p sqlc.ListLiveActivityIDsParams) []pgtype.UUID { return f.liveIDs(t, p) }
	if got := live(sqlc.ListLiveActivityIDsParams{UpdatedSince: at}); len(got) != 2 {
		t.Fatalf("live ids from a window starting at the update: %v, want both live ones", got)
	}
	if got := live(sqlc.ListLiveActivityIDsParams{Dismissed: yes}); len(got) != 1 || got[0] != marked {
		t.Fatalf("live ids, dismissed exactly at the update: %v, want the marked one", got)
	}
	if got := live(sqlc.ListLiveActivityIDsParams{Dismissed: no}); len(got) != 1 || got[0] != invited {
		t.Fatalf("live ids, dismissed=false: %v, want the unmarked one", got)
	}
	if got := live(sqlc.ListLiveActivityIDsParams{Mine: true, Viewer: "viewer"}); len(got) != 0 {
		t.Fatalf("live ids: an invitation not joined is not mine: %v", got)
	}
}

// TestCountActivityByStatusUsesAnIndex pins the plan of the counts (IMM-2947) for a scoped viewer, the case the
// pane makes it in: a caller who reads a few projects of an instance with many, over a table that is mostly ended
// sessions. It must reach its sessions through an index on project_id, not scan the whole table, both as the custom
// plan Postgres makes for the first executions of a prepared statement and as the generic plan it may switch to
// after five. The plans are logged for whoever has to read them.
func TestCountActivityByStatusUsesAnIndex(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	ctx := context.Background()
	// 300 more projects in org B, 20040 sessions spread over them and the fixture's three, mostly ended.
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id)
		SELECT gen_random_uuid(), 'bulk-' || n, 'Bulk ' || n, 'u1', false, $1 FROM generate_series(1, 300) n`, f.orgB); err != nil {
		t.Fatalf("seed projects: %v", err)
	}
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO sessions (id, project_id, created_by, harness_kind, provider_name, model, status, updated_at)
		SELECT gen_random_uuid(), p.id, 'u1', 'h', 'p', 'm',
		       CASE WHEN n % 50 = 0 THEN 'idle' WHEN n % 97 = 0 THEN 'running' ELSE (ARRAY['stopped', 'failed', 'interrupted'])[1 + n % 3] END,
		       now() - n * interval '1 minute'
		FROM generate_series(1, 20040) n
		JOIN LATERAL (SELECT id FROM projects ORDER BY id OFFSET (n % 303) LIMIT 1) p ON true`); err != nil {
		t.Fatalf("seed sessions: %v", err)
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
	for _, c := range []struct {
		name string
		p    sqlc.CountActivityByStatusParams
	}{
		{"a viewer who reads one project", sqlc.CountActivityByStatusParams{ReadableOrganizationIds: []pgtype.UUID{}, ReadableProjectIds: []pgtype.UUID{f.pa1}}},
		{"the same, mine only, in a window", sqlc.CountActivityByStatusParams{ReadableOrganizationIds: []pgtype.UUID{}, ReadableProjectIds: []pgtype.UUID{f.pa1}, Mine: true, Viewer: "u1",
			UpdatedSince: pgtype.Timestamptz{Time: time.Now().Add(-24 * time.Hour), Valid: true}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := sqlc.New(traced).CountActivityByStatus(ctx, c.p); err != nil {
				t.Fatalf("query: %v", err)
			}
			capture.mu.Lock()
			query, args := capture.sql, capture.args
			capture.mu.Unlock()
			if !strings.Contains(query, "CountActivityByStatus") {
				t.Fatalf("captured %q, not the counts", query)
			}
			conn, err := traced.Acquire(ctx)
			if err != nil {
				t.Fatalf("acquire: %v", err)
			}
			defer conn.Release()
			explain := func(name, sql string, a ...any) string {
				t.Helper()
				rs, err := conn.Query(ctx, sql, a...)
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
			if _, err := conn.Exec(ctx, "SET plan_cache_mode = force_generic_plan"); err != nil {
				t.Fatalf("plan_cache_mode: %v", err)
			}
			if _, err := conn.Conn().Prepare(ctx, "count_activity_generic", query); err != nil {
				t.Fatalf("prepare: %v", err)
			}
			marks := make([]string, len(args))
			for i := range args {
				marks[i] = fmt.Sprintf("$%d", i+1)
			}
			generic := explain("generic", "EXPLAIN (ANALYZE, BUFFERS, TIMING OFF) EXECUTE count_activity_generic("+strings.Join(marks, ", ")+")",
				append([]any{pgx.QueryExecModeSimpleProtocol}, args...)...)
			for name, plan := range map[string]string{"custom": custom, "generic": generic} {
				if strings.Contains(plan, "Seq Scan on sessions") {
					t.Errorf("%s plan scans the whole sessions table", name)
				}
				if !strings.Contains(plan, "Index") || !strings.Contains(plan, "on sessions") {
					t.Errorf("%s plan does not reach sessions through an index", name)
				}
				// An index is not enough: the join form of this query used one per project, 303 times, and read
				// every page of the table (20686 buffers) to answer for one. The first Buffers line is the whole plan's.
				if m := regexp.MustCompile(`Buffers: shared hit=(\d+)`).FindStringSubmatch(plan); c.p.Viewer == "" && (m == nil || atoiOr(m[1], 1<<30) > 2000) {
					t.Errorf("%s plan reads too much of the table: %v (a plan for one project of %d should read tens of pages)", name, m, 303)
				}
			}
		})
	}
}

func atoiOr(s string, d int) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return d
	}
	return n
}
