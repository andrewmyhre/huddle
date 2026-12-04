package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	kv "github.com/andrewmyhre/huddle/volumes"
	"k8s.io/client-go/kubernetes/fake"
)

// These tests run the project API against the real test Postgres and the
// real Casbin enforcer over it, so project-scoped authorization is checked
// by db.Authorize exactly as in production. The routes are registered with
// the permissions cmd/huddle-go declares (its own test pins those).

// The subjects the project rig signs in. Each has a session whose id is
// sessionFor(sub).
const (
	subGlobalManager = "200000000000000000001" // Organization Manager in the default organization and in every organization the rig creates (it was a global Manager until IMM-2254)
	subReaderA       = "200000000000000000002" // Contributor in project A
	subManagerA      = "200000000000000000003" // Organization Manager bound in project A (a stray scope, which grants what the old project Manager did)
	subNobody        = "200000000000000000004" // bound in a domain that is no project
	subAdmin         = "200000000000000000005" // Admin, global, and Owner of the default organization and of every organization it creates: the operator as migration 000030 leaves it (IMM-2254)
	subCreatorOnly   = "200000000000000000009" // Projects: Create in default, no Providers: Read (test-only role)
	subOrgManager    = "200000000000000000006" // Organization Manager in the default organization (bound by its test)
)

func sessionFor(sub string) string { return strings.Repeat("0", 64-len(sub)) + sub }

type projectRig struct {
	pool      *pgxpool.Pool
	enforcer  *db.Enforcer
	providers *ProviderAPI
	volumes   *fakeVolumes
	// extras is the real claim provisioner over a fake cluster (IMM-3030).
	extras      *kv.Kube
	extraClient *fake.Clientset
	folders     *fakeFolders
	runs        *fakeRuns
	projects    *ProjectAPI
	// invitations is the invitation API behind the rig's routes (IMM-2248).
	invitations *InvitationAPI
	// tokens holds the project tokens bearer requests resolve against.
	tokens *memTokens
	// orgBindings is the organization API's bindings, with hooks.
	orgBindings *hookedBindings
	h           http.Handler
}

// defaultOrgProjectsPath is POST /api/v1/orgs/{default}/projects, the one
// project create now that the flat route is gone (IMM-2258). The rigs seed
// the default organization themselves: migration 000031 deletes it from a
// fresh database.
var defaultOrgProjectsPath = OrganizationsPath + "/" + db.DefaultOrganizationID + "/projects"

