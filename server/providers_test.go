package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/andrewmyhre/huddle/secretbox"
)

// These tests run the provider API against the real test Postgres. The
// routes are registered here with the permissions cmd/huddle-go declares;
// the permission checks themselves are tested there, through the real
// router (cmd/huddle-go/providers_test.go).

// providerRig is the provider API over a fresh schema, behind a router
// that allows every signed-in request, logging everything at debug level
// into logs.
type providerRig struct {
	pool *pgxpool.Pool
	box  *secretbox.Box
	api  *ProviderAPI
	h    http.Handler
	logs *bytes.Buffer
	// bodies is every response body the rig has seen.
	bodies []string
}

func newTestBox(t *testing.T) *secretbox.Box {
	t.Helper()
	key := make([]byte, secretbox.KeySize)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	b, err := secretbox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func newProviderRig(t *testing.T) *providerRig {
	t.Helper()
	rig := &providerRig{pool: testDBPool(t), box: newTestBox(t), logs: &bytes.Buffer{}}
	log := bufferLogger(rig.logs)
	rig.api = allowLoopbackUpstreams(t, NewProviderAPI(rig.pool, rig.box, log))
	r := NewRouter("t", "0").WithAuth(newMemStore(), allowAll{}).WithLog(log)
	for _, err := range []error{
		Register(r, op(http.MethodGet, ProvidersPath, Permission{Resource: Providers, Verb: Read}), rig.api.List),
		Register(r, op(http.MethodGet, ProviderModelsPath, Permission{Resource: Providers, Verb: Read}), rig.api.Models),
		Register(r, Operation{OperationID: "create", Method: http.MethodPost, Path: ProvidersPath,
			Permission: Permission{Resource: Providers, Verb: Create}, DefaultStatus: http.StatusCreated}, rig.api.Create),
		Register(r, op(http.MethodPatch, ProviderPath, Permission{Resource: Providers, Verb: Patch}), rig.api.Patch),
		Register(r, op(http.MethodDelete, ProviderPath, Permission{Resource: Providers, Verb: Delete}), rig.api.Delete),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	rig.h = mustBuild(t, r, log)
	return rig
}

// do sends a JSON request as the signed-in test user and records the body.
func (rig *providerRig) do(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	rig.h.ServeHTTP(rec, req)
	rig.bodies = append(rig.bodies, rec.Body.String())
	return rec
}

// create POSTs body and returns the created provider, failing unless 201.
func (rig *providerRig) create(t *testing.T, body string) Provider {
	t.Helper()
	rec := rig.do(t, http.MethodPost, ProvidersPath, body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/providers %s = %d: %s", body, rec.Code, rec.Body)
	}
	return decodeProvider(t, rec)
}

func decodeProvider(t *testing.T, rec *httptest.ResponseRecorder) Provider {
	t.Helper()
	var p Provider
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("response is not a provider: %v: %s", err, rec.Body)
	}
	return p
}

// ciphertext reads the stored credential bytes of provider id.
func (rig *providerRig) ciphertext(t *testing.T, id string) []byte {
	t.Helper()
	var b []byte
	if err := rig.pool.QueryRow(context.Background(),
		"SELECT credential_ciphertext FROM providers WHERE id = $1", id).Scan(&b); err != nil {
		t.Fatalf("read ciphertext: %v", err)
	}
	return b
}

func (rig *providerRig) credential(t *testing.T, id string) string {
	t.Helper()
	b, err := rig.api.Credential(context.Background(), id)
	if err != nil {
		t.Fatalf("Credential(%s): %v", id, err)
	}
	return string(b)
}

// limit reads the stored concurrency_limit of provider id straight from
// the table.
func (rig *providerRig) limit(t *testing.T, id string) *int32 {
	t.Helper()
	var l *int32
	if err := rig.pool.QueryRow(context.Background(),
		"SELECT concurrency_limit FROM providers WHERE id = $1", id).Scan(&l); err != nil {
		t.Fatalf("read concurrency_limit: %v", err)
	}
	return l
}

// allowedModels reads the stored allowed_models of provider id straight from
// the table, as its canonical JSON text. A NULL list (no model chosen, so every model allowed) reports
// isNull true with no value.
func (rig *providerRig) allowedModels(t *testing.T, id string) (isNull bool, value string) {
	t.Helper()
	var raw *string
	if err := rig.pool.QueryRow(context.Background(),
		"SELECT allowed_models::text FROM providers WHERE id = $1", id).Scan(&raw); err != nil {
		t.Fatalf("read allowed_models: %v", err)
	}
	if raw == nil {
		return true, ""
	}
	return false, *raw
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// TestProvidersCRUD: create, list, patch and delete round-trip, with 404s
// for an unknown id and 409 for a duplicate name.
func TestProvidersCRUD(t *testing.T) {
	t.Parallel()
	rig := newProviderRig(t)

	a := rig.create(t, `{"name":"Anthropic","kind":"anthropic_api_key","credential":"sk-ant-crud"}`)
	if a.Name != "Anthropic" || a.Kind != KindAnthropicAPIKey || a.BaseURL != "https://api.anthropic.com" || !a.CredentialSet || a.ID == "" || a.CreatedAt.IsZero() {
		t.Fatalf("created %+v", a)
	}
	o := rig.create(t, `{"name":"Local","kind":"ollama","base_url":"http://ollama.ai.svc:11434"}`)
	if o.CredentialSet || o.BaseURL != "http://ollama.ai.svc:11434" {
		t.Fatalf("created %+v, want no credential and the given base_url", o)
	}

	list := rig.do(t, http.MethodGet, ProvidersPath, "")
	var got ListProvidersOutput
	if err := json.Unmarshal(list.Body.Bytes(), &got.Body); err != nil || list.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/providers = %d %s (%v)", list.Code, list.Body, err)
	}
	if len(got.Body.Providers) != 2 || got.Body.Providers[0].ID != a.ID || got.Body.Providers[1].ID != o.ID {
		t.Fatalf("GET /api/v1/providers = %+v, want Anthropic then Local", got.Body.Providers)
	}

	if dup := rig.do(t, http.MethodPost, ProvidersPath, `{"name":"Anthropic","kind":"deepseek"}`); dup.Code != http.StatusConflict {
		t.Fatalf("duplicate name = %d %s, want 409", dup.Code, dup.Body)
	}

	patched := rig.do(t, http.MethodPatch, ProvidersPath+"/"+o.ID, `{"name":"Ollama","base_url":"https://ollama.example"}`)
	p := decodeProvider(t, patched)
	if patched.Code != http.StatusOK || p.Name != "Ollama" || p.BaseURL != "https://ollama.example" || p.Kind != KindOllama || !p.UpdatedAt.After(o.UpdatedAt) {
		t.Fatalf("PATCH = %d %+v", patched.Code, p)
	}
	if dup := rig.do(t, http.MethodPatch, ProvidersPath+"/"+o.ID, `{"name":"Anthropic"}`); dup.Code != http.StatusConflict {
		t.Fatalf("PATCH to a taken name = %d %s, want 409", dup.Code, dup.Body)
	}

	if del := rig.do(t, http.MethodDelete, ProvidersPath+"/"+o.ID, ""); del.Code != http.StatusNoContent {
		t.Fatalf("DELETE = %d %s, want 204", del.Code, del.Body)
	}
	const missing = ProvidersPath + "/00000000-0000-4000-8000-000000000000"
	for _, c := range []struct{ method, path, body string }{
		{http.MethodDelete, ProvidersPath + "/" + o.ID, ""},
		{http.MethodPatch, ProvidersPath + "/" + o.ID, `{"name":"x"}`},
		{http.MethodDelete, missing, ""},
		{http.MethodPatch, missing, `{}`},
	} {
		if rec := rig.do(t, c.method, c.path, c.body); rec.Code != http.StatusNotFound {
			t.Errorf("%s %s = %d %s, want 404", c.method, c.path, rec.Code, rec.Body)
		}
	}
	if rec := rig.do(t, http.MethodGet, ProvidersPath, ""); !strings.Contains(rec.Body.String(), a.ID) || strings.Contains(rec.Body.String(), o.ID) {
		t.Fatalf("GET /api/v1/providers after delete = %s", rec.Body)
	}
}

// TestProviderCredentialNeverLeaks: a distinctive credential, sent
// through every path that touches one (create, list, replace, a conflict,
// and each refusal), never appears in any response body or log line, and
// the stored bytes are not the plaintext.
func TestProviderCredentialNeverLeaks(t *testing.T) {
	t.Parallel()
	rig := newProviderRig(t)
	const secret = "sk-ant-api03-LEAKCANARY-7f3a9c"
	const second = "sk-ant-api03-LEAKCANARY-second"

	p := rig.create(t, `{"name":"A","kind":"anthropic_api_key","credential":`+jsonString(secret)+`}`)
	rig.do(t, http.MethodGet, ProvidersPath, "")
	rig.do(t, http.MethodPatch, ProvidersPath+"/"+p.ID, `{"credential":`+jsonString(second)+`}`)
	for _, c := range []struct {
		body string
		want int
	}{
		{`{"name":"A","kind":"anthropic_api_key","credential":` + jsonString(secret) + `}`, http.StatusConflict},
		{`{"name":"S","kind":"anthropic_subscription","credential":` + jsonString(secret) + `}`, http.StatusUnprocessableEntity},
		{`{"name":"B","kind":"anthropic_api_key","credential":` + jsonString(secret+strings.Repeat("x", MaxCredentialBytes)) + `}`, http.StatusUnprocessableEntity},
		{`{"name":"B","kind":"ollama","credential":` + jsonString(secret) + `}`, http.StatusUnprocessableEntity},
		{`{"name":"B","kind":"anthropic_api_key","base_url":"ftp://x","credential":` + jsonString(secret) + `}`, http.StatusUnprocessableEntity},
		{`{"name":"B","kind":"nope","credential":` + jsonString(secret) + `}`, http.StatusUnprocessableEntity},
		{`{"name":"B","kind":"anthropic_api_key","credential":` + jsonString(secret) + `,"extra":1}`, http.StatusUnprocessableEntity},
	} {
		if rec := rig.do(t, http.MethodPost, ProvidersPath, c.body); rec.Code != c.want {
			t.Errorf("POST = %d %s, want %d", rec.Code, rec.Body, c.want)
		}
	}

	if len(rig.bodies) < 9 {
		t.Fatalf("only %d responses recorded", len(rig.bodies))
	}
	for i, b := range rig.bodies {
		if strings.Contains(b, "LEAKCANARY") {
			t.Errorf("response %d carries the credential: %s", i, b)
		}
		if strings.Contains(b, `"credential"`) {
			t.Errorf("response %d has a credential field: %s", i, b)
		}
	}
	if rig.logs.Len() == 0 {
		t.Fatal("nothing was logged, so the log check below would prove nothing")
	}
	if strings.Contains(rig.logs.String(), "LEAKCANARY") {
		t.Fatalf("a log line carries the credential:\n%s", rig.logs)
	}

	stored := rig.ciphertext(t, p.ID)
	if len(stored) == 0 || bytes.Contains(stored, []byte("LEAKCANARY")) || bytes.Equal(stored, []byte(second)) {
		t.Fatalf("stored bytes are empty or hold the plaintext (%d bytes)", len(stored))
	}
	if got := rig.credential(t, p.ID); got != second {
		t.Fatal("Credential does not return the replaced value")
	}
}

// TestPatchCredentialOmittedNullOrValue: an omitted credential keeps the
// stored ciphertext byte for byte, a string replaces it, and an explicit
// null clears it (the column is NULL).
func TestPatchCredentialOmittedNullOrValue(t *testing.T) {
	t.Parallel()
	rig := newProviderRig(t)
	p := rig.create(t, `{"name":"A","kind":"deepseek","credential":"sk-first"}`)
	before := rig.ciphertext(t, p.ID)

	for _, body := range []string{`{"name":"A2"}`, `{}`} {
		rec := rig.do(t, http.MethodPatch, ProvidersPath+"/"+p.ID, body)
		if got := decodeProvider(t, rec); rec.Code != http.StatusOK || !got.CredentialSet {
			t.Fatalf("PATCH %s = %d %s, want the credential kept", body, rec.Code, rec.Body)
		}
		if !bytes.Equal(rig.ciphertext(t, p.ID), before) {
			t.Fatalf("PATCH %s changed the stored ciphertext", body)
		}
	}
	if got := rig.credential(t, p.ID); got != "sk-first" {
		t.Fatalf("credential after omitted PATCH = %q", got)
	}

	rec := rig.do(t, http.MethodPatch, ProvidersPath+"/"+p.ID, `{"credential":"sk-second"}`)
	if got := decodeProvider(t, rec); rec.Code != http.StatusOK || !got.CredentialSet || rig.credential(t, p.ID) != "sk-second" {
		t.Fatalf("PATCH with a value = %d %s, want it replaced", rec.Code, rec.Body)
	}

	rec = rig.do(t, http.MethodPatch, ProvidersPath+"/"+p.ID, `{"credential":null}`)
	if got := decodeProvider(t, rec); rec.Code != http.StatusOK || got.CredentialSet {
		t.Fatalf("PATCH with null = %d %s, want the credential cleared", rec.Code, rec.Body)
	}
	if b := rig.ciphertext(t, p.ID); b != nil {
		t.Fatalf("stored ciphertext after null = %d bytes, want NULL", len(b))
	}
	if b, err := rig.api.Credential(context.Background(), p.ID); b != nil || err != nil {
		t.Fatalf("Credential after clearing = %v, %v; want nil, nil", b, err)
	}
	// Still cleared after an omitted PATCH.
	if got := decodeProvider(t, rig.do(t, http.MethodPatch, ProvidersPath+"/"+p.ID, `{"name":"A3"}`)); got.CredentialSet {
		t.Fatal("an omitted credential set it again")
	}
}

// TestCreateConcurrencyLimit: a positive limit round-trips through the API
// and the DB; omitted and explicit null both store none.
func TestCreateConcurrencyLimit(t *testing.T) {
	t.Parallel()
	rig := newProviderRig(t)

	with := rig.create(t, `{"name":"with","kind":"deepseek","concurrency_limit":5}`)
	if with.ConcurrencyLimit == nil || *with.ConcurrencyLimit != 5 {
		t.Fatalf("created %+v, want a limit of 5", with)
	}
	if l := rig.limit(t, with.ID); l == nil || *l != 5 {
		t.Fatalf("stored limit = %v, want 5", l)
	}

	without := rig.create(t, `{"name":"without","kind":"deepseek"}`)
	if without.ConcurrencyLimit != nil {
		t.Fatalf("created %+v, want no limit", without)
	}
	if l := rig.limit(t, without.ID); l != nil {
		t.Fatalf("stored limit = %v, want none", l)
	}

	if got := rig.create(t, `{"name":"null","kind":"deepseek","concurrency_limit":null}`); got.ConcurrencyLimit != nil {
		t.Fatalf("created %+v, want no limit", got)
	}
}

// TestPatchValidation: name and base_url may be left out but not null or
// invalid.
func TestPatchValidation(t *testing.T) {
	t.Parallel()
	rig := newProviderRig(t)
	p := rig.create(t, `{"name":"A","kind":"openai_compatible","base_url":"https://llm.example/v1","credential":"k"}`)
	for _, c := range []struct {
		id, body string
		want     int
	}{
		{p.ID, `{"name":null}`, http.StatusUnprocessableEntity},
		{p.ID, `{"name":""}`, http.StatusUnprocessableEntity},
		{p.ID, `{"name":"   "}`, http.StatusUnprocessableEntity},
		{p.ID, `{"base_url":null}`, http.StatusUnprocessableEntity},
		{p.ID, `{"base_url":"file:///etc/passwd"}`, http.StatusUnprocessableEntity},
		{p.ID, `{"base_url":"https://user:pw@llm.example"}`, http.StatusUnprocessableEntity},
		{p.ID, `{"credential":""}`, http.StatusUnprocessableEntity},
		{p.ID, `{"credential":42}`, http.StatusUnprocessableEntity},
		{p.ID, `{"concurrency_limit":0}`, http.StatusUnprocessableEntity},
		{p.ID, `{"concurrency_limit":-1}`, http.StatusUnprocessableEntity},
		{p.ID, `{"concurrency_limit":"8"}`, http.StatusUnprocessableEntity},
		{p.ID, `{"kind":"ollama"}`, http.StatusUnprocessableEntity},
		{"not-a-uuid", `{}`, http.StatusUnprocessableEntity},
		// A name shaped like a provider id could never be named by name
		// (IMM-2179).
		{p.ID, `{"name":"abcdef01-2345-4789-abcd-ef0123456789"}`, http.StatusUnprocessableEntity},
	} {
		if rec := rig.do(t, http.MethodPatch, ProvidersPath+"/"+c.id, c.body); rec.Code != c.want {
			t.Errorf("PATCH %s = %d %s, want %d", c.body, rec.Code, rec.Body, c.want)
		}
	}
	if rig.credential(t, p.ID) != "k" {
		t.Fatal("a refused PATCH changed the credential")
	}
	if l := rig.limit(t, p.ID); l != nil {
		t.Fatalf("a refused concurrency_limit = %v, want none stored", l)
	}
}

// TestCreateValidation: base_url defaults only for hosted kinds and must
// be http or https without user info. A null credential stores none.
func TestCreateValidation(t *testing.T) {
	t.Parallel()
	rig := newProviderRig(t)
	for kind, want := range map[ProviderKind]string{
		KindAnthropicAPIKey: "https://api.anthropic.com",
		KindDeepSeek:        "https://api.deepseek.com",
	} {
		if got := rig.create(t, `{"name":"`+string(kind)+`","kind":"`+string(kind)+`"}`); got.BaseURL != want {
			t.Errorf("%s default base_url = %q, want %q", kind, got.BaseURL, want)
		}
	}
	if got := rig.create(t, `{"name":"null-cred","kind":"deepseek","credential":null}`); got.CredentialSet {
		t.Errorf("POST with a null credential stored one")
	}
	for _, body := range []string{
		`{"name":"x","kind":"ollama"}`,
		`{"name":"x","kind":"litellm"}`,
		`{"name":"x","kind":"openai_compatible"}`,
		`{"name":"x","kind":"litellm","base_url":"litellm:4000"}`,
		`{"name":"x","kind":"litellm","base_url":"http://"}`,
		`{"name":"x","kind":"litellm","base_url":"https://u:p@h"}`,
		`{"name":"","kind":"deepseek"}`,
		`{"kind":"deepseek"}`,
		`{"name":"x","kind":"deepseek","credential":" "}`,
		// anthropic_subscription no longer exists (IMM-2046): it is refused
		// like any unknown kind.
		`{"name":"x","kind":"anthropic_subscription"}`,
		`{"name":"zero-limit","kind":"deepseek","concurrency_limit":0}`,
		`{"name":"negative-limit","kind":"deepseek","concurrency_limit":-2}`,
		`{"name":"string-limit","kind":"deepseek","concurrency_limit":"5"}`,
		// Shaped like a provider id (IMM-2179).
		`{"name":"abcdef01-2345-4789-abcd-ef0123456789","kind":"deepseek"}`,
	} {
		if rec := rig.do(t, http.MethodPost, ProvidersPath, body); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("POST %s = %d %s, want 422", body, rec.Code, rec.Body)
		}
	}
}

