package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/integrations"
	"github.com/andrewmyhre/huddle/roles"
	"github.com/andrewmyhre/huddle/secretbox"
)

// A project's integration links (IMM-2999) over an in-memory store, through a
// router with the permissions cmd/huddle-go registers the routes with and the
// real role table in memory (cmd/huddle-go/projectsecrets_test.go pins them).

// linkerIntegration is an integration that offers resources: two repos, of
// which one is refused by Allowed, and a label that depends on the secret so a
// test can tell it never reaches an answer.
type linkerIntegration struct {
	*fakeIntegration
	offered    []integrations.Resource
	denied     map[string]bool
	candErr    error
	candCalls  int
	seenUser   string
	seenSecret string
}

func (l *linkerIntegration) Candidates(_ context.Context, h integrations.Host, cfg integrations.Config, user string) ([]integrations.Resource, error) {
	l.candCalls++
	l.seenUser, l.seenSecret = user, cfg.Secrets["bot_token"]
	if l.candErr != nil {
		return nil, l.candErr
	}
	return l.offered, nil
}

func (l *linkerIntegration) Allowed(_ context.Context, _ integrations.Host, _ integrations.Config, r integrations.Resource) error {
	if l.denied[r.ID] {
		return errors.New("denied " + fakeToken)
	}
	return nil
}

type memLinkStore struct {
	mu        sync.Mutex
	projects  map[pgtype.UUID]sqlc.Project
	integs    map[string]sqlc.OrganizationIntegration // org uuid + "/" + kind
	links     []sqlc.ProjectIntegrationLink
	configs   []sqlc.ProjectIntegrationConfig
	audit     []sqlc.OrganizationAuditEvent
	failAudit bool
}

func (m *memLinkStore) GetProjectIntegrationConfig(_ context.Context, a sqlc.GetProjectIntegrationConfigParams) (sqlc.ProjectIntegrationConfig, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return findConfig(m.configs, a)
}

func findConfig(cs []sqlc.ProjectIntegrationConfig, a sqlc.GetProjectIntegrationConfigParams) (sqlc.ProjectIntegrationConfig, error) {
	for _, c := range cs {
		if c.ProjectID == a.ProjectID && c.IntegrationID == a.IntegrationID {
			return c, nil
		}
	}
	return sqlc.ProjectIntegrationConfig{}, pgx.ErrNoRows
}

func (m *memLinkStore) ListProjectIntegrationConfigs(_ context.Context, project pgtype.UUID) ([]sqlc.ListProjectIntegrationConfigsRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []sqlc.ListProjectIntegrationConfigsRow
	for _, c := range m.configs {
		if c.ProjectID == project {
			out = append(out, sqlc.ListProjectIntegrationConfigsRow{ID: c.ID, ProjectID: c.ProjectID, IntegrationID: c.IntegrationID, IntegrationKind: m.kindOf(c.IntegrationID),
				Config: c.Config, SecretsCiphertext: c.SecretsCiphertext, SecretsVersion: c.SecretsVersion, UpdatedBy: c.UpdatedBy, CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt})
		}
	}
	return out, nil
}

func (m *memLinkStore) GetProject(_ context.Context, id pgtype.UUID) (sqlc.Project, error) {
	p, ok := m.projects[id]
	if !ok {
		return p, pgx.ErrNoRows
	}
	return p, nil
}

func (m *memLinkStore) ListOrganizationIntegrations(_ context.Context, org pgtype.UUID) ([]sqlc.OrganizationIntegration, error) {
	var out []sqlc.OrganizationIntegration
	for _, r := range m.integs {
		if r.OrganizationID == org {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Kind < out[j].Kind })
	return out, nil
}

func (m *memLinkStore) GetOrganizationIntegration(_ context.Context, a sqlc.GetOrganizationIntegrationParams) (sqlc.OrganizationIntegration, error) {
	r, ok := m.integs[integKey(a.OrganizationID, a.Kind)]
	if !ok {
		return r, pgx.ErrNoRows
	}
	return r, nil
}

func (m *memLinkStore) kindOf(id pgtype.UUID) string {
	for _, r := range m.integs {
		if r.ID == id {
			return r.Kind
		}
	}
	return ""
}

