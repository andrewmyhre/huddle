package server

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// rawProjectPath is a plain-handler route on a project path (the rig
// registers it), so the slug tests can see the {projectID} a non-Huma
// handler is handed.
const rawProjectPath = ProjectPath + "/raw"

// echoProjectParam answers the {projectID} through both of the ways a
// handler can read it: chi.URLParam and r.PathValue.
func echoProjectParam(w http.ResponseWriter, r *http.Request) {
	_, _ = w.Write([]byte(chi.URLParam(r, ProjectIDParam) + "|" + r.PathValue(ProjectIDParam)))
}

func decodeCreated(t *testing.T, body []byte) Conversation {
	t.Helper()
	var out ConversationCreatedOutput
	if err := json.Unmarshal(body, &out.Body); err != nil {
		t.Fatalf("not a created session: %v: %s", err, body)
	}
	return out.Body.Conversation
}

// TestSlugReachesProjectRoutes: a project route takes the project's slug as
// well as its id (any case), for a signed-in user and for a token, and the
// handler is handed the canonical id every way: the session records
// the project's id, and the plain handler echoes it through chi and
// PathValue.
func TestSlugReachesProjectRoutes(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	auth := "Bearer " + rig.mint(t, rig.project, "acme-app")

	for _, ref := range []string{rig.project, "p0", strings.ToUpper(rig.project)} {
		rec := rig.do(t, http.MethodPost, convPath(ConversationsPath, ref, ""), createBody(rig.provider, "claude-test", "hi"))
		if rec.Code != http.StatusCreated {
			t.Fatalf("user create in %q = %d: %s", ref, rec.Code, rec.Body)
		}
		if c := decodeCreated(t, rec.Body.Bytes()); c.ProjectID != rig.project {
			t.Errorf("user create in %q: project_id = %q, want %q", ref, c.ProjectID, rig.project)
		}
		rec = rig.doBearer(t, auth, false, http.MethodPost, convPath(ConversationsPath, ref, ""), createBody(rig.provider, "claude-test", "hi"))
		if rec.Code != http.StatusCreated {
			t.Fatalf("token create in %q = %d: %s", ref, rec.Code, rec.Body)
		}
		c := decodeCreated(t, rec.Body.Bytes())
		if c.ProjectID != rig.project {
			t.Errorf("token create in %q: project_id = %q, want %q", ref, c.ProjectID, rig.project)
		}
		// A route with a second path parameter, which the handler matches
		// against the project.
		if rec := rig.doBearer(t, auth, false, http.MethodGet, convPath(ConversationPath, ref, c.ID), ""); rec.Code != http.StatusOK {
			t.Errorf("token get in %q = %d: %s", ref, rec.Code, rec.Body)
		}
		rec = rig.do(t, http.MethodGet, convPath(rawProjectPath, ref, ""), "")
		if want := rig.project + "|" + rig.project; rec.Code != http.StatusOK || rec.Body.String() != want {
			t.Errorf("plain handler for %q = %d %q, want 200 %q", ref, rec.Code, rec.Body, want)
		}
	}
}

