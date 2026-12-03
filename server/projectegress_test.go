package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/egress"
	"github.com/andrewmyhre/huddle/harness/runtime"
)

// The project egress allow-list API (IMM-2464) over an in-memory store and
// a fake discovery, through a router with the permissions cmd/huddle-go
// registers the routes with (cmd/huddle-go/projectsecrets_test.go pins
// them). What discovery answers is tested in the egress package; the SQL
// in projectegress_db_test.go, where HUDDLE_TEST_DATABASE_URL is set (CI).

var (
	egressRead   = Permission{Resource: ProjectEgress, Verb: Read}
	egressCreate = Permission{Resource: ProjectEgress, Verb: Create}
	egressDelete = Permission{Resource: ProjectEgress, Verb: Delete}
)

// memEgressStore is projectEgressStore in memory. A transaction works on a
// copy that replaces the state only when fn returns nil, as a rollback
// would leave it.
type memEgressStore struct {
	mu       sync.Mutex
	projects map[pgtype.UUID]sqlc.Project
	// orgNames is each organization's name, for the Admin's project list (IMM-2930).
	orgNames     map[pgtype.UUID]string
	failProjects bool
	rows         []sqlc.ProjectEgress
	audit        []sqlc.ProjectAuditEvent
	// instanceAudit is the instance's audit (IMM-2914).
	instanceAudit []sqlc.InstanceAuditEvent
	// internet is each project's internet egress toggle (IMM-2486), a row
	// meaning on.
	internet map[pgtype.UUID]sqlc.ProjectInternetEgress
	// failAudit makes InsertProjectAuditEvent fail; failList makes
	// ListProjectEgress fail; failInternet makes the internet toggle's
	// reads and writes fail.
	failAudit, failList, failInternet bool
	// failInstanceAudit makes InsertInstanceAuditEvent fail.
	failInstanceAudit bool
}

func (m *memEgressStore) GetProjectInternetEgress(_ context.Context, project pgtype.UUID) (sqlc.ProjectInternetEgress, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return getInternet(m.internet, m.failInternet, project)
}

func getInternet(rows map[pgtype.UUID]sqlc.ProjectInternetEgress, fail bool, project pgtype.UUID) (sqlc.ProjectInternetEgress, error) {
	if fail {
		return sqlc.ProjectInternetEgress{}, errors.New("store down")
	}
	r, ok := rows[project]
	if !ok {
		return r, pgx.ErrNoRows
	}
	return r, nil
}

func (m *memEgressStore) GetProject(_ context.Context, id pgtype.UUID) (sqlc.Project, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.projects[id]
	if !ok {
		return p, pgx.ErrNoRows
	}
	return p, nil
}

// ListAllProjects answers in map order, which Go randomises,
// so only a handler that sorts passes a test that checks the order.
func (m *memEgressStore) ListAllProjects(context.Context) ([]sqlc.ListAllProjectsRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failProjects {
		return nil, errors.New("projects unavailable")
	}
	var rows []sqlc.ListAllProjectsRow
	for id, p := range m.projects {
		rows = append(rows, sqlc.ListAllProjectsRow{ID: id, Name: p.Name, OrganizationID: p.OrganizationID, OrganizationName: m.orgNames[p.OrganizationID]})
	}
	return rows, nil
}

func (m *memEgressStore) ListProjectEgress(_ context.Context, project pgtype.UUID) ([]sqlc.ProjectEgress, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failList {
		return nil, errors.New("store down")
	}
	var out []sqlc.ProjectEgress
	for _, r := range m.rows {
		if r.ProjectID == project {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		if a.Service != b.Service {
			return a.Service < b.Service
		}
		return a.Port < b.Port
	})
	return out, nil
}

func (m *memEgressStore) inTx(_ context.Context, fn func(projectEgressTx) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	tx := &memEgressTx{m: m, rows: append([]sqlc.ProjectEgress(nil), m.rows...), audit: append([]sqlc.ProjectAuditEvent(nil), m.audit...),
		instanceAudit: append([]sqlc.InstanceAuditEvent(nil), m.instanceAudit...), internet: maps.Clone(m.internet)}
	if tx.internet == nil {
		tx.internet = map[pgtype.UUID]sqlc.ProjectInternetEgress{}
	}
	if err := fn(tx); err != nil {
		return err
	}
	m.rows, m.audit, m.instanceAudit, m.internet = tx.rows, tx.audit, tx.instanceAudit, tx.internet
	return nil
}

type memEgressTx struct {
	m     *memEgressStore
	rows  []sqlc.ProjectEgress
	audit []sqlc.ProjectAuditEvent
	// instanceAudit is the transaction's copy of the instance's audit.
	instanceAudit []sqlc.InstanceAuditEvent
	internet      map[pgtype.UUID]sqlc.ProjectInternetEgress
}

func (t *memEgressTx) GetProjectInternetEgress(_ context.Context, project pgtype.UUID) (sqlc.ProjectInternetEgress, error) {
	return getInternet(t.internet, t.m.failInternet, project)
}

