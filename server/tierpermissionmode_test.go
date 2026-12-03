package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The organization and install default permission mode routes (IMM-2928)
// over an in-memory store with the semantics of db/query/permission_modes.sql.

type memModeStore struct {
	mu       sync.Mutex
	orgs     map[pgtype.UUID]bool
	orgMode  map[pgtype.UUID]pgtype.Text
	install  pgtype.Text
	audit    []string
	failSets bool
}

func (m *memModeStore) GetOrganization(_ context.Context, id pgtype.UUID) (sqlc.Organization, error) {
	if !m.orgs[id] {
		return sqlc.Organization{}, pgx.ErrNoRows
	}
	return sqlc.Organization{ID: id}, nil
}
func (m *memModeStore) GetOrganizationPermissionMode(_ context.Context, id pgtype.UUID) (pgtype.Text, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.orgMode[id]
	if !ok {
		return pgtype.Text{}, pgx.ErrNoRows
	}
	return v, nil
}
func (m *memModeStore) GetInstallPermissionMode(context.Context) (pgtype.Text, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.install, nil
}
func (m *memModeStore) inTx(_ context.Context, fn func(tierModeTx) error) error {
	return fn((*memModeTx)(m))
}

type memModeTx memModeStore

func (t *memModeTx) LockOrganizationForInstructions(_ context.Context, id pgtype.UUID) (pgtype.UUID, error) {
	if !t.orgs[id] {
		return pgtype.UUID{}, pgx.ErrNoRows
	}
	return id, nil
}
func (t *memModeTx) LockInstallPermissionMode(context.Context) error { return nil }
func (t *memModeTx) GetOrganizationPermissionMode(_ context.Context, id pgtype.UUID) (pgtype.Text, error) {
	v, ok := t.orgMode[id]
	if !ok {
		return pgtype.Text{}, pgx.ErrNoRows
	}
	return v, nil
}
func (t *memModeTx) SetOrganizationPermissionMode(_ context.Context, a sqlc.SetOrganizationPermissionModeParams) error {
	if t.failSets {
		return pgx.ErrTxClosed
	}
	t.orgMode[a.OrganizationID] = a.Mode
	return nil
}
func (t *memModeTx) GetInstallPermissionMode(context.Context) (pgtype.Text, error) {
	return t.install, nil
}
func (t *memModeTx) SetInstallPermissionMode(_ context.Context, mode pgtype.Text) error {
	if t.failSets {
		return pgx.ErrTxClosed
	}
	t.install = mode
	return nil
}
func (t *memModeTx) InsertOrganizationAuditEvent(_ context.Context, p sqlc.InsertOrganizationAuditEventParams) error {
	t.audit = append(t.audit, "organization "+p.Kind+" "+p.Action+" "+p.Subject+" "+p.Actor+" "+uuidString(p.OrganizationID))
	return nil
}
func (t *memModeTx) InsertInstanceAuditEvent(_ context.Context, p sqlc.InsertInstanceAuditEventParams) error {
	t.audit = append(t.audit, "instance "+p.Kind+" "+p.Action+" "+p.Subject+" "+p.Actor)
	return nil
}

type modeRig struct {
	t     *testing.T
	store *memModeStore
	api   *TierPermissionModeAPI
	authz *domainGrants
	h     http.Handler
	org   pgtype.UUID
}