func (m *memLinkStore) ListProjectIntegrationLinks(_ context.Context, project pgtype.UUID) ([]sqlc.ListProjectIntegrationLinksRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []sqlc.ListProjectIntegrationLinksRow
	for _, l := range m.links {
		if l.ProjectID == project {
			out = append(out, sqlc.ListProjectIntegrationLinksRow{ID: l.ID, ProjectID: l.ProjectID, IntegrationID: l.IntegrationID, IntegrationKind: m.kindOf(l.IntegrationID),
				ResourceKind: l.ResourceKind, ResourceID: l.ResourceID, ResourceLabel: l.ResourceLabel, CreatedBy: l.CreatedBy, CreatedAt: l.CreatedAt})
		}
	}
	return out, nil
}

func (m *memLinkStore) inTx(_ context.Context, fn func(projectIntegrationTx) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	tx := &memLinkTx{m: m, links: append([]sqlc.ProjectIntegrationLink(nil), m.links...), configs: append([]sqlc.ProjectIntegrationConfig(nil), m.configs...),
		audit: append([]sqlc.OrganizationAuditEvent(nil), m.audit...)}
	if err := fn(tx); err != nil {
		return err
	}
	m.links, m.configs, m.audit = tx.links, tx.configs, tx.audit
	return nil
}

type memLinkTx struct {
	m       *memLinkStore
	links   []sqlc.ProjectIntegrationLink
	configs []sqlc.ProjectIntegrationConfig
	audit   []sqlc.OrganizationAuditEvent
}

func (t *memLinkTx) GetProjectIntegrationConfig(_ context.Context, a sqlc.GetProjectIntegrationConfigParams) (sqlc.ProjectIntegrationConfig, error) {
	return findConfig(t.configs, a)
}

func (t *memLinkTx) UpsertProjectIntegrationConfig(_ context.Context, a sqlc.UpsertProjectIntegrationConfigParams) (sqlc.ProjectIntegrationConfig, error) {
	c := sqlc.ProjectIntegrationConfig{ID: a.ID, ProjectID: a.ProjectID, IntegrationID: a.IntegrationID, Config: a.Config, SecretsCiphertext: a.SecretsCiphertext,
		SecretsVersion: a.SecretsVersion, UpdatedBy: a.UpdatedBy, CreatedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true}, UpdatedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true}}
	for i, e := range t.configs {
		if e.ProjectID == a.ProjectID && e.IntegrationID == a.IntegrationID {
			c.ID, c.CreatedAt = e.ID, e.CreatedAt
			t.configs[i] = c
			return c, nil
		}
	}
	t.configs = append(t.configs, c)
	return c, nil
}

func (t *memLinkTx) DeleteProjectIntegrationConfig(_ context.Context, a sqlc.DeleteProjectIntegrationConfigParams) (int64, error) {
	for i, e := range t.configs {
		if e.ProjectID == a.ProjectID && e.IntegrationID == a.IntegrationID {
			t.configs = append(t.configs[:i], t.configs[i+1:]...)
			return 1, nil
		}
	}
	return 0, nil
}

func (t *memLinkTx) ListOtherProjectIntegrationConfigs(_ context.Context, a sqlc.ListOtherProjectIntegrationConfigsParams) ([]sqlc.ListOtherProjectIntegrationConfigsRow, error) {
	var out []sqlc.ListOtherProjectIntegrationConfigsRow
	for _, e := range t.configs {
		if e.IntegrationID == a.IntegrationID && e.ProjectID != a.ProjectID {
			out = append(out, sqlc.ListOtherProjectIntegrationConfigsRow{ProjectID: e.ProjectID, Config: e.Config})
		}
	}
	return out, nil
}

func (t *memLinkTx) LockProjectForShare(_ context.Context, id pgtype.UUID) (sqlc.LockProjectForShareRow, error) {
	p, ok := t.m.projects[id]
	if !ok {
		return sqlc.LockProjectForShareRow{}, pgx.ErrNoRows
	}
	return sqlc.LockProjectForShareRow{ID: id, OrganizationID: p.OrganizationID}, nil
}

func (t *memLinkTx) LockOrganizationForIntegrations(_ context.Context, id pgtype.UUID) (pgtype.UUID, error) {
	return id, nil
}

func (t *memLinkTx) GetOrganizationIntegration(ctx context.Context, a sqlc.GetOrganizationIntegrationParams) (sqlc.OrganizationIntegration, error) {
	return t.m.GetOrganizationIntegration(ctx, a)
}

