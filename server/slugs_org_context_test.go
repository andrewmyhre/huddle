package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
)

// A bare project slug is resolved within one organization, never across
// the instance (the owner's decision on IMM-2184). The organization is the
// one the request names (the Huddle-Organization header or the
// organization parameter), else a project token's own project's, else a
// signed-in caller's only one; an id works in any organization context.

const (
	ctxOrgA, ctxOrgB = "a0000000-0000-4000-8000-0000000000aa", "b0000000-0000-4000-8000-0000000000bb"
	ctxWebA, ctxWebB = "a1000000-0000-4000-8000-0000000000aa", "b1000000-0000-4000-8000-0000000000bb"
	ctxAPIA          = "a2000000-0000-4000-8000-0000000000aa"

	ctxSubA      = "600000000000000000001" // Contributor in A's web
	ctxSubB      = "600000000000000000002" // Contributor in B's web
	ctxSubBoth   = "600000000000000000003" // Contributor in both webs
	ctxSubGlobal = "600000000000000000004" // Organization Manager in A and B (once a global Manager)
	ctxSubNone   = "600000000000000000005" // Contributor in a project no organization has
	ctxSubOrgA   = "600000000000000000006" // Organization Manager in A
	ctxSubOrgC   = "600000000000000000007" // Organization Manager in C, which has no project
	ctxOrgC      = "c0000000-0000-4000-8000-0000000000dd"
)

type ctxRig struct {
	h      http.Handler
	store  *memOrgs
	tokens *memTokens
	// project and scope are what the last request's handler saw.
	project string
	scope   db.Scope
	authz   *failingAuthorizer
}

// failingAuthorizer is an Authorizer that answers an error instead of
// deciding: for every scope with all, for an organization's own scope
// with org, for a project's scope with project.
type failingAuthorizer struct {
	Authorizer
	all, org, project bool
}

func (f *failingAuthorizer) Authorize(sub string, scope db.Scope, object, action string) (bool, error) {
	inProject := scope.Project != "" && scope.Project != db.Global
	if f.all || (f.project && inProject) || (f.org && !inProject && scope.Organization != "") {
		return false, errors.New("authorizer down")
	}
	return f.Authorizer.Authorize(sub, scope, object, action)
}