func newTierModeRig(t *testing.T) *modeRig {
	t.Helper()
	org, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	rig := &modeRig{t: t, authz: &domainGrants{}, org: org,
		store: &memModeStore{orgs: map[pgtype.UUID]bool{org: true}, orgMode: map[pgtype.UUID]pgtype.Text{}}}
	log := zap.NewNop()
	rig.api = &TierPermissionModeAPI{store: rig.store, log: log}
	orgPerm := func(v Verb) Permission {
		return InOrganization(Permission{Resource: OrganizationPermissionRules, Verb: v})
	}
	instPerm := func(v Verb) Permission { return Permission{Resource: InstallPermissionRules, Verb: v} }
	r := NewRouter("t", "0").WithAuth(newMemStore(), rig.authz).WithLog(log)
	for _, err := range []error{
		Register(r, Operation{OperationID: "go", Method: http.MethodGet, Path: OrganizationPermissionModePath, Permission: orgPerm(Read)}, rig.api.GetOrganization),
		Register(r, Operation{OperationID: "so", Method: http.MethodPut, Path: OrganizationPermissionModePath, Permission: orgPerm(Create)}, rig.api.SetOrganization),
		Register(r, Operation{OperationID: "gi", Method: http.MethodGet, Path: AdminPermissionModePath, Permission: instPerm(Read)}, rig.api.GetInstall),
		Register(r, Operation{OperationID: "si", Method: http.MethodPut, Path: AdminPermissionModePath, Permission: instPerm(Create)}, rig.api.SetInstall),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	rig.h = mustBuild(t, r, log)
	rig.grant(OrganizationPermissionRules, InstallPermissionRules)
	return rig
}

// grant gives every verb of the resources, the organization ones in rig.org.
func (rig *modeRig) grant(resources ...Resource) {
	g := map[string]bool{}
	for _, res := range resources {
		for _, v := range []Verb{Read, Create, Delete} {
			o := ""
			if res == OrganizationPermissionRules {
				o = organizationDomainOf(uuidString(rig.org))
			}
			g["|"+o+"|"+string(res)+"|"+string(v)] = true
		}
	}
	rig.authz.setScoped(g)
}

func (rig *modeRig) send(method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	rig.h.ServeHTTP(rec, req)
	return rec
}

func (rig *modeRig) orgPath() string {
	return "/api/v1/orgs/" + uuidString(rig.org) + "/permission-mode"
}

func decodeTierMode(t *testing.T, rec *httptest.ResponseRecorder) TierPermissionModeOutput {
	t.Helper()
	var out TierPermissionModeOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatalf("decode %q: %v", rec.Body, err)
	}
	return out
}

