package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/harness/state"
)

// GET /api/v1/activity/counts (IMM-2252, design 2.7) through the real
// router over the session rig's in-memory store. The store's two
// counting methods follow the SQL, which db/activity_test.go tests against
// Postgres term by term.

// inCountScope reports whether the session c is counted for the
// params, as the SQL's joins decide: not when every project is readable,
// nor when its organization or its project is.
func (m *memConvDB) inCountScope(c sqlc.Session, all bool, orgs, projects []pgtype.UUID, only pgtype.UUID) (sqlc.Organization, bool) {
	p := m.projects[c.ProjectID]
	o := m.orgs[p.OrganizationID]
	if all || slicesContainsUUID(orgs, o.ID) || slicesContainsUUID(projects, c.ProjectID) || (only.Valid && o.ID != only) {
		return o, false
	}
	return o, true
}

func slicesContainsUUID(s []pgtype.UUID, id pgtype.UUID) bool {
	for _, x := range s {
		if x == id {
			return true
		}
	}
	return false
}

// CountActivityByOrganization counts as the SQL does: every organization in
// scope, even one with nothing to count (a NULL status), then a row per
// status, ordered by name, id, status.
func (m *memConvDB) CountActivityByOrganization(_ context.Context, a sqlc.CountActivityByOrganizationParams) ([]sqlc.CountActivityByOrganizationRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.counted = append(m.counted, a)
	if m.failActivity {
		return nil, errStoreDown
	}
	totals := map[pgtype.UUID]map[string]int64{}
	for id := range m.orgs {
		if a.AllProjects || slicesContainsUUID(a.ReadableOrganizationIds, id) || (a.OrganizationID.Valid && a.OrganizationID != id) {
			continue
		}
		totals[id] = map[string]int64{}
	}
	for _, c := range m.convs {
		o, ok := m.inCountScope(c, a.AllProjects, a.ReadableOrganizationIds, a.ReadableProjectIds, a.OrganizationID)
		if !ok {
			continue
		}
		if c.Status == SessionRunning || c.Status == SessionQueued || c.Status == SessionIdle || !c.UpdatedAt.Time.Before(a.UpdatedSince.Time) {
			totals[o.ID][c.Status]++
		}
	}
	var out []sqlc.CountActivityByOrganizationRow
	for id, byStatus := range totals {
		o := m.orgs[id]
		row := sqlc.CountActivityByOrganizationRow{OrganizationID: id, OrganizationSlug: o.Slug, OrganizationName: o.Name}
		if len(byStatus) == 0 {
			out = append(out, row)
		}
		for status, n := range byStatus {
			r := row
			r.Status, r.Total = pgtype.Text{String: status, Valid: true}, n
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].OrganizationName != out[j].OrganizationName {
			return out[i].OrganizationName < out[j].OrganizationName
		}
		if out[i].OrganizationID != out[j].OrganizationID {
			return uuidString(out[i].OrganizationID) < uuidString(out[j].OrganizationID)
		}
		return out[i].Status.String < out[j].Status.String
	})
	return out, nil
}

// ListLiveActivityScope lists the running, queued and idle sessions in scope.
func (m *memConvDB) ListLiveActivityScope(_ context.Context, a sqlc.ListLiveActivityScopeParams) ([]sqlc.ListLiveActivityScopeRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.liveScoped = append(m.liveScoped, a)
	if m.failActivity {
		return nil, errStoreDown
	}
	var out []sqlc.ListLiveActivityScopeRow
	for _, c := range m.convs {
		if c.Status != SessionRunning && c.Status != SessionQueued && c.Status != SessionIdle {
			continue
		}
		if o, ok := m.inCountScope(c, a.AllProjects, a.ReadableOrganizationIds, a.ReadableProjectIds, a.OrganizationID); ok {
			out = append(out, sqlc.ListLiveActivityScopeRow{ID: c.ID, OrganizationID: o.ID})
		}
	}
	return out, nil
}

// grantCounts makes the router's guard grant, or refuse, ActivityCounts:
// Read globally (the Admin's, IMM-2252), whatever the caller's bindings.
func (rig *activityRig) grantCounts(t *testing.T, on bool) {
	t.Helper()
	g := grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead)
	if on {
		g[db.Global+"|ActivityCounts|Read"] = true
	}
	rig.authz.set(g)
}

