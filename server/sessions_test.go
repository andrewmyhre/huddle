package server

import (
	"fmt"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/andrewmyhre/huddle/db"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// The Sessions dashboard's listing (IMM-2495, epic IMM-2494) is the
// Activity route asked for the running sessions:
// GET /api/v1/activity?status=running,queued. These tests run that exact
// call through the real router, guard and role definitions, so they pin
// what the dashboard relies on: two organizations, a project the caller
// reads and one it does not, the status filter, the order, every field a
// row shows, the Admin getting nothing and a project token refused.

// sessionsQuery is the dashboard's call: a turn in progress (running, which
// is also every session waiting on a person, since a prompt or a
// question is open only mid-turn) or waiting for its provider's slot
// (queued). idle is between turns, so it is not listed.
const sessionsQuery = "?status=running,queued&limit=200"

// setImage makes session id run catalog image image.
func (rig *activityRig) setImage(t *testing.T, id, image string) {
	t.Helper()
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	c := rig.db.convs[mustUUID(t, id)]
	c.ImageID = mustUUID(t, image)
	rig.db.convs[c.ID] = c
}

func TestSessionsListsRunningSessionsWhereTheCallerReads(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	golang, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	gone, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	rig.db.mu.Lock()
	rig.db.catalog[golang] = "golang"
	rig.db.mu.Unlock()

	// org-a's project (rig.project) is the one the Contributor reads;
	// org-b's (rig.other) is not.
	running := rig.stored(t, rig.project, SessionRunning, "claude-opus", activityT0)
	rig.setImage(t, running, uuidString(golang))
	deleted := rig.stored(t, rig.project, SessionRunning, "m", activityT0.Add(time.Minute))
	rig.setImage(t, deleted, uuidString(gone))
	queued := rig.stored(t, rig.project, SessionQueued, "m", activityT0.Add(2*time.Minute))
	rig.stored(t, rig.project, SessionIdle, "m", activityT0.Add(3*time.Minute))
	rig.stored(t, rig.project, SessionStopped, "m", activityT0.Add(4*time.Minute))
	rig.stored(t, rig.project, SessionFailed, "m", activityT0.Add(5*time.Minute))
	rig.stored(t, rig.project, SessionInterrupted, "m", activityT0.Add(6*time.Minute))
	otherRunning := rig.stored(t, rig.other, SessionRunning, "m", activityT0.Add(7*time.Minute))

	orgA := db.OrganizationDomain(mustUUID(t, rig.orgA))
	orgB := db.OrganizationDomain(mustUUID(t, rig.orgB))
	mine := []string{queued, deleted, running}
	for _, c := range []struct {
		name     string
		bindings []db.Binding
		want     []string
	}{
		{"Contributor in org-a's project", []db.Binding{{Role: "Contributor", Domain: rig.project}}, mine},
		{"and Owner of org-b", []db.Binding{{Role: "Contributor", Domain: rig.project}, {Role: db.OrganizationOwnerRole, Domain: orgB}},
			append([]string{otherRunning}, mine...)},
		{"Organization Manager of org-a", []db.Binding{{Role: db.OrganizationManagerRole, Domain: orgA}}, mine},
		{"Provider Manager of both reads none", []db.Binding{{Role: db.ProviderManagerRole, Domain: orgA}, {Role: db.ProviderManagerRole, Domain: orgB}}, nil},
		{"Admin globally gets none", []db.Binding{{Role: db.AdminRole, Domain: db.Global}}, nil},
		{"Admin globally and Contributor in org-a's project", []db.Binding{{Role: db.AdminRole, Domain: db.Global}, {Role: "Contributor", Domain: rig.project}}, mine},
		{"no binding", nil, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig.bindAs(t, c.bindings...)
			got := rig.list(t, sessionsQuery)
			if len(got) != len(c.want) || (len(c.want) > 0 && !reflect.DeepEqual(sessionIDs(got), c.want)) {
				t.Fatalf("sessions = %v, want %v", sessionIDs(got), c.want)
			}
		})
	}

	// Every field a row of the dashboard shows comes with the row, so the
	// UI makes no second call per row.
	rig.bindAs(t, db.Binding{Role: "Contributor", Domain: rig.project})
	got := rig.list(t, sessionsQuery)
	if len(got) != 3 {
		t.Fatalf("sessions = %v", sessionIDs(got))
	}
	row := got[2]
	img := uuidString(golang)
	want := ActivitySession{
		ID:           running,
		Organization: ActivityRef{ID: rig.orgA, Slug: "org-a", Name: "Org A"},
		Project:      ActivityRef{ID: rig.project, Slug: "p0", Name: "P0"},
		Title:        "T running", Status: SessionRunning, State: SessionRunning,
		ProviderName: "Claude", Model: "claude-opus", CreatedBy: "sub-running",
		ImageID: &img, ImageName: "golang",
		CreatedAt: activityT0.Add(-time.Hour), UpdatedAt: activityT0, StateSince: activityT0,
		SubAgents: []ActivitySubAgent{}, ParticipantCount: 1, // no owner row: the token counts as its starter
	}
	row.CreatedAt, row.UpdatedAt, row.StateSince = row.CreatedAt.UTC(), row.UpdatedAt.UTC(), row.StateSince.UTC()
	if !reflect.DeepEqual(row, want) {
		t.Fatalf("row =\n%+v\nwant\n%+v", row, want)
	}
	// A session from before images runs the stock image; one whose
	// image was deleted from the catalog keeps its id and has no name.
	if q := got[0]; q.ImageID != nil || q.ImageName != "stock" || q.Status != SessionQueued || q.State != SessionQueued {
		t.Errorf("queued row: image %v %q, status %q, state %q; want no id, stock, queued, queued", q.ImageID, q.ImageName, q.Status, q.State)
	}
	if d := got[1]; d.ImageID == nil || *d.ImageID != uuidString(gone) || d.ImageName != "" {
		t.Errorf("deleted image row: image %v %q, want %s and no name", d.ImageID, d.ImageName, uuidString(gone))
	}
	if p := rig.db.lastActivity(t); !reflect.DeepEqual(p.Statuses, []string{SessionRunning, SessionQueued}) || p.RowLimit != 200 {
		t.Errorf("store params: statuses %v limit %d, want [running queued] 200", p.Statuses, p.RowLimit)
	}
}