// TestTierModeOrganizationAndInstall: reads and writes at both tiers show the
// effective mode with its source, the tier's own setting and what unsetting
// it would give; null clears; a repeat is not audited; each change is audited
// once in the right table with who and the mode it replaced.
// Kills: reading the install's mode for the organization (the org read shows
// source install); auditing a repeat (audit count); writing the install audit
// to the organization table (the audit prefix); not clearing on null.
func TestTierModeOrganizationAndInstall(t *testing.T) {
	t.Parallel()
	rig := newTierModeRig(t)
	put := func(path, mode string) TierPermissionModeOutput {
		t.Helper()
		rec := rig.send(http.MethodPut, path, `{"mode":`+mode+`}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("PUT %s %s = %d: %s", path, mode, rec.Code, rec.Body)
		}
		return decodeTierMode(t, rec)
	}
	get := func(path string) TierPermissionModeOutput {
		t.Helper()
		rec := rig.send(http.MethodGet, path, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", path, rec.Code, rec.Body)
		}
		return decodeTierMode(t, rec)
	}
	b := get(rig.orgPath()).Body
	if b.Mode != "ask" || b.Source != "default" || b.OwnMode != nil {
		t.Fatalf("fresh organization = %+v", b.PermissionDefaultBody)
	}
	// Install auto: an organization with none inherits it.
	b = put(AdminPermissionModePath, `"auto"`).Body
	if b.Mode != "auto" || b.Source != "install" || b.OwnMode == nil || *b.OwnMode != "auto" || b.PreviousMode != "inherit" {
		t.Fatalf("install set = %+v prev %q", b.PermissionDefaultBody, b.PreviousMode)
	}
	b = get(rig.orgPath()).Body
	if b.Mode != "auto" || b.Source != "install" || b.OwnMode != nil || b.InheritedMode != "auto" || b.InheritedSource != "install" {
		t.Fatalf("organization under install auto = %+v", b.PermissionDefaultBody)
	}
	// The organization's own value wins and the label shows the install's.
	b = put(rig.orgPath(), `"ask"`).Body
	if b.Mode != "ask" || b.Source != "organization" || *b.OwnMode != "ask" || b.InheritedMode != "auto" || b.InheritedSource != "install" || b.PreviousMode != "inherit" {
		t.Fatalf("organization ask over install auto = %+v prev %q", b.PermissionDefaultBody, b.PreviousMode)
	}
	put(rig.orgPath(), `"ask"`) // a repeat
	b = put(rig.orgPath(), `null`).Body
	if b.Mode != "auto" || b.OwnMode != nil || b.PreviousMode != "ask" {
		t.Fatalf("organization cleared = %+v prev %q", b.PermissionDefaultBody, b.PreviousMode)
	}
	b = put(AdminPermissionModePath, `null`).Body
	if b.Mode != "ask" || b.Source != "default" || b.OwnMode != nil || b.InheritedSource != "default" {
		t.Fatalf("install cleared = %+v", b.PermissionDefaultBody)
	}
	// An absent mode is null too.
	if rec := rig.send(http.MethodPut, rig.orgPath(), `{}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT {} = %d", rec.Code)
	}
	org := uuidString(rig.org)
	want := []string{
		"instance permission_mode patch install default: inherit -> auto " + testSub,
		"organization permission_mode set organization default: inherit -> ask " + testSub + " " + org,
		"organization permission_mode delete organization default: ask -> inherit " + testSub + " " + org,
		"instance permission_mode delete install default: auto -> inherit " + testSub,
	}
	if strings.Join(rig.store.audit, "\n") != strings.Join(want, "\n") {
		t.Fatalf("audit rows:\n%s\nwant:\n%s", strings.Join(rig.store.audit, "\n"), strings.Join(want, "\n"))
	}
}

// TestTierModeRefusals: an unknown mode is 422, the install organization is
// not an organization here, a write that fails stores nothing and audits
// nothing, and every handler refuses a token and an anonymous caller.
// Kills: validating by emptiness only (yolo is stored); skipping the token
// check on the read.
func TestTierModeRefusals(t *testing.T) {
	t.Parallel()
	rig := newTierModeRig(t)
	for _, body := range []string{`{"mode":"yolo"}`, `{"mode":""}`} {
		if rec := rig.send(http.MethodPut, rig.orgPath(), body); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("PUT %s = %d, want 422", body, rec.Code)
		}
		if rec := rig.send(http.MethodPut, AdminPermissionModePath, body); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("install PUT %s = %d, want 422", body, rec.Code)
		}
	}
	rig.store.orgs[mustUUID(t, db.InstallOrganizationID)] = true
	if _, err := rig.api.resolveOrg(context.Background(), db.InstallOrganizationID); err == nil || !strings.Contains(err.Error(), "no such organization") {
		t.Errorf("resolveOrg(install) = %v", err)
	}
	if rec := rig.send(http.MethodGet, "/api/v1/orgs/"+uuidString(mustUUID(t, "e0000000-0000-4000-8000-0000000000e0"))+"/permission-mode", ""); rec.Code == http.StatusOK {
		t.Errorf("GET of an organization with no grant = %d", rec.Code)
	}
	rig.store.failSets = true
	if rec := rig.send(http.MethodPut, rig.orgPath(), `{"mode":"auto"}`); rec.Code != http.StatusInternalServerError {
		t.Errorf("a failing write = %d, want 500", rec.Code)
	}
	if len(rig.store.audit) != 0 || len(rig.store.orgMode) != 0 {
		t.Errorf("refused writes left state: audit %v modes %v", rig.store.audit, rig.store.orgMode)
	}

	tok := noteRequestToken(context.Background(), &Token{Name: "t"})
	rid := uuidString(rig.org)
	calls := map[string]func(context.Context) error{
		"org get": func(c context.Context) error {
			_, e := rig.api.GetOrganization(c, &OrganizationPermissionModeInput{OrgID: rid})
			return e
		},
		"org set": func(c context.Context) error {
			_, e := rig.api.SetOrganization(c, &SetOrganizationPermissionModeInput{OrgID: rid})
			return e
		},
		"install get": func(c context.Context) error { _, e := rig.api.GetInstall(c, &struct{}{}); return e },
		"install set": func(c context.Context) error {
			_, e := rig.api.SetInstall(c, &SetInstallPermissionModeInput{})
			return e
		},
	}
	for name, call := range calls {
		if err := call(tok); err == nil || !strings.Contains(err.Error(), "cannot") {
			t.Errorf("%s with a token = %v, want a refusal", name, err)
		}
	}
	for _, name := range []string{"org set", "install set"} {
		if err := calls[name](context.Background()); err == nil || !strings.Contains(err.Error(), "signed-in") {
			t.Errorf("%s with no caller = %v, want a refusal", name, err)
		}
	}
}

