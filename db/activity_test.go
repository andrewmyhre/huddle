package db

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// ListActivity (IMM-2153) against Postgres: each WHERE term has its own
// test, so deleting any one of them fails one.

var activityStatuses = []string{"running", "idle", "failed", "interrupted", "stopped", "queued"}

// activityFixture is two organizations, org-a with projects pa1 and pa2
// and org-b with pb1, and the conversations added to them.
type activityFixture struct {
	pool          *pgxpool.Pool
	q             *sqlc.Queries
	orgA, orgB    pgtype.UUID
	pa1, pa2, pb1 pgtype.UUID
	t0            time.Time
}

func newActivityFixture(t *testing.T) *activityFixture {
	t.Helper()
	pool := conversationPool(t)
	f := &activityFixture{
		pool: pool, q: sqlc.New(pool),
		orgA: testUUID(t, "a0000000-0000-4000-8000-0000000000a0"),
		orgB: testUUID(t, "b0000000-0000-4000-8000-0000000000b0"),
		pa1:  testUUID(t, "a1000000-0000-4000-8000-0000000000a1"),
		pa2:  testUUID(t, "a2000000-0000-4000-8000-0000000000a2"),
		pb1:  testUUID(t, "b1000000-0000-4000-8000-0000000000b1"),
		t0:   time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC),
	}
	ctx := context.Background()
	for _, o := range []struct {
		id         pgtype.UUID
		slug, name string
	}{{f.orgA, "org-a", "Org A"}, {f.orgB, "org-b", "Org B"}} {
		if _, err := pool.Exec(ctx, `INSERT INTO organizations (id, slug, name, created_by) VALUES ($1, $2, $3, 'u1')`, o.id, o.slug, o.name); err != nil {
			t.Fatalf("insert organization: %v", err)
		}
	}
	for _, p := range []struct {
		id, org    pgtype.UUID
		slug, name string
	}{{f.pa1, f.orgA, "web", "Web A"}, {f.pa2, f.orgA, "api", "API A"}, {f.pb1, f.orgB, "web", "Web B"}} {
		if _, err := pool.Exec(ctx,
			`INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id)
			 VALUES ($1, $2, $3, 'u1', false, $4)`, p.id, p.slug, p.name, p.org); err != nil {
			t.Fatalf("insert project: %v", err)
		}
	}
	return f
}