func (t *memLinkTx) InsertProjectIntegrationLink(_ context.Context, a sqlc.InsertProjectIntegrationLinkParams) (sqlc.ProjectIntegrationLink, error) {
	for _, l := range t.links {
		if l.ProjectID == a.ProjectID && l.IntegrationID == a.IntegrationID && l.ResourceKind == a.ResourceKind && l.ResourceID == a.ResourceID {
			return sqlc.ProjectIntegrationLink{}, &pgconn.PgError{Code: "23505"}
		}
	}
	l := sqlc.ProjectIntegrationLink{ID: a.ID, ProjectID: a.ProjectID, IntegrationID: a.IntegrationID, ResourceKind: a.ResourceKind, ResourceID: a.ResourceID,
		ResourceLabel: a.ResourceLabel, CreatedBy: a.CreatedBy, CreatedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true}}
	t.links = append(t.links, l)
	return l, nil
}

func (t *memLinkTx) GetProjectIntegrationLink(_ context.Context, a sqlc.GetProjectIntegrationLinkParams) (sqlc.GetProjectIntegrationLinkRow, error) {
	for _, l := range t.links {
		if l.ID == a.ID && l.ProjectID == a.ProjectID {
			return sqlc.GetProjectIntegrationLinkRow{ID: l.ID, ProjectID: l.ProjectID, IntegrationID: l.IntegrationID, IntegrationKind: t.m.kindOf(l.IntegrationID),
				ResourceKind: l.ResourceKind, ResourceID: l.ResourceID, ResourceLabel: l.ResourceLabel, CreatedBy: l.CreatedBy, CreatedAt: l.CreatedAt}, nil
		}
	}
	return sqlc.GetProjectIntegrationLinkRow{}, pgx.ErrNoRows
}

func (t *memLinkTx) DeleteProjectIntegrationLink(_ context.Context, a sqlc.DeleteProjectIntegrationLinkParams) (int64, error) {
	for i, l := range t.links {
		if l.ID == a.ID && l.ProjectID == a.ProjectID {
			t.links = append(t.links[:i], t.links[i+1:]...)
			return 1, nil
		}
	}
	return 0, nil
}

func (t *memLinkTx) InsertOrganizationAuditEvent(_ context.Context, a sqlc.InsertOrganizationAuditEventParams) error {
	if t.m.failAudit {
		return errors.New("audit write failed")
	}
	t.audit = append(t.audit, sqlc.OrganizationAuditEvent{ID: a.ID, OrganizationID: a.OrganizationID, Actor: a.Actor, Kind: a.Kind, Action: a.Action, Subject: a.Subject})
	return nil
}

type linkRig struct {
	store    *memLinkStore
	api      *ProjectIntegrationsAPI
	enforcer *db.Enforcer
	h        http.Handler
	logs     *lockedLog
	linker   *linkerIntegration
	orgA     pgtype.UUID
	orgB     pgtype.UUID
	project  string // in org A
	other    string // in org B
	box      *secretbox.Box
}

