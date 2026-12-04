package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	coredb "github.com/andrewmyhre/go-web-base/core/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/roles"
)

// A project's Huddle Mail opt-in (IMM-2755) over an in-memory store, through
// a router with the permissions cmd/huddle-go registers the routes with
// (cmd/huddle-go/projecthuddlemail_test.go pins them).

type memHuddleMailStore struct {
	mu      sync.Mutex
	project sqlc.Project
	org     sqlc.Organization
	// backend is nil for an organization with none.
	backend *sqlc.OrganizationIntegration
	enabled map[pgtype.UUID]string
	rules   []sqlc.ProjectPermissionRule
	audit   []sqlc.ProjectAuditEvent
	// failEnable makes the opt-in write fail.
	failEnable bool
	// beforeTx, when set, runs as a write's transaction opens: after the
	// handler's own backend check, before the transaction's.
	beforeTx func()
}

func (m *memHuddleMailStore) GetProject(_ context.Context, id pgtype.UUID) (sqlc.Project, error) {
	if id != m.project.ID {
		return sqlc.Project{}, pgx.ErrNoRows
	}
	return m.project, nil
}
func (m *memHuddleMailStore) GetOrganization(context.Context, pgtype.UUID) (sqlc.Organization, error) {
	return m.org, nil
}
func (m *memHuddleMailStore) GetOrganizationIntegration(context.Context, sqlc.GetOrganizationIntegrationParams) (sqlc.OrganizationIntegration, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.backend == nil {
		return sqlc.OrganizationIntegration{}, pgx.ErrNoRows
	}
	return *m.backend, nil
}
func (m *memHuddleMailStore) IsProjectHuddleMailEnabled(_ context.Context, id pgtype.UUID) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.enabled[id]
	return ok, nil
}
func (m *memHuddleMailStore) inTx(_ context.Context, fn func(projectHuddleMailTx) error) error {
	if m.beforeTx != nil {
		m.beforeTx()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return fn((*memHuddleMailTx)(m))
}

type memHuddleMailTx memHuddleMailStore

func (t *memHuddleMailTx) LockProjectForSecrets(_ context.Context, id pgtype.UUID) (pgtype.UUID, error) {
	return id, nil
}
func (t *memHuddleMailTx) EnableProjectHuddleMail(_ context.Context, a sqlc.EnableProjectHuddleMailParams) error {
	if t.failEnable {
		return errors.New("write failed")
	}
	if _, ok := t.enabled[a.ProjectID]; !ok {
		t.enabled[a.ProjectID] = a.EnabledBy
	}
	return nil
}
func (t *memHuddleMailTx) DisableProjectHuddleMail(_ context.Context, id pgtype.UUID) (int64, error) {
	if _, ok := t.enabled[id]; !ok {
		return 0, nil
	}
	delete(t.enabled, id)
	return 1, nil
}
func (t *memHuddleMailTx) GetOrganizationIntegration(context.Context, sqlc.GetOrganizationIntegrationParams) (sqlc.OrganizationIntegration, error) {
	if t.backend == nil {
		return sqlc.OrganizationIntegration{}, pgx.ErrNoRows
	}
	return *t.backend, nil
}
func (t *memHuddleMailTx) DeleteProjectPermissionRulesByToolPrefix(_ context.Context, a sqlc.DeleteProjectPermissionRulesByToolPrefixParams) (int64, error) {
	var kept []sqlc.ProjectPermissionRule
	var n int64
	for _, r := range t.rules {
		if r.ProjectID == a.ProjectID && strings.HasPrefix(r.ToolName, a.Prefix) {
			n++
			continue
		}
		kept = append(kept, r)
	}
	t.rules = kept
	return n, nil
}
func (t *memHuddleMailTx) InsertProjectAuditEvent(_ context.Context, a sqlc.InsertProjectAuditEventParams) error {
	t.audit = append(t.audit, sqlc.ProjectAuditEvent{ProjectID: a.ProjectID, Actor: a.Actor, Kind: a.Kind, Action: a.Action, Subject: a.Subject})
	return nil
}

type huddleMailRig struct {
	store   *memHuddleMailStore
	api     *ProjectHuddleMailAPI
	authz   *domainGrants
	h       http.Handler
	project string
	changed int
}

func newHuddleMailRig(t *testing.T) *huddleMailRig {
	t.Helper()
	org, _ := newUUID()
	pid, _ := newUUID()
	rig := &huddleMailRig{authz: &domainGrants{}, project: uuidString(pid), store: &memHuddleMailStore{
		project: sqlc.Project{ID: pid, OrganizationID: org},
		org:     sqlc.Organization{ID: org, Slug: "acme"},
		backend: &sqlc.OrganizationIntegration{OrganizationID: org, Enabled: true},
		enabled: map[pgtype.UUID]string{},
	}}
	log := zap.NewNop()
	rig.api = &ProjectHuddleMailAPI{store: rig.store, log: log, rulesChanged: func(context.Context, pgtype.UUID) { rig.changed++ }}
	rig.authz.set(grantsIn(rig.project, mcpRead, mcpPatch))
	r := NewRouter("t", "0").WithAuth(newMemStore(), rig.authz).WithLog(log)
	for _, err := range []error{
		Register(r, op(http.MethodGet, ProjectHuddleMailPath, InProject(mcpRead)), rig.api.Get),
		Register(r, Operation{OperationID: "set-huddle-mail", Method: http.MethodPut, Path: ProjectHuddleMailPath, Permission: InProject(mcpPatch)}, rig.api.Set),
		Register(r, op(http.MethodGet, ProjectMCPServerPath, InProject(mcpRead)), (&ProjectMCPServerAPI{store: &memMCPStore{projects: map[pgtype.UUID]sqlc.Project{}}, log: log}).Get),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	rig.h = mustBuild(t, r, log)
	return rig
}

func (rig *huddleMailRig) path() string {
	return strings.Replace(ProjectHuddleMailPath, "{"+ProjectIDParam+"}", rig.project, 1)
}

func (rig *huddleMailRig) do(method, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, rig.path(), strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	rig.h.ServeHTTP(rec, req)
	return rec
}

func (rig *huddleMailRig) read(t *testing.T, rec *httptest.ResponseRecorder) ProjectHuddleMail {
	t.Helper()
	var out ProjectHuddleMail
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return out
}

func TestProjectHuddleMailDefaultsOff(t *testing.T) {
	t.Parallel()
	rig := newHuddleMailRig(t)
	rec := rig.do(http.MethodGet, "")
	if rec.Code != 200 {
		t.Fatalf("GET = %d %s", rec.Code, rec.Body)
	}
	got := rig.read(t, rec)
	if got.Enabled || got.Backend != HuddleMailBackendReady || got.OrganizationSlug != "acme" || got.OrganizationID == "" {
		t.Errorf("default = %+v, want off, ready, acme", got)
	}
}

func TestProjectHuddleMailRoundTrip(t *testing.T) {
	t.Parallel()
	rig := newHuddleMailRig(t)
	on := rig.do(http.MethodPut, `{"enabled":true}`)
	if on.Code != 200 || !rig.read(t, on).Enabled {
		t.Fatalf("enable = %d %s", on.Code, on.Body)
	}
	if !rig.read(t, rig.do(http.MethodGet, "")).Enabled {
		t.Error("GET after enable reads off")
	}
	if by := rig.store.enabled[rig.store.project.ID]; by != testSub {
		t.Errorf("opted in by %q, want the caller %q", by, testSub)
	}
	// A second enable keeps the first one's author and writes no second audit row.
	if rec := rig.do(http.MethodPut, `{"enabled":true}`); rec.Code != 200 {
		t.Fatalf("second enable = %d", rec.Code)
	}
	off := rig.do(http.MethodPut, `{"enabled":false}`)
	if off.Code != 200 || rig.read(t, off).Enabled {
		t.Fatalf("disable = %d %s", off.Code, off.Body)
	}
	if rig.read(t, rig.do(http.MethodGet, "")).Enabled {
		t.Error("GET after disable reads on")
	}
	// Disabling again changes nothing and is not audited.
	if rec := rig.do(http.MethodPut, `{"enabled":false}`); rec.Code != 200 {
		t.Fatalf("second disable = %d", rec.Code)
	}
	var got []string
	for _, a := range rig.store.audit {
		got = append(got, a.Kind+" "+a.Action+" "+a.Subject)
	}
	// Two enables write two rows (the write is idempotent, the audit says who asked).
	want := "mcp_server set huddle_mail,mcp_server set huddle_mail,mcp_server delete huddle_mail"
	if strings.Join(got, ",") != want {
		t.Errorf("audit = %v, want %s", got, want)
	}
}

func TestProjectHuddleMailEnableNeedsBackend(t *testing.T) {
	t.Parallel()
	rig := newHuddleMailRig(t)
	rig.store.backend = nil
	rec := rig.do(http.MethodPut, `{"enabled":true}`)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "no email backend") {
		t.Errorf("enable with no backend = %d %s", rec.Code, rec.Body)
	}
	if got := rig.read(t, rig.do(http.MethodGet, "")); got.Backend != HuddleMailBackendNone || got.Enabled {
		t.Errorf("read = %+v, want none and off", got)
	}
	org := rig.store.project.OrganizationID
	rig.store.backend = &sqlc.OrganizationIntegration{OrganizationID: org, Enabled: false}
	rec = rig.do(http.MethodPut, `{"enabled":true}`)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "switched off") {
		t.Errorf("enable with a switched-off backend = %d %s", rec.Code, rec.Body)
	}
	if got := rig.read(t, rig.do(http.MethodGet, "")); got.Backend != HuddleMailBackendOff {
		t.Errorf("read = %+v, want off backend", got)
	}
	if len(rig.store.enabled) != 0 || len(rig.store.audit) != 0 {
		t.Error("a refused enable wrote a row")
	}
}

