package server

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"github.com/andrewmyhre/huddle/harness/state"
)

// These tests serve GET /api/v1/activity (IMM-2153) through the real router
// and guard over the session rig's in-memory store. The store's
// ListActivity filters as the SQL does, so a row test means something, but
// the SQL itself, each WHERE term included, is tested against Postgres in
// db/activity_test.go; here each filter is also pinned by the params the
// handler hands the store.

// ListActivity is the activity listing over the rig's maps, filtered and
// ordered as the SQL is.
func (m *memConvDB) ListActivity(_ context.Context, a sqlc.ListActivityParams) ([]sqlc.ListActivityRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.activity = append(m.activity, a)
	if m.failActivity {
		return nil, errStoreDown
	}
	var out []sqlc.ListActivityRow
	for _, c := range m.convs {
		p := m.projects[c.ProjectID]
		o := m.orgs[p.OrganizationID]
		if !slices.Contains(a.Statuses, c.Status) ||
			(!a.AllProjects && !slices.Contains(a.ReadableOrganizationIds, p.OrganizationID) && !slices.Contains(a.ReadableProjectIds, c.ProjectID)) ||
			(a.OrganizationID.Valid && p.OrganizationID != a.OrganizationID) ||
			(a.ProjectID.Valid && c.ProjectID != a.ProjectID) ||
			(a.SessionID.Valid && c.ID != a.SessionID) ||
			(a.Model.Valid && c.Model != a.Model.String) ||
			(a.UpdatedSince.Valid && c.UpdatedAt.Time.Before(a.UpdatedSince.Time)) ||
			(a.Dismissed.Valid && a.Dismissed.Bool != m.dismissedLocked(c)) ||
			(a.Mine && !m.joinedLocked(a.Viewer, c.ID)) {
			continue
		}
		lt, ended := m.lastEndedTurnLocked(c)
		out = append(out, sqlc.ListActivityRow{
			LastTurnEnded: ended, LastTurnSuccess: lt.Success, LastTurnFailure: lt.Failure, LastTurnError: lt.Error,
			ID: c.ID, ProjectID: c.ProjectID, CreatedBy: c.CreatedBy, Title: c.Title, HarnessKind: c.HarnessKind,
			ProviderID: c.ProviderID, ProviderName: c.ProviderName, Model: c.Model, Status: c.Status,
			Summary: c.Summary, CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt, SingleReply: c.SingleReply,
			ProjectSlug: p.Slug, ProjectName: p.Name,
			OrganizationID: o.ID, OrganizationSlug: o.Slug, OrganizationName: o.Name,
			ImageID: c.ImageID, ImageName: m.imageNameLocked(c.ImageID),
			Unread: m.unreadLocked(a.Viewer, c.ID), ParticipantCount: m.participantCountLocked(c.ID),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Time.Equal(out[j].UpdatedAt.Time) {
			return out[i].UpdatedAt.Time.After(out[j].UpdatedAt.Time)
		}
		return uuidString(out[i].ID) < uuidString(out[j].ID)
	})
	lo := min(int(a.RowOffset), len(out))
	hi := min(lo+int(a.RowLimit), len(out))
	return out[lo:hi], nil
}

// lastEndedTurnLocked is the SQL's latest completed turn (IMM-2867): the
// highest-n message of an idle session that is not queued and has a turn
// that completed. m.mu is held.
func (m *memConvDB) lastEndedTurnLocked(c sqlc.Session) (sqlc.SessionMessage, bool) {
	var last sqlc.SessionMessage
	var found bool
	if c.Status != SessionIdle {
		return last, false
	}
	for _, msg := range m.messages[c.ID] {
		if !msg.Queued && msg.TurnID != "" && msg.CompletedAt.Valid && (!found || msg.N > last.N) {
			last, found = msg, true
		}
	}
	return last, found
}

// LastEndedSessionTurn is the SQL's: the latest completed turn of a session.
func (m *memConvDB) LastEndedSessionTurn(_ context.Context, id pgtype.UUID) (sqlc.LastEndedSessionTurnRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.endedTurnReads++
	var last sqlc.SessionMessage
	var found bool
	for _, msg := range m.messages[id] {
		if !msg.Queued && msg.TurnID != "" && msg.CompletedAt.Valid && (!found || msg.N > last.N) {
			last, found = msg, true
		}
	}
	if !found {
		return sqlc.LastEndedSessionTurnRow{}, pgx.ErrNoRows
	}
	return sqlc.LastEndedSessionTurnRow{Success: last.Success, Failure: last.Failure, Error: last.Error}, nil
}

// dismissedLocked is the SQL's dismissed test (IMM-2618): a dismissal not
// older than the session's updated_at. m.mu is held.
func (m *memConvDB) dismissedLocked(c sqlc.Session) bool {
	at, ok := m.dismissals[c.ID]
	return ok && !at.Before(c.UpdatedAt.Time)
}

// unreadKinds are the stored event kinds that make a session unread, as
// the SQL lists them (ListActivity's unread).
var unreadKinds = []string{"message", "turn_completed", "permission_requested", "question_asked", "provider_error"}

// unreadLocked is the SQL's unread: viewer's marker of the session is
// behind a stored event of an unreadKinds kind. m.mu is held.
func (m *memConvDB) unreadLocked(viewer string, id pgtype.UUID) bool {
	marker := m.reads[readKey{viewer, id}]
	for _, e := range m.events[id] {
		if e.Seq > marker && slices.Contains(unreadKinds, e.Kind) {
			return true
		}
	}
	return false
}

// readKey keys the read markers: a person and a session.
type readKey struct {
	user string
	id   pgtype.UUID
}

// UpsertSessionRead is the SQL's: forward only, capped at the last
// stored event, and the first write creates the row.
func (m *memConvDB) UpsertSessionRead(_ context.Context, a sqlc.UpsertSessionReadParams) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failRead {
		return 0, errStoreDown
	}
	var last int64
	for _, e := range m.events[a.SessionID] {
		last = max(last, e.Seq)
	}
	if m.reads == nil {
		m.reads = map[readKey]int64{}
	}
	k := readKey{a.UserID, a.SessionID}
	m.reads[k] = max(m.reads[k], min(a.Seq, last))
	return m.reads[k], nil
}

// ListOpenActivity is ListActivity with the statuses fixed to running,
// queued and idle, counted so a test can tell which query the handler used.
func (m *memConvDB) ListOpenActivity(ctx context.Context, a sqlc.ListOpenActivityParams) ([]sqlc.ListOpenActivityRow, error) {
	m.mu.Lock()
	m.openActivity++
	m.mu.Unlock()
	rows, err := m.ListActivity(ctx, sqlc.ListActivityParams{Statuses: []string{SessionRunning, SessionQueued, SessionIdle}, Viewer: a.Viewer,
		AllProjects: a.AllProjects, ReadableOrganizationIds: a.ReadableOrganizationIds, ReadableProjectIds: a.ReadableProjectIds,
		OrganizationID: a.OrganizationID, ProjectID: a.ProjectID, SessionID: a.SessionID, Model: a.Model,
		UpdatedSince: a.UpdatedSince, Mine: a.Mine, RowOffset: 0, RowLimit: math.MaxInt32})
	// What the handler asked for is recorded, not this unpaged read.
	m.mu.Lock()
	m.activity[len(m.activity)-1].RowOffset, m.activity[len(m.activity)-1].RowLimit = a.RowOffset, a.RowLimit
	m.mu.Unlock()
	// The SQL's two bounded parts (IMM-2538): up to 1000 live rows and the
	// 200 most recent idle ones, live first, then paged.
	var live, idle []sqlc.ListActivityRow
	for _, r := range rows {
		if r.Status == SessionIdle {
			idle = append(idle, r)
		} else {
			live = append(live, r)
		}
	}
	rows = append(live[:min(len(live), 1000)], idle[:min(len(idle), 200)]...)
	lo := min(int(a.RowOffset), len(rows))
	rows = rows[lo:min(lo+int(a.RowLimit), len(rows))]
	out := make([]sqlc.ListOpenActivityRow, len(rows))
	for i, r := range rows {
		out[i] = sqlc.ListOpenActivityRow(r)
	}
	return out, err
}

// imageNameLocked is the SQL's image join: the catalog row the session
// names, the builtin stock row when it names none, and empty for a row since
// deleted. m.mu is held.
func (m *memConvDB) imageNameLocked(id pgtype.UUID) string {
	if !id.Valid {
		id = stockImageUUID
	}
	return m.catalog[id]
}

