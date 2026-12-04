package server

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/mail"
	"github.com/andrewmyhre/huddle/secretbox"
)

// An organization's email backend (IMM-2753) over an in-memory store, through
// a router with the permissions cmd/huddle-go registers the routes with
// (cmd/huddle-go/projectsecrets_test.go pins them).

var (
	emailRead  = Permission{Resource: OrganizationIntegrations, Verb: Read}
	emailPatch = Permission{Resource: OrganizationIntegrations, Verb: Patch}
)

type memEmailStore struct {
	mu        sync.Mutex
	orgs      map[pgtype.UUID]string
	rows      map[pgtype.UUID]sqlc.OrganizationIntegration
	audit     []sqlc.OrganizationAuditEvent
	failAudit bool
}

func (m *memEmailStore) GetOrganization(_ context.Context, id pgtype.UUID) (sqlc.Organization, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	name, ok := m.orgs[id]
	if !ok {
		return sqlc.Organization{}, pgx.ErrNoRows
	}
	return sqlc.Organization{ID: id, Name: name}, nil
}

func (m *memEmailStore) GetOrganizationIntegration(_ context.Context, a sqlc.GetOrganizationIntegrationParams) (sqlc.OrganizationIntegration, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rows[a.OrganizationID]
	if !ok || a.Kind != "email" {
		return sqlc.OrganizationIntegration{}, pgx.ErrNoRows
	}
	return r, nil
}

func (m *memEmailStore) inTx(_ context.Context, fn func(organizationEmailTx) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	tx := &memEmailTx{m: m, rows: map[pgtype.UUID]sqlc.OrganizationIntegration{}, audit: append([]sqlc.OrganizationAuditEvent(nil), m.audit...)}
	for k, v := range m.rows {
		tx.rows[k] = v
	}
	if err := fn(tx); err != nil {
		return err
	}
	m.rows, m.audit = tx.rows, tx.audit
	return nil
}

type memEmailTx struct {
	m     *memEmailStore
	rows  map[pgtype.UUID]sqlc.OrganizationIntegration
	audit []sqlc.OrganizationAuditEvent
}

func (t *memEmailTx) LockOrganizationForEmail(_ context.Context, id pgtype.UUID) (pgtype.UUID, error) {
	if _, ok := t.m.orgs[id]; !ok {
		return pgtype.UUID{}, pgx.ErrNoRows
	}
	return id, nil
}

func (t *memEmailTx) GetOrganizationIntegration(_ context.Context, a sqlc.GetOrganizationIntegrationParams) (sqlc.OrganizationIntegration, error) {
	r, ok := t.rows[a.OrganizationID]
	if !ok || a.Kind != "email" {
		return sqlc.OrganizationIntegration{}, pgx.ErrNoRows
	}
	return r, nil
}

func (t *memEmailTx) UpsertOrganizationIntegration(_ context.Context, a sqlc.UpsertOrganizationIntegrationParams) (sqlc.OrganizationIntegration, error) {
	r := sqlc.OrganizationIntegration{ID: a.ID, OrganizationID: a.OrganizationID, Kind: a.Kind, Enabled: a.Enabled, Config: a.Config,
		SecretsCiphertext: a.SecretsCiphertext, SecretsVersion: a.SecretsVersion, UpdatedBy: a.UpdatedBy,
		UpdatedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true}}
	if prev, ok := t.rows[a.OrganizationID]; ok {
		r.ID, r.CreatedAt = prev.ID, prev.CreatedAt
	}
	t.rows[a.OrganizationID] = r
	return r, nil
}

func (t *memEmailTx) InsertOrganizationAuditEvent(_ context.Context, a sqlc.InsertOrganizationAuditEventParams) error {
	if t.m.failAudit {
		return errors.New("audit write failed")
	}
	t.audit = append(t.audit, sqlc.OrganizationAuditEvent{ID: a.ID, OrganizationID: a.OrganizationID, Actor: a.Actor, Kind: a.Kind, Action: a.Action, Subject: a.Subject})
	return nil
}

type emailRig struct {
	store  *memEmailStore
	api    *OrganizationEmailAPI
	authz  *orgGrants
	h      http.Handler
	logs   *lockedLog
	org    string
	orgID  pgtype.UUID
	box    *secretbox.Box
	fake   *mail.Fake
	built  []mail.Config
	lookup map[string][]netip.Addr
	dialed []string
}