// counts is GET /api/v1/activity/counts with query, failing unless 200.
func (rig *activityRig) counts(t *testing.T, query string) ActivityCountsOutput {
	t.Helper()
	rec := rig.do(t, http.MethodGet, ActivityCountsPath+query, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s%s = %d: %s", ActivityCountsPath, query, rec.Code, rec.Body)
	}
	var out ActivityCountsOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	return out
}

// byOrg maps an answer's organizations to their counts, by slug.
func byOrg(o ActivityCountsOutput) map[string]ActivityStateCounts {
	out := map[string]ActivityStateCounts{}
	for _, x := range o.Body.Organizations {
		out[x.Slug] = x.Counts
	}
	return out
}

// TestActivityCountsNeedActivityCountsRead: the route answers only for
// ActivityCounts: Read; a caller without it, however many sessions it
// reads, and a project token, get 403 and no body of counts.
func TestActivityCountsNeedActivityCountsRead(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	rig.stored(t, rig.other, SessionRunning, "m", activityT0)
	rig.grantCounts(t, false)
	rec := rig.do(t, http.MethodGet, ActivityCountsPath, "")
	if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "organizations") {
		t.Fatalf("without the permission: GET = %d: %s", rec.Code, rec.Body)
	}
	for i, role := range []string{"", db.ProjectAgentClientRole} {
		secret := rig.mintRole(t, rig.project, fmt.Sprintf("tok%d", i), role)
		if rec := rig.doBearer(t, "Bearer "+secret, false, http.MethodGet, ActivityCountsPath, ""); rec.Code != http.StatusForbidden {
			t.Errorf("token role %q: GET = %d, want 403: %s", role, rec.Code, rec.Body)
		}
	}
	rig.grantCounts(t, true)
	if rec := rig.do(t, http.MethodGet, ActivityCountsPath, ""); rec.Code != http.StatusOK {
		t.Fatalf("with the permission: GET = %d: %s", rec.Code, rec.Body)
	}
}

// TestActivityCountsByState: each status is counted in its own field, from
// the stored status; running, queued and idle at any age, failed, interrupted and
// stopped only inside the window (24 hours by default, updated_since when
// given); organizations come by name, quiet ones with zeros.
func TestActivityCountsByState(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	rig.grantCounts(t, true)
	rig.bindAs(t) // reads nothing, so both organizations are counted
	now := time.Now()
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	for _, s := range []struct {
		project, status string
		at              time.Time
	}{
		{rig.other, SessionRunning, ago(90 * time.Hour)},
		{rig.other, SessionRunning, ago(time.Minute)},
		{rig.other, SessionQueued, ago(80 * time.Hour)},
		{rig.other, SessionIdle, ago(72 * time.Hour)},
		{rig.other, SessionFailed, ago(time.Hour)},
		{rig.other, SessionFailed, ago(30 * time.Hour)},
		{rig.other, SessionInterrupted, ago(2 * time.Hour)},
		{rig.other, SessionStopped, ago(3 * time.Hour)},
		{rig.other, SessionStopped, ago(4 * time.Hour)},
		{rig.other, SessionStopped, ago(25 * time.Hour)},
		{rig.project, SessionStopped, ago(time.Hour)},
	} {
		rig.stored(t, s.project, s.status, "m", s.at)
	}
	got := rig.counts(t, "")
	if names := []string{got.Body.Organizations[0].Name, got.Body.Organizations[1].Name}; len(got.Body.Organizations) != 2 || !reflect.DeepEqual(names, []string{"Org A", "Org B"}) {
		t.Fatalf("organizations = %+v, want Org A then Org B", got.Body.Organizations)
	}
	if d := time.Since(got.Body.AsOf); d < 0 || d > time.Minute {
		t.Fatalf("as_of = %v, want about now", got.Body.AsOf)
	}
	want := map[string]ActivityStateCounts{
		"org-a": {Stopped: 1},
		"org-b": {Running: 2, Queued: 1, Idle: 1, Failed: 1, Interrupted: 1, Stopped: 2},
	}
	if !reflect.DeepEqual(byOrg(got), want) {
		t.Fatalf("counts = %+v, want %+v", byOrg(got), want)
	}
	since := url.QueryEscape(ago(36 * time.Hour).Format(time.RFC3339))
	want["org-b"] = ActivityStateCounts{Running: 2, Queued: 1, Idle: 1, Failed: 2, Interrupted: 1, Stopped: 3}
	if got := rig.counts(t, "?updated_since="+since); !reflect.DeepEqual(byOrg(got), want) {
		t.Fatalf("updated_since: counts = %+v, want %+v", byOrg(got), want)
	}
	want["org-b"] = ActivityStateCounts{Running: 2, Queued: 1, Idle: 1}
	if got := rig.counts(t, "?updated_since="+url.QueryEscape(ago(time.Second).Format(time.RFC3339))); !reflect.DeepEqual(byOrg(got), map[string]ActivityStateCounts{"org-a": {}, "org-b": want["org-b"]}) {
		t.Fatalf("recent updated_since: counts = %+v", byOrg(got))
	}
}