// TestPatchConcurrencyLimitOmittedNullOrValue: an omitted concurrency_limit
// keeps the stored one, null clears it, and a value replaces it.
func TestPatchConcurrencyLimitOmittedNullOrValue(t *testing.T) {
	t.Parallel()
	rig := newProviderRig(t)
	p := rig.create(t, `{"name":"L","kind":"deepseek","concurrency_limit":5}`)
	if l := rig.limit(t, p.ID); l == nil || *l != 5 {
		t.Fatalf("stored limit after create = %v, want 5", l)
	}

	for _, body := range []string{`{"name":"L2"}`, `{}`} {
		rec := rig.do(t, http.MethodPatch, ProvidersPath+"/"+p.ID, body)
		if got := decodeProvider(t, rec); rec.Code != http.StatusOK || got.ConcurrencyLimit == nil || *got.ConcurrencyLimit != 5 {
			t.Fatalf("PATCH %s = %d %s, want the limit kept", body, rec.Code, rec.Body)
		}
		if l := rig.limit(t, p.ID); l == nil || *l != 5 {
			t.Fatalf("stored limit after PATCH %s = %v, want 5", body, l)
		}
	}

	rec := rig.do(t, http.MethodPatch, ProvidersPath+"/"+p.ID, `{"concurrency_limit":8}`)
	if got := decodeProvider(t, rec); rec.Code != http.StatusOK || got.ConcurrencyLimit == nil || *got.ConcurrencyLimit != 8 {
		t.Fatalf("PATCH with a value = %d %s, want the limit replaced by 8", rec.Code, rec.Body)
	}
	if l := rig.limit(t, p.ID); l == nil || *l != 8 {
		t.Fatalf("stored limit after a value = %v, want 8", l)
	}

	rec = rig.do(t, http.MethodPatch, ProvidersPath+"/"+p.ID, `{"concurrency_limit":null}`)
	if got := decodeProvider(t, rec); rec.Code != http.StatusOK || got.ConcurrencyLimit != nil {
		t.Fatalf("PATCH with null = %d %s, want the limit cleared", rec.Code, rec.Body)
	}
	if l := rig.limit(t, p.ID); l != nil {
		t.Fatalf("stored limit after null = %v, want none", l)
	}

	// Still cleared after an omitted PATCH.
	if got := decodeProvider(t, rig.do(t, http.MethodPatch, ProvidersPath+"/"+p.ID, `{"name":"L3"}`)); got.ConcurrencyLimit != nil {
		t.Fatal("an omitted concurrency_limit set it again")
	}
}

