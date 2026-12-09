package server

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/integrations"
	"github.com/andrewmyhre/huddle/integrations/github"
)

// IMM-2980: the real GitHub kind through the org rig. The installation id and
// account login are server-set, and nothing from the global level reaches an
// answer.
func TestGitHubKindServerSetFieldsAndNoGlobalLeak(t *testing.T) {
	t.Parallel()
	rig := newIntegRig(t)
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemText := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}))
	const whSecret = "whsec-server-test-do-not-leak-01"
	secrets, _ := json.Marshal(map[string]string{"private_key": pemText, "webhook_secret": whSecret})

	reg := integrations.NewRegistry()
	gh := github.New()
	if err := reg.Register(gh); err != nil {
		t.Fatal(err)
	}
	g := integrations.LoadGlobal(context.Background(), reg, func(name string) string {
		return map[string]string{
			"HUDDLE_INTEGRATION_GITHUB_CONFIG":  `{"app_id":"99","app_slug":"huddle-x"}`,
			"HUDDLE_INTEGRATION_GITHUB_SECRETS": string(secrets),
		}[name]
	}, nil)
	gh.SetGlobal(func() (integrations.Config, bool) { return g.Config(integrations.KindGitHub) })
	rig.api.reg = reg
	rig.api.WithGlobal(g)

	// Kinds: present and valid, no value.
	rec := rig.do(t, http.MethodGet, OrganizationIntegrationKindsPath, "")
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `"global":{"present":true,"valid":true,"source":"seed"}`) {
		t.Fatalf("kinds = %d %s", rec.Code, body)
	}
	for _, leak := range []string{"PRIVATE KEY", whSecret, "huddle-x", `"99"`} {
		if strings.Contains(body, leak) {
			t.Errorf("kinds leaked %q", leak)
		}
	}

	// A client cannot set the installation, in config or by any other name.
	for name, cfg := range map[string]map[string]any{
		"installation_id": {"installation_id": 777},
		"account_login":   {"account_login": "evil"},
	} {
		if code := rig.putKind(t, "github", map[string]any{"config": cfg}); code != http.StatusUnprocessableEntity {
			t.Errorf("%s: PUT = %d, want 422", name, code)
		}
	}
	if code := rig.putKind(t, "github", map[string]any{"config": map[string]any{}}); code != http.StatusOK {
		t.Fatalf("an empty install = %d", code)
	}
	// A secret named like a global one is refused at the org level.
	if code := rig.putKind(t, "github", map[string]any{"secrets": map[string]any{"private_key": "x"}}); code != http.StatusUnprocessableEntity {
		t.Errorf("org private_key = %d", code)
	}
	rec = rig.do(t, http.MethodGet, strings.Replace(OrganizationIntegrationPath, "{kind}", "github", 1), "")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "installation_id") || strings.Contains(rec.Body.String(), "PRIVATE KEY") {
		t.Errorf("org GET = %d %s", rec.Code, rec.Body)
	}
}