func newProjectRig(t *testing.T) *projectRig {
	t.Helper()
	pool := testDBPool(t)
	e, err := db.NewEnforcer(context.Background(), pool, subAdmin)
	if err != nil {
		t.Fatal(err)
	}
	defaultDomain := db.OrganizationDomain(db.DefaultOrganization())
	for _, g := range [][3]string{
		{subGlobalManager, db.OrganizationManagerRole, defaultDomain},
		{subAdmin, db.OrganizationOwnerRole, defaultDomain},
	} {
		if _, err := e.AddGroupingPolicy(g[0], g[1], g[2]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.AddGroupingPolicy(subNobody, "Manager", "11111111-1111-4111-8111-111111111111"); err != nil {
		t.Fatal(err)
	}
	store := newMemStore()
	for _, sub := range []string{subGlobalManager, subReaderA, subManagerA, subNobody, subAdmin, subOrgManager, subCreatorOnly, subMemberA, subMemberB, subPMOne, subPMTwo, subInvitee} {
		store.data[sessionFor(sub)] = map[string]string{sessionSub: sub, sessionName: "n", sessionEmail: "e@example.com", sessionAvatar: ""}
	}
	authz := CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}
	rig := &projectRig{pool: pool, enforcer: e, volumes: newFakeVolumes(), folders: newFakeFolders(), runs: &fakeRuns{}, tokens: newMemTokens()}
	rig.providers = allowLoopbackUpstreams(t, NewProviderAPI(pool, newTestBox(t), nil))
	rig.extraClient = fake.NewSimpleClientset()
	if rig.extras, err = kv.New(rig.extraClient, "agents", kv.Config{}); err != nil {
		t.Fatal(err)
	}
	projects := NewProjectAPI(pool, authz, authz, nil).WithVolumes(rig.volumes).WithExtraVolumes(rig.extras).WithFiles(rig.folders).WithRuns(rig.runs).WithListedModels(rig.providers.ListedModels)
	rig.projects = projects
	r := NewRouter("t", "0").WithAuth(store, authz).WithTokens(rig.tokens, roleTable{}).WithProjectSlugs(sqlc.New(pool)).WithProjectOrganizations(sqlc.New(pool)).WithOrganizationSlugs(sqlc.New(pool))
	rig.orgBindings = &hookedBindings{CasbinAuthorizer: authz, realReload: true}
	orgs := NewOrganizationAPI(db.OrganizationStore{Queries: sqlc.New(pool), Pool: pool}, authz, rig.orgBindings, nil).WithProjectDeleter(projects)
	rig.invitations = NewInvitationAPI(orgs, sqlc.New(pool), authz, nil)
	inOrg := func(res Resource, v Verb) Permission { return InOrganization(Permission{Resource: res, Verb: v}) }
	for _, err := range []error{
		Register(r, Operation{OperationID: "create-organization-project", Method: http.MethodPost, Path: OrganizationProjectsPath,
			Permission: inOrg(Projects, Create), DefaultStatus: http.StatusCreated}, projects.CreateInOrganization),
		Register(r, op(http.MethodGet, OrganizationsPath, Authenticated), orgs.List),
		Register(r, Operation{OperationID: "create-organization", Method: http.MethodPost, Path: OrganizationsPath,
			Permission: Authenticated, DefaultStatus: http.StatusCreated}, orgs.Create),
		Register(r, op(http.MethodGet, OrganizationPath, inOrg(Organizations, Read)), orgs.Get),
		Register(r, op(http.MethodPatch, OrganizationPath, inOrg(Organizations, Patch)), orgs.Patch),
		Register(r, op(http.MethodDelete, OrganizationPath, inOrg(Organizations, Delete)), orgs.Delete),
		Register(r, Operation{OperationID: "bind", Method: http.MethodPost, Path: OrganizationBindingsPath,
			Permission: inOrg(RoleBindingsResource, Create), DefaultStatus: http.StatusCreated}, orgs.Bind),
		Register(r, op(http.MethodDelete, OrganizationBindingsPath, inOrg(RoleBindingsResource, Delete)), orgs.Unbind),
		Register(r, op(http.MethodGet, OrganizationBindingsPath, inOrg(RoleBindingsResource, Read)), orgs.ListBindings),
		Register(r, Operation{OperationID: "create-invitation", Method: http.MethodPost, Path: OrganizationInvitationsPath,
			Permission: inOrg(RoleBindingsResource, Create), DefaultStatus: http.StatusCreated}, rig.invitations.Create),
		Register(r, op(http.MethodGet, OrganizationInvitationsPath, inOrg(RoleBindingsResource, Read)), rig.invitations.List),
		Register(r, op(http.MethodPost, OrganizationInvitationResendPath, inOrg(RoleBindingsResource, Create)), rig.invitations.Resend),
		Register(r, op(http.MethodDelete, OrganizationInvitationPath, inOrg(RoleBindingsResource, Delete)), rig.invitations.Delete),
		Register(r, op(http.MethodGet, AdminOrganizationsPath, Permission{Resource: Organizations, Verb: Read}), NewAdminAPI(sqlc.New(pool), nil).ListOrganizations),
		Register(r, op(http.MethodGet, OrganizationProjectLimitPath, inOrg(Organizations, Read)), projects.GetProjectLimit),
		Register(r, op(http.MethodPut, AdminOrganizationProjectLimitPath, Permission{Resource: OrganizationLimits, Verb: Patch}), projects.SetProjectLimit),
		Register(r, op(http.MethodGet, ProjectsPath, Authenticated), projects.List),
		Register(r, op(http.MethodGet, ProjectPath, InProject(Permission{Resource: Projects, Verb: Read})), projects.Get),
		Register(r, op(http.MethodPatch, ProjectPath, InProject(Permission{Resource: Projects, Verb: Patch})), projects.Patch),
		Register(r, op(http.MethodDelete, ProjectPath, InProject(Permission{Resource: Projects, Verb: Delete})), projects.Delete),
		Register(r, op(http.MethodDelete, ProjectLeavePath, InProject(Permission{Resource: Projects, Verb: Read})), projects.Leave),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	rig.h = mustBuild(t, r, nil)
	return rig
}

func (rig *projectRig) do(t *testing.T, as, method, path, body string) *httptest.ResponseRecorder {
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

func (rig *projectRig) create(t *testing.T, body string) Project {
	t.Helper()
	rec := rig.do(t, subAdmin, http.MethodPost, defaultOrgProjectsPath, body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST %s %s = %d: %s", ProjectsPath, body, rec.Code, rec.Body)
	}
	return decodeProject(t, rec)
}

// provider stores a provider directly through the provider API's handler,
// with the given allowed models, and returns its id.
func (rig *projectRig) provider(t *testing.T, name string, models ...string) string {
	t.Helper()
	in := &CreateProviderInput{}
	in.Body.Name, in.Body.Kind = name, KindDeepSeek
	in.Body.AllowedModels = &models
	out, err := rig.providers.Create(context.Background(), in)
	if err != nil {
		t.Fatalf("create provider %s: %v", name, err)
	}
	return out.Body.ID
}

func decodeProject(t *testing.T, rec *httptest.ResponseRecorder) Project {
	t.Helper()
	var p Project
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("response is not a project: %v: %s", err, rec.Body)
	}
	return p
}

func (rig *projectRig) list(t *testing.T, as string) []string {
	t.Helper()
	rec := rig.do(t, as, http.MethodGet, ProjectsPath, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s as %s = %d %s", ProjectsPath, as, rec.Code, rec.Body)
	}
	var out ListProjectsOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	var slugs []string
	for _, p := range out.Body.Projects {
		slugs = append(slugs, p.Slug)
	}
	return slugs
}

// TestProjectsCRUD: create, get, list, patch and delete round-trip; 409 for
// a duplicate slug, 422 for a slug that is not a DNS label or a PATCH that
// tries to change it, 404 once deleted.
func TestProjectsCRUD(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	a := rig.create(t, `{"slug":"alpha","name":"Alpha"}`)
	if a.ID == "" || a.Slug != "alpha" || a.Name != "Alpha" || a.CreatedBy != subAdmin || a.AllowedProviders != nil || a.CreatedAt.IsZero() {
		t.Fatalf("created %+v", a)
	}
	if got := rig.do(t, subGlobalManager, http.MethodGet, ProjectsPath+"/"+a.ID, ""); got.Code != http.StatusOK || decodeProject(t, got).ID != a.ID {
		t.Fatalf("GET = %d %s", got.Code, got.Body)
	}
	if dup := rig.do(t, subGlobalManager, http.MethodPost, defaultOrgProjectsPath, `{"slug":"alpha","name":"Other"}`); dup.Code != http.StatusConflict {
		t.Fatalf("duplicate slug = %d %s, want 409", dup.Code, dup.Body)
	}
	for _, slug := range []string{"", "Alpha", "1alpha", "alpha-", "al_pha", "-alpha", strings.Repeat("a", 41)} {
		body := fmt.Sprintf(`{"slug":%q,"name":"x"}`, slug)
		if rec := rig.do(t, subGlobalManager, http.MethodPost, defaultOrgProjectsPath, body); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("slug %q = %d %s, want 422", slug, rec.Code, rec.Body)
		}
	}
	for _, slug := range []string{"a", "a1", "a-b", strings.Repeat("a", 40)} {
		rig.create(t, fmt.Sprintf(`{"slug":%q,"name":"x"}`, slug))
	}

	patched := rig.do(t, subGlobalManager, http.MethodPatch, ProjectsPath+"/"+a.ID, `{"name":"Alpha Two"}`)
	if p := decodeProject(t, patched); patched.Code != http.StatusOK || p.Name != "Alpha Two" || p.Slug != "alpha" || !p.UpdatedAt.After(a.UpdatedAt) {
		t.Fatalf("PATCH = %d %+v", patched.Code, p)
	}
	for _, body := range []string{`{"slug":"beta"}`, `{"name":null}`, `{"name":"  "}`} {
		if rec := rig.do(t, subGlobalManager, http.MethodPatch, ProjectsPath+"/"+a.ID, body); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("PATCH %s = %d %s, want 422", body, rec.Code, rec.Body)
		}
	}

	if del := rig.do(t, subGlobalManager, http.MethodDelete, ProjectsPath+"/"+a.ID, ""); del.Code != http.StatusNoContent {
		t.Fatalf("DELETE = %d %s", del.Code, del.Body)
	}
	for _, m := range []string{http.MethodGet, http.MethodPatch, http.MethodDelete} {
		// A deleted project is 403, as one that never existed: no global role
		// reads projects since IMM-2254, so no caller can tell them apart.
		if rec := rig.do(t, subGlobalManager, m, ProjectsPath+"/"+a.ID, `{}`); rec.Code != http.StatusForbidden {
			t.Errorf("%s after delete = %d %s, want 403", m, rec.Code, rec.Body)
		}
	}
}