// ListRunningActivity is ListActivity with the statuses fixed to running and
// queued, counted so a test can tell which query the handler used.
func (m *memConvDB) ListRunningActivity(ctx context.Context, a sqlc.ListRunningActivityParams) ([]sqlc.ListRunningActivityRow, error) {
	m.mu.Lock()
	m.runningActivity++
	m.mu.Unlock()
	rows, err := m.ListActivity(ctx, sqlc.ListActivityParams{Statuses: []string{SessionRunning, SessionQueued}, Viewer: a.Viewer,
		AllProjects: a.AllProjects, ReadableOrganizationIds: a.ReadableOrganizationIds, ReadableProjectIds: a.ReadableProjectIds,
		OrganizationID: a.OrganizationID, ProjectID: a.ProjectID, SessionID: a.SessionID, Model: a.Model,
		UpdatedSince: a.UpdatedSince, Mine: a.Mine, RowOffset: a.RowOffset, RowLimit: a.RowLimit})
	out := make([]sqlc.ListRunningActivityRow, len(rows))
	for i, r := range rows {
		out[i] = sqlc.ListRunningActivityRow(r)
	}
	return out, err
}

func (m *memConvDB) lastActivity(t *testing.T) sqlc.ListActivityParams {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.activity) == 0 {
		t.Fatal("ListActivity was not called")
	}
	return m.activity[len(m.activity)-1]
}

// activityRig is the session rig with the caller bound as Admin
// globally and Owner of both organizations (the shape migration 000030
// gives the operator, so it reads every project's sessions through
// the Owner bindings, not the global one: IMM-2254), and its two projects
// in two organizations, org-a (project) and org-b (other). bindAs replaces
// the caller's bindings.
type activityRig struct {
	*convAPIRig
	orgA, orgB string
}

func newActivityRig(t *testing.T, plan *sessionPlan) *activityRig {
	t.Helper()
	rig := &activityRig{convAPIRig: newConvAPIRig(t, plan)}
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	rig.db.orgs = map[pgtype.UUID]sqlc.Organization{}
	for i, project := range []string{rig.project, rig.other} {
		org, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		name := string(rune('a' + i))
		rig.db.orgs[org] = sqlc.Organization{ID: org, Slug: "org-" + name, Name: "Org " + strings.ToUpper(name)}
		pid := mustUUID(t, project)
		p := rig.db.projects[pid]
		p.OrganizationID = org
		rig.db.projects[pid] = p
		if i == 0 {
			rig.orgA = uuidString(org)
		} else {
			rig.orgB = uuidString(org)
		}
	}
	rig.bindAs(t, db.Binding{Role: db.AdminRole, Domain: db.Global},
		db.Binding{Role: db.OrganizationOwnerRole, Domain: db.OrganizationDomain(mustUUID(t, rig.orgA))},
		db.Binding{Role: db.OrganizationOwnerRole, Domain: db.OrganizationDomain(mustUUID(t, rig.orgB))})
	return rig
}

// bindAs makes the caller hold exactly bindings, over the real role
// definitions, for the Activity listing's readable set.
func (rig *activityRig) bindAs(t *testing.T, bindings ...db.Binding) {
	t.Helper()
	e, err := db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range bindings {
		if _, err := e.AddGroupingPolicy(testSub, b.Role, b.Domain); err != nil {
			t.Fatal(err)
		}
	}
	rig.api.activity = ActivityAccess{Authorizer: CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}, Roles: CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}}
}

// stored adds a session that is not in flight here, last updated at.
func (rig *activityRig) stored(t *testing.T, project, status, model string, at time.Time) string {
	t.Helper()
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	ts := pgtype.Timestamptz{Time: at, Valid: true}
	rig.db.convs[id] = sqlc.Session{
		ID: id, ProjectID: mustUUID(t, project), CreatedBy: "sub-" + status, Title: "T " + status,
		HarnessKind: LabHarnessClaude, ProviderName: "Claude", Model: model, Status: status,
		CreatedAt: pgtype.Timestamptz{Time: at.Add(-time.Hour), Valid: true}, UpdatedAt: ts, Generation: 1,
	}
	return uuidString(id)
}

// list is GET /api/v1/activity with query, failing unless 200.
func (rig *activityRig) list(t *testing.T, query string) []ActivitySession {
	t.Helper()
	rec := rig.do(t, http.MethodGet, ActivityPath+query, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s%s = %d: %s", ActivityPath, query, rec.Code, rec.Body)
	}
	var out ListActivityOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	return out.Body.Sessions
}

func sessionIDs(ss []ActivitySession) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = s.ID
	}
	return out
}

var activityT0 = time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)

// allStatuses adds one stored session per status, a minute apart, in
// the rig's project, oldest first; it returns their ids by status.
func (rig *activityRig) allStatuses(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	for i, s := range []string{SessionRunning, SessionQueued, SessionIdle, SessionFailed, SessionInterrupted, SessionStopped} {
		out[s] = rig.stored(t, rig.project, s, "claude-test", activityT0.Add(time.Duration(i)*time.Minute))
	}
	return out
}

// TestActivityDefaultIsTheLiveStatuses: with no status filter the store is
// asked for running, queued and idle only, and only those rows come back.
func TestActivityDefaultIsTheLiveStatuses(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	ids := rig.allStatuses(t)
	got := rig.list(t, "")
	// Live first (IMM-2538), each newest first: queued, running, then idle.
	want := []string{ids[SessionQueued], ids[SessionRunning], ids[SessionIdle]}
	if !reflect.DeepEqual(sessionIDs(got), want) {
		t.Fatalf("sessions = %v, want queued, running, then idle %v", sessionIDs(got), want)
	}
	if p := rig.db.lastActivity(t); !reflect.DeepEqual(p.Statuses, []string{SessionRunning, SessionQueued, SessionIdle}) {
		t.Fatalf("statuses = %v, want [running queued idle]", p.Statuses)
	}
}

// TestActivityShowsAQueuedSessionAsQueued (IMM-2413): a session
// stored queued is a live row whose status and state both read queued, it
// is listed by the default filter and by status=queued, and status=running
// leaves it out.
func TestActivityShowsAQueuedSessionAsQueued(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	ids := rig.allStatuses(t)
	got := rig.list(t, "?status=queued")
	if !reflect.DeepEqual(sessionIDs(got), []string{ids[SessionQueued]}) {
		t.Fatalf("status=queued: sessions = %v, want only the queued one", sessionIDs(got))
	}
	if s := got[0]; s.Status != SessionQueued || s.State != SessionQueued {
		t.Errorf("queued row: status %q, state %q, want queued and queued", s.Status, s.State)
	}
	for _, id := range sessionIDs(rig.list(t, "?status=running")) {
		if id == ids[SessionQueued] {
			t.Error("status=running lists the queued session")
		}
	}
	found := false
	for _, id := range sessionIDs(rig.list(t, "")) {
		found = found || id == ids[SessionQueued]
	}
	if !found {
		t.Error("the default filter leaves out the queued session")
	}
}

// TestActivityStatusFilter: a status list replaces the default; a status
// that is not one is 422.
func TestActivityStatusFilter(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	ids := rig.allStatuses(t)
	got := rig.list(t, "?status=failed,stopped")
	want := []string{ids[SessionStopped], ids[SessionFailed]}
	if !reflect.DeepEqual(sessionIDs(got), want) {
		t.Fatalf("sessions = %v, want stopped then failed %v", sessionIDs(got), want)
	}
	if p := rig.db.lastActivity(t); !reflect.DeepEqual(p.Statuses, []string{SessionFailed, SessionStopped}) {
		t.Fatalf("statuses = %v", p.Statuses)
	}
	for _, q := range []string{"?status=waiting", "?status=running,bogus"} {
		if rec := rig.do(t, http.MethodGet, ActivityPath+q, ""); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("GET %s = %d, want 422: %s", q, rec.Code, rec.Body)
		}
	}
}

// TestActivityDismissedFilter (IMM-2618): dismissed=false lists the failed
// and interrupted sessions nobody moved to History, dismissed=true only the
// ones moved, and absent both; a value that is not a bool is 422.
func TestActivityDismissedFilter(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	ids := rig.allStatuses(t)
	var failed pgtype.UUID
	_ = failed.Scan(ids[SessionFailed])
	rig.db.mu.Lock()
	rig.db.dismissals = map[pgtype.UUID]time.Time{failed: activityT0.Add(time.Hour)}
	rig.db.mu.Unlock()
	both := []string{ids[SessionInterrupted], ids[SessionFailed]}
	for _, c := range []struct {
		query string
		want  []string
	}{
		{"?status=failed,interrupted", both},
		{"?status=failed,interrupted&dismissed=false", []string{ids[SessionInterrupted]}},
		{"?status=failed,interrupted&dismissed=true", []string{ids[SessionFailed]}},
	} {
		if got := sessionIDs(rig.list(t, c.query)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s = %v, want %v", c.query, got, c.want)
		}
	}
	if p := rig.db.lastActivity(t); !p.Dismissed.Valid || !p.Dismissed.Bool {
		t.Errorf("dismissed=true reached the store as %+v", p.Dismissed)
	}
	if rec := rig.do(t, http.MethodGet, ActivityPath+"?dismissed=maybe", ""); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("dismissed=maybe = %d, want 422", rec.Code)
	}
}

