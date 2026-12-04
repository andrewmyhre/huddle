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
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/integrations"
	"github.com/andrewmyhre/huddle/secretbox"
)

// An organization's integrations (IMM-2995) over an in-memory store, through a
// router with the permissions cmd/huddle-go registers the routes with
// (cmd/huddle-go/projectsecrets_test.go pins them).

var (
	integRead   = Permission{Resource: OrganizationIntegrations, Verb: Read}
	integPatch  = Permission{Resource: OrganizationIntegrations, Verb: Patch}
	integDelete = Permission{Resource: OrganizationIntegrations, Verb: Delete}
)

const (
	fakeToken  = "fake-bot-token-do-not-leak-0001"
	fakeSecret = "fake-signing-secret-do-not-leak-0002"
)

// orgFakeSchema is the org level of the fake: a public workspace name, a
// server-set team id, two secrets (one required).
const orgFakeSchema = `{"type":"object","required":["workspace","bot_token"],"properties":{
 "workspace":{"type":"string","maxLength":40},
 "region":{"type":"string"},
 "team_id":{"type":"string","readOnly":true},
 "app_ref":{"type":"string","readOnly":true},
 "bot_token":{"type":"string","writeOnly":true},
 "signing_secret":{"type":"string","writeOnly":true}}}`

// fakeIntegration stands in for a concrete integration. By default it lists
// the org level only; set schemas for another set of levels and requires for
// a dependency. A Validate can be told to fail with a message carrying a
// secret.
type fakeIntegration struct {
	kind            string
	validated       []integrations.Config
	validatedLevels []integrations.Level
	failWith        string
	schemas         map[integrations.Level]string
	requires        []integrations.Kind
}

func (f *fakeIntegration) levelSchemas() map[integrations.Level]string {
	if f.schemas != nil {
		return f.schemas
	}
	return map[integrations.Level]string{integrations.LevelOrg: orgFakeSchema}
}

func (f *fakeIntegration) Kind() string                      { return f.kind }
func (f *fakeIntegration) Display() integrations.Display     { return integrations.Display{Name: "Fake"} }
func (f *fakeIntegration) AuthModel() integrations.AuthModel { return integrations.AuthKeys }
func (f *fakeIntegration) Requires() []integrations.Kind     { return f.requires }
func (f *fakeIntegration) Levels() []integrations.Level {
	var out []integrations.Level
	for _, l := range integrations.AllLevels {
		if _, ok := f.levelSchemas()[l]; ok {
			out = append(out, l)
		}
	}
	return out
}
func (f *fakeIntegration) Schema(l integrations.Level) json.RawMessage {
	return json.RawMessage(f.levelSchemas()[l])
}
func (f *fakeIntegration) Validate(_ context.Context, l integrations.Level, c integrations.Config) error {
	f.validated = append(f.validated, c)
	f.validatedLevels = append(f.validatedLevels, l)
	if f.failWith != "" {
		return errors.New(f.failWith)
	}
	return nil
}
func (f *fakeIntegration) Test(context.Context, integrations.Host, integrations.Config) (integrations.TestResult, error) {
	return integrations.TestResult{OK: true}, nil
}

type memIntegrationStore struct {
	mu        sync.Mutex
	orgs      map[pgtype.UUID]string
	rows      map[string]sqlc.OrganizationIntegration // org uuid + "/" + kind
	audit     []sqlc.OrganizationAuditEvent
	failAudit bool
	upsertErr error
}

func integKey(org pgtype.UUID, kind string) string { return uuidString(org) + "/" + kind }

func (m *memIntegrationStore) ListOrganizationIntegrations(_ context.Context, org pgtype.UUID) ([]sqlc.OrganizationIntegration, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []sqlc.OrganizationIntegration
	for _, r := range m.rows {
		if r.OrganizationID == org {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *memIntegrationStore) GetOrganizationIntegration(_ context.Context, a sqlc.GetOrganizationIntegrationParams) (sqlc.OrganizationIntegration, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rows[integKey(a.OrganizationID, a.Kind)]
	if !ok {
		return r, pgx.ErrNoRows
	}
	return r, nil
}

func (m *memIntegrationStore) inTx(_ context.Context, fn func(organizationIntegrationTx) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	tx := &memIntegrationTx{m: m, rows: map[string]sqlc.OrganizationIntegration{}, audit: append([]sqlc.OrganizationAuditEvent(nil), m.audit...)}
	for k, v := range m.rows {
		tx.rows[k] = v
	}
	if err := fn(tx); err != nil {
		return err
	}
	m.rows, m.audit = tx.rows, tx.audit
	return nil
}

func (t *memIntegrationTx) ListProjectConfigsOfIntegration(context.Context, pgtype.UUID) ([]sqlc.ListProjectConfigsOfIntegrationRow, error) {
	return nil, nil
}

type memIntegrationTx struct {
	m     *memIntegrationStore
	rows  map[string]sqlc.OrganizationIntegration
	audit []sqlc.OrganizationAuditEvent
}

func (t *memIntegrationTx) LockOrganizationForIntegrations(_ context.Context, id pgtype.UUID) (pgtype.UUID, error) {
	if _, ok := t.m.orgs[id]; !ok {
		return pgtype.UUID{}, pgx.ErrNoRows
	}
	return id, nil
}

func (t *memIntegrationTx) GetOrganizationIntegration(_ context.Context, a sqlc.GetOrganizationIntegrationParams) (sqlc.OrganizationIntegration, error) {
	r, ok := t.rows[integKey(a.OrganizationID, a.Kind)]
	if !ok {
		return r, pgx.ErrNoRows
	}
	return r, nil
}

func (t *memIntegrationTx) UpsertOrganizationIntegration(_ context.Context, a sqlc.UpsertOrganizationIntegrationParams) (sqlc.OrganizationIntegration, error) {
	if t.m.upsertErr != nil {
		return sqlc.OrganizationIntegration{}, t.m.upsertErr
	}
	k := integKey(a.OrganizationID, a.Kind)
	r := sqlc.OrganizationIntegration{ID: a.ID, OrganizationID: a.OrganizationID, Kind: a.Kind, Enabled: a.Enabled, Config: a.Config,
		SecretsCiphertext: a.SecretsCiphertext, SecretsVersion: a.SecretsVersion, UpdatedBy: a.UpdatedBy,
		CreatedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true}, UpdatedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true}}
	if prev, ok := t.rows[k]; ok {
		r.ID, r.CreatedAt = prev.ID, prev.CreatedAt
	}
	t.rows[k] = r
	return r, nil
}

