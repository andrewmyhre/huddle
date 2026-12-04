package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/server"
)

// TestBuildRegistersGitHubInertByDefault (IMM-2980): build registers the
// GitHub kind; with no global config it is listed as not present, with a good
// one as present and valid, and with a refused one build still succeeds and
// the kind is present but not valid. No answer carries a value.
func TestBuildRegistersGitHubInertByDefault(t *testing.T) {
	const admin = "100000000000000000001"
	run := func(t *testing.T, config, secrets string) (present, valid bool, body string) {
		t.Helper()
		t.Setenv("HUDDLE_INTEGRATION_GITHUB_CONFIG", config)
		t.Setenv("HUDDLE_INTEGRATION_GITHUB_SECRETS", secrets)
		dsn := freshSchemaDSN(t)
		w := declared(t, map[string]string{"HUDDLE_CREDENTIALS_KEY": validKey})
		w.adminSub = admin
		w.build(coreDeps(t, dsn, admin))
		if w.buildErr != nil {
			t.Fatalf("build failed: %v", w.buildErr)
		}
		d := w.d
		d.sessions = sessionsOf{sessionID(1): admin}
		router, err := newRouter(d)
		if err != nil {
			t.Fatal(err)
		}
		h, err := router.Build(nil)
		if err != nil {
			t.Fatal(err)
		}
		do := func(method, path, b string) *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(method, path, strings.NewReader(b))
			if b != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			req.AddCookie(&http.Cookie{Name: server.SessionCookie, Value: sessionID(1)})
			h.ServeHTTP(rec, req)
			return rec
		}
		if rec := do(http.MethodPost, server.OrganizationsPath, `{"slug":"acme","name":"Acme"}`); rec.Code != http.StatusCreated {
			t.Fatalf("POST /orgs = %d %s", rec.Code, rec.Body)
		}
		rec := do(http.MethodGet, server.OrganizationsPath+"/acme/integrations/kinds", "")
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"kind":"github"`) {
			t.Fatalf("kinds = %d %s", rec.Code, rec.Body)
		}
		b := rec.Body.String()
		return strings.Contains(b, `"global":{"present":true`), strings.Contains(b, `"valid":true`), b
	}
	t.Run("absent", func(t *testing.T) {
		present, valid, _ := run(t, "", "")
		if present || valid {
			t.Errorf("present=%v valid=%v, want inert", present, valid)
		}
	})
	t.Run("refused does not stop the server", func(t *testing.T) {
		present, valid, body := run(t, `{"app_id":"1","app_slug":"x"}`, `{"private_key":"-----BEGIN PRIVATE KEY-----SECRETBITS","webhook_secret":"0123456789abcdef0123"}`)
		if !present || valid || strings.Contains(body, "SECRETBITS") {
			t.Errorf("present=%v valid=%v body=%s", present, valid, body)
		}
	})
}