// TestUnknownSlugAnswersAsAnUnknownID: a token gets one 403, byte for byte,
// for another project's slug, its id, a slug no project has, an id no
// project has and a value that is no slug at all; so does a user bound in
// only one project. A user with a global binding, who passes the guard, gets
// the handler's 404 for an unknown slug, not a validation error.
func TestUnknownSlugAnswersAsAnUnknownID(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	auth := "Bearer " + rig.mint(t, rig.project, "acme-app")
	refs := []string{"p1", rig.other, "nosuch", "11111111-1111-4111-8111-111111111111", "Conversations"}
	body := createBody(rig.provider, "claude-test", "hi")

	var tokenBody, userBody string
	for _, ref := range refs {
		rec := rig.doBearer(t, auth, false, http.MethodPost, convPath(ConversationsPath, ref, ""), body)
		got := rec.Body.String()
		if rec.Code != http.StatusForbidden {
			t.Fatalf("token create in %q = %d, want 403: %s", ref, rec.Code, got)
		}
		if tokenBody == "" {
			tokenBody = got
		} else if got != tokenBody {
			t.Errorf("token refusal for %q = %s, want the same as for p1: %s", ref, got, tokenBody)
		}
		rec = rig.do(t, http.MethodPost, convPath(ConversationsPath, ref, ""), body)
		got = rec.Body.String()
		if rec.Code != http.StatusForbidden {
			t.Fatalf("user create in %q = %d, want 403: %s", ref, rec.Code, got)
		}
		if userBody == "" {
			userBody = got
		} else if got != userBody {
			t.Errorf("user refusal for %q = %s, want the same as for p1: %s", ref, got, userBody)
		}
	}
	// The token's refusal says what a path must hold; on a route that
	// names no project it does not.
	if !strings.Contains(tokenBody, tokenRefusalHint) {
		t.Errorf("token refusal %s does not say a project is named by id or slug", tokenBody)
	}
	for _, path := range []string{MePath, ProvidersPath} {
		rec := rig.doBearer(t, auth, false, http.MethodGet, path, "")
		if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "id or slug") {
			t.Errorf("token GET %s = %d %s, want 403 without the project hint", path, rec.Code, rec.Body)
		}
	}

	rig.authz.set(grantsIn("global", convRead))
	for _, ref := range []string{"nosuch", "Conversations"} {
		rec := rig.do(t, http.MethodGet, convPath(ConversationsPath, ref, ""), "")
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "no such project") {
			t.Errorf("global reader list in %q = %d, want 404 no such project: %s", ref, rec.Code, rec.Body)
		}
		// A value that names no project reaches the handler as sent, never
		// rewritten (to "global", the domain it was checked in, say).
		rec = rig.do(t, http.MethodGet, convPath(rawProjectPath, ref, ""), "")
		if want := ref + "|" + ref; rec.Code != http.StatusOK || rec.Body.String() != want {
			t.Errorf("global reader plain handler for %q = %d %q, want 200 %q", ref, rec.Code, rec.Body, want)
		}
	}
}

// TestSlugLookupOrder: a value that parses as a uuid is an id and is never
// looked up as a slug, even when a project's slug is that very string; a
// value outside the slug pattern is not looked up either; an
// unauthenticated request is refused before any lookup.
func TestSlugLookupOrder(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	// A third project with a fixed id that starts with a letter, so it
	// matches the slug pattern too (a random id does only when it starts
	// a-f), and rig.project holding that id as its slug, which the create
	// route refuses (checkSlug) but an old row could hold. Taken as a slug
	// the value would reach rig.project; taken as an id, the third one.
	const collide = "abcdef01-2345-4789-abcd-ef0123456789"
	if !isProjectSlug(collide) {
		t.Fatalf("%s does not match the slug pattern, so it tests nothing", collide)
	}
	var pid, cid pgtype.UUID
	if err := pid.Scan(rig.project); err != nil {
		t.Fatal(err)
	}
	if err := cid.Scan(collide); err != nil {
		t.Fatal(err)
	}
	rig.db.mu.Lock()
	p := rig.db.projects[pid]
	p.Slug = collide
	rig.db.projects[pid] = p
	rig.db.projects[cid] = sqlc.Project{ID: cid, Slug: "third", Name: "Third"}
	rig.db.mu.Unlock()
	grants := grantsIn(collide, convRead)
	for k, v := range grantsIn(rig.other, convRead) {
		grants[k] = v
	}
	rig.authz.set(grants)

	lookups := func() int {
		rig.db.mu.Lock()
		defer rig.db.mu.Unlock()
		return rig.db.slugLookups
	}
	rec := rig.do(t, http.MethodGet, convPath(rawProjectPath, collide, ""), "")
	if want := collide + "|" + collide; rec.Code != http.StatusOK || rec.Body.String() != want {
		t.Errorf("GET %s = %d %q, want 200 %q (the id, not the slug)", collide, rec.Code, rec.Body, want)
	}
	if n := lookups(); n != 0 {
		t.Errorf("a uuid was looked up as a slug (%d lookups)", n)
	}
	if rec := rig.do(t, http.MethodGet, convPath(rawProjectPath, "Not-A-Slug", ""), ""); rec.Code != http.StatusForbidden {
		t.Errorf("GET Not-A-Slug = %d, want 403", rec.Code)
	}
	if n := lookups(); n != 0 {
		t.Errorf("a value outside the slug pattern was looked up (%d lookups)", n)
	}
	if rec := request(rig.h, http.MethodGet, convPath(rawProjectPath, "p1", ""), ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("unauthenticated GET p1 = %d, want 401", rec.Code)
	}
	if n := lookups(); n != 0 {
		t.Errorf("an unauthenticated request looked a slug up (%d lookups)", n)
	}
	if rec := rig.do(t, http.MethodGet, convPath(rawProjectPath, "p1", ""), ""); rec.Code != http.StatusOK {
		t.Errorf("GET p1 = %d, want 200", rec.Code)
	}
	if n := lookups(); n != 1 {
		t.Errorf("a slug made %d lookups, want 1", n)
	}
}