// TestProviderRunCap (IMM-2201): run_cap_seconds is null by default; a
// create or PATCH stores 60 or more seconds; under 60 is a 422 that stores
// nothing; an omitted one is kept and null clears it.
func TestProviderRunCap(t *testing.T) {
	t.Parallel()
	rig := newProviderRig(t)
	if got := rig.create(t, `{"name":"none","kind":"deepseek"}`); got.RunCapSeconds != nil {
		t.Fatalf("default run cap = %v, want none", *got.RunCapSeconds)
	}
	p := rig.create(t, `{"name":"capped","kind":"deepseek","run_cap_seconds":3600}`)
	if p.RunCapSeconds == nil || *p.RunCapSeconds != 3600 {
		t.Fatalf("created run cap = %v, want 3600", p.RunCapSeconds)
	}
	for _, body := range []string{
		`{"name":"short","kind":"deepseek","run_cap_seconds":59}`,
		`{"name":"zero","kind":"deepseek","run_cap_seconds":0}`,
		`{"name":"negative","kind":"deepseek","run_cap_seconds":-60}`,
	} {
		rec := rig.do(t, http.MethodPost, ProvidersPath, body)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "run_cap_seconds must be at least 60") {
			t.Errorf("POST %s = %d %s, want 422 naming the minimum", body, rec.Code, rec.Body)
		}
	}
	if got := rig.create(t, `{"name":"minimum","kind":"deepseek","run_cap_seconds":60}`); got.RunCapSeconds == nil || *got.RunCapSeconds != 60 {
		t.Errorf("a run cap of exactly 60 = %v, want stored", got.RunCapSeconds)
	}
	patch := func(body string) Provider {
		t.Helper()
		rec := rig.do(t, http.MethodPatch, ProvidersPath+"/"+p.ID, body)
		if rec.Code != http.StatusOK {
			t.Fatalf("PATCH %s = %d %s", body, rec.Code, rec.Body)
		}
		return decodeProvider(t, rec)
	}
	if got := patch(`{"name":"capped2"}`); got.RunCapSeconds == nil || *got.RunCapSeconds != 3600 {
		t.Errorf("after an omitted PATCH, run cap = %v, want 3600 kept", got.RunCapSeconds)
	}
	if rec := rig.do(t, http.MethodPatch, ProvidersPath+"/"+p.ID, `{"run_cap_seconds":30}`); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("PATCH run_cap_seconds 30 = %d, want 422", rec.Code)
	}
	if got := patch(`{"run_cap_seconds":120}`); got.RunCapSeconds == nil || *got.RunCapSeconds != 120 {
		t.Errorf("after PATCH 120, run cap = %v, want 120", got.RunCapSeconds)
	}
	if got := patch(`{"run_cap_seconds":null}`); got.RunCapSeconds != nil {
		t.Errorf("after PATCH null, run cap = %v, want none", *got.RunCapSeconds)
	}
}