func (t *memEgressTx) EnableProjectInternetEgress(_ context.Context, arg sqlc.EnableProjectInternetEgressParams) (sqlc.ProjectInternetEgress, error) {
	if t.m.failInternet {
		return sqlc.ProjectInternetEgress{}, errors.New("store down")
	}
	if _, ok := t.internet[arg.ProjectID]; ok {
		return sqlc.ProjectInternetEgress{}, pgx.ErrNoRows
	}
	r := sqlc.ProjectInternetEgress{ProjectID: arg.ProjectID, EnabledBy: arg.EnabledBy, EnabledAt: pgtype.Timestamptz{Time: time.Now(), Valid: true}}
	t.internet[arg.ProjectID] = r
	return r, nil
}

func (t *memEgressTx) DisableProjectInternetEgress(_ context.Context, project pgtype.UUID) (sqlc.ProjectInternetEgress, error) {
	if t.m.failInternet {
		return sqlc.ProjectInternetEgress{}, errors.New("store down")
	}
	r, ok := t.internet[project]
	if !ok {
		return r, pgx.ErrNoRows
	}
	delete(t.internet, project)
	return r, nil
}

func (t *memEgressTx) LockProjectForEgress(_ context.Context, id pgtype.UUID) (pgtype.UUID, error) {
	if _, ok := t.m.projects[id]; !ok {
		return pgtype.UUID{}, pgx.ErrNoRows
	}
	return id, nil
}

func (t *memEgressTx) CountProjectEgress(_ context.Context, project pgtype.UUID) (int64, error) {
	var n int64
	for _, r := range t.rows {
		if r.ProjectID == project {
			n++
		}
	}
	return n, nil
}

func (t *memEgressTx) InsertProjectEgress(_ context.Context, arg sqlc.InsertProjectEgressParams) (sqlc.ProjectEgress, error) {
	for _, r := range t.rows {
		if r.ProjectID == arg.ProjectID && r.Kind == arg.Kind && r.Namespace == arg.Namespace && r.Service == arg.Service && r.Port == arg.Port &&
			r.Cidr == arg.Cidr && r.Protocol == arg.Protocol && slices.Equal(r.Ports, arg.Ports) && r.FloorGrant == arg.FloorGrant {
			return sqlc.ProjectEgress{}, pgx.ErrNoRows
		}
	}
	row := sqlc.ProjectEgress{ID: arg.ID, ProjectID: arg.ProjectID, Kind: arg.Kind, Namespace: arg.Namespace, Service: arg.Service,
		Port: arg.Port, Cidr: arg.Cidr, Protocol: arg.Protocol, Ports: arg.Ports, FloorGrant: arg.FloorGrant, CreatedBy: arg.CreatedBy, CreatedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true}}
	t.rows = append(t.rows, row)
	return row, nil
}

func (t *memEgressTx) GetProjectEgress(_ context.Context, arg sqlc.GetProjectEgressParams) (sqlc.ProjectEgress, error) {
	for _, r := range t.rows {
		if r.ID == arg.ID && r.ProjectID == arg.ProjectID {
			return r, nil
		}
	}
	return sqlc.ProjectEgress{}, pgx.ErrNoRows
}

func (t *memEgressTx) DeleteProjectEgressGrant(_ context.Context, arg sqlc.DeleteProjectEgressGrantParams) (sqlc.ProjectEgress, error) {
	for i, r := range t.rows {
		if r.ID == arg.ID && r.ProjectID == arg.ProjectID && r.FloorGrant {
			t.rows = append(t.rows[:i:i], t.rows[i+1:]...)
			return r, nil
		}
	}
	return sqlc.ProjectEgress{}, pgx.ErrNoRows
}

func (t *memEgressTx) InsertInstanceAuditEvent(_ context.Context, arg sqlc.InsertInstanceAuditEventParams) error {
	if t.m.failInstanceAudit {
		return errors.New("instance audit write failed")
	}
	t.instanceAudit = append(t.instanceAudit, sqlc.InstanceAuditEvent{ID: arg.ID, Actor: arg.Actor, Kind: arg.Kind,
		Action: arg.Action, Subject: arg.Subject, At: pgtype.Timestamptz{Time: time.Now(), Valid: true}})
	return nil
}

func (t *memEgressTx) DeleteProjectEgress(_ context.Context, arg sqlc.DeleteProjectEgressParams) (sqlc.ProjectEgress, error) {
	for i, r := range t.rows {
		if r.ID == arg.ID && r.ProjectID == arg.ProjectID && !r.FloorGrant {
			t.rows = append(t.rows[:i:i], t.rows[i+1:]...)
			return r, nil
		}
	}
	return sqlc.ProjectEgress{}, pgx.ErrNoRows
}

func (t *memEgressTx) InsertProjectAuditEvent(_ context.Context, arg sqlc.InsertProjectAuditEventParams) error {
	if t.m.failAudit {
		return errors.New("audit write failed")
	}
	t.audit = append(t.audit, sqlc.ProjectAuditEvent{ID: arg.ID, ProjectID: arg.ProjectID, Actor: arg.Actor, Kind: arg.Kind,
		Action: arg.Action, Subject: arg.Subject, At: pgtype.Timestamptz{Time: time.Now(), Valid: true}})
	return nil
}

// fakeTargets is EgressTargets answering what a test sets.
type fakeTargets struct {
	mu sync.Mutex
	// reasons are Check's answers by entry; an entry not in it passes.
	reasons map[egress.Entry]egress.Reason
	// err is Check's and Resolve's error.
	err      error
	res      egress.Resolution
	checked  []egress.Entry
	resolved [][]egress.Entry
}

