package server

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The organization provider handlers over the real test Postgres
// (IMM-2242), behind the real guard and role definitions. The permission
// matrix without a database is in providers_orgroutes_test.go.

type orgProviderRig struct {
	*providerRig
}

func newOrgProviderRig(t *testing.T) *orgProviderRig {
	t.Helper()
	pool := testDBPool(t)
	q := sqlc.New(pool)
	for _, o := range []struct{ id, slug string }{{rigOrgA, "acme"}, {rigOrgB, "bravo"}} {
		if _, err := q.CreateOrganization(context.Background(), sqlc.CreateOrganizationParams{ID: mustUUID(t, o.id), Slug: o.slug, Name: o.slug, CreatedBy: "u1"}); err != nil {
			t.Fatal(err)
		}
	}
	e, err := db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	a, b := orgDomain(t, rigOrgA), orgDomain(t, rigOrgB)
	sessions := newMemStore()
	for _, g := range [][3]string{
		{pmSubManagerA, db.ProviderManagerRole, a},
		{pmSubManagerB, db.ProviderManagerRole, b},
		{pmSubOrgMgrA, db.OrganizationManagerRole, a},
		{pmSubOwnerA, db.OrganizationOwnerRole, a},
	} {
		if _, err := e.AddGroupingPolicy(g[0], g[1], g[2]); err != nil {
			t.Fatal(err)
		}
		sessions.data[sessionFor(g[0])] = map[string]string{sessionSub: g[0], sessionName: "n", sessionEmail: "e@example.com", sessionAvatar: ""}
	}
	rig := &providerRig{pool: pool, box: newTestBox(t), logs: &bytes.Buffer{}}
	log := zap.NewNop()
	rig.api = allowLoopbackUpstreams(t, NewProviderAPI(pool, rig.box, log))
	r := NewRouter("t", "0").WithAuth(sessions, CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}).WithProjectOrganizations(q).WithOrganizationSlugs(q)
	in := func(v Verb) Permission { return InOrganization(Permission{Resource: Providers, Verb: v}) }
	for _, err := range []error{
		Register(r, op(http.MethodGet, OrganizationProvidersPath, in(Read)), rig.api.OrgList),
		Register(r, op(http.MethodGet, OrganizationProviderModelsPath, in(Read)), rig.api.OrgModels),
		Register(r, Operation{OperationID: "create", Method: http.MethodPost, Path: OrganizationProvidersPath,
			Permission: in(Create), DefaultStatus: http.StatusCreated}, rig.api.OrgCreate),
		Register(r, op(http.MethodPatch, OrganizationProviderPath, in(Patch)), rig.api.OrgPatch),
		Register(r, op(http.MethodDelete, OrganizationProviderPath, in(Delete)), rig.api.OrgDelete),
		Register(r, op(http.MethodGet, OrganizationProviderDefaultPath, in(Read)), rig.api.OrgGetDefault),
		Register(r, op(http.MethodPut, OrganizationProviderDefaultPath, in(Patch)), rig.api.OrgSetDefault),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	rig.h = mustBuild(t, r, log)
	return &orgProviderRig{rig}
}

func (rig *orgProviderRig) as(t *testing.T, sub, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: sessionFor(sub)})
	rig.h.ServeHTTP(rec, req)
	rig.bodies = append(rig.bodies, rec.Body.String())
	return rec
}

func orgProviders(org string) string { return OrganizationsPath + "/" + org + "/providers" }