// TestActivityCountsAreTheComplementOfTheListing: for every set of
// bindings, each live session is either a row on /activity or in a count,
// never both and never neither; an organization read in full is not
// returned at all, and in one read in part its readable projects are left
// out of its counts.
func TestActivityCountsAreTheComplementOfTheListing(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	rig.grantCounts(t, true)
	// org-a gets a second project, so a project binding reads only part of it.
	second := rig.addProject(t, rig.orgA, "p2")
	for _, p := range []string{rig.project, second, rig.other} {
		rig.stored(t, p, SessionRunning, "m", activityT0)
		rig.stored(t, p, SessionIdle, "m", activityT0)
	}
	orgA := db.OrganizationDomain(mustUUID(t, rig.orgA))
	orgB := db.OrganizationDomain(mustUUID(t, rig.orgB))
	for _, c := range []struct {
		name     string
		bindings []db.Binding
		// listed is how many live sessions /activity lists; counted what
		// each organization's running plus idle comes to; absent is the
		// organizations that must not be returned.
		listed  int
		counted map[string]int
	}{
		{"nothing", nil, 0, map[string]int{"org-a": 4, "org-b": 2}},
		{"Admin globally and nowhere else reads nothing, so counts all", []db.Binding{{Role: db.AdminRole, Domain: db.Global}}, 0, map[string]int{"org-a": 4, "org-b": 2}},
		{"Admin globally and Owner of B counts A only", []db.Binding{{Role: db.AdminRole, Domain: db.Global}, {Role: db.OrganizationOwnerRole, Domain: orgB}}, 2, map[string]int{"org-a": 4}},
		{"Admin globally and Owner of both counts nothing", []db.Binding{{Role: db.AdminRole, Domain: db.Global}, {Role: db.OrganizationOwnerRole, Domain: orgA}, {Role: db.OrganizationOwnerRole, Domain: orgB}}, 6, map[string]int{}},
		{"Contributor in one project of A", []db.Binding{{Role: "Contributor", Domain: second}}, 2, map[string]int{"org-a": 2, "org-b": 2}},
		{"Organization Manager of A", []db.Binding{{Role: db.OrganizationManagerRole, Domain: orgA}}, 4, map[string]int{"org-b": 2}},
		{"Organization Owner of B and Contributor in A's project", []db.Binding{{Role: db.OrganizationOwnerRole, Domain: orgB}, {Role: "Contributor", Domain: rig.project}}, 4, map[string]int{"org-a": 2}},
		{"Provider Manager of B reads nothing", []db.Binding{{Role: db.ProviderManagerRole, Domain: orgB}}, 0, map[string]int{"org-a": 4, "org-b": 2}},
		{"both organizations", []db.Binding{{Role: db.OrganizationManagerRole, Domain: orgA}, {Role: db.OrganizationManagerRole, Domain: orgB}}, 6, map[string]int{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig.bindAs(t, c.bindings...)
			if got := len(rig.list(t, "")); got != c.listed {
				t.Fatalf("listed = %d, want %d", got, c.listed)
			}
			got := map[string]int{}
			for slug, n := range byOrg(rig.counts(t, "")) {
				got[slug] = n.Running + n.Idle
			}
			// A fully read organization is absent, not zero; one with all of
			// its projects read one by one is present with zero.
			for slug, n := range got {
				if n == 0 {
					delete(got, slug)
				}
			}
			if !reflect.DeepEqual(got, c.counted) {
				t.Fatalf("counted = %v, want %v", got, c.counted)
			}
		})
	}
	rig.bindAs(t, db.Binding{Role: db.OrganizationManagerRole, Domain: orgA})
	for _, o := range rig.counts(t, "").Body.Organizations {
		if o.Slug == "org-a" {
			t.Fatalf("org-a is read in full yet returned: %+v", o)
		}
	}
	rig.bindAs(t, db.Binding{Role: "Contributor", Domain: rig.project}, db.Binding{Role: "Contributor", Domain: second})
	if got := byOrg(rig.counts(t, "")); len(got) != 2 || got["org-a"] != (ActivityStateCounts{}) {
		t.Fatalf("every project of org-a read one by one: counts = %+v, want org-a listed with zeros", got)
	}
}