// newCtxRig serves GET /projects/{projectID} (Projects: Read, a chi route)
// and POST /projects/{projectID}/conversations (AgentConversations:
// Create, a Huma operation) over organizations A (acme) and B (bravo),
// each with a project "web", and A with "api". With onlyA, B does not
// exist.
func newCtxRig(t *testing.T, onlyA bool) *ctxRig {
	t.Helper()
	e, err := db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	store := newMemOrgs()
	store.addOrg(t, ctxOrgA, "acme")
	store.addProject(t, ctxOrgA, ctxWebA, "web")
	store.addProject(t, ctxOrgA, ctxAPIA, "api")
	if !onlyA {
		store.addOrg(t, ctxOrgB, "bravo")
		store.addProject(t, ctxOrgB, ctxWebB, "web")
		store.addOrg(t, ctxOrgC, "charlie")
	}
	for _, g := range [][3]string{
		{ctxSubA, "Contributor", ctxWebA},
		{ctxSubB, "Contributor", ctxWebB},
		{ctxSubBoth, "Contributor", ctxWebA},
		{ctxSubBoth, "Contributor", ctxWebB},
		// Reaches both organizations: an Organization Manager in each (it was
		// a global Manager until IMM-2254, when no global role reads projects).
		{ctxSubGlobal, db.OrganizationManagerRole, orgDomain(t, ctxOrgA)},
		{ctxSubGlobal, db.OrganizationManagerRole, orgDomain(t, ctxOrgB)},
		{ctxSubNone, "Contributor", "c1000000-0000-4000-8000-0000000000cc"},
		{ctxSubOrgA, db.OrganizationManagerRole, orgDomain(t, ctxOrgA)},
		{ctxSubOrgC, db.OrganizationManagerRole, orgDomain(t, ctxOrgC)},
	} {
		if _, err := e.AddGroupingPolicy(g[0], g[1], g[2]); err != nil {
			t.Fatal(err)
		}
	}
	sessions := newMemStore()
	for _, sub := range []string{ctxSubA, ctxSubB, ctxSubBoth, ctxSubGlobal, ctxSubNone, ctxSubOrgA, ctxSubOrgC} {
		sessions.data[sessionFor(sub)] = map[string]string{sessionSub: sub, sessionName: "n", sessionEmail: "e@example.com", sessionAvatar: ""}
	}
	rig := &ctxRig{store: store, tokens: newMemTokens(), authz: &failingAuthorizer{Authorizer: CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}}}
	r := NewRouter("t", "0").WithAuth(sessions, rig.authz).WithTokens(rig.tokens, roleTable{}).WithProjectSlugs(store).WithProjectOrganizations(store).WithOrganizationSlugs(store)
	capture := http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		rig.project = chi.URLParam(req, ProjectIDParam)
		rig.scope, _ = AuthScopeFromContext(req.Context())
	})
	if err := RegisterHandler(r, op(http.MethodGet, "/projects/{projectID}", InProject(Permission{Resource: Projects, Verb: Read})), capture); err != nil {
		t.Fatal(err)
	}
	if err := Register(r, op(http.MethodPost, "/projects/{projectID}/conversations", InProject(Permission{Resource: AgentConversations, Verb: Create})), okHandler); err != nil {
		t.Fatal(err)
	}
	rig.h = mustBuild(t, r, zap.NewNop())
	return rig
}

// as sends method path as sub (a session) or with bearer (a token), with
// the Huddle-Organization header when header is not "".
func (rig *ctxRig) as(method, path, sub, bearer, header string) *httptest.ResponseRecorder {
	rig.project, rig.scope = "", db.Scope{}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, nil)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	} else {
		req.AddCookie(&http.Cookie{Name: SessionCookie, Value: sessionFor(sub)})
	}
	if header != "" {
		req.Header.Set(OrganizationHeader, header)
	}
	rig.h.ServeHTTP(rec, req)
	return rec
}

// get is a session GET that must reach the handler with project, in its
// organization's scope (the store's answer, never the request's).
func (rig *ctxRig) get(t *testing.T, path, sub, header, project, org string) {
	t.Helper()
	rec := rig.as(http.MethodGet, path, sub, "", header)
	want := db.Scope{Project: project, Organization: orgDomain(t, org)}
	if rec.Code != http.StatusOK || rig.project != project || rig.scope != want {
		t.Errorf("GET %s as %s (header %q) = %d %s, project %q scope %+v; want 200, %s, %+v", path, sub, header, rec.Code, rec.Body, rig.project, rig.scope, project, want)
	}
}

