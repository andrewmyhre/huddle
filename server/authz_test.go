package server

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.uber.org/zap"
)

// rbacLines returns the rbac-scope entries logged into buf.
func rbacLines(t *testing.T, buf interface{ String() string }) []map[string]any {
	t.Helper()
	var out []map[string]any
	if buf.String() == "" {
		return nil
	}
	for _, e := range logEntries(t, buf) {
		if e["scope"] == "rbac" {
			out = append(out, e)
		}
	}
	return out
}

func request(h http.Handler, method, path, cookie string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, nil)
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: SessionCookie, Value: cookie})
	}
	h.ServeHTTP(rec, req)
	return rec
}

// TestGuardFailsClosedWithoutWhatItNeeds: core's Build no longer refuses a
// route the router could not authorize once a Guard decides every route, so
// the Guard fails closed itself: no session store means nobody is signed in
// (401), and a role route with no authorizer is 503, never allowed.
func TestGuardFailsClosedWithoutWhatItNeeds(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		router func() *Router
		perm   Permission
		cookie string
		want   int
	}{
		"authenticated, no session store": {func() *Router { return NewRouter("t", "0") }, Authenticated, testSessionID, http.StatusUnauthorized},
		"role, no session store":          {func() *Router { return NewRouter("t", "0") }, projectsRead, testSessionID, http.StatusUnauthorized},
		"role, no authorizer":             {func() *Router { return NewRouter("t", "0").WithAuth(newMemStore(), nil) }, projectsRead, testSessionID, http.StatusServiceUnavailable},
		"role, no authorizer, anonymous":  {func() *Router { return NewRouter("t", "0").WithAuth(newMemStore(), nil) }, projectsRead, "", http.StatusUnauthorized},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r := c.router()
			reached := false
			if err := Register(r, op(http.MethodGet, "/x", c.perm), func(ctx context.Context, in *struct{}) (*okOutput, error) {
				reached = true
				return okHandler(ctx, in)
			}); err != nil {
				t.Fatalf("Register: %v", err)
			}
			rec := request(mustBuild(t, r, nil), http.MethodGet, "/x", c.cookie)
			if rec.Code != c.want || reached {
				t.Fatalf("GET /x = %d (handler reached %v), want %d without reaching the handler", rec.Code, reached, c.want)
			}
		})
	}
	// Public needs nothing, and Authenticated needs no authorizer.
	r := NewRouter("t", "0").WithAuth(newMemStore(), nil)
	if err := Register(r, op(http.MethodGet, "/x", Authenticated), okHandler); err != nil {
		t.Fatal(err)
	}
	if rec := request(mustBuild(t, r, nil), http.MethodGet, "/x", testSessionID); rec.Code != http.StatusOK {
		t.Fatalf("Authenticated route without an authorizer = %d, want 200", rec.Code)
	}
}

func TestAuthenticatedRoute(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	store := newMemStore()
	r := NewRouter("t", "0").WithAuth(store, nil).WithLog(bufferLogger(&buf))
	if err := Register(r, op(http.MethodGet, MePath, Authenticated), NewMe(nil, nil, nil)); err != nil {
		t.Fatal(err)
	}
	h := mustBuild(t, r, bufferLogger(&buf))

	// No cookie, a malformed one and an unknown one are all 401, with a
	// deny line naming no subject.
	for name, cookie := range map[string]string{
		"none":      "",
		"malformed": "not-a-session-id",
		"unknown":   "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff",
	} {
		buf.Reset()
		rec := request(h, http.MethodGet, MePath, cookie)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s cookie: GET /api/v1/me = %d, want 401: %s", name, rec.Code, rec.Body)
		}
		lines := rbacLines(t, &buf)
		if len(lines) != 1 || lines[0]["decision"] != "deny" || lines[0]["subject"] != "" ||
			lines[0]["object"] != authenticatedObject || lines[0]["domain"] != "global" {
			t.Fatalf("%s cookie: rbac lines = %v, want one deny with no subject", name, lines)
		}
		if lines[0]["request_id"] != rec.Header().Get(RequestIDHeader) {
			t.Fatalf("rbac request_id = %v, want the response's %q", lines[0]["request_id"], rec.Header().Get(RequestIDHeader))
		}
	}

	buf.Reset()
	rec := request(h, http.MethodGet, MePath, testSessionID)
	if rec.Code != http.StatusOK {
		t.Fatalf("signed in: GET /api/v1/me = %d, want 200: %s", rec.Code, rec.Body)
	}
	want := `{"id":"` + testSub + `","name":"Test User","email":"test@example.com","avatar":"https://example.com/a.png","roles":[],"multiple_organizations":false}`
	if got := bytes.TrimSpace(rec.Body.Bytes()); string(got) != want {
		t.Fatalf("GET /api/v1/me body = %s, want %s", got, want)
	}
	lines := rbacLines(t, &buf)
	if len(lines) != 1 || lines[0]["decision"] != "allow" || lines[0]["subject"] != testSub {
		t.Fatalf("rbac lines = %v, want one allow for %s", lines, testSub)
	}

	// A store outage is a 503, never a 500 and never "signed out".
	store.fail = true
	if rec := request(h, http.MethodGet, MePath, testSessionID); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("store down: GET /api/v1/me = %d, want 503", rec.Code)
	}
}