// addProject adds a project p to org (an id) and returns its id.
func (rig *activityRig) addProject(t *testing.T, org, slug string) string {
	t.Helper()
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	rig.db.projects[id] = sqlc.Project{ID: id, Slug: slug, Name: strings.ToUpper(slug), OrganizationID: mustUUID(t, org)}
	return uuidString(id)
}

// TestActivityCountsReachTheStore pins what the handler hands the store: the
// readable set exactly as /activity gets it, the window's start, and the
// organization filter; a bad organization_id or updated_since is a 422, and
// a store failure a 500 that says nothing of it.
func TestActivityCountsReachTheStore(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	rig.grantCounts(t, true)
	orgB := db.OrganizationDomain(mustUUID(t, rig.orgB))
	rig.bindAs(t, db.Binding{Role: "Contributor", Domain: rig.project}, db.Binding{Role: db.OrganizationAdminRole, Domain: orgB})
	before := time.Now()
	rig.counts(t, "?organization_id="+rig.orgA)
	rig.db.mu.Lock()
	p := rig.db.counted[len(rig.db.counted)-1]
	rig.db.mu.Unlock()
	if p.AllProjects || len(p.ReadableProjectIds) != 1 || uuidString(p.ReadableProjectIds[0]) != rig.project ||
		len(p.ReadableOrganizationIds) != 1 || uuidString(p.ReadableOrganizationIds[0]) != rig.orgB ||
		uuidString(p.OrganizationID) != rig.orgA {
		t.Fatalf("params = %+v", p)
	}
	if lo, hi := before.Add(-24*time.Hour), time.Now().Add(-24*time.Hour); p.UpdatedSince.Time.Before(lo) || p.UpdatedSince.Time.After(hi) {
		t.Fatalf("updated_since = %v, want 24 hours before now (%v to %v)", p.UpdatedSince.Time, lo, hi)
	}
	// The live scope is asked for with the same set and filter.
	rig.db.mu.Lock()
	lp := rig.db.liveScoped[len(rig.db.liveScoped)-1]
	rig.db.mu.Unlock()
	if lp.AllProjects || !reflect.DeepEqual(lp.ReadableOrganizationIds, p.ReadableOrganizationIds) ||
		!reflect.DeepEqual(lp.ReadableProjectIds, p.ReadableProjectIds) || lp.OrganizationID != p.OrganizationID {
		t.Fatalf("live scope params = %+v, want the counts' %+v", lp, p)
	}
	// Nothing is read through a global binding any more (IMM-2254), so the
	// Admin's own and a stray Contributor's exclude nothing from the counts.
	rig.bindAs(t, db.Binding{Role: "Contributor", Domain: db.Global}, db.Binding{Role: db.AdminRole, Domain: db.Global})
	rig.counts(t, "")
	rig.db.mu.Lock()
	p, lp = rig.db.counted[len(rig.db.counted)-1], rig.db.liveScoped[len(rig.db.liveScoped)-1]
	rig.db.mu.Unlock()
	if p.AllProjects || lp.AllProjects || len(p.ReadableOrganizationIds)+len(p.ReadableProjectIds)+len(lp.ReadableOrganizationIds)+len(lp.ReadableProjectIds) != 0 {
		t.Fatalf("a global binding: counts %+v, live scope %+v, want nothing excluded", p, lp)
	}
	rig.bindAs(t)
	rig.counts(t, "")
	rig.db.mu.Lock()
	p = rig.db.counted[len(rig.db.counted)-1]
	rig.db.mu.Unlock()
	if p.ReadableOrganizationIds == nil || p.ReadableProjectIds == nil || p.OrganizationID.Valid {
		t.Fatalf("no binding: params = %+v, want empty non-nil arrays and no organization", p)
	}
	for _, q := range []string{"?organization_id=org-a", "?updated_since=yesterday"} {
		if rec := rig.do(t, http.MethodGet, ActivityCountsPath+q, ""); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("GET %s = %d, want 422: %s", q, rec.Code, rec.Body)
		}
	}
	rig.db.mu.Lock()
	rig.db.failActivity = true
	rig.db.mu.Unlock()
	if rec := rig.do(t, http.MethodGet, ActivityCountsPath, ""); rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), errStoreDown.Error()) {
		t.Fatalf("store down: GET = %d: %s", rec.Code, rec.Body)
	}
}