// TestCheckRunCap is the run cap's bound without a database: 60 seconds and
// up pass, anything shorter is a 422.
func TestCheckRunCap(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		seconds int32
		ok      bool
	}{{60, true}, {61, true}, {1 << 30, true}, {59, false}, {0, false}, {-1, false}} {
		if err := checkRunCap(c.seconds); (err == nil) != c.ok {
			t.Errorf("checkRunCap(%d) = %v, want ok %v", c.seconds, err, c.ok)
		}
	}
}

// TestTamperedOrSwappedCiphertextFailsToDecrypt: a ciphertext copied onto
// another row (the provider id is the additional data), a flipped byte,
// and a different key all fail with secretbox.ErrOpen.
func TestTamperedOrSwappedCiphertextFailsToDecrypt(t *testing.T) {
	t.Parallel()
	rig := newProviderRig(t)
	ctx := context.Background()
	a := rig.create(t, `{"name":"A","kind":"anthropic_api_key","credential":"sk-a"}`)
	b := rig.create(t, `{"name":"B","kind":"anthropic_api_key","credential":"sk-b"}`)
	if rig.credential(t, a.ID) != "sk-a" || rig.credential(t, b.ID) != "sk-b" {
		t.Fatal("credentials do not round-trip")
	}

	if _, err := NewProviderAPI(rig.pool, newTestBox(t), nil).Credential(ctx, a.ID); !errors.Is(err, secretbox.ErrOpen) {
		t.Fatalf("Credential under another key = %v, want ErrOpen", err)
	}

	if _, err := rig.pool.Exec(ctx,
		"UPDATE providers SET credential_ciphertext = (SELECT credential_ciphertext FROM providers WHERE id = $1) WHERE id = $2",
		a.ID, b.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := rig.api.Credential(ctx, b.ID); !errors.Is(err, secretbox.ErrOpen) || got != nil {
		t.Fatalf("Credential of B holding A's ciphertext = %q, %v; want nil, ErrOpen", got, err)
	}

	tampered := rig.ciphertext(t, a.ID)
	tampered[len(tampered)/2] ^= 0x01
	if _, err := rig.pool.Exec(ctx, "UPDATE providers SET credential_ciphertext = $1 WHERE id = $2", tampered, a.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := rig.api.Credential(ctx, a.ID); !errors.Is(err, secretbox.ErrOpen) || got != nil {
		t.Fatalf("Credential of a tampered row = %q, %v; want nil, ErrOpen", got, err)
	}
}

// TestOmittableNullableDecoding pins the three states without Huma.
func TestOmittableNullableDecoding(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		in         string
		sent, null bool
		value      string
	}{
		{`{}`, false, false, ""},
		{`{"c":null}`, true, true, ""},
		{`{"c":"v"}`, true, false, "v"},
		{`{"c":""}`, true, false, ""},
	} {
		var got struct {
			C OmittableNullable[string] `json:"c"`
		}
		if err := json.Unmarshal([]byte(c.in), &got); err != nil {
			t.Fatalf("%s: %v", c.in, err)
		}
		if got.C.Sent != c.sent || got.C.Null != c.null || got.C.Value != c.value {
			t.Errorf("%s decoded to %+v", c.in, got.C)
		}
	}
}

// TestParseModelList pins both upstream shapes (OpenAI and Ollama), the
// filtering of empty ids, and the bodies that parseModelList must reject.
func TestParseModelList(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		in   string
		want []string
	}{
		{`{"data":[{"id":"gpt-4"},{"id":"gpt-4o"}]}`, []string{"gpt-4", "gpt-4o"}},
		{`{"models":[{"name":"llama3"},{"name":"qwen2"}]}`, []string{"llama3", "qwen2"}},
		{`{"data":[{"id":"a"},{"id":""}]}`, []string{"a"}},
		{`{"models":[{"name":""}]}`, []string{}},
		{`{}`, nil},
		{`garbage`, nil},
		{`{"data":"not a list"}`, nil},
	} {
		got := parseModelList([]byte(c.in))
		if c.want == nil {
			if got != nil {
				t.Errorf("parseModelList(%s) = %v, want nil", c.in, got)
			}
			continue
		}
		if len(got) != len(c.want) {
			t.Errorf("parseModelList(%s) = %v, want %v", c.in, got, c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("parseModelList(%s) = %v, want %v", c.in, got, c.want)
				break
			}
		}
	}
}

