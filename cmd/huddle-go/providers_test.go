package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/andrewmyhre/go-web-base/core/redis"
	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/secretbox"
	"github.com/andrewmyhre/huddle/server"
)

// The provider routes are registered here, in newRouter, so their
// permissions are tested here, through the real router. Their behaviour is
// tested in server/providers_test.go.

// sessionsOf is a SessionStore holding one session per subject, keyed by a
// valid session id.
type sessionsOf map[string]string

func (s sessionsOf) Create(context.Context, time.Duration, map[string]string) (string, error) {
	return "", errors.New("not supported")
}

func (s sessionsOf) Get(_ context.Context, id string) (map[string]string, error) {
	sub, ok := s[id]
	if !ok {
		return nil, redis.ErrNotFound
	}
	return map[string]string{"sub": sub, "name": "n", "email": "e@example.com", "avatar": ""}, nil
}

func (s sessionsOf) Take(ctx context.Context, id string) (map[string]string, error) {
	return s.Get(ctx, id)
}

func (s sessionsOf) Delete(context.Context, string) error { return nil }

func sessionID(n int) string { return strings.Repeat("0", 63) + string(rune('0'+n)) }

// grantsOnly allows a subject exactly the object/action pairs listed for it.
type grantsOnly map[string]map[string]bool

func (g grantsOnly) Authorize(sub string, _ db.Scope, object, action string) (bool, error) {
	return g[sub][object+": "+action], nil
}

// orgProviderRoutes are the organization provider routes (IMM-2242): the
// same four permissions, checked in the organization's domain.
var orgProviderRoutes = []struct {
	method, path, id string
	perm             server.Permission
}{
	{http.MethodGet, server.OrganizationProvidersPath, "list-organization-providers", server.InOrganization(server.Permission{Resource: server.Providers, Verb: server.Read})},
	{http.MethodGet, server.OrganizationProviderModelsPath, "list-organization-provider-models", server.InOrganization(server.Permission{Resource: server.Providers, Verb: server.Read})},
	{http.MethodPost, server.OrganizationProvidersPath, "create-organization-provider", server.InOrganization(server.Permission{Resource: server.Providers, Verb: server.Create})},
	{http.MethodGet, server.OrganizationInheritedProvidersPath, "list-organization-inherited-providers", server.InOrganization(server.Permission{Resource: server.Providers, Verb: server.Read})},
	{http.MethodGet, server.OrganizationProviderDefaultPath, "get-organization-provider-default", server.InOrganization(server.Permission{Resource: server.Providers, Verb: server.Read})},
	{http.MethodPut, server.OrganizationProviderDefaultPath, "set-organization-provider-default", server.InOrganization(server.Permission{Resource: server.Providers, Verb: server.Patch})},
	{http.MethodPatch, server.OrganizationProviderPath, "patch-organization-provider", server.InOrganization(server.Permission{Resource: server.Providers, Verb: server.Patch})},
	{http.MethodDelete, server.OrganizationProviderPath, "delete-organization-provider", server.InOrganization(server.Permission{Resource: server.Providers, Verb: server.Delete})},
}

// TestOrganizationProviderRoutesDeclareTheirPermissions pins each route's
// permission as organization-scoped: a global permission here would let a
// global grant, and nobody bound only in an organization, through.
func TestOrganizationProviderRoutesDeclareTheirPermissions(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, providers: server.NewProviderAPI(nil, nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]server.RouteInfo{}
	for _, r := range router.Routes() {
		got[r.OperationID] = r
	}
	for _, w := range orgProviderRoutes {
		r := got[w.id]
		if r.Method != w.method || r.Path != w.path || r.Permission != w.perm {
			t.Errorf("route %s = %+v, want %s %s %s", w.id, r, w.method, w.path, w.perm)
		}
	}
}