// TestAllowedProvidersNeedsProvidersRead: writing allowed_providers, with
// any value, also needs Providers: Read in the project's organization (a
// global grant counts). A Manager in project A may rename A but gets 403 for
// allowed_providers null, [] or a list, and nothing changes. On create, an
// Organization Manager bound in the default organization holds Providers:
// Read there (IMM-2240) and so may send allowed_providers in that
// organization (201), but not in another one it is not bound in (403, the
// route's own Projects: Create). A caller with Projects: Create in the
// organization and no Providers: Read (a test-only role, since every shipped
// role with the one has the other) is refused 403 on allowed_providers, null
// included, and may still create without it. The Admin and a global Manager
// may do both.
func TestAllowedProvidersNeedsProvidersRead(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	p := rig.provider(t, "P", "m1")
	a := rig.create(t, fmt.Sprintf(`{"slug":"a","name":"A","allowed_providers":[{"provider_id":%q}]}`, p))
	acme := rig.createOrg(t, "acme")
	const creatorOnly = "Project Creator Only"
	if ok, err := rig.enforcer.AddPolicy(creatorOnly, string(Projects), string(Create), db.Global); err != nil || !ok {
		t.Fatalf("add the test role: %v %v", ok, err)
	}
	for _, g := range [][]string{
		{subManagerA, db.OrganizationManagerRole, a.ID},
		{subOrgManager, db.OrganizationManagerRole, orgDomain(t, db.DefaultOrganizationID)},
		{subCreatorOnly, creatorOnly, orgDomain(t, db.DefaultOrganizationID)},
	} {
		if _, err := rig.enforcer.AddGroupingPolicy(g[0], g[1], g[2]); err != nil {
			t.Fatal(err)
		}
	}
	path := ProjectsPath + "/" + a.ID
	if rec := rig.do(t, subManagerA, http.MethodPatch, path, `{"name":"renamed"}`); rec.Code != http.StatusOK {
		t.Fatalf("Manager in A renames A = %d %s, want 200", rec.Code, rec.Body)
	}
	const missing = "00000000-0000-4000-8000-000000000000"
	for _, list := range []string{`null`, `[]`, fmt.Sprintf(`[{"provider_id":%q,"models":["m1"]}]`, p), fmt.Sprintf(`[{"provider_id":%q}]`, missing)} {
		body := `{"name":"sneaky","allowed_providers":` + list + `}`
		if rec := rig.do(t, subManagerA, http.MethodPatch, path, body); rec.Code != http.StatusForbidden {
			t.Errorf("Manager in A PATCH allowed_providers %s = %d %s, want 403", list, rec.Code, rec.Body)
		}
		create := `{"slug":"c","name":"C","allowed_providers":` + list + `}`
		if rec := rig.do(t, subCreatorOnly, http.MethodPost, defaultOrgProjectsPath, create); rec.Code != http.StatusForbidden {
			t.Errorf("Projects: Create without Providers: Read, POST with allowed_providers %s = %d %s, want 403", list, rec.Code, rec.Body)
		}
		if rec := rig.do(t, subOrgManager, http.MethodPost, OrganizationsPath+"/"+acme+"/projects", create); rec.Code != http.StatusForbidden {
			t.Errorf("Organization Manager of default POST in acme with allowed_providers %s = %d %s, want 403", list, rec.Code, rec.Body)
		}
	}
	for i, list := range []string{`null`, `[]`, fmt.Sprintf(`[{"provider_id":%q,"models":["m1"]}]`, p)} {
		body := fmt.Sprintf(`{"slug":"om%d","name":"C","allowed_providers":%s}`, i, list)
		if rec := rig.do(t, subOrgManager, http.MethodPost, defaultOrgProjectsPath, body); rec.Code != http.StatusCreated {
			t.Errorf("Organization Manager POST in its own organization with allowed_providers %s = %d %s, want 201", list, rec.Code, rec.Body)
		}
	}
	if rec := rig.do(t, subCreatorOnly, http.MethodPost, defaultOrgProjectsPath, `{"slug":"co","name":"C"}`); rec.Code != http.StatusCreated {
		t.Errorf("Projects: Create without Providers: Read, POST without allowed_providers = %d %s, want 201", rec.Code, rec.Body)
	}
	got := decodeProject(t, rig.do(t, subAdmin, http.MethodGet, path, ""))
	if got.Name != "renamed" || got.AllowedProviders == nil || len(*got.AllowedProviders) != 1 || (*got.AllowedProviders)[0].Models != nil {
		t.Fatalf("after refused PATCHes: %+v, want the name renamed and allowed_providers unchanged", got)
	}
	if rec := rig.do(t, subGlobalManager, http.MethodPost, defaultOrgProjectsPath, `{"slug":"d","name":"D"}`); rec.Code != http.StatusCreated {
		t.Fatalf("global Manager POST without allowed_providers = %d %s, want 201", rec.Code, rec.Body)
	}
	if rec := rig.do(t, subAdmin, http.MethodPatch, path, `{"allowed_providers":null}`); rec.Code != http.StatusOK || decodeProject(t, rec).AllowedProviders != nil {
		t.Fatalf("Admin PATCH allowed_providers null = %d %s, want 200 and null", rec.Code, rec.Body)
	}
}

// TestProjectDefaultsToEverything: a project created without
// allowed_providers stores restrict_providers false, the API's null: every
// provider, each with every model it allows.
func TestProjectDefaultsToEverything(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	for _, body := range []string{`{"slug":"omitted","name":"x"}`, `{"slug":"null","name":"x","allowed_providers":null}`} {
		got := rig.create(t, body)
		if got.AllowedProviders != nil {
			t.Fatalf("%s: allowed_providers = %v, want null", body, *got.AllowedProviders)
		}
		var restrict bool
		var rows int
		if err := rig.pool.QueryRow(context.Background(),
			"SELECT restrict_providers, (SELECT count(*) FROM project_providers WHERE project_id = $1) FROM projects WHERE id = $1",
			got.ID).Scan(&restrict, &rows); err != nil {
			t.Fatal(err)
		}
		if restrict || rows != 0 {
			t.Fatalf("%s: stored restrict_providers=%v with %d rows, want false and none", body, restrict, rows)
		}
	}
}

// TestProjectListIsFiltered: GET /projects holds only the projects the
// caller has Projects: Read in. A global binding sees every one; a binding in
// project A sees only A; a binding in a domain that is no project sees none.
func TestProjectListIsFiltered(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	a := rig.create(t, `{"slug":"a","name":"A"}`)
	rig.create(t, `{"slug":"b","name":"B"}`)
	if _, err := rig.enforcer.AddGroupingPolicy(subReaderA, "Contributor", a.ID); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		as   string
		want []string
	}{
		{subGlobalManager, []string{"a", "b"}},
		{subReaderA, []string{"a"}},
		{subNobody, nil},
	} {
		if got := rig.list(t, c.as); !slices.Equal(got, c.want) {
			t.Errorf("GET /projects as %s = %v, want %v", c.as, got, c.want)
		}
	}
}