func (f *fakeTargets) Check(e egress.Entry) (egress.Reason, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checked = append(f.checked, e)
	if f.err != nil {
		return "", f.err
	}
	return f.reasons[e], nil
}

func (f *fakeTargets) Resolve(entries []egress.Entry) (egress.Resolution, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resolved = append(f.resolved, entries)
	if f.err != nil {
		return egress.Resolution{}, f.err
	}
	return f.res, nil
}

func (f *fakeTargets) set(res egress.Resolution, err error) {
	f.mu.Lock()
	f.res, f.err = res, err
	f.mu.Unlock()
}

func (f *fakeTargets) checks() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.checked)
}

type egressRig struct {
	store   *memEgressStore
	targets *fakeTargets
	api     *ProjectEgressAPI
	authz   *domainGrants
	h       http.Handler
	logs    *lockedLog
	project string
	other   string
	// floor is the floor listing's source and changed counts the running
	// sessions' tells (IMM-2914).
	floor   *fakeFloor
	changed atomic.Int32
}

func newEgressRig(t *testing.T) *egressRig {
	t.Helper()
	rig := &egressRig{store: &memEgressStore{projects: map[pgtype.UUID]sqlc.Project{}}, targets: &fakeTargets{}, authz: &domainGrants{}, logs: &lockedLog{}}
	org, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []*string{&rig.project, &rig.other} {
		id, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		rig.store.projects[id] = sqlc.Project{ID: id, OrganizationID: org}
		*p = uuidString(id)
	}
	log := zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.AddSync(rig.logs), zapcore.DebugLevel))
	rig.floor = &fakeFloor{}
	rig.api = &ProjectEgressAPI{store: rig.store, targets: rig.targets, log: log, floorSource: rig.floor,
		egressChanged: func(context.Context, pgtype.UUID) { rig.changed.Add(1) }}
	rig.grant(egressRead, egressCreate, egressDelete)
	r := NewRouter("t", "0").WithAuth(newMemStore(), rig.authz).WithLog(log)
	for _, err := range []error{
		Register(r, op(http.MethodGet, ProjectEgressPath, InProject(egressRead)), rig.api.List),
		Register(r, Operation{Method: http.MethodPost, Path: ProjectEgressPath, Permission: InProject(egressCreate), DefaultStatus: http.StatusCreated}, rig.api.Add),
		Register(r, op(http.MethodDelete, ProjectEgressEntryPath, InProject(egressDelete)), rig.api.Delete),
		Register(r, op(http.MethodGet, ProjectInternetEgressPath, InProject(egressRead)), rig.api.GetInternet),
		Register(r, op(http.MethodPost, ProjectInternetEgressPath, InProject(egressCreate)), rig.api.EnableInternet),
		Register(r, op(http.MethodDelete, ProjectInternetEgressPath, InProject(egressDelete)), rig.api.DisableInternet),
		// The floor grants (IMM-2914): global permissions, held by the Admin only.
		Register(r, op(http.MethodGet, AdminEgressFloorPath, grantPerm(Read)), rig.api.FloorList),
		Register(r, op(http.MethodGet, AdminProjectsPath, grantPerm(Read)), rig.api.ListProjects),
		Register(r, op(http.MethodGet, AdminProjectEgressGrantsPath, grantPerm(Read)), rig.api.ListGrants),
		Register(r, Operation{OperationID: "post-grant", Method: http.MethodPost, Path: AdminProjectEgressGrantsPath, Permission: grantPerm(Create), DefaultStatus: http.StatusCreated}, rig.api.AddGrant),
		Register(r, op(http.MethodDelete, AdminProjectEgressGrantPath, grantPerm(Delete)), rig.api.DeleteGrant),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	rig.h = mustBuild(t, r, log)
	return rig
}

func (rig *egressRig) grant(perms ...Permission) { rig.authz.set(grantsIn(rig.project, perms...)) }

func (rig *egressRig) do(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	rig.h.ServeHTTP(rec, req)
	return rec
}

func egressPath(project string) string {
	return strings.Replace(ProjectEgressPath, "{"+ProjectIDParam+"}", project, 1)
}

func egressEntryPath(project, entry string) string {
	return egressPath(project) + "/" + entry
}

