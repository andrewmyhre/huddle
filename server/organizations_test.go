package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/settings"
)

// The organizations API (IMM-2184) over the real role definitions on the
// in-memory enforcer and an in-memory store, so every permission check runs
// as in production and no database is needed. The SQL itself is tested
// against Postgres in organizations_db_test.go.

// memOrgs is an OrganizationStore, OrganizationSlugs and
// ProjectOrganizations over maps. Deleting an organization that still has
// a project fails with SQLSTATE 23001, as the ON DELETE RESTRICT reference
// does. fail makes every call fail.
type memOrgs struct {
	mu       sync.Mutex
	orgs     map[pgtype.UUID]sqlc.Organization
	projects []sqlc.Project
	fail     bool
	// failListOrgs makes ListOrganizations alone fail.
	failListOrgs bool
	// failSlugsIn makes GetProjectIDBySlug fail for that organization alone.
	failSlugsIn pgtype.UUID
	// failGet makes GetOrganization alone fail.
	failGet bool
	// enforcer, when set, receives the creator's Owner binding that
	// CreateOrganizationWithOwner writes, standing for the casbin_rule row
	// the real store writes in the same transaction. bindFail makes that
	// binding fail after the organization was inserted, and the fake then
	// rolls the insert back, as the transaction does.
	enforcer *db.Enforcer
	bindFail error
	// skipEnforcer leaves the Owner binding out of the enforcer, as when
	// the store committed it and the reload failed.
	skipEnforcer bool
}

func (m *memOrgs) CreateOrganizationWithOwner(ctx context.Context, a sqlc.CreateOrganizationParams, owner string) (sqlc.Organization, error) {
	row, err := m.CreateOrganization(ctx, a)
	if err != nil {
		return row, err
	}
	m.mu.Lock()
	failure := m.bindFail
	m.bindFail = nil // one failure per arm, so a retry can succeed
	m.mu.Unlock()
	if failure == nil && m.enforcer != nil && !m.skipEnforcer {
		_, failure = m.enforcer.AddGroupingPolicy(owner, db.OrganizationOwnerRole, db.OrganizationDomain(row.ID))
	}
	if failure != nil {
		m.mu.Lock()
		delete(m.orgs, row.ID)
		m.mu.Unlock()
		return sqlc.Organization{}, failure
	}
	return row, nil
}

var errOrgStoreDown = errors.New("organization store down")

func newMemOrgs() *memOrgs { return &memOrgs{orgs: map[pgtype.UUID]sqlc.Organization{}} }

func (m *memOrgs) addOrg(t *testing.T, id, slug string) {
	t.Helper()
	u := mustUUID(t, id)
	m.orgs[u] = sqlc.Organization{ID: u, Slug: slug, Name: strings.ToUpper(slug), CreatedBy: "u1"}
}

func (m *memOrgs) addProject(t *testing.T, org, id, slug string) {
	t.Helper()
	m.projects = append(m.projects, sqlc.Project{ID: mustUUID(t, id), OrganizationID: mustUUID(t, org), Slug: slug, Name: slug})
}

func (m *memOrgs) ListOrganizations(context.Context) ([]sqlc.Organization, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail || m.failListOrgs {
		return nil, errOrgStoreDown
	}
	out := make([]sqlc.Organization, 0, len(m.orgs))
	for _, o := range m.orgs {
		out = append(out, o)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Slug < out[j].Slug })
	return out, nil
}

func (m *memOrgs) GetOrganization(_ context.Context, id pgtype.UUID) (sqlc.Organization, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail || m.failGet {
		return sqlc.Organization{}, errOrgStoreDown
	}
	o, ok := m.orgs[id]
	if !ok {
		return o, pgx.ErrNoRows
	}
	return o, nil
}

func (m *memOrgs) GetOrganizationBySlug(_ context.Context, slug string) (sqlc.Organization, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return sqlc.Organization{}, errOrgStoreDown
	}
	for _, o := range m.orgs {
		if o.Slug == slug {
			return o, nil
		}
	}
	return sqlc.Organization{}, pgx.ErrNoRows
}

func (m *memOrgs) CreateOrganization(_ context.Context, a sqlc.CreateOrganizationParams) (sqlc.Organization, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return sqlc.Organization{}, errOrgStoreDown
	}
	for _, o := range m.orgs {
		if o.Slug == a.Slug {
			return sqlc.Organization{}, &pgconn.PgError{Code: "23505", ConstraintName: "organizations_slug_key"}
		}
	}
	o := sqlc.Organization{ID: a.ID, Slug: a.Slug, Name: a.Name, CreatedBy: a.CreatedBy}
	m.orgs[a.ID] = o
	return o, nil
}

func (m *memOrgs) UpdateOrganization(_ context.Context, a sqlc.UpdateOrganizationParams) (sqlc.Organization, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return sqlc.Organization{}, errOrgStoreDown
	}
	o, ok := m.orgs[a.ID]
	if !ok {
		return o, pgx.ErrNoRows
	}
	o.Name = a.Name
	m.orgs[a.ID] = o
	return o, nil
}

func (m *memOrgs) DeleteOrganizationWithBindings(_ context.Context, id pgtype.UUID) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return 0, errOrgStoreDown
	}
	if _, ok := m.orgs[id]; !ok {
		return 0, nil
	}
	for _, p := range m.projects {
		if p.OrganizationID == id {
			return 0, &pgconn.PgError{Code: "23001", ConstraintName: "projects_organization_id_fkey"}
		}
	}
	delete(m.orgs, id)
	return 1, nil
}

func (m *memOrgs) ListProjects(context.Context) ([]sqlc.Project, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return nil, errOrgStoreDown
	}
	return slices.Clone(m.projects), nil
}

func (m *memOrgs) GetProject(_ context.Context, id pgtype.UUID) (sqlc.Project, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return sqlc.Project{}, errOrgStoreDown
	}
	for _, p := range m.projects {
		if p.ID == id {
			return p, nil
		}
	}
	return sqlc.Project{}, pgx.ErrNoRows
}

func (m *memOrgs) GetProjectIDBySlug(_ context.Context, a sqlc.GetProjectIDBySlugParams) (pgtype.UUID, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return pgtype.UUID{}, errOrgStoreDown
	}
	if m.failSlugsIn.Valid && m.failSlugsIn == a.OrganizationID {
		return pgtype.UUID{}, errOrgStoreDown
	}
	for _, p := range m.projects {
		if p.OrganizationID == a.OrganizationID && p.Slug == a.Slug {
			return p.ID, nil
		}
	}
	return pgtype.UUID{}, pgx.ErrNoRows
}

func (m *memOrgs) GetProjectOrganizationID(_ context.Context, id pgtype.UUID) (pgtype.UUID, error) {
	p, err := m.GetProject(context.Background(), id)
	return p.OrganizationID, err
}

// The organizations and projects of the org rig: A has two projects, B one.
const (
	rigOrgA  = "a0000000-0000-4000-8000-0000000000a0"
	rigOrgB  = "b0000000-0000-4000-8000-0000000000b0"
	rigProjA = "a1000000-0000-4000-8000-0000000000a1"
	rigProjC = "a2000000-0000-4000-8000-0000000000a2"
	rigProjB = "b1000000-0000-4000-8000-0000000000b1"
	rigOrgC  = "cc000000-0000-4000-8000-0000000000cc"
)

// The subjects the org rig signs in.
const (
	orgSubAdmin     = "400000000000000000001" // Admin, global
	orgSubAdminA    = "400000000000000000002" // Organization Admin in A
	orgSubManagerA  = "400000000000000000003" // Organization Manager in A
	orgSubReaderA   = "400000000000000000004" // Contributor in project A1
	orgSubNobody    = "400000000000000000005" // a binding in an unrelated project
	orgSubAdminB    = "400000000000000000006" // Organization Admin in B
	orgSubAdminOnly = "400000000000000000098" // Admin, global, and bound nowhere else (a fresh install's Admin; IMM-2254)
	orgSubGlobMgr   = "400000000000000000007" // Manager, global: a stray binding that grants nothing since IMM-2254
	orgSubUser      = "400000000000000000008" // the one being bound
	orgSubManagerC  = "400000000000000000009" // Organization Manager in C, which has no project
	orgSubStranger  = "400000000000000000010" // signed in, no binding anywhere
)

type orgRig struct {
	e        *db.Enforcer
	store    *memOrgs
	tokens   *memTokens
	bindings *hookedBindings
	api      *OrganizationAPI
	h        http.Handler
	// projDel is the project delete path the cascade uses (IMM-2255).
	projDel *fakeProjectDeleter
	// counts is what the Admin's organization list reads.
	counts *fakeAdminStore
}

// hookedBindings is the rig's CasbinAuthorizer bindings with two hooks: a
// function run right after a Bind writes (to stage a concurrent delete),
// and an error for RemoveOrganizationBindings to return instead of
// removing anything.
type hookedBindings struct {
	CasbinAuthorizer
	afterBind func()
	removeErr error
	// unbindErr and revokeErr are errors for Unbind and Revoke to return
	// instead of removing anything.
	unbindErr, revokeErr error
	// hasErr is an error for HasBinding to return.
	hasErr error
	// reloadErr is an error for Reload to return.
	reloadErr error
	// reloadFailures makes the next that many Reloads fail; reloads counts
	// them; noMemoryAdd makes AddInMemory fail.
	reloadFailures, reloads int
	noMemoryAdd             bool
	// realReload makes a Reload that is not failed reload the enforcer from
	// its store, for the rigs over Postgres, where a created organization's
	// Owner binding is a stored row the enforcer must load (IMM-2254: the
	// global Admin no longer stands in for it).
	realReload bool
}