func TestProjectHuddleMailDisableWorksWithoutBackend(t *testing.T) {
	t.Parallel()
	rig := newHuddleMailRig(t)
	if rec := rig.do(http.MethodPut, `{"enabled":true}`); rec.Code != 200 {
		t.Fatal(rec.Body)
	}
	rig.store.backend = nil
	rec := rig.do(http.MethodPut, `{"enabled":false}`)
	if rec.Code != 200 || rig.read(t, rec).Enabled {
		t.Errorf("disable after the backend went = %d %s", rec.Code, rec.Body)
	}
}

func TestProjectHuddleMailDisableDropsRules(t *testing.T) {
	t.Parallel()
	rig := newHuddleMailRig(t)
	pid := rig.store.project.ID
	rig.store.rules = []sqlc.ProjectPermissionRule{
		{ProjectID: pid, ToolName: "mcp__huddle_mail__send_email"},
		{ProjectID: pid, ToolName: "mcp__other__send_email"},
		// Names that share a prefix with the server's, up to the "__" that ends it.
		{ProjectID: pid, ToolName: "mcp__huddle_mailer__x"},
		{ProjectID: pid, ToolName: "mcp__huddleXmail__send_email"},
	}
	rig.do(http.MethodPut, `{"enabled":true}`)
	rig.do(http.MethodPut, `{"enabled":false}`)
	var left []string
	for _, r := range rig.store.rules {
		left = append(left, r.ToolName)
	}
	if strings.Join(left, ",") != "mcp__other__send_email,mcp__huddle_mailer__x,mcp__huddleXmail__send_email" {
		t.Errorf("rules left = %v, want only the other servers' (huddle_mailer and huddleXmail share a prefix, not the server)", left)
	}
	if rig.changed != 1 {
		t.Errorf("rulesChanged ran %d times, want 1", rig.changed)
	}
	last := rig.store.audit[len(rig.store.audit)-1]
	if last.Subject != "huddle_mail (dropped 1 always-allow rules)" {
		t.Errorf("audit subject = %q", last.Subject)
	}
}