// TestProjectDomainCheck: a binding in project A grants its role in A and
// nothing in project B; a binding in the organization grants it in both. A
// caller who may not read a project gets the same 403 whether it exists or
// not, so existence does not leak, and since IMM-2254 nobody gets the 404 of
// an unknown project: the global grant that reached it is gone.
func TestProjectDomainCheck(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	a := rig.create(t, `{"slug":"a","name":"A"}`)
	b := rig.create(t, `{"slug":"b","name":"B"}`)
	for sub, role := range map[string]string{subReaderA: "Contributor", subManagerA: db.OrganizationManagerRole} {
		if _, err := rig.enforcer.AddGroupingPolicy(sub, role, a.ID); err != nil {
			t.Fatal(err)
		}
	}
	const unknown = "00000000-0000-4000-8000-000000000000"
	pa, pb, pu := ProjectsPath+"/"+a.ID, ProjectsPath+"/"+b.ID, ProjectsPath+"/"+unknown
	for _, c := range []struct {
		as, method, path, body string
		want                   int
	}{
		{subReaderA, http.MethodGet, pa, "", http.StatusOK},
		// The domain is the canonical id, however the path spells it.
		{subReaderA, http.MethodGet, ProjectsPath + "/" + strings.ToUpper(a.ID), "", http.StatusOK},
		{subReaderA, http.MethodGet, pb, "", http.StatusForbidden},
		{subReaderA, http.MethodPatch, pa, `{"name":"x"}`, http.StatusForbidden},
		{subManagerA, http.MethodPatch, pa, `{"name":"A2"}`, http.StatusOK},
		{subManagerA, http.MethodPatch, pb, `{"name":"x"}`, http.StatusForbidden},
		{subManagerA, http.MethodDelete, pb, "", http.StatusForbidden},
		{subManagerA, http.MethodGet, pb, "", http.StatusForbidden},
		{subManagerA, http.MethodGet, pu, "", http.StatusForbidden},
		{subManagerA, http.MethodPatch, pu, `{"name":"x"}`, http.StatusForbidden},
		{subManagerA, http.MethodDelete, pu, "", http.StatusForbidden},
		{subNobody, http.MethodGet, pa, "", http.StatusForbidden},
		{subGlobalManager, http.MethodGet, pb, "", http.StatusOK},
		// IMM-2254: no global role reads projects, so nobody gets the 404 of
		// an unknown project from the handler: it is the guard's 403.
		{subGlobalManager, http.MethodGet, pu, "", http.StatusForbidden},
		{subGlobalManager, http.MethodPatch, pu, `{"name":"x"}`, http.StatusForbidden},
		{subGlobalManager, http.MethodDelete, pu, "", http.StatusForbidden},
		// Not a uuid and no project's slug, so it names no project (and
		// never the global domain): only a global binding passes the guard,
		// and the handler then answers 404, as for an unknown id.
		{subManagerA, http.MethodGet, ProjectsPath + "/global", "", http.StatusForbidden},
		{subGlobalManager, http.MethodGet, ProjectsPath + "/global", "", http.StatusForbidden},
		// Creating a project is global: a manager in A cannot.
		{subManagerA, http.MethodPost, defaultOrgProjectsPath, `{"slug":"c","name":"C"}`, http.StatusForbidden},
	} {
		if rec := rig.do(t, c.as, c.method, c.path, c.body); rec.Code != c.want {
			t.Errorf("%s %s as %s = %d %s, want %d", c.method, c.path, c.as, rec.Code, rec.Body, c.want)
		}
	}
	// A project the caller cannot read and one that does not exist answer
	// byte-for-byte the same.
	existing := rig.do(t, subReaderA, http.MethodGet, pb, "")
	missing := rig.do(t, subReaderA, http.MethodGet, pu, "")
	if existing.Code != missing.Code || existing.Body.String() != missing.Body.String() {
		t.Fatalf("existing %d %s vs missing %d %s: existence leaks", existing.Code, existing.Body, missing.Code, missing.Body)
	}
}

// TestProjectOrganizationBinding (IMM-2183): an Organization Manager bound
// in the default organization lists, reads, patches and deletes the default
// organization's projects and none of another organization's, read from
// the projects table through the guard's organization store. POST
// /projects stays a global route, so it cannot create there; it creates
// through POST /orgs/{orgID}/projects (IMM-2184,
// TestOrganizationProjectCreate).
func TestProjectOrganizationBinding(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	a := rig.create(t, `{"slug":"a","name":"A"}`)
	b := rig.create(t, `{"slug":"b","name":"B"}`)
	ctx := context.Background()
	q := sqlc.New(rig.pool)
	var acme, other pgtype.UUID
	for u, s := range map[*pgtype.UUID]string{&acme: "c0000000-0000-4000-8000-0000000000c0", &other: "c1000000-0000-4000-8000-0000000000c1"} {
		if err := u.Scan(s); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: acme, Slug: "acme", Name: "Acme", CreatedBy: "u1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: other, Slug: "c", Name: "C", CreatedBy: "u1", OrganizationID: acme}); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.enforcer.AddGroupingPolicy(subOrgManager, db.OrganizationManagerRole, db.OrganizationDomain(db.DefaultOrganization())); err != nil {
		t.Fatal(err)
	}
	if got, want := rig.list(t, subOrgManager), []string{"a", "b"}; !slices.Equal(got, want) {
		t.Errorf("GET /projects as the default organization's manager = %v, want %v", got, want)
	}
	if _, err := rig.enforcer.AddGroupingPolicy(subGlobalManager, db.OrganizationManagerRole, db.OrganizationDomain(acme)); err != nil {
		t.Fatal(err)
	}
	if got, want := rig.list(t, subGlobalManager), []string{"a", "b", "c"}; !slices.Equal(got, want) {
		t.Errorf("GET /projects as a global Manager = %v, want %v", got, want)
	}
	pc := ProjectsPath + "/" + uuidString(other)
	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{http.MethodGet, ProjectsPath + "/" + a.ID, "", http.StatusOK},
		{http.MethodPatch, ProjectsPath + "/" + b.ID, `{"name":"B2"}`, http.StatusOK},
		{http.MethodGet, pc, "", http.StatusForbidden},
		{http.MethodPatch, pc, `{"name":"x"}`, http.StatusForbidden},
		{http.MethodDelete, pc, "", http.StatusForbidden},
		{http.MethodDelete, ProjectsPath + "/" + a.ID, "", http.StatusNoContent},
	} {
		if rec := rig.do(t, subOrgManager, c.method, c.path, c.body); rec.Code != c.want {
			t.Errorf("%s %s as the organization manager = %d %s, want %d", c.method, c.path, rec.Code, rec.Body, c.want)
		}
	}
	// Deleting a project leaves the organization's binding alone.
	if bound, err := db.HasRoleBinding(rig.enforcer, subOrgManager); err != nil || !bound {
		t.Errorf("HasRoleBinding after deleting a project = %v, %v; want true", bound, err)
	}
}

// TestProjectDeleteRemovesItsBindings: deleting a project drops every role
// binding in its domain, so nobody is left bound to a project that is gone.
func TestProjectDeleteRemovesItsBindings(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	a := rig.create(t, `{"slug":"a","name":"A"}`)
	if _, err := rig.enforcer.AddGroupingPolicy(subReaderA, "Contributor", a.ID); err != nil {
		t.Fatal(err)
	}
	if rec := rig.do(t, subGlobalManager, http.MethodDelete, ProjectsPath+"/"+a.ID, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE = %d %s", rec.Code, rec.Body)
	}
	if bound, err := db.HasRoleBinding(rig.enforcer, subReaderA); err != nil || bound {
		t.Fatalf("HasRoleBinding after delete = %v, %v; want false", bound, err)
	}
	if bound, _ := db.HasRoleBinding(rig.enforcer, subGlobalManager); !bound {
		t.Fatal("the global binding was removed too")
	}
	// The path may spell the id in upper case; the bindings name it in its
	// canonical lower case, and are still removed.
	b := rig.create(t, `{"slug":"b","name":"B"}`)
	if _, err := rig.enforcer.AddGroupingPolicy(subManagerA, "Contributor", b.ID); err != nil {
		t.Fatal(err)
	}
	if rec := rig.do(t, subGlobalManager, http.MethodDelete, ProjectsPath+"/"+strings.ToUpper(b.ID), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE upper-case = %d %s", rec.Code, rec.Body)
	}
	if bound, err := db.HasRoleBinding(rig.enforcer, subManagerA); err != nil || bound {
		t.Fatalf("HasRoleBinding after an upper-case delete = %v, %v; want false", bound, err)
	}
}