func (h *hookedBindings) HasBinding(sub string) (bool, error) {
	if h.hasErr != nil {
		return false, h.hasErr
	}
	return h.CasbinAuthorizer.HasBinding(sub)
}

func (h *hookedBindings) Unbind(remover string, scope db.Scope, grantee, role string) (bool, error) {
	if h.unbindErr != nil {
		return false, h.unbindErr
	}
	return h.CasbinAuthorizer.Unbind(remover, scope, grantee, role)
}

func (h *hookedBindings) Revoke(grantee, role, domain string) error {
	if h.revokeErr != nil {
		return h.revokeErr
	}
	return h.CasbinAuthorizer.Revoke(grantee, role, domain)
}

func (h *hookedBindings) Bind(granter string, scope db.Scope, grantee, role string) (bool, error) {
	added, err := h.CasbinAuthorizer.Bind(granter, scope, grantee, role)
	if h.afterBind != nil {
		h.afterBind()
	}
	return added, err
}

// Reload is a no-op: the rig's enforcer has no store to reload from, and
// memOrgs writes the creator's binding to it directly.
func (h *hookedBindings) Reload() error {
	h.reloads++
	if h.reloadFailures > 0 {
		h.reloadFailures--
		return errors.New("reload failed once")
	}
	if h.reloadErr == nil && h.realReload {
		return db.ReloadBindings(h.Enforcer)
	}
	return h.reloadErr
}

// AddInMemory is the real in-memory add, unless noMemoryAdd, which fails the
// test's expectation that the fallback does not run.
func (h *hookedBindings) AddInMemory(grantee, role, domain string) error {
	if h.noMemoryAdd {
		return errors.New("the in-memory fallback ran")
	}
	return h.CasbinAuthorizer.AddInMemory(grantee, role, domain)
}

func (h *hookedBindings) RemoveOrganizationBindings(org string) error {
	if h.removeErr != nil {
		return h.removeErr
	}
	return h.CasbinAuthorizer.RemoveOrganizationBindings(org)
}

// newOrgRig serves every organization route with the permissions
// cmd/huddle-go declares (its own test pins those), plus an
// organization-scoped project-create route answering ok, so the guard's
// part of POST /orgs/{orgID}/projects is tested here too.
func newOrgRig(t *testing.T) *orgRig {
	t.Helper()
	e, err := db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	store := newMemOrgs()
	store.addOrg(t, rigOrgA, "acme")
	store.addOrg(t, rigOrgB, "bravo")
	store.addProject(t, rigOrgA, rigProjA, "web")
	store.addProject(t, rigOrgA, rigProjC, "api")
	store.addProject(t, rigOrgB, rigProjB, "web")
	// C has no project, so only a binding in C itself shows it.
	store.addOrg(t, rigOrgC, "charlie")
	a, b := orgDomain(t, rigOrgA), orgDomain(t, rigOrgB)
	for _, g := range [][3]string{
		{orgSubAdmin, db.AdminRole, db.Global},
		{orgSubAdminOnly, db.AdminRole, db.Global},
		// The operator, as migration 000030 leaves it (IMM-2254): Owner of
		// each organization that exists, so the Admin alone binds nothing.
		{orgSubAdmin, db.OrganizationOwnerRole, a},
		{orgSubAdmin, db.OrganizationOwnerRole, b},
		{orgSubAdmin, db.OrganizationOwnerRole, orgDomain(t, rigOrgC)},
		{orgSubAdminA, db.OrganizationAdminRole, a},
		{orgSubManagerA, db.OrganizationManagerRole, a},
		{orgSubReaderA, "Contributor", rigProjA},
		{orgSubNobody, "Contributor", "c1000000-0000-4000-8000-0000000000c1"},
		{orgSubAdminB, db.OrganizationAdminRole, b},
		{orgSubGlobMgr, "Manager", db.Global},
		{orgSubManagerC, db.OrganizationManagerRole, orgDomain(t, rigOrgC)},
	} {
		if _, err := e.AddGroupingPolicy(g[0], g[1], g[2]); err != nil {
			t.Fatal(err)
		}
	}
	sessions := newMemStore()
	for _, sub := range []string{orgSubAdmin, orgSubAdminA, orgSubManagerA, orgSubReaderA, orgSubNobody, orgSubAdminB, orgSubGlobMgr, orgSubUser, orgSubManagerC, orgSubStranger, orgSubAdminOnly} {
		sessions.data[sessionFor(sub)] = map[string]string{sessionSub: sub, sessionName: "n", sessionEmail: "e@example.com", sessionAvatar: ""}
	}
	authz := CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}
	hooked := &hookedBindings{CasbinAuthorizer: authz}
	store.enforcer = e
	api := NewOrganizationAPI(store, authz, hooked, nil)
	projDel := &fakeProjectDeleter{store: store, e: e, failID: map[string]error{}}
	api.WithProjectDeleter(projDel)
	counts := &fakeAdminStore{}
	rig := &orgRig{e: e, store: store, tokens: newMemTokens(), bindings: hooked, api: api, projDel: projDel, counts: counts}
	r := NewRouter("t", "0").WithAuth(sessions, authz).WithTokens(rig.tokens, roleTable{}).WithProjectOrganizations(store).WithOrganizationSlugs(store)
	in := func(res Resource, v Verb) Permission { return InOrganization(Permission{Resource: res, Verb: v}) }
	for _, err := range []error{
		Register(r, op(http.MethodGet, OrganizationsPath, Authenticated), api.List),
		Register(r, Operation{OperationID: "create-org", Method: http.MethodPost, Path: OrganizationsPath,
			Permission: Authenticated, DefaultStatus: http.StatusCreated}, api.Create),
		Register(r, op(http.MethodPost, PersonalOrganizationPath, Authenticated), api.EnsurePersonal),
		Register(r, op(http.MethodGet, OrganizationPath, in(Organizations, Read)), api.Get),
		Register(r, op(http.MethodPatch, OrganizationPath, in(Organizations, Patch)), api.Patch),
		Register(r, op(http.MethodDelete, OrganizationPath, in(Organizations, Delete)), api.Delete),
		Register(r, op(http.MethodGet, OrganizationBindingsPath, in(RoleBindingsResource, Read)), api.ListBindings),
		Register(r, Operation{OperationID: "bind", Method: http.MethodPost, Path: OrganizationBindingsPath,
			Permission: in(RoleBindingsResource, Create), DefaultStatus: http.StatusCreated}, api.Bind),
		Register(r, op(http.MethodDelete, OrganizationBindingsPath, in(RoleBindingsResource, Delete)), api.Unbind),
		Register(r, op(http.MethodPost, OrganizationProjectsPath, in(Projects, Create)), okHandler),
		Register(r, op(http.MethodGet, AdminOrganizationsPath, Permission{Resource: Organizations, Verb: Read}), NewAdminAPI(counts, nil).ListOrganizations),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	rig.h = mustBuild(t, r, zap.NewNop())
	return rig
}

func (rig *orgRig) do(t *testing.T, as, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: sessionFor(as)})
	rig.h.ServeHTTP(rec, req)
	return rec
}

func (rig *orgRig) bound(t *testing.T, sub, role, domain string) bool {
	t.Helper()
	ok, err := rig.e.HasGroupingPolicy(sub, role, domain)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func orgPath(ref string) string      { return OrganizationsPath + "/" + ref }
func bindingsPath(ref string) string { return orgPath(ref) + "/bindings" }

func unbindPath(ref, subject, role, project string) string {
	q := url.Values{"subject": {subject}, "role": {role}}
	if project != "" {
		q.Set("project", project)
	}
	return bindingsPath(ref) + "?" + q.Encode()
}

func bindBody(subject, role, project string) string {
	b, _ := json.Marshal(map[string]string{"subject": subject, "role": role, "project": project})
	return string(b)
}

func slugsOf(t *testing.T, rec *httptest.ResponseRecorder) []string {
	t.Helper()
	var out ListOrganizationsOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatalf("not an organization list: %v: %s", err, rec.Body)
	}
	slugs := []string{}
	for _, o := range out.Body.Organizations {
		slugs = append(slugs, o.Slug)
	}
	return slugs
}