func TestProjectHuddleMailPermissions(t *testing.T) {
	t.Parallel()
	rig := newHuddleMailRig(t)
	flat := coredb.RolePermissions(roles.Roles())
	grantRole := func(role string) {
		var ps []Permission
		for _, s := range flat[role] {
			res, verb, _ := strings.Cut(s, ": ")
			ps = append(ps, Permission{Resource: Resource(res), Verb: Verb(verb)})
		}
		rig.authz.set(grantsIn(rig.project, ps...))
	}
	codes := func() (int, int) {
		return rig.do(http.MethodGet, "").Code, rig.do(http.MethodPut, `{"enabled":true}`).Code
	}
	grantRole(roles.Contributor)
	if g, p := codes(); g != 200 || p != 403 {
		t.Errorf("Contributor = GET %d PUT %d, want 200 403", g, p)
	}
	if len(rig.store.enabled) != 0 {
		t.Error("a refused PUT wrote the opt-in")
	}
	grantRole(roles.SecretsManager)
	if g, p := codes(); g != 403 || p != 403 {
		t.Errorf("Secrets Manager = GET %d PUT %d, want 403 403", g, p)
	}
	rig.authz.set(grantsIn(rig.project))
	if g, p := codes(); g != 403 || p != 403 {
		t.Errorf("a non-member = GET %d PUT %d, want 403 403", g, p)
	}
	grantRole(roles.ProjectManager)
	if g, p := codes(); g != 200 || p != 200 {
		t.Errorf("Project Manager = GET %d PUT %d, want 200 200", g, p)
	}
	// No session (a project token): refused by the handler itself.
	if _, err := rig.api.Set(context.Background(), &SetProjectHuddleMailInput{ProjectID: rig.project}); err == nil || !strings.Contains(err.Error(), "signed-in user") {
		t.Errorf("Set without a session = %v", err)
	}
}

