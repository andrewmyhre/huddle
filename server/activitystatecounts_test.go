package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/harness/state"
)

// The listing's counts (IMM-2947): GET /api/v1/activity?counts=true adds the
// number of sessions in each state under the listing's own readable set and
// filters. The store's two methods below follow the SQL, which
// db/activitycounts_test.go tests against Postgres term by term; here each
// filter is also pinned by the counts that come back and by the params the
// handler hands the store.

// inListingScope is ListActivity's WHERE without the status, session and page:
// the readable set and the filters CountActivityByStatus and ListLiveActivityIDs
// share. m.mu is held.
func (m *memConvDB) inListingScope(c sqlc.Session, all bool, orgs, projects []pgtype.UUID, org, project pgtype.UUID, model pgtype.Text, since pgtype.Timestamptz, mine bool, viewer string, dismissed pgtype.Bool) bool {
	p := m.projects[c.ProjectID]
	return !((!all && !slicesContainsUUID(orgs, p.OrganizationID) && !slicesContainsUUID(projects, c.ProjectID)) ||
		(org.Valid && p.OrganizationID != org) ||
		(project.Valid && c.ProjectID != project) ||
		(model.Valid && c.Model != model.String) ||
		(since.Valid && c.UpdatedAt.Time.Before(since.Time)) ||
		(dismissed.Valid && dismissed.Bool != m.dismissedLocked(c)) ||
		(mine && !m.joinedLocked(viewer, c.ID)))
}

// CountActivityByStatus counts the sessions in scope by stored status.
func (m *memConvDB) CountActivityByStatus(_ context.Context, a sqlc.CountActivityByStatusParams) ([]sqlc.CountActivityByStatusRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.statusCounted = append(m.statusCounted, a)
	if m.failActivity {
		return nil, errStoreDown
	}
	totals := map[string]int64{}
	for _, c := range m.convs {
		if m.inListingScope(c, a.AllProjects, a.ReadableOrganizationIds, a.ReadableProjectIds, a.OrganizationID, a.ProjectID, a.Model, a.UpdatedSince, a.Mine, a.Viewer, a.Dismissed) {
			totals[c.Status]++
		}
	}
	var out []sqlc.CountActivityByStatusRow
	for s, n := range totals {
		out = append(out, sqlc.CountActivityByStatusRow{Status: s, Total: n})
	}
	return out, nil
}

// ListLiveActivityIDs lists the running, queued and idle sessions in scope.
func (m *memConvDB) ListLiveActivityIDs(_ context.Context, a sqlc.ListLiveActivityIDsParams) ([]pgtype.UUID, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.liveIDsRead = append(m.liveIDsRead, a)
	if m.failActivity {
		return nil, errStoreDown
	}
	var out []pgtype.UUID
	for _, c := range m.convs {
		if c.Status != SessionRunning && c.Status != SessionQueued && c.Status != SessionIdle {
			continue
		}
		if m.inListingScope(c, a.AllProjects, a.ReadableOrganizationIds, a.ReadableProjectIds, a.OrganizationID, a.ProjectID, a.Model, a.UpdatedSince, a.Mine, a.Viewer, a.Dismissed) {
			out = append(out, c.ID)
		}
	}
	return out, nil
}

// listWithCounts is GET /api/v1/activity with query and counts=true.
func (rig *activityRig) listWithCounts(t *testing.T, query string) ListActivityOutput {
	t.Helper()
	q := "?counts=true"
	if query != "" {
		q += "&" + query
	}
	rec := rig.do(t, http.MethodGet, ActivityPath+q, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s%s = %d: %s", ActivityPath, q, rec.Code, rec.Body)
	}
	var out ListActivityOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	return out
}

// countsOf is the counts of an answer, failing when there are none.
func countsOf(t *testing.T, o ListActivityOutput) ActivityStateCounts {
	t.Helper()
	if o.Body.Counts == nil {
		t.Fatal("the answer carries no counts")
	}
	return *o.Body.Counts
}