// TestOrganizationListIsFiltered: a caller sees the organizations it is
// bound in, and no other: globally bound callers see both; an Organization
// Admin or Manager its own; a Contributor in one project that project's
// organization; a caller bound only somewhere unrelated none. A project
// token is refused.
func TestOrganizationListIsFiltered(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	for sub, want := range map[string][]string{
		orgSubAdmin: {"acme", "bravo", "charlie"},
		// Admin alone lists every organization, reading no project in them
		// (Organizations: Read, IMM-2254).
		orgSubAdminOnly: {"acme", "bravo", "charlie"},
		orgSubGlobMgr:   {}, // a stray global binding of any role but Admin is ignored (IMM-2254)
		orgSubManagerC:  {"charlie"},
		orgSubAdminA:    {"acme"},
		orgSubManagerA:  {"acme"},
		orgSubReaderA:   {"acme"},
		orgSubAdminB:    {"bravo"},
		orgSubNobody:    {},
		orgSubUser:      {},
	} {
		rec := rig.do(t, sub, http.MethodGet, OrganizationsPath, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /orgs as %s = %d %s", sub, rec.Code, rec.Body)
		}
		if got := slugsOf(t, rec); !slices.Equal(got, want) {
			t.Errorf("GET /orgs as %s = %v, want %v", sub, got, want)
		}
	}
	secret, _, err := db.MintProjectToken(context.Background(), rig.tokens, mustUUID(t, rigProjA), "ci", "", orgSubAdmin, time.Time{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{OrganizationsPath, orgPath(rigOrgA), bindingsPath("acme")} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		rig.h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("token GET %s = %d, want 403", path, rec.Code)
		}
	}
}

// TestOrganizationRoutePermissions: each organization route as each kind
// of caller. An organization is named by id or slug; a caller without the
// permission gets the same 403 for an organization that exists and one
// that does not.
func TestOrganizationRoutePermissions(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	const missing = "c0000000-0000-4000-8000-0000000000c0"
	for _, c := range []struct {
		as, method, path, body string
		want                   int
	}{
		// Read: Organization Admin of the organization, or globally.
		{orgSubAdminA, http.MethodGet, orgPath(rigOrgA), "", http.StatusOK},
		{orgSubAdminA, http.MethodGet, orgPath("acme"), "", http.StatusOK},
		{orgSubAdminA, http.MethodGet, orgPath(strings.ToUpper(rigOrgA)), "", http.StatusOK},
		{orgSubAdminA, http.MethodGet, orgPath(rigOrgB), "", http.StatusForbidden},
		{orgSubAdminA, http.MethodGet, orgPath("bravo"), "", http.StatusForbidden},
		{orgSubAdminA, http.MethodGet, orgPath(missing), "", http.StatusForbidden},
		{orgSubAdminA, http.MethodGet, orgPath("nosuch"), "", http.StatusForbidden},
		{orgSubManagerA, http.MethodGet, orgPath(rigOrgA), "", http.StatusForbidden},
		{orgSubReaderA, http.MethodGet, orgPath(rigOrgA), "", http.StatusForbidden},
		{orgSubAdmin, http.MethodGet, orgPath("bravo"), "", http.StatusOK},
		{orgSubAdmin, http.MethodGet, orgPath(missing), "", http.StatusNotFound},
		{orgSubAdmin, http.MethodGet, orgPath("nosuch"), "", http.StatusNotFound},
		// Patch: Organization Admin of the organization.
		{orgSubAdminA, http.MethodPatch, orgPath("acme"), `{"name":"Acme Ltd"}`, http.StatusOK},
		{orgSubAdminA, http.MethodPatch, orgPath("bravo"), `{"name":"x"}`, http.StatusForbidden},
		{orgSubManagerA, http.MethodPatch, orgPath("acme"), `{"name":"x"}`, http.StatusForbidden},
		{orgSubGlobMgr, http.MethodPatch, orgPath("acme"), `{"name":"x"}`, http.StatusForbidden},
		// Create: any signed-in user holding a binding (invite-only, the
		// rig's default); delete: Admin only.
		{orgSubAdminA, http.MethodPost, OrganizationsPath, `{"slug":"mine","name":"Mine"}`, http.StatusCreated},
		{orgSubGlobMgr, http.MethodPost, OrganizationsPath, `{"slug":"gm","name":"Gm"}`, http.StatusCreated},
		{orgSubAdmin, http.MethodPost, OrganizationsPath, `{"slug":"new","name":"New"}`, http.StatusCreated},
		{orgSubAdmin, http.MethodPost, OrganizationsPath, `{"slug":"acme","name":"Again"}`, http.StatusConflict},
		{orgSubAdmin, http.MethodPost, OrganizationsPath, `{"slug":"` + "d0000000-0000-4000-8000-0000000000d0" + `","name":"Id"}`, http.StatusUnprocessableEntity},
		{orgSubAdminA, http.MethodDelete, orgPath("new"), "", http.StatusForbidden},
		{orgSubGlobMgr, http.MethodDelete, orgPath("new"), "", http.StatusForbidden},
		// Bindings: Organization Admin of the organization.
		{orgSubAdminA, http.MethodGet, bindingsPath("acme"), "", http.StatusOK},
		{orgSubAdminA, http.MethodGet, bindingsPath("bravo"), "", http.StatusForbidden},
		{orgSubManagerA, http.MethodGet, bindingsPath("acme"), "", http.StatusForbidden},
		{orgSubManagerA, http.MethodPost, bindingsPath("acme"), bindBody(orgSubUser, "Contributor", ""), http.StatusForbidden},
		{orgSubManagerA, http.MethodDelete, unbindPath("acme", orgSubReaderA, "Contributor", "web"), "", http.StatusForbidden},
		{orgSubGlobMgr, http.MethodGet, bindingsPath("acme"), "", http.StatusForbidden},
		// Project create: Organization Manager in its organization (the
		// handler itself needs Postgres; organizations_db_test.go).
		{orgSubManagerA, http.MethodPost, orgPath("acme") + "/projects", "", http.StatusOK},
		{orgSubManagerA, http.MethodPost, orgPath(rigOrgA) + "/projects", "", http.StatusOK},
		{orgSubManagerA, http.MethodPost, orgPath("bravo") + "/projects", "", http.StatusForbidden},
		{orgSubAdminA, http.MethodPost, orgPath("acme") + "/projects", "", http.StatusOK},
		{orgSubReaderA, http.MethodPost, orgPath("acme") + "/projects", "", http.StatusForbidden},
		{orgSubGlobMgr, http.MethodPost, orgPath("bravo") + "/projects", "", http.StatusForbidden},
		// The operator creates projects through its Owner binding, not its global Admin one.
		{orgSubAdmin, http.MethodPost, orgPath("bravo") + "/projects", "", http.StatusOK},
		{orgSubAdminOnly, http.MethodPost, orgPath("bravo") + "/projects", "", http.StatusForbidden},
		{orgSubAdminOnly, http.MethodGet, orgPath("bravo"), "", http.StatusOK},
		{orgSubAdminOnly, http.MethodPatch, orgPath("bravo"), `{"name":"x"}`, http.StatusForbidden},
		{orgSubAdminOnly, http.MethodPost, bindingsPath("bravo"), `{"subject":"400000000000000000091","role":"Contributor"}`, http.StatusForbidden},
		{orgSubAdminOnly, http.MethodGet, bindingsPath("bravo"), "", http.StatusOK},
		// Delete last: the Admin removes the empty organization it made.
		{orgSubAdmin, http.MethodDelete, orgPath("new"), "", http.StatusNoContent},
		{orgSubAdmin, http.MethodDelete, orgPath("new"), "", http.StatusNotFound},
	} {
		if rec := rig.do(t, c.as, c.method, c.path, c.body); rec.Code != c.want {
			t.Errorf("%s %s as %s = %d %s, want %d", c.method, c.path, c.as, rec.Code, rec.Body, c.want)
		}
	}
	// The 403 for an organization that exists and one that does not is
	// the same, byte for byte.
	exists := rig.do(t, orgSubAdminA, http.MethodGet, orgPath("bravo"), "")
	for _, ref := range []string{"nosuch", "c0000000-0000-4000-8000-0000000000c0"} {
		if rec := rig.do(t, orgSubAdminA, http.MethodGet, orgPath(ref), ""); rec.Body.String() != exists.Body.String() {
			t.Errorf("refusal for %s = %s, want the same as for bravo: %s", ref, rec.Body, exists.Body)
		}
	}
}

// TestOrganizationDeleteWithProjects: deleting an organization that still
// has a project is 409, and keeps its bindings; deleting an empty one
// removes the bindings made in its domain (contract 5 of IMM-2183), so its
// members can no longer sign in, and leaves everyone else's.
func TestOrganizationDeleteWithProjects(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	if rec := rig.do(t, orgSubAdmin, http.MethodDelete, orgPath("bravo"), ""); rec.Code != http.StatusConflict {
		t.Fatalf("DELETE bravo with a project = %d %s, want 409", rec.Code, rec.Body)
	}
	if !rig.bound(t, orgSubAdminB, db.OrganizationAdminRole, orgDomain(t, rigOrgB)) {
		t.Fatal("a refused delete removed the organization's bindings")
	}
	rig.store.projects = slices.DeleteFunc(rig.store.projects, func(p sqlc.Project) bool { return uuidString(p.OrganizationID) == rigOrgB })
	if rec := rig.do(t, orgSubAdmin, http.MethodDelete, orgPath("bravo"), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE empty bravo = %d %s, want 204", rec.Code, rec.Body)
	}
	if rec := rig.do(t, orgSubAdmin, http.MethodDelete, orgPath(rigOrgB), ""); rec.Code != http.StatusNotFound {
		t.Errorf("DELETE bravo again, by id = %d %s, want 404", rec.Code, rec.Body)
	}
	if ok, err := db.HasRoleBinding(rig.e, orgSubAdminB); err != nil || ok {
		t.Errorf("bravo's admin after the delete: HasRoleBinding = %v, %v; want false", ok, err)
	}
	for _, sub := range []string{orgSubAdminA, orgSubAdmin, orgSubReaderA} {
		if ok, _ := db.HasRoleBinding(rig.e, sub); !ok {
			t.Errorf("%s lost its binding when bravo was deleted", sub)
		}
	}
}