// TestActivityDismissedSkipsTheFixedStatusQueries: the open-set and
// running-set variants have no dismissed filter, so a request that has one
// goes through ListActivity, and one without still uses the fast variant.
func TestActivityDismissedSkipsTheFixedStatusQueries(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	rig.allStatuses(t)
	rig.list(t, "")
	rig.db.mu.Lock()
	open := rig.db.openActivity
	rig.db.mu.Unlock()
	if open != 1 {
		t.Fatalf("the default read used ListOpenActivity %d times, want 1", open)
	}
	rig.list(t, "?dismissed=false")
	rig.list(t, "?status=running,queued&dismissed=false")
	rig.db.mu.Lock()
	open, running := rig.db.openActivity, rig.db.runningActivity
	rig.db.mu.Unlock()
	if open != 1 || running != 0 {
		t.Errorf("after two reads with dismissed: open variant %d times, running variant %d times, want 1 and 0", open, running)
	}
}

// TestActivityOrganizationFilter: organization_id reaches the store and
// limits the rows to that organization's projects.
func TestActivityOrganizationFilter(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	a := rig.stored(t, rig.project, SessionRunning, "m", activityT0)
	rig.stored(t, rig.other, SessionRunning, "m", activityT0.Add(time.Minute))
	got := rig.list(t, "?organization_id="+rig.orgA)
	if !reflect.DeepEqual(sessionIDs(got), []string{a}) {
		t.Fatalf("sessions = %v, want [%s]", sessionIDs(got), a)
	}
	if p := rig.db.lastActivity(t); uuidString(p.OrganizationID) != rig.orgA || p.ProjectID.Valid {
		t.Fatalf("params = %+v", p)
	}
	if rec := rig.do(t, http.MethodGet, ActivityPath+"?organization_id=org-a", ""); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a slug for organization_id = %d, want 422", rec.Code)
	}
}

// TestActivityNeverListsAnOrganizationTheCallerIsNotIn (IMM-2715): the
// organization filter's All Organizations is this listing with no
// organization_id, and a named organization_id is the same listing
// narrowed. Neither reaches an organization the caller holds no binding in,
// even when that organization is named outright.
func TestActivityNeverListsAnOrganizationTheCallerIsNotIn(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	a := rig.stored(t, rig.project, SessionRunning, "m", activityT0)
	b := rig.stored(t, rig.other, SessionRunning, "m", activityT0.Add(time.Minute))
	orgA := db.OrganizationDomain(mustUUID(t, rig.orgA))
	orgB := db.OrganizationDomain(mustUUID(t, rig.orgB))
	for _, c := range []struct {
		name     string
		bindings []db.Binding
		query    string
		want     []string
	}{
		{"all, member of A only", []db.Binding{{Role: db.OrganizationOwnerRole, Domain: orgA}}, "", []string{a}},
		{"B named, member of A only", []db.Binding{{Role: db.OrganizationOwnerRole, Domain: orgA}}, "?organization_id=" + rig.orgB, nil},
		{"all, member of both", []db.Binding{{Role: db.OrganizationOwnerRole, Domain: orgA}, {Role: db.OrganizationOwnerRole, Domain: orgB}}, "", []string{b, a}},
		{"B named, member of both", []db.Binding{{Role: db.OrganizationOwnerRole, Domain: orgA}, {Role: db.OrganizationOwnerRole, Domain: orgB}}, "?organization_id=" + rig.orgB, []string{b}},
		{"B named, no binding", nil, "?organization_id=" + rig.orgB, nil},
		{"B named, a project binding in A only", []db.Binding{{Role: "Contributor", Domain: rig.project}}, "?organization_id=" + rig.orgB, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig.bindAs(t, c.bindings...)
			got := rig.list(t, c.query)
			if len(got) != len(c.want) || (len(c.want) > 0 && !reflect.DeepEqual(sessionIDs(got), c.want)) {
				t.Fatalf("sessions = %v, want %v", sessionIDs(got), c.want)
			}
		})
	}
}

// TestActivityProjectFilter: project_id reaches the store and limits the
// rows to that project.
func TestActivityProjectFilter(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	rig.stored(t, rig.project, SessionRunning, "m", activityT0)
	b := rig.stored(t, rig.other, SessionIdle, "m", activityT0.Add(-time.Minute))
	got := rig.list(t, "?project_id="+rig.other)
	if !reflect.DeepEqual(sessionIDs(got), []string{b}) {
		t.Fatalf("sessions = %v, want [%s]", sessionIDs(got), b)
	}
	if p := rig.db.lastActivity(t); uuidString(p.ProjectID) != rig.other || p.OrganizationID.Valid {
		t.Fatalf("params = %+v", p)
	}
	if rec := rig.do(t, http.MethodGet, ActivityPath+"?project_id=p0", ""); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a slug for project_id = %d, want 422", rec.Code)
	}
}

// TestActivitySessionFilter: session_id reaches the store and limits the
// rows to that session (the full view's row, IMM-2187), with the other
// filters still applied.
func TestActivitySessionFilter(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	a := rig.stored(t, rig.project, SessionRunning, "m", activityT0)
	b := rig.stored(t, rig.project, SessionStopped, "m", activityT0.Add(-time.Minute))
	got := rig.list(t, "?status=running,idle,failed,interrupted,stopped&session_id="+b)
	if !reflect.DeepEqual(sessionIDs(got), []string{b}) {
		t.Fatalf("sessions = %v, want [%s]", sessionIDs(got), b)
	}
	if p := rig.db.lastActivity(t); uuidString(p.SessionID) != b || p.ProjectID.Valid {
		t.Fatalf("params = %+v", p)
	}
	// The default statuses still apply: a stopped session is not live.
	if got := rig.list(t, "?session_id="+b); len(got) != 0 {
		t.Fatalf("stopped session under the default statuses = %v", sessionIDs(got))
	}
	if got := rig.list(t, "?session_id="+a+"&project_id="+rig.other); len(got) != 0 {
		t.Fatalf("session of another project = %v", sessionIDs(got))
	}
	if rec := rig.do(t, http.MethodGet, ActivityPath+"?session_id=c1", ""); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a non-uuid session_id = %d, want 422", rec.Code)
	}
}

// TestActivityModelFilter: model reaches the store as an exact match.
func TestActivityModelFilter(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	rig.stored(t, rig.project, SessionRunning, "claude-test", activityT0)
	b := rig.stored(t, rig.project, SessionRunning, "qwen3.8:27b", activityT0.Add(-time.Minute))
	got := rig.list(t, "?model="+url.QueryEscape("qwen3.8:27b"))
	if !reflect.DeepEqual(sessionIDs(got), []string{b}) {
		t.Fatalf("sessions = %v, want [%s]", sessionIDs(got), b)
	}
	if p := rig.db.lastActivity(t); p.Model != (pgtype.Text{String: "qwen3.8:27b", Valid: true}) {
		t.Fatalf("model = %+v", p.Model)
	}
	rig.list(t, "")
	if p := rig.db.lastActivity(t); p.Model.Valid || p.UpdatedSince.Valid || p.ProjectID.Valid || p.OrganizationID.Valid || p.SessionID.Valid {
		t.Fatalf("no filter sent, params = %+v", p)
	}
}

// TestActivityUpdatedSinceFilter: updated_since reaches the store, and a
// row updated exactly then is included.
func TestActivityUpdatedSinceFilter(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	rig.stored(t, rig.project, SessionRunning, "m", activityT0.Add(-time.Second))
	b := rig.stored(t, rig.project, SessionRunning, "m", activityT0)
	got := rig.list(t, "?updated_since="+url.QueryEscape(activityT0.Format(time.RFC3339)))
	if !reflect.DeepEqual(sessionIDs(got), []string{b}) {
		t.Fatalf("sessions = %v, want [%s]", sessionIDs(got), b)
	}
	if p := rig.db.lastActivity(t); !p.UpdatedSince.Valid || !p.UpdatedSince.Time.Equal(activityT0) {
		t.Fatalf("updated_since = %+v", p.UpdatedSince)
	}
	if rec := rig.do(t, http.MethodGet, ActivityPath+"?updated_since=yesterday", ""); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("updated_since=yesterday = %d, want 422", rec.Code)
	}
}