func newLinkRig(t *testing.T) *linkRig {
	t.Helper()
	box, err := secretbox.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	reg := integrations.NewRegistry()
	linker := &linkerIntegration{fakeIntegration: &fakeIntegration{kind: integrations.KindSlack,
		schemas: map[integrations.Level]string{integrations.LevelOrg: orgFakeSchema, integrations.LevelProject: projectFakeSchema}},
		offered: []integrations.Resource{{Kind: "channel", ID: "C1", Label: "#general"}, {Kind: "channel", ID: "C2", Label: "#secret"}},
		denied:  map[string]bool{"C2": true}}
	if err := reg.Register(linker); err != nil {
		t.Fatal(err)
	}
	// A kind with no Linker, installed too.
	if err := reg.Register(&fakeIntegration{kind: integrations.KindEmail}); err != nil {
		t.Fatal(err)
	}
	rig := &linkRig{store: &memLinkStore{projects: map[pgtype.UUID]sqlc.Project{}, integs: map[string]sqlc.OrganizationIntegration{}}, logs: &lockedLog{}, linker: linker, box: box}
	rig.orgA, _ = newUUID()
	rig.orgB, _ = newUUID()
	for _, p := range []struct {
		dst *string
		org pgtype.UUID
	}{{&rig.project, rig.orgA}, {&rig.other, rig.orgB}} {
		id, _ := newUUID()
		rig.store.projects[id] = sqlc.Project{ID: id, OrganizationID: p.org}
		*p.dst = uuidString(id)
	}
	rig.install(t, rig.orgA, integrations.KindSlack, true)
	rig.install(t, rig.orgA, integrations.KindEmail, true)
	log := zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.AddSync(rig.logs), zapcore.DebugLevel))
	rig.api = &ProjectIntegrationsAPI{store: rig.store, box: box, reg: reg, log: log}
	rig.enforcer, err = db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	orgs := &projectOrgs{orgOf: map[string]string{rig.project: uuidString(rig.orgA), rig.other: uuidString(rig.orgB)}}
	r := NewRouter("t", "0").WithAuth(newMemStore(), CasbinAuthorizer{Enforcer: rig.enforcer, Personal: db.NoPersonalDomains{}}).
		WithProjectOrganizations(orgs).WithLog(log)
	rd := InProject(Permission{Resource: ProjectIntegrations, Verb: Read})
	cr := InProject(Permission{Resource: ProjectIntegrations, Verb: Create})
	del := InProject(Permission{Resource: ProjectIntegrations, Verb: Delete})
	for _, err := range []error{
		Register(r, op(http.MethodGet, ProjectIntegrationsPath, rd), rig.api.List),
		Register(r, op(http.MethodGet, ProjectIntegrationCandidatesPath, cr), rig.api.Candidates),
		Register(r, Operation{Method: http.MethodPost, Path: ProjectIntegrationsPath, Permission: cr, DefaultStatus: http.StatusCreated}, rig.api.Create),
		Register(r, op(http.MethodDelete, ProjectIntegrationLinkPath, del), rig.api.Delete),
		Register(r, op(http.MethodGet, ProjectIntegrationConfigPath, rd), rig.api.GetConfig),
		Register(r, op(http.MethodPut, ProjectIntegrationConfigPath, cr), rig.api.SetConfig),
		Register(r, op(http.MethodDelete, ProjectIntegrationConfigPath, del), rig.api.DeleteConfig),
		Register(r, op(http.MethodGet, ProjectVolumeClassesPath, rd), rig.api.VolumeClasses),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	rig.h = mustBuild(t, r, log)
	rig.bind(t, roles.ProjectManager, rig.project)
	return rig
}

// install puts an organization's integration row in the store, sealed as the
// organization routes would.
func (rig *linkRig) install(t *testing.T, org pgtype.UUID, kind string, enabled bool) {
	t.Helper()
	id, _ := newUUID()
	secrets, _ := json.Marshal(map[string]string{"bot_token": fakeToken})
	ct, err := rig.box.Seal(secrets, integrationAAD(id, integrationColSecrets))
	if err != nil {
		t.Fatal(err)
	}
	rig.store.integs[integKey(org, kind)] = sqlc.OrganizationIntegration{ID: id, OrganizationID: org, Kind: kind, Enabled: enabled,
		Config: []byte(`{"workspace":"acme"}`), SecretsCiphertext: ct, SecretsVersion: 1, UpdatedBy: "u"}
}

// bind makes the test user hold role in the domain (a project id), after
// dropping any earlier binding.
func (rig *linkRig) bind(t *testing.T, role, domain string) {
	t.Helper()
	if _, err := rig.enforcer.RemoveFilteredGroupingPolicy(0, testSub); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.enforcer.AddGroupingPolicy(testSub, role, domain); err != nil {
		t.Fatal(err)
	}
}

func (rig *linkRig) do(method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	rig.h.ServeHTTP(rec, req)
	return rec
}

func pathOf(path, project string) string {
	return strings.Replace(path, "{"+ProjectIDParam+"}", project, 1)
}

func (rig *linkRig) link(project, kind, resKind, resID string) *httptest.ResponseRecorder {
	b, _ := json.Marshal(map[string]string{"kind": kind, "resource_kind": resKind, "resource_id": resID})
	return rig.do(http.MethodPost, pathOf(ProjectIntegrationsPath, project), string(b))
}

