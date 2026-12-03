package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/secretbox"
)

// The organization and install MCP server registries (IMM-2742) over an
// in-memory store. The SQL itself (the realm predicates, the rule drop) is
// mcp_server_tiers_db_test.go, which runs only where HUDDLE_TEST_DATABASE_URL
// is set.

type memTieredStore struct {
	mu       sync.Mutex
	orgs     map[pgtype.UUID]bool
	projects map[pgtype.UUID]pgtype.UUID // project -> organization
	rows     []sqlc.ProjectMcpServer
	oauth    map[pgtype.UUID]bool
	headers  map[pgtype.UUID][]byte // sealed header credentials (IMM-2744)
	rules    []sqlc.ProjectPermissionRule
	// orgRules and instRules are the tiers' own always-allow rules (IMM-2906).
	orgRules  []sqlc.OrgPermissionRule
	instRules []sqlc.InstallPermissionRule
	orgAudit  []sqlc.OrganizationAuditEvent
	instAud   []sqlc.InstanceAuditEvent
}

func (m *memTieredStore) GetOrganization(_ context.Context, id pgtype.UUID) (sqlc.Organization, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.orgs[id] {
		return sqlc.Organization{}, pgx.ErrNoRows
	}
	return sqlc.Organization{ID: id}, nil
}

func (m *memTieredStore) view(r sqlc.ProjectMcpServer) (bool, bool) { return m.oauth[r.ID], false }

func (m *memTieredStore) ListMCPServersInRealm(_ context.Context, a sqlc.ListMCPServersInRealmParams) ([]sqlc.ListMCPServersInRealmRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []sqlc.ListMCPServersInRealmRow
	for _, r := range m.rows {
		if inRealm(r, a.ProjectID, a.OrganizationID) {
			c, s := m.view(r)
			out = append(out, sqlc.ListMCPServersInRealmRow{ProjectMcpServer: r, OauthConnected: c, ClientSecretSet: s, HeaderValueSet: m.headers[r.ID] != nil})
		}
	}
	return out, nil
}

func (m *memTieredStore) GetMCPServerInRealm(_ context.Context, a sqlc.GetMCPServerInRealmParams) (sqlc.GetMCPServerInRealmRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.rows {
		if r.ID == a.ID && inRealm(r, a.ProjectID, a.OrganizationID) {
			c, s := m.view(r)
			return sqlc.GetMCPServerInRealmRow{ProjectMcpServer: r, OauthConnected: c, ClientSecretSet: s, HeaderValueSet: m.headers[r.ID] != nil}, nil
		}
	}
	return sqlc.GetMCPServerInRealmRow{}, pgx.ErrNoRows
}

func (m *memTieredStore) inTx(_ context.Context, fn func(tieredMCPTx) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	tx := &memTieredTx{m: m, rows: append([]sqlc.ProjectMcpServer(nil), m.rows...), rules: append([]sqlc.ProjectPermissionRule(nil), m.rules...),
		orgRules: append([]sqlc.OrgPermissionRule(nil), m.orgRules...), instRules: append([]sqlc.InstallPermissionRule(nil), m.instRules...),
		orgAudit: append([]sqlc.OrganizationAuditEvent(nil), m.orgAudit...), instAud: append([]sqlc.InstanceAuditEvent(nil), m.instAud...), oauth: map[pgtype.UUID]bool{}}
	for k, v := range m.oauth {
		tx.oauth[k] = v
	}
	tx.headers = map[pgtype.UUID][]byte{}
	for k, v := range m.headers {
		tx.headers[k] = v
	}
	if err := fn(tx); err != nil {
		return err
	}
	m.rows, m.rules, m.orgAudit, m.instAud, m.oauth, m.headers = tx.rows, tx.rules, tx.orgAudit, tx.instAud, tx.oauth, tx.headers
	m.orgRules, m.instRules = tx.orgRules, tx.instRules
	return nil
}

type memTieredTx struct {
	m         *memTieredStore
	rows      []sqlc.ProjectMcpServer
	rules     []sqlc.ProjectPermissionRule
	orgRules  []sqlc.OrgPermissionRule
	instRules []sqlc.InstallPermissionRule
	orgAudit  []sqlc.OrganizationAuditEvent
	instAud   []sqlc.InstanceAuditEvent
	oauth     map[pgtype.UUID]bool
	headers   map[pgtype.UUID][]byte
}

