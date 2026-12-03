package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/secretbox"
	"github.com/andrewmyhre/huddle/server"
)

// TestInstallProviderRoutesPermissions: the install-provider routes
// (IMM-2727) are registered at /api/v1/admin/providers, outside /orgs/{orgID},
// each with its own global InstallProviders permission and none in an
// organization's or a project's domain. The behaviour is in
// TestInstallProviderRoutes below and in server/providers_install_test.go.
func TestInstallProviderRoutesPermissions(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, providers: server.NewProviderAPI(nil, nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]server.RouteInfo{}
	for _, r := range router.Routes() {
		got[r.OperationID] = r
	}
	in := func(v server.Verb) server.Permission {
		return server.Permission{Resource: server.InstallProviders, Verb: v}
	}
	for _, w := range []struct {
		method, id, path string
		perm             server.Permission
	}{
		{http.MethodGet, "list-install-providers", "/api/v1/admin/providers", in(server.Read)},
		{http.MethodGet, "list-install-provider-models", "/api/v1/admin/providers/{providerID}/models", in(server.Read)},
		{http.MethodPost, "create-install-provider", "/api/v1/admin/providers", in(server.Create)},
		{http.MethodPatch, "patch-install-provider", "/api/v1/admin/providers/{providerID}", in(server.Patch)},
		{http.MethodDelete, "delete-install-provider", "/api/v1/admin/providers/{providerID}", in(server.Delete)},
		{http.MethodGet, "get-install-provider-default", "/api/v1/admin/provider-default", in(server.Read)},
		{http.MethodPut, "set-install-provider-default", "/api/v1/admin/provider-default", in(server.Patch)},
	} {
		r, ok := got[w.id]
		if !ok {
			t.Errorf("route %s is not registered", w.id)
			continue
		}
		if r.Method != w.method || r.Path != w.path || r.Permission != w.perm {
			t.Errorf("route %s = %+v, want %s %s %v", w.id, r, w.method, w.path, w.perm)
		}
		if strings.Contains(r.Path, "{"+server.OrganizationIDParam+"}") {
			t.Errorf("route %s is under /orgs/{orgID}", w.id)
		}
	}
}