func TestRoleRouteAsksTheAuthorizer(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	g := &grants{allowed: map[string]bool{}}
	r := NewRouter("t", "0").WithAuth(newMemStore(), g).WithLog(bufferLogger(&buf))
	if err := Register(r, op(http.MethodGet, "/projects", projectsRead), okHandler); err != nil {
		t.Fatal(err)
	}
	h := mustBuild(t, r, bufferLogger(&buf))

	if rec := request(h, http.MethodGet, "/projects", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous: %d, want 401", rec.Code)
	}
	if len(g.calls) != 0 {
		t.Fatalf("authorizer asked about an anonymous request: %v", g.calls)
	}

	buf.Reset()
	if rec := request(h, http.MethodGet, "/projects", testSessionID); rec.Code != http.StatusForbidden {
		t.Fatalf("no grant: %d, want 403", rec.Code)
	}
	if want := testSub + "|global|Projects|Read"; len(g.calls) != 1 || g.calls[0] != want {
		t.Fatalf("authorizer calls = %v, want [%s]", g.calls, want)
	}
	lines := rbacLines(t, &buf)
	if len(lines) != 1 || lines[0]["decision"] != "deny" || lines[0]["subject"] != testSub ||
		lines[0]["object"] != "Projects" || lines[0]["action"] != "Read" {
		t.Fatalf("rbac lines = %v, want one deny of Projects Read for %s", lines, testSub)
	}

	buf.Reset()
	g.allowed[testSub+"|Projects|Read"] = true
	if rec := request(h, http.MethodGet, "/projects", testSessionID); rec.Code != http.StatusOK {
		t.Fatalf("granted: %d, want 200", rec.Code)
	}
	if lines := rbacLines(t, &buf); len(lines) != 1 || lines[0]["decision"] != "allow" {
		t.Fatalf("rbac lines = %v, want one allow", lines)
	}

	buf.Reset()
	g.err = errors.New("enforcer broke")
	if rec := request(h, http.MethodGet, "/projects", testSessionID); rec.Code != http.StatusForbidden {
		t.Fatalf("authorizer error: %d, want 403", rec.Code)
	}
	if lines := rbacLines(t, &buf); len(lines) != 1 || lines[0]["decision"] != "deny" {
		t.Fatalf("rbac lines = %v, want one deny", lines)
	}
}

func TestPlainHandlerRouteIsGuardedToo(t *testing.T) {
	t.Parallel()
	r := NewRouter("t", "0").WithAuth(newMemStore(), nil)
	reached := false
	if err := RegisterHandler(r, op(http.MethodGet, "/plain", Authenticated), http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		reached = true
	})); err != nil {
		t.Fatal(err)
	}
	h := mustBuild(t, r, zap.NewNop())
	rec := request(h, http.MethodGet, "/plain", "")
	if rec.Code != http.StatusUnauthorized || reached {
		t.Fatalf("anonymous: %d (handler reached %v), want 401 without reaching the handler", rec.Code, reached)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Fatalf("Content-Type = %q, want application/problem+json", ct)
	}
	if rec := request(h, http.MethodGet, "/plain", testSessionID); rec.Code != http.StatusOK || !reached {
		t.Fatalf("signed in: %d (reached %v), want 200", rec.Code, reached)
	}
}

// TestProjectScopedRouteAsksInTheProjectsDomain: the guard authorizes a
// project-scoped route in the domain its {projectID} names, canonicalised
// to the lowercase uuid bindings use; a value that is not a uuid names no
// project, so it is checked in global only. Both Huma and plain routes.
func TestProjectScopedRouteAsksInTheProjectsDomain(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	g := &grants{allowed: map[string]bool{}}
	r := NewRouter("t", "0").WithAuth(newMemStore(), g).WithLog(bufferLogger(&buf))
	read := InProject(projectsRead)
	if err := Register(r, op(http.MethodGet, "/projects/{projectID}", read), okHandler); err != nil {
		t.Fatal(err)
	}
	if err := RegisterHandler(r, op(http.MethodGet, "/plain/{projectID}", read), http.NotFoundHandler()); err != nil {
		t.Fatal(err)
	}
	h := mustBuild(t, r, bufferLogger(&buf))
	const id = "0f0e0d0c-0b0a-4908-8706-050403020100"
	for _, c := range []struct{ path, domain string }{
		{"/projects/" + id, id},
		{"/projects/" + strings.ToUpper(id), id},
		{"/plain/" + id, id},
		{"/projects/global", "global"},
		{"/projects/not-a-uuid", "global"},
	} {
		g.calls, buf = nil, bytes.Buffer{}
		h = mustBuild(t, r, bufferLogger(&buf))
		if rec := request(h, http.MethodGet, c.path, testSessionID); rec.Code != http.StatusForbidden {
			t.Fatalf("%s: %d, want 403", c.path, rec.Code)
		}
		if want := testSub + "|" + c.domain + "|Projects|Read"; len(g.calls) != 1 || g.calls[0] != want {
			t.Fatalf("%s: authorizer calls = %v, want [%s]", c.path, g.calls, want)
		}
		if lines := rbacLines(t, &buf); len(lines) != 1 || lines[0]["domain"] != c.domain {
			t.Fatalf("%s: rbac lines = %v, want one in domain %s", c.path, lines, c.domain)
		}
	}
}