func egressBody(kind, namespace, service string, port int32) string {
	m := map[string]any{"kind": kind, "namespace": namespace}
	if service != "" {
		m["service"] = service
	}
	if port != 0 {
		m["port"] = port
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func (rig *egressRig) add(t *testing.T, kind, namespace, service string, port int32) *httptest.ResponseRecorder {
	t.Helper()
	return rig.do(t, http.MethodPost, egressPath(rig.project), egressBody(kind, namespace, service, port))
}

func (rig *egressRig) list(t *testing.T) []ProjectEgressEntry {
	t.Helper()
	rec := rig.do(t, http.MethodGet, egressPath(rig.project), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d: %s", rec.Code, rec.Body)
	}
	var out ListProjectEgressOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	return out.Body.Entries
}

// auditLines is the store's audit rows as "kind action subject by".
func (rig *egressRig) auditLines() []string {
	rig.store.mu.Lock()
	defer rig.store.mu.Unlock()
	var out []string
	for _, e := range rig.store.audit {
		out = append(out, fmt.Sprintf("%s %s %s %s", e.Kind, e.Action, e.Subject, e.Actor))
	}
	return out
}

func (rig *egressRig) rowCount() int {
	rig.store.mu.Lock()
	defer rig.store.mu.Unlock()
	return len(rig.store.rows)
}

// TestProjectEgressAddListDelete: an Organization Admin adds a namespace, a
// Service and one Service port, every member lists them in order, removing
// one leaves the rest, and each change is one audit row naming the entry
// and who made it.
func TestProjectEgressAddListDelete(t *testing.T) {
	t.Parallel()
	rig := newEgressRig(t)
	var ids []string
	for _, c := range []struct {
		kind, ns, svc string
		port          int32
	}{
		{"service", "media", "tv", 8989},
		{"namespace", "media", "", 0},
		{"service", "media", "movies", 0},
	} {
		rec := rig.add(t, c.kind, c.ns, c.svc, c.port)
		if rec.Code != http.StatusCreated {
			t.Fatalf("add %+v = %d: %s", c, rec.Code, rec.Body)
		}
		var out AddProjectEgressOutput
		if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
			t.Fatal(err)
		}
		e := out.Body.Entry
		if e.Kind != c.kind || e.Namespace != c.ns || e.Service != c.svc || e.Port != c.port || e.CreatedBy != testSub || e.ID == "" || e.CreatedAt.IsZero() {
			t.Errorf("added %+v, want %+v by %s", e, c, testSub)
		}
		ids = append(ids, e.ID)
	}
	// Discovery checked each, as it was added.
	if got := rig.targets.checks(); got != 3 {
		t.Errorf("discovery checked %d entries, want 3", got)
	}
	var got []string
	for _, e := range rig.list(t) {
		got = append(got, egressEntryOf(sqlc.ProjectEgress{Namespace: e.Namespace, Service: e.Service, Port: e.Port}).String())
	}
	if want := []string{"namespace media", "service media/movies", "service media/tv:8989"}; !reflect.DeepEqual(got, want) {
		t.Errorf("list = %v, want %v", got, want)
	}
	// Read alone is enough to list.
	rig.grant(egressRead)
	if n := len(rig.list(t)); n != 3 {
		t.Errorf("a reader listed %d entries", n)
	}
	rig.grant(egressRead, egressCreate, egressDelete)
	if rec := rig.do(t, http.MethodDelete, egressEntryPath(rig.project, ids[0]), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d: %s", rec.Code, rec.Body)
	}
	if n := len(rig.list(t)); n != 2 {
		t.Errorf("after delete, %d entries", n)
	}
	want := []string{
		"egress enable service media/tv:8989 " + testSub,
		"egress enable namespace media " + testSub,
		"egress enable service media/movies " + testSub,
		"egress disable service media/tv:8989 " + testSub,
	}
	if got := rig.auditLines(); !reflect.DeepEqual(got, want) {
		t.Errorf("audit =\n%v\nwant\n%v", got, want)
	}
	if !strings.Contains(rig.logs.String(), `"target":"service media/tv:8989"`) {
		t.Error("no log line names the target")
	}
	// Deleting it again, or another project's entry, is 404.
	if rec := rig.do(t, http.MethodDelete, egressEntryPath(rig.project, ids[0]), ""); rec.Code != http.StatusNotFound {
		t.Errorf("second delete = %d", rec.Code)
	}
	rig.authz.set(grantsIn(rig.other, egressRead, egressCreate, egressDelete))
	if rec := rig.do(t, http.MethodDelete, egressEntryPath(rig.other, ids[1]), ""); rec.Code != http.StatusNotFound {
		t.Errorf("delete through another project = %d", rec.Code)
	}
	if n := rig.rowCount(); n != 2 {
		t.Errorf("a delete through another project removed an entry: %d left", n)
	}
}

// TestProjectEgressPermissions: a reader can neither add nor remove, and
// without Read nothing is listed.
func TestProjectEgressPermissions(t *testing.T) {
	t.Parallel()
	rig := newEgressRig(t)
	if rec := rig.add(t, "namespace", "media", "", 0); rec.Code != http.StatusCreated {
		t.Fatalf("add = %d: %s", rec.Code, rec.Body)
	}
	id := rig.list(t)[0].ID
	rig.grant(egressRead)
	if rec := rig.add(t, "namespace", "monitoring", "", 0); rec.Code != http.StatusForbidden {
		t.Errorf("a reader's add = %d, want 403", rec.Code)
	}
	if rec := rig.do(t, http.MethodDelete, egressEntryPath(rig.project, id), ""); rec.Code != http.StatusForbidden {
		t.Errorf("a reader's delete = %d, want 403", rec.Code)
	}
	rig.grant(projectsRead)
	if rec := rig.do(t, http.MethodGet, egressPath(rig.project), ""); rec.Code != http.StatusForbidden {
		t.Errorf("a list without ProjectEgress: Read = %d, want 403", rec.Code)
	}
	if n := rig.rowCount(); n != 1 || len(rig.auditLines()) != 1 {
		t.Errorf("refused calls changed the store: %d rows, %d audit rows", n, len(rig.auditLines()))
	}
}

// TestProjectEgressRefusesTheFloor: a floor namespace is refused with the
// reason before discovery is asked, so whether or not discovery is on, for
// a namespace and for a Service in one.
func TestProjectEgressRefusesTheFloor(t *testing.T) {
	t.Parallel()
	for _, off := range []bool{false, true} {
		rig := newEgressRig(t)
		if off {
			rig.api.targets = offSource{}
		}
		for _, ns := range []string{"kube-system", "ingress-nginx", "pai", "huddle-go-dev", "huddle", "proj-media"} {
			for _, body := range []string{egressBody("namespace", ns, "", 0), egressBody("service", ns, "x", 80)} {
				rec := rig.do(t, http.MethodPost, egressPath(rig.project), body)
				if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `"message":"floor"`) ||
					!strings.Contains(rec.Body.String(), "protected floor") {
					t.Errorf("off %v, %s = %d: %s", off, body, rec.Code, rec.Body)
				}
			}
		}
		if rig.targets.checks() != 0 || rig.rowCount() != 0 || len(rig.auditLines()) != 0 {
			t.Errorf("a floor entry reached discovery (%d) or the store (%d rows)", rig.targets.checks(), rig.rowCount())
		}
	}
}