// TestTierModeRoutesNeedTheirPermission: reading needs Read and any write,
// including back to inherit, needs Create, at the tier's own scope; Delete
// alone is not enough; a grant in another organization does not reach this
// one.
// Kills: guarding a write with Read (the Read-only write is 200).
func TestTierModeRoutesNeedTheirPermission(t *testing.T) {
	t.Parallel()
	rig := newTierModeRig(t)
	grantOnly := func(res Resource, v Verb) {
		o := ""
		if res == OrganizationPermissionRules {
			o = organizationDomainOf(uuidString(rig.org))
		}
		rig.authz.setScoped(map[string]bool{"|" + o + "|" + string(res) + "|" + string(v): true})
	}
	type route struct {
		method, path, body string
		res                Resource
		verb               Verb
	}
	routes := []route{
		{"GET", rig.orgPath(), "", OrganizationPermissionRules, Read},
		{"PUT", rig.orgPath(), `{"mode":"auto"}`, OrganizationPermissionRules, Create},
		{"PUT", rig.orgPath(), `{"mode":null}`, OrganizationPermissionRules, Create},
		{"GET", AdminPermissionModePath, "", InstallPermissionRules, Read},
		{"PUT", AdminPermissionModePath, `{"mode":"auto"}`, InstallPermissionRules, Create},
		{"PUT", AdminPermissionModePath, `{"mode":null}`, InstallPermissionRules, Create},
	}
	for _, rt := range routes {
		for _, v := range []Verb{Read, Create, Delete} {
			grantOnly(rt.res, v)
			rec := rig.send(rt.method, rt.path, rt.body)
			if v == rt.verb && rec.Code != http.StatusOK {
				t.Errorf("%s %s %s with only %s = %d %s, want 200", rt.method, rt.path, rt.body, v, rec.Code, rec.Body)
			}
			if v != rt.verb && rec.Code != http.StatusForbidden {
				t.Errorf("%s %s %s with only %s = %d, want 403", rt.method, rt.path, rt.body, v, rec.Code)
			}
		}
	}
	// The organization tier's grant does not reach the install route, nor the reverse.
	grantOnly(OrganizationPermissionRules, Create)
	if rec := rig.send("PUT", AdminPermissionModePath, `{"mode":"auto"}`); rec.Code != http.StatusForbidden {
		t.Errorf("install route with an organization grant = %d, want 403", rec.Code)
	}
	grantOnly(InstallPermissionRules, Create)
	if rec := rig.send("PUT", rig.orgPath(), `{"mode":"auto"}`); rec.Code != http.StatusForbidden {
		t.Errorf("organization route with an install grant = %d, want 403", rec.Code)
	}
}