func (rig *ctxRig) mint(t *testing.T, project string) string {
	t.Helper()
	secret, _, err := db.MintProjectToken(context.Background(), rig.tokens, mustUUID(t, project), "t-"+project[:4], "", "u1", time.Time{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return secret
}

// TestSlugResolvesInTheTokensOrganization: a token's slug is its own
// project's organization's; a slug only another organization has is the
// refusal of a slug no project has, never a 409.
func TestSlugResolvesInTheTokensOrganization(t *testing.T) {
	t.Parallel()
	rig := newCtxRig(t, false)
	for project, want := range map[string]int{ctxWebA: http.StatusOK, ctxWebB: http.StatusOK} {
		if rec := rig.as(http.MethodPost, "/projects/web/conversations", "", rig.mint(t, project), ""); rec.Code != want {
			t.Errorf("token of %s: POST /projects/web/conversations = %d %s, want %d", project, rec.Code, rec.Body, want)
		}
	}
	b := rig.mint(t, ctxWebB)
	unknown := rig.as(http.MethodPost, "/projects/nosuch/conversations", "", b, "")
	rec := rig.as(http.MethodPost, "/projects/api/conversations", "", b, "")
	if rec.Code != http.StatusForbidden || rec.Body.String() != unknown.Body.String() {
		t.Errorf("B's token naming A's api = %d %s, want the unknown slug's %d %s", rec.Code, rec.Body, unknown.Code, unknown.Body)
	}
}

// TestNamedOrganizationBeatsTheTokens (review NIT 1): a request that
// names an organization resolves its slug there for a token too, before
// the token's own organization is consulted. So a token that sends its
// own organization works, and one that sends another resolves the slug
// to that organization's project, which the token cannot reach: a working
// call turns into a 403.
func TestNamedOrganizationBeatsTheTokens(t *testing.T) {
	t.Parallel()
	rig := newCtxRig(t, false)
	a, b := rig.mint(t, ctxWebA), rig.mint(t, ctxWebB)
	for _, c := range []struct {
		name, token, header string
		want                int
	}{
		{"A's token naming acme", a, "acme", http.StatusOK},
		{"A's token naming bravo", a, "bravo", http.StatusForbidden},
		{"B's token naming bravo", b, ctxOrgB, http.StatusOK},
		{"B's token naming acme", b, ctxOrgA, http.StatusForbidden},
	} {
		if rec := rig.as(http.MethodPost, "/projects/web/conversations", "", c.token, c.header); rec.Code != c.want {
			t.Errorf("%s: POST /projects/web/conversations = %d %s, want %d", c.name, rec.Code, rec.Body, c.want)
		}
	}
}

// TestSlugResolvesInTheOnlyOrganization: with one organization in the
// instance, every signed-in caller's slug is resolved there, even one who
// can reach several projects.
func TestSlugResolvesInTheOnlyOrganization(t *testing.T) {
	t.Parallel()
	rig := newCtxRig(t, true)
	rig.get(t, "/projects/web", ctxSubBoth, "", ctxWebA, ctxOrgA)
	rig.get(t, "/projects/web", ctxSubGlobal, "", ctxWebA, ctxOrgA)
	// One who can reach nothing is still resolved there, and then refused
	// for the project, not asked for an organization.
	if rec := rig.as(http.MethodGet, "/projects/web", ctxSubNone, "", ""); rec.Code != http.StatusForbidden {
		t.Errorf("GET /projects/web as an outsider in a one-organization instance = %d %s, want 403", rec.Code, rec.Body)
	}
}

// TestSlugResolvesInTheOnlyReachableOrganization: the same slug in two
// organizations resolves to each caller's own organization's project, and
// a caller who can reach more than one organization, or none, is asked to
// name it (400), never guessed for.
func TestSlugResolvesInTheOnlyReachableOrganization(t *testing.T) {
	t.Parallel()
	rig := newCtxRig(t, false)
	rig.get(t, "/projects/web", ctxSubA, "", ctxWebA, ctxOrgA)
	rig.get(t, "/projects/web", ctxSubB, "", ctxWebB, ctxOrgB)
	for _, sub := range []string{ctxSubBoth, ctxSubGlobal, ctxSubNone} {
		rec := rig.as(http.MethodGet, "/projects/web", sub, "", "")
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), OrganizationHeader) {
			t.Errorf("GET /projects/web as %s with no organization = %d %s, want 400 naming the header", sub, rec.Code, rec.Body)
		}
	}
	// Bound in an organization with no project, the caller reaches that
	// one: its slug is looked up there and found nowhere (403).
	if rec := rig.as(http.MethodGet, "/projects/web", ctxSubOrgC, "", ""); rec.Code != http.StatusForbidden {
		t.Errorf("GET /projects/web as charlie's manager = %d %s, want 403", rec.Code, rec.Body)
	}
	// An id needs no organization.
	rig.get(t, "/projects/"+ctxWebB, ctxSubBoth, "", ctxWebB, ctxOrgB)
}