// TestSlugLookupFailure: a failing slug store answers 503 to a user and to
// a token, never a 403 or 404 that would read as a missing project, while
// an id needs no lookup and still works.
func TestSlugLookupFailure(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	auth := "Bearer " + rig.mint(t, rig.project, "acme-app")
	rig.db.mu.Lock()
	rig.db.failSlugs = true
	rig.db.mu.Unlock()
	list := convPath(ConversationsPath, "p0", "")
	if rec := rig.do(t, http.MethodGet, list, ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("user list by slug, store down = %d, want 503: %s", rec.Code, rec.Body)
	}
	if rec := rig.doBearer(t, auth, false, http.MethodGet, list, ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("token list by slug, store down = %d, want 503: %s", rec.Code, rec.Body)
	}
	if rec := rig.do(t, http.MethodGet, convPath(ConversationsPath, rig.project, ""), ""); rec.Code != http.StatusOK {
		t.Errorf("user list by id, store down = %d, want 200: %s", rec.Code, rec.Body)
	}
}

// TestTokenOnSignedInOrToken: a token passes the guard on a SignedInOrToken
// route (the project list), with an rbac allow line naming it, and is
// still refused on an Authenticated route and a global one.
func TestTokenOnSignedInOrToken(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	auth := "Bearer " + rig.mint(t, rig.project, "acme-app")
	if rec := rig.doBearer(t, auth, false, http.MethodGet, ProjectsPath, ""); rec.Code != http.StatusOK {
		t.Errorf("token GET %s = %d, want 200: %s", ProjectsPath, rec.Code, rec.Body)
	}
	if !strings.Contains(rig.logs.String(), `"decision":"allow"`) {
		t.Error("no rbac allow line for the token")
	}
	for _, path := range []string{MePath, ProvidersPath} {
		if rec := rig.doBearer(t, auth, false, http.MethodGet, path, ""); rec.Code != http.StatusForbidden {
			t.Errorf("token GET %s = %d, want 403", path, rec.Code)
		}
	}
	if rec := rig.do(t, http.MethodGet, ProjectsPath, ""); rec.Code != http.StatusOK {
		t.Errorf("user GET %s = %d, want 200", ProjectsPath, rec.Code)
	}
	if rec := request(rig.h, http.MethodGet, ProjectsPath, ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("anonymous GET %s = %d, want 401", ProjectsPath, rec.Code)
	}
}

// TestSignedInOrTokenRoutes: the Authenticated routes a token may call, and
// the scopes each admits (IMM-2179, IMM-2841). Every other Authenticated or
// global route refuses a token.
func TestSignedInOrTokenRoutes(t *testing.T) {
	t.Parallel()
	want := map[string][]db.TokenScope{
		"GET " + ProjectsPath:      {db.TokenScopeProject, db.TokenScopeOrganization},
		"GET " + OrganizationsPath: {db.TokenScopeOrganization},
		"GET " + ActivityPath:      {db.TokenScopeOrganization},
	}
	if len(signedInOrTokenRoutes) != len(want) {
		t.Fatalf("signedInOrTokenRoutes = %v, want exactly %v", signedInOrTokenRoutes, want)
	}
	for k, scopes := range want {
		if got := signedInOrTokenRoutes[k].scopes; !reflect.DeepEqual(got, scopes) {
			t.Errorf("%s admits %v, want %v", k, got, scopes)
		}
	}
	if n := signedInOrTokenRoutes["GET "+ActivityPath].needs; n == nil || *n != (Permission{Resource: AgentConversations, Verb: Read}) {
		t.Errorf("GET %s needs %v, want AgentConversations: Read", ActivityPath, n)
	}
}