// TestInstallProviderRoutes (IMM-2727) runs the routes through the real
// router, enforcer and role graph over Postgres. Only the global Admin
// reaches them: a Provider Manager, an Owner, an Organization Admin and a
// plain member of an organization are all 403 on every route, and so is a
// user bound nowhere. The credential is never returned, an install provider
// is not in any organization's list and cannot be reached through
// /orgs/{orgID}, and an organization's provider cannot be reached through
// the install routes.
func TestInstallProviderRoutes(t *testing.T) {
	const (
		admin    = "100000000000000000001"
		manager  = "100000000000000000002"
		owner    = "100000000000000000003"
		orgAdmin = "100000000000000000004"
		member   = "100000000000000000005"
		nobody   = "100000000000000000006"
	)
	pool := testPool(t)
	e, err := db.NewEnforcer(context.Background(), pool, admin)
	if err != nil {
		t.Fatal(err)
	}
	domain := db.OrganizationDomain(db.DefaultOrganization())
	for _, g := range [][3]string{
		{manager, db.ProviderManagerRole, domain},
		{owner, db.OrganizationOwnerRole, domain},
		{orgAdmin, db.OrganizationAdminRole, domain},
		{member, "Contributor", domain},
	} {
		if _, err := e.AddGroupingPolicy(g[0], g[1], g[2]); err != nil {
			t.Fatal(err)
		}
	}
	box, err := secretbox.New(make([]byte, secretbox.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	authz := server.CasbinAuthorizer{Enforcer: e}
	router, err := newRouter(deps{
		sessions:   sessionsOf{sessionID(1): admin, sessionID(2): manager, sessionID(3): owner, sessionID(4): orgAdmin, sessionID(5): member, sessionID(6): nobody},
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
	const secret = "sk-install-secret"
	orgProviders := server.OrganizationsPath + "/" + db.DefaultOrganizationID + "/providers"

	// Before any install provider exists the list is empty and no row exists.
	if rec := do(1, http.MethodGet, server.AdminProvidersPath, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"providers":[]`) {
		t.Fatalf("Admin GET before any = %d %s, want 200 with none", rec.Code, rec.Body)
	}
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM organizations WHERE is_install`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("install organization rows after a read = %d, %v, want 0 (only a create makes it)", n, err)
	}
	if rec := do(1, http.MethodPatch, server.AdminProvidersPath+"/11111111-1111-4111-8111-111111111111", `{"name":"x"}`); rec.Code != http.StatusNotFound {
		t.Errorf("Admin PATCH before any = %d %s, want 404", rec.Code, rec.Body)
	}

	created := do(1, http.MethodPost, server.AdminProvidersPath, `{"name":"shared","kind":"deepseek","credential":"`+secret+`","concurrency_limit":2,"allowed_models":["deepseek-chat"],"run_cap_seconds":600}`)
	if created.Code != http.StatusCreated {
		t.Fatalf("Admin POST = %d %s", created.Code, created.Body)
	}
	id := between(created.Body.String(), `"id":"`, `"`)
	if !strings.Contains(created.Body.String(), `"credential_set":true`) {
		t.Errorf("Admin POST body = %s, want credential_set true", created.Body)
	}
	var orgID string
	if err := pool.QueryRow(context.Background(), `SELECT organization_id::text FROM providers WHERE id = $1`, id).Scan(&orgID); err != nil || orgID != db.InstallOrganizationID {
		t.Fatalf("stored organization = %q, %v, want the install organization", orgID, err)
	}
	// A second create reuses the one row.
	if rec := do(1, http.MethodPost, server.AdminProvidersPath, `{"name":"second","kind":"deepseek"}`); rec.Code != http.StatusCreated {
		t.Fatalf("Admin second POST = %d %s", rec.Code, rec.Body)
	}
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM organizations WHERE is_install AND slug = $1`, db.InstallOrganizationSlug).Scan(&n); err != nil || n != 1 {
		t.Fatalf("install organization rows = %d, %v, want 1", n, err)
	}

	// The Admin's whole round trip, and the credential in none of it.
	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{http.MethodGet, server.AdminProvidersPath, "", http.StatusOK},
		{http.MethodPatch, server.AdminProvidersPath + "/" + id, `{"name":"renamed"}`, http.StatusOK},
		{http.MethodPatch, server.AdminProvidersPath + "/" + id, `{"credential":"sk-new-secret"}`, http.StatusOK},
	} {
		rec := do(1, c.method, c.path, c.body)
		if rec.Code != c.want {
			t.Errorf("Admin %s %s = %d %s, want %d", c.method, c.path, rec.Code, rec.Body, c.want)
		}
		if strings.Contains(rec.Body.String(), secret) || strings.Contains(rec.Body.String(), "sk-new-secret") || strings.Contains(rec.Body.String(), "credential_ciphertext") {
			t.Errorf("Admin %s %s response carries a credential: %s", c.method, c.path, rec.Body)
		}
	}
	if rec := do(1, http.MethodGet, server.AdminProvidersPath, ""); !strings.Contains(rec.Body.String(), `"name":"renamed"`) || !strings.Contains(rec.Body.String(), `"credential_set":true`) {
		t.Errorf("Admin GET after the patch = %s, want the renamed provider with credential_set", rec.Body)
	}

	// The install default: the Admin sets it to the provider and a model it
	// allows and reads it back, and a refused caller below changes nothing.
	if rec := do(1, http.MethodGet, server.AdminProviderDefaultPath, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"provider_id":null`) || !strings.Contains(rec.Body.String(), `"model":null`) {
		t.Errorf("Admin GET default before any = %d %s, want 200 with nulls", rec.Code, rec.Body)
	}
	if rec := do(1, http.MethodPut, server.AdminProviderDefaultPath, `{"provider_id":"`+id+`","model":"deepseek-chat"}`); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"model":"deepseek-chat"`) {
		t.Errorf("Admin PUT default = %d %s, want 200", rec.Code, rec.Body)
	}
	if rec := do(1, http.MethodPut, server.AdminProviderDefaultPath, `{"provider_id":"`+id+`"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("Admin PUT default with no model = %d %s, want 422", rec.Code, rec.Body)
	}

	// Nobody but the Admin reaches any of the seven routes, in any role.
	routes := []struct{ method, path, body string }{
		{http.MethodGet, server.AdminProvidersPath, ""},
		{http.MethodPost, server.AdminProvidersPath, `{"name":"x","kind":"deepseek"}`},
		{http.MethodGet, server.AdminProvidersPath + "/" + id + "/models", ""},
		{http.MethodPatch, server.AdminProvidersPath + "/" + id, `{"name":"stolen"}`},
		{http.MethodDelete, server.AdminProvidersPath + "/" + id, ""},
		{http.MethodGet, server.AdminProviderDefaultPath, ""},
		{http.MethodPut, server.AdminProviderDefaultPath, `{"provider_id":"` + id + `","model":"deepseek-chat"}`},
	}
	for as, who := range map[int]string{2: "Provider Manager", 3: "Organization Owner", 4: "Organization Admin", 5: "member", 6: "unbound user"} {
		for _, c := range routes {
			rec := do(as, c.method, c.path, c.body)
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s %s %s = %d %s, want 403", who, c.method, c.path, rec.Code, rec.Body)
			}
			if strings.Contains(rec.Body.String(), secret) {
				t.Errorf("%s %s response carries the credential", who, c.method)
			}
		}
	}
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM providers WHERE organization_id = $1 AND name IN ('stolen', 'x')`, db.InstallOrganizationID).Scan(&n); err != nil || n != 0 {
		t.Errorf("a refused write changed the install providers: %d, %v", n, err)
	}

	// An install provider is never in an organization's reach.
	if rec := do(2, http.MethodGet, orgProviders, ""); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "renamed") || strings.Contains(rec.Body.String(), "second") {
		t.Errorf("Provider Manager GET %s = %d %s, want 200 without an install provider", orgProviders, rec.Code, rec.Body)
	}
	for _, ref := range []string{db.InstallOrganizationID, db.InstallOrganizationSlug} {
		path := server.OrganizationsPath + "/" + ref + "/providers"
		for _, c := range []struct{ method, path, body string }{
			{http.MethodGet, path, ""},
			{http.MethodPost, path, `{"name":"y","kind":"deepseek"}`},
			{http.MethodPatch, path + "/" + id, `{"name":"stolen"}`},
			{http.MethodDelete, path + "/" + id, ""},
			{http.MethodGet, path + "/" + id + "/models", ""},
		} {
			// The Admin holds no provider permission in any organization,
			// so a request the guard answered would be 403 or 404; it
			// must never succeed.
			if rec := do(1, c.method, c.path, c.body); rec.Code != http.StatusNotFound && rec.Code != http.StatusForbidden {
				t.Errorf("Admin %s %s = %d %s, want 404 or 403", c.method, c.path, rec.Code, rec.Body)
			}
		}
	}

	// An organization's provider is 404 through the install routes.
	own := do(2, http.MethodPost, orgProviders, `{"name":"own","kind":"deepseek"}`)
	if own.Code != http.StatusCreated {
		t.Fatalf("Provider Manager POST = %d %s", own.Code, own.Body)
	}
	ownID := between(own.Body.String(), `"id":"`, `"`)
	for _, c := range []struct{ method, path, body string }{
		{http.MethodPatch, server.AdminProvidersPath + "/" + ownID, `{"name":"taken"}`},
		{http.MethodDelete, server.AdminProvidersPath + "/" + ownID, ""},
		{http.MethodGet, server.AdminProvidersPath + "/" + ownID + "/models", ""},
	} {
		if rec := do(1, c.method, c.path, c.body); rec.Code != http.StatusNotFound {
			t.Errorf("Admin %s %s of an organization's provider = %d %s, want 404", c.method, c.path, rec.Code, rec.Body)
		}
	}
	if rec := do(1, http.MethodGet, server.AdminProvidersPath, ""); strings.Contains(rec.Body.String(), `"name":"own"`) {
		t.Errorf("Admin list holds an organization's provider: %s", rec.Body)
	}
	// And an install provider is 404 through the organization's routes.
	if rec := do(2, http.MethodPatch, orgProviders+"/"+id, `{"name":"stolen"}`); rec.Code != http.StatusNotFound {
		t.Errorf("Provider Manager PATCH of an install provider = %d %s, want 404", rec.Code, rec.Body)
	}
	if rec := do(2, http.MethodDelete, orgProviders+"/"+id, ""); rec.Code != http.StatusNotFound {
		t.Errorf("Provider Manager DELETE of an install provider = %d %s, want 404", rec.Code, rec.Body)
	}

	// IMM-2731: the organization reads the install providers it inherits, a
	// Provider Manager through Providers: Read, a plain member refused, and
	// the answer holds no organization's provider, kind, base URL or credential.
	inherited := server.OrganizationsPath + "/" + db.DefaultOrganizationID + "/inherited-providers"
	rec := do(2, http.MethodGet, inherited, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":"renamed"`) || !strings.Contains(rec.Body.String(), `"allowed_models":["deepseek-chat"]`) || !strings.Contains(rec.Body.String(), `"concurrency_limit":2`) {
		t.Errorf("Provider Manager GET inherited = %d %s, want the install provider with its models and limit", rec.Code, rec.Body)
	}
	for _, bad := range []string{`"name":"own"`, secret, "sk-new-secret", "credential", "base_url", `"kind"`} {
		if strings.Contains(rec.Body.String(), bad) {
			t.Errorf("inherited list holds %s: %s", bad, rec.Body)
		}
	}
	if r := do(5, http.MethodGet, inherited, ""); r.Code != http.StatusForbidden {
		t.Errorf("member GET inherited = %d %s, want 403", r.Code, r.Body)
	}
	if r := do(1, http.MethodGet, inherited, ""); r.Code != http.StatusForbidden && r.Code != http.StatusNotFound {
		t.Errorf("Admin GET inherited = %d %s, want 403 or 404 (it holds no Providers permission in an organization)", r.Code, r.Body)
	}

	// Delete, and only the install provider goes.
	if rec := do(1, http.MethodDelete, server.AdminProvidersPath+"/"+id, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("Admin DELETE = %d %s", rec.Code, rec.Body)
	}
	if rec := do(1, http.MethodDelete, server.AdminProvidersPath+"/"+id, ""); rec.Code != http.StatusNotFound {
		t.Errorf("Admin second DELETE = %d %s, want 404", rec.Code, rec.Body)
	}
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM providers WHERE id = $1`, ownID).Scan(&n); err != nil || n != 1 {
		t.Errorf("the organization's provider count = %d, %v, want 1", n, err)
	}
}