// TestSlugResolvesInTheNamedOrganization: the header and the parameter
// each name the organization, by slug or id, through a chi route and a
// Huma operation alike; both naming one organization is fine, naming two is
// 400.
func TestSlugResolvesInTheNamedOrganization(t *testing.T) {
	t.Parallel()
	rig := newCtxRig(t, false)
	rig.get(t, "/projects/web", ctxSubGlobal, "bravo", ctxWebB, ctxOrgB)
	rig.get(t, "/projects/web", ctxSubGlobal, ctxOrgA, ctxWebA, ctxOrgA)
	rig.get(t, "/projects/web?organization=bravo", ctxSubGlobal, "", ctxWebB, ctxOrgB)
	rig.get(t, "/projects/web?organization="+ctxOrgB, ctxSubBoth, "", ctxWebB, ctxOrgB)
	rig.get(t, "/projects/web?organization="+ctxOrgA, ctxSubGlobal, "acme", ctxWebA, ctxOrgA)
	for _, c := range []struct{ path, header string }{
		{"/projects/web?organization=bravo", "acme"},
		{"/projects/web?organization=nosuch", "acme"},
		{"/projects/web?organization=nosuch", "other"},
		{"/projects/" + ctxWebA + "?organization=bravo", "acme"},
	} {
		if rec := rig.as(http.MethodGet, c.path, ctxSubGlobal, "", c.header); rec.Code != http.StatusBadRequest {
			t.Errorf("GET %s with header %s = %d %s, want 400", c.path, c.header, rec.Code, rec.Body)
		}
	}
	if rec := rig.as(http.MethodPost, "/projects/web/conversations", ctxSubGlobal, "", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("Huma POST with no organization = %d %s, want 400", rec.Code, rec.Body)
	}
	for _, path := range []string{"/projects/web/conversations", "/projects/web/conversations?organization=bravo"} {
		header := "bravo"
		if strings.Contains(path, "?") {
			header = ""
		}
		if rec := rig.as(http.MethodPost, path, ctxSubGlobal, "", header); rec.Code != http.StatusOK {
			t.Errorf("Huma POST %s naming bravo = %d %s, want 200", path, rec.Code, rec.Body)
		}
	}
}

// TestNamedOrganizationLeaksNothing: naming an organization the caller
// cannot reach answers exactly as naming one that does not exist, by slug
// or id; and a project named by id outside the named organization is not
// found (403 without the permission, 404 with it, no handler run).
func TestNamedOrganizationLeaksNothing(t *testing.T) {
	t.Parallel()
	rig := newCtxRig(t, false)
	unknown := rig.as(http.MethodGet, "/projects/web", ctxSubA, "", "nosuch")
	for _, header := range []string{"bravo", ctxOrgB, "c0000000-0000-4000-8000-0000000000cc"} {
		rec := rig.as(http.MethodGet, "/projects/web", ctxSubA, "", header)
		if rec.Code != http.StatusForbidden || rec.Body.String() != unknown.Body.String() {
			t.Errorf("A's reader naming %s = %d %s, want the unknown organization's %d %s", header, rec.Code, rec.Body, unknown.Code, unknown.Body)
		}
	}
	unknownID := rig.as(http.MethodGet, "/projects/c1000000-0000-4000-8000-0000000000cc", ctxSubB, "", "")
	rec := rig.as(http.MethodGet, "/projects/"+ctxWebB, ctxSubB, "", "acme")
	if rec.Code != http.StatusForbidden || rec.Body.String() != unknownID.Body.String() || rig.project != "" {
		t.Errorf("B's web by id naming acme = %d %s, want the unknown id's %d %s", rec.Code, rec.Body, unknownID.Code, unknownID.Body)
	}
	rec = rig.as(http.MethodGet, "/projects/"+ctxWebB, ctxSubGlobal, "", "acme")
	if rec.Code != http.StatusForbidden || rig.project != "" {
		t.Errorf("B's web by id naming acme as a caller reaching both = %d %s (handler saw %q), want 403 and no handler", rec.Code, rec.Body, rig.project)
	}
	rig.get(t, "/projects/"+ctxWebB, ctxSubB, "bravo", ctxWebB, ctxOrgB)
	if rec := rig.as(http.MethodPost, "/projects/"+ctxWebB+"/conversations", "", rig.mint(t, ctxWebB), "acme"); rec.Code != http.StatusForbidden {
		t.Errorf("B's token naming its project by id under acme = %d %s, want 403", rec.Code, rec.Body)
	}
}