// TestProjectNarrowingRule: a project lists providers that exist, each
// once, and only models its provider allows; models null means all of them.
func TestProjectNarrowingRule(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	p := rig.provider(t, "P", "m1", "m2")
	q := rig.provider(t, "Q", "q1")
	ok := rig.create(t, fmt.Sprintf(`{"slug":"ok","name":"x","allowed_providers":[{"provider_id":%q,"models":[" m1 ","m1"]},{"provider_id":%q,"models":null}]}`, p, q))
	if ok.AllowedProviders == nil || len(*ok.AllowedProviders) != 2 {
		t.Fatalf("created %+v", ok)
	}
	byID := map[string]ProjectProvider{}
	for _, e := range *ok.AllowedProviders {
		byID[e.ProviderID] = e
	}
	if m := byID[p].Models; m == nil || !slices.Equal(*m, []string{"m1"}) {
		t.Errorf("P models = %v, want [m1] (trimmed, de-duplicated)", m)
	}
	if byID[q].Models != nil {
		t.Errorf("Q models = %v, want null (all of Q's)", *byID[q].Models)
	}
	// Read back through GET: the stored form matches.
	if got := decodeProject(t, rig.do(t, subAdmin, http.MethodGet, ProjectsPath+"/"+ok.ID, "")); got.AllowedProviders == nil || len(*got.AllowedProviders) != 2 {
		t.Fatalf("GET %+v", got)
	}

	const missing = "00000000-0000-4000-8000-000000000000"
	for name, list := range map[string]string{
		"a model the provider does not allow": fmt.Sprintf(`[{"provider_id":%q,"models":["m3"]}]`, p),
		"another provider's model":            fmt.Sprintf(`[{"provider_id":%q,"models":["q1"]}]`, p),
		"a provider that does not exist":      fmt.Sprintf(`[{"provider_id":%q,"models":null}]`, missing),
		"a provider twice":                    fmt.Sprintf(`[{"provider_id":%q,"models":null},{"provider_id":%q,"models":["m1"]}]`, p, p),
		"an empty models list":                fmt.Sprintf(`[{"provider_id":%q,"models":[]}]`, p),
		"a blank model":                       fmt.Sprintf(`[{"provider_id":%q,"models":[" "]}]`, p),
		"a provider_id that is no uuid":       `[{"provider_id":"nope","models":null}]`,
	} {
		body := `{"slug":"bad","name":"x","allowed_providers":` + list + `}`
		if rec := rig.do(t, subAdmin, http.MethodPost, defaultOrgProjectsPath, body); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("create with %s = %d %s, want 422", name, rec.Code, rec.Body)
		}
		if rec := rig.do(t, subAdmin, http.MethodPatch, ProjectsPath+"/"+ok.ID, `{"allowed_providers":`+list+`}`); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("patch with %s = %d %s, want 422", name, rec.Code, rec.Body)
		}
	}
	// A refused PATCH changed nothing.
	if got := decodeProject(t, rig.do(t, subAdmin, http.MethodGet, ProjectsPath+"/"+ok.ID, "")); got.AllowedProviders == nil || len(*got.AllowedProviders) != 2 {
		t.Fatalf("after refused PATCHes: %+v", got)
	}

	// A listed provider with models left out is every model it allows; a
	// provider whose own list is empty (every model) may be narrowed to any
	// model id, still trimmed and checked for blanks.
	open := rig.provider(t, "Open")
	wide := rig.create(t, fmt.Sprintf(`{"slug":"wide","name":"x","allowed_providers":[{"provider_id":%q},{"provider_id":%q,"models":[" any-model "]}]}`, p, open))
	wideBy := map[string]ProjectProvider{}
	for _, e := range *wide.AllowedProviders {
		wideBy[e.ProviderID] = e
	}
	if wideBy[p].Models != nil {
		t.Errorf("P with models omitted = %v, want null (all of P's)", *wideBy[p].Models)
	}
	if m := wideBy[open].Models; m == nil || !slices.Equal(*m, []string{"any-model"}) {
		t.Errorf("Open models = %v, want [any-model]", m)
	}
	if rec := rig.do(t, subAdmin, http.MethodPost, defaultOrgProjectsPath, fmt.Sprintf(`{"slug":"blank","name":"x","allowed_providers":[{"provider_id":%q,"models":[""]}]}`, open)); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("blank model for an open provider = %d %s, want 422", rec.Code, rec.Body)
	}

	// PATCH: an empty list allows no provider; null allows every one; an
	// omitted list is kept.
	none := decodeProject(t, rig.do(t, subAdmin, http.MethodPatch, ProjectsPath+"/"+ok.ID, `{"allowed_providers":[]}`))
	if none.AllowedProviders == nil || len(*none.AllowedProviders) != 0 {
		t.Fatalf("PATCH [] = %+v, want an empty list", none.AllowedProviders)
	}
	kept := decodeProject(t, rig.do(t, subAdmin, http.MethodPatch, ProjectsPath+"/"+ok.ID, `{"name":"renamed"}`))
	if kept.AllowedProviders == nil || len(*kept.AllowedProviders) != 0 {
		t.Fatalf("PATCH without allowed_providers = %+v, want the empty list kept", kept.AllowedProviders)
	}
	all := decodeProject(t, rig.do(t, subAdmin, http.MethodPatch, ProjectsPath+"/"+ok.ID, `{"allowed_providers":null}`))
	if all.AllowedProviders != nil {
		t.Fatalf("PATCH null = %+v, want null", *all.AllowedProviders)
	}
}