func (t *memTieredTx) LockOrganizationForMCPServers(_ context.Context, id pgtype.UUID) (pgtype.UUID, error) {
	if !t.m.orgs[id] {
		return pgtype.UUID{}, pgx.ErrNoRows
	}
	return id, nil
}
func (t *memTieredTx) LockInstallMCPServers(context.Context) error { return nil }

func (t *memTieredTx) LockMCPServerInRealm(_ context.Context, a sqlc.LockMCPServerInRealmParams) (sqlc.ProjectMcpServer, error) {
	for _, r := range t.rows {
		if r.ID == a.ID && inRealm(r, a.ProjectID, a.OrganizationID) {
			return r, nil
		}
	}
	return sqlc.ProjectMcpServer{}, pgx.ErrNoRows
}

func (t *memTieredTx) GetMCPServerIDByNameInRealm(_ context.Context, a sqlc.GetMCPServerIDByNameInRealmParams) (pgtype.UUID, error) {
	for _, r := range t.rows {
		if r.Name == a.Name && inRealm(r, a.ProjectID, a.OrganizationID) {
			return r.ID, nil
		}
	}
	return pgtype.UUID{}, pgx.ErrNoRows
}

func (t *memTieredTx) add(r sqlc.ProjectMcpServer) sqlc.ProjectMcpServer {
	now := pgtype.Timestamptz{Time: time.Now(), Valid: true}
	r.UpdatedBy, r.CreatedAt, r.UpdatedAt = r.CreatedBy, now, now
	t.rows = append(t.rows, r)
	return r
}

func (t *memTieredTx) InsertOrganizationMCPServer(_ context.Context, a sqlc.InsertOrganizationMCPServerParams) (sqlc.ProjectMcpServer, error) {
	return t.add(sqlc.ProjectMcpServer{ID: a.ID, OrganizationID: a.OrganizationID, Name: a.Name, Url: a.Url, Transport: a.Transport, AuthKind: a.AuthKind,
		OauthCallback: a.OauthCallback, HeaderName: a.HeaderName, Enabled: a.Enabled, Status: a.Status, CreatedBy: a.CreatedBy}), nil
}

func (t *memTieredTx) InsertInstallMCPServer(_ context.Context, a sqlc.InsertInstallMCPServerParams) (sqlc.ProjectMcpServer, error) {
	return t.add(sqlc.ProjectMcpServer{ID: a.ID, Name: a.Name, Url: a.Url, Transport: a.Transport, AuthKind: a.AuthKind,
		OauthCallback: a.OauthCallback, HeaderName: a.HeaderName, Enabled: a.Enabled, Status: a.Status, CreatedBy: a.CreatedBy}), nil
}

func (t *memTieredTx) UpdateMCPServerInRealm(_ context.Context, a sqlc.UpdateMCPServerInRealmParams) (int64, error) {
	for i := range t.rows {
		r := &t.rows[i]
		if r.ID == a.ID && inRealm(*r, a.ProjectID, a.OrganizationID) {
			r.Url, r.Transport, r.AuthKind, r.OauthCallback, r.HeaderName = a.Url, a.Transport, a.AuthKind, a.OauthCallback, a.HeaderName
			r.Enabled, r.Status, r.StatusDetail, r.UpdatedBy = a.Enabled, a.Status, a.StatusDetail, a.UpdatedBy
			return 1, nil
		}
	}
	return 0, nil
}

func (t *memTieredTx) DeleteMCPServerInRealm(_ context.Context, a sqlc.DeleteMCPServerInRealmParams) (int64, error) {
	for i, r := range t.rows {
		if r.ID == a.ID && inRealm(r, a.ProjectID, a.OrganizationID) {
			t.rows = append(t.rows[:i:i], t.rows[i+1:]...)
			delete(t.oauth, a.ID)
			delete(t.headers, a.ID) // the foreign key cascades
			return 1, nil
		}
	}
	return 0, nil
}

func (t *memTieredTx) DeleteProjectMCPOAuth(_ context.Context, id pgtype.UUID) (int64, error) {
	if !t.oauth[id] {
		return 0, nil
	}
	delete(t.oauth, id)
	return 1, nil
}

func (t *memTieredTx) UpsertMCPServerHeaderSecret(_ context.Context, a sqlc.UpsertMCPServerHeaderSecretParams) error {
	t.headers[a.ServerID] = append([]byte(nil), a.ValueCiphertext...)
	return nil
}