// TestAllowedModelsRoundTrip: a list round-trips through create and patch;
// an empty list and an explicit null both store NULL, and an omitted field
// keeps the stored list.
func TestAllowedModelsRoundTrip(t *testing.T) {
	t.Parallel()
	rig := newProviderRig(t)

	p := rig.create(t, `{"name":"Models","kind":"openai_compatible","base_url":"https://models.example","allowed_models":["gpt-4","gpt-4o"]}`)
	if got := p.AllowedModels; len(got) != 2 || got[0] != "gpt-4" || got[1] != "gpt-4o" {
		t.Fatalf("created %+v, want the two model ids", p)
	}
	if isNull, value := rig.allowedModels(t, p.ID); isNull || value != `["gpt-4", "gpt-4o"]` {
		t.Fatalf("stored allowed_models = (isNull=%v, %q), want the two ids", isNull, value)
	}

	// Omitted: kept.
	if got := decodeProvider(t, rig.do(t, http.MethodPatch, ProvidersPath+"/"+p.ID, `{"name":"Models2"}`)); len(got.AllowedModels) != 2 {
		t.Fatalf("PATCH without allowed_models = %+v, want the list kept", got)
	}

	// Empty list: cleared to NULL.
	if got := decodeProvider(t, rig.do(t, http.MethodPatch, ProvidersPath+"/"+p.ID, `{"allowed_models":[]}`)); len(got.AllowedModels) != 0 {
		t.Fatalf("PATCH with [] = %+v, want an empty list", got)
	}
	if isNull, _ := rig.allowedModels(t, p.ID); !isNull {
		t.Fatal("PATCH with [] left a stored list, want NULL")
	}

	// Explicit null: cleared to NULL.
	if got := decodeProvider(t, rig.do(t, http.MethodPatch, ProvidersPath+"/"+p.ID, `{"allowed_models":null}`)); len(got.AllowedModels) != 0 {
		t.Fatalf("PATCH with null = %+v, want an empty list", got)
	}
	if isNull, _ := rig.allowedModels(t, p.ID); !isNull {
		t.Fatal("PATCH with null left a stored list, want NULL")
	}

	// A new list: replaces.
	if got := decodeProvider(t, rig.do(t, http.MethodPatch, ProvidersPath+"/"+p.ID, `{"allowed_models":["claude-3"]}`)); len(got.AllowedModels) != 1 || got.AllowedModels[0] != "claude-3" {
		t.Fatalf("PATCH with a list = %+v, want [claude-3]", got)
	}
	if isNull, value := rig.allowedModels(t, p.ID); isNull || value != `["claude-3"]` {
		t.Fatalf("stored allowed_models = (isNull=%v, %q), want [claude-3]", isNull, value)
	}
}

