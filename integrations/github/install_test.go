package github

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/integrations"
)

func TestInstallURLCarriesTheStateEscaped(t *testing.T) {
	app := AppConfig{Slug: "huddle-app"}
	got := app.InstallURLWithState("a b&c=d")
	if got != "https://github.com/apps/huddle-app/installations/new?state=a+b%26c%3Dd" {
		t.Errorf("url = %q", got)
	}
}

func TestManageURLByAccountType(t *testing.T) {
	for _, c := range []struct {
		typ, login string
		id         int64
		want       string
	}{
		{"Organization", "acme-inc", 7, "https://github.com/organizations/acme-inc/settings/installations/7"},
		{"User", "me", 9, "https://github.com/settings/installations/9"},
		{"", "me", 9, "https://github.com/settings/installations/9"},
		{"Organization", "", 9, "https://github.com/settings/installations/9"},
	} {
		if got := ManageURL(c.typ, c.login, c.id); got != c.want {
			t.Errorf("ManageURL(%q, %q, %d) = %q, want %q", c.typ, c.login, c.id, got, c.want)
		}
	}
}

// Test says in words that an installation GitHub no longer knows was
// uninstalled, and that a suspended one is suspended.
func TestTestSaysUninstalledAndSuspended(t *testing.T) {
	f := newFakeGitHub(t)
	g := New()
	cfg := globalCfg(t, f.srv.URL)
	g.SetGlobal(func() (integrations.Config, bool) { return cfg, true })
	h := host{f.srv.Client()}
	inst := integrations.Config{Public: map[string]any{"installation_id": float64(777)}}

	f.status = http.StatusNotFound
	res, _ := g.Test(context.Background(), h, inst)
	if res.OK || !strings.Contains(res.Message, "uninstalled") {
		t.Errorf("uninstalled: %+v", res)
	}
	f.status = http.StatusUnauthorized
	res, _ = g.Test(context.Background(), h, inst)
	if res.OK || strings.Contains(res.Message, "uninstalled") {
		t.Errorf("a bad credential must not read as an uninstall: %+v", res)
	}
	f.status = 0
	f.suspended = true
	res, _ = g.Test(context.Background(), h, inst)
	if res.OK || !strings.Contains(res.Message, "suspended") {
		t.Errorf("suspended: %+v", res)
	}
}