func (t *memTieredTx) DeleteMCPServerHeaderSecret(_ context.Context, id pgtype.UUID) (int64, error) {
	if t.headers[id] == nil {
		return 0, nil
	}
	delete(t.headers, id)
	return 1, nil
}

// DeleteInheritedPermissionRulesByToolPrefix mirrors the query: the rules of
// the projects of the organization (every project when it is NULL) that have
// no nearer server of the same name.
func (t *memTieredTx) DeleteInheritedPermissionRulesByToolPrefix(_ context.Context, a sqlc.DeleteInheritedPermissionRulesByToolPrefixParams) ([]pgtype.UUID, error) {
	var kept []sqlc.ProjectPermissionRule
	var dropped []pgtype.UUID
	for _, r := range t.rules {
		org := t.m.projects[r.ProjectID]
		nearer := false
		for _, n := range t.rows {
			if n.Name == a.Name && (n.ProjectID == r.ProjectID || (!a.OrganizationID.Valid && n.OrganizationID == org && n.OrganizationID.Valid)) {
				nearer = true
			}
		}
		if (!a.OrganizationID.Valid || org == a.OrganizationID) && strings.HasPrefix(r.ToolName, a.Prefix) && !nearer {
			dropped = append(dropped, r.ProjectID)
			continue
		}
		kept = append(kept, r)
	}
	t.rules = kept
	return dropped, nil
}

// DeleteOrgPermissionRulesByToolPrefix mirrors the query: the organization's
// rules, or with no organization every organization's except one that has a
// server of the same name of its own.
func (t *memTieredTx) DeleteOrgPermissionRulesByToolPrefix(_ context.Context, a sqlc.DeleteOrgPermissionRulesByToolPrefixParams) (int64, error) {
	var kept []sqlc.OrgPermissionRule
	var n int64
	for _, r := range t.orgRules {
		own := false
		for _, s := range t.rows {
			if s.Name == a.Name && !s.ProjectID.Valid && s.OrganizationID == r.OrganizationID {
				own = true
			}
		}
		if (!a.OrganizationID.Valid || r.OrganizationID == a.OrganizationID) && strings.HasPrefix(r.ToolName, a.Prefix) && !(!a.OrganizationID.Valid && own) {
			n++
			continue
		}
		kept = append(kept, r)
	}
	t.orgRules = kept
	return n, nil
}

func (t *memTieredTx) DeleteInstallPermissionRulesByToolPrefix(_ context.Context, prefix string) (int64, error) {
	var kept []sqlc.InstallPermissionRule
	var n int64
	for _, r := range t.instRules {
		if strings.HasPrefix(r.ToolName, prefix) {
			n++
			continue
		}
		kept = append(kept, r)
	}
	t.instRules = kept
	return n, nil
}

func (t *memTieredTx) InsertOrganizationAuditEvent(_ context.Context, a sqlc.InsertOrganizationAuditEventParams) error {
	t.orgAudit = append(t.orgAudit, sqlc.OrganizationAuditEvent{ID: a.ID, OrganizationID: a.OrganizationID, Actor: a.Actor, Kind: a.Kind, Action: a.Action, Subject: a.Subject})
	return nil
}

func (t *memTieredTx) InsertInstanceAuditEvent(_ context.Context, a sqlc.InsertInstanceAuditEventParams) error {
	t.instAud = append(t.instAud, sqlc.InstanceAuditEvent{ID: a.ID, Actor: a.Actor, Kind: a.Kind, Action: a.Action, Subject: a.Subject})
	return nil
}

type tieredRig struct {
	t       *testing.T
	store   *memTieredStore
	api     *TieredMCPServerAPI
	authz   *domainGrants
	h       http.Handler
	orgA    pgtype.UUID
	orgB    pgtype.UUID
	projA   pgtype.UUID // in orgA
	projB   pgtype.UUID // in orgB
	box     *secretbox.Box
	revoked []pgtype.UUID
	rules   []pgtype.UUID
	mu      sync.Mutex
}