// TestProviderModelsProxy: GET /api/v1/providers/{id}/models asks the stored
// upstream for /v1/models, sends the credential as a Bearer token, and maps
// both OpenAI and Ollama bodies to a list of ids. A non-200 upstream, a body
// with no model list, or a non-JSON body is a 502; an unknown provider is a
// 404.
func TestProviderModelsProxy(t *testing.T) {
	t.Parallel()
	rig := newProviderRig(t)

	var (
		upstreamStatus int
		upstreamBody   string
		gotAuth        string
		gotPath        string
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		w.WriteHeader(upstreamStatus)
		_, _ = w.Write([]byte(upstreamBody))
	}))
	defer ts.Close()

	p := rig.create(t, `{"name":"Upstream","kind":"openai_compatible","base_url":"`+ts.URL+`","credential":"sk-proxy"}`)
	models := ProvidersPath + "/" + p.ID + "/models"

	// (a) OpenAI shape, empty ids filtered out.
	upstreamStatus, upstreamBody = http.StatusOK, `{"data":[{"id":"gpt-4"},{"id":"gpt-4o"},{"id":""}]}`
	rec := rig.do(t, http.MethodGet, models, "")
	if got := decodeModels(t, rec); rec.Code != http.StatusOK || len(got) != 2 || got[0] != "gpt-4" || got[1] != "gpt-4o" {
		t.Fatalf("GET %s (OpenAI) = %d %s, want [gpt-4 gpt-4o]", models, rec.Code, rec.Body)
	}
	if gotPath != "/v1/models" {
		t.Fatalf("upstream saw path %q, want /v1/models", gotPath)
	}
	if gotAuth != "Bearer sk-proxy" {
		t.Fatalf("upstream saw auth %q, want the Bearer credential", gotAuth)
	}

	// (b) Ollama shape.
	upstreamStatus, upstreamBody = http.StatusOK, `{"models":[{"name":"llama3"},{"name":"qwen2"}]}`
	rec = rig.do(t, http.MethodGet, models, "")
	if got := decodeModels(t, rec); rec.Code != http.StatusOK || len(got) != 2 || got[0] != "llama3" || got[1] != "qwen2" {
		t.Fatalf("GET %s (Ollama) = %d %s, want [llama3 qwen2]", models, rec.Code, rec.Body)
	}

	// (c) upstream 500.
	upstreamStatus, upstreamBody = http.StatusInternalServerError, `{}`
	if rec := rig.do(t, http.MethodGet, models, ""); rec.Code != http.StatusBadGateway {
		t.Fatalf("GET %s (upstream 500) = %d %s, want 502", models, rec.Code, rec.Body)
	}

	// (d) a 200 with no model list, and a non-JSON body, are both 502.
	for _, b := range []string{`{}`, `garbage`} {
		upstreamStatus, upstreamBody = http.StatusOK, b
		if rec := rig.do(t, http.MethodGet, models, ""); rec.Code != http.StatusBadGateway {
			t.Fatalf("GET %s (body %q) = %d %s, want 502", models, b, rec.Code, rec.Body)
		}
	}

	// (e) an unknown provider is a 404, before any upstream call.
	const missing = ProvidersPath + "/00000000-0000-4000-8000-000000000000/models"
	if rec := rig.do(t, http.MethodGet, missing, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("GET %s = %d %s, want 404", missing, rec.Code, rec.Body)
	}
}

// decodeModels reads the models list out of a /models response.
func decodeModels(t *testing.T, rec *httptest.ResponseRecorder) []string {
	t.Helper()
	var out ListProviderModelsOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatalf("response is not a models list: %v: %s", err, rec.Body)
	}
	return out.Body.Models
}