// TestActivityFailedWindow (IMM-2647): the Sessions list's failed read, with
// updated_since 24 hours back, lists the failure from 1 hour ago and not the
// one from 25 hours ago, interrupted rows alike, and a dismissed recent one
// not at all. The bound is the stored updated_at, the column a status change
// sets (sessions has no ended_at).
func TestActivityFailedWindow(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	now := activityT0.Add(48 * time.Hour)
	recent := rig.stored(t, rig.project, SessionFailed, "m", now.Add(-time.Hour))
	rig.stored(t, rig.project, SessionFailed, "m", now.Add(-25*time.Hour))
	recentInterrupted := rig.stored(t, rig.project, SessionInterrupted, "m", now.Add(-2*time.Hour))
	rig.stored(t, rig.project, SessionInterrupted, "m", now.Add(-30*time.Hour))
	dismissed := rig.stored(t, rig.project, SessionFailed, "m", now.Add(-3*time.Hour))
	var d pgtype.UUID
	_ = d.Scan(dismissed)
	rig.db.mu.Lock()
	rig.db.dismissals = map[pgtype.UUID]time.Time{d: now}
	rig.db.mu.Unlock()
	q := "?status=failed,interrupted&dismissed=false&updated_since=" + url.QueryEscape(now.Add(-24*time.Hour).Format(time.RFC3339))
	got := sessionIDs(rig.list(t, q))
	want := []string{recent, recentInterrupted}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("sessions = %v, want %v", got, want)
	}
}

// TestActivityPagingNewestFirst: rows come newest first by updated_at, ties
// by id; limit and offset page them and reach the store.
func TestActivityPagingNewestFirst(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	var ids []string
	for i := range 5 {
		ids = append(ids, rig.stored(t, rig.project, SessionIdle, "m", activityT0.Add(time.Duration(i)*time.Minute)))
	}
	slices.Reverse(ids)
	if got := rig.list(t, ""); !reflect.DeepEqual(sessionIDs(got), ids) {
		t.Fatalf("all = %v, want %v", sessionIDs(got), ids)
	}
	if p := rig.db.lastActivity(t); p.RowLimit != 50 || p.RowOffset != 0 {
		t.Fatalf("default page = limit %d offset %d, want 50 0", p.RowLimit, p.RowOffset)
	}
	if got := rig.list(t, "?limit=2&offset=1"); !reflect.DeepEqual(sessionIDs(got), ids[1:3]) {
		t.Fatalf("page = %v, want %v", sessionIDs(got), ids[1:3])
	}
	if p := rig.db.lastActivity(t); p.RowLimit != 2 || p.RowOffset != 1 {
		t.Fatalf("page = limit %d offset %d, want 2 1", p.RowLimit, p.RowOffset)
	}
}

// TestActivityStoredRow: a row not in flight here carries its organization
// and project, its stored fields, state = status with state_since =
// updated_at, never waiting or lost, no sub-agents; a failed one's detail
// is the first error its summary recorded that is not a storage note.
func TestActivityStoredRow(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	id := rig.stored(t, rig.other, SessionFailed, "qwen", activityT0)
	sum, _ := json.Marshal(LabRunSummary{Errors: []string{
		"message 1 was accepted but could not be stored: boom",
		"provider: connection refused", "turn failed: later",
		"3 events could not be stored",
	}, ErrorCount: 4})
	rig.db.mu.Lock()
	c := rig.db.convs[mustUUID(t, id)]
	c.Summary = sum
	rig.db.convs[c.ID] = c
	rig.db.mu.Unlock()
	got := rig.list(t, "?status=failed")
	if len(got) != 1 {
		t.Fatalf("sessions = %+v", got)
	}
	s := got[0]
	want := ActivitySession{
		ID:           id,
		Organization: ActivityRef{ID: rig.orgB, Slug: "org-b", Name: "Org B"},
		Project:      ActivityRef{ID: rig.other, Slug: "p1", Name: "P1"},
		Title:        "T failed", Status: SessionFailed, State: SessionFailed,
		Detail: "provider: connection refused", ProviderName: "Claude", Model: "qwen", CreatedBy: "sub-failed",
		CreatedAt: activityT0.Add(-time.Hour), UpdatedAt: activityT0, StateSince: activityT0,
		SubAgents: []ActivitySubAgent{}, ImageName: "stock",
		ParticipantCount: 1, // no owner row: the token counts as its starter
	}
	s.CreatedAt, s.UpdatedAt, s.StateSince = s.CreatedAt.UTC(), s.UpdatedAt.UTC(), s.StateSince.UTC()
	if !reflect.DeepEqual(s, want) {
		t.Fatalf("row =\n%+v\nwant\n%+v", s, want)
	}
	// Only a failed row carries its errors as detail.
	rig.db.mu.Lock()
	c.Status = SessionStopped
	rig.db.convs[c.ID] = c
	rig.db.mu.Unlock()
	if got := rig.list(t, "?status=stopped"); len(got) != 1 || got[0].Detail != "" {
		t.Fatalf("stopped row = %+v, want no detail", got)
	}
}

// TestActivityStoreFailure: a store error is a 500 that says nothing of it.
func TestActivityStoreFailure(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	rig.db.mu.Lock()
	rig.db.failActivity = true
	rig.db.mu.Unlock()
	rec := rig.do(t, http.MethodGet, ActivityPath, "")
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), errStoreDown.Error()) {
		t.Fatalf("GET = %d: %s", rec.Code, rec.Body)
	}
}

// TestActivityRefusesAProjectToken: a project token is refused, whatever
// its role, though the listing would include its own project.
func TestActivityRefusesAProjectToken(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	rig.stored(t, rig.project, SessionRunning, "m", activityT0)
	for i, role := range []string{"", db.ProjectAgentClientRole} {
		secret := rig.mintRole(t, rig.project, fmt.Sprintf("tok%d", i), role)
		if rec := rig.doBearer(t, "Bearer "+secret, false, http.MethodGet, ActivityPath, ""); rec.Code != http.StatusForbidden {
			t.Errorf("token role %q: GET = %d, want 403: %s", role, rec.Code, rec.Body)
		}
	}
}

// TestActivityListsWhereTheCallerReadsSessions runs the route over the
// real role definitions (IMM-2251, design 2.7): the caller needs only to be
// signed in, and sees the sessions in the projects where its bindings grant
// AgentConversations: Read, by permission and not by membership. Each case
// says which of the rig's two projects (org-a's, then org-b's) it reads.
func TestActivityListsWhereTheCallerReadsSessions(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	a := rig.stored(t, rig.project, SessionRunning, "m", activityT0)
	b := rig.stored(t, rig.other, SessionRunning, "m", activityT0.Add(time.Minute))
	orgA := db.OrganizationDomain(mustUUID(t, rig.orgA))
	orgB := db.OrganizationDomain(mustUUID(t, rig.orgB))
	for _, c := range []struct {
		name     string
		bindings []db.Binding
		want     []string
	}{
		{"no binding", nil, nil},
		{"Contributor in project A", []db.Binding{{Role: "Contributor", Domain: rig.project}}, []string{a}},
		{"Project Manager in project B", []db.Binding{{Role: "Project Manager", Domain: rig.other}}, []string{b}},
		{"Organization Admin of org A", []db.Binding{{Role: db.OrganizationAdminRole, Domain: orgA}}, []string{a}},
		{"Organization Owner of org B", []db.Binding{{Role: db.OrganizationOwnerRole, Domain: orgB}}, []string{b}},
		{"Contributor in A and Organization Manager of B", []db.Binding{{Role: "Contributor", Domain: rig.project}, {Role: db.OrganizationManagerRole, Domain: orgB}}, []string{b, a}},
		{"Provider Manager of org A reads none", []db.Binding{{Role: db.ProviderManagerRole, Domain: orgA}}, nil},
		{"Provider Manager of A with Contributor in B", []db.Binding{{Role: db.ProviderManagerRole, Domain: orgA}, {Role: "Contributor", Domain: rig.other}}, []string{b}},
		{"Workflow Manager globally reads none", []db.Binding{{Role: "Workflow Manager", Domain: db.Global}}, nil},
		{"a binding in a project that no longer exists", []db.Binding{{Role: "Contributor", Domain: "not-a-project"}}, nil},
		// The global Admin operates and does not read (IMM-2254): its global
		// binding lists nothing, and an organization binding lists that
		// organization like anyone's. A global binding of any other role
		// is ignored, so a hand-written one lists nothing either.
		{"Admin globally", []db.Binding{{Role: db.AdminRole, Domain: db.Global}}, nil},
		{"Admin globally and Owner of org A", []db.Binding{{Role: db.AdminRole, Domain: db.Global}, {Role: db.OrganizationOwnerRole, Domain: orgA}}, []string{a}},
		{"Admin globally and Owner of both (the prod shape)", []db.Binding{{Role: db.AdminRole, Domain: db.Global}, {Role: db.OrganizationOwnerRole, Domain: orgA}, {Role: db.OrganizationOwnerRole, Domain: orgB}}, []string{b, a}},
		{"Manager globally (stray)", []db.Binding{{Role: "Manager", Domain: db.Global}}, nil},
		{"Contributor globally (stray)", []db.Binding{{Role: "Contributor", Domain: db.Global}}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig.bindAs(t, c.bindings...)
			got := rig.list(t, "")
			if want := c.want; len(got) != len(want) || (len(want) > 0 && !reflect.DeepEqual(sessionIDs(got), want)) {
				t.Fatalf("sessions = %v, want %v", sessionIDs(got), want)
			}
		})
	}
}