func newTieredRig(t *testing.T) *tieredRig {
	t.Helper()
	rig := &tieredRig{t: t, authz: &domainGrants{}, store: &memTieredStore{orgs: map[pgtype.UUID]bool{}, projects: map[pgtype.UUID]pgtype.UUID{}, oauth: map[pgtype.UUID]bool{}, headers: map[pgtype.UUID][]byte{}}}
	for _, p := range []*pgtype.UUID{&rig.orgA, &rig.orgB, &rig.projA, &rig.projB} {
		id, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		*p = id
	}
	rig.store.orgs[rig.orgA], rig.store.orgs[rig.orgB] = true, true
	rig.store.projects[rig.projA], rig.store.projects[rig.projB] = rig.orgA, rig.orgB
	log := zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.AddSync(&lockedLog{}), zapcore.DebugLevel))
	box, err := secretbox.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	rig.box = box
	rig.api = &TieredMCPServerAPI{store: rig.store, log: log, urls: mcpURLPolicy{resolve: mcpResolve}, box: box}
	rig.api.revoker = func(ctx context.Context, _, srv pgtype.UUID, revoke func(context.Context) (bool, error)) (func(), error) {
		drop, err := revoke(ctx)
		if err != nil {
			return nil, err
		}
		if drop {
			rig.mu.Lock()
			rig.revoked = append(rig.revoked, srv)
			rig.mu.Unlock()
		}
		return func() {}, nil
	}
	rig.api.rulesChanged = func(_ context.Context, p pgtype.UUID) {
		rig.mu.Lock()
		rig.rules = append(rig.rules, p)
		rig.mu.Unlock()
	}
	rig.grantAll()
	r := NewRouter("t", "0").WithAuth(newMemStore(), rig.authz).WithLog(log)
	oPerm := func(p Permission) Permission { return InOrganization(p) }
	for _, err := range []error{
		Register(r, op(http.MethodGet, OrganizationMCPServersPath, oPerm(orgMCPRead)), rig.api.ListOrganization),
		Register(r, Operation{OperationID: "co", Method: http.MethodPost, Path: OrganizationMCPServersPath, Permission: oPerm(orgMCPCreate), DefaultStatus: http.StatusCreated}, rig.api.CreateOrganization),
		Register(r, op(http.MethodGet, OrganizationMCPServerPath, oPerm(orgMCPRead)), rig.api.GetOrganization),
		Register(r, op(http.MethodPatch, OrganizationMCPServerPath, oPerm(orgMCPPatch)), rig.api.PatchOrganization),
		Register(r, op(http.MethodDelete, OrganizationMCPServerPath, oPerm(orgMCPDelete)), rig.api.DeleteOrganization),
		Register(r, op(http.MethodGet, AdminMCPServersPath, instMCPRead), rig.api.ListInstall),
		Register(r, Operation{OperationID: "ci", Method: http.MethodPost, Path: AdminMCPServersPath, Permission: instMCPCreate, DefaultStatus: http.StatusCreated}, rig.api.CreateInstall),
		Register(r, op(http.MethodGet, AdminMCPServerPath, instMCPRead), rig.api.GetInstall),
		Register(r, op(http.MethodPatch, AdminMCPServerPath, instMCPPatch), rig.api.PatchInstall),
		Register(r, op(http.MethodDelete, AdminMCPServerPath, instMCPDelete), rig.api.DeleteInstall),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	rig.h = mustBuild(t, r, log)
	return rig
}

// grantAll lets the caller do everything in orgA and at the install tier.
func (rig *tieredRig) grantAll() {
	rig.authz.setScoped(rig.grants(uuidString(rig.orgA), orgMCPRead, orgMCPCreate, orgMCPPatch, orgMCPDelete, instMCPRead, instMCPCreate, instMCPPatch, instMCPDelete))
}

// grants keys perms: an Organization* one in org, an Install* one globally.
func (rig *tieredRig) grants(org string, perms ...Permission) map[string]bool {
	out := map[string]bool{}
	for _, p := range perms {
		o := ""
		if strings.HasPrefix(string(p.Resource), "Organization") {
			o = organizationDomainOf(org)
		}
		out["|"+o+"|"+string(p.Resource)+"|"+string(p.Verb)] = true
	}
	return out
}

func (rig *tieredRig) do(method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	rig.h.ServeHTTP(rec, req)
	return rec
}

func (rig *tieredRig) orgPath(org pgtype.UUID, suffix string) string {
	return "/api/v1/orgs/" + uuidString(org) + "/mcp-servers" + suffix
}

var _ = errors.New
var _ = db.Global