// TestSessionsUseTheRunningQuery: the dashboard's status set, in either
// order, is read by ListRunningActivity, whose generic plan keeps the status
// index; any other set by ListActivity.
func TestSessionsUseTheRunningQuery(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	for _, c := range []struct {
		query string
		want  int
	}{
		{sessionsQuery, 1},
		{"?status=queued,running", 1},
		{"?status=running", 0},
		{"?status=running,idle", 0},
		{"?status=queued,idle", 0},
		{"?status=running,running", 0},
		{"?status=running,queued,idle", 0},
		{"", 0},
	} {
		rig.db.mu.Lock()
		rig.db.runningActivity = 0
		rig.db.mu.Unlock()
		rig.list(t, c.query)
		rig.db.mu.Lock()
		got := rig.db.runningActivity
		rig.db.mu.Unlock()
		if got != c.want {
			t.Errorf("GET %q: ListRunningActivity called %d times, want %d", c.query, got, c.want)
		}
	}
}

// TestSessionsRefusesAProjectToken: the dashboard is a person's, across
// projects, and a project token is bound to one project, so it is refused
// (403), whatever its role, though the listing would include its project.
func TestSessionsRefusesAProjectToken(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, nil)
	rig.stored(t, rig.project, SessionRunning, "m", activityT0)
	for i, role := range []string{db.AgentClientRole, db.ProjectAgentClientRole} {
		secret := rig.mintRole(t, rig.project, fmt.Sprintf("tok%d", i), role)
		if rec := rig.doBearer(t, "Bearer "+secret, false, http.MethodGet, ActivityPath+sessionsQuery, ""); rec.Code != http.StatusForbidden {
			t.Errorf("token role %q: GET = %d, want 403: %s", role, rec.Code, rec.Body)
		}
	}
}

// TestSessionsListsASessionWaitingOnAPerson: a session waiting on
// a person is running (its prompt is open mid-turn), so the running filter
// lists it, with state waiting and what it waits for.
func TestSessionsListsASessionWaitingOnAPerson(t *testing.T) {
	t.Parallel()
	rig := newActivityRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	conv := rig.create(t, "go")
	s := rig.liveSession(t)
	l := newLiveTree()
	l.start(t, "main", "", "root", 0)
	l.set(t, "main", harnessv1.AgentState_AWAITING_PERMISSION, 7*time.Second)
	l.permission(t, "main", "r1", "Bash", `{"command":"make deploy"}`, 8*time.Second)
	s.mu.Lock()
	s.view = l.view(activityT0.Add(9*time.Second), activityT0.Add(9*time.Second))
	s.mu.Unlock()
	got := rig.list(t, sessionsQuery)
	if len(got) != 1 || got[0].ID != conv.ID {
		t.Fatalf("sessions = %v, want %s", sessionIDs(got), conv.ID)
	}
	if row := got[0]; row.Status != SessionRunning || row.State != ActivityWaiting || !row.Waiting || row.Detail != "Bash: make deploy" {
		t.Fatalf("row status %q state %q waiting %v detail %q", row.Status, row.State, row.Waiting, row.Detail)
	}
}