// TestActivityReadableSetReachesTheStore pins the params the handler hands
// the store, so the SQL filter gets the right set: the organizations and
// projects whose binding grants the read, all_projects only for a global
// grant, and empty (never nil) arrays for the rest.
func TestActivityReadableSetReachesTheStore(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	orgB := db.OrganizationDomain(mustUUID(t, rig.orgB))
	rig.bindAs(t,
		db.Binding{Role: "Contributor", Domain: rig.project},
		db.Binding{Role: db.OrganizationAdminRole, Domain: orgB},
		db.Binding{Role: db.ProviderManagerRole, Domain: db.OrganizationDomain(mustUUID(t, rig.orgA))})
	rig.list(t, "")
	p := rig.db.lastActivity(t)
	if p.AllProjects || len(p.ReadableProjectIds) != 1 || uuidString(p.ReadableProjectIds[0]) != rig.project ||
		len(p.ReadableOrganizationIds) != 1 || uuidString(p.ReadableOrganizationIds[0]) != rig.orgB {
		t.Fatalf("params = %+v", p)
	}
	rig.bindAs(t)
	rig.list(t, "")
	if p := rig.db.lastActivity(t); p.AllProjects || p.ReadableOrganizationIds == nil || p.ReadableProjectIds == nil ||
		len(p.ReadableOrganizationIds)+len(p.ReadableProjectIds) != 0 {
		t.Fatalf("no binding: params = %+v, want empty non-nil arrays", p)
	}
	// No global binding grants the read any more (IMM-2254): not the
	// Admin's, and not a stray global Contributor.
	rig.bindAs(t, db.Binding{Role: "Contributor", Domain: db.Global}, db.Binding{Role: db.AdminRole, Domain: db.Global})
	rig.list(t, "")
	if p := rig.db.lastActivity(t); p.AllProjects || len(p.ReadableOrganizationIds)+len(p.ReadableProjectIds) != 0 {
		t.Fatalf("a global binding: params = %+v, want nothing readable", p)
	}
}

// TestActivityFilterIsBeforeTheCap: rows the caller may not read never use
// up the page. Eight newer sessions in an unreadable project, and a limit
// of two, still return the two newest readable sessions; the offset counts
// readable rows only.
func TestActivityFilterIsBeforeTheCap(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	rig.bindAs(t, db.Binding{Role: "Contributor", Domain: rig.project})
	var mine []string
	for i := 0; i < 3; i++ {
		mine = append(mine, rig.stored(t, rig.project, SessionRunning, "m", activityT0.Add(time.Duration(i)*time.Minute)))
	}
	for i := 0; i < 8; i++ {
		rig.stored(t, rig.other, SessionRunning, "m", activityT0.Add(time.Hour+time.Duration(i)*time.Minute))
	}
	if got := rig.list(t, "?limit=2"); !reflect.DeepEqual(sessionIDs(got), []string{mine[2], mine[1]}) {
		t.Fatalf("limit 2 = %v, want the two newest of the caller's own %v", sessionIDs(got), mine)
	}
	if got := rig.list(t, "?limit=2&offset=2"); !reflect.DeepEqual(sessionIDs(got), []string{mine[0]}) {
		t.Fatalf("limit 2 offset 2 = %v, want [%s]", sessionIDs(got), mine[0])
	}
}

// TestActivitySubAgentsAndFiltersFollowTheReadableSet: a live session's
// sub-agents come with its row, so a reader sees them and a caller who
// cannot read the project does not, and the explicit filters intersect
// with the readable set rather than widening it: asking for another
// project or another organization lists nothing.
func TestActivitySubAgentsAndFiltersFollowTheReadableSet(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	rig.bindAs(t, db.Binding{Role: "Contributor", Domain: rig.project})
	conv := rig.create(t, "go")
	s := rig.liveSession(t)
	l := family(t)
	s.mu.Lock()
	s.view = l.view(activityT0.Add(31*time.Second), activityT0.Add(31*time.Second))
	s.mu.Unlock()
	got := rig.list(t, "")
	if len(got) != 1 || got[0].ID != conv.ID || len(got[0].SubAgents) != 3 || !got[0].Attention {
		t.Fatalf("a reader sees %+v, want the live session with its 3 sub-agents and attention", got)
	}
	rig.bindAs(t, db.Binding{Role: "Contributor", Domain: rig.other})
	if got := rig.list(t, ""); len(got) != 0 {
		t.Fatalf("a caller reading only the other project sees %v", sessionIDs(got))
	}
	rig.bindAs(t, db.Binding{Role: "Contributor", Domain: rig.project})
	for _, q := range []string{"?project_id=" + rig.other, "?organization_id=" + rig.orgB, "?session_id=" + uuidString(mustUUID(t, rig.other))} {
		if got := rig.list(t, q); len(got) != 0 {
			t.Errorf("%s lists %v for a caller who cannot read that project", q, sessionIDs(got))
		}
	}
}

// TestActivityAuthorizerFailureHidesTheProject: an error from the
// authorizer on one binding is a denial of that binding, not of the call,
// and a failed read of the bindings is a 500.
func TestActivityAuthorizerFailureHidesTheProject(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	a := rig.stored(t, rig.project, SessionRunning, "m", activityT0)
	rig.stored(t, rig.other, SessionRunning, "m", activityT0.Add(time.Minute))
	rig.bindAs(t, db.Binding{Role: "Contributor", Domain: rig.project}, db.Binding{Role: "Contributor", Domain: rig.other})
	good := rig.api.activity
	rig.api.activity.Authorizer = activityFailAuthorizer{inner: good.Authorizer, failDomain: rig.other}
	if got := rig.list(t, ""); !reflect.DeepEqual(sessionIDs(got), []string{a}) {
		t.Fatalf("sessions = %v, want only [%s]", sessionIDs(got), a)
	}
	rig.api.activity = ActivityAccess{Authorizer: good.Authorizer, Roles: activityFailRoles{}}
	if rec := rig.do(t, http.MethodGet, ActivityPath, ""); rec.Code != http.StatusInternalServerError {
		t.Fatalf("a failed read of the bindings = %d, want 500: %s", rec.Code, rec.Body)
	}
	rig.api.activity = ActivityAccess{}
	if got := rig.list(t, ""); len(got) != 0 {
		t.Fatalf("with no access wired the listing shows %v, want none (fail closed)", sessionIDs(got))
	}
}

type activityFailAuthorizer struct {
	inner      Authorizer
	failDomain string
}

func (f activityFailAuthorizer) Authorize(sub string, scope db.Scope, object, action string) (bool, error) {
	if scope.Project == f.failDomain {
		return false, errStoreDown
	}
	return f.inner.Authorize(sub, scope, object, action)
}

type activityFailRoles struct{}

func (activityFailRoles) RoleBindingsOf(string) ([]db.Binding, error) { return nil, errStoreDown }

// liveTree builds a state.View on the hub's clock from events, each
// applied at the given offset from activityT0.
type liveTree struct {
	tr  *state.Tree
	seq map[string]uint64
}

func newLiveTree() *liveTree {
	tr := state.New(state.Options{})
	tr.Hello(&harnessv1.Hello{HarnessId: "h", HarnessKind: LabHarnessClaude, HarnessVersion: "1"}, activityT0)
	return &liveTree{tr: tr, seq: map[string]uint64{}}
}

func (l *liveTree) apply(t *testing.T, agent string, after time.Duration, kind any) {
	t.Helper()
	l.seq[agent]++
	ev := &harnessv1.AgentEvent{AgentId: agent, Seq: l.seq[agent], At: timestamppb.New(activityT0.Add(after))}
	switch k := kind.(type) {
	case *harnessv1.AgentStarted:
		ev.Kind = &harnessv1.AgentEvent_AgentStarted{AgentStarted: k}
	case *harnessv1.StateChanged:
		ev.Kind = &harnessv1.AgentEvent_StateChanged{StateChanged: k}
	case *harnessv1.AgentFinished:
		ev.Kind = &harnessv1.AgentEvent_AgentFinished{AgentFinished: k}
	case *harnessv1.PermissionRequested:
		ev.Kind = &harnessv1.AgentEvent_PermissionRequested{PermissionRequested: k}
	case *harnessv1.QuestionAsked:
		ev.Kind = &harnessv1.AgentEvent_QuestionAsked{QuestionAsked: k}
	case *harnessv1.BackgroundTasksChanged:
		ev.Kind = &harnessv1.AgentEvent_BackgroundTasksChanged{BackgroundTasksChanged: k}
	default:
		t.Fatalf("liveTree: unknown kind %T", kind)
	}
	if err := l.tr.Apply(ev, activityT0.Add(after)); err != nil {
		t.Fatal(err)
	}
}