func TestProjectHuddleMailUnknownProject(t *testing.T) {
	t.Parallel()
	rig := newHuddleMailRig(t)
	other, _ := newUUID()
	rig.authz.set(grantsIn(uuidString(other), mcpRead, mcpPatch))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, strings.Replace(ProjectHuddleMailPath, "{"+ProjectIDParam+"}", uuidString(other), 1), nil)
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	rig.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown project = %d, want 404", rec.Code)
	}
}

// The literal segment beside {serverID}: the opt-in route must win, and a
// real server id must still reach the server route.
func TestProjectHuddleMailPathBesideServerID(t *testing.T) {
	t.Parallel()
	rig := newHuddleMailRig(t)
	if rec := rig.do(http.MethodGet, ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"backend"`) {
		t.Errorf("huddle-mail path = %d %s", rec.Code, rec.Body)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, mcpPath(rig.project, "00000000-0000-0000-0000-000000000001"), nil)
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	rig.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), `"backend"`) {
		t.Errorf("server route = %d %s", rec.Code, rec.Body)
	}
}

func TestProjectHuddleMailWriteFailure(t *testing.T) {
	t.Parallel()
	rig := newHuddleMailRig(t)
	rig.store.failEnable = true
	if rec := rig.do(http.MethodPut, `{"enabled":true}`); rec.Code != http.StatusInternalServerError {
		t.Errorf("failed write = %d, want 500", rec.Code)
	}
}

// The backend can go between the handler's check and the write: the
// transaction reads it again under the project lock.
func TestProjectHuddleMailEnableRechecksBackendInTransaction(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		turn func(*huddleMailRig)
		want string
	}{
		{"removed", func(r *huddleMailRig) { r.store.backend = nil }, "no email backend"},
		{"switched off", func(r *huddleMailRig) { b := *r.store.backend; b.Enabled = false; r.store.backend = &b }, "switched off"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig := newHuddleMailRig(t)
			rig.store.beforeTx = func() { c.turn(rig) }
			rec := rig.do(http.MethodPut, `{"enabled":true}`)
			if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), c.want) {
				t.Errorf("enable as the backend went = %d %s, want 422 %q", rec.Code, rec.Body, c.want)
			}
			if len(rig.store.enabled) != 0 || len(rig.store.audit) != 0 {
				t.Error("an enable the backend could not serve wrote a row")
			}
		})
	}
}
