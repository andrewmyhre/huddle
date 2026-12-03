package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The internet egress toggle (IMM-2486) over the in-memory store, through
// the router with the permissions cmd/huddle-go registers it with
// (cmd/huddle-go/projectsecrets_test.go pins them).

func internetPath(project string) string {
	return strings.Replace(ProjectInternetEgressPath, "{"+ProjectIDParam+"}", project, 1)
}

func (rig *egressRig) internet(t *testing.T, method string) (int, ProjectInternetEgress) {
	t.Helper()
	rec := rig.do(t, method, internetPath(rig.project), "")
	var out ProjectInternetEgress
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s: %v: %s", method, err, rec.Body)
		}
	}
	return rec.Code, out
}

// TestProjectInternetEgressToggle: off by default; an Organization Admin
// turns it on and off, every member reads it, and each change (and only a
// change) is one audit row and a log line.
func TestProjectInternetEgressToggle(t *testing.T) {
	t.Parallel()
	rig := newEgressRig(t)
	if code, got := rig.internet(t, http.MethodGet); code != http.StatusOK || got.Enabled || got.EnabledBy != "" || got.EnabledAt != nil {
		t.Fatalf("default = %d %+v, want off", code, got)
	}
	code, got := rig.internet(t, http.MethodPost)
	if code != http.StatusOK || !got.Enabled || got.EnabledBy != testSub || got.EnabledAt == nil || got.EnabledAt.IsZero() {
		t.Fatalf("enable = %d %+v", code, got)
	}
	// Read alone is enough to see it.
	rig.grant(egressRead)
	if code, got := rig.internet(t, http.MethodGet); code != http.StatusOK || !got.Enabled || got.EnabledBy != testSub {
		t.Errorf("a reader read %d %+v", code, got)
	}
	rig.grant(egressRead, egressCreate, egressDelete)
	// On again changes nothing.
	if code, again := rig.internet(t, http.MethodPost); code != http.StatusOK || !again.Enabled || !again.EnabledAt.Equal(*got.EnabledAt) {
		t.Errorf("enable again = %d %+v", code, again)
	}
	// The literal path wins over DELETE .../egress/{entryID}.
	if code, got := rig.internet(t, http.MethodDelete); code != http.StatusOK || got.Enabled {
		t.Fatalf("disable = %d %+v", code, got)
	}
	if code, got := rig.internet(t, http.MethodDelete); code != http.StatusOK || got.Enabled {
		t.Errorf("disable again = %d %+v", code, got)
	}
	if code, got := rig.internet(t, http.MethodGet); code != http.StatusOK || got.Enabled {
		t.Errorf("after disable = %d %+v", code, got)
	}
	want := []string{
		"egress enable " + internetAuditSubject + " " + testSub,
		"egress disable " + internetAuditSubject + " " + testSub,
	}
	if got := rig.auditLines(); !reflect.DeepEqual(got, want) {
		t.Errorf("audit =\n%v\nwant\n%v", got, want)
	}
	logs := rig.logs.String()
	for _, l := range []string{"project internet egress enabled", "project internet egress disabled"} {
		if strings.Count(logs, l) != 1 {
			t.Errorf("log line %q appears %d times, want 1", l, strings.Count(logs, l))
		}
	}
	// The other project was never touched.
	rig.store.mu.Lock()
	n := len(rig.store.internet)
	rig.store.mu.Unlock()
	if n != 0 {
		t.Errorf("%d projects have internet egress after disable", n)
	}
}

// TestProjectInternetEgressPermissions: turning it on needs Create,
// turning it off needs Delete, reading needs Read; a refusal changes
// nothing.
func TestProjectInternetEgressPermissions(t *testing.T) {
	t.Parallel()
	rig := newEgressRig(t)
	rig.grant(egressRead, egressDelete)
	if code, _ := rig.internet(t, http.MethodPost); code != http.StatusForbidden {
		t.Errorf("enable without Create = %d", code)
	}
	rig.grant(egressRead, egressCreate)
	if code, _ := rig.internet(t, http.MethodPost); code != http.StatusOK {
		t.Fatalf("enable with Create = %d", code)
	}
	if code, _ := rig.internet(t, http.MethodDelete); code != http.StatusForbidden {
		t.Errorf("disable without Delete = %d", code)
	}
	rig.grant(egressCreate, egressDelete)
	if code, _ := rig.internet(t, http.MethodGet); code != http.StatusForbidden {
		t.Errorf("read without Read = %d", code)
	}
	if got := len(rig.auditLines()); got != 1 {
		t.Errorf("%d audit rows, want the one enable", got)
	}
	rig.grant(egressRead)
	if code, got := rig.internet(t, http.MethodGet); code != http.StatusOK || !got.Enabled {
		t.Errorf("refused disable turned it off: %d %+v", code, got)
	}
}