// TestCheckSlug: create refuses exactly the slugs a path would take as an
// id: any value pgtype parses as a uuid (36 characters, whatever sits at
// the hyphen positions, or 32 hex digits). Other slugs pass, including
// near misses.
func TestCheckSlug(t *testing.T) {
	t.Parallel()
	for _, s := range []string{
		"abcdef01-2345-4789-abcd-ef0123456789",
		"abcdef01x2345x4789xabcdxef0123456789",
		"abcdef0123454789abcdef0123456789",
	} {
		if !isProjectSlug(s) {
			t.Fatalf("%q does not have a slug's shape, so it does not test the overlap", s)
		}
		if err := checkSlug(s); err == nil {
			t.Errorf("checkSlug(%q) passed; it parses as a uuid", s)
		}
	}
	for _, s := range []string{"acme-app", "a", "abcdef0123454789abcdef012345678", "abcdef01-2345-4789-abcd-ef012345678g"} {
		if err := checkSlug(s); err != nil {
			t.Errorf("checkSlug(%q) = %v, want nil", s, err)
		}
	}
}

// TestCreateTakesProviderName: provider_id takes the provider's name as
// well as its id; an unknown name is refused exactly as an unknown id is;
// a value that parses as a uuid is an id even when a provider has it as its
// name; a failing lookup is a 500, not a refusal.
func TestCreateTakesProviderName(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	auth := "Bearer " + rig.mint(t, rig.project, "acme-app")
	list := convPath(ConversationsPath, rig.project, "")

	rec := rig.doBearer(t, auth, false, http.MethodPost, list, createBody("Claude", "claude-test", "hi"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create with provider name = %d: %s", rec.Code, rec.Body)
	}
	if c := decodeCreated(t, rec.Body.Bytes()); c.ProviderID == nil || *c.ProviderID != rig.provider {
		t.Errorf("provider_id = %v, want %s", c.ProviderID, rig.provider)
	}

	unknownName := rig.do(t, http.MethodPost, list, createBody("Nope", "claude-test", "hi"))
	unknownID := rig.do(t, http.MethodPost, list, createBody("11111111-1111-4111-8111-111111111111", "claude-test", "hi"))
	if unknownName.Code != http.StatusUnprocessableEntity || unknownName.Body.String() != unknownID.Body.String() {
		t.Errorf("unknown name = %d %s, want the unknown id's %d %s", unknownName.Code, unknownName.Body, unknownID.Code, unknownID.Body)
	}

	// A provider named with rig.provider's id string, pointing elsewhere:
	// the id still wins.
	other, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	rig.db.mu.Lock()
	rig.db.providerNames[rig.provider] = other
	rig.db.mu.Unlock()
	if rec := rig.do(t, http.MethodPost, list, createBody(rig.provider, "claude-test", "hi")); rec.Code != http.StatusCreated {
		t.Errorf("create with an id that is also a name = %d: %s", rec.Code, rec.Body)
	}

	rig.db.mu.Lock()
	rig.db.failProviderName = true
	rig.db.mu.Unlock()
	if rec := rig.do(t, http.MethodPost, list, createBody("Claude", "claude-test", "hi")); rec.Code != http.StatusInternalServerError {
		t.Errorf("create with name, store down = %d, want 500: %s", rec.Code, rec.Body)
	}
}

// TestNoSlugStore: a router built without WithProjectSlugs takes only ids,
// so a slug names no project (a 403, the same as an unknown id) and is
// never looked up.
func TestNoSlugStore(t *testing.T) {
	t.Parallel()
	r := NewRouter("t", "0").WithAuth(newMemStore(), &domainGrants{allowed: grantsIn("11111111-1111-4111-8111-111111111111", convRead)})
	if err := RegisterHandler(r, op(http.MethodGet, rawProjectPath, InProject(convRead)), http.HandlerFunc(echoProjectParam)); err != nil {
		t.Fatal(err)
	}
	h := mustBuild(t, r, nil)
	if rec := request(h, http.MethodGet, convPath(rawProjectPath, "p0", ""), testSessionID); rec.Code != http.StatusForbidden {
		t.Errorf("GET p0 without a slug store = %d %s, want 403", rec.Code, rec.Body)
	}
	if rec := request(h, http.MethodGet, convPath(rawProjectPath, "11111111-1111-4111-8111-111111111111", ""), testSessionID); rec.Code != http.StatusOK {
		t.Errorf("GET by id without a slug store = %d %s, want 200", rec.Code, rec.Body)
	}
}

// TestProviderOutsideTheProjectAnswersAsUnknown: in a project whose
// allowed_providers leaves a provider out, naming that provider (by name or
// by id) answers byte for byte as a provider that does not exist, by name
// or by id, so a token cannot probe which providers exist outside its
// project. Unrestricted, an unknown provider still answers the same.
func TestProviderOutsideTheProjectAnswersAsUnknown(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	auth := "Bearer " + rig.mint(t, rig.project, "acme-app")
	list := convPath(ConversationsPath, rig.project, "")
	create := func(provider string) (int, string) {
		rec := rig.doBearer(t, auth, false, http.MethodPost, list, createBody(provider, "claude-test", "hi"))
		return rec.Code, rec.Body.String()
	}
	_, unrestricted := create("Nope")

	var pid pgtype.UUID
	if err := pid.Scan(rig.project); err != nil {
		t.Fatal(err)
	}
	listed, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	rig.db.mu.Lock()
	p := rig.db.projects[pid]
	p.RestrictProviders = true
	rig.db.projects[pid] = p
	rig.db.providers[pid] = []sqlc.ProjectProvider{{ProjectID: pid, ProviderID: listed}}
	rig.db.mu.Unlock()

	answers := map[string]string{}
	for _, ref := range []string{"Claude", rig.provider, strings.ToUpper(rig.provider), "Nope", "11111111-1111-4111-8111-111111111111"} {
		code, body := create(ref)
		if code != http.StatusUnprocessableEntity {
			t.Errorf("create with %q = %d %s, want 422", ref, code, body)
		}
		answers[ref] = body
	}
	for ref, body := range answers {
		if body != unrestricted {
			t.Errorf("create with %q = %s, want the unknown provider's %s", ref, body, unrestricted)
		}
	}

	// Listed, the same provider gets past the check (and here to 201).
	rig.db.mu.Lock()
	rig.db.providers[pid] = []sqlc.ProjectProvider{{ProjectID: pid, ProviderID: listed}, {ProjectID: pid, ProviderID: rig.mustProviderID(t)}}
	rig.db.mu.Unlock()
	for _, ref := range []string{"Claude", rig.provider, strings.ToUpper(rig.provider)} {
		if code, body := create(ref); code != http.StatusCreated {
			t.Errorf("create with listed provider %q = %d %s, want 201", ref, code, body)
		}
	}

	rig.db.mu.Lock()
	rig.db.failProjectProviders = true
	rig.db.mu.Unlock()
	if code, body := create("Claude"); code != http.StatusInternalServerError {
		t.Errorf("create with the project providers store down = %d %s, want 500", code, body)
	}
}

// mustProviderID is rig.provider as a pgtype.UUID.
func (rig *convAPIRig) mustProviderID(t *testing.T) pgtype.UUID {
	t.Helper()
	var u pgtype.UUID
	if err := u.Scan(rig.provider); err != nil {
		t.Fatal(err)
	}
	return u
}

// TestCheckProviderName: a provider name that parses as an id is refused;
// others pass.
func TestCheckProviderName(t *testing.T) {
	t.Parallel()
	for _, n := range []string{"abcdef01-2345-4789-abcd-ef0123456789", "ABCDEF0123454789ABCDEF0123456789"} {
		if checkProviderName(n) == nil {
			t.Errorf("checkProviderName(%q) passed; it parses as a uuid", n)
		}
	}
	for _, n := range []string{"Claude", "abcdef01-2345-4789-abcd-ef012345678g"} {
		if err := checkProviderName(n); err != nil {
			t.Errorf("checkProviderName(%q) = %v", n, err)
		}
	}
}