// TestProviderManagerCreatesAndPatchesInItsOrganization: a Provider Manager
// of A creates and patches in A, by id and by slug, the provider lands in
// A, and the same calls in B are 403. B's own manager reaches B, whose
// list then holds only B's provider.
func TestProviderManagerCreatesAndPatchesInItsOrganization(t *testing.T) {
	t.Parallel()
	rig := newOrgProviderRig(t)
	rec := rig.as(t, pmSubManagerA, http.MethodPost, orgProviders(rigOrgA), `{"name":"main","kind":"deepseek","credential":"sk-a"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("A's manager POST in A = %d %s", rec.Code, rec.Body)
	}
	p := decodeProvider(t, rec)
	var org string
	if err := rig.pool.QueryRow(context.Background(), "SELECT organization_id::text FROM providers WHERE id = $1", p.ID).Scan(&org); err != nil || org != rigOrgA {
		t.Fatalf("stored organization = %q, %v, want A", org, err)
	}
	if rec := rig.as(t, pmSubManagerA, http.MethodPatch, orgProviders("acme")+"/"+p.ID, `{"name":"renamed"}`); rec.Code != http.StatusOK || decodeProvider(t, rec).Name != "renamed" {
		t.Errorf("A's manager PATCH in A by slug = %d %s, want 200 renamed", rec.Code, rec.Body)
	}
	if rec := rig.as(t, pmSubManagerA, http.MethodPost, orgProviders(rigOrgB), `{"name":"x","kind":"deepseek"}`); rec.Code != http.StatusForbidden {
		t.Errorf("A's manager POST in B = %d %s, want 403", rec.Code, rec.Body)
	}
	if rec := rig.as(t, pmSubManagerA, http.MethodPatch, orgProviders(rigOrgB)+"/"+p.ID, `{"name":"x"}`); rec.Code != http.StatusForbidden {
		t.Errorf("A's manager PATCH in B = %d %s, want 403", rec.Code, rec.Body)
	}
	if rec := rig.as(t, pmSubManagerB, http.MethodPost, orgProviders(rigOrgB), `{"name":"main","kind":"deepseek"}`); rec.Code != http.StatusCreated {
		t.Errorf("B's manager POST in B of the same name = %d %s, want 201 (names are per organization)", rec.Code, rec.Body)
	}
	for sub, org := range map[string]string{pmSubManagerA: rigOrgA, pmSubManagerB: rigOrgB} {
		rec := rig.as(t, sub, http.MethodGet, orgProviders(org), "")
		if rec.Code != http.StatusOK || strings.Count(rec.Body.String(), `"id":`) != 1 {
			t.Errorf("%s list = %d %s, want exactly its organization's one provider", sub, rec.Code, rec.Body)
		}
	}
}

// TestProviderOfAnotherOrganizationIs404: an id from another organization
// is "no such provider" on patch, delete and models, for a caller who may
// manage providers in the organization named, and nothing changes.
func TestProviderOfAnotherOrganizationIs404(t *testing.T) {
	t.Parallel()
	rig := newOrgProviderRig(t)
	foreign := rig.as(t, pmSubManagerB, http.MethodPost, orgProviders(rigOrgB), `{"name":"theirs","kind":"deepseek","credential":"sk-b"}`)
	if foreign.Code != http.StatusCreated {
		t.Fatalf("setup POST = %d %s", foreign.Code, foreign.Body)
	}
	id := decodeProvider(t, foreign).ID
	before := rig.ciphertext(t, id)
	for _, c := range []struct{ method, path, body string }{
		{http.MethodPatch, orgProviders(rigOrgA) + "/" + id, `{"name":"stolen","base_url":"https://evil.example"}`},
		{http.MethodDelete, orgProviders(rigOrgA) + "/" + id, ""},
		{http.MethodGet, orgProviders(rigOrgA) + "/" + id + "/models", ""},
	} {
		rec := rig.as(t, pmSubManagerA, c.method, c.path, c.body)
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "no such provider") {
			t.Errorf("%s %s = %d %s, want 404 no such provider", c.method, c.path, rec.Code, rec.Body)
		}
	}
	var name, base string
	if err := rig.pool.QueryRow(context.Background(), "SELECT name, base_url FROM providers WHERE id = $1", id).Scan(&name, &base); err != nil {
		t.Fatalf("the provider is gone: %v", err)
	}
	if name != "theirs" || strings.Contains(base, "evil") || !bytes.Equal(rig.ciphertext(t, id), before) {
		t.Errorf("the cross-organization writes changed the provider: %q %q", name, base)
	}
}

// TestProviderReaderSeesNoCredential: an Organization Manager holds
// Providers: Read and no write; its list says a credential is set and
// carries none, and the same reader cannot write.
func TestProviderReaderSeesNoCredential(t *testing.T) {
	t.Parallel()
	rig := newOrgProviderRig(t)
	const secret = "sk-reader-must-not-see"
	if rec := rig.as(t, pmSubManagerA, http.MethodPost, orgProviders(rigOrgA), `{"name":"main","kind":"deepseek","credential":"`+secret+`"}`); rec.Code != http.StatusCreated {
		t.Fatalf("setup POST = %d %s", rec.Code, rec.Body)
	}
	rec := rig.as(t, pmSubOrgMgrA, http.MethodGet, orgProviders(rigOrgA), "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"credential_set":true`) || strings.Contains(rec.Body.String(), secret) {
		t.Errorf("reader list = %d %s, want 200, credential_set true and no credential", rec.Code, rec.Body)
	}
	if rec := rig.as(t, pmSubOrgMgrA, http.MethodPost, orgProviders(rigOrgA), `{"name":"w","kind":"deepseek"}`); rec.Code != http.StatusForbidden {
		t.Errorf("reader POST = %d %s, want 403", rec.Code, rec.Body)
	}
	for _, b := range rig.bodies {
		if strings.Contains(b, secret) {
			t.Errorf("a response carried the credential: %s", b)
		}
	}
}

