package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
)

// The organization provider routes' authorization (IMM-2242), over the real
// role definitions on the in-memory enforcer and an in-memory organization
// store, so no database is needed. A refusal never reaches a handler, and
// an allowed request reaches a stub that records the organization the
// handler resolves. The handlers over Postgres are in
// providers_orgroutes_db_test.go.

const (
	pmSubManagerA = "500000000000000000001" // Provider Manager in A
	pmSubManagerB = "500000000000000000002" // Provider Manager in B
	pmSubOrgMgrA  = "500000000000000000003" // Organization Manager in A: Providers: Read only
	pmSubOwnerA   = "500000000000000000004" // Organization Owner in A
	pmSubAdminA   = "500000000000000000005" // Organization Admin in A: no Providers permission
	pmSubNobody   = "500000000000000000006" // bound only in an unrelated project
)

type pmRig struct {
	h     http.Handler
	store *memOrgs
	// seen is the organization each allowed request's handler resolved.
	seen []string
}

func newPMRig(t *testing.T) *pmRig {
	t.Helper()
	e, err := db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	store := newMemOrgs()
	store.addOrg(t, rigOrgA, "acme")
	store.addOrg(t, rigOrgB, "bravo")
	store.addProject(t, rigOrgA, rigProjA, "web")
	a, b := orgDomain(t, rigOrgA), orgDomain(t, rigOrgB)
	for _, g := range [][3]string{
		{pmSubManagerA, db.ProviderManagerRole, a},
		{pmSubManagerB, db.ProviderManagerRole, b},
		{pmSubOrgMgrA, db.OrganizationManagerRole, a},
		{pmSubOwnerA, db.OrganizationOwnerRole, a},
		{pmSubAdminA, db.OrganizationAdminRole, a},
		{pmSubNobody, "Contributor", "c1000000-0000-4000-8000-0000000000c1"},
	} {
		if _, err := e.AddGroupingPolicy(g[0], g[1], g[2]); err != nil {
			t.Fatal(err)
		}
	}
	sessions := newMemStore()
	for _, sub := range []string{pmSubManagerA, pmSubManagerB, pmSubOrgMgrA, pmSubOwnerA, pmSubAdminA, pmSubNobody} {
		sessions.data[sessionFor(sub)] = map[string]string{sessionSub: sub, sessionName: "n", sessionEmail: "e@example.com", sessionAvatar: ""}
	}
	authz := CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}
	rig := &pmRig{store: store}
	r := NewRouter("t", "0").WithAuth(sessions, authz).WithProjectOrganizations(store).WithOrganizationSlugs(store)
	in := func(v Verb) Permission { return InOrganization(Permission{Resource: Providers, Verb: v}) }
	stub := func(ctx context.Context, i *OrganizationProvidersRef) (*okOutput, error) {
		org, err := routeOrganization(ctx, i.OrgID)
		if err != nil {
			return nil, err
		}
		rig.seen = append(rig.seen, uuidString(org))
		return okHandler(ctx, nil)
	}
	stubOne := func(ctx context.Context, i *OrganizationProviderRef) (*okOutput, error) {
		return stub(ctx, &OrganizationProvidersRef{OrgID: i.OrgID})
	}
	stubCreate := func(ctx context.Context, i *OrgCreateProviderInput) (*okOutput, error) {
		return stub(ctx, &OrganizationProvidersRef{OrgID: i.OrgID})
	}
	stubPatch := func(ctx context.Context, i *OrgPatchProviderInput) (*okOutput, error) {
		return stub(ctx, &OrganizationProvidersRef{OrgID: i.OrgID})
	}
	for _, err := range []error{
		Register(r, op(http.MethodGet, OrganizationProvidersPath, in(Read)), stub),
		Register(r, op(http.MethodGet, OrganizationProviderModelsPath, in(Read)), stubOne),
		Register(r, op(http.MethodPost, OrganizationProvidersPath, in(Create)), stubCreate),
		Register(r, op(http.MethodPatch, OrganizationProviderPath, in(Patch)), stubPatch),
		Register(r, op(http.MethodDelete, OrganizationProviderPath, in(Delete)), stubOne),
		Register(r, op(http.MethodGet, OrganizationsPath, Authenticated), NewOrganizationAPI(store, authz, authz, nil).List),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	rig.h = mustBuild(t, r, zap.NewNop())
	return rig
}

func (rig *pmRig) do(as, method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: sessionFor(as)})
	rig.h.ServeHTTP(rec, req)
	return rec
}