// TestProjectEgressRefusesWhatDiscoverySays: an entry discovery refuses is
// 422 with the reason's code and words, and nothing is stored.
func TestProjectEgressRefusesWhatDiscoverySays(t *testing.T) {
	t.Parallel()
	rig := newEgressRig(t)
	cases := map[egress.Entry]egress.Reason{
		{Namespace: "private"}:                              egress.ReasonHidden,
		{Namespace: "gone"}:                                 egress.ReasonNotFound,
		{Namespace: "media", Service: "jellyfin"}:           egress.ReasonHostNetwork,
		{Namespace: "media", Service: "admin", Port: 9000}:  egress.ReasonHidden,
		{Namespace: "media", Service: "upstream"}:           egress.ReasonNoSelector,
		{Namespace: "monitoring", Service: "dns", Port: 53}: egress.ReasonNotTCP,
	}
	rig.targets.reasons = cases
	for e, why := range cases {
		kind := "service"
		if e.Service == "" {
			kind = "namespace"
		}
		rec := rig.add(t, kind, e.Namespace, e.Service, e.Port)
		text, _ := json.Marshal(why.EntryText())
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `"message":"`+string(why)+`"`) ||
			!strings.Contains(rec.Body.String(), strings.Trim(string(text), `"`)) || !strings.Contains(rec.Body.String(), e.String()) {
			t.Errorf("%s = %d: %s; want 422 with %s", e, rec.Code, rec.Body, why)
		}
	}
	if rig.rowCount() != 0 || len(rig.auditLines()) != 0 {
		t.Errorf("refused entries stored: %d rows", rig.rowCount())
	}
}

// TestProjectEgressRefusesBadShapes: the kind's fields and Kubernetes names.
func TestProjectEgressRefusesBadShapes(t *testing.T) {
	t.Parallel()
	rig := newEgressRig(t)
	for name, body := range map[string]string{
		"namespace with a service": egressBody("namespace", "media", "tv", 0),
		"namespace with a port":    egressBody("namespace", "media", "", 80),
		"service without one":      egressBody("service", "media", "", 80),
		"upper-case namespace":     egressBody("namespace", "Media", "", 0),
		"namespace with a dot":     egressBody("namespace", "media.svc", "", 0),
		"service starting a digit": egressBody("service", "media", "9tv", 0),
		"service with a slash":     egressBody("service", "media", "a/b", 0),
		"unknown kind":             `{"kind":"host","namespace":"media"}`,
		"negative port":            `{"kind":"service","namespace":"media","service":"tv","port":-1}`,
		"port too big":             `{"kind":"service","namespace":"media","service":"tv","port":65536}`,
		"no namespace":             `{"kind":"namespace","namespace":""}`,
		"cluster with a namespace": egressBody("cluster", "media", "", 0),
		"cluster with a service":   egressBody("cluster", "", "tv", 0),
		"cluster with a port":      egressBody("cluster", "", "", 80),
	} {
		if rec := rig.do(t, http.MethodPost, egressPath(rig.project), body); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s = %d: %s", name, rec.Code, rec.Body)
		}
	}
	if rig.targets.checks() != 0 || rig.rowCount() != 0 {
		t.Errorf("a malformed entry reached discovery (%d) or the store (%d)", rig.targets.checks(), rig.rowCount())
	}
	// The shape check by itself, for the terms the schema also bounds.
	for name, c := range map[string]struct {
		kind string
		e    egress.Entry
	}{
		"negative port": {"service", egress.Entry{Namespace: "media", Service: "s", Port: -1}},
		"port too big":  {"service", egress.Entry{Namespace: "media", Service: "s", Port: 65536}},
		"empty kind":    {"", egress.Entry{Namespace: "media"}},
	} {
		if err := checkEgressShape(c.kind, c.e); err == nil {
			t.Errorf("checkEgressShape %s passed", name)
		}
	}
	if err := checkEgressShape("service", egress.Entry{Namespace: "media", Port: 80}); err == nil || !strings.Contains(err.Error(), "needs its service") {
		t.Errorf("a service entry without its service: %v", err)
	}
	// Without a signed-in caller there is no actor for the audit row.
	a := NewProjectEgressAPI(nil, &fakeTargets{}, nil)
	in := &AddProjectEgressInput{ProjectID: rig.project}
	in.Body.Kind, in.Body.Namespace = "namespace", "media"
	if _, err := a.Add(context.Background(), in); err == nil || !strings.Contains(err.Error(), "signed-in") {
		t.Errorf("add without a session: %v", err)
	}
	if _, err := a.Delete(context.Background(), &ProjectEgressEntryInput{ProjectID: rig.project, EntryID: rig.project}); err == nil || !strings.Contains(err.Error(), "signed-in") {
		t.Errorf("delete without a session: %v", err)
	}
	if err := checkEgressShape("service", egress.Entry{Namespace: "media", Service: "tv", Port: 65535}); err != nil {
		t.Errorf("a good service entry refused: %v", err)
	}
}

