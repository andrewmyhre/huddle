package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
)

// The bare-slug rule leaves personal organizations out of "the caller's only
// organization" and still finds a slug that is in the caller's own personal
// organization (IMM-2736, docs/organizations.md, Resolving a project slug).

const (
	perOrgP     = "d0000000-0000-4000-8000-0000000000dd" // perOwner's personal organization
	perWebP     = "d1000000-0000-4000-8000-0000000000dd"
	perGeneralP = "d2000000-0000-4000-8000-0000000000dd"
	perInfraP   = "d3000000-0000-4000-8000-0000000000dd"

	perOrgQ     = "e0000000-0000-4000-8000-0000000000ee" // perOnly's personal organization
	perWebQ     = "e1000000-0000-4000-8000-0000000000ee"
	perGeneralQ = "e2000000-0000-4000-8000-0000000000ee"

	perOrgV     = "f0000000-0000-4000-8000-0000000000ff" // perVictim's personal organization
	perGeneralV = "f2000000-0000-4000-8000-0000000000ff"

	perBOnly = "b3000000-0000-4000-8000-0000000000bb"

	perOwner   = "700000000000000000001" // Contributor in A's web, owns P
	perOnly    = "700000000000000000002" // owns Q and nothing else
	perOutside = "700000000000000000003" // Contributor in A's web, owns no personal organization
	perVictim  = "700000000000000000004" // Contributor in A's web, owns V, and bound by perOwner to P's projects
)

// newPersonalRig is newCtxRig's organizations plus personal organizations,
// each owned by its own user as in production (a personal organization's
// Owner binding is its owner's alone): P (perOwner; projects web, general,
// infra), Q (perOnly; web, general) and V (perVictim; general). With onlyA,
// B does not exist.
func newPersonalRig(t *testing.T, onlyA bool) *ctxRig {
	t.Helper()
	e, err := db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	store := newMemOrgs()
	store.addOrg(t, ctxOrgA, "acme")
	store.addProject(t, ctxOrgA, ctxWebA, "web")
	if !onlyA {
		store.addOrg(t, ctxOrgB, "bravo")
		store.addProject(t, ctxOrgB, ctxWebB, "web")
		store.addProject(t, ctxOrgB, perBOnly, "bonly")
	}
	personal := func(org, slug, owner string) {
		store.addOrg(t, org, slug)
		u := mustUUID(t, org)
		o := store.orgs[u]
		o.PersonalOwner = pgtype.Text{String: owner, Valid: true}
		store.orgs[u] = o
	}
	personal(perOrgP, "u-aaaaaaaaaaaa", perOwner)
	store.addProject(t, perOrgP, perWebP, "web")
	store.addProject(t, perOrgP, perGeneralP, "general")
	store.addProject(t, perOrgP, perInfraP, "infra")
	personal(perOrgQ, "u-bbbbbbbbbbbb", perOnly)
	store.addProject(t, perOrgQ, perWebQ, "web")
	store.addProject(t, perOrgQ, perGeneralQ, "general")
	personal(perOrgV, "u-cccccccccccc", perVictim)
	store.addProject(t, perOrgV, perGeneralV, "general")
	for _, g := range [][3]string{
		{perOwner, "Contributor", ctxWebA},
		{perOwner, db.OrganizationOwnerRole, orgDomain(t, perOrgP)},
		{perOnly, db.OrganizationOwnerRole, orgDomain(t, perOrgQ)},
		{perOutside, "Contributor", ctxWebA},
		{perVictim, "Contributor", ctxWebA},
		{perVictim, db.OrganizationOwnerRole, orgDomain(t, perOrgV)},
		// The attack: perOwner binds perVictim to projects of P without
		// perVictim's consent.
		{perVictim, "Contributor", perInfraP},
		{perVictim, "Contributor", perGeneralP},
		{ctxSubGlobal, db.OrganizationManagerRole, orgDomain(t, ctxOrgA)},
		{ctxSubGlobal, db.OrganizationManagerRole, orgDomain(t, ctxOrgB)},
	} {
		if _, err := e.AddGroupingPolicy(g[0], g[1], g[2]); err != nil {
			t.Fatal(err)
		}
	}
	sessions := newMemStore()
	for _, sub := range []string{perOwner, perOnly, perOutside, perVictim, ctxSubGlobal} {
		sessions.data[sessionFor(sub)] = map[string]string{sessionSub: sub, sessionName: "n", sessionEmail: "e@example.com", sessionAvatar: ""}
	}
	rig := &ctxRig{store: store, tokens: newMemTokens(), authz: &failingAuthorizer{Authorizer: CasbinAuthorizer{Enforcer: e}}}
	r := NewRouter("t", "0").WithAuth(sessions, rig.authz).WithTokens(rig.tokens, roleTable{}).WithProjectSlugs(store).WithProjectOrganizations(store).WithOrganizationSlugs(store)
	capture := http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		rig.project = chi.URLParam(req, ProjectIDParam)
		rig.scope, _ = AuthScopeFromContext(req.Context())
	})
	if err := RegisterHandler(r, op(http.MethodGet, "/projects/{projectID}", InProject(Permission{Resource: Projects, Verb: Read})), capture); err != nil {
		t.Fatal(err)
	}
	rig.h = mustBuild(t, r, zap.NewNop())
	return rig
}