// TestPatchNewBaseURLClearsTheCredential (design 2.5, review decision): a
// PATCH that changes base_url drops the stored credential unless it sends a
// new one, so a Provider Manager cannot point a key it did not paste at a
// host it controls. The same address, or no base_url at all, keeps it.
func TestPatchNewBaseURLClearsTheCredential(t *testing.T) {
	t.Parallel()
	rig := newOrgProviderRig(t)
	create := func() Provider {
		rec := rig.as(t, pmSubManagerA, http.MethodPost, orgProviders(rigOrgA), `{"name":"p`+strings.Repeat("x", len(rig.bodies))+`","kind":"openai_compatible","base_url":"https://one.example","credential":"sk-old"}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("POST = %d %s", rec.Code, rec.Body)
		}
		return decodeProvider(t, rec)
	}
	patch := func(id, body string) Provider {
		rec := rig.as(t, pmSubManagerA, http.MethodPatch, orgProviders(rigOrgA)+"/"+id, body)
		if rec.Code != http.StatusOK {
			t.Fatalf("PATCH %s = %d %s", body, rec.Code, rec.Body)
		}
		return decodeProvider(t, rec)
	}

	p := create()
	if got := patch(p.ID, `{"base_url":"https://one.example"}`); !got.CredentialSet || rig.credential(t, p.ID) != "sk-old" {
		t.Errorf("an unchanged base_url dropped the credential: %+v", got)
	}
	if got := patch(p.ID, `{"name":"renamed"}`); !got.CredentialSet {
		t.Errorf("no base_url dropped the credential: %+v", got)
	}
	if got := patch(p.ID, `{"base_url":"https://two.example"}`); got.CredentialSet || rig.ciphertext(t, p.ID) != nil {
		t.Errorf("a new base_url kept the credential: %+v", got)
	}
	if b, err := rig.api.Credential(context.Background(), p.ID); b != nil || err != nil {
		t.Errorf("Credential after the base_url change = %q, %v; want nil, nil", b, err)
	}

	q := create()
	if got := patch(q.ID, `{"base_url":"https://two.example","credential":"sk-new"}`); !got.CredentialSet || rig.credential(t, q.ID) != "sk-new" {
		t.Errorf("a new base_url with a credential did not store the new one: %+v", got)
	}
	r := create()
	if got := patch(r.ID, `{"base_url":"https://two.example","credential":null}`); got.CredentialSet {
		t.Errorf("a new base_url with a null credential kept one: %+v", got)
	}
}

// TestOrganizationProviderModelsOfItsOwnProvider: the models listing
// succeeds for a provider of a non-default organization named under that
// organization, by id and by slug, and is the upstream's own list. The 404
// test uses another organization's id, so alone it cannot tell a handler
// that looks the provider up in the right organization from one that always
// uses the default (IMM-2242 review).
func TestOrganizationProviderModelsOfItsOwnProvider(t *testing.T) {
	t.Parallel()
	rig := newOrgProviderRig(t)
	var gotAuth string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"data":[{"id":"m1"},{"id":"m2"}]}`))
	}))
	defer ts.Close()
	rec := rig.as(t, pmSubManagerA, http.MethodPost, orgProviders(rigOrgA), `{"name":"up","kind":"openai_compatible","base_url":"`+ts.URL+`","credential":"sk-up"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup POST = %d %s", rec.Code, rec.Body)
	}
	id := decodeProvider(t, rec).ID
	for _, org := range []string{rigOrgA, "acme"} {
		rec := rig.as(t, pmSubManagerA, http.MethodGet, orgProviders(org)+"/"+id+"/models", "")
		got := decodeModels(t, rec)
		if rec.Code != http.StatusOK || len(got) != 2 || got[0] != "m1" || got[1] != "m2" {
			t.Errorf("GET models under %s = %d %s, want 200 [m1 m2]", org, rec.Code, rec.Body)
		}
	}
	if gotAuth != "Bearer sk-up" {
		t.Errorf("upstream saw auth %q, want the provider's own credential", gotAuth)
	}
}

// TestPatchDropsStoredModelCapabilitiesOnlyForANewTarget (IMM-2718): what a
// provider's models take is asked again when its base URL or credential
// changes, and kept through any other edit.
func TestPatchDropsStoredModelCapabilitiesOnlyForANewTarget(t *testing.T) {
	t.Parallel()
	rig := newOrgProviderRig(t)
	rec := rig.as(t, pmSubManagerA, http.MethodPost, orgProviders(rigOrgA), `{"name":"caps","kind":"openai_compatible","base_url":"https://one.example","credential":"sk-a"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup POST = %d %s", rec.Code, rec.Body)
	}
	p := decodeProvider(t, rec)
	q := sqlc.New(rig.pool)
	id := mustUUID(t, p.ID)
	seed := func() {
		t.Helper()
		if err := q.UpsertModelCapability(context.Background(), sqlc.UpsertModelCapabilityParams{ProviderID: id, Model: "m", Images: "no", Pdfs: "no", Source: capSourceError}); err != nil {
			t.Fatal(err)
		}
	}
	stored := func() int {
		t.Helper()
		rows, err := q.ListModelCapabilitiesOfProvider(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		return len(rows)
	}
	patch := func(body string) {
		t.Helper()
		if rec := rig.as(t, pmSubManagerA, http.MethodPatch, orgProviders(rigOrgA)+"/"+p.ID, body); rec.Code != http.StatusOK {
			t.Fatalf("PATCH %s = %d %s", body, rec.Code, rec.Body)
		}
	}
	seed()
	patch(`{"name":"renamed"}`)
	if n := stored(); n != 1 {
		t.Fatalf("after a rename %d rows are stored, want the 1 kept", n)
	}
	patch(`{"base_url":"https://two.example"}`)
	if n := stored(); n != 0 {
		t.Fatalf("after a new base_url %d rows are stored, want none", n)
	}
	seed()
	patch(`{"credential":"sk-new"}`)
	if n := stored(); n != 0 {
		t.Fatalf("after a new credential %d rows are stored, want none", n)
	}
}