// TestDeletingAProviderTakesItOffProjects: deleting a provider succeeds
// and removes it, with its model subset, from every project. A project keeps
// its other providers; one whose only provider was deleted stays restricted
// to none (it cannot send) and never widens to every provider; a project
// allowing every provider is unaffected.
func TestDeletingAProviderTakesItOffProjects(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	p := rig.provider(t, "P", "m1")
	q := rig.provider(t, "Q", "q1")
	open := rig.create(t, `{"slug":"open","name":"x"}`)
	two := rig.create(t, fmt.Sprintf(`{"slug":"two","name":"x","allowed_providers":[{"provider_id":%q,"models":["m1"]},{"provider_id":%q}]}`, p, q))
	only := rig.create(t, fmt.Sprintf(`{"slug":"only","name":"x","allowed_providers":[{"provider_id":%q,"models":["m1"]}]}`, p))

	if _, err := rig.providers.Delete(context.Background(), &DeleteProviderInput{ID: p}); err != nil {
		t.Fatalf("delete of a listed provider = %v, want success", err)
	}
	get := func(id string) Project {
		rec := rig.do(t, subAdmin, http.MethodGet, ProjectsPath+"/"+id, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %s", id, rec.Code, rec.Body)
		}
		return decodeProject(t, rec)
	}
	if got := get(two.ID).AllowedProviders; got == nil || len(*got) != 1 || (*got)[0].ProviderID != q {
		t.Errorf("two after delete = %v, want only Q", got)
	}
	if got := get(only.ID).AllowedProviders; got == nil || len(*got) != 0 {
		t.Errorf("only after delete = %v, want [] (restricted to none), not null", got)
	}
	if got := get(open.ID).AllowedProviders; got != nil {
		t.Errorf("open after delete = %v, want null", *got)
	}
	var restrict bool
	if err := rig.pool.QueryRow(context.Background(), "SELECT restrict_providers FROM projects WHERE id = $1", only.ID).Scan(&restrict); err != nil || !restrict {
		t.Fatalf("only: restrict_providers = %v (%v), want true", restrict, err)
	}
}