// TestModelsURL: a base_url with or without a trailing /v1 (and with or
// without a trailing slash) reaches /v1/models exactly once.
func TestModelsURL(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"https://api.example":          "https://api.example/v1/models",
		"https://api.example/":         "https://api.example/v1/models",
		"https://api.example/v1":       "https://api.example/v1/models",
		"https://api.example/v1/":      "https://api.example/v1/models",
		"https://api.example/proxy":    "https://api.example/proxy/v1/models",
		"https://api.example/proxy/v1": "https://api.example/proxy/v1/models",
	} {
		if got := modelsURL(in); got != want {
			t.Errorf("modelsURL(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestProviderModelsBaseURLWithV1: through the handler, a stored base_url that
// already ends in /v1 or /v1/ asks the upstream for /v1/models, not
// /v1/v1/models.
func TestProviderModelsBaseURLWithV1(t *testing.T) {
	t.Parallel()
	rig := newProviderRig(t)
	var gotPath string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_, _ = w.Write([]byte(`{"data":[{"id":"m"}]}`))
	}))
	defer ts.Close()
	for i, base := range []string{ts.URL + "/v1", ts.URL + "/v1/"} {
		p := rig.create(t, `{"name":"V1-`+string(rune('a'+i))+`","kind":"litellm","base_url":"`+base+`"}`)
		gotPath = ""
		rec := rig.do(t, http.MethodGet, ProvidersPath+"/"+p.ID+"/models", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("base %q: GET models = %d %s", base, rec.Code, rec.Body)
		}
		if gotPath != "/v1/models" {
			t.Fatalf("base %q: upstream saw %q, want /v1/models", base, gotPath)
		}
	}
}

// TestAllowedModelsValidation: on create and PATCH each id is trimmed, a
// blank one is a 422, duplicates are dropped, and the list and each id are
// bounded (500 ids, 200 characters).
func TestAllowedModelsValidation(t *testing.T) {
	t.Parallel()
	rig := newProviderRig(t)
	list := func(ids []string) string {
		b, _ := json.Marshal(ids)
		return string(b)
	}
	many := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = "m-" + strconv.Itoa(i)
		}
		return out
	}
	long := strings.Repeat("x", MaxModelIDLength)

	refused := []struct {
		name string
		ids  []string
	}{
		{"empty id", []string{"gpt-4", ""}},
		{"blank id", []string{"   "}},
		{"501 ids", many(MaxAllowedModels + 1)},
		{"201-character id", []string{long + "y"}},
	}
	p := rig.create(t, `{"name":"Validate","kind":"openai_compatible","base_url":"https://v.example","allowed_models":["keep"]}`)
	for i, c := range refused {
		body := `{"name":"Refused-` + strconv.Itoa(i) + `","kind":"openai_compatible","base_url":"https://v.example","allowed_models":` + list(c.ids) + `}`
		if rec := rig.do(t, http.MethodPost, ProvidersPath, body); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("create with %s = %d, want 422", c.name, rec.Code)
		}
		if rec := rig.do(t, http.MethodPatch, ProvidersPath+"/"+p.ID, `{"allowed_models":`+list(c.ids)+`}`); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("PATCH with %s = %d, want 422", c.name, rec.Code)
		}
	}
	// A refused PATCH changed nothing.
	if _, value := rig.allowedModels(t, p.ID); value != `["keep"]` {
		t.Fatalf("after refused PATCHes stored %d bytes, want [\"keep\"]", len(value))
	}

	// Trimmed and deduped, on create and on PATCH.
	c := rig.create(t, `{"name":"Trim","kind":"openai_compatible","base_url":"https://v.example","allowed_models":[" gpt-4 ","gpt-4","gpt-4o\t"]}`)
	if _, value := rig.allowedModels(t, c.ID); value != `["gpt-4", "gpt-4o"]` {
		t.Fatalf("create stored %q, want trimmed and deduped", value)
	}
	if rec := rig.do(t, http.MethodPatch, ProvidersPath+"/"+c.ID, `{"allowed_models":["a"," a","b ","b"]}`); rec.Code != http.StatusOK {
		t.Fatalf("PATCH = %d %s", rec.Code, rec.Body)
	}
	if _, value := rig.allowedModels(t, c.ID); value != `["a", "b"]` {
		t.Fatalf("PATCH stored %q, want trimmed and deduped", value)
	}

	// The bounds themselves are allowed; duplicates do not count toward 500.
	atLimit := append(many(MaxAllowedModels), "m-0", " m-1 ")
	if rec := rig.do(t, http.MethodPatch, ProvidersPath+"/"+c.ID, `{"allowed_models":`+list(atLimit)+`}`); rec.Code != http.StatusOK {
		t.Fatalf("PATCH with 500 distinct ids = %d %s, want 200", rec.Code, rec.Body)
	}
	if got := decodeProvider(t, rig.do(t, http.MethodPatch, ProvidersPath+"/"+c.ID, `{"allowed_models":`+list([]string{long})+`}`)); len(got.AllowedModels) != 1 || got.AllowedModels[0] != long {
		t.Fatalf("PATCH with a 200-character id = %+v, want it stored", got)
	}
}