// TestOrganizationProviderRoutePermissions: each of the five routes as each
// kind of caller, in the organization it is bound in and in another. A
// Provider Manager and an Owner hold all four verbs in their own
// organization and nothing in another; an Organization Manager, and so an
// Organization Admin, reads only.
func TestOrganizationProviderRoutePermissions(t *testing.T) {
	t.Parallel()
	rig := newPMRig(t)
	const id = "11111111-1111-4111-8111-111111111111"
	type call struct{ method, suffix, body string }
	reads := []call{{http.MethodGet, "/providers", ""}, {http.MethodGet, "/providers/" + id + "/models", ""}}
	writes := []call{
		{http.MethodPost, "/providers", `{"name":"p","kind":"deepseek"}`},
		{http.MethodPatch, "/providers/" + id, `{"name":"q"}`},
		{http.MethodDelete, "/providers/" + id, ""},
	}
	check := func(as, org string, calls []call, want int) {
		t.Helper()
		for _, c := range calls {
			path := orgPath(org) + c.suffix
			if rec := rig.do(as, c.method, path, c.body); rec.Code != want {
				t.Errorf("%s %s %s = %d %s, want %d", as, c.method, path, rec.Code, rec.Body, want)
			}
		}
	}
	for _, as := range []string{pmSubManagerA, pmSubOwnerA} {
		check(as, rigOrgA, reads, http.StatusOK)
		check(as, rigOrgA, writes, http.StatusOK)
		check(as, "acme", writes, http.StatusOK) // by slug
		check(as, rigOrgB, reads, http.StatusForbidden)
		check(as, rigOrgB, writes, http.StatusForbidden)
		check(as, "bravo", writes, http.StatusForbidden)
	}
	check(pmSubManagerB, rigOrgA, reads, http.StatusForbidden)
	check(pmSubManagerB, rigOrgA, writes, http.StatusForbidden)
	check(pmSubManagerB, rigOrgB, writes, http.StatusOK)
	check(pmSubOrgMgrA, rigOrgA, reads, http.StatusOK)
	check(pmSubOrgMgrA, rigOrgA, writes, http.StatusForbidden)
	check(pmSubOrgMgrA, rigOrgB, reads, http.StatusForbidden)
	// Organization Admin inherits Organization Manager, so it reads too.
	check(pmSubAdminA, rigOrgA, reads, http.StatusOK)
	check(pmSubAdminA, rigOrgA, writes, http.StatusForbidden)
	check(pmSubNobody, rigOrgA, reads, http.StatusForbidden)
	check(pmSubNobody, rigOrgA, writes, http.StatusForbidden)

	// Every allowed handler resolved the organization its path named, never
	// another: A for acme's routes and B for bravo's.
	for _, got := range rig.seen {
		if got != rigOrgA && got != rigOrgB {
			t.Errorf("a handler resolved organization %s, want A or B", got)
		}
	}
	if len(rig.seen) == 0 {
		t.Fatal("no allowed request reached a handler")
	}
}

// TestRouteOrganizationIsTheGuardsOrganization: the handler's organization
// must be the one the guard authorized in, so a path the guard resolved to
// one organization can never act in another; a value that is not an id is
// no organization.
func TestRouteOrganizationIsTheGuardsOrganization(t *testing.T) {
	t.Parallel()
	status := func(err error) int {
		var se huma.StatusError
		if errors.As(err, &se) {
			return se.GetStatus()
		}
		return 0
	}
	ctx := noteAuthScope(context.Background(), db.Scope{Organization: orgDomain(t, rigOrgB)})
	if _, err := routeOrganization(ctx, rigOrgA); status(err) != http.StatusNotFound {
		t.Errorf("acme under bravo's scope = %v, want 404", err)
	}
	if id, err := routeOrganization(ctx, rigOrgB); err != nil || uuidString(id) != rigOrgB {
		t.Errorf("bravo under bravo's scope = %v, %v", id, err)
	}
	if _, err := routeOrganization(context.Background(), "acme"); status(err) != http.StatusNotFound {
		t.Errorf("a slug the guard did not resolve = %v, want 404", err)
	}
	// No scope at all (the guard did not authorize in an organization):
	// even a valid id acts in none.
	if _, err := routeOrganization(context.Background(), rigOrgA); status(err) != http.StatusNotFound {
		t.Errorf("a valid id with no guard scope = %v, want 404", err)
	}
}

// TestProviderManagerSeesItsOrganization (design 2.2): GET /orgs lists an
// organization for a caller holding Providers: Read in it, and only that
// one; a caller bound only in an unrelated project sees none.
func TestProviderManagerSeesItsOrganization(t *testing.T) {
	t.Parallel()
	rig := newPMRig(t)
	for sub, want := range map[string][]string{
		pmSubManagerA: {"acme"},
		pmSubManagerB: {"bravo"},
		pmSubOwnerA:   {"acme"},
		pmSubNobody:   {},
	} {
		rec := rig.do(sub, http.MethodGet, OrganizationsPath, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /orgs as %s = %d %s", sub, rec.Code, rec.Body)
		}
		var out ListOrganizationsOutput
		if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
			t.Fatal(err)
		}
		got := []string{}
		for _, o := range out.Body.Organizations {
			got = append(got, o.Slug)
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("GET /orgs as %s = %v, want %v", sub, got, want)
		}
	}
}

// TestCheckProvidersReadIsInTheProjectsOrganization (design 2.5): writing a
// project's allowed_providers needs Providers: Read in the project's
// organization, not globally, so a Provider Manager of A may choose the
// providers of A's projects and not B's, and a caller with the grant
// nowhere is refused.
func TestCheckProvidersReadIsInTheProjectsOrganization(t *testing.T) {
	t.Parallel()
	e, err := db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.AddGroupingPolicy(pmSubManagerA, db.ProviderManagerRole, orgDomain(t, rigOrgA)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.AddGroupingPolicy(pmSubNobody, "Contributor", "c1000000-0000-4000-8000-0000000000c1"); err != nil {
		t.Fatal(err)
	}
	p := NewProjectAPI(nil, CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}, nil, nil)
	status := func(err error) int {
		var se huma.StatusError
		if errors.As(err, &se) {
			return se.GetStatus()
		}
		return 0
	}
	ctx := context.Background()
	for _, c := range []struct {
		sub, org string
		want     int
	}{
		{pmSubManagerA, orgDomain(t, rigOrgA), 0},
		{pmSubManagerA, orgDomain(t, rigOrgB), http.StatusForbidden},
		{pmSubManagerA, "", http.StatusForbidden},
		{pmSubNobody, orgDomain(t, rigOrgA), http.StatusForbidden},
	} {
		if got := status(p.checkProvidersRead(ctx, c.sub, c.org)); got != c.want {
			t.Errorf("checkProvidersRead(%s, %q) = %d, want %d", c.sub, c.org, got, c.want)
		}
	}
}