// TestProjectRestrictedToNoProviders: allowed_providers [] is valid on
// create and PATCH, distinct from null: it is stored restricted with no
// rows, reads back as [], and the gate allows nothing through it.
func TestProjectRestrictedToNoProviders(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	open := rig.provider(t, "Open")
	check := func(what string, got Project) {
		t.Helper()
		if got.AllowedProviders == nil || len(*got.AllowedProviders) != 0 {
			t.Fatalf("%s: allowed_providers = %v, want []", what, got.AllowedProviders)
		}
		var restrict bool
		var rows int
		if err := rig.pool.QueryRow(context.Background(),
			"SELECT restrict_providers, (SELECT count(*) FROM project_providers WHERE project_id = $1) FROM projects WHERE id = $1",
			got.ID).Scan(&restrict, &rows); err != nil {
			t.Fatal(err)
		}
		if !restrict || rows != 0 {
			t.Fatalf("%s: stored restrict_providers=%v with %d rows, want true and none", what, restrict, rows)
		}
		row, err := sqlc.New(rig.pool).GetProject(context.Background(), mustUUID(t, got.ID))
		if err != nil {
			t.Fatal(err)
		}
		provider, err := sqlc.New(rig.pool).GetProvider(context.Background(), sqlc.GetProviderParams{ID: mustUUID(t, open), OrganizationID: db.DefaultOrganization()})
		if err != nil {
			t.Fatal(err)
		}
		if db.ProjectModelAllowed(db.ProjectAccessFromRows(row, nil), provider, "any-model") {
			t.Fatalf("%s: the gate allows a model through a project restricted to none", what)
		}
	}
	created := rig.create(t, `{"slug":"none","name":"x","allowed_providers":[]}`)
	check("create", created)
	check("read", decodeProject(t, rig.do(t, subAdmin, http.MethodGet, ProjectsPath+"/"+created.ID, "")))
	other := rig.create(t, `{"slug":"other","name":"x"}`)
	rec := rig.do(t, subAdmin, http.MethodPatch, ProjectsPath+"/"+other.ID, `{"allowed_providers":[]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH [] = %d %s", rec.Code, rec.Body)
	}
	check("patch", decodeProject(t, rec))
}

// TestProviderDeleteLogsItsProjects: the provider delete logs, as an api
// line, the ids of the projects it took the provider off, and nothing of
// the credential.
func TestProviderDeleteLogsItsProjects(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	var buf bytes.Buffer
	providers := NewProviderAPI(rig.pool, newTestBox(t), bufferLogger(&buf))
	in := &CreateProviderInput{}
	secret := "sk-never-logged"
	in.Body.Name, in.Body.Kind, in.Body.Credential = "P", KindDeepSeek, &secret
	created, err := providers.Create(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	pid := created.Body.ID
	a := rig.create(t, fmt.Sprintf(`{"slug":"a","name":"x","allowed_providers":[{"provider_id":%q}]}`, pid))
	rig.create(t, `{"slug":"open","name":"x"}`)
	if _, err := providers.Delete(context.Background(), &DeleteProviderInput{ID: pid}); err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, e := range logEntries(t, &buf) {
		if e["msg"] != "provider deleted" {
			continue
		}
		found = true
		ids, _ := e["project_ids"].([]any)
		if e["scope"] != "api" || e["provider_id"] != pid || len(ids) != 1 || ids[0] != a.ID {
			t.Fatalf("log line = %v, want scope api, provider %s and projects [%s]", e, pid, a.ID)
		}
	}
	if !found {
		t.Fatalf("no provider deleted line in %s", buf.String())
	}
	if strings.Contains(buf.String(), secret) {
		t.Fatal("the log carries the credential")
	}
}

func mustUUID(t *testing.T, s string) pgtype.UUID {
	t.Helper()
	u, err := parseProjectID(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// doToken sends a request with project token secret.
func (rig *projectRig) doToken(t *testing.T, secret, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("Authorization", "Bearer "+secret)
	rig.h.ServeHTTP(rec, req)
	return rec
}

// mintFor mints a default-role token for project id.
func (rig *projectRig) mintFor(t *testing.T, id, name string) string {
	t.Helper()
	var pid pgtype.UUID
	if err := pid.Scan(id); err != nil {
		t.Fatal(err)
	}
	secret, _, err := db.MintProjectToken(context.Background(), rig.tokens, pid, name, "", subAdmin, time.Time{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return secret
}

// TestProjectRoutesTakeTheSlug (IMM-2179): get, patch and delete reach a
// project by its slug as by its id, over the real slug query; a slug no
// project has is 403 (to a global manager too, since IMM-2254) as to a caller bound only in
// another project, as an unknown id is; create refuses a slug shaped like
// an id.
func TestProjectRoutesTakeTheSlug(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	a := rig.create(t, `{"slug":"alpha","name":"Alpha"}`)
	b := rig.create(t, `{"slug":"beta","name":"Beta"}`)
	got := rig.do(t, subGlobalManager, http.MethodGet, ProjectsPath+"/alpha", "")
	if got.Code != http.StatusOK || decodeProject(t, got).ID != a.ID {
		t.Fatalf("GET alpha = %d %s", got.Code, got.Body)
	}
	patched := rig.do(t, subGlobalManager, http.MethodPatch, ProjectsPath+"/alpha", `{"name":"Alpha Two"}`)
	if patched.Code != http.StatusOK || decodeProject(t, patched).Name != "Alpha Two" {
		t.Fatalf("PATCH alpha = %d %s", patched.Code, patched.Body)
	}
	for _, ref := range []string{"nosuch", "11111111-1111-4111-8111-111111111111"} {
		if rec := rig.do(t, subGlobalManager, http.MethodGet, ProjectsPath+"/"+ref, ""); rec.Code != http.StatusForbidden {
			t.Errorf("global manager GET %s = %d %s, want 403", ref, rec.Code, rec.Body)
		}
	}
	if _, err := rig.enforcer.AddGroupingPolicy(subReaderA, "Contributor", a.ID); err != nil {
		t.Fatal(err)
	}
	var refusals []string
	for _, ref := range []string{"beta", b.ID, "nosuch", "11111111-1111-4111-8111-111111111111"} {
		rec := rig.do(t, subReaderA, http.MethodGet, ProjectsPath+"/"+ref, "")
		if rec.Code != http.StatusForbidden {
			t.Errorf("reader GET %s = %d %s, want 403", ref, rec.Code, rec.Body)
		}
		refusals = append(refusals, rec.Body.String())
	}
	for i, r := range refusals {
		if r != refusals[0] {
			t.Errorf("refusal %d = %s, want the same as the first: %s", i, r, refusals[0])
		}
	}
	if rec := rig.do(t, subReaderA, http.MethodGet, ProjectsPath+"/alpha", ""); rec.Code != http.StatusOK {
		t.Errorf("reader GET alpha = %d %s, want 200", rec.Code, rec.Body)
	}
	if rec := rig.do(t, subGlobalManager, http.MethodPost, defaultOrgProjectsPath, `{"slug":"abcdef01-2345-4789-abcd-ef0123456789","name":"x"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("create with an id-shaped slug = %d %s, want 422", rec.Code, rec.Body)
	}
	if del := rig.do(t, subGlobalManager, http.MethodDelete, ProjectsPath+"/alpha", ""); del.Code != http.StatusNoContent {
		t.Fatalf("DELETE alpha = %d %s", del.Code, del.Body)
	}
	if rec := rig.do(t, subGlobalManager, http.MethodGet, ProjectsPath+"/"+a.ID, ""); rec.Code != http.StatusForbidden {
		t.Errorf("GET a after deleting by slug = %d, want 403", rec.Code)
	}
}

// TestTokenListsOnlyItsProject (IMM-2179): a project token's GET
// /api/v1/projects answers its own project, without created_by, and no
// other; the
// token is still refused the project's own routes, which its role does not
// grant, by slug and by id alike, and the create route. A token whose
// project is gone gets an empty list.
func TestTokenListsOnlyItsProject(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	p := rig.provider(t, "P", "m1")
	a := rig.create(t, fmt.Sprintf(`{"slug":"alpha","name":"Alpha","allowed_providers":[{"provider_id":%q}]}`, p))
	rig.create(t, `{"slug":"beta","name":"Beta"}`)
	secret := rig.mintFor(t, a.ID, "acme-app")

	rec := rig.doToken(t, secret, http.MethodGet, ProjectsPath)
	if rec.Code != http.StatusOK {
		t.Fatalf("token list = %d %s", rec.Code, rec.Body)
	}
	var out ListProjectsOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	if len(out.Body.Projects) != 1 {
		t.Fatalf("token list = %s, want alpha only", rec.Body)
	}
	// A token is not shown who created its project; a user is.
	if strings.Contains(rec.Body.String(), "created_by") || strings.Contains(rec.Body.String(), subAdmin) {
		t.Errorf("token list carries created_by: %s", rec.Body)
	}
	if user := rig.do(t, subAdmin, http.MethodGet, ProjectsPath, ""); !strings.Contains(user.Body.String(), `"created_by":"`+subAdmin+`"`) {
		t.Errorf("user list lost created_by: %s", user.Body)
	}
	got := out.Body.Projects[0]
	if got.ID != a.ID || got.Slug != "alpha" || got.Name != "Alpha" || got.AllowedProviders == nil ||
		len(*got.AllowedProviders) != 1 || (*got.AllowedProviders)[0].ProviderID != p {
		t.Errorf("token's project = %+v, want alpha with its provider", got)
	}
	for _, path := range []string{ProjectsPath + "/alpha", ProjectsPath + "/" + a.ID, ProjectsPath + "/beta"} {
		if rec := rig.doToken(t, secret, http.MethodGet, path); rec.Code != http.StatusForbidden {
			t.Errorf("token GET %s = %d, want 403", path, rec.Code)
		}
	}
	if rec := rig.doToken(t, secret, http.MethodPost, defaultOrgProjectsPath); rec.Code != http.StatusForbidden {
		t.Errorf("token POST %s = %d, want 403", defaultOrgProjectsPath, rec.Code)
	}

	// The project is deleted while its token row (in memory here) lives on.
	if del := rig.do(t, subAdmin, http.MethodDelete, ProjectsPath+"/"+a.ID, ""); del.Code != http.StatusNoContent {
		t.Fatalf("DELETE = %d %s", del.Code, del.Body)
	}
	rec = rig.doToken(t, secret, http.MethodGet, ProjectsPath)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"projects":[]}` {
		t.Errorf("token list after delete = %d %s, want an empty list", rec.Code, rec.Body)
	}
}

// TestProjectDefaultPatch: PATCH sets a default by provider name or id,
// keeps it across other changes, clears it with null, and refuses one the
// project may not use, a provider that does not exist and one outside
// allowed_providers alike; narrowing allowed_providers past the default is
// refused unless the same request changes it; deleting the provider keeps
// the model with a null provider (IMM-2180).
func TestProjectDefaultPatch(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	a := rig.provider(t, "pa", "m1", "m2")
	b := rig.provider(t, "pb", "x1", "x2")
	p := rig.create(t, `{"slug":"defaults","name":"D"}`)
	path := ProjectsPath + "/" + p.ID
	patch := func(as, body string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.do(t, as, http.MethodPatch, path, body)
	}
	wantDefault := func(rec *httptest.ResponseRecorder, provider, model string) {
		t.Helper()
		if rec.Code != http.StatusOK {
			t.Fatalf("PATCH = %d %s, want 200", rec.Code, rec.Body)
		}
		d := decodeProject(t, rec).Default
		switch {
		case model == "" && d != nil:
			t.Errorf("default = %+v, want null", d)
		case model == "":
		case d == nil || d.Model != model:
			t.Errorf("default = %+v, want model %s", d, model)
		case provider == "" && d.ProviderID != nil:
			t.Errorf("default provider = %s, want null", *d.ProviderID)
		case provider != "" && (d.ProviderID == nil || *d.ProviderID != provider):
			t.Errorf("default provider = %v, want %s", d.ProviderID, provider)
		}
	}
	unprocessable := func(rec *httptest.ResponseRecorder, want string) {
		t.Helper()
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("PATCH = %d %s, want 422 %q", rec.Code, rec.Body, want)
		}
	}

	// By name, as a global Manager (no Providers: Read): setting a default
	// needs only Projects: Patch.
	wantDefault(patch(subGlobalManager, `{"default":{"provider_id":" pa ","model":" m1 "}}`), a, "m1")
	// Kept by a PATCH that does not send it; shown by GET.
	wantDefault(patch(subAdmin, `{"name":"Renamed"}`), a, "m1")
	if got := decodeProject(t, rig.do(t, subAdmin, http.MethodGet, path, "")).Default; got == nil || got.Model != "m1" {
		t.Errorf("GET default = %+v, want pa m1", got)
	}
	// By id.
	wantDefault(patch(subAdmin, fmt.Sprintf(`{"default":{"provider_id":%q,"model":"x1"}}`, b)), b, "x1")

	unprocessable(patch(subAdmin, `{"default":{"provider_id":"pa","model":"nope"}}`), "default.model nope is not allowed on that provider for this project")
	unprocessable(patch(subAdmin, `{"default":{"provider_id":"pa","model":"  "}}`), "default.model must not be blank")
	unknownName := patch(subAdmin, `{"default":{"provider_id":"zzz","model":"m1"}}`)
	unknownID := patch(subAdmin, `{"default":{"provider_id":"11111111-1111-4111-8111-111111111111","model":"m1"}}`)
	unprocessable(unknownName, "default.provider_id names no provider this project may use")

	// Restricted to pb only (the current default): pa is now unlisted and
	// answers exactly as an unknown provider does, the model unchecked.
	wantDefault(patch(subAdmin, fmt.Sprintf(`{"allowed_providers":[{"provider_id":%q}]}`, b)), b, "x1")
	for _, body := range []string{`{"default":{"provider_id":"pa","model":"m1"}}`, `{"default":{"provider_id":"pa","model":"nope"}}`, fmt.Sprintf(`{"default":{"provider_id":%q,"model":"m1"}}`, a)} {
		rec := patch(subAdmin, body)
		if rec.Code != unknownName.Code || rec.Body.String() != unknownName.Body.String() || rec.Body.String() != unknownID.Body.String() {
			t.Errorf("unlisted %s = %d %s, want the unknown provider's %s", body, rec.Code, rec.Body, unknownName.Body)
		}
	}

	// Narrowing past the default is refused, and nothing changes.
	narrow := fmt.Sprintf(`{"allowed_providers":[{"provider_id":%q}]}`, a)
	unprocessable(patch(subAdmin, narrow), "allowed_providers would no longer allow the project's default provider and model")
	if got := decodeProject(t, rig.do(t, subAdmin, http.MethodGet, path, "")); got.AllowedProviders == nil || len(*got.AllowedProviders) != 1 || (*got.AllowedProviders)[0].ProviderID != b {
		t.Errorf("after the refused narrowing allowed_providers = %v, want pb only", got.AllowedProviders)
	}
	// A model the project's own entry leaves out counts as narrowing too.
	unprocessable(patch(subAdmin, fmt.Sprintf(`{"allowed_providers":[{"provider_id":%q,"models":["m1"]},{"provider_id":%q,"models":["x2"]}]}`, a, b)), "would no longer allow")
	// With the default changed in the same request it goes through.
	wantDefault(patch(subAdmin, `{"allowed_providers":[{"provider_id":"`+a+`","models":["m2"]}],"default":{"provider_id":"pa","model":"m2"}}`), a, "m2")
	// Cleared with null, a narrowing is not checked against anything.
	wantDefault(patch(subAdmin, `{"default":null}`), "", "")
	wantDefault(patch(subAdmin, fmt.Sprintf(`{"allowed_providers":[{"provider_id":%q}]}`, b)), "", "")

	// A change to allowed_providers is refused only when it is what leaves
	// the default unusable. Default pa m1, the project listing pa (m1)
	// only; then pa's own allowed_models drops m1, so the default is
	// already unusable before any of the PATCHes below.
	wantDefault(patch(subAdmin, `{"allowed_providers":[{"provider_id":"`+a+`","models":["m1"]}],"default":{"provider_id":"pa","model":"m1"}}`), a, "m1")
	setModels := func(models string) {
		t.Helper()
		if _, err := rig.pool.Exec(context.Background(), "UPDATE providers SET allowed_models = $1 WHERE id = $2", models, a); err != nil {
			t.Fatal(err)
		}
	}
	setModels(`["m2"]`)
	// Adding an unrelated provider goes through, and so does widening. The
	// pa entry cannot list m1 any more (checkProjectProviders refuses a
	// model the provider does not allow), so it lists none: every model
	// pa allows, which still leaves the default out.
	wantDefault(patch(subAdmin, `{"allowed_providers":[{"provider_id":"`+a+`"},{"provider_id":"`+b+`"}]}`), a, "m1")
	wantDefault(patch(subAdmin, `{"allowed_providers":null}`), a, "m1")
	// With pa allowing m1 again, adding an unrelated provider still goes
	// through and a genuine narrowing is still refused.
	setModels(`["m1","m2"]`)
	wantDefault(patch(subAdmin, `{"allowed_providers":[{"provider_id":"`+a+`"},{"provider_id":"`+b+`"}]}`), a, "m1")
	unprocessable(patch(subAdmin, `{"allowed_providers":[{"provider_id":"`+b+`"}]}`), "allowed_providers would no longer allow the project's default provider and model")
	unprocessable(patch(subAdmin, `{"allowed_providers":[{"provider_id":"`+a+`","models":["m2"]}]}`), "allowed_providers would no longer allow the project's default provider and model")
	wantDefault(patch(subAdmin, `{"default":null}`), "", "")
	wantDefault(patch(subAdmin, fmt.Sprintf(`{"allowed_providers":[{"provider_id":%q}]}`, b)), "", "")

	// Deleting the default provider keeps the model with a null provider,
	// and that does not block a later PATCH of allowed_providers.
	wantDefault(patch(subAdmin, `{"default":{"provider_id":"pb","model":"x1"}}`), b, "x1")
	if _, err := rig.providers.Delete(context.Background(), &DeleteProviderInput{ID: b}); err != nil {
		t.Fatal(err)
	}
	if got := decodeProject(t, rig.do(t, subAdmin, http.MethodGet, path, "")).Default; got == nil || got.ProviderID != nil || got.Model != "x1" {
		t.Errorf("default after its provider was deleted = %+v, want a null provider and x1", got)
	}
	wantDefault(patch(subAdmin, `{"allowed_providers":null}`), "", "x1")
	wantDefault(patch(subAdmin, `{"name":"Again"}`), "", "x1")
}

// TestProjectDefaultConstraint: the migration refuses a default provider
// with no model, and allows a model with no provider (a deleted one).
func TestProjectDefaultConstraint(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	a := rig.provider(t, "pa", "m1")
	p := rig.create(t, `{"slug":"cons","name":"C"}`)
	ctx := context.Background()
	if _, err := rig.pool.Exec(ctx, "UPDATE projects SET default_provider_id = $1, default_model = NULL WHERE id = $2", a, p.ID); err == nil || !strings.Contains(err.Error(), "projects_default_model_with_provider") {
		t.Errorf("provider without a model = %v, want the CHECK to refuse it", err)
	}
	if _, err := rig.pool.Exec(ctx, "UPDATE projects SET default_provider_id = NULL, default_model = 'm1' WHERE id = $1", p.ID); err != nil {
		t.Errorf("model without a provider = %v, want it allowed", err)
	}
	if _, err := rig.pool.Exec(ctx, "UPDATE projects SET default_provider_id = NULL, default_model = '' WHERE id = $1", p.ID); err == nil {
		t.Error("an empty model was stored, want the CHECK to refuse it")
	}
}