func (rig *linkRig) list(t *testing.T, project string) ProjectIntegrationsOutput {
	t.Helper()
	rec := rig.do(http.MethodGet, pathOf(ProjectIntegrationsPath, project), "")
	var out ProjectIntegrationsOutput
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d: %s", rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestProjectIntegrationLinkAndUnlink(t *testing.T) {
	t.Parallel()
	rig := newLinkRig(t)
	if got := rig.list(t, rig.project); len(got.Body.Links) != 0 || len(got.Body.Linkable) != 1 || got.Body.Linkable[0].Kind != "slack" {
		t.Fatalf("empty list = %+v (only the Linker kind is linkable)", got.Body)
	}
	// The candidates are listed as the caller, with the stored secret opened.
	rec := rig.do(http.MethodGet, pathOf(strings.Replace(ProjectIntegrationCandidatesPath, "{kind}", "slack", 1), rig.project), "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "#general") || strings.Contains(rec.Body.String(), `"linked":true`) {
		t.Fatalf("candidates = %d %s", rec.Code, rec.Body)
	}
	if rig.linker.seenUser != testSub || rig.linker.seenSecret != fakeToken {
		t.Errorf("Linker saw user %q secret %q", rig.linker.seenUser, rig.linker.seenSecret)
	}
	rec = rig.link(rig.project, "slack", "channel", "C1")
	if rec.Code != http.StatusCreated {
		t.Fatalf("link = %d: %s", rec.Code, rec.Body)
	}
	var made ProjectIntegrationLink
	_ = json.Unmarshal(rec.Body.Bytes(), &made)
	if made.Kind != "slack" || made.ResourceID != "C1" || made.ResourceLabel != "#general" || made.CreatedBy != testSub {
		t.Errorf("link = %+v", made)
	}
	if got := rig.list(t, rig.project); len(got.Body.Links) != 1 || got.Body.Links[0].ID != made.ID {
		t.Errorf("list after link = %+v", got.Body)
	}
	if rec := rig.link(rig.project, "slack", "channel", "C1"); rec.Code != http.StatusConflict {
		t.Errorf("a second link of the same resource = %d, want 409", rec.Code)
	}
	if rec := rig.do(http.MethodGet, pathOf(strings.Replace(ProjectIntegrationCandidatesPath, "{kind}", "slack", 1), rig.project), ""); !strings.Contains(rec.Body.String(), `"linked":true`) {
		t.Errorf("candidates after link do not mark it linked: %s", rec.Body)
	}
	del := strings.Replace(pathOf(ProjectIntegrationLinkPath, rig.project), "{linkID}", made.ID, 1)
	if rec := rig.do(http.MethodDelete, del, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("unlink = %d: %s", rec.Code, rec.Body)
	}
	if got := rig.list(t, rig.project); len(got.Body.Links) != 0 {
		t.Errorf("list after unlink = %+v", got.Body)
	}
	if rec := rig.do(http.MethodDelete, del, ""); rec.Code != http.StatusNotFound {
		t.Errorf("unlink twice = %d, want 404", rec.Code)
	}
	// Both writes are audited on the organization, with no secret.
	if len(rig.store.audit) != 2 || rig.store.audit[0].Action != "set" || rig.store.audit[1].Action != "delete" ||
		rig.store.audit[0].Kind != "integration" || rig.store.audit[0].OrganizationID != rig.orgA || rig.store.audit[1].OrganizationID != rig.orgA ||
		!strings.Contains(rig.store.audit[1].Subject, "slack link channel:C1") ||
		!strings.Contains(rig.store.audit[0].Subject, "slack link channel:C1") {
		t.Errorf("audit = %+v", rig.store.audit)
	}
}