// add inserts a conversation n in project with status and model, updated
// at t0 plus minutes, and returns its id (fixed by n, so ties on
// updated_at order by it predictably).
func (f *activityFixture) add(t *testing.T, n int, project pgtype.UUID, status, model string, minutes int) pgtype.UUID {
	t.Helper()
	var id pgtype.UUID
	id.Bytes[15] = byte(n)
	id.Bytes[6], id.Bytes[8] = 0x40, 0x80
	id.Valid = true
	ctx := context.Background()
	if _, err := f.q.CreateSession(ctx, sqlc.CreateSessionParams{
		ID: id, ProjectID: project, CreatedBy: "u1", HarnessKind: "h", ProviderName: "p", Model: model, Status: status,
	}); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE sessions SET updated_at = $2 WHERE id = $1`,
		id, f.t0.Add(time.Duration(minutes)*time.Minute)); err != nil {
		t.Fatalf("set updated_at: %v", err)
	}
	return id
}

func (f *activityFixture) list(t *testing.T, p sqlc.ListActivityParams) []pgtype.UUID {
	t.Helper()
	if p.Statuses == nil {
		p.Statuses = activityStatuses
	}
	if p.RowLimit == 0 {
		p.RowLimit = 100
	}
	// A test of another term lists everything; the readable set (IMM-2251)
	// is set only by the tests below that mean to limit it, with non-nil
	// slices, however empty.
	if p.ReadableOrganizationIds == nil && p.ReadableProjectIds == nil {
		p.AllProjects = true
	}
	rows, err := f.q.ListActivity(context.Background(), p)
	if err != nil {
		t.Fatalf("ListActivity: %v", err)
	}
	ids := make([]pgtype.UUID, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	return ids
}

func wantIDs(t *testing.T, got []pgtype.UUID, want ...pgtype.UUID) {
	t.Helper()
	if want == nil {
		want = []pgtype.UUID{}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ids = %v, want %v", got, want)
	}
}

// TestListActivityAcrossProjects: with every status and no filter, every
// project's conversations, newest first, each with its project and
// organization.
func TestListActivityAcrossProjects(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	a := f.add(t, 1, f.pa1, "running", "m", 1)
	b := f.add(t, 2, f.pa2, "stopped", "m", 3)
	c := f.add(t, 3, f.pb1, "failed", "m", 2)
	wantIDs(t, f.list(t, sqlc.ListActivityParams{}), b, c, a)
	rows, err := f.q.ListActivity(context.Background(), sqlc.ListActivityParams{Statuses: activityStatuses, ProjectID: f.pb1, RowLimit: 10, AllProjects: true})
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows = %+v, err %v", rows, err)
	}
	r := rows[0]
	if r.ProjectSlug != "web" || r.ProjectName != "Web B" || r.OrganizationID != f.orgB ||
		r.OrganizationSlug != "org-b" || r.OrganizationName != "Org B" || r.Status != "failed" || r.ProjectID != f.pb1 {
		t.Fatalf("row = %+v", r)
	}
}

// TestListActivityStatuses: only the statuses asked for.
func TestListActivityStatuses(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	ids := map[string]pgtype.UUID{}
	for i, s := range activityStatuses {
		ids[s] = f.add(t, i+1, f.pa1, s, "m", i)
	}
	wantIDs(t, f.list(t, sqlc.ListActivityParams{Statuses: []string{"running", "idle"}}), ids["idle"], ids["running"])
	wantIDs(t, f.list(t, sqlc.ListActivityParams{Statuses: []string{"stopped"}}), ids["stopped"])
	// queued (IMM-2413) is its own status: asked for alone, it is the only row.
	wantIDs(t, f.list(t, sqlc.ListActivityParams{Statuses: []string{"queued"}}), ids["queued"])
	wantIDs(t, f.list(t, sqlc.ListActivityParams{Statuses: []string{"running", "queued", "idle"}}), ids["queued"], ids["idle"], ids["running"])
	wantIDs(t, f.list(t, sqlc.ListActivityParams{Statuses: []string{}}))
}

// TestListActivityOrganization: only the organization's projects, all of
// them.
func TestListActivityOrganization(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	a1 := f.add(t, 1, f.pa1, "running", "m", 1)
	a2 := f.add(t, 2, f.pa2, "running", "m", 2)
	f.add(t, 3, f.pb1, "running", "m", 3)
	wantIDs(t, f.list(t, sqlc.ListActivityParams{OrganizationID: f.orgA}), a2, a1)
}

// TestListActivityProject: only the project, not its organization's other
// projects nor another organization's project with the same slug.
func TestListActivityProject(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	a1 := f.add(t, 1, f.pa1, "running", "m", 1)
	f.add(t, 2, f.pa2, "running", "m", 2)
	f.add(t, 3, f.pb1, "running", "m", 3)
	wantIDs(t, f.list(t, sqlc.ListActivityParams{ProjectID: f.pa1}), a1)
}

// TestListActivitySession: only the one session (IMM-2187's full view),
// in a project with others.
func TestListActivitySession(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	f.add(t, 1, f.pa1, "running", "m", 1)
	b := f.add(t, 2, f.pa1, "running", "m", 2)
	f.add(t, 3, f.pb1, "running", "m", 3)
	wantIDs(t, f.list(t, sqlc.ListActivityParams{SessionID: b}), b)
}

// TestListActivityModel: an exact model match.
func TestListActivityModel(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	f.add(t, 1, f.pa1, "running", "claude-test", 1)
	q := f.add(t, 2, f.pb1, "idle", "qwen3.8:27b", 2)
	f.add(t, 3, f.pa1, "idle", "qwen3.8", 3)
	wantIDs(t, f.list(t, sqlc.ListActivityParams{Model: pgtype.Text{String: "qwen3.8:27b", Valid: true}}), q)
}

// TestListActivityUpdatedSince: updated_at at or after the time.
func TestListActivityUpdatedSince(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	f.add(t, 1, f.pa1, "running", "m", 1)
	at := f.add(t, 2, f.pa1, "running", "m", 2)
	after := f.add(t, 3, f.pb1, "running", "m", 3)
	since := pgtype.Timestamptz{Time: f.t0.Add(2 * time.Minute), Valid: true}
	wantIDs(t, f.list(t, sqlc.ListActivityParams{UpdatedSince: since}), after, at)
}

// TestListActivityFiltersCombine: the filters narrow together.
func TestListActivityFiltersCombine(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	want := f.add(t, 1, f.pa1, "running", "x", 5)
	f.add(t, 2, f.pa1, "running", "y", 5)  // model
	f.add(t, 3, f.pa2, "running", "x", 5)  // project
	f.add(t, 4, f.pa1, "stopped", "x", 5)  // status
	f.add(t, 5, f.pa1, "running", "x", -1) // updated_since
	wantIDs(t, f.list(t, sqlc.ListActivityParams{
		Statuses: []string{"running"}, OrganizationID: f.orgA, ProjectID: f.pa1,
		Model: pgtype.Text{String: "x", Valid: true}, UpdatedSince: pgtype.Timestamptz{Time: f.t0, Valid: true},
	}), want)
}

// TestListActivityPaging: newest first, ties on updated_at by id, and
// limit and offset cut pages of that order.
func TestListActivityPaging(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	c3 := f.add(t, 3, f.pa1, "idle", "m", 5)
	c1 := f.add(t, 1, f.pb1, "idle", "m", 5)
	c2 := f.add(t, 2, f.pa2, "idle", "m", 5)
	newest := f.add(t, 9, f.pa1, "idle", "m", 6)
	oldest := f.add(t, 8, f.pa1, "idle", "m", 1)
	wantIDs(t, f.list(t, sqlc.ListActivityParams{}), newest, c1, c2, c3, oldest)
	wantIDs(t, f.list(t, sqlc.ListActivityParams{RowLimit: 2, RowOffset: 1}), c1, c2)
	wantIDs(t, f.list(t, sqlc.ListActivityParams{RowLimit: 2, RowOffset: 4}), oldest)
}

// TestListActivityReadableSet (IMM-2251): the readable set limits the rows
// in SQL. A project is listed when all_projects is set, when its
// organization is in readable_organization_ids, or when it is itself in
// readable_project_ids; each of the three has its own case, so deleting
// any one disjunct fails one. An empty set lists nothing, and
// readable_* is ignored while all_projects holds.
func TestListActivityReadableSet(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	a1 := f.add(t, 1, f.pa1, "running", "m", 1)
	a2 := f.add(t, 2, f.pa2, "running", "m", 2)
	b1 := f.add(t, 3, f.pb1, "running", "m", 3)
	none := []pgtype.UUID{}
	one := func(id pgtype.UUID) []pgtype.UUID { return []pgtype.UUID{id} }

	wantIDs(t, f.list(t, sqlc.ListActivityParams{AllProjects: true, ReadableOrganizationIds: none, ReadableProjectIds: none}), b1, a2, a1)
	wantIDs(t, f.list(t, sqlc.ListActivityParams{ReadableOrganizationIds: one(f.orgA), ReadableProjectIds: none}), a2, a1)
	wantIDs(t, f.list(t, sqlc.ListActivityParams{ReadableOrganizationIds: none, ReadableProjectIds: one(f.pb1)}), b1)
	wantIDs(t, f.list(t, sqlc.ListActivityParams{ReadableOrganizationIds: one(f.orgB), ReadableProjectIds: one(f.pa2)}), b1, a2)
	wantIDs(t, f.list(t, sqlc.ListActivityParams{ReadableOrganizationIds: none, ReadableProjectIds: none}))
	// A filter intersects with the set: org-b asked for, only org-a readable.
	wantIDs(t, f.list(t, sqlc.ListActivityParams{ReadableOrganizationIds: one(f.orgA), ReadableProjectIds: none, OrganizationID: f.orgB}))
}

// TestListActivityReadableSetBeforeTheCap: the cap counts only readable
// rows. Newer rows in an unreadable project do not use up the page, so a
// limit of 2 still returns the 2 newest readable rows, and the offset
// skips readable rows only.
func TestListActivityReadableSetBeforeTheCap(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	a1 := f.add(t, 1, f.pa1, "running", "m", 1)
	a2 := f.add(t, 2, f.pa1, "running", "m", 2)
	a3 := f.add(t, 3, f.pa1, "running", "m", 3)
	for i := 4; i <= 9; i++ {
		f.add(t, i, f.pb1, "running", "m", 10+i)
	}
	set := sqlc.ListActivityParams{ReadableOrganizationIds: []pgtype.UUID{f.orgA}, ReadableProjectIds: []pgtype.UUID{}}
	set.RowLimit = 2
	wantIDs(t, f.list(t, set), a3, a2)
	set.RowOffset = 2
	wantIDs(t, f.list(t, set), a1)
}

// CountActivityByOrganization and ListLiveActivityScope (IMM-2252) against
// Postgres: the Admin's counts, the complement of ListActivity's readable
// set. Each term of the queries has its own assertion.

// countsOf runs CountActivityByOrganization over the fixture's two
// organizations only (a database may hold others, such as the default
// one), as status counts by organization slug. An organization with no
// conversation maps to an empty map.
func (f *activityFixture) countsOf(t *testing.T, p sqlc.CountActivityByOrganizationParams) map[string]map[string]int64 {
	t.Helper()
	if p.ReadableOrganizationIds == nil {
		p.ReadableOrganizationIds = []pgtype.UUID{}
	}
	if p.ReadableProjectIds == nil {
		p.ReadableProjectIds = []pgtype.UUID{}
	}
	if !p.UpdatedSince.Valid {
		p.UpdatedSince = pgtype.Timestamptz{Time: f.t0, Valid: true}
	}
	rows, err := f.q.CountActivityByOrganization(context.Background(), p)
	if err != nil {
		t.Fatalf("CountActivityByOrganization: %v", err)
	}
	out := map[string]map[string]int64{}
	for _, r := range rows {
		if r.OrganizationSlug != "org-a" && r.OrganizationSlug != "org-b" {
			continue
		}
		m := out[r.OrganizationSlug]
		if m == nil {
			m = map[string]int64{}
			out[r.OrganizationSlug] = m
		}
		if r.Status.Valid {
			if _, dup := m[r.Status.String]; dup {
				t.Fatalf("status %q of %s returned twice", r.Status.String, r.OrganizationSlug)
			}
			m[r.Status.String] = r.Total
		} else if r.Total != 0 {
			t.Fatalf("a NULL status with total %d", r.Total)
		}
	}
	return out
}

// TestCountActivityStatusesAndWindow: running and idle count as they are
// now, whatever their age; failed, interrupted and stopped count only from
// updated_since on (inclusive); a project of another organization never
// adds to the count.
func TestCountActivityStatusesAndWindow(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	f.add(t, 1, f.pa1, "running", "m", -600)
	f.add(t, 2, f.pa2, "running", "m", 1)
	f.add(t, 3, f.pa1, "idle", "m", -600)
	f.add(t, 11, f.pa2, "queued", "m", -600)
	f.add(t, 4, f.pa1, "failed", "m", -1)
	f.add(t, 5, f.pa1, "failed", "m", 0)
	f.add(t, 6, f.pa2, "failed", "m", 5)
	f.add(t, 7, f.pa1, "interrupted", "m", 1)
	f.add(t, 8, f.pa1, "stopped", "m", 2)
	f.add(t, 9, f.pa1, "stopped", "m", -2)
	f.add(t, 10, f.pb1, "stopped", "m", 3)
	got := f.countsOf(t, sqlc.CountActivityByOrganizationParams{})
	want := map[string]map[string]int64{
		"org-a": {"running": 2, "queued": 1, "idle": 1, "failed": 2, "interrupted": 1, "stopped": 1},
		"org-b": {"stopped": 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("counts = %v, want %v", got, want)
	}
}

// TestCountActivityKeepsQuietOrganizations: an organization with nothing to
// count, or only conversations outside the window, is returned once with a
// NULL status and zero, so the Admin sees that it exists.
func TestCountActivityKeepsQuietOrganizations(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	f.add(t, 1, f.pa1, "stopped", "m", -600)
	got := f.countsOf(t, sqlc.CountActivityByOrganizationParams{})
	want := map[string]map[string]int64{"org-a": {}, "org-b": {}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("counts = %v, want %v", got, want)
	}
}

// TestCountActivityReadableSet: the counts are the complement of
// ListActivity's set. A global grant counts nothing; an organization read
// in full is left out; a project read inside an organization is left out of
// that organization's count only; filtering to one organization intersects.
func TestCountActivityReadableSet(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	f.add(t, 1, f.pa1, "running", "m", 1)
	f.add(t, 2, f.pa2, "running", "m", 2)
	f.add(t, 3, f.pa2, "running", "m", 3)
	f.add(t, 4, f.pb1, "idle", "m", 4)
	one := func(id pgtype.UUID) []pgtype.UUID { return []pgtype.UUID{id} }
	for _, c := range []struct {
		name string
		p    sqlc.CountActivityByOrganizationParams
		want map[string]map[string]int64
	}{
		{"nothing readable", sqlc.CountActivityByOrganizationParams{},
			map[string]map[string]int64{"org-a": {"running": 3}, "org-b": {"idle": 1}}},
		{"all projects", sqlc.CountActivityByOrganizationParams{AllProjects: true}, map[string]map[string]int64{}},
		{"org A read in full", sqlc.CountActivityByOrganizationParams{ReadableOrganizationIds: one(f.orgA)},
			map[string]map[string]int64{"org-b": {"idle": 1}}},
		{"one project of org A", sqlc.CountActivityByOrganizationParams{ReadableProjectIds: one(f.pa2)},
			map[string]map[string]int64{"org-a": {"running": 1}, "org-b": {"idle": 1}}},
		{"every project of org A, one by one", sqlc.CountActivityByOrganizationParams{ReadableProjectIds: []pgtype.UUID{f.pa1, f.pa2}},
			map[string]map[string]int64{"org-a": {}, "org-b": {"idle": 1}}},
		{"narrowed to org B", sqlc.CountActivityByOrganizationParams{OrganizationID: f.orgB},
			map[string]map[string]int64{"org-b": {"idle": 1}}},
		{"narrowed to an organization read in full", sqlc.CountActivityByOrganizationParams{OrganizationID: f.orgA, ReadableOrganizationIds: one(f.orgA)},
			map[string]map[string]int64{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := f.countsOf(t, c.p); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("counts = %v, want %v", got, c.want)
			}
		})
	}
}

// TestListLiveActivityScope: the live conversations the counts cover, by
// the same set: running, queued and idle only, and none the caller reads.
func TestListLiveActivityScope(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	a1 := f.add(t, 1, f.pa1, "running", "m", 1)
	a2 := f.add(t, 2, f.pa2, "idle", "m", 2)
	b1 := f.add(t, 3, f.pb1, "running", "m", 3)
	b2 := f.add(t, 6, f.pb1, "queued", "m", 6)
	f.add(t, 4, f.pa1, "stopped", "m", 4)
	f.add(t, 5, f.pb1, "failed", "m", 5)
	scope := func(p sqlc.ListLiveActivityScopeParams) map[pgtype.UUID]pgtype.UUID {
		t.Helper()
		if p.ReadableOrganizationIds == nil {
			p.ReadableOrganizationIds = []pgtype.UUID{}
		}
		if p.ReadableProjectIds == nil {
			p.ReadableProjectIds = []pgtype.UUID{}
		}
		rows, err := f.q.ListLiveActivityScope(context.Background(), p)
		if err != nil {
			t.Fatalf("ListLiveActivityScope: %v", err)
		}
		out := map[pgtype.UUID]pgtype.UUID{}
		for _, r := range rows {
			out[r.ID] = r.OrganizationID
		}
		return out
	}
	if got, want := scope(sqlc.ListLiveActivityScopeParams{}), (map[pgtype.UUID]pgtype.UUID{a1: f.orgA, a2: f.orgA, b1: f.orgB, b2: f.orgB}); !reflect.DeepEqual(got, want) {
		t.Fatalf("nothing readable: %v, want %v", got, want)
	}
	if got := scope(sqlc.ListLiveActivityScopeParams{AllProjects: true}); len(got) != 0 {
		t.Fatalf("all projects: %v, want none", got)
	}
	if got, want := scope(sqlc.ListLiveActivityScopeParams{ReadableOrganizationIds: []pgtype.UUID{f.orgA}}), (map[pgtype.UUID]pgtype.UUID{b1: f.orgB, b2: f.orgB}); !reflect.DeepEqual(got, want) {
		t.Fatalf("org A read: %v, want %v", got, want)
	}
	if got, want := scope(sqlc.ListLiveActivityScopeParams{ReadableProjectIds: []pgtype.UUID{f.pa1}}), (map[pgtype.UUID]pgtype.UUID{a2: f.orgA, b1: f.orgB, b2: f.orgB}); !reflect.DeepEqual(got, want) {
		t.Fatalf("project pa1 read: %v, want %v", got, want)
	}
	if got, want := scope(sqlc.ListLiveActivityScopeParams{OrganizationID: f.orgB}), (map[pgtype.UUID]pgtype.UUID{b1: f.orgB, b2: f.orgB}); !reflect.DeepEqual(got, want) {
		t.Fatalf("org B only: %v, want %v", got, want)
	}
}