// TestBareSlugIgnoresPersonalOrganizations: a user in a shared organization
// and in their own personal one with a project of the same slug resolves the
// bare slug in the shared one, with and without a second shared organization
// (where the personal one used to make it a 400), and a slug only their
// personal organization has finds it there.
func TestBareSlugIgnoresPersonalOrganizations(t *testing.T) {
	t.Parallel()
	for _, onlyA := range []bool{true, false} {
		rig := newPersonalRig(t, onlyA)
		rig.get(t, "/projects/web", perOwner, "", ctxWebA, ctxOrgA)
		rig.get(t, "/projects/general", perOwner, "", perGeneralP, perOrgP)
		rig.get(t, "/projects/web", perOwner, "u-aaaaaaaaaaaa", perWebP, perOrgP)
		// Someone who owns no personal organization cannot find another's
		// project by a bare slug.
		if rec := rig.as(http.MethodGet, "/projects/general", perOutside, "", ""); rec.Code != http.StatusForbidden {
			t.Errorf("onlyA=%v: GET /projects/general as an outsider = %d %s, want 403", onlyA, rec.Code, rec.Body)
		}
	}
}

// TestBareSlugPersonalOnlyUser: a user whose only organization is their own
// personal one, on an instance with shared organizations they cannot reach,
// resolves a bare slug in it instead of getting the 400.
func TestBareSlugPersonalOnlyUser(t *testing.T) {
	t.Parallel()
	rig := newPersonalRig(t, false)
	rig.get(t, "/projects/general", perOnly, "", perGeneralQ, perOrgQ)
	rig.get(t, "/projects/web", perOnly, "", perWebQ, perOrgQ)
}

// TestBareSlugSingleUnreachableSharedOrganization: with exactly one shared
// organization the caller cannot reach, a slug that organization also has
// resolves in the caller's own personal organization, not to a 403 from a
// project they cannot see.
func TestBareSlugSingleUnreachableSharedOrganization(t *testing.T) {
	t.Parallel()
	rig := newPersonalRig(t, true)
	rig.get(t, "/projects/web", perOnly, "", perWebQ, perOrgQ)
	// A slug nobody has is the 403 it always was with one shared organization,
	// not a 400 asking for an organization.
	if rec := rig.as(http.MethodGet, "/projects/nothere", perOnly, "", ""); rec.Code != http.StatusForbidden {
		t.Errorf("GET /projects/nothere as a personal-only user = %d %s, want 403", rec.Code, rec.Body)
	}
	// A caller who can reach it still gets the shared organization first.
	rig.get(t, "/projects/web", perOwner, "", ctxWebA, ctxOrgA)
}

// TestBareSlugStillAsksWhenSharedOrganizationsAreAmbiguous: two shared
// organizations the caller reaches, and no personal one, is still the 400
// that names the header, also for a slug only one shared organization has.
func TestBareSlugStillAsksWhenSharedOrganizationsAreAmbiguous(t *testing.T) {
	t.Parallel()
	rig := newPersonalRig(t, false)
	for _, slug := range []string{"web", "bonly"} {
		rec := rig.as(http.MethodGet, "/projects/"+slug, ctxSubGlobal, "", "")
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), OrganizationHeader) {
			t.Errorf("GET /projects/%s reaching two shared organizations = %d %s, want 400 naming the header", slug, rec.Code, rec.Body)
		}
	}
}

// TestBareSlugNeverResolvesIntoAnotherUsersPersonalOrganization: another
// user's personal organization can bind anyone to one of its projects, so a
// bound caller's bare slug must not resolve there, and must not make the
// caller's own "general" ambiguous.
func TestBareSlugNeverResolvesIntoAnotherUsersPersonalOrganization(t *testing.T) {
	t.Parallel()
	for _, onlyA := range []bool{true, false} {
		rig := newPersonalRig(t, onlyA)
		// "infra" exists only in P, where perVictim holds a project binding.
		if rec := rig.as(http.MethodGet, "/projects/infra", perVictim, "", ""); rec.Code == http.StatusOK || rig.project != "" {
			t.Errorf("onlyA=%v: bare infra as a bound victim = %d %s, project %q; want it not to resolve into P", onlyA, rec.Code, rec.Body, rig.project)
		}
		// "general" is in P (bound), and in the victim's own V: V wins, unambiguously.
		rig.get(t, "/projects/general", perVictim, "", perGeneralV, perOrgV)
		// By id or with the header the binding still works.
		rig.get(t, "/projects/"+perInfraP, perVictim, "", perInfraP, perOrgP)
	}
}

// TestBareSlugPersonalLookupFailure: a store failure while looking in the
// caller's personal organization is a 503, never a 403 that hides it.
func TestBareSlugPersonalLookupFailure(t *testing.T) {
	t.Parallel()
	rig := newPersonalRig(t, true)
	rig.store.failSlugsIn = mustUUID(t, perOrgP)
	if rec := rig.as(http.MethodGet, "/projects/general", perOwner, "", ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("GET /projects/general with the slug store down = %d %s, want 503", rec.Code, rec.Body)
	}
}