// TestProjectEgressNeedsDiscoveryToAdd: off or not yet synced is 503, a
// failure 500, and nothing is stored; removing works with discovery off.
func TestProjectEgressNeedsDiscoveryToAdd(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		err  error
		code int
		text string
	}{
		"off":        {errEgressDiscoveryOff, http.StatusServiceUnavailable, "HUDDLE_RUNTIME_KUBERNETES_EGRESS_DISCOVERY"},
		"not synced": {egress.ErrNotSynced, http.StatusServiceUnavailable, "still reading"},
		"failed":     {errors.New("boom"), http.StatusInternalServerError, "discovery failed"},
	} {
		rig := newEgressRig(t)
		rig.targets.err = c.err
		if rec := rig.add(t, "namespace", "media", "", 0); rec.Code != c.code || !strings.Contains(rec.Body.String(), c.text) {
			t.Errorf("%s: add = %d: %s", name, rec.Code, rec.Body)
		}
		if rig.rowCount() != 0 {
			t.Errorf("%s: stored an unchecked entry", name)
		}
	}
	rig := newEgressRig(t)
	if rec := rig.add(t, "namespace", "media", "", 0); rec.Code != http.StatusCreated {
		t.Fatal(rec.Body)
	}
	rig.api.targets = offSource{}
	if rec := rig.do(t, http.MethodDelete, egressEntryPath(rig.project, rig.list(t)[0].ID), ""); rec.Code != http.StatusNoContent {
		t.Errorf("delete with discovery off = %d: %s", rec.Code, rec.Body)
	}
}

// TestProjectEgressDuplicateAndLimit: an entry the list has is 409, and
// the 65th is 422; neither writes an audit row.
func TestProjectEgressDuplicateAndLimit(t *testing.T) {
	t.Parallel()
	rig := newEgressRig(t)
	if rec := rig.add(t, "service", "media", "tv", 8989); rec.Code != http.StatusCreated {
		t.Fatal(rec.Body)
	}
	if rec := rig.add(t, "service", "media", "tv", 8989); rec.Code != http.StatusConflict {
		t.Errorf("duplicate = %d: %s", rec.Code, rec.Body)
	}
	// The same Service for every port is a different entry.
	if rec := rig.add(t, "service", "media", "tv", 0); rec.Code != http.StatusCreated {
		t.Errorf("all ports of a Service with one port listed = %d: %s", rec.Code, rec.Body)
	}
	for i := 2; i < maxProjectEgress; i++ {
		if rec := rig.add(t, "namespace", fmt.Sprintf("ns-%d", i), "", 0); rec.Code != http.StatusCreated {
			t.Fatalf("entry %d = %d", i+1, rec.Code)
		}
	}
	if rec := rig.add(t, "namespace", "one-more", "", 0); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "64") {
		t.Errorf("65th = %d: %s", rec.Code, rec.Body)
	}
	if n := rig.rowCount(); n != maxProjectEgress {
		t.Errorf("%d rows, want %d", n, maxProjectEgress)
	}
	if n := len(rig.auditLines()); n != maxProjectEgress {
		t.Errorf("%d audit rows, want %d (one per stored entry)", n, maxProjectEgress)
	}
	// The other project's list is its own.
	rig.authz.set(grantsIn(rig.other, egressRead, egressCreate, egressDelete))
	if rec := rig.do(t, http.MethodPost, egressPath(rig.other), egressBody("namespace", "one-more", "", 0)); rec.Code != http.StatusCreated {
		t.Errorf("another project's first entry = %d: %s", rec.Code, rec.Body)
	}
}

// TestProjectEgressAuditFailureStoresNothing: the entry and its audit row
// are one transaction.
func TestProjectEgressAuditFailureStoresNothing(t *testing.T) {
	t.Parallel()
	rig := newEgressRig(t)
	if rec := rig.add(t, "namespace", "media", "", 0); rec.Code != http.StatusCreated {
		t.Fatal(rec.Body)
	}
	id := rig.list(t)[0].ID
	rig.store.failAudit = true
	if rec := rig.add(t, "namespace", "monitoring", "", 0); rec.Code != http.StatusInternalServerError {
		t.Errorf("add with the audit failing = %d", rec.Code)
	}
	if rec := rig.do(t, http.MethodDelete, egressEntryPath(rig.project, id), ""); rec.Code != http.StatusInternalServerError {
		t.Errorf("delete with the audit failing = %d", rec.Code)
	}
	if n := rig.rowCount(); n != 1 {
		t.Errorf("%d rows after failed writes, want the one stored before", n)
	}
}