// TestActivityCountsCarryNoSessionFields: the answer holds only the
// organization's id, slug and name and the counts, and nothing of the
// sessions counted: no title, model, creator, project or id, in the field
// names or the values.
func TestActivityCountsCarryNoSessionFields(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	rig.grantCounts(t, true)
	rig.bindAs(t)
	var ids []string
	for _, status := range []string{SessionRunning, SessionFailed, SessionStopped} {
		ids = append(ids, rig.stored(t, rig.other, status, "secret-model", time.Now()))
	}
	rec := rig.do(t, http.MethodGet, ActivityCountsPath, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d: %s", rec.Code, rec.Body)
	}
	var doc struct {
		AsOf          string                       `json:"as_of"`
		Organizations []map[string]json.RawMessage `json:"organizations"`
		Schema        string                       `json:"$schema"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Organizations) != 2 {
		t.Fatalf("organizations = %v", doc.Organizations)
	}
	for _, o := range doc.Organizations {
		var keys []string
		for k := range o {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if !reflect.DeepEqual(keys, []string{"counts", "id", "name", "slug"}) {
			t.Errorf("organization keys = %v, want counts, id, name, slug", keys)
		}
		var counts map[string]int
		if err := json.Unmarshal(o["counts"], &counts); err != nil {
			t.Fatal(err)
		}
		var names []string
		for k := range counts {
			names = append(names, k)
		}
		sort.Strings(names)
		want := []string{"attention", "failed", "idle", "interrupted", "lost", "queued", "running", "stopped", "stopping", "waiting"}
		if !reflect.DeepEqual(names, want) {
			t.Errorf("count fields = %v, want %v", names, want)
		}
	}
	body := rec.Body.String()
	for _, leak := range append(ids, "secret-model", "T running", "T failed", "sub-running", rig.other, "\"p1\"", "P1") {
		if strings.Contains(body, leak) {
			t.Errorf("the answer carries %q: %s", leak, body)
		}
	}
}

// liveCountsRig is a live session in org-a, with the caller reading only
// org-b's project, so org-a is counted. It returns the rig, the harness's
// fake session, and a function that reads org-a's counts and, with the
// caller briefly bound as a global Contributor, the session's /activity
// row.
func liveCountsRig(t *testing.T) (*activityRig, *fakeLabSession, func() (ActivityStateCounts, ActivitySession)) {
	t.Helper()
	rig := newActivityRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	rig.grantCounts(t, true)
	rig.create(t, "go")
	s := rig.liveSession(t)
	both := func() (ActivityStateCounts, ActivitySession) {
		rig.bindAs(t, db.Binding{Role: db.OrganizationOwnerRole, Domain: db.OrganizationDomain(mustUUID(t, rig.orgA))})
		row := rig.list(t, "")[0]
		rig.bindAs(t, db.Binding{Role: "Contributor", Domain: rig.other})
		return byOrg(rig.counts(t, ""))["org-a"], row
	}
	return rig, s, both
}

// TestActivityCountsLiveStates: the states derived from the live view,
// counted for the sessions in flight on this server, agree with what
// /activity says of the same session: a root agent holding a request is
// waiting and needs attention; a sub-agent's request is attention only;
// a quiet harness is lost and not waiting.
func TestActivityCountsLiveStates(t *testing.T) {
	t.Parallel()
	t.Run("a sub-agent waits", func(t *testing.T) {
		_, s, both := liveCountsRig(t)
		s.mu.Lock()
		s.view = family(t).view(activityT0.Add(31*time.Second), activityT0.Add(31*time.Second))
		s.mu.Unlock()
		got, row := both()
		if want := (ActivityStateCounts{Running: 1, Attention: 1}); got != want || row.Waiting || !row.Attention {
			t.Fatalf("counts = %+v, row waiting %v attention %v, want %+v", got, row.Waiting, row.Attention, want)
		}
	})
	t.Run("the root waits", func(t *testing.T) {
		_, s, both := liveCountsRig(t)
		l := newLiveTree()
		l.start(t, "main", "", "root", 0)
		l.set(t, "main", harnessv1.AgentState_AWAITING_PERMISSION, 7*time.Second)
		l.permission(t, "main", "r1", "Bash", `{"command":"pnpm test"}`, 8*time.Second)
		s.mu.Lock()
		s.view = l.view(activityT0.Add(9*time.Second), activityT0.Add(9*time.Second))
		s.mu.Unlock()
		got, row := both()
		if want := (ActivityStateCounts{Running: 1, Waiting: 1, Attention: 1}); got != want || !row.Waiting {
			t.Fatalf("counts = %+v, row waiting %v, want %+v", got, row.Waiting, want)
		}
	})
	t.Run("lost", func(t *testing.T) {
		_, s, both := liveCountsRig(t)
		s.mu.Lock()
		s.view = family(t).view(activityT0.Add(30*time.Second), activityT0.Add(30*time.Second+2*state.DefaultLivenessTimeout))
		s.mu.Unlock()
		got, row := both()
		if want := (ActivityStateCounts{Running: 1, Lost: 1}); got != want || !row.Lost {
			t.Fatalf("counts = %+v, row lost %v, want %+v", got, row.Lost, want)
		}
	})
	t.Run("lost keeps the attention the view lists", func(t *testing.T) {
		// A real lost tree lists no request, so the view is hand-marked lost
		// while its sub-agent request is still open: the row keeps its
		// attention in the lost case, and so must the count.
		_, s, both := liveCountsRig(t)
		v := family(t).view(activityT0.Add(31*time.Second), activityT0.Add(31*time.Second))
		v.Lost, v.LostSince = true, activityT0.Add(time.Minute)
		s.mu.Lock()
		s.view = v
		s.mu.Unlock()
		got, row := both()
		if want := (ActivityStateCounts{Running: 1, Lost: 1, Attention: 1}); got != want || !row.Lost || !row.Attention {
			t.Fatalf("counts = %+v, row lost %v attention %v, want %+v", got, row.Lost, row.Attention, want)
		}
	})
	t.Run("a session with a quiet view is only running", func(t *testing.T) {
		_, _, both := liveCountsRig(t)
		if got, _ := both(); got != (ActivityStateCounts{Running: 1}) {
			t.Fatalf("counts = %+v, want one running", got)
		}
	})
}

// TestActivityCountsStopping: a stop accepted but not yet final counts as
// stopping, and not as waiting or attention, as the row says.
func TestActivityCountsStopping(t *testing.T) {
	t.Parallel()
	rig, s, both := liveCountsRig(t)
	s.mu.Lock()
	s.view = family(t).view(activityT0.Add(31*time.Second), activityT0.Add(31*time.Second))
	hold := make(chan struct{})
	release := releaseOnce(t, hold)
	s.holdStop = hold
	s.mu.Unlock()
	rig.bindAs(t, db.Binding{Role: db.OrganizationOwnerRole, Domain: db.OrganizationDomain(mustUUID(t, rig.orgA))})
	id := rig.list(t, "")[0].ID
	wait := rig.stopAsync(t, id)
	waitUntil(t, "the row stopping", func() bool { return rig.list(t, "")[0].State == ActivityStopping })
	got, row := both()
	if want := (ActivityStateCounts{Running: 1, Stopping: 1}); got != want || row.Waiting || row.Attention {
		t.Fatalf("counts = %+v, row waiting %v attention %v, want %+v", got, row.Waiting, row.Attention, want)
	}
	release()
	if c := wait(); c != http.StatusOK {
		t.Fatalf("stop = %d", c)
	}
}

// TestActivityCountsStoppingYieldsToLost: a quiet harness being stopped is
// lost and not stopping, as its row says (lost outranks stopping): counted
// once, as lost.
func TestActivityCountsStoppingYieldsToLost(t *testing.T) {
	t.Parallel()
	rig, s, _ := liveCountsRig(t)
	s.mu.Lock()
	s.view = family(t).view(activityT0.Add(30*time.Second), activityT0.Add(10*time.Minute))
	hold := make(chan struct{})
	release := releaseOnce(t, hold)
	s.holdStop = hold
	s.mu.Unlock()
	rig.bindAs(t, db.Binding{Role: db.OrganizationOwnerRole, Domain: db.OrganizationDomain(mustUUID(t, rig.orgA))})
	row := rig.list(t, "")[0]
	wait := rig.stopAsync(t, row.ID)
	waitUntil(t, "the stop reaching the harness", func() bool { return s.stopCount() == 1 })
	if row := rig.list(t, "")[0]; row.State != ActivityLost {
		t.Fatalf("row state = %q, want lost", row.State)
	}
	rig.bindAs(t, db.Binding{Role: "Contributor", Domain: rig.other})
	if got, want := byOrg(rig.counts(t, ""))["org-a"], (ActivityStateCounts{Running: 1, Lost: 1}); got != want {
		t.Fatalf("counts = %+v, want %+v", got, want)
	}
	release()
	wait()
}