// TestActivityStateCountsAreAskedFor: without counts=true the answer has none and
// the store is not asked to count; with it, every status is counted whatever
// the status filter and the page say.
func TestActivityStateCountsAreAskedFor(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	rig.allStatuses(t)
	rig.stored(t, rig.project, SessionStopped, "claude-test", activityT0.Add(time.Hour))
	rec := rig.do(t, http.MethodGet, ActivityPath, "")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"counts"`) {
		t.Fatalf("without counts=true: %d %s", rec.Code, rec.Body)
	}
	if n := len(rig.db.statusCounted) + len(rig.db.liveIDsRead); n != 0 {
		t.Fatalf("the store counted %d times for a listing that did not ask", n)
	}
	// A narrow status filter and a one-row page do not narrow the counts.
	got := rig.listWithCounts(t, "status=failed&limit=1&offset=0")
	if len(got.Body.Sessions) != 1 {
		t.Fatalf("sessions = %d, want the one-row page", len(got.Body.Sessions))
	}
	if want := (ActivityStateCounts{Running: 1, Queued: 1, Idle: 1, Failed: 1, Interrupted: 1, Stopped: 2}); countsOf(t, got) != want {
		t.Fatalf("counts = %+v, want %+v", countsOf(t, got), want)
	}
	if rig.db.statusCounted[0].Dismissed.Valid || len(rig.db.statusCounted) != 1 || len(rig.db.liveIDsRead) != 1 {
		t.Fatalf("store calls: %+v", rig.db.statusCounted)
	}
}

// TestActivityStateCountsEachFilterNarrows: organization, project, model,
// updated_since, mine and dismissed each narrow the counts on their own, so a
// state's count is the size of the list that state would show under the same
// filters. One session differs from the rest in exactly one respect per filter.
func TestActivityStateCountsEachFilterNarrows(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	second := rig.addProject(t, rig.orgA, "p2")
	base := activityT0.Add(10 * 24 * time.Hour)
	rig.stored(t, rig.project, SessionRunning, "m1", base)
	rig.stored(t, rig.project, SessionRunning, "m2", base)
	rig.stored(t, second, SessionRunning, "m1", base)
	rig.stored(t, rig.other, SessionRunning, "m1", base)
	rig.stored(t, rig.project, SessionRunning, "m1", activityT0)
	failed := rig.stored(t, rig.project, SessionFailed, "m1", base)
	rig.stored(t, rig.project, SessionFailed, "m1", base)
	rig.stored(t, rig.project, SessionStopped, "m1", base)
	rig.db.mu.Lock()
	rig.db.dismissals = map[pgtype.UUID]time.Time{mustUUID(t, failed): base.Add(time.Hour)}
	rig.db.mu.Unlock()
	mineID := mustUUID(t, rig.stored(t, rig.project, SessionIdle, "m1", base))
	rig.db.mu.Lock()
	rig.db.participants = map[readKey]sqlc.SessionParticipant{{testSub, mineID}: {State: ParticipantJoined}}
	rig.db.mu.Unlock()
	since := url.QueryEscape(base.Add(-time.Hour).Format(time.RFC3339))
	for _, c := range []struct {
		name, query string
		want        ActivityStateCounts
	}{
		{"no filter", "", ActivityStateCounts{Running: 5, Idle: 1, Failed: 2, Stopped: 1}},
		{"organization", "organization_id=" + rig.orgA, ActivityStateCounts{Running: 4, Idle: 1, Failed: 2, Stopped: 1}},
		{"project", "project_id=" + second, ActivityStateCounts{Running: 1}},
		{"model", "model=m2", ActivityStateCounts{Running: 1}},
		{"updated_since", "updated_since=" + since, ActivityStateCounts{Running: 4, Idle: 1, Failed: 2, Stopped: 1}},
		{"mine", "mine=true", ActivityStateCounts{Idle: 1}},
		{"dismissed false", "dismissed=false", ActivityStateCounts{Running: 5, Idle: 1, Failed: 1, Stopped: 1}},
		{"dismissed true", "dismissed=true", ActivityStateCounts{Failed: 1}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := countsOf(t, rig.listWithCounts(t, c.query)); got != c.want {
				t.Fatalf("counts = %+v, want %+v", got, c.want)
			}
		})
	}
}

// TestActivityStateCountsRespectTheReadableSet: the counts cover what the listing
// lists and nothing else, for every set of bindings (IMM-2251 permission, by
// project and by organization), stopped history included. A session the caller
// cannot read is in no count, and the global Admin binding alone reads none.
func TestActivityStateCountsRespectTheReadableSet(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	for _, s := range []string{SessionRunning, SessionStopped, SessionFailed} {
		rig.stored(t, rig.project, s, "m", activityT0)
	}
	for _, s := range []string{SessionRunning, SessionRunning, SessionStopped, SessionStopped, SessionStopped} {
		rig.stored(t, rig.other, s, "m", activityT0)
	}
	orgA := db.OrganizationDomain(mustUUID(t, rig.orgA))
	orgB := db.OrganizationDomain(mustUUID(t, rig.orgB))
	a := ActivityStateCounts{Running: 1, Stopped: 1, Failed: 1}
	b := ActivityStateCounts{Running: 2, Stopped: 3}
	both := ActivityStateCounts{Running: 3, Stopped: 4, Failed: 1}
	for _, c := range []struct {
		name     string
		bindings []db.Binding
		want     ActivityStateCounts
	}{
		{"no binding", nil, ActivityStateCounts{}},
		{"Contributor in project A", []db.Binding{{Role: "Contributor", Domain: rig.project}}, a},
		{"Organization Owner of B", []db.Binding{{Role: db.OrganizationOwnerRole, Domain: orgB}}, b},
		{"Owner of A and Contributor in B", []db.Binding{{Role: db.OrganizationOwnerRole, Domain: orgA}, {Role: "Contributor", Domain: rig.other}}, both},
		{"Provider Manager of A reads none", []db.Binding{{Role: db.ProviderManagerRole, Domain: orgA}}, ActivityStateCounts{}},
		{"Admin globally reads none", []db.Binding{{Role: db.AdminRole, Domain: db.Global}}, ActivityStateCounts{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig.bindAs(t, c.bindings...)
			got := rig.listWithCounts(t, "")
			if countsOf(t, got) != c.want {
				t.Fatalf("counts = %+v, want %+v", countsOf(t, got), c.want)
			}
			// The same set the history read answers over: a stopped page names exactly the counted stopped sessions.
			if n := len(rig.list(t, "?status=stopped&limit=200")); n != c.want.Stopped {
				t.Fatalf("stopped history lists %d, counts say %d", n, c.want.Stopped)
			}
		})
	}
}

// TestActivityStateCountsReachTheStore pins the params the handler hands both store
// reads of the counts: the readable set, the viewer and every filter. Status,
// session and page are not among them (the params types have no such field).
func TestActivityStateCountsReachTheStore(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	rig.bindAs(t, db.Binding{Role: "Contributor", Domain: rig.project})
	since := activityT0.Add(time.Hour)
	rig.listWithCounts(t, "organization_id="+rig.orgA+"&project_id="+rig.project+"&model=m&mine=true&dismissed=false&updated_since="+url.QueryEscape(since.Format(time.RFC3339)))
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	a, l := rig.db.statusCounted[0], rig.db.liveIDsRead[0]
	for name, p := range map[string]sqlc.CountActivityByStatusParams{"status read": a, "live read": sqlc.CountActivityByStatusParams(l)} {
		if p.Viewer != testSub || p.AllProjects || len(p.ReadableOrganizationIds) != 0 || len(p.ReadableProjectIds) != 1 || uuidString(p.ReadableProjectIds[0]) != rig.project {
			t.Errorf("%s: readable set or viewer: %+v", name, p)
		}
		if uuidString(p.OrganizationID) != rig.orgA || uuidString(p.ProjectID) != rig.project || p.Model != (pgtype.Text{String: "m", Valid: true}) {
			t.Errorf("%s: filters: %+v", name, p)
		}
		if !p.UpdatedSince.Valid || !p.UpdatedSince.Time.Equal(since) || !p.Mine || p.Dismissed != (pgtype.Bool{Bool: false, Valid: true}) {
			t.Errorf("%s: window, mine or dismissed: %+v", name, p)
		}
	}
}

// TestActivityStateCountsStoreFailure: a store that fails to count fails the
// request with a 500.
func TestActivityStateCountsStoreFailure(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	rig.db.mu.Lock()
	rig.db.failActivity = true
	rig.db.mu.Unlock()
	if rec := rig.do(t, http.MethodGet, ActivityPath+"?counts=true", ""); rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET = %d, want 500: %s", rec.Code, rec.Body)
	}
}

// TestActivityStateCountsLiveStates: the states only the live view knows
// are counted for a session in flight on this server, and agree with the row
// the same request lists: a root holding a request is waiting and needs
// attention, a quiet harness is lost, a plain run is only running.
func TestActivityStateCountsLiveStates(t *testing.T) {
	t.Parallel()
	t.Run("the root waits", func(t *testing.T) {
		rig := newActivityRig(t, &sessionPlan{hang: map[int]bool{1: true}})
		rig.create(t, "go")
		s := rig.liveSession(t)
		l := newLiveTree()
		l.start(t, "main", "", "root", 0)
		l.set(t, "main", harnessv1.AgentState_AWAITING_PERMISSION, 7*time.Second)
		l.permission(t, "main", "r1", "Bash", `{"command":"pnpm test"}`, 8*time.Second)
		s.mu.Lock()
		s.view = l.view(activityT0.Add(9*time.Second), activityT0.Add(9*time.Second))
		s.mu.Unlock()
		got := rig.listWithCounts(t, "")
		if want := (ActivityStateCounts{Running: 1, Waiting: 1, Attention: 1}); countsOf(t, got) != want || !got.Body.Sessions[0].Waiting {
			t.Fatalf("counts = %+v, row waiting %v, want %+v", countsOf(t, got), got.Body.Sessions[0].Waiting, want)
		}
	})
	t.Run("lost", func(t *testing.T) {
		rig := newActivityRig(t, &sessionPlan{hang: map[int]bool{1: true}})
		rig.create(t, "go")
		s := rig.liveSession(t)
		s.mu.Lock()
		s.view = family(t).view(activityT0.Add(30*time.Second), activityT0.Add(30*time.Second+2*state.DefaultLivenessTimeout))
		s.mu.Unlock()
		got := rig.listWithCounts(t, "")
		if want := (ActivityStateCounts{Running: 1, Lost: 1}); countsOf(t, got) != want || !got.Body.Sessions[0].Lost {
			t.Fatalf("counts = %+v, row lost %v, want %+v", countsOf(t, got), got.Body.Sessions[0].Lost, want)
		}
	})
	t.Run("a quiet one is only running", func(t *testing.T) {
		rig := newActivityRig(t, &sessionPlan{hang: map[int]bool{1: true}})
		rig.create(t, "go")
		rig.liveSession(t)
		if got := countsOf(t, rig.listWithCounts(t, "")); got != (ActivityStateCounts{Running: 1}) {
			t.Fatalf("counts = %+v, want one running", got)
		}
	})
}