// TestProjectInternetEgressAuditFailureStoresNothing: the audit row and
// the toggle commit together.
func TestProjectInternetEgressAuditFailureStoresNothing(t *testing.T) {
	t.Parallel()
	rig := newEgressRig(t)
	rig.store.failAudit = true
	if code, _ := rig.internet(t, http.MethodPost); code != http.StatusInternalServerError {
		t.Errorf("enable with a failing audit = %d", code)
	}
	rig.store.failAudit = false
	if code, got := rig.internet(t, http.MethodGet); code != http.StatusOK || got.Enabled {
		t.Errorf("a failed audit left it on: %d %+v", code, got)
	}
	if code, _ := rig.internet(t, http.MethodPost); code != http.StatusOK {
		t.Fatal("enable")
	}
	rig.store.failAudit = true
	if code, _ := rig.internet(t, http.MethodDelete); code != http.StatusInternalServerError {
		t.Errorf("disable with a failing audit = %d", code)
	}
	rig.store.failAudit = false
	if code, got := rig.internet(t, http.MethodGet); code != http.StatusOK || !got.Enabled {
		t.Errorf("a failed audit turned it off: %d %+v", code, got)
	}
}

// TestProjectInternetEgressUnknownProject: 404 for a project that does not
// exist, on every route.
func TestProjectInternetEgressUnknownProject(t *testing.T) {
	t.Parallel()
	rig := newEgressRig(t)
	ghost := "00000000-0000-4000-8000-0000000000ff"
	rig.authz.set(grantsIn(ghost, egressRead, egressCreate, egressDelete))
	for _, m := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(m, internetPath(ghost), nil)
		req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
		rig.h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s on a missing project = %d: %s", m, rec.Code, rec.Body)
		}
	}
}

// TestLaunchInternetEgress: a launch reads the toggle; a store failure is
// an error (the launch is refused), never a silent off.
func TestLaunchInternetEgress(t *testing.T) {
	t.Parallel()
	rig := newEgressRig(t)
	var project pgtype.UUID
	if err := project.Scan(rig.project); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if on, err := rig.api.LaunchInternetEgress(ctx, project); on || err != nil {
		t.Errorf("default = %v %v, want off", on, err)
	}
	if code, _ := rig.internet(t, http.MethodPost); code != http.StatusOK {
		t.Fatal("enable")
	}
	if on, err := rig.api.LaunchInternetEgress(ctx, project); !on || err != nil {
		t.Errorf("after enable = %v %v, want on", on, err)
	}
	rig.store.failInternet = true
	if _, err := rig.api.LaunchInternetEgress(ctx, project); err == nil {
		t.Error("a store failure read as a setting")
	}
	// No store (the OpenAPI command's API): off.
	if on, err := (&ProjectEgressAPI{}).LaunchInternetEgress(ctx, project); on || err != nil {
		t.Errorf("no store = %v %v", on, err)
	}
}

// TestProjectInternetEgressOverPostgres: migration 000014's table, the
// idempotent queries, the audit rows in the same transaction, the launch
// read and the cascade, over the real test Postgres (CI only).
func TestProjectInternetEgressOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	project, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: project, Slug: "internet-egress", Name: "internet", CreatedBy: testSub, OrganizationID: db.DefaultOrganization()}); err != nil {
		t.Fatal(err)
	}
	a := NewProjectEgressAPI(pool, nil, nil)
	sctx := noteRequestSession(ctx, &Session{UserID: testSub})
	in := &ProjectEgressInput{ProjectID: uuidString(project)}
	if out, err := a.GetInternet(ctx, in); err != nil || out.Body.Enabled {
		t.Fatalf("default = %+v %v", out, err)
	}
	if on, err := a.LaunchInternetEgress(ctx, project); on || err != nil {
		t.Errorf("launch default = %v %v", on, err)
	}
	first, err := a.EnableInternet(sctx, in)
	if err != nil || !first.Body.Enabled || first.Body.EnabledBy != testSub || first.Body.EnabledAt == nil {
		t.Fatalf("enable = %+v %v", first, err)
	}
	again, err := a.EnableInternet(sctx, in)
	if err != nil || !again.Body.Enabled || !again.Body.EnabledAt.Equal(*first.Body.EnabledAt) {
		t.Errorf("enable again = %+v %v", again, err)
	}
	if on, err := a.LaunchInternetEgress(ctx, project); !on || err != nil {
		t.Errorf("launch after enable = %v %v", on, err)
	}
	for i := 0; i < 2; i++ {
		if out, err := a.DisableInternet(sctx, in); err != nil || out.Body.Enabled {
			t.Errorf("disable %d = %+v %v", i, out, err)
		}
	}
	if on, err := a.LaunchInternetEgress(ctx, project); on || err != nil {
		t.Errorf("launch after disable = %v %v", on, err)
	}
	rows, err := q.ListProjectAuditEvents(ctx, sqlc.ListProjectAuditEventsParams{ProjectID: project, Kind: "egress", RowLimit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Action != "disable" || rows[1].Action != "enable" || rows[1].Subject != internetAuditSubject || rows[1].Actor != testSub {
		t.Errorf("audit rows = %+v", rows)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO project_internet_egress (project_id, enabled_by) VALUES ($1, '')", project); err == nil {
		t.Error("the table took an empty enabled_by")
	}
	if _, err := a.EnableInternet(sctx, in); err != nil {
		t.Fatal(err)
	}
	if _, err := q.DeleteProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM project_internet_egress WHERE project_id = $1", project).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("project_internet_egress keeps %d rows of a deleted project", n)
	}
	if _, err := a.EnableInternet(sctx, in); err == nil {
		t.Error("enable in a deleted project succeeded")
	}
}
