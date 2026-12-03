package server

import (
	"context"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// These tests cover how the guard resolves an organization or install token
// to what it may reach (IMM-2838, epic IMM-2836), over the real router, the
// real role definitions in a memory enforcer, and tokens minted through
// db.MintTokenWith into an in-memory store. No Postgres. Two organizations
// hold three projects; each boundary is tested positively (the token reaches
// what it should) and negatively (the same token is refused the neighbour).

const (
	scopeOrgA  = "a0000000-0000-4000-8000-0000000000a0"
	scopeOrgB  = "b0000000-0000-4000-8000-0000000000b0"
	scopeA1    = "a1000000-0000-4000-8000-0000000000a1"
	scopeA2    = "a2000000-0000-4000-8000-0000000000a2"
	scopeB1    = "b1000000-0000-4000-8000-0000000000b1"
	scopeNone  = "c0000000-0000-4000-8000-0000000000c0"
	scopeGhost = "ee000000-0000-4000-8000-0000000000ee"
)

// scopeProbe is a route the tests ask of every token.
type scopeProbe struct {
	name, method, path string
	perm               Permission
}

func orgPerm(r Resource, v Verb) Permission {
	return InOrganization(Permission{Resource: r, Verb: v})
}
func globPerm(r Resource, v Verb) Permission { return Permission{Resource: r, Verb: v} }

// orgProbes are organization-scoped routes, {orgID} filled per request.
var orgProbes = []scopeProbe{
	{"org-read", http.MethodGet, "/api/v1/orgs/{orgID}/probe/org-read", orgPerm(Organizations, Read)},
	{"org-patch", http.MethodPatch, "/api/v1/orgs/{orgID}/probe/org-patch", orgPerm(Organizations, Patch)},
	{"org-projects-read", http.MethodGet, "/api/v1/orgs/{orgID}/probe/org-projects-read", orgPerm(Projects, Read)},
	{"org-projects-create", http.MethodPost, "/api/v1/orgs/{orgID}/probe/org-projects-create", orgPerm(Projects, Create)},
}

// globalProbes are routes checked in the global domain: the six operator
// reads an install token may hold, and global routes it may never hold.
var globalProbes = []scopeProbe{
	{"g-organizations-read", http.MethodGet, "/api/v1/probe/g-organizations-read", globPerm(Organizations, Read)},
	{"g-activity-counts-read", http.MethodGet, "/api/v1/probe/g-activity-counts-read", globPerm(ActivityCounts, Read)},
	{"g-users-read", http.MethodGet, "/api/v1/probe/g-users-read", globPerm(Users, Read)},
	{"g-install-providers-read", http.MethodGet, "/api/v1/probe/g-install-providers-read", globPerm(InstallProviders, Read)},
	{"g-install-mcp-read", http.MethodGet, "/api/v1/probe/g-install-mcp-read", globPerm(InstallMCPServers, Read)},
	{"g-harness-images-read", http.MethodGet, "/api/v1/probe/g-harness-images-read", globPerm(HarnessImages, Read)},
	{"g-users-delete", http.MethodDelete, "/api/v1/probe/g-users-delete", globPerm(Users, Delete)},
	{"g-providers-read", http.MethodGet, "/api/v1/probe/g-providers-read", globPerm(Providers, Read)},
}

// installReads are the six operator reads, as a set a token holds.
var installReads = []string{
	"Organizations: Read", "ActivityCounts: Read", "Users: Read",
	"InstallProviders: Read", "InstallMCPServers: Read", "HarnessImages: Read",
}

var installReadProbes = []string{
	"g-organizations-read", "g-activity-counts-read", "g-users-read",
	"g-install-providers-read", "g-install-mcp-read", "g-harness-images-read",
}

const (
	probeMe       = "/api/v1/probe/me"
	scopeCreator  = "creator-sub"
	scopeBlockSub = "blocked-sub"
)

// setBlocked is a BlockedChecker over a fixed set.
type setBlocked map[string]bool

func (b setBlocked) IsBlocked(sub string) bool { return b[sub] }

// scopeSlugStore is ProjectSlugs over "organization id/slug" -> project id.
type scopeSlugStore map[string]string

func (s scopeSlugStore) GetProjectIDBySlug(_ context.Context, a sqlc.GetProjectIDBySlugParams) (pgtype.UUID, error) {
	id, ok := s[uuidString(a.OrganizationID)+"/"+a.Slug]
	if !ok {
		return pgtype.UUID{}, pgx.ErrNoRows
	}
	var u pgtype.UUID
	return u, u.Scan(id)
}

type scopeRig struct {
	h       http.Handler
	tokens  *memTokens
	orgs    *projectOrgs
	blocked setBlocked
}

type scopeRigOpts struct {
	noOrgStore bool
	orgsFail   bool
}

func newScopeRig(t *testing.T, o scopeRigOpts) *scopeRig {
	t.Helper()
	e, err := db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	authz := CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}
	rig := &scopeRig{
		tokens:  newMemTokens(),
		orgs:    &projectOrgs{orgOf: map[string]string{scopeA1: scopeOrgA, scopeA2: scopeOrgA, scopeB1: scopeOrgB}, fail: o.orgsFail},
		blocked: setBlocked{scopeBlockSub: true},
	}
	slugs := scopeSlugStore{scopeOrgA + "/shared": scopeA1, scopeOrgB + "/shared": scopeB1, scopeOrgA + "/only-a": scopeA2}
	r := NewRouter("t", "0").WithAuth(newMemStore(), authz).WithTokens(rig.tokens, authz).
		WithProjectSlugs(slugs).WithBlocked(rig.blocked).WithLog(zap.NewNop())
	if !o.noOrgStore {
		r = r.WithProjectOrganizations(rig.orgs)
	}
	for _, p := range probes {
		if err := Register(r, op(p.method, "/api/v1/projects/{projectID}/probe/"+p.name, p.perm), probe); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range orgProbes {
		if err := Register(r, op(p.method, p.path, p.perm), orgProbe); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range globalProbes {
		if err := Register(r, op(p.method, p.path, p.perm), okHandler); err != nil {
			t.Fatal(err)
		}
	}
	if err := Register(r, op(http.MethodGet, probeMe, Authenticated), okHandler); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{ProjectsPath, OrganizationsPath, ActivityPath} {
		if err := Register(r, op(http.MethodGet, path, Authenticated), okHandler); err != nil {
			t.Fatal(err)
		}
	}
	rig.h = mustBuild(t, r, zap.NewNop())
	return rig
}

type orgProbeIn struct {
	OrgID string `path:"orgID"`
}

func orgProbe(_ context.Context, _ *orgProbeIn) (*probeOut, error) { return &probeOut{}, nil }

func (rig *scopeRig) mintOrg(t *testing.T, org, name, role string, perms []string, by string) string {
	t.Helper()
	secret, _, err := db.MintTokenWith(t.Context(), rig.tokens, db.OrganizationTokenTarget(mustUUID(t, org)), name, role, perms, by, time.Time{}, time.Now())
	if err != nil {
		t.Fatalf("mint organization token %s: %v", name, err)
	}
	return secret
}

func (rig *scopeRig) mintInstall(t *testing.T, name string, perms []string, by string) string {
	t.Helper()
	now := time.Now()
	secret, _, err := db.MintTokenWith(t.Context(), rig.tokens, db.InstallTokenTarget(), name, "", perms, by, now.Add(time.Hour), now)
	if err != nil {
		t.Fatalf("mint install token %s: %v", name, err)
	}
	return secret
}

func (rig *scopeRig) mintProject(t *testing.T, project, name, role string) string {
	t.Helper()
	secret, _, err := db.MintTokenWith(t.Context(), rig.tokens, db.ProjectTokenTarget(mustUUID(t, project)), name, role, nil, scopeCreator, time.Time{}, time.Now())
	if err != nil {
		t.Fatalf("mint project token %s: %v", name, err)
	}
	return secret
}

// get sends a request with the token and returns the recorder's code and body.
func (rig *scopeRig) get(secret, method, path string, hdr ...string) (int, string) {
	rec := serveJSON(rig.h, method, path, "", func(r *http.Request) {
		r.Header.Set("Authorization", "Bearer "+secret)
		for i := 0; i+1 < len(hdr); i += 2 {
			r.Header.Set(hdr[i], hdr[i+1])
		}
	})
	return rec.Code, rec.Body.String()
}

func scopeOrgPath(p scopeProbe, org string) string { return strings.Replace(p.path, "{orgID}", org, 1) }

// reachProjects is the project probes the token reaches in project.
func (rig *scopeRig) reachProjects(secret, project string, hdr ...string) []string {
	var out []string
	for _, p := range probes {
		if code, _ := rig.get(secret, p.method, probePath(p.name, project), hdr...); code == http.StatusOK {
			out = append(out, p.name)
		}
	}
	return out
}

// reachOrg is the organization probes the token reaches in org.
func (rig *scopeRig) reachOrg(secret, org string) []string {
	var out []string
	for _, p := range orgProbes {
		if code, _ := rig.get(secret, p.method, scopeOrgPath(p, org)); code == http.StatusOK {
			out = append(out, p.name)
		}
	}
	return out
}

// reachGlobal is the global probes the token reaches.
func (rig *scopeRig) reachGlobal(secret string) []string {
	var out []string
	for _, p := range globalProbes {
		if code, _ := rig.get(secret, p.method, p.path); code == http.StatusOK {
			out = append(out, p.name)
		}
	}
	return out
}

func sorted(s []string) []string {
	out := append([]string(nil), s...)
	sort.Strings(out)
	return out
}

func wantSet(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !reflect.DeepEqual(sorted(got), sorted(want)) {
		t.Errorf("%s reaches %v, want %v", what, sorted(got), sorted(want))
	}
}

var agentClientProbes = []string{"conv-create", "conv-read", "msg-create", "msg-read", "req-read", "req-patch"}

// An organization token passes in its organization's projects and refuses
// every project of another organization; the same preset as a project token
// reaches the same routes.
func TestOrganizationTokenReachesItsOrganizationsProjects(t *testing.T) {
	t.Parallel()
	rig := newScopeRig(t, scopeRigOpts{})
	tok := rig.mintOrg(t, scopeOrgA, "ci", db.AgentClientRole, nil, scopeCreator)
	for _, project := range []string{scopeA1, scopeA2} {
		wantSet(t, "org A token in "+project, rig.reachProjects(tok, project), agentClientProbes)
	}
	wantSet(t, "org A token in org B's project", rig.reachProjects(tok, scopeB1), nil)
	wantSet(t, "org B token in org A's project", rig.reachProjects(rig.mintOrg(t, scopeOrgB, "ci", db.AgentClientRole, nil, scopeCreator), scopeA1), nil)
	// The control: a project token of A1 is the same preset and reaches A1
	// only, so the organization token is the wider one by exactly its scope.
	pt := rig.mintProject(t, scopeA1, "pt", db.AgentClientRole)
	wantSet(t, "project token in its project", rig.reachProjects(pt, scopeA1), agentClientProbes)
	wantSet(t, "project token in a sibling project", rig.reachProjects(pt, scopeA2), nil)
}

// The organization's own domain: a token holding a permission there passes
// in its organization and not in the neighbour; a preset (which holds no
// Organizations permission) passes nowhere; no organization token passes a
// global route.
func TestOrganizationTokenReachesItsOwnDomainOnly(t *testing.T) {
	t.Parallel()
	rig := newScopeRig(t, scopeRigOpts{})
	custom := rig.mintOrg(t, scopeOrgA, "maker", "", []string{"Projects: Read", "Projects: Create"}, scopeCreator)
	wantSet(t, "org A custom token in org A", rig.reachOrg(custom, scopeOrgA), []string{"org-projects-read", "org-projects-create"})
	wantSet(t, "org A custom token in org B", rig.reachOrg(custom, scopeOrgB), nil)
	wantSet(t, "org A custom token in a missing organization", rig.reachOrg(custom, scopeGhost), nil)
	// A path naming no organization is checked in the global domain.
	wantSet(t, "org A custom token on an organization path naming nothing", rig.reachOrg(custom, "no-such-org"), nil)
	wantSet(t, "org A custom token on global routes", rig.reachGlobal(custom), nil)

	preset := rig.mintOrg(t, scopeOrgA, "preset", db.ProjectAgentClientRole, nil, scopeCreator)
	wantSet(t, "org A preset in org A", rig.reachOrg(preset, scopeOrgA), nil)
	wantSet(t, "org A preset on global routes", rig.reachGlobal(preset), nil)
}

// A token that holds the Projects: Create permission is not made one by a
// preset: only a Custom organization token holds it (decision 3).
func TestNoPresetOrganizationTokenCreatesProjects(t *testing.T) {
	t.Parallel()
	rig := newScopeRig(t, scopeRigOpts{})
	for _, role := range []string{db.AgentClientRole, db.ProjectAgentClientRole, db.ProjectFilesWriterRole} {
		tok := rig.mintOrg(t, scopeOrgA, "r-"+strings.ToLower(strings.ReplaceAll(role, " ", "-")), role, nil, scopeCreator)
		for _, name := range rig.reachOrg(tok, scopeOrgA) {
			t.Errorf("%s organization token reaches %s", role, name)
		}
	}
}

// Every refusal of a target the token cannot reach reads the same whether the
// target exists, belongs to another organization, is hidden by an
// organization the request names, or does not exist at all.
func TestOrganizationTokenRefusalsDoNotProbeExistence(t *testing.T) {
	t.Parallel()
	rig := newScopeRig(t, scopeRigOpts{})
	tok := rig.mintOrg(t, scopeOrgA, "ci", db.ProjectAgentClientRole, nil, scopeCreator)
	var bodies []string
	for name, c := range map[string]struct {
		path string
		hdr  []string
	}{
		"another organization's project":              {probePath("conv-read", scopeB1), nil},
		"a project that does not exist":               {probePath("conv-read", scopeNone), nil},
		"a project of ours hidden by the other org":   {probePath("conv-read", scopeA1), []string{OrganizationHeader, scopeOrgB}},
		"a slug that is the other organization's":     {probePath("conv-read", "shared"), []string{OrganizationHeader, scopeOrgB}},
		"a slug that exists nowhere":                  {probePath("conv-read", "ghost"), nil},
		"a slug of ours in an organization not ours":  {probePath("conv-read", "only-a"), []string{OrganizationHeader, scopeOrgB}},
		"a project of ours in a missing organization": {probePath("conv-read", scopeA1), []string{OrganizationHeader, scopeGhost}},
	} {
		code, body := rig.get(tok, http.MethodGet, c.path, c.hdr...)
		if code != http.StatusForbidden {
			t.Errorf("%s = %d, want 403: %s", name, code, body)
		}
		bodies = append(bodies, body)
	}
	for _, b := range bodies[1:] {
		if b != bodies[0] {
			t.Errorf("refusal texts differ:\n%s\n%s", bodies[0], b)
		}
	}
	if !strings.Contains(bodies[0], "an organization token does not have") || !strings.Contains(bodies[0], "organization's projects") {
		t.Errorf("refusal %q does not name an organization token", bodies[0])
	}
	// Controls: our own project answers by id and by slug, so the 403s above
	// are the token's reach and not a broken route.
	for _, path := range []string{probePath("conv-read", scopeA1), probePath("conv-read", "shared"), probePath("conv-read", "only-a")} {
		if code, body := rig.get(tok, http.MethodGet, path); code != http.StatusOK {
			t.Errorf("own project at %s = %d, want 200: %s", path, code, body)
		}
	}
	// The slug "shared" exists in both organizations: the token resolves it
	// in its own organization only unless the request names another, which
	// then lands on that organization's project and is refused.
	if code, _ := rig.get(tok, http.MethodGet, probePath("conv-read", "shared"), OrganizationHeader, scopeOrgA); code != http.StatusOK {
		t.Errorf("shared slug with its own organization named = %d, want 200", code)
	}
}

// An install token reaches exactly its six operator reads, and nothing else:
// not a project, not an organization (the install organization's 404 stays),
// not a global route outside its set, not an Authenticated route, not the
// route open to any token.
func TestInstallTokenReachesOnlyItsOperatorReads(t *testing.T) {
	t.Parallel()
	rig := newScopeRig(t, scopeRigOpts{})
	tok := rig.mintInstall(t, "ops", installReads, scopeCreator)
	wantSet(t, "install token on global routes", rig.reachGlobal(tok), installReadProbes)
	for _, project := range []string{scopeA1, scopeB1, scopeNone} {
		wantSet(t, "install token in "+project, rig.reachProjects(tok, project), nil)
	}
	// Organizations: Read is in its set, and org-scoped routes declare it:
	// they must stay refused in every organization, or the token would read
	// organization content the Admin's operator view omits.
	for _, org := range []string{scopeOrgA, scopeOrgB, scopeGhost} {
		wantSet(t, "install token in organization "+org, rig.reachOrg(tok, org), nil)
	}
	if code, _ := rig.get(tok, http.MethodGet, scopeOrgPath(orgProbes[0], db.InstallOrganizationID)); code != http.StatusNotFound {
		t.Errorf("install token on the install organization = %d, want 404", code)
	}
	if code, body := rig.get(tok, http.MethodGet, probeMe); code != http.StatusForbidden || !strings.Contains(body, "an install token does not have") {
		t.Errorf("install token on an Authenticated route = %d %s, want 403 naming an install token", code, body)
	}
	if code, _ := rig.get(tok, http.MethodGet, ProjectsPath); code != http.StatusForbidden {
		t.Errorf("install token on the route open to any token = %d, want 403", code)
	}
	// A narrower set reaches only what it holds.
	one := rig.mintInstall(t, "one", []string{"Users: Read"}, scopeCreator)
	wantSet(t, "install token holding Users: Read", rig.reachGlobal(one), []string{"g-users-read"})
	// A path that names no organization (or no project) is checked in the
	// global domain, where this token holds Organizations: Read: the route's
	// own scope must still refuse it. The second token simulates a stored set
	// that holds more than the allow-list ever lets a mint grant (a hand
	// edited row), so each exclusion is tested on its own.
	wantSet(t, "install token on an organization path naming nothing", rig.reachOrg(tok, "no-such-org"), nil)
	wide := rig.mintInstall(t, "wide", []string{"Users: Read"}, scopeCreator)
	rig.tokens.edit(wide, func(r *sqlc.ProjectToken) {
		r.Permissions = []string{"AgentConversations: Read", "Organizations: Read", authenticatedObject + ": "}
	})
	wantSet(t, "a widened install token on a project path naming nothing", rig.reachProjects(wide, "no-such-project"), nil)
	wantSet(t, "a widened install token on an organization path naming nothing", rig.reachOrg(wide, "no-such-org"), nil)
	if code, _ := rig.get(wide, http.MethodGet, probeMe); code != http.StatusForbidden {
		t.Errorf("a widened install token on an Authenticated route = %d, want 403", code)
	}
}

// An organization token reaches the route open to any token (the project
// list) and is refused Authenticated routes and every global one.
func TestOrganizationTokenOnOpenAndAuthenticatedRoutes(t *testing.T) {
	t.Parallel()
	rig := newScopeRig(t, scopeRigOpts{})
	tok := rig.mintOrg(t, scopeOrgA, "ci", db.AgentClientRole, nil, scopeCreator)
	if code, body := rig.get(tok, http.MethodGet, ProjectsPath); code != http.StatusOK {
		t.Errorf("organization token on the project list = %d, want 200: %s", code, body)
	}
	if code, _ := rig.get(tok, http.MethodGet, probeMe); code != http.StatusForbidden {
		t.Errorf("organization token on an Authenticated route = %d, want 403", code)
	}
	wantSet(t, "organization token on global routes", rig.reachGlobal(tok), nil)
}

// Revoked and expired organization and install tokens answer 401 on a route
// they would otherwise reach, and a blocked creator stops them with 403 on
// every route, the open one included; an unblocked creator's token is the
// control on the same routes.
func TestScopedTokensUnusableAndBlockedCreator(t *testing.T) {
	t.Parallel()
	rig := newScopeRig(t, scopeRigOpts{})
	scopeProjPath := probePath("conv-read", scopeA1)
	instPath := globalProbes[2].path
	cases := []struct {
		name  string
		mint  func(by string) string
		paths []string
	}{
		{"organization", func(by string) string {
			return rig.mintOrg(t, scopeOrgA, "n-"+by, db.AgentClientRole, nil, by)
		}, []string{scopeProjPath, ProjectsPath}},
		{"install", func(by string) string {
			return rig.mintInstall(t, "n-"+by, []string{"Users: Read"}, by)
		}, []string{instPath}},
	}
	for _, c := range cases {
		live := c.mint(scopeCreator)
		for _, path := range c.paths {
			if path == ProjectsPath && c.name == "install" {
				continue
			}
			if code, body := rig.get(live, http.MethodGet, path); code != http.StatusOK {
				t.Fatalf("%s: live token on %s = %d: %s", c.name, path, code, body)
			}
		}
		revoked := c.mint("rev-" + scopeCreator)
		rig.tokens.edit(revoked, func(r *sqlc.ProjectToken) {
			r.RevokedAt = pgtype.Timestamptz{Time: time.Now().Add(-time.Second), Valid: true}
		})
		expired := c.mint("exp-" + scopeCreator)
		rig.tokens.edit(expired, func(r *sqlc.ProjectToken) {
			r.ExpiresAt = pgtype.Timestamptz{Time: time.Now().Add(-time.Second), Valid: true}
		})
		blocked := c.mint(scopeBlockSub)
		for _, path := range c.paths {
			for what, secret := range map[string]string{"revoked": revoked, "expired": expired} {
				if code, _ := rig.get(secret, http.MethodGet, path); code != http.StatusUnauthorized {
					t.Errorf("%s %s token on %s = %d, want 401", c.name, what, path, code)
				}
			}
			code, body := rig.get(blocked, http.MethodGet, path)
			if code != http.StatusForbidden || !strings.Contains(body, "created this "+c.name+" token is blocked") {
				t.Errorf("%s token of a blocked creator on %s = %d %s, want 403 naming the block", c.name, path, code, body)
			}
		}
	}
}

// A store that cannot say which organization a project is in fails the
// request (503), never a guess; a guard with no such store refuses an
// organization token on a project (403) rather than letting it through.
func TestOrganizationTokenFailsClosedWithoutTheProjectStore(t *testing.T) {
	t.Parallel()
	down := newScopeRig(t, scopeRigOpts{orgsFail: true})
	tok := down.mintOrg(t, scopeOrgA, "ci", db.AgentClientRole, nil, scopeCreator)
	if code, _ := down.get(tok, http.MethodGet, probePath("conv-read", scopeA1)); code != http.StatusServiceUnavailable {
		t.Errorf("organization token with the project store down = %d, want 503", code)
	}
	none := newScopeRig(t, scopeRigOpts{noOrgStore: true})
	tok = none.mintOrg(t, scopeOrgA, "ci", db.AgentClientRole, nil, scopeCreator)
	if code, _ := none.get(tok, http.MethodGet, probePath("conv-read", scopeA1)); code != http.StatusForbidden {
		t.Errorf("organization token with no project store = %d, want 403", code)
	}
}

// The scope column is NOT NULL and CHECKed, so only project, organization
// and install are tokens. A row with any other scope (or the empty one an
// older Token value carried) reaches nothing, whatever ids it names; so does
// an organization token row with no organization.
func TestUnknownScopeAndEmptyOrganizationReachNothing(t *testing.T) {
	t.Parallel()
	rig := newScopeRig(t, scopeRigOpts{})
	for _, scope := range []string{"", "bogus", "Project", "ORGANIZATION"} {
		tok := rig.mintProject(t, scopeA1, "s-"+strings.ToLower(scope)+"-x", db.ProjectAgentClientRole)
		if got := rig.reachProjects(tok, scopeA1); len(got) == 0 {
			t.Fatalf("the control project token reaches nothing before its scope is edited")
		}
		rig.tokens.edit(tok, func(r *sqlc.ProjectToken) { r.Scope = scope })
		wantSet(t, "a token of scope "+scope+" in its project", rig.reachProjects(tok, scopeA1), nil)
		wantSet(t, "a token of scope "+scope+" on the list", func() []string {
			if code, _ := rig.get(tok, http.MethodGet, ProjectsPath); code == http.StatusOK {
				return []string{"list"}
			}
			return nil
		}(), nil)
	}
	// An organization token whose row lost its organization must not match
	// the global domain (organizationDomainOf answers it for an empty id).
	tok := rig.mintOrg(t, scopeOrgA, "lost", "", []string{"Projects: Read"}, scopeCreator)
	rig.tokens.edit(tok, func(r *sqlc.ProjectToken) { r.OrganizationID = pgtype.UUID{} })
	wantSet(t, "an organization token with no organization on global routes", rig.reachGlobal(tok), nil)
	wantSet(t, "an organization token with no organization in A", rig.reachOrg(tok, scopeOrgA), nil)
	wantSet(t, "an organization token with no organization on a path naming no organization", rig.reachOrg(tok, "no-such-org"), nil)
	wantSet(t, "an organization token with no organization in A1", rig.reachProjects(tok, scopeA1), nil)
	// An organization token row that still names a project does not become a
	// project token.
	both := rig.mintOrg(t, scopeOrgA, "both", db.AgentClientRole, nil, scopeCreator)
	rig.tokens.edit(both, func(r *sqlc.ProjectToken) { r.ProjectID = mustUUID(t, scopeB1) })
	wantSet(t, "an organization token that names a project of another organization", rig.reachProjects(both, scopeB1), nil)
}

// An install token never reaches a project route even when the path settles
// on the global domain (a slug it cannot resolve), and a project token keeps
// the old behaviour on every route it had.
func TestProjectTokenBehaviourUnchanged(t *testing.T) {
	t.Parallel()
	rig := newScopeRig(t, scopeRigOpts{})
	pt := rig.mintProject(t, scopeA1, "pt", db.ProjectAgentClientRole)
	wantSet(t, "project token in its project", rig.reachProjects(pt, scopeA1), []string{"conv-read", "conv-create", "msg-read", "msg-create"})
	wantSet(t, "project token on global routes", rig.reachGlobal(pt), nil)
	for _, org := range []string{scopeOrgA, scopeOrgB} {
		wantSet(t, "project token in org "+org, rig.reachOrg(pt, org), nil)
	}
	if code, body := rig.get(pt, http.MethodGet, probePath("conv-read", scopeB1)); code != http.StatusForbidden || !strings.Contains(body, "a project token does not have") || !strings.Contains(body, "reaches only its own project") {
		t.Errorf("project token refusal = %d %s, want the unchanged project token text", code, body)
	}
	inst := rig.mintInstall(t, "ops", installReads, scopeCreator)
	if code, _ := rig.get(inst, http.MethodGet, probePath("conv-read", "shared")); code != http.StatusForbidden {
		t.Errorf("install token on a project slug = %d, want 403", code)
	}
}

// An organization token's actor carries its organization, so two
// organizations' tokens of one name stay distinct in created_by.
func TestOrganizationTokenActorCarriesItsOrganization(t *testing.T) {
	t.Parallel()
	a := &Token{Scope: db.TokenScopeOrganization, OrganizationID: scopeOrgA, Name: "ci"}
	b := &Token{Scope: db.TokenScopeOrganization, OrganizationID: scopeOrgB, Name: "ci"}
	ctx := noteRequestToken(context.Background(), a)
	got, ok := actorFromContext(ctx)
	if !ok || got != "token:org:"+scopeOrgA+":ci" {
		t.Errorf("actor = %q (%v), want token:org:%s:ci", got, ok, scopeOrgA)
	}
	if a.Actor() == b.Actor() {
		t.Errorf("organizations A and B share the actor %q", a.Actor())
	}
	if !strings.HasPrefix(a.Actor(), db.TokenSubjectPrefix) {
		t.Errorf("actor %q lacks the token prefix the participant checks read", a.Actor())
	}
}

// tokenInProject decides a token's reach for the file attachments check:
// a project token its project, an organization token any project of its
// organization (read from the project row), an install token none.
func TestTokenInProject(t *testing.T) {
	t.Parallel()
	rig := pathAttachmentRig(t, &fakeAttachmentFiles{})
	project := mustParseUUID(t, rig.project)
	const orgOfProject = "88888888-0000-4000-8000-000000000088"
	rig.db.mu.Lock()
	row := rig.db.projects[project]
	row.OrganizationID = mustUUID(t, orgOfProject)
	rig.db.projects[project] = row
	rig.db.mu.Unlock()
	otherOrg := "99999999-0000-4000-8000-000000000099"
	ctx := context.Background()
	for _, c := range []struct {
		name string
		tok  *Token
		want bool
	}{
		{"project token, its project", &Token{Scope: db.TokenScopeProject, ProjectID: rig.project}, true},
		{"project token, another project", &Token{Scope: db.TokenScopeProject, ProjectID: rig.other}, false},
		{"project token with no project", &Token{Scope: db.TokenScopeProject}, false},
		{"organization token, the project's organization", &Token{Scope: db.TokenScopeOrganization, OrganizationID: orgOfProject}, true},
		{"organization token, another organization", &Token{Scope: db.TokenScopeOrganization, OrganizationID: otherOrg}, false},
		{"organization token with no organization", &Token{Scope: db.TokenScopeOrganization}, false},
		{"install token", &Token{Scope: db.TokenScopeInstall}, false},
		{"unknown scope", &Token{Scope: "bogus", ProjectID: rig.project, OrganizationID: orgOfProject}, false},
	} {
		if got := rig.api.tokenInProject(ctx, c.tok, project); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	// A project the store cannot place: a project token with no project id
	// does not match it, and an organization token with no organization does
	// not match a project row with no organization.
	if rig.api.tokenInProject(ctx, &Token{Scope: db.TokenScopeProject}, pgtype.UUID{}) {
		t.Error("a project token with no project reaches a project with no id")
	}
	rig.db.mu.Lock()
	row.OrganizationID = pgtype.UUID{}
	rig.db.projects[project] = row
	rig.db.mu.Unlock()
	if rig.api.tokenInProject(ctx, &Token{Scope: db.TokenScopeOrganization}, project) {
		t.Error("an organization token with no organization reaches a project with no organization")
	}
}