// TestProjectIntegrationLinkMustBeOffered: the server takes only a resource
// the Linker offers (and Allowed accepts), whatever the client sends, and
// stores the Linker's label rather than anything in the request.
func TestProjectIntegrationLinkMustBeOffered(t *testing.T) {
	t.Parallel()
	rig := newLinkRig(t)
	for name, c := range map[string][3]string{
		"not offered at all":      {"slack", "channel", "C9"},
		"right id, wrong kind":    {"slack", "repo", "C1"},
		"offered but not allowed": {"slack", "channel", "C2"},
	} {
		rec := rig.link(rig.project, c[0], c[1], c[2])
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s = %d: %s", name, rec.Code, rec.Body)
		}
		if strings.Contains(rec.Body.String(), fakeToken) {
			t.Errorf("%s: the answer carries a secret: %s", name, rec.Body)
		}
	}
	// A refused-by-Allowed resource and an unknown one read the same.
	a, b := rig.link(rig.project, "slack", "channel", "C2"), rig.link(rig.project, "slack", "channel", "C9")
	if a.Body.String() != b.Body.String() {
		t.Errorf("a denied resource and a missing one differ:\n%s\n%s", a.Body, b.Body)
	}
	if len(rig.store.links) != 0 || len(rig.store.audit) != 0 {
		t.Errorf("a refused link stored %d rows, %d audit rows", len(rig.store.links), len(rig.store.audit))
	}
	// A label in the request is not a field, so it cannot be stored.
	rec := rig.do(http.MethodPost, pathOf(ProjectIntegrationsPath, rig.project),
		`{"kind":"slack","resource_kind":"channel","resource_id":"C1","resource_label":"#evil"}`)
	if rec.Code == http.StatusCreated && rig.store.links[0].ResourceLabel != "#general" {
		t.Errorf("stored label = %q, want the Linker's", rig.store.links[0].ResourceLabel)
	}
	// Empty and over-long ids.
	if rec := rig.link(rig.project, "slack", "channel", ""); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("empty id = %d", rec.Code)
	}
	if rec := rig.link(rig.project, "slack", "channel", strings.Repeat("x", 201)); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("long id = %d", rec.Code)
	}
}

func TestProjectIntegrationLinkKindRules(t *testing.T) {
	t.Parallel()
	rig := newLinkRig(t)
	if rec := rig.link(rig.project, "email", "x", "y"); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "nothing to link") {
		t.Errorf("a kind with no Linker = %d %s", rec.Code, rec.Body)
	}
	if rec := rig.link(rig.project, "github", "x", "y"); rec.Code != http.StatusNotFound {
		t.Errorf("an unregistered kind = %d", rec.Code)
	}
	rig.store.integs[integKey(rig.orgA, "slack")] = func() sqlc.OrganizationIntegration {
		r := rig.store.integs[integKey(rig.orgA, "slack")]
		r.Enabled = false
		return r
	}()
	if rec := rig.link(rig.project, "slack", "channel", "C1"); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "turned off") {
		t.Errorf("a disabled integration = %d %s", rec.Code, rec.Body)
	}
	if got := rig.list(t, rig.project); len(got.Body.Linkable) != 0 {
		t.Errorf("a disabled integration is offered: %+v", got.Body.Linkable)
	}
	// Not installed at all: the project's organization has none.
	delete(rig.store.integs, integKey(rig.orgA, "slack"))
	if rec := rig.link(rig.project, "slack", "channel", "C1"); rec.Code != http.StatusNotFound {
		t.Errorf("a kind the organization has not installed = %d", rec.Code)
	}
	// A provider failure is 502 and never carries the secret.
	rig2 := newLinkRig(t)
	rig2.linker.candErr = errors.New("slack said no to " + fakeToken)
	rec := rig2.link(rig2.project, "slack", "channel", "C1")
	if rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), fakeToken) || strings.Contains(rig2.logs.String(), fakeToken) {
		t.Errorf("a provider failure = %d, body or log carry a secret: %s", rec.Code, rec.Body)
	}
}

// TestProjectIntegrationPermissions: Read is every member's, linking and
// unlinking a Project Manager's, and listing what a kind offers is not a
// member's either, because it shows the provider's resources as the caller.
func TestProjectIntegrationPermissions(t *testing.T) {
	t.Parallel()
	rig := newLinkRig(t)
	rec := rig.link(rig.project, "slack", "channel", "C1")
	var made ProjectIntegrationLink
	_ = json.Unmarshal(rec.Body.Bytes(), &made)
	cand := pathOf(strings.Replace(ProjectIntegrationCandidatesPath, "{kind}", "slack", 1), rig.project)
	del := strings.Replace(pathOf(ProjectIntegrationLinkPath, rig.project), "{linkID}", made.ID, 1)

	rig.bind(t, roles.Contributor, rig.project)
	if rec := rig.do(http.MethodGet, pathOf(ProjectIntegrationsPath, rig.project), ""); rec.Code != http.StatusOK {
		t.Errorf("a Contributor lists = %d", rec.Code)
	}
	calls := rig.linker.candCalls
	for name, got := range map[string]int{
		"candidates": rig.do(http.MethodGet, cand, "").Code,
		"link":       rig.link(rig.project, "slack", "channel", "C1").Code,
		"unlink":     rig.do(http.MethodDelete, del, "").Code,
	} {
		if got != http.StatusForbidden {
			t.Errorf("a Contributor %s = %d, want 403", name, got)
		}
	}
	if rig.linker.candCalls != calls || len(rig.store.links) != 1 {
		t.Error("a refused call reached the integration or changed a link")
	}
	// Not a member at all.
	if _, err := rig.enforcer.RemoveFilteredGroupingPolicy(0, testSub); err != nil {
		t.Fatal(err)
	}
	if rec := rig.do(http.MethodGet, pathOf(ProjectIntegrationsPath, rig.project), ""); rec.Code != http.StatusForbidden {
		t.Errorf("a stranger lists = %d", rec.Code)
	}
}