// TestOrganizationStoreFailure: the guard's organization slug lookup
// failing is 503 for everyone, never a 403 (the same trade-off as the
// project organization lookup, kept from IMM-2183); an id needs no lookup.
func TestOrganizationStoreFailure(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	rig.store.fail = true
	for _, sub := range []string{orgSubAdmin, orgSubAdminA, orgSubUser} {
		if rec := rig.do(t, sub, http.MethodGet, orgPath("acme"), ""); rec.Code != http.StatusServiceUnavailable {
			t.Errorf("GET /orgs/acme as %s with the store down = %d, want 503", sub, rec.Code)
		}
	}
	if rec := rig.do(t, orgSubUser, http.MethodGet, orgPath(rigOrgA), ""); rec.Code != http.StatusForbidden {
		t.Errorf("GET /orgs/{id} as nobody with the store down = %d, want 403 (no lookup)", rec.Code)
	}
}

// TestBindRoute: contracts 1, 2 and the CanGrant call of IMM-2183, through
// the route. An Organization Admin binds in its organization and in its
// projects (by id or slug); never in another organization, never in
// another organization's project named through its own path, never a role
// wider than the place, never a role name or a token as subject. Every
// refusal writes nothing.
func TestBindRoute(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	a := orgDomain(t, rigOrgA)
	before, _ := rig.e.GetGroupingPolicy()
	for _, c := range []struct {
		name, as, ref, body string
		want                int
	}{
		{"another organization", orgSubAdminA, "bravo", bindBody(orgSubUser, "Contributor", ""), http.StatusForbidden},
		// The scope comes from the guard: B's project through A's path is
		// not in A, so it is refused before any grant check.
		{"another organization's project by id", orgSubAdminA, "acme", bindBody(orgSubUser, "Contributor", rigProjB), http.StatusNotFound},
		{"a project that does not exist", orgSubAdminA, "acme", bindBody(orgSubUser, "Contributor", "c1000000-0000-4000-8000-0000000000c1"), http.StatusNotFound},
		{"an unknown project slug", orgSubAdminA, "acme", bindBody(orgSubUser, "Contributor", "nosuch"), http.StatusNotFound},
		{"global role", orgSubAdminA, "acme", bindBody(orgSubUser, "Manager", ""), http.StatusUnprocessableEntity},
		{"Admin by an Admin", orgSubAdmin, "acme", bindBody(orgSubUser, db.AdminRole, ""), http.StatusUnprocessableEntity},
		{"organization role in a project", orgSubAdminA, "acme", bindBody(orgSubUser, db.OrganizationAdminRole, "web"), http.StatusUnprocessableEntity},
		{"token role", orgSubAdminA, "acme", bindBody(orgSubUser, db.AgentClientRole, "web"), http.StatusUnprocessableEntity},
		{"role name as subject", orgSubAdminA, "acme", bindBody(db.AdminRole, "Contributor", ""), http.StatusUnprocessableEntity},
		{"token subject", orgSubAdminA, "acme", bindBody(db.TokenSubjectPrefix+"a1b2", "Contributor", ""), http.StatusUnprocessableEntity},
		{"token actor", orgSubAdminA, "acme", bindBody(db.TokenSubjectPrefix+"ci", "Contributor", ""), http.StatusUnprocessableEntity},
		{"blank subject", orgSubAdminA, "acme", bindBody("  ", "Contributor", ""), http.StatusUnprocessableEntity},
		{"empty subject", orgSubAdminA, "acme", `{"subject":"","role":"Contributor"}`, http.StatusUnprocessableEntity},
		{"Organization Manager", orgSubManagerA, "acme", bindBody(orgSubUser, "Contributor", ""), http.StatusForbidden},
		{"global Manager", orgSubGlobMgr, "acme", bindBody(orgSubUser, "Contributor", ""), http.StatusForbidden},
	} {
		if rec := rig.do(t, c.as, http.MethodPost, bindingsPath(c.ref), c.body); rec.Code != c.want {
			t.Errorf("%s: POST = %d %s, want %d", c.name, rec.Code, rec.Body, c.want)
		}
	}
	if after, _ := rig.e.GetGroupingPolicy(); !slices.EqualFunc(before, after, slices.Equal) {
		t.Fatalf("a refused bind wrote a binding: %v", after)
	}
	for _, c := range []struct {
		ref, role, project, domain string
		as                         string
	}{
		{"acme", db.OrganizationAdminRole, "", a, orgSubAdminA},
		{rigOrgA, "Project Manager", "", a, orgSubAdminA},
		{"acme", "Contributor", "web", rigProjA, orgSubAdminA},
		{"acme", "Secrets Manager", rigProjC, rigProjC, orgSubAdminA},
		{"acme", db.OrganizationManagerRole, "", a, orgSubAdmin},
	} {
		rec := rig.do(t, c.as, http.MethodPost, bindingsPath(c.ref), bindBody(orgSubUser, c.role, c.project))
		if rec.Code != http.StatusCreated {
			t.Errorf("bind %s in %s/%s = %d %s, want 201", c.role, c.ref, c.project, rec.Code, rec.Body)
			continue
		}
		if !rig.bound(t, orgSubUser, c.role, c.domain) {
			t.Errorf("bind %s in %s/%s: not bound in %s", c.role, c.ref, c.project, c.domain)
		}
		var got RoleBinding
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		wantProject := c.domain != a
		if got.Subject != orgSubUser || got.Role != c.role || (got.ProjectID != nil) != wantProject || (wantProject && *got.ProjectID != c.domain) {
			t.Errorf("bind %s in %s/%s answered %+v", c.role, c.ref, c.project, got)
		}
	}
}

// TestBindScopeIsTheGuards (contract 1): the Scope a bind is granted in is
// the one the guard resolved from the path, never one the request names.
// An Organization Admin of A who names B's project, through A's path, by
// id or by its slug (which B has and A does not), binds nothing in B.
func TestBindScopeIsTheGuards(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	rig.store.addProject(t, rigOrgB, "b2000000-0000-4000-8000-0000000000b2", "only-b")
	for _, project := range []string{rigProjB, "only-b", "b2000000-0000-4000-8000-0000000000b2"} {
		if rec := rig.do(t, orgSubAdminA, http.MethodPost, bindingsPath("acme"), bindBody(orgSubUser, "Contributor", project)); rec.Code != http.StatusNotFound {
			t.Errorf("A's admin binding in B's %s = %d %s, want 404", project, rec.Code, rec.Body)
		}
	}
	if ok, _ := db.HasRoleBinding(rig.e, orgSubUser); ok {
		t.Fatal("A's admin bound someone in B")
	}
	// The same slug in A is A's own project.
	if rec := rig.do(t, orgSubAdminA, http.MethodPost, bindingsPath("acme"), bindBody(orgSubUser, "Contributor", "web")); rec.Code != http.StatusCreated {
		t.Fatalf("A's admin binding in A's web = %d %s", rec.Code, rec.Body)
	}
	if !rig.bound(t, orgSubUser, "Contributor", rigProjA) || rig.bound(t, orgSubUser, "Contributor", rigProjB) {
		t.Error("web in A's path did not resolve to A's web")
	}
}

// TestUnbindRoute: contracts 3 and 4 of IMM-2183. Removing needs
// RoleBindings: Delete, and reaches only bindings in the organization and
// its projects: an Organization Admin naming a global binding, or another
// organization's, through its own path removes nothing (404), and through
// the other organization's path is refused (403).
func TestUnbindRoute(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	a, b := orgDomain(t, rigOrgA), orgDomain(t, rigOrgB)
	for _, g := range [][3]string{
		{orgSubUser, "Manager", db.Global},
		{orgSubUser, "Contributor", rigProjB},
		{orgSubUser, "Project Manager", b},
		{orgSubUser, "Contributor", rigProjA},
		{orgSubUser, db.OrganizationManagerRole, a},
	} {
		if _, err := rig.e.AddGroupingPolicy(g[0], g[1], g[2]); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name, as, path string
		want           int
	}{
		{"the global Manager binding", orgSubAdminA, unbindPath("acme", orgSubUser, "Manager", ""), http.StatusNotFound},
		{"B's binding through A", orgSubAdminA, unbindPath("acme", orgSubUser, "Project Manager", ""), http.StatusNotFound},
		{"B's project through A", orgSubAdminA, unbindPath("acme", orgSubUser, "Contributor", rigProjB), http.StatusNotFound},
		{"B's binding through B", orgSubAdminA, unbindPath("bravo", orgSubUser, "Project Manager", ""), http.StatusForbidden},
		{"B's project through B", orgSubAdminA, unbindPath("bravo", orgSubUser, "Contributor", "web"), http.StatusForbidden},
		{"Organization Manager", orgSubManagerA, unbindPath("acme", orgSubUser, "Contributor", "web"), http.StatusForbidden},
		{"global Manager", orgSubGlobMgr, unbindPath("acme", orgSubUser, "Contributor", "web"), http.StatusForbidden},
	} {
		if rec := rig.do(t, c.as, http.MethodDelete, c.path, ""); rec.Code != c.want {
			t.Errorf("%s: DELETE = %d %s, want %d", c.name, rec.Code, rec.Body, c.want)
		}
	}
	for _, g := range [][3]string{
		{orgSubUser, "Manager", db.Global},
		{orgSubUser, "Contributor", rigProjB},
		{orgSubUser, "Project Manager", b},
		{orgSubUser, "Contributor", rigProjA},
		{orgSubUser, db.OrganizationManagerRole, a},
	} {
		if !rig.bound(t, g[0], g[1], g[2]) {
			t.Fatalf("a refused unbind removed %v", g)
		}
	}
	// An Organization Admin removes in its own organization and project,
	// including a binding it could not have made itself, and the global
	// Admin removes in B.
	for _, c := range []struct {
		as, path, role, domain string
	}{
		{orgSubAdminA, unbindPath("acme", orgSubUser, "Contributor", "web"), "Contributor", rigProjA},
		{orgSubAdminA, unbindPath(rigOrgA, orgSubUser, db.OrganizationManagerRole, ""), db.OrganizationManagerRole, a},
		{orgSubAdmin, unbindPath("bravo", orgSubUser, "Project Manager", ""), "Project Manager", b},
	} {
		if rec := rig.do(t, c.as, http.MethodDelete, c.path, ""); rec.Code != http.StatusNoContent {
			t.Errorf("DELETE %s = %d %s, want 204", c.path, rec.Code, rec.Body)
		}
		if rig.bound(t, orgSubUser, c.role, c.domain) {
			t.Errorf("DELETE %s left %s in %s", c.path, c.role, c.domain)
		}
	}
	if !rig.bound(t, orgSubUser, "Manager", db.Global) {
		t.Fatal("the global binding was removed")
	}
	// The same binding again is 404.
	if rec := rig.do(t, orgSubAdminA, http.MethodDelete, unbindPath("acme", orgSubUser, "Contributor", "web"), ""); rec.Code != http.StatusNotFound {
		t.Errorf("DELETE again = %d, want 404", rec.Code)
	}
}