// TestProjectEgressUnknownProject: 404, and a malformed entry id is 404.
func TestProjectEgressUnknownProject(t *testing.T) {
	t.Parallel()
	rig := newEgressRig(t)
	gone, _ := newUUID()
	rig.authz.set(grantsIn(uuidString(gone), egressRead, egressCreate, egressDelete))
	if rec := rig.do(t, http.MethodGet, egressPath(uuidString(gone)), ""); rec.Code != http.StatusNotFound {
		t.Errorf("list = %d", rec.Code)
	}
	if rec := rig.do(t, http.MethodPost, egressPath(uuidString(gone)), egressBody("namespace", "media", "", 0)); rec.Code != http.StatusNotFound {
		t.Errorf("add = %d", rec.Code)
	}
	rig.grant(egressDelete)
	if rec := rig.do(t, http.MethodDelete, egressEntryPath(rig.project, "not-a-uuid"), ""); rec.Code != http.StatusNotFound && rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("delete of a malformed id = %d", rec.Code)
	}
}

// launchRig is a ProjectEgressAPI with stored entries for LaunchServiceEgress.
func launchRig(t *testing.T, entries ...egress.Entry) (*ProjectEgressAPI, *memEgressStore, *fakeTargets, pgtype.UUID) {
	t.Helper()
	project, _ := newUUID()
	store := &memEgressStore{projects: map[pgtype.UUID]sqlc.Project{project: {ID: project}}}
	for _, e := range entries {
		id, _ := newUUID()
		kind := egressKindService
		if e.Service == "" {
			kind = egressKindNamespace
		}
		store.rows = append(store.rows, sqlc.ProjectEgress{ID: id, ProjectID: project, Kind: kind, Namespace: e.Namespace, Service: e.Service, Port: e.Port, CreatedBy: testSub})
	}
	other, _ := newUUID()
	id, _ := newUUID()
	store.rows = append(store.rows, sqlc.ProjectEgress{ID: id, ProjectID: other, Kind: egressKindNamespace, Namespace: "elsewhere", CreatedBy: testSub})
	targets := &fakeTargets{}
	return &ProjectEgressAPI{store: store, targets: targets, log: zap.NewNop()}, store, targets, project
}

func tvRule() egress.Rule {
	return egress.Rule{Namespace: "media", Selector: map[string]string{"app.kubernetes.io/name": "tv"}, Port: 8989, Service: "tv", ServicePort: 8989}
}

// TestLaunchServiceEgress: a project's entries are resolved through
// discovery into the launch's rules, its own entries only; skipped and
// over-cap targets become notices naming each.
func TestLaunchServiceEgress(t *testing.T) {
	t.Parallel()
	a, _, targets, project := launchRig(t, egress.Entry{Namespace: "media"}, egress.Entry{Namespace: "media", Service: "jellyfin"})
	over := make([]egress.Rule, 12)
	for i := range over {
		over[i] = egress.Rule{Namespace: "zz", Selector: map[string]string{"a": "b"}, Port: int32(1000 + i), Service: fmt.Sprintf("s%02d", i), ServicePort: int32(80 + i)}
	}
	targets.set(egress.Resolution{
		Rules:   []egress.Rule{tvRule()},
		Skipped: []egress.Skipped{{Entry: egress.Entry{Namespace: "media", Service: "jellyfin"}, Reason: egress.ReasonHostNetwork}},
		OverCap: over,
	}, nil)
	rules, notices, err := a.LaunchServiceEgress(context.Background(), project)
	if err != nil {
		t.Fatal(err)
	}
	want := []runtime.ServiceEndpoint{{Namespace: "media", Selector: map[string]string{"app.kubernetes.io/name": "tv"}, Port: 8989}}
	if !reflect.DeepEqual(rules, want) {
		t.Errorf("rules = %+v, want %+v", rules, want)
	}
	if got := targets.resolved; len(got) != 1 || !reflect.DeepEqual(got[0], []egress.Entry{{Namespace: "media"}, {Namespace: "media", Service: "jellyfin"}}) {
		t.Errorf("resolved %+v, want the project's two entries only", got)
	}
	if len(notices) != 2 {
		t.Fatalf("notices = %+v, want two", notices)
	}
	if n := notices[0]; n.Code != NoticeEgressSkipped || !strings.Contains(n.Text, "service media/jellyfin runs on the host network") || !strings.Contains(n.Text, "1 egress allow-list entry ") {
		t.Errorf("skipped notice = %+v", n)
	}
	if n := notices[1]; n.Code != NoticeEgressOverCap || !strings.Contains(n.Text, "resolves to 13 rules") ||
		!strings.Contains(n.Text, "zz/s00:80") || !strings.Contains(n.Text, "zz/s09:89") || strings.Contains(n.Text, "zz/s10:90") || !strings.Contains(n.Text, "and 2 more") {
		t.Errorf("over-cap notice = %+v", n)
	}
}

// TestLaunchServiceEgressNone: a project with no entries does not ask
// discovery and gets nothing, even with discovery off.
func TestLaunchServiceEgressNone(t *testing.T) {
	t.Parallel()
	a, _, targets, project := launchRig(t)
	targets.set(egress.Resolution{}, errEgressDiscoveryOff)
	rules, notices, err := a.LaunchServiceEgress(context.Background(), project)
	if err != nil || rules != nil || notices != nil || len(targets.resolved) != 0 {
		t.Errorf("no entries: %v, %v, %v, resolved %d", rules, notices, err, len(targets.resolved))
	}
	// A clean resolution gives no notice.
	a, _, targets, project = launchRig(t, egress.Entry{Namespace: "media"})
	targets.set(egress.Resolution{Rules: []egress.Rule{tvRule()}}, nil)
	if _, notices, _ := a.LaunchServiceEgress(context.Background(), project); notices != nil {
		t.Errorf("a clean launch got notices %+v", notices)
	}
}