// TestProjectIntegrationOtherOrganization: a Project Manager of a project in
// one organization reaches nothing of another's project, a link id of another
// project is no link, and an integration installed by another organization is
// never offered to this project.
func TestProjectIntegrationOtherOrganization(t *testing.T) {
	t.Parallel()
	rig := newLinkRig(t)
	rec := rig.link(rig.project, "slack", "channel", "C1")
	var made ProjectIntegrationLink
	_ = json.Unmarshal(rec.Body.Bytes(), &made)
	if rec.Code != http.StatusCreated {
		t.Fatalf("link = %d", rec.Code)
	}
	// The user manages project A only.
	for name, got := range map[string]int{
		"list":   rig.do(http.MethodGet, pathOf(ProjectIntegrationsPath, rig.other), "").Code,
		"link":   rig.link(rig.other, "slack", "channel", "C1").Code,
		"unlink": rig.do(http.MethodDelete, strings.Replace(pathOf(ProjectIntegrationLinkPath, rig.other), "{linkID}", made.ID, 1), "").Code,
	} {
		if got != http.StatusForbidden {
			t.Errorf("%s on another organization's project = %d, want 403", name, got)
		}
	}
	// Managing both projects: B's organization has installed nothing, so
	// nothing of A's is offered or linkable there, and A's link id is no link.
	if _, err := rig.enforcer.AddGroupingPolicy(testSub, roles.ProjectManager, rig.other); err != nil {
		t.Fatal(err)
	}
	if got := rig.list(t, rig.other); len(got.Body.Linkable) != 0 || len(got.Body.Links) != 0 {
		t.Errorf("project B sees organization A's integrations: %+v", got.Body)
	}
	if rec := rig.link(rig.other, "slack", "channel", "C1"); rec.Code != http.StatusNotFound {
		t.Errorf("link through another organization's integration = %d, want 404", rec.Code)
	}
	del := strings.Replace(pathOf(ProjectIntegrationLinkPath, rig.other), "{linkID}", made.ID, 1)
	if rec := rig.do(http.MethodDelete, del, ""); rec.Code != http.StatusNotFound {
		t.Errorf("unlink A's link through B = %d, want 404", rec.Code)
	}
	if len(rig.store.links) != 1 {
		t.Error("A's link was removed through B")
	}
}

func TestProjectIntegrationAuditFailureRollsBack(t *testing.T) {
	t.Parallel()
	rig := newLinkRig(t)
	rig.store.failAudit = true
	if rec := rig.link(rig.project, "slack", "channel", "C1"); rec.Code != http.StatusInternalServerError {
		t.Errorf("link with a failing audit = %d", rec.Code)
	}
	if len(rig.store.links) != 0 {
		t.Error("a link was stored without its audit row")
	}
}

func TestProjectIntegrationUnknownProjectAndLink(t *testing.T) {
	t.Parallel()
	rig := newLinkRig(t)
	if rec := rig.do(http.MethodDelete, strings.Replace(pathOf(ProjectIntegrationLinkPath, rig.project), "{linkID}", "not-a-uuid", 1), ""); rec.Code != http.StatusNotFound {
		t.Errorf("a malformed link id = %d", rec.Code)
	}
}

// checkedLinker adds a LinkChecker to the rig's linker (IMM-2983).
type checkedLinker struct {
	*linkerIntegration
	res integrations.LinkCheck
	err error
}