// TestListBindingsRoute: an organization's bindings and its projects', the
// organization's own first, never a global one or another organization's.
func TestListBindingsRoute(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	// A binding in another organization's project never shows here.
	if _, err := rig.e.AddGroupingPolicy(orgSubAdminB, "Contributor", rigProjB); err != nil {
		t.Fatal(err)
	}
	rec := rig.do(t, orgSubAdminA, http.MethodGet, bindingsPath("acme"), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET bindings = %d %s", rec.Code, rec.Body)
	}
	var out ListRoleBindingsOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, b := range out.Body.Bindings {
		where := "org"
		if b.ProjectID != nil {
			where = *b.ProjectID
		}
		got = append(got, b.Subject+"/"+b.Role+"/"+where)
	}
	want := []string{
		orgSubAdmin + "/" + db.OrganizationOwnerRole + "/org", // the operator (000030)
		orgSubAdminA + "/" + db.OrganizationAdminRole + "/org",
		orgSubManagerA + "/" + db.OrganizationManagerRole + "/org",
		orgSubReaderA + "/Contributor/" + rigProjA,
	}
	if !slices.Equal(got, want) {
		t.Errorf("bindings = %v, want %v", got, want)
	}
}

// TestPatchOrganization: the name changes, null is refused, an omitted
// name keeps it.
func TestPatchOrganization(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	for _, c := range []struct {
		body     string
		want     int
		wantName string
	}{
		{`{"name":"Acme Ltd"}`, http.StatusOK, "Acme Ltd"},
		{`{}`, http.StatusOK, "Acme Ltd"},
		{`{"name":null}`, http.StatusUnprocessableEntity, "not null"},
	} {
		rec := rig.do(t, orgSubAdminA, http.MethodPatch, orgPath("acme"), c.body)
		if rec.Code != c.want {
			t.Errorf("PATCH %s = %d %s, want %d", c.body, rec.Code, rec.Body, c.want)
			continue
		}
		if c.want == http.StatusUnprocessableEntity {
			if !strings.Contains(rec.Body.String(), c.wantName) {
				t.Errorf("PATCH %s = %s, want the error to say %q", c.body, rec.Body, c.wantName)
			}
			continue
		}
		if c.wantName != "" && !strings.Contains(rec.Body.String(), `"name":"`+c.wantName+`"`) {
			t.Errorf("PATCH %s = %s, want name %s", c.body, rec.Body, c.wantName)
		}
	}
}

// TestGuardHandsTheOrganizationScope (contract 1 of IMM-2183, for
// organization routes): the handler reads the Scope the guard authorized
// in, the organization alone, resolved from the path's id or slug, and is
// handed the canonical id through both ways of reading the path. A slug no
// organization has names none: the global scope, and the raw value.
func TestGuardHandsTheOrganizationScope(t *testing.T) {
	t.Parallel()
	e, err := db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.AddGroupingPolicy(testSub, db.AdminRole, db.Global); err != nil {
		t.Fatal(err)
	}
	store := newMemOrgs()
	store.addOrg(t, rigOrgA, "acme")
	r := NewRouter("t", "0").WithAuth(newMemStore(), CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}).WithOrganizationSlugs(store)
	var (
		got      db.Scope
		gotOK    bool
		gotParam string
	)
	capture := http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		got, gotOK = AuthScopeFromContext(req.Context())
		gotParam = chi.URLParam(req, OrganizationIDParam) + "|" + req.PathValue(OrganizationIDParam)
	})
	if err := RegisterHandler(r, op(http.MethodGet, "/orgs/{orgID}", InOrganization(Permission{Resource: Organizations, Verb: Read})), capture); err != nil {
		t.Fatal(err)
	}
	h := mustBuild(t, r, zap.NewNop())
	a := db.Scope{Organization: orgDomain(t, rigOrgA)}
	for _, c := range []struct {
		ref       string
		want      db.Scope
		wantParam string
	}{
		{"acme", a, rigOrgA + "|" + rigOrgA},
		{strings.ToUpper(rigOrgA), a, rigOrgA + "|" + rigOrgA},
		{"acme?organization=" + rigOrgB, a, rigOrgA + "|" + rigOrgA},
		{"nosuch", db.Scope{}, "nosuch|nosuch"},
	} {
		got, gotOK, gotParam = db.Scope{}, false, ""
		if rec := serve(t, h, http.MethodGet, "/orgs/"+c.ref); rec.Code != http.StatusOK {
			t.Fatalf("GET /orgs/%s = %d", c.ref, rec.Code)
		}
		if got != c.want || !gotOK || gotParam != c.wantParam {
			t.Errorf("GET /orgs/%s: scope %+v, %v, param %q; want %+v, true, %q", c.ref, got, gotOK, gotParam, c.want, c.wantParam)
		}
	}
}

// TestGuardOrganizationLookupNeedsAStoreAndASlug: the guard asks the
// organization store only for a slug-shaped value, and only when it has a
// store. Without one, a slug names no organization (the global scope, no
// panic); with a failing store, a value that is not slug-shaped is still
// never looked up, so it cannot turn into a 503.
func TestGuardOrganizationLookupNeedsAStoreAndASlug(t *testing.T) {
	t.Parallel()
	e, err := db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.AddGroupingPolicy(testSub, db.AdminRole, db.Global); err != nil {
		t.Fatal(err)
	}
	failing := newMemOrgs()
	failing.addOrg(t, rigOrgA, "acme")
	failing.fail = true
	for _, c := range []struct {
		name  string
		store OrganizationSlugs
		ref   string
	}{
		{"no store, slug", nil, "acme"},
		{"failing store, not a slug", failing, "Not_A_Slug"},
	} {
		r := NewRouter("t", "0").WithAuth(newMemStore(), CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}})
		if c.store != nil {
			r = r.WithOrganizationSlugs(c.store)
		}
		var got db.Scope
		capture := http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
			got, _ = AuthScopeFromContext(req.Context())
		})
		if err := RegisterHandler(r, op(http.MethodGet, "/orgs/{orgID}", InOrganization(Permission{Resource: Organizations, Verb: Read})), capture); err != nil {
			t.Fatal(err)
		}
		h := mustBuild(t, r, zap.NewNop())
		rec := serve(t, h, http.MethodGet, "/orgs/"+c.ref)
		if rec.Code != http.StatusOK || got != (db.Scope{}) {
			t.Errorf("%s: GET /orgs/%s = %d, scope %+v; want 200 and the global scope", c.name, c.ref, rec.Code, got)
		}
	}
}

// TestOrganizationWriteError: only a unique violation on the slug is the
// duplicate-slug 409; any other unique violation (the primary key) is an
// internal error, not a claim about the slug.
func TestOrganizationWriteError(t *testing.T) {
	t.Parallel()
	o := NewOrganizationAPI(nil, nil, nil, nil)
	for _, c := range []struct {
		err  *pgconn.PgError
		want int
	}{
		{&pgconn.PgError{Code: "23505", ConstraintName: "organizations_slug_key"}, http.StatusConflict},
		{&pgconn.PgError{Code: "23505", ConstraintName: "organizations_pkey"}, http.StatusInternalServerError},
		{&pgconn.PgError{Code: "23514", ConstraintName: "organizations_slug_check"}, http.StatusUnprocessableEntity},
		{&pgconn.PgError{Code: "23001", ConstraintName: "projects_organization_id_fkey"}, http.StatusConflict},
	} {
		var se huma.StatusError
		if err := o.writeError(context.Background(), "t", c.err); !errors.As(err, &se) || se.GetStatus() != c.want {
			t.Errorf("writeError(%s %s) = %v, want status %d", c.err.Code, c.err.ConstraintName, err, c.want)
		}
	}
}