// view is the tree as the hub shows it at at, the harness last heard from
// at contact.
func (l *liveTree) view(contact, at time.Time) state.View {
	l.tr.Heartbeat(contact)
	return l.tr.View(at)
}

func (l *liveTree) start(t *testing.T, agent, parent, name string, after time.Duration) {
	t.Helper()
	l.apply(t, agent, after, &harnessv1.AgentStarted{ParentAgentId: parent, Name: name, Model: "claude-haiku"})
}

func (l *liveTree) set(t *testing.T, agent string, s harnessv1.AgentState, after time.Duration) {
	t.Helper()
	l.apply(t, agent, after, &harnessv1.StateChanged{State: s})
}

// background sets the agent's live background tasks (IMM-2926): a shell, a
// monitor, and a workflow of a kind the server names, by the ids given.
func (l *liveTree) background(t *testing.T, agent string, after time.Duration, tasks ...*harnessv1.BackgroundTask) {
	t.Helper()
	l.apply(t, agent, after, &harnessv1.BackgroundTasksChanged{Tasks: tasks})
}

func (l *liveTree) permission(t *testing.T, agent, req, tool, input string, after time.Duration) {
	t.Helper()
	l.apply(t, agent, after, &harnessv1.PermissionRequested{RequestId: req, ToolCallId: "tc-" + req, ToolName: tool, InputJson: input})
}

func (l *liveTree) question(t *testing.T, agent, req, text string, after time.Duration) {
	t.Helper()
	l.apply(t, agent, after, &harnessv1.QuestionAsked{RequestId: req, ToolCallId: "tc-" + req,
		Questions: []*harnessv1.Question{{Question: text, Header: "h", Options: []*harnessv1.QuestionOption{{Label: "a"}}}}})
}

// family is a root agent "main" with three sub-agents: "explore" working,
// "tester" under explore holding a Bash permission request listed at 30s,
// and "plan" finished cleanly.
func family(t *testing.T) *liveTree {
	t.Helper()
	l := newLiveTree()
	l.start(t, "main", "", "root", 0)
	l.set(t, "main", harnessv1.AgentState_WORKING, time.Second)
	l.start(t, "explore", "main", "Explore: find callers", 2*time.Second)
	l.set(t, "explore", harnessv1.AgentState_WORKING, 3*time.Second)
	l.start(t, "tester", "explore", "Test runner", 4*time.Second)
	l.set(t, "tester", harnessv1.AgentState_AWAITING_PERMISSION, 29*time.Second)
	l.permission(t, "tester", "r1", "Bash", `{"command":"go test ./server/...","description":"run"}`, 30*time.Second)
	l.start(t, "plan", "main", "Plan: options", 5*time.Second)
	l.apply(t, "plan", 20*time.Second, &harnessv1.AgentFinished{State: harnessv1.AgentState_STOPPED})
	return l
}

// TestActivityLiveSessionWaitingWithSubAgents is mockup v5's sample c8: a
// session in flight here whose root agent is working while a
// sub-agent holds a permission request. The session is running, not
// waiting, with no detail, but needs attention; the sub-agent is waiting
// with its own command as detail and state_since when the request was
// listed. Sub-agents are listed depth first with their states and times.
func TestActivityLiveSessionWaitingWithSubAgents(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	conv := rig.create(t, "go")
	s := rig.liveSession(t)
	l := family(t)
	s.mu.Lock()
	s.view = l.view(activityT0.Add(31*time.Second), activityT0.Add(31*time.Second))
	s.mu.Unlock()

	got := rig.list(t, "")
	if len(got) != 1 || got[0].ID != conv.ID {
		t.Fatalf("sessions = %+v", got)
	}
	row := got[0]
	if row.Waiting || !row.Attention || row.Lost || row.State != SessionRunning || row.Status != SessionRunning {
		t.Fatalf("row waiting %v attention %v lost %v state %q status %q", row.Waiting, row.Attention, row.Lost, row.State, row.Status)
	}
	if row.Detail != "" {
		t.Fatalf("detail = %q, want none: only the sub-agent waits", row.Detail)
	}
	if !row.StateSince.Equal(row.UpdatedAt) {
		t.Fatalf("state_since = %v, want updated_at %v", row.StateSince, row.UpdatedAt)
	}
	want := []ActivitySubAgent{
		{ID: "explore", ParentID: "main", Name: "Explore: find callers", Model: "claude-haiku", State: SessionRunning, StateSince: activityT0.Add(3 * time.Second)},
		{ID: "tester", ParentID: "explore", Name: "Test runner", Model: "claude-haiku", State: ActivityWaiting,
			Waiting: true, Detail: "Bash: go test ./server/...", StateSince: activityT0.Add(30 * time.Second)},
		{ID: "plan", ParentID: "main", Name: "Plan: options", Model: "claude-haiku", State: ActivityDone, StateSince: activityT0.Add(20 * time.Second)},
	}
	for i := range row.SubAgents {
		row.SubAgents[i].StateSince = row.SubAgents[i].StateSince.UTC()
	}
	if !reflect.DeepEqual(row.SubAgents, want) {
		t.Fatalf("sub_agents =\n%+v\nwant\n%+v", row.SubAgents, want)
	}
}

// TestActivityLiveSessionRootWaiting: a session in flight here whose
// root agent holds a permission request is waiting, with its command as
// detail and state_since when the request was listed.
func TestActivityLiveSessionRootWaiting(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	rig.create(t, "go")
	s := rig.liveSession(t)
	l := newLiveTree()
	l.start(t, "main", "", "root", 0)
	l.set(t, "main", harnessv1.AgentState_AWAITING_PERMISSION, 7*time.Second)
	l.permission(t, "main", "r1", "Bash", `{"command":"pnpm test --run"}`, 8*time.Second)
	s.mu.Lock()
	s.view = l.view(activityT0.Add(9*time.Second), activityT0.Add(9*time.Second))
	s.mu.Unlock()
	row := rig.list(t, "")[0]
	if !row.Waiting || !row.Attention || row.State != ActivityWaiting || row.Lost || row.Detail != "Bash: pnpm test --run" {
		t.Fatalf("row = %+v", row)
	}
	if !row.StateSince.Equal(activityT0.Add(8 * time.Second)) {
		t.Fatalf("state_since = %v, want +8s", row.StateSince)
	}
}

// TestActivityLiveSessionLost: a session in flight here whose harness
// has gone quiet is lost, not waiting (a lost tree offers no request), with
// state_since when it went quiet, and its sub-agents read lost from then.
func TestActivityLiveSessionLost(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	rig.create(t, "go")
	s := rig.liveSession(t)
	l := family(t)
	s.mu.Lock()
	// The last contact was at +30s; ten minutes on it is long lost.
	s.view = l.view(activityT0.Add(30*time.Second), activityT0.Add(10*time.Minute))
	s.mu.Unlock()
	row := rig.list(t, "")[0]
	wentQuiet := activityT0.Add(30*time.Second + state.DefaultLivenessTimeout)
	if !row.Lost || row.Waiting || row.State != ActivityLost || row.Detail != "" {
		t.Fatalf("row lost %v waiting %v state %q detail %q", row.Lost, row.Waiting, row.State, row.Detail)
	}
	if !row.StateSince.Equal(wentQuiet) {
		t.Fatalf("state_since = %v, want %v", row.StateSince, wentQuiet)
	}
	for _, sa := range row.SubAgents {
		wantState := ActivityLost
		if sa.ID == "plan" {
			wantState = ActivityDone
		}
		if sa.State != wantState {
			t.Errorf("sub-agent %s state = %q, want %q", sa.ID, sa.State, wantState)
		}
		if sa.ID != "plan" && !sa.StateSince.Equal(wentQuiet) {
			t.Errorf("sub-agent %s state_since = %v, want %v", sa.ID, sa.StateSince, wentQuiet)
		}
	}
	if len(row.SubAgents) != 3 {
		t.Fatalf("sub_agents = %+v", row.SubAgents)
	}
}

// liveSession waits for the rig's first session to be in flight with
// its harness launched and returns the harness's fake session.
func (rig *activityRig) liveSession(t *testing.T) *fakeLabSession {
	t.Helper()
	var s *fakeLabSession
	waitUntil(t, "the harness launched", func() bool {
		rig.launcher.mu.Lock()
		defer rig.launcher.mu.Unlock()
		if len(rig.launcher.sessions) == 0 {
			return false
		}
		s = rig.launcher.sessions[0]
		return true
	})
	rig.launcher.mu.Lock()
	hello := !rig.launcher.noHello
	rig.launcher.mu.Unlock()
	waitUntil(t, "the run holds its session", func() bool {
		rig.api.runner.mu.Lock()
		defer rig.api.runner.mu.Unlock()
		for _, r := range rig.api.runner.active {
			r.mu.Lock()
			// A harness that says Hello is Starting until the run has read
			// it (IMM-2722), so wait for that before reading a state.
			ok := r.session != nil && (!hello || r.helloed)
			r.mu.Unlock()
			if ok {
				return true
			}
		}
		return false
	})
	return s
}