func newEmailRig(t *testing.T) *emailRig {
	t.Helper()
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	rig := &emailRig{store: &memEmailStore{orgs: map[pgtype.UUID]string{id: "Acme Corp"}, rows: map[pgtype.UUID]sqlc.OrganizationIntegration{}},
		authz: &orgGrants{}, logs: &lockedLog{}, org: uuidString(id), orgID: id, box: box, fake: &mail.Fake{},
		lookup: map[string][]netip.Addr{"smtp.example.com": {netip.MustParseAddr("8.8.8.8")}}}
	log := zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.AddSync(rig.logs), zapcore.DebugLevel))
	rig.api = &OrganizationEmailAPI{store: rig.store, box: box, log: log, now: time.Now,
		newSender: func(c mail.Config) (mail.Sender, error) { rig.built = append(rig.built, c); return rig.fake, nil },
		lookup: func(_ context.Context, host string) ([]netip.Addr, error) {
			if a, ok := rig.lookup[strings.TrimSuffix(host, ".")]; ok {
				return a, nil
			}
			return nil, errors.New("no such host")
		},
		dial: func(_ context.Context, _, addr string) (net.Conn, error) {
			rig.dialed = append(rig.dialed, addr)
			return nil, errors.New("dial stub")
		}}
	rig.grant(emailRead, emailPatch)
	r := NewRouter("t", "0").WithAuth(newMemStore(), rig.authz).WithLog(log)
	for _, err := range []error{
		Register(r, op(http.MethodGet, OrganizationEmailPath, InOrganization(emailRead)), rig.api.Get),
		Register(r, op(http.MethodPut, OrganizationEmailPath, InOrganization(emailPatch)), rig.api.Set),
		Register(r, op(http.MethodPost, OrganizationEmailTestPath, InOrganization(emailPatch)), rig.api.Test),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	rig.h = mustBuild(t, r, log)
	return rig
}

func (rig *emailRig) grant(perms ...Permission) {
	out := map[string]bool{}
	for _, p := range perms {
		out[organizationDomainOf(rig.org)+"|"+string(p.Resource)+"|"+string(p.Verb)] = true
	}
	rig.authz.set(out)
}

func (rig *emailRig) do(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, strings.Replace(path, "{"+OrganizationIDParam+"}", rig.org, 1), strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	rig.h.ServeHTTP(rec, req)
	return rec
}

func (rig *emailRig) put(t *testing.T, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(body)
	return rig.do(t, http.MethodPut, OrganizationEmailPath, string(b))
}

func (rig *emailRig) get(t *testing.T) (int, OrganizationEmailSettings, string) {
	t.Helper()
	rec := rig.do(t, http.MethodGet, OrganizationEmailPath, "")
	var out OrganizationEmailSettings
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%v: %s", err, rec.Body)
		}
	}
	return rec.Code, out, rec.Body.String()
}

const (
	sesKey    = "AKIAFAKEKEY0000001"
	sesSecret = "ses-secret-value-do-not-leak-0001"
	smtpPass  = "smtp-password-do-not-leak-0001"
)

func sesBody(mod func(map[string]any)) map[string]any {
	b := map[string]any{"kind": "ses", "sender_address": "agents@acme.example",
		"ses": map[string]any{"region": "us-east-1", "access_key_id": sesKey, "secret_access_key": sesSecret}}
	if mod != nil {
		mod(b)
	}
	return b
}

func smtpBody(mod func(map[string]any)) map[string]any {
	b := map[string]any{"kind": "smtp", "sender_address": "agents@acme.example",
		"smtp": map[string]any{"host": "smtp.example.com", "port": 587, "tls": "starttls", "username": "mailer", "password": smtpPass}}
	if mod != nil {
		mod(b)
	}
	return b
}

func inner(b map[string]any, k string) map[string]any { return b[k].(map[string]any) }

type netipAddr = netip.Addr

func mustAddr(s string) netip.Addr { return netip.MustParseAddr(s) }

// stored is the organization's backend as the store holds it, secrets opened.
func (rig *emailRig) stored(t *testing.T) emailBackend {
	t.Helper()
	row, ok := rig.store.rows[rig.orgID]
	if !ok {
		t.Fatal("no stored email backend")
	}
	b, err := rig.api.decodeEmail(row)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