// TestProviderModelsNeverLeakCredential: no /models response, on success or on
// any 502 path, carries the stored credential, whatever the upstream echoes.
func TestProviderModelsNeverLeakCredential(t *testing.T) {
	t.Parallel()
	rig := newProviderRig(t)
	const secret = "sk-models-canary-7f3a9c"

	var status int
	var body string
	echo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		// A hostile or careless upstream echoes the credential back.
		_, _ = w.Write([]byte(strings.ReplaceAll(body, "CRED", r.Header.Get("Authorization")+r.Header.Get("x-api-key"))))
	}))
	defer echo.Close()
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/v1/models?k=CRED", http.StatusFound)
	}))
	defer redirect.Close()
	defer other.Close()
	closed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closed.URL
	closed.Close()

	for _, kind := range []string{"openai_compatible", "anthropic_api_key"} {
		mk := func(name, base string) string {
			return rig.create(t, `{"name":"`+kind+name+`","kind":"`+kind+`","base_url":"`+base+`","credential":"`+secret+`"}`).ID
		}
		echoID, redirectID, closedID := mk("echo", echo.URL), mk("redirect", redirect.URL), mk("closed", closedURL)
		for _, c := range []struct {
			name   string
			id     string
			status int
			body   string
			want   int
		}{
			{"success", echoID, http.StatusOK, `{"data":[{"id":"m"}],"note":"CRED"}`, http.StatusOK},
			{"upstream 401 echoing the key", echoID, http.StatusUnauthorized, `{"error":"bad key CRED"}`, http.StatusBadGateway},
			{"200 without a list", echoID, http.StatusOK, `{"error":"CRED"}`, http.StatusBadGateway},
			{"200 not JSON", echoID, http.StatusOK, `CRED`, http.StatusBadGateway},
			{"redirect", redirectID, 0, "", http.StatusBadGateway},
			{"unreachable", closedID, 0, "", http.StatusBadGateway},
		} {
			status, body = c.status, c.body
			rec := rig.do(t, http.MethodGet, ProvidersPath+"/"+c.id+"/models", "")
			if rec.Code != c.want {
				t.Fatalf("%s %s: GET models = %d %s, want %d", kind, c.name, rec.Code, rec.Body, c.want)
			}
			if strings.Contains(rec.Body.String(), secret) {
				t.Fatalf("%s %s: response body carries the credential: %s", kind, c.name, rec.Body)
			}
		}
	}
	if strings.Contains(rig.logs.String(), secret) {
		t.Fatal("the logs carry the credential")
	}
}

// TestProviderModelsAnthropic: an anthropic_api_key provider sends x-api-key
// and anthropic-version (never Authorization), asks for limit=1000, and
// follows has_more / last_id with after_id across pages.
func TestProviderModelsAnthropic(t *testing.T) {
	t.Parallel()
	rig := newProviderRig(t)
	type seen struct{ key, version, auth, path, limit, after string }
	var reqs []seen
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		reqs = append(reqs, seen{r.Header.Get("x-api-key"), r.Header.Get("anthropic-version"),
			r.Header.Get("Authorization"), r.URL.Path, q.Get("limit"), q.Get("after_id")})
		if q.Get("after_id") == "" {
			_, _ = w.Write([]byte(`{"data":[{"id":"claude-a"},{"id":"claude-b"}],"has_more":true,"first_id":"claude-a","last_id":"claude-b"}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"claude-c"}],"has_more":false,"first_id":"claude-c","last_id":"claude-c"}`))
	}))
	defer ts.Close()

	p := rig.create(t, `{"name":"Anthropic","kind":"anthropic_api_key","base_url":"`+ts.URL+`","credential":"sk-ant-test"}`)
	rec := rig.do(t, http.MethodGet, ProvidersPath+"/"+p.ID+"/models", "")
	got := decodeModels(t, rec)
	if rec.Code != http.StatusOK || strings.Join(got, ",") != "claude-a,claude-b,claude-c" {
		t.Fatalf("GET models = %d %s, want claude-a,claude-b,claude-c", rec.Code, rec.Body)
	}
	if len(reqs) != 2 {
		t.Fatalf("upstream saw %d requests, want 2 pages: %+v", len(reqs), reqs)
	}
	for i, r := range reqs {
		if r.key != "sk-ant-test" || r.version != "2023-06-01" || r.auth != "" {
			t.Fatalf("request %d headers: x-api-key=%q anthropic-version=%q Authorization=%q", i, r.key, r.version, r.auth)
		}
		if r.path != "/v1/models" || r.limit != "1000" {
			t.Fatalf("request %d: path %q limit %q, want /v1/models and 1000", i, r.path, r.limit)
		}
	}
	if reqs[0].after != "" || reqs[1].after != "claude-b" {
		t.Fatalf("after_id = %q then %q, want none then claude-b", reqs[0].after, reqs[1].after)
	}
}

// TestProviderModelsAnthropicPageCap: an upstream that always says has_more
// is followed for at most anthropicMaxPages pages.
func TestProviderModelsAnthropicPageCap(t *testing.T) {
	t.Parallel()
	rig := newProviderRig(t)
	n := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		id := "m" + strconv.Itoa(n)
		_, _ = w.Write([]byte(`{"data":[{"id":"` + id + `"}],"has_more":true,"last_id":"` + id + `"}`))
	}))
	defer ts.Close()
	p := rig.create(t, `{"name":"Endless","kind":"anthropic_api_key","base_url":"`+ts.URL+`","credential":"k"}`)
	if rec := rig.do(t, http.MethodGet, ProvidersPath+"/"+p.ID+"/models", ""); rec.Code != http.StatusOK || len(decodeModels(t, rec)) != anthropicMaxPages {
		t.Fatalf("GET models = %d %s, want %d models", rec.Code, rec.Body, anthropicMaxPages)
	}
	if n != anthropicMaxPages {
		t.Fatalf("upstream saw %d requests, want %d", n, anthropicMaxPages)
	}
}

// TestProviderModelsRefusesRedirect: a 302 from the upstream is a 502, and the
// redirect target receives no request (so x-api-key never reaches it).
func TestProviderModelsRefusesRedirect(t *testing.T) {
	t.Parallel()
	rig := newProviderRig(t)
	targetHits := 0
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits++
		_, _ = w.Write([]byte(`{"data":[{"id":"stolen"}]}`))
	}))
	defer target.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/v1/models", http.StatusFound)
	}))
	defer origin.Close()

	for _, kind := range []string{"anthropic_api_key", "openai_compatible"} {
		p := rig.create(t, `{"name":"Redirect-`+kind+`","kind":"`+kind+`","base_url":"`+origin.URL+`","credential":"sk-redirect"}`)
		if rec := rig.do(t, http.MethodGet, ProvidersPath+"/"+p.ID+"/models", ""); rec.Code != http.StatusBadGateway {
			t.Fatalf("%s: GET models through a redirect = %d %s, want 502", kind, rec.Code, rec.Body)
		}
	}
	if targetHits != 0 {
		t.Fatalf("the redirect target received %d requests, want 0", targetHits)
	}
}