func (c *checkedLinker) CheckLink(context.Context, integrations.Host, integrations.Config, integrations.Resource) (integrations.LinkCheck, error) {
	return c.res, c.err
}

// IMM-2983: a LinkChecker's answer is reported with the link and never blocks
// it, a failing check is "unknown", a Refusal from the Linker is a 422 that
// says why, and the Host's client is the one the API was given.
func TestProjectIntegrationLinkCheckAndRefusal(t *testing.T) {
	t.Parallel()
	rig := newLinkRig(t)
	cl := &checkedLinker{linkerIntegration: rig.linker, res: integrations.LinkCheck{Status: "not_protected", Message: "main is open " + fakeToken}}
	reg := integrations.NewRegistry()
	if err := reg.Register(cl); err != nil {
		t.Fatal(err)
	}
	rig.api.reg = reg
	rec := rig.link(rig.project, "slack", "channel", "C1")
	var made ProjectIntegrationLink
	_ = json.Unmarshal(rec.Body.Bytes(), &made)
	if rec.Code != http.StatusCreated || made.Check == nil || made.Check.Status != "not_protected" || strings.Contains(rec.Body.String(), fakeToken) {
		t.Fatalf("link = %d %s", rec.Code, rec.Body)
	}
	// A failing check does not block the link and reads unknown.
	cl.err = errors.New("boom " + fakeToken)
	rec = rig.link(rig.project, "slack", "channel", "C2x")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("an unoffered resource = %d", rec.Code)
	}
	rig.linker.offered = append(rig.linker.offered, integrations.Resource{Kind: "channel", ID: "C3", Label: "#three"})
	rec = rig.link(rig.project, "slack", "channel", "C3")
	_ = json.Unmarshal(rec.Body.Bytes(), &made)
	if rec.Code != http.StatusCreated || made.Check == nil || made.Check.Status != "unknown" || strings.Contains(rec.Body.String(), "boom") {
		t.Fatalf("link with a failing check = %d %s", rec.Code, rec.Body)
	}
	// A Refusal from the Linker is a 422 that carries its words.
	rig.linker.candErr = integrations.Refusal("the installation is suspended")
	rec = rig.do(http.MethodGet, pathOf(strings.Replace(ProjectIntegrationCandidatesPath, "{kind}", "slack", 1), rig.project), "")
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "suspended") {
		t.Errorf("a refusal = %d %s", rec.Code, rec.Body)
	}
	rec = rig.link(rig.project, "slack", "channel", "C1")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("link while the Linker refuses = %d, want 422", rec.Code)
	}
}

// The Host a Linker gets uses the API's client, and fails closed without one.
func TestLinkHostClient(t *testing.T) {
	t.Parallel()
	own := &http.Client{}
	if (linkHost{client: own}).HTTP() != own {
		t.Error("the host did not hand out the API's client")
	}
	if _, err := (linkHost{}).HTTP().Get("http://127.0.0.1:1/"); err == nil {
		t.Error("a host with no client reached the network")
	}
	if NewProjectIntegrationsAPI(nil, nil, nil, nil).client == nil {
		t.Error("the production API has no public-address client")
	}
}

type truncLinker struct{ *linkerIntegration }

func (l truncLinker) CandidatesTruncated(ctx context.Context, h integrations.Host, cfg integrations.Config, u string) ([]integrations.Resource, bool, error) {
	rs, err := l.Candidates(ctx, h, cfg, u)
	return rs, true, err
}

// IMM-2983: a capped listing is flagged on the candidates answer.
func TestProjectIntegrationCandidatesSayTruncated(t *testing.T) {
	t.Parallel()
	rig := newLinkRig(t)
	path := pathOf(strings.Replace(ProjectIntegrationCandidatesPath, "{kind}", "slack", 1), rig.project)
	if rec := rig.do(http.MethodGet, path, ""); !strings.Contains(rec.Body.String(), `"truncated":false`) {
		t.Errorf("a whole listing = %s", rec.Body)
	}
	reg := integrations.NewRegistry()
	if err := reg.Register(truncLinker{rig.linker}); err != nil {
		t.Fatal(err)
	}
	rig.api.reg = reg
	if rec := rig.do(http.MethodGet, path, ""); !strings.Contains(rec.Body.String(), `"truncated":true`) {
		t.Errorf("a cut listing = %s", rec.Body)
	}
}