// TestDeleteDefaultOrganization (IMM-2247): the default organization is an
// ordinary one, deletable once it holds no project, by slug or by id, and
// still refused (409) while it has one.
func TestDeleteDefaultOrganization(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	rig.store.addOrg(t, db.DefaultOrganizationID, "default")
	rig.store.addProject(t, db.DefaultOrganizationID, "d1000000-0000-4000-8000-0000000000d1", "dp")
	if rec := rig.do(t, orgSubAdmin, http.MethodDelete, orgPath("default"), ""); rec.Code != http.StatusConflict {
		t.Errorf("DELETE default with a project = %d %s, want 409", rec.Code, rec.Body)
	}
	rig.store.projects = nil
	if rec := rig.do(t, orgSubAdmin, http.MethodDelete, orgPath("default"), ""); rec.Code != http.StatusNoContent {
		t.Errorf("DELETE default, empty = %d %s, want 204", rec.Code, rec.Body)
	}
	if _, ok := rig.store.orgs[db.DefaultOrganization()]; ok {
		t.Error("the default organization is still there")
	}
	rig.store.addOrg(t, db.DefaultOrganizationID, "default")
	if rec := rig.do(t, orgSubAdmin, http.MethodDelete, orgPath(db.DefaultOrganizationID), ""); rec.Code != http.StatusNoContent {
		t.Errorf("DELETE default by id = %d %s, want 204", rec.Code, rec.Body)
	}
}

// TestDeleteFailsWhenTheBindingsCannotBeRemoved (review S2): if the
// in-memory bindings of a deleted organization cannot be removed, the
// answer is 500, never 204.
func TestDeleteFailsWhenTheBindingsCannotBeRemoved(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	rig.bindings.removeErr = errors.New("policy store down")
	if rec := rig.do(t, orgSubAdmin, http.MethodDelete, orgPath("charlie"), ""); rec.Code != http.StatusInternalServerError {
		t.Errorf("DELETE charlie with the bindings store down = %d %s, want 500", rec.Code, rec.Body)
	}
}

// TestBindRacesADelete (review S2): a binding written while its
// organization is deleted is revoked, so it never outlives the
// organization: 404 when the re-read finds the organization gone, 503 when
// the re-read fails. A binding that already existed is not revoked on a
// failed re-read (this request did not make it, and a delete removes it
// anyway).
func TestBindRacesADelete(t *testing.T) {
	t.Parallel()
	c := orgDomain(t, rigOrgC)
	body := `{"subject":"400000000000000000099","role":"Contributor"}`
	t.Run("deleted", func(t *testing.T) {
		rig := newOrgRig(t)
		rig.bindings.afterBind = func() { delete(rig.store.orgs, mustUUID(t, rigOrgC)) }
		if rec := rig.do(t, orgSubAdmin, http.MethodPost, bindingsPath(rigOrgC), body); rec.Code != http.StatusNotFound {
			t.Errorf("bind while charlie is deleted = %d %s, want 404", rec.Code, rec.Body)
		}
		if rig.bound(t, "400000000000000000099", "Contributor", c) {
			t.Error("the binding outlived its organization")
		}
	})
	t.Run("re-read fails", func(t *testing.T) {
		rig := newOrgRig(t)
		rig.bindings.afterBind = func() { rig.store.fail = true }
		if rec := rig.do(t, orgSubAdmin, http.MethodPost, bindingsPath(rigOrgC), body); rec.Code != http.StatusServiceUnavailable {
			t.Errorf("bind with the re-read failing = %d %s, want 503", rec.Code, rec.Body)
		}
		if rig.bound(t, "400000000000000000099", "Contributor", c) {
			t.Error("a binding whose organization could not be re-read was kept")
		}
	})
	t.Run("revoke fails", func(t *testing.T) {
		// The binding outlives its organization only here, and the answer
		// says so (500), never 201 or the 503 of a clean revoke.
		for name, stage := range map[string]func(*orgRig){
			"deleted":       func(rig *orgRig) { delete(rig.store.orgs, mustUUID(t, rigOrgC)) },
			"re-read fails": func(rig *orgRig) { rig.store.fail = true },
		} {
			rig := newOrgRig(t)
			rig.bindings.revokeErr = fmt.Errorf("%w: store down", db.ErrPolicyWrite)
			rig.bindings.afterBind = func() { stage(rig) }
			if rec := rig.do(t, orgSubAdmin, http.MethodPost, bindingsPath(rigOrgC), body); rec.Code != http.StatusInternalServerError {
				t.Errorf("%s, revoke failing: bind = %d %s, want 500", name, rec.Code, rec.Body)
			}
		}
	})
	t.Run("already bound", func(t *testing.T) {
		rig := newOrgRig(t)
		if _, err := rig.e.AddGroupingPolicy("400000000000000000099", "Contributor", c); err != nil {
			t.Fatal(err)
		}
		rig.bindings.afterBind = func() { rig.store.fail = true }
		if rec := rig.do(t, orgSubAdmin, http.MethodPost, bindingsPath(rigOrgC), body); rec.Code != http.StatusCreated {
			t.Errorf("bind an existing binding = %d %s, want 201", rec.Code, rec.Body)
		}
		if !rig.bound(t, "400000000000000000099", "Contributor", c) {
			t.Error("an existing binding was revoked")
		}
	})
}

// TestBindRacesAProjectDelete (review SMELL 1): a binding into a project
// whose row went between bindingScope and the write (with its bindings
// swept before the write) is revoked by the re-read: 404, not bound.
func TestBindRacesAProjectDelete(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	rig.bindings.afterBind = func() {
		rig.store.mu.Lock()
		defer rig.store.mu.Unlock()
		rig.store.projects = slices.DeleteFunc(rig.store.projects, func(p sqlc.Project) bool { return p.ID == mustUUID(t, rigProjC) })
	}
	body := `{"subject":"400000000000000000099","role":"Contributor","project":"` + rigProjC + `"}`
	if rec := rig.do(t, orgSubAdmin, http.MethodPost, bindingsPath(rigOrgA), body); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "no such project in this organization") {
		t.Errorf("bind into a project deleted meanwhile = %d %s, want 404 no such project", rec.Code, rec.Body)
	}
	if rig.bound(t, "400000000000000000099", "Contributor", rigProjC) {
		t.Error("the binding outlived its project")
	}
}

// TestBindAndDeleteDoNotInterleave (review B1): a Delete of the
// organization sent while a Bind is between its write and its re-read
// waits for the Bind, which therefore answers 201, and then sweeps the
// binding away with the organization. Without the binding lock the Delete
// runs in that gap and the Bind answers 404. The gap is held open for
// 100ms, far longer than the Delete takes, so the 201 is not luck.
func TestBindAndDeleteDoNotInterleave(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	c := orgDomain(t, rigOrgC)
	deleted := make(chan int, 1)
	rig.bindings.afterBind = func() {
		rig.bindings.afterBind = nil
		go func() {
			deleted <- rig.do(t, orgSubAdmin, http.MethodDelete, "/api/v1/orgs/"+rigOrgC, "").Code
		}()
		time.Sleep(100 * time.Millisecond)
	}
	body := `{"subject":"400000000000000000099","role":"Contributor"}`
	if rec := rig.do(t, orgSubAdmin, http.MethodPost, bindingsPath(rigOrgC), body); rec.Code != http.StatusCreated {
		t.Errorf("bind with a delete waiting = %d %s, want 201", rec.Code, rec.Body)
	}
	if code := <-deleted; code != http.StatusNoContent {
		t.Errorf("the waiting delete = %d, want 204", code)
	}
	if rig.bound(t, "400000000000000000099", "Contributor", c) {
		t.Error("the binding outlived its organization")
	}
}

// TestBindingWriteFailure (review S4): a binding change the policy could
// not write is 500, not the 403 of a refusal.
func TestBindingWriteFailure(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	rig.bindings.unbindErr = fmt.Errorf("%w: store down", db.ErrPolicyWrite)
	path := unbindPath("acme", orgSubAdminA, db.OrganizationAdminRole, "")
	if rec := rig.do(t, orgSubAdmin, http.MethodDelete, path, ""); rec.Code != http.StatusInternalServerError {
		t.Errorf("unbind with the store down = %d %s, want 500", rec.Code, rec.Body)
	}
}