// TestOrganizationProviderRouteRefusesEveryOtherVerb is the flat routes'
// test for the organization routes: a caller granted exactly one verb is
// refused on the routes of the others.
func TestOrganizationProviderRouteRefusesEveryOtherVerb(t *testing.T) {
	sessions := sessionsOf{}
	authz := grantsOnly{}
	for i, r := range orgProviderRoutes {
		sub := "sub-" + r.id
		sessions[sessionID(i)] = sub
		authz[sub] = map[string]bool{r.perm.String(): true}
	}
	router, err := newRouter(deps{sessions: sessions, authorizer: authz, providers: server.NewProviderAPI(nil, nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	h, err := router.Build(nil)
	if err != nil {
		t.Fatal(err)
	}
	for i, holder := range orgProviderRoutes {
		for _, r := range orgProviderRoutes {
			if r.id == holder.id || r.perm == holder.perm {
				continue
			}
			path := strings.NewReplacer("{orgID}", "00000000-0000-4000-8000-000000000001", "{providerID}", "00000000-0000-4000-8000-000000000000").Replace(r.path)
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(r.method, path, strings.NewReader(`{}`))
			req.Header.Set("Content-Type", "application/json")
			req.AddCookie(&http.Cookie{Name: server.SessionCookie, Value: sessionID(i)})
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Errorf("holder of %s: %s %s = %d, want 403", holder.perm, r.method, path, rec.Code)
			}
		}
	}
}

// TestProvidersAdminCRUDAndManagerDenied runs the four routes through
// newRouter over the real RBAC policy in the test Postgres: the global
// Admin can create, list, patch and delete; a global Manager (which holds
// almost everything else) is refused each with 403.
// providersURL is the default organization's providers route: the flat
// /api/v1/providers routes are gone (IMM-2245).
var providersURL = server.OrganizationsPath + "/" + db.DefaultOrganizationID + "/providers"

func TestProvidersAdminCRUDAndManagerDenied(t *testing.T) {
	const admin, manager = "100000000000000000001", "100000000000000000002"
	pool := testPool(t)
	e, err := db.NewEnforcer(context.Background(), pool, admin)
	if err != nil {
		t.Fatal(err)
	}
	// The operator is Owner of the organization, as migration 000030 makes
	// it; its global Admin binding grants no provider access (IMM-2254). The
	// manager is an Organization Manager there.
	domain := db.OrganizationDomain(db.DefaultOrganization())
	for _, g := range [][3]string{{admin, db.OrganizationOwnerRole, domain}, {manager, db.OrganizationManagerRole, domain}} {
		if _, err := e.AddGroupingPolicy(g[0], g[1], g[2]); err != nil {
			t.Fatal(err)
		}
	}
	box, err := secretbox.New(make([]byte, secretbox.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	authz := server.CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}
	router, err := newRouter(deps{
		sessions:   sessionsOf{sessionID(1): admin, sessionID(2): manager},
		authorizer: authz, roles: authz,
		providers: server.NewProviderAPI(pool, box, nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	h, err := router.Build(nil)
	if err != nil {
		t.Fatal(err)
	}
	do := func(as int, method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.AddCookie(&http.Cookie{Name: server.SessionCookie, Value: sessionID(as)})
		h.ServeHTTP(rec, req)
		return rec
	}

	created := do(1, http.MethodPost, providersURL, `{"name":"A","kind":"anthropic_api_key","credential":"sk-admin"}`)
	if created.Code != http.StatusCreated {
		t.Fatalf("admin POST = %d %s", created.Code, created.Body)
	}
	id := between(created.Body.String(), `"id":"`, `"`)
	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{http.MethodGet, providersURL, "", http.StatusOK},
		{http.MethodPatch, providersURL + "/" + id, `{"name":"B"}`, http.StatusOK},
	} {
		if rec := do(1, c.method, c.path, c.body); rec.Code != c.want {
			t.Errorf("admin %s %s = %d %s, want %d", c.method, c.path, rec.Code, rec.Body, c.want)
		}
	}

	// An Organization Manager holds Providers: Read since IMM-2240 (Organization
	// Manager gets it, so whoever creates projects can choose their
	// providers), and the credential still never leaves.
	if rec := do(2, http.MethodGet, providersURL, ""); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "sk-admin") {
		t.Errorf("manager GET %s = %d %s, want 200 without the credential", providersURL, rec.Code, rec.Body)
	}
	for _, c := range []struct{ method, path, body string }{
		{http.MethodPost, providersURL, `{"name":"M","kind":"deepseek"}`},
		{http.MethodPatch, providersURL + "/" + id, `{"name":"M"}`},
		{http.MethodDelete, providersURL + "/" + id, ""},
	} {
		rec := do(2, c.method, c.path, c.body)
		if rec.Code != http.StatusForbidden {
			t.Errorf("manager %s %s = %d %s, want 403", c.method, c.path, rec.Code, rec.Body)
		}
		if strings.Contains(rec.Body.String(), "sk-admin") {
			t.Errorf("manager %s response carries the credential", c.method)
		}
	}

	if rec := do(1, http.MethodDelete, providersURL+"/"+id, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("admin DELETE = %d %s", rec.Code, rec.Body)
	}
	if rec := do(1, http.MethodGet, providersURL, ""); rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte(`"providers":[]`)) {
		t.Fatalf("admin GET after delete = %d %s", rec.Code, rec.Body)
	}
}

func between(s, start, end string) string {
	_, after, _ := strings.Cut(s, start)
	v, _, _ := strings.Cut(after, end)
	return v
}

// TestServeRefusesABadCredentialsKey: credentials are sealed with the key,
// so a database without a key that is 32 bytes of base64 is refused before
// dialling, and the error does not quote the key. The DSN points at nothing:
// reaching a connection would fail differently.
func TestServeRefusesABadCredentialsKey(t *testing.T) {
	short := base64.StdEncoding.EncodeToString([]byte("only-sixteen-byt"))
	for _, key := range []string{"", short, "not base64 at all!", base64.StdEncoding.EncodeToString(make([]byte, 33))} {
		cleanEnv(t)
		t.Setenv("HUDDLE_DATABASE_DSN", "postgres://huddle@127.0.0.1:1/none")
		t.Setenv("HUDDLE_CREDENTIALS_KEY", key)
		err := runServe(t.Context())
		if err == nil || !strings.Contains(err.Error(), "HUDDLE_CREDENTIALS_KEY") {
			t.Fatalf("serve with key %q = %v, want a refusal naming HUDDLE_CREDENTIALS_KEY", key, err)
		}
		if key != "" && (strings.Contains(err.Error(), key) || strings.Contains(err.Error(), "sixteen")) {
			t.Fatalf("serve error quotes the key: %v", err)
		}
		if strings.Contains(err.Error(), "ping") || strings.Contains(err.Error(), "migrat") {
			t.Fatalf("serve dialled the database before validating the key: %v", err)
		}
	}
}

// testPool migrates a fresh schema in the test Postgres and returns a pool
// over it; the schema is dropped when the test ends.
func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	dsn := os.Getenv("HUDDLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Fatal("HUDDLE_TEST_DATABASE_URL is not set; see deploy/test-services/README.md")
	}
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		t.Fatal(err)
	}
	schema := "t_" + hex.EncodeToString(buf)
	ident := pgx.Identifier{schema}.Sanitize()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect to test database: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+ident); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, err := pgx.Connect(context.Background(), dsn)
		if err != nil {
			t.Errorf("connect to drop schema: %v", err)
			return
		}
		defer func() { _ = c.Close(context.Background()) }()
		if _, err := c.Exec(context.Background(), "DROP SCHEMA "+ident+" CASCADE"); err != nil {
			t.Errorf("drop schema: %v", err)
		}
	})
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	if err := db.MigrateWithConfig(ctx, cfg.ConnConfig); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	pool, err := db.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	// Migration 000031 deletes the empty default organization; these
	// fixtures put their projects in it, so recreate it (as 000015 did).
	if _, err := pool.Exec(ctx, `INSERT INTO organizations (id, slug, name, created_by) VALUES ($1, 'default', 'Default', 'system') ON CONFLICT DO NOTHING`, db.DefaultOrganizationID); err != nil {
		t.Fatalf("seed the default organization: %v", err)
	}
	return pool
}