// TestActivityLiveFrom pins the derivation over the real state machine.
func TestActivityLiveFrom(t *testing.T) {
	t.Parallel()
	scrub := newLabScrubber([]byte("sk-secret-value"))
	now := activityT0.Add(time.Minute)

	t.Run("root and sub-agent each carry their own request", func(t *testing.T) {
		l := newLiveTree()
		l.start(t, "main", "", "root", 0)
		l.start(t, "sub", "main", "sub", time.Second)
		l.permission(t, "sub", "late", "Bash", `{"command":"late"}`, 20*time.Second)
		l.question(t, "main", "early", "Which branch?", 10*time.Second)
		got := activityLiveFrom(l.view(now, now), scrub)
		if !got.waiting || !got.attention || got.detail != "Which branch?" || !got.waitingSince.Equal(activityT0.Add(10*time.Second)) {
			t.Fatalf("got %+v", got)
		}
		// The root's question does not make the sub-agent waiting since then.
		if len(got.subAgents) != 1 || got.subAgents[0].State != ActivityWaiting || !got.subAgents[0].Waiting ||
			got.subAgents[0].Detail != "Bash: late" || !got.subAgents[0].StateSince.Equal(activityT0.Add(20*time.Second)) {
			t.Fatalf("sub = %+v", got.subAgents)
		}
	})

	t.Run("only the root waiting", func(t *testing.T) {
		l := newLiveTree()
		l.start(t, "main", "", "root", 0)
		l.start(t, "sub", "main", "sub", time.Second)
		l.set(t, "sub", harnessv1.AgentState_WORKING, 2*time.Second)
		l.permission(t, "main", "r", "Bash", `{"command":"make"}`, 4*time.Second)
		got := activityLiveFrom(l.view(now, now), scrub)
		if !got.waiting || !got.attention || got.detail != "Bash: make" || !got.waitingSince.Equal(activityT0.Add(4*time.Second)) {
			t.Fatalf("got %+v", got)
		}
		if len(got.subAgents) != 1 {
			t.Fatalf("subs = %+v", got.subAgents)
		}
		if sa := got.subAgents[0]; sa.Waiting || sa.Detail != "" || sa.State != SessionRunning {
			t.Fatalf("sub = %+v", sa)
		}
	})

	t.Run("two waiting sub-agents each carry their own command", func(t *testing.T) {
		l := newLiveTree()
		l.start(t, "main", "", "root", 0)
		l.start(t, "a", "main", "a", time.Second)
		l.start(t, "b", "main", "b", 2*time.Second)
		l.permission(t, "a", "ra", "Bash", `{"command":"pnpm test --run"}`, 5*time.Second)
		l.permission(t, "b", "rb", "Bash", `{"command":"go vet ./..."}`, 6*time.Second)
		got := activityLiveFrom(l.view(now, now), scrub)
		if got.waiting || !got.attention || got.detail != "" {
			t.Fatalf("got %+v, want attention only", got)
		}
		want := map[string]string{"a": "Bash: pnpm test --run", "b": "Bash: go vet ./..."}
		for _, sa := range got.subAgents {
			if !sa.Waiting || sa.Detail != want[sa.ID] {
				t.Errorf("sub %s = %+v, want detail %q", sa.ID, sa, want[sa.ID])
			}
		}
		if len(got.subAgents) != 2 {
			t.Fatalf("subs = %+v", got.subAgents)
		}
	})

	t.Run("nothing open, no attention", func(t *testing.T) {
		l := newLiveTree()
		l.start(t, "main", "", "root", 0)
		l.start(t, "sub", "main", "sub", time.Second)
		if got := activityLiveFrom(l.view(now, now), scrub); got.attention || got.waiting {
			t.Fatalf("got %+v", got)
		}
	})

	t.Run("an answered request waits for nobody", func(t *testing.T) {
		l := newLiveTree()
		l.start(t, "main", "", "root", 0)
		l.set(t, "main", harnessv1.AgentState_IDLE, time.Second)
		l.permission(t, "main", "r1", "Bash", `{"command":"ls"}`, 2*time.Second)
		if !l.tr.AnswerPermission("r1", state.PermissionAnswer{Allow: true}) {
			t.Fatal("could not answer r1")
		}
		if got := activityLiveFrom(l.view(now, now), scrub); got.waiting || got.detail != "" {
			t.Fatalf("got %+v, want not waiting", got)
		}
	})

	t.Run("the earliest of two roots' requests wins", func(t *testing.T) {
		l := newLiveTree()
		l.start(t, "main", "", "root", 0)
		l.start(t, "other", "", "second root", time.Second)
		// The root walked first holds the earlier request, and the later
		// one is applied first, so neither walk nor arrival order decides.
		l.permission(t, "other", "late", "Bash", `{"command":"late"}`, 9*time.Second)
		l.permission(t, "main", "early", "Bash", `{"command":"early"}`, 5*time.Second)
		got := activityLiveFrom(l.view(now, now), scrub)
		if got.detail != "Bash: early" || !got.waitingSince.Equal(activityT0.Add(5*time.Second)) {
			t.Fatalf("got %+v", got)
		}
	})

	t.Run("within one agent the earliest request wins, a question included", func(t *testing.T) {
		l := newLiveTree()
		l.start(t, "main", "", "root", 0)
		l.question(t, "main", "q", "Which file?", 3*time.Second)
		l.permission(t, "main", "p", "Bash", `{"command":"later"}`, 7*time.Second)
		got := activityLiveFrom(l.view(now, now), scrub)
		if got.detail != "Which file?" || !got.waitingSince.Equal(activityT0.Add(3*time.Second)) {
			t.Fatalf("got %+v", got)
		}
	})

	t.Run("an answered question waits for nobody", func(t *testing.T) {
		l := newLiveTree()
		l.start(t, "main", "", "root", 0)
		l.question(t, "main", "q", "Proceed?", 2*time.Second)
		if !l.tr.AnswerQuestion("q", state.QuestionAnswerAudit{Answerer: "u1", At: activityT0.Add(2 * time.Second)}) {
			t.Fatal("could not answer q")
		}
		if got := activityLiveFrom(l.view(now, now), scrub); got.waiting || got.detail != "" {
			t.Fatalf("got %+v, want not waiting", got)
		}
	})

	t.Run("an idle sub-agent holding a question is waiting", func(t *testing.T) {
		l := newLiveTree()
		l.start(t, "main", "", "root", 0)
		l.start(t, "sub", "main", "sub", time.Second)
		l.set(t, "sub", harnessv1.AgentState_IDLE, 2*time.Second)
		l.question(t, "sub", "q", "Proceed?", 3*time.Second)
		got := activityLiveFrom(l.view(now, now), scrub)
		if got.waiting || !got.attention || len(got.subAgents) != 1 || got.subAgents[0].State != ActivityWaiting ||
			got.subAgents[0].Detail != "Proceed?" {
			t.Fatalf("got %+v", got)
		}
	})

	t.Run("the root's background tasks, with kinds, their text redacted, and a sub-agent's not on the row (IMM-2926)", func(t *testing.T) {
		l := newLiveTree()
		l.start(t, "main", "", "root", 0)
		l.set(t, "main", harnessv1.AgentState_IDLE, time.Second)
		l.start(t, "sub", "main", "sub", 2*time.Second)
		at := activityT0.Add(3 * time.Second)
		l.background(t, "main", 3*time.Second,
			&harnessv1.BackgroundTask{TaskId: "t1", Kind: harnessv1.BackgroundTaskKind_BACKGROUND_TASK_KIND_SHELL, Description: "curl -H sk-secret-value host", StartedAt: timestamppb.New(at)},
			&harnessv1.BackgroundTask{TaskId: "t2", Kind: harnessv1.BackgroundTaskKind_BACKGROUND_TASK_KIND_MONITOR, Description: "tail"},
			&harnessv1.BackgroundTask{TaskId: "t3", Kind: harnessv1.BackgroundTaskKind_BACKGROUND_TASK_KIND_AGENT, Description: "review"},
			&harnessv1.BackgroundTask{TaskId: "t4", Kind: harnessv1.BackgroundTaskKind_BACKGROUND_TASK_KIND_WORKFLOW, Description: "wf"},
			&harnessv1.BackgroundTask{TaskId: "t5", Kind: harnessv1.BackgroundTaskKind_BACKGROUND_TASK_KIND_OTHER, Description: "o"},
			&harnessv1.BackgroundTask{TaskId: "t6", Description: "unspecified"})
		l.background(t, "sub", 4*time.Second, &harnessv1.BackgroundTask{TaskId: "sub-t", Kind: harnessv1.BackgroundTaskKind_BACKGROUND_TASK_KIND_SHELL, Description: "x"})
		got := activityLiveFrom(l.view(now, now), scrub)
		want := []BackgroundTask{
			{ID: "t1", Kind: "shell", Description: "curl -H [redacted] host", StartedAt: at},
			{ID: "t2", Kind: "monitor", Description: "tail"},
			{ID: "t3", Kind: "agent", Description: "review"},
			{ID: "t4", Kind: "workflow", Description: "wf"},
			{ID: "t5", Kind: "other", Description: "o"},
			{ID: "t6", Kind: "other", Description: "unspecified"},
		}
		if !reflect.DeepEqual(got.backgroundTasks, want) {
			t.Fatalf("backgroundTasks =\n%+v\nwant\n%+v", got.backgroundTasks, want)
		}
		l.background(t, "main", 5*time.Second)
		if got := activityLiveFrom(l.view(now, now), scrub); len(got.backgroundTasks) != 0 {
			t.Fatalf("after the list emptied: %+v", got.backgroundTasks)
		}
	})

	t.Run("a lost session lists no background task", func(t *testing.T) {
		l := newLiveTree()
		l.start(t, "main", "", "root", 0)
		l.background(t, "main", time.Second, &harnessv1.BackgroundTask{TaskId: "t1", Description: "d"})
		got := activityLiveFrom(l.view(activityT0.Add(time.Second), activityT0.Add(time.Hour)), scrub)
		if !got.lost || len(got.backgroundTasks) != 0 {
			t.Fatalf("lost %v tasks %+v, want lost with none", got.lost, got.backgroundTasks)
		}
	})

	t.Run("sub-agent states", func(t *testing.T) {
		l := newLiveTree()
		l.start(t, "main", "", "root", 0)
		for i, c := range []struct {
			id string
			st harnessv1.AgentState
		}{{"starting", harnessv1.AgentState_STARTING}, {"working", harnessv1.AgentState_WORKING},
			{"idle", harnessv1.AgentState_IDLE}, {"stopped", harnessv1.AgentState_STOPPED}, {"failed", harnessv1.AgentState_FAILED}} {
			l.start(t, c.id, "main", c.id, time.Duration(i+1)*time.Second)
			switch c.st {
			case harnessv1.AgentState_STARTING:
			case harnessv1.AgentState_STOPPED, harnessv1.AgentState_FAILED:
				l.apply(t, c.id, 10*time.Second, &harnessv1.AgentFinished{State: c.st})
			default:
				l.set(t, c.id, c.st, 10*time.Second)
			}
		}
		got := activityLiveFrom(l.view(now, now), scrub)
		states := map[string]string{}
		for _, sa := range got.subAgents {
			states[sa.ID] = sa.State
		}
		want := map[string]string{"starting": SessionRunning, "working": SessionRunning,
			"idle": SessionIdle, "stopped": ActivityDone, "failed": SessionFailed}
		if !reflect.DeepEqual(states, want) || got.waiting || got.lost {
			t.Fatalf("states = %v (waiting %v lost %v), want %v", states, got.waiting, got.lost, want)
		}
	})

	t.Run("the credential is redacted and the detail bounded", func(t *testing.T) {
		l := newLiveTree()
		l.start(t, "main", "", "root", 0)
		l.start(t, "sub", "main", "uses sk-secret-value", time.Second)
		long := strings.Repeat("x", 600)
		l.permission(t, "main", "r1", "Bash", fmt.Sprintf(`{"command":"curl -H sk-secret-value %s"}`, long), 2*time.Second)
		l.question(t, "sub", "q", "Use sk-secret-value? "+long, 3*time.Second)
		got := activityLiveFrom(l.view(now, now), scrub)
		if len(got.subAgents) != 1 {
			t.Fatalf("sub_agents = %+v", got.subAgents)
		}
		sa := got.subAgents[0]
		for _, s := range []string{got.detail, sa.Name, sa.Detail} {
			if strings.Contains(s, "sk-secret-value") {
				t.Fatalf("credential shown: %.60q", s)
			}
		}
		if !strings.HasPrefix(got.detail, "Bash: curl -H "+labRedacted) || len([]rune(got.detail)) != maxActivityDetail {
			t.Fatalf("detail = %.40q (%d characters)", got.detail, len([]rune(got.detail)))
		}
		if !strings.HasPrefix(sa.Detail, "Use "+labRedacted) || len([]rune(sa.Detail)) != maxActivityDetail {
			t.Fatalf("sub detail = %.40q (%d characters)", sa.Detail, len([]rune(sa.Detail)))
		}
	})

	t.Run("clip is at most 500 characters, the mark included", func(t *testing.T) {
		at := strings.Repeat("é", maxActivityDetail)
		if got := clip(at); got != at {
			t.Fatalf("500 characters were clipped to %d", len([]rune(got)))
		}
		over := at + "z"
		got := clip(over)
		if len([]rune(got)) != maxActivityDetail || !strings.HasSuffix(got, clipMark) ||
			got != strings.Repeat("é", maxActivityDetail-len(clipMark))+clipMark {
			t.Fatalf("501 characters clipped to %d: %.20q", len([]rune(got)), got)
		}
	})

	t.Run("a credential escaped inside the input JSON is redacted", func(t *testing.T) {
		quoted := newLabScrubber([]byte(`sk-"quoted"-secret`))
		got := permissionDetail("Edit", `{"old_string":"sk-\"quoted\"-secret"}`, quoted)
		if strings.Contains(got, "quoted") || got != `Edit: {"old_string":"`+labRedacted+`"}` {
			t.Fatalf("got %q", got)
		}
		if got := permissionDetail("Bash", `{"command":"echo sk-\"quoted\"-secret"}`, quoted); got != "Bash: echo "+labRedacted {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("a request without a command shows its input", func(t *testing.T) {
		if got := permissionDetail("Edit", `{"file_path":"a.go"}`, scrub); got != `Edit: {"file_path":"a.go"}` {
			t.Fatalf("got %q", got)
		}
		if got := permissionDetail("Bash", `{"command":"ls -la"}`, scrub); got != "Bash: ls -la" {
			t.Fatalf("got %q", got)
		}
		if got := permissionDetail("WebFetch", `{}`, scrub); got != "WebFetch" {
			t.Fatalf("got %q", got)
		}
	})
}

// TestFailureDetail: the first error that is not one of the runner's
// storage notes, else the first note, else nothing.
func TestFailureDetail(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		errs []string
		want string
	}{
		{nil, ""},
		{[]string{"3 events could not be stored", "boom"}, "boom"},
		{[]string{"2 message or status writes could not be stored", "message 4 was accepted but could not be stored: x", "cause"}, "cause"},
		{[]string{"3 events could not be stored"}, "3 events could not be stored"},
		// Not notes: words before the count, or a different tail.
		{[]string{"tool 3 events could not be stored"}, "tool 3 events could not be stored"},
		{[]string{"3 events could not be stored today", "x"}, "3 events could not be stored today"},
		{[]string{"many events could not be stored", "x"}, "many events could not be stored"},
		{[]string{"tool call 2 was accepted but could not be stored", "x"}, "tool call 2 was accepted but could not be stored"},
		{[]string{"message too long for the provider", "x"}, "message too long for the provider"},
	} {
		if got := failureDetail(c.errs); got != c.want {
			t.Errorf("failureDetail(%q) = %q, want %q", c.errs, got, c.want)
		}
	}
}

// TestActivityOpenListPutsLiveRowsFirst (IMM-2538): a running session
// older than every idle one is listed before them, and a page of one holds
// it. The fake mirrors the SQL (db/readmarker_test.go pins that against
// Postgres), so this pins that the handler hands the page bounds to the
// query and returns the rows in its order rather than sorting them again.
func TestActivityOpenListPutsLiveRowsFirst(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	stale := rig.stored(t, rig.project, SessionRunning, "m", activityT0)
	idleNew := rig.stored(t, rig.project, SessionIdle, "m", activityT0.Add(2*time.Hour))
	idleOld := rig.stored(t, rig.project, SessionIdle, "m", activityT0.Add(time.Hour))
	if got, want := sessionIDs(rig.list(t, "")), []string{stale, idleNew, idleOld}; !reflect.DeepEqual(got, want) {
		t.Errorf("sessions = %v, want the running one first, then idle newest first %v", got, want)
	}
	if got := sessionIDs(rig.list(t, "?limit=1")); !reflect.DeepEqual(got, []string{stale}) {
		t.Errorf("page of one = %v, want the running one", got)
	}
}