// TestUnbindLastOrganizationOwnerRoute (IMM-2241): acme's only Owner cannot
// remove itself, and a global Admin that is not a member of the organization
// cannot remove it either (403: it holds no RoleBindings: Delete there,
// IMM-2254; the operator's own Owner binding is removed first so the
// organization has just the one); an Organization Admin cannot remove an Owner or a
// Provider Manager (403); with a second Owner the removal is 204; and the
// organization's last Organization Admin may go, since an Owner remains.
func TestUnbindLastOrganizationOwnerRoute(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	a := orgDomain(t, rigOrgA)
	// Make orgSubUser acme's only Owner: the operator's own binding goes.
	if _, err := rig.e.RemoveGroupingPolicy(orgSubAdmin, db.OrganizationOwnerRole, a); err != nil {
		t.Fatal(err)
	}
	for _, g := range [][3]string{{orgSubUser, db.OrganizationOwnerRole, a}, {orgSubReaderA, db.ProviderManagerRole, a}} {
		if _, err := rig.e.AddGroupingPolicy(g[0], g[1], g[2]); err != nil {
			t.Fatal(err)
		}
	}
	owner := unbindPath("acme", orgSubUser, db.OrganizationOwnerRole, "")
	rec := rig.do(t, orgSubUser, http.MethodDelete, owner, "")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "last Organization Owner") {
		t.Errorf("the last Owner removes itself = %d %s, want 409 naming the last Organization Owner", rec.Code, rec.Body)
	}
	if rec := rig.do(t, orgSubAdminOnly, http.MethodDelete, owner, ""); rec.Code != http.StatusForbidden {
		t.Errorf("a global Admin that is not a member removes the last Owner = %d %s, want 403", rec.Code, rec.Body)
	}
	if !rig.bound(t, orgSubUser, db.OrganizationOwnerRole, a) {
		t.Fatal("a refused removal removed the last Owner")
	}
	if rec := rig.do(t, orgSubAdminA, http.MethodDelete, owner, ""); rec.Code != http.StatusForbidden {
		t.Errorf("an Organization Admin removes an Owner = %d %s, want 403", rec.Code, rec.Body)
	}
	pm := unbindPath("acme", orgSubReaderA, db.ProviderManagerRole, "")
	if rec := rig.do(t, orgSubAdminA, http.MethodDelete, pm, ""); rec.Code != http.StatusForbidden {
		t.Errorf("an Organization Admin removes a Provider Manager = %d %s, want 403", rec.Code, rec.Body)
	}
	if !rig.bound(t, orgSubReaderA, db.ProviderManagerRole, a) {
		t.Fatal("a refused removal removed the Provider Manager")
	}
	if rec := rig.do(t, orgSubUser, http.MethodDelete, pm, ""); rec.Code != http.StatusNoContent {
		t.Errorf("an Owner removes a Provider Manager = %d %s, want 204", rec.Code, rec.Body)
	}
	// The last Organization Admin may go, the Owner remains.
	oa := unbindPath("acme", orgSubAdminA, db.OrganizationAdminRole, "")
	if rec := rig.do(t, orgSubUser, http.MethodDelete, oa, ""); rec.Code != http.StatusNoContent {
		t.Errorf("an Owner removes the last Organization Admin = %d %s, want 204", rec.Code, rec.Body)
	}
	// With a second Owner, the first may leave.
	if _, err := rig.e.AddGroupingPolicy(orgSubAdminB, db.OrganizationOwnerRole, a); err != nil {
		t.Fatal(err)
	}
	if rec := rig.do(t, orgSubUser, http.MethodDelete, owner, ""); rec.Code != http.StatusNoContent {
		t.Errorf("an Owner leaves with another left = %d %s, want 204", rec.Code, rec.Body)
	}
}

// TestBindingScopeChecksTheGuardsOrganization (review N3): the handler's
// organization must be the one the guard authorized in, also with no
// project named.
func TestBindingScopeChecksTheGuardsOrganization(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	o := NewOrganizationAPI(rig.store, CasbinAuthorizer{Enforcer: rig.e, Personal: db.NoPersonalDomains{}}, rig.bindings, nil)
	ctx := noteAuthScope(context.Background(), db.Scope{Organization: orgDomain(t, rigOrgB)})
	_, _, err := o.bindingScope(ctx, rigOrgA, "")
	var se huma.StatusError
	if !errors.As(err, &se) || se.GetStatus() != http.StatusNotFound {
		t.Errorf("bindingScope for acme under bravo's scope = %v, want 404", err)
	}
	ctx = noteAuthScope(context.Background(), db.Scope{Organization: orgDomain(t, rigOrgA)})
	if s, _, err := o.bindingScope(ctx, rigOrgA, ""); err != nil || s.Organization != orgDomain(t, rigOrgA) {
		t.Errorf("bindingScope for acme under its own scope = %+v, %v", s, err)
	}
}

// TestOrganizationListHidesTheCreator (review 8): created_by in GET /orgs
// only for a caller with Organizations: Read in the organization; a
// project reader sees the organization without it.
func TestOrganizationListHidesTheCreator(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	for sub, want := range map[string]bool{orgSubAdminA: true, orgSubAdmin: true, orgSubReaderA: false, orgSubManagerA: false} {
		rec := rig.do(t, sub, http.MethodGet, OrganizationsPath, "")
		var out ListOrganizationsOutput
		if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
			t.Fatal(err)
		}
		for _, o := range out.Body.Organizations {
			if o.Slug == "acme" && (o.CreatedBy != "") != want {
				t.Errorf("GET /orgs as %s: acme created_by %q, want shown %v", sub, o.CreatedBy, want)
			}
		}
		if got := strings.Contains(rec.Body.String(), `"created_by"`); sub == orgSubReaderA && got {
			t.Errorf("GET /orgs as a project reader carries created_by: %s", rec.Body)
		}
	}
}

// TestOrganizationListShowsAPersonalOrganizationsOwner (IMM-2737): a project
// member of someone's personal organization is told whose it is, which the
// switcher names "<owner>'s projects"; a project reader of a team
// organization still is not told who made it.
func TestOrganizationListShowsAPersonalOrganizationsOwner(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	const personalOrg, personalProj = "d1000000-0000-4000-8000-0000000000d1", "d2000000-0000-4000-8000-0000000000d2"
	rig.store.addOrg(t, personalOrg, "u-0123456789ab")
	row := rig.store.orgs[mustUUID(t, personalOrg)]
	row.CreatedBy, row.PersonalOwner = "owner-sub", pgtype.Text{String: "owner-sub", Valid: true}
	rig.store.orgs[row.ID] = row
	rig.store.addProject(t, personalOrg, personalProj, "general")
	if _, err := rig.e.AddGroupingPolicy(orgSubReaderA, "Contributor", personalProj); err != nil {
		t.Fatal(err)
	}
	rec := rig.do(t, orgSubReaderA, http.MethodGet, OrganizationsPath, "")
	var out ListOrganizationsOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	seen := map[string]Organization{}
	for _, o := range out.Body.Organizations {
		seen[o.Slug] = o
	}
	if got := seen["u-0123456789ab"]; !got.Personal || got.CreatedBy != "owner-sub" {
		t.Errorf("the member's view of the personal organization = %+v, want personal with created_by owner-sub", got)
	}
	if got, ok := seen["acme"]; !ok || got.CreatedBy != "" {
		t.Errorf("the project reader's view of acme = %+v (listed %v), want listed with no created_by", got, ok)
	}
}

// TestBindRefusesDomainShapedSubjects (review N4, through the route): a
// subject shaped like a domain, or padded, is 422 like any bad subject,
// and nothing is bound.
func TestBindRefusesDomainShapedSubjects(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	before, _ := rig.e.GetGroupingPolicy()
	for _, sub := range []string{"global", "org:" + rigOrgB, rigProjB, "Admin ", "TOKEN:x"} {
		body := `{"subject":"` + sub + `","role":"Contributor"}`
		if rec := rig.do(t, orgSubAdminA, http.MethodPost, bindingsPath("acme"), body); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("bind %q = %d %s, want 422", sub, rec.Code, rec.Body)
		}
	}
	if after, _ := rig.e.GetGroupingPolicy(); len(after) != len(before) {
		t.Errorf("refused binds wrote %d bindings", len(after)-len(before))
	}
}

// orgOwners lists the subjects bound Organization Owner in the domain of
// the organization with slug.
func orgOwners(t *testing.T, rig *orgRig, slug string) []string {
	t.Helper()
	var owners []string
	for id, o := range rig.store.orgs {
		if o.Slug != slug {
			continue
		}
		rules, err := rig.e.GetFilteredGroupingPolicy(2, db.OrganizationDomain(id))
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rules {
			if r[1] == db.OrganizationOwnerRole {
				owners = append(owners, r[0])
			}
		}
	}
	return owners
}