// TestLaunchServiceEgressDiscoveryOutage: discovery off, not synced or
// failing does not refuse the launch: no rules, and one notice saying why.
func TestLaunchServiceEgressDiscoveryOutage(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		err  error
		text string
	}{
		"off":        {errEgressDiscoveryOff, "discovery is off"},
		"not synced": {egress.ErrNotSynced, "still reading the cluster"},
		"failed":     {errors.New("boom"), "could not be read"},
	} {
		a, _, targets, project := launchRig(t, egress.Entry{Namespace: "media"}, egress.Entry{Namespace: "monitoring"})
		targets.set(egress.Resolution{Rules: []egress.Rule{tvRule()}}, c.err)
		rules, notices, err := a.LaunchServiceEgress(context.Background(), project)
		if err != nil || rules != nil {
			t.Errorf("%s: rules %v, err %v; want none and no error", name, rules, err)
		}
		if len(notices) != 1 || notices[0].Code != NoticeEgressUnavailable || !strings.Contains(notices[0].Text, c.text) ||
			!strings.Contains(notices[0].Text, "none of the project's 2 egress allow-list entries") {
			t.Errorf("%s: notices = %+v", name, notices)
		}
	}
}

// TestLaunchServiceEgressStoreFailure: the list unread is an error.
func TestLaunchServiceEgressStoreFailure(t *testing.T) {
	t.Parallel()
	a, store, _, project := launchRig(t, egress.Entry{Namespace: "media"})
	store.failList = true
	if _, _, err := a.LaunchServiceEgress(context.Background(), project); err == nil {
		t.Error("a list that cannot be read gave no error")
	}
}

// TestProjectEgressWholeCluster (IMM-2761): the whole-cluster entry is added
// with no namespace, stored with kind cluster, listed, audited as "whole
// cluster", refused a second time, and read back as a cluster entry for
// discovery.
func TestProjectEgressWholeCluster(t *testing.T) {
	t.Parallel()
	rig := newEgressRig(t)
	rec := rig.add(t, "cluster", "", "", 0)
	if rec.Code != http.StatusCreated {
		t.Fatalf("add cluster = %d: %s", rec.Code, rec.Body)
	}
	var out AddProjectEgressOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	if e := out.Body.Entry; e.Kind != "cluster" || e.Namespace != "" || e.Service != "" || e.Port != 0 {
		t.Errorf("added %+v, want a cluster entry", e)
	}
	if got := rig.targets.checked; len(got) != 1 || !got[0].Cluster {
		t.Errorf("discovery checked %+v, want one cluster entry", got)
	}
	if lines := rig.auditLines(); len(lines) != 1 || !strings.Contains(lines[0], "whole cluster") {
		t.Errorf("audit = %v, want one line naming the whole cluster", lines)
	}
	if rec := rig.add(t, "cluster", "", "", 0); rec.Code != http.StatusConflict {
		t.Errorf("second cluster entry = %d: %s, want 409", rec.Code, rec.Body)
	}
	if got := egressEntryOf(sqlc.ProjectEgress{Kind: egressKindCluster}); !got.Cluster {
		t.Errorf("a cluster row reads as %+v", got)
	}
	if got := egressEntryOf(sqlc.ProjectEgress{Kind: egressKindNamespace, Namespace: "media"}); got.Cluster {
		t.Errorf("a namespace row reads as %+v", got)
	}
}

// TestLaunchServiceEgressNewShapes: a whole-namespace and a whole-cluster
// rule reach the launch as such, and one over the cap is named in its notice.
func TestLaunchServiceEgressNewShapes(t *testing.T) {
	t.Parallel()
	a, _, targets, project := launchRig(t, egress.Entry{Namespace: "media"}, egress.Entry{Cluster: true})
	except := []string{"kube-system", "pai"}
	targets.set(egress.Resolution{
		Rules: []egress.Rule{{Cluster: true, Except: except}, {Namespace: "media", Whole: true}},
		OverCap: []egress.Rule{{Cluster: true}, {Namespace: "zz", Whole: true}, {Namespace: "kube-system", Whole: true, Floor: true},
			{Namespace: "kube-system", Service: "kube-dns", ServicePort: 53, Floor: true}},
	}, nil)
	rules, notices, err := a.LaunchServiceEgress(context.Background(), project)
	if err != nil {
		t.Fatal(err)
	}
	want := []runtime.ServiceEndpoint{{Cluster: true, Except: except}, {Namespace: "media", Whole: true}}
	if !reflect.DeepEqual(rules, want) {
		t.Errorf("rules = %+v, want %+v", rules, want)
	}
	if len(notices) != 1 || !strings.Contains(notices[0].Text, "the whole cluster; namespace zz; floor namespace kube-system; floor kube-system/kube-dns:53") {
		t.Errorf("notices = %+v, want an over-cap notice naming the whole cluster and namespace zz", notices)
	}
}