func (t *memIntegrationTx) DeleteOrganizationIntegration(_ context.Context, a sqlc.DeleteOrganizationIntegrationParams) (int64, error) {
	k := integKey(a.OrganizationID, a.Kind)
	if _, ok := t.rows[k]; !ok {
		return 0, nil
	}
	delete(t.rows, k)
	return 1, nil
}

func (t *memIntegrationTx) InsertOrganizationAuditEvent(_ context.Context, a sqlc.InsertOrganizationAuditEventParams) error {
	if t.m.failAudit {
		return errors.New("audit write failed")
	}
	t.audit = append(t.audit, sqlc.OrganizationAuditEvent{ID: a.ID, OrganizationID: a.OrganizationID, Actor: a.Actor, Kind: a.Kind, Action: a.Action, Subject: a.Subject})
	return nil
}

type integRig struct {
	store *memIntegrationStore
	api   *OrganizationIntegrationsAPI
	authz *orgGrants
	h     http.Handler
	logs  *lockedLog
	org   string
	orgID pgtype.UUID
	fake  *fakeIntegration
}

func newIntegRig(t *testing.T) *integRig {
	t.Helper()
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	reg := integrations.NewRegistry()
	fake := &fakeIntegration{kind: integrations.KindSlack}
	if err := reg.Register(fake); err != nil {
		t.Fatal(err)
	}
	rig := &integRig{store: &memIntegrationStore{orgs: map[pgtype.UUID]string{id: "Acme Corp"}, rows: map[string]sqlc.OrganizationIntegration{}},
		authz: &orgGrants{}, logs: &lockedLog{}, org: uuidString(id), orgID: id, fake: fake}
	log := zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.AddSync(rig.logs), zapcore.DebugLevel))
	rig.api = &OrganizationIntegrationsAPI{store: rig.store, box: box, reg: reg, log: log}
	rig.grant(integRead, integPatch, integDelete)
	r := NewRouter("t", "0").WithAuth(newMemStore(), rig.authz).WithLog(log)
	for _, err := range []error{
		Register(r, op(http.MethodGet, OrganizationIntegrationsPath, InOrganization(integRead)), rig.api.List),
		Register(r, op(http.MethodGet, OrganizationIntegrationKindsPath, InOrganization(integRead)), rig.api.Kinds),
		Register(r, op(http.MethodGet, OrganizationIntegrationPath, InOrganization(integRead)), rig.api.Get),
		Register(r, op(http.MethodPut, OrganizationIntegrationPath, InOrganization(integPatch)), rig.api.Set),
		Register(r, op(http.MethodDelete, OrganizationIntegrationPath, InOrganization(integDelete)), rig.api.Delete),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	rig.h = mustBuild(t, r, log)
	return rig
}

func (rig *integRig) grant(perms ...Permission) {
	out := map[string]bool{}
	for _, p := range perms {
		out[organizationDomainOf(rig.org)+"|"+string(p.Resource)+"|"+string(p.Verb)] = true
	}
	rig.authz.set(out)
}

func (rig *integRig) do(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	path = strings.Replace(strings.Replace(path, "{"+OrganizationIDParam+"}", rig.org, 1), "{kind}", "slack", 1)
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	rig.h.ServeHTTP(rec, req)
	return rec
}

func (rig *integRig) put(t *testing.T, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(body)
	return rig.do(t, http.MethodPut, OrganizationIntegrationPath, string(b))
}

func (rig *integRig) get(t *testing.T) (int, OrganizationIntegration, string) {
	t.Helper()
	rec := rig.do(t, http.MethodGet, OrganizationIntegrationPath, "")
	var out OrganizationIntegration
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%v: %s", err, rec.Body)
		}
	}
	return rec.Code, out, rec.Body.String()
}

func (rig *integRig) row() sqlc.OrganizationIntegration {
	return rig.store.rows[integKey(rig.orgID, integrations.KindSlack)]
}

func integBody(mod func(map[string]any)) map[string]any {
	b := map[string]any{"config": map[string]any{"workspace": "acme"},
		"secrets": map[string]any{"bot_token": fakeToken, "signing_secret": fakeSecret}}
	if mod != nil {
		mod(b)
	}
	return b
}

var errUnique = &pgconn.PgError{Code: "23505", ConstraintName: "organization_integrations_slack_team_key"}