// TestCreateOrganizationOpenMode: with sign-up open, a user holding no
// binding anywhere creates an organization and becomes its Owner, and the
// Owner binding is live in the enforcer straight away.
func TestCreateOrganizationOpenMode(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	rig.api.WithSignup(settings.SignupOpen)
	rec := rig.do(t, orgSubStranger, http.MethodPost, OrganizationsPath, `{"slug":"fresh","name":"Fresh"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("unbound user, open mode: POST = %d %s, want 201", rec.Code, rec.Body)
	}
	var got Organization
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.CreatedBy != orgSubStranger {
		t.Errorf("created_by = %q, want the creator %q", got.CreatedBy, orgSubStranger)
	}
	if !rig.bound(t, orgSubStranger, db.OrganizationOwnerRole, orgDomain(t, got.ID)) {
		t.Errorf("the creator is not bound Organization Owner in %s", got.ID)
	}
	if owners := orgOwners(t, rig, "fresh"); !slices.Equal(owners, []string{orgSubStranger}) {
		t.Errorf("owners of fresh = %v, want only the creator", owners)
	}
	// The new Owner reads its organization, which it could not before.
	if rec := rig.do(t, orgSubStranger, http.MethodGet, orgPath("fresh"), ""); rec.Code != http.StatusOK {
		t.Errorf("the creator reads its organization: %d %s, want 200", rec.Code, rec.Body)
	}
}

// TestCreateOrganizationInviteOnly: in invite-only mode (the default and
// the fail-closed reading of any unknown mode) a user with no binding is
// refused and nothing is created, while one holding a binding anywhere
// creates and becomes Owner.
func TestCreateOrganizationInviteOnly(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"", settings.SignupInviteOnly, "garbage"} {
		rig := newOrgRig(t)
		rig.api.WithSignup(mode)
		before := len(rig.store.orgs)
		rec := rig.do(t, orgSubStranger, http.MethodPost, OrganizationsPath, `{"slug":"fresh","name":"Fresh"}`)
		if rec.Code != http.StatusForbidden {
			t.Errorf("mode %q, unbound user: POST = %d %s, want 403", mode, rec.Code, rec.Body)
		}
		if len(rig.store.orgs) != before || len(orgOwners(t, rig, "fresh")) != 0 {
			t.Errorf("mode %q: a refused create left an organization or an Owner", mode)
		}
		// Bound in a project only (the weakest binding): still allowed.
		rec = rig.do(t, orgSubReaderA, http.MethodPost, OrganizationsPath, `{"slug":"fresh","name":"Fresh"}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("mode %q, bound user: POST = %d %s, want 201", mode, rec.Code, rec.Body)
		}
		if owners := orgOwners(t, rig, "fresh"); !slices.Equal(owners, []string{orgSubReaderA}) {
			t.Errorf("mode %q: owners of fresh = %v, want the creator", mode, owners)
		}
	}
}

// TestCreateOrganizationRollsBack: when the Owner binding cannot be
// written, the organization is not created (the store does both in one
// transaction; the SQL half is TestCreateOrganizationWithOwnerRollsBack),
// the answer is 500, and a retry with the same slug is not a clash.
func TestCreateOrganizationRollsBack(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	rig.api.WithSignup(settings.SignupOpen)
	rig.store.bindFail = errors.New("casbin_rule insert failed")
	rec := rig.do(t, orgSubStranger, http.MethodPost, OrganizationsPath, `{"slug":"fresh","name":"Fresh"}`)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("binding fails: POST = %d %s, want 500", rec.Code, rec.Body)
	}
	for _, o := range rig.store.orgs {
		if o.Slug == "fresh" {
			t.Fatal("the organization survived a failed binding")
		}
	}
	if rec := rig.do(t, orgSubStranger, http.MethodPost, OrganizationsPath, `{"slug":"fresh","name":"Fresh"}`); rec.Code != http.StatusCreated {
		t.Errorf("retry after the rollback = %d %s, want 201", rec.Code, rec.Body)
	}
}

// TestCreateOrganizationSlugClash: a slug already taken is a clear 409 that
// binds nobody.
func TestCreateOrganizationSlugClash(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	rig.api.WithSignup(settings.SignupOpen)
	rec := rig.do(t, orgSubStranger, http.MethodPost, OrganizationsPath, `{"slug":"acme","name":"Again"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "slug already exists") {
		t.Errorf("duplicate slug: POST = %d %s, want 409 naming the slug", rec.Code, rec.Body)
	}
	if rig.bound(t, orgSubStranger, db.OrganizationOwnerRole, orgDomain(t, rigOrgA)) {
		t.Error("a refused create bound the caller Owner of the organization that has the slug")
	}
}

// TestCreateOrganizationBindingLookupFails: when the gate cannot read the
// caller's bindings in invite-only mode, the answer is a refusal.
func TestCreateOrganizationBindingLookupFails(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	// A subject shaped like a role name makes db.HasRoleBinding error.
	rig.bindings.hasErr = errors.New("policy unreadable")
	rec := rig.do(t, orgSubAdminA, http.MethodPost, OrganizationsPath, `{"slug":"fresh","name":"Fresh"}`)
	if rec.Code != http.StatusForbidden {
		t.Errorf("lookup fails: POST = %d %s, want 403", rec.Code, rec.Body)
	}
}

// TestCreateOrganizationReloadFails: when the Owner binding was stored but
// neither the reload (twice) nor the in-memory add can give it to the
// enforcer, the answer is 500, never a 201 for an organization its creator
// could not yet use.
func TestCreateOrganizationReloadFails(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	rig.api.WithSignup(settings.SignupOpen)
	rig.bindings.reloadErr = errors.New("reload failed")
	rig.bindings.noMemoryAdd = true
	rec := rig.do(t, orgSubStranger, http.MethodPost, OrganizationsPath, `{"slug":"fresh","name":"Fresh"}`)
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("reload fails: POST = %d %s, want 500", rec.Code, rec.Body)
	}
}

// TestCreateOrganizationReloadFailsStillBinds: when the enforcer cannot be
// reloaded after the commit (both tries), the Owner binding is added to the
// in-memory policy and the answer is 201, so the creator can read the
// organization and a retry is not stuck on a slug 409. If that fails too the
// answer is 500.
func TestCreateOrganizationReloadFailsStillBinds(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	rig.api.WithSignup(settings.SignupOpen)
	rig.bindings.reloadErr = errors.New("reload failed")
	rig.bindings.noMemoryAdd = false
	rig.store.skipEnforcer = true // the store committed, the enforcer does not know
	rec := rig.do(t, orgSubStranger, http.MethodPost, OrganizationsPath, `{"slug":"fresh","name":"Fresh"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("reload fails, in-memory add works: POST = %d %s, want 201", rec.Code, rec.Body)
	}
	if rig.bindings.reloads != 2 {
		t.Errorf("reload attempts = %d, want 2 (one retry)", rig.bindings.reloads)
	}
	if rec := rig.do(t, orgSubStranger, http.MethodGet, orgPath("fresh"), ""); rec.Code != http.StatusOK {
		t.Errorf("the creator reads its organization after a failed reload: %d %s, want 200", rec.Code, rec.Body)
	}
}

// TestCreateOrganizationReloadSucceedsOnRetry: one failed reload is retried
// and the in-memory fallback is not needed.
func TestCreateOrganizationReloadSucceedsOnRetry(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	rig.api.WithSignup(settings.SignupOpen)
	rig.bindings.reloadFailures = 1
	rig.bindings.noMemoryAdd = true // the fallback must not run
	if rec := rig.do(t, orgSubStranger, http.MethodPost, OrganizationsPath, `{"slug":"fresh","name":"Fresh"}`); rec.Code != http.StatusCreated {
		t.Fatalf("one failed reload: POST = %d %s, want 201", rec.Code, rec.Body)
	}
	if rig.bindings.reloads != 2 {
		t.Errorf("reload attempts = %d, want 2", rig.bindings.reloads)
	}
}

// TestCreateOrganizationProjectTokenRefused: a project token cannot create an
// organization, in either sign-up mode: Authenticated refuses it.
func TestCreateOrganizationProjectTokenRefused(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{settings.SignupOpen, settings.SignupInviteOnly} {
		rig := newOrgRig(t)
		rig.api.WithSignup(mode)
		before := len(rig.store.orgs)
		tok, _, err := db.MintProjectToken(context.Background(), rig.tokens, mustUUID(t, rigProjA), "ci", "", orgSubAdmin, time.Time{}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, OrganizationsPath, strings.NewReader(`{"slug":"viatoken","name":"T"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		rig.h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("mode %s: token POST = %d %s, want 403", mode, rec.Code, rec.Body)
		}
		if len(rig.store.orgs) != before {
			t.Errorf("mode %s: a token created an organization", mode)
		}
	}
}

// TestCreateOrganizationAdminSlugReserved: open mode cannot claim /admin.
func TestCreateOrganizationAdminSlugReserved(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	rig.api.WithSignup(settings.SignupOpen)
	rec := rig.do(t, orgSubStranger, http.MethodPost, OrganizationsPath, `{"slug":"admin","name":"Admin"}`)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "reserved") {
		t.Errorf("slug admin: POST = %d %s, want 422 reserved", rec.Code, rec.Body)
	}
}

// TestCreateOrganizationPersonalPrefixReserved (IMM-2736): the u- prefix is
// the personal organizations', which the UI and the bare-slug rule recognise
// by it, so an ordinary organization cannot take it.
func TestCreateOrganizationPersonalPrefixReserved(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	rig.api.WithSignup(settings.SignupOpen)
	before := len(rig.store.orgs)
	for _, slug := range []string{"u-0123456789ab", "u-boot"} {
		rec := rig.do(t, orgSubStranger, http.MethodPost, OrganizationsPath, `{"slug":"`+slug+`","name":"X"}`)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "personal organizations") {
			t.Errorf("slug %s: POST = %d %s, want 422 naming personal organizations", slug, rec.Code, rec.Body)
		}
	}
	if len(rig.store.orgs) != before {
		t.Errorf("a reserved slug created an organization")
	}
	// "u" alone and a slug merely containing u- elsewhere stay allowed.
	for _, slug := range []string{"u", "menu-x"} {
		rec := rig.do(t, orgSubStranger, http.MethodPost, OrganizationsPath, `{"slug":"`+slug+`","name":"X"}`)
		if rec.Code != http.StatusCreated {
			t.Errorf("slug %s: POST = %d %s, want 201", slug, rec.Code, rec.Body)
		}
	}
}