// TestAnotherTenantsSlugChangesNothing: B creating a project with the slug
// A's "api" has does not change what "api" names for A's callers (an
// Organization Manager of A, and A's token, refused before and after
// alike because api is not its project), or for a caller naming acme.
func TestAnotherTenantsSlugChangesNothing(t *testing.T) {
	t.Parallel()
	rig := newCtxRig(t, false)
	a := rig.mint(t, ctxWebA)
	before := rig.as(http.MethodPost, "/projects/api/conversations", "", a, "")
	rig.get(t, "/projects/api", ctxSubOrgA, "", ctxAPIA, ctxOrgA)
	rig.store.addProject(t, ctxOrgB, "b2000000-0000-4000-8000-0000000000bb", "api")
	rig.get(t, "/projects/api", ctxSubOrgA, "", ctxAPIA, ctxOrgA)
	rig.get(t, "/projects/api", ctxSubGlobal, "acme", ctxAPIA, ctxOrgA)
	rig.get(t, "/projects/api", ctxSubGlobal, "bravo", "b2000000-0000-4000-8000-0000000000bb", ctxOrgB)
	after := rig.as(http.MethodPost, "/projects/api/conversations", "", a, "")
	if after.Code != before.Code || after.Body.String() != before.Body.String() {
		t.Errorf("A's token on api: %d %s before B's api, %d %s after", before.Code, before.Body, after.Code, after.Body)
	}
}

// TestOrganizationContextStoreFailure: a store failure while settling the
// organization context is 503, as everywhere else in the guard.
func TestOrganizationContextStoreFailure(t *testing.T) {
	t.Parallel()
	rig := newCtxRig(t, false)
	rig.store.fail = true
	for _, header := range []string{"", "bravo"} {
		if rec := rig.as(http.MethodGet, "/projects/web", ctxSubA, "", header); rec.Code != http.StatusServiceUnavailable {
			t.Errorf("GET /projects/web (header %q) with the store down = %d %s, want 503", header, rec.Code, rec.Body)
		}
	}
	rig.store.fail, rig.store.failListOrgs = false, true
	if rec := rig.as(http.MethodGet, "/projects/web", ctxSubA, "", ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("GET /projects/web with the organization list down = %d %s, want 503", rec.Code, rec.Body)
	}
	// An authorizer that cannot decide which organizations the caller
	// reaches is a failure (503), not an organization out of reach (review
	// NIT 3): ctxSubA reaches A through a project, so the organization
	// check failing alone, or the project check failing alone, must each
	// fail the request.
	rig.store.failListOrgs = false
	for name, fail := range map[string]*failingAuthorizer{
		"every check":            {all: true},
		"the organization check": {org: true},
		"the project check":      {project: true},
	} {
		rig.authz.all, rig.authz.org, rig.authz.project = fail.all, fail.org, fail.project
		if rec := rig.as(http.MethodGet, "/projects/web", ctxSubA, "", ""); rec.Code != http.StatusServiceUnavailable {
			t.Errorf("GET /projects/web with %s failing = %d %s, want 503", name, rec.Code, rec.Body)
		}
	}
}
