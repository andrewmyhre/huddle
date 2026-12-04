package github

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/andrewmyhre/huddle/integrations"
)

const (
	webhookSecret = "whsec-do-not-leak-0123456789"
	fakeToken     = "ghs_installation_token_do_not_leak_0001"
)

var (
	keyOnce sync.Once
	testKey *rsa.PrivateKey
)

func key(t testing.TB) *rsa.PrivateKey {
	t.Helper()
	keyOnce.Do(func() {
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			panic(err)
		}
		testKey = k
	})
	return testKey
}

func keyPEM(t testing.TB) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key(t))}))
}

func globalCfg(t testing.TB, base string) integrations.Config {
	pub := map[string]any{"app_id": "12345", "app_slug": "huddle-test"}
	if base != "" {
		pub["api_base_url"] = base
	}
	return integrations.Config{Public: pub, Secrets: map[string]string{"private_key": keyPEM(t), "webhook_secret": webhookSecret}}
}

func fixedApp(t testing.TB, base string) AppConfig {
	app, err := ParseGlobal(globalCfg(t, base))
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func TestAppJWTClaimsAndSignature(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	c := NewClient(fixedApp(t, ""), nil).WithClock(func() time.Time { return now })
	tok, err := c.AppJWT()
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		t.Fatalf("parts = %d", len(parts))
	}
	dec := func(s string) []byte {
		b, err := base64.RawURLEncoding.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	var hdr map[string]string
	_ = json.Unmarshal(dec(parts[0]), &hdr)
	if hdr["alg"] != "RS256" {
		t.Errorf("alg = %q", hdr["alg"])
	}
	var cl struct {
		Iss string `json:"iss"`
		Iat int64  `json:"iat"`
		Exp int64  `json:"exp"`
	}
	_ = json.Unmarshal(dec(parts[1]), &cl)
	if cl.Iss != "12345" {
		t.Errorf("iss = %q", cl.Iss)
	}
	if cl.Iat != now.Unix()-60 {
		t.Errorf("iat = %d, want now-60", cl.Iat-now.Unix())
	}
	if cl.Exp != now.Unix()+540 || cl.Exp-now.Unix() > 600 {
		t.Errorf("exp = now+%d, want now+540 and at most 600", cl.Exp-now.Unix())
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&key(t).PublicKey, crypto.SHA256, sum[:], dec(parts[2])); err != nil {
		t.Errorf("signature does not verify with the public key: %v", err)
	}
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	if rsa.VerifyPKCS1v15(&other.PublicKey, crypto.SHA256, sum[:], dec(parts[2])) == nil {
		t.Error("signature verifies with an unrelated key")
	}
}

// fakeGitHub answers the two App routes and records what it was asked.
type fakeGitHub struct {
	srv     *httptest.Server
	mu      sync.Mutex
	paths   []string
	bodies  []string
	authJWT []string
	status  int
	// suspended makes the installation answer carry suspended_at.
	suspended bool
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	f := &fakeGitHub{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.paths = append(f.paths, r.Method+" "+r.URL.Path)
		f.authJWT = append(f.authJWT, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		var b strings.Builder
		buf := make([]byte, 4096)
		for {
			n, err := r.Body.Read(buf)
			b.Write(buf[:n])
			if err != nil {
				break
			}
		}
		f.bodies = append(f.bodies, b.String())
		if f.status != 0 {
			w.WriteHeader(f.status)
			fmt.Fprint(w, `{"message":"Bad credentials"}`)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations/777":
			susp := "null"
			if f.suspended {
				susp = `"2026-12-01T00:00:00Z"`
			}
			fmt.Fprintf(w, `{"id":777,"account":{"login":"acme-inc","type":"Organization"},"permissions":{"metadata":"read","pull_requests":"read"},"suspended_at":%s}`, susp)
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/777/access_tokens":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":%q,"expires_at":"2030-01-01T00:00:00Z"}`, fakeToken)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func TestInstallationLookup(t *testing.T) {
	f := newFakeGitHub(t)
	c := NewClient(fixedApp(t, f.srv.URL), f.srv.Client())
	inst, err := c.Installation(context.Background(), 777)
	if err != nil {
		t.Fatal(err)
	}
	if inst.AccountLogin != "acme-inc" || inst.AccountType != "Organization" || inst.Permissions["pull_requests"] != "read" || inst.Suspended || inst.ID != 777 {
		t.Errorf("installation = %+v", inst)
	}
	if f.paths[0] != "GET /app/installations/777" {
		t.Errorf("path = %q", f.paths[0])
	}
	// The call was authenticated by an App JWT signed with the key.
	parts := strings.Split(f.authJWT[0], ".")
	if len(parts) != 3 {
		t.Fatalf("Authorization was not a JWT: %q", f.authJWT[0])
	}
}

func TestSuspendedInstallationIsReported(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"id":5,"account":{"login":"a","type":"User"},"suspended_at":"2026-01-01T00:00:00Z"}`)
	}))
	defer srv.Close()
	inst, err := NewClient(fixedApp(t, srv.URL), srv.Client()).Installation(context.Background(), 5)
	if err != nil || !inst.Suspended {
		t.Fatalf("inst = %+v, err = %v", inst, err)
	}
}

func TestInstallationTokenMintedWithNarrowing(t *testing.T) {
	f := newFakeGitHub(t)
	c := NewClient(fixedApp(t, f.srv.URL), f.srv.Client())
	tok, err := c.InstallationToken(context.Background(), 777, TokenOptions{Repositories: []string{"repo-a"}, Permissions: map[string]string{"contents": "write"}})
	if err != nil {
		t.Fatal(err)
	}
	if tok.Reveal() != fakeToken || !tok.ExpiresAt.Equal(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("token = %v expires %v", tok, tok.ExpiresAt)
	}
	if f.paths[0] != "POST /app/installations/777/access_tokens" {
		t.Errorf("path = %q", f.paths[0])
	}
	var body struct {
		Repositories []string          `json:"repositories"`
		Permissions  map[string]string `json:"permissions"`
	}
	_ = json.Unmarshal([]byte(f.bodies[0]), &body)
	if len(body.Repositories) != 1 || body.Repositories[0] != "repo-a" || body.Permissions["contents"] != "write" {
		t.Errorf("body = %s", f.bodies[0])
	}
	// No narrowing sends an empty object, not null repositories.
	if _, err := c.InstallationToken(context.Background(), 777, TokenOptions{}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(f.bodies[1], "repositories") || strings.Contains(f.bodies[1], "permissions") {
		t.Errorf("an unnarrowed request carried narrowing: %s", f.bodies[1])
	}
}

func TestSecretsNeverLeakFromErrorsOrFormatting(t *testing.T) {
	f := newFakeGitHub(t)
	app := fixedApp(t, f.srv.URL)
	c := NewClient(app, f.srv.Client())
	f.status = http.StatusUnauthorized
	_, err := c.Installation(context.Background(), 777)
	if err == nil {
		t.Fatal("a 401 must be an error")
	}
	_, err2 := c.InstallationToken(context.Background(), 777, TokenOptions{})
	f.status = 0
	tok, _ := c.InstallationToken(context.Background(), 777, TokenOptions{})
	jwt := f.authJWT[0]
	blob, _ := json.Marshal(tok)
	all := []string{err.Error(), err2.Error(), fmt.Sprintf("%v|%+v|%#v|%s", tok, tok, tok, tok), string(blob),
		fmt.Sprintf("%v|%+v|%#v|%s", app, app, app, app)}
	for _, s := range all {
		for _, secret := range []string{fakeToken, jwt, "PRIVATE KEY", webhookSecret, base64.StdEncoding.EncodeToString(x509.MarshalPKCS1PrivateKey(key(t)))[:40]} {
			if secret != "" && strings.Contains(s, secret) {
				t.Errorf("%q leaked into %q", secret, s)
			}
		}
	}
	if !strings.Contains(err.Error(), "401") {
		t.Errorf("error lost its status: %v", err)
	}
	// A transport failure says nothing about the request.
	dead := NewClient(fixedApp(t, "http://127.0.0.1:1"), http.DefaultClient)
	_, derr := dead.Installation(context.Background(), 1)
	if derr == nil || strings.Contains(derr.Error(), "127.0.0.1") {
		t.Errorf("transport error = %v", derr)
	}
}

func TestErrorBodyEchoingTheJWTIsScrubbed(t *testing.T) {
	var jwt string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		jwt = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprintf(w, `{"message":"bad token %s"}`, jwt)
	}))
	defer srv.Close()
	_, err := NewClient(fixedApp(t, srv.URL), srv.Client()).Installation(context.Background(), 1)
	// The message is cut to 200 characters, so a surviving JWT shows as its
	// leading part, never whole.
	if err == nil || len(jwt) < 100 || strings.Contains(err.Error(), jwt[:60]) {
		t.Fatalf("err = %v", err)
	}
}

func TestParseGlobalRefusesBadInput(t *testing.T) {
	good := func() integrations.Config { return globalCfg(t, "") }
	cases := map[string]func(*integrations.Config){
		"app id not numeric": func(c *integrations.Config) { c.Public["app_id"] = "12ab" },
		"slug empty":         func(c *integrations.Config) { c.Public["app_slug"] = "" },
		"key not pem":        func(c *integrations.Config) { c.Secrets["private_key"] = "nope" },
		"key not rsa": func(c *integrations.Config) {
			c.Secrets["private_key"] = string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("garbage")}))
		},
		"base ftp":         func(c *integrations.Config) { c.Public["api_base_url"] = "ftp://x" },
		"base credentials": func(c *integrations.Config) { c.Public["api_base_url"] = "https://u:p@x.example" },
		"short secret":     func(c *integrations.Config) { c.Secrets["webhook_secret"] = "short" },
	}
	for name, mod := range cases {
		c := good()
		mod(&c)
		err := New().Validate(context.Background(), integrations.LevelGlobal, c)
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if strings.Contains(err.Error(), "PRIVATE KEY") || strings.Contains(err.Error(), webhookSecret) {
			t.Errorf("%s: error leaks: %v", name, err)
		}
	}
	if err := New().Validate(context.Background(), integrations.LevelGlobal, good()); err != nil {
		t.Errorf("valid config refused: %v", err)
	}
	if err := New().Validate(context.Background(), integrations.LevelOrg, integrations.Config{}); err != nil {
		t.Errorf("org level refused: %v", err)
	}
	app, _ := ParseGlobal(good())
	if app.APIBase != DefaultAPIBase || app.InstallURL() != "https://github.com/apps/huddle-test/installations/new" {
		t.Errorf("defaults: %q %q", app.APIBase, app.InstallURL())
	}
}

type host struct{ hc *http.Client }

func (host) Open([]byte) (map[string]string, error) { return nil, errors.New("no") }
func (host) Audit(string, string) error             { return nil }
func (h host) HTTP() *http.Client                   { return h.hc }

func TestTestReportsConfigAndInstallation(t *testing.T) {
	f := newFakeGitHub(t)
	g := New()
	ctx := context.Background()
	h := host{f.srv.Client()}

	res, _ := g.Test(ctx, h, integrations.Config{})
	if res.OK || !strings.Contains(res.Message, "operator configuration") {
		t.Errorf("inert: %+v", res)
	}
	cfg := globalCfg(t, f.srv.URL)
	g.SetGlobal(func() (integrations.Config, bool) { return cfg, true })

	res, _ = g.Test(ctx, h, integrations.Config{})
	if !res.OK || !strings.Contains(res.Message, "Not installed yet") || len(f.paths) != 0 {
		t.Errorf("not installed: %+v calls=%v", res, f.paths)
	}
	res, _ = g.Test(ctx, h, integrations.Config{Public: map[string]any{"installation_id": float64(777)}})
	if !res.OK || !strings.Contains(res.Message, "acme-inc") {
		t.Errorf("installed: %+v", res)
	}
	f.status = http.StatusNotFound
	res, _ = g.Test(ctx, h, integrations.Config{Public: map[string]any{"installation_id": float64(777)}})
	if res.OK || strings.Contains(res.Message, "PRIVATE KEY") {
		t.Errorf("unreachable: %+v", res)
	}
}

func TestSchemasCompileAndClassify(t *testing.T) {
	r := integrations.NewRegistry()
	if err := r.Register(New()); err != nil {
		t.Fatal(err)
	}
	g, _ := r.Schema(integrations.KindGitHub, integrations.LevelGlobal)
	o, _ := r.Schema(integrations.KindGitHub, integrations.LevelOrg)
	if !g.IsSecret("private_key") || !g.IsSecret("webhook_secret") || g.IsSecret("app_id") {
		t.Error("global secrets misclassified")
	}
	if !o.IsServerSet("installation_id") || !o.IsServerSet("account_login") || o.IsRequired("installation_id") {
		t.Error("org fields must be server-set and optional")
	}
	if New().AuthModel() != integrations.AuthAppInstall {
		t.Error("auth model")
	}
}

func TestGlobalLoadRefusalNamesNoSecret(t *testing.T) {
	r := integrations.NewRegistry()
	_ = r.Register(New())
	env := map[string]string{
		integrations.EnvName("github", "CONFIG"):  `{"app_id":"1","app_slug":"x"}`,
		integrations.EnvName("github", "SECRETS"): fmt.Sprintf(`{"private_key":"-----BEGIN RSA PRIVATE KEY-----\nAAAA","webhook_secret":%q}`, webhookSecret),
	}
	g := integrations.LoadGlobal(context.Background(), r, func(k string) string { return env[k] }, nil)
	if st := g.Status("github"); !st.Present || st.Valid {
		t.Errorf("status = %+v", st)
	}
	for _, p := range g.Problems() {
		if strings.Contains(p, "AAAA") || strings.Contains(p, webhookSecret) {
			t.Errorf("problem leaks: %s", p)
		}
	}
	if len(g.Problems()) != 1 {
		t.Errorf("problems = %v", g.Problems())
	}
	// Absent config: inert, no problem.
	g = integrations.LoadGlobal(context.Background(), r, func(string) string { return "" }, nil)
	if st := g.Status("github"); st.Present || st.Valid || !st.Required || len(g.Problems()) != 0 {
		t.Errorf("absent: %+v %v", st, g.Problems())
	}
}

func TestOversizedResponseIsRefusedAsTooLarge(t *testing.T) {
	pad := strings.Repeat(" ", 2<<20)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Valid JSON once read whole: the bound alone must refuse it.
		fmt.Fprint(w, pad+`{"id":1,"account":{"login":"late"}}`)
	}))
	defer srv.Close()
	_, err := NewClient(fixedApp(t, srv.URL), srv.Client()).Installation(context.Background(), 1)
	if err == nil || !strings.Contains(err.Error(), "response too large") {
		t.Fatalf("err = %v, want response too large", err)
	}
}

func TestErrorMessageIsCutOnARuneBoundary(t *testing.T) {
	// 199 ASCII bytes then a 3-byte character straddling byte 200.
	body := strings.Repeat("a", 199) + "\u20ac\u20ac"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, `{"message":%q}`, body)
	}))
	defer srv.Close()
	_, err := NewClient(fixedApp(t, srv.URL), srv.Client()).Installation(context.Background(), 1)
	if err == nil || !utf8.ValidString(err.Error()) || strings.ContainsRune(err.Error(), '\u20ac') {
		t.Fatalf("err = %q, want valid UTF-8 cut before the straddling character", err)
	}
	if len(err.Error()) > len("github: 400 ")+200 {
		t.Errorf("message not bounded: %d", len(err.Error()))
	}
}

// The bound is on what is READ: a server that streams far more than the limit
// must see the client stop reading, not drain the whole body.
func TestClientStopsReadingAnOversizedBody(t *testing.T) {
	var written int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		chunk := []byte(strings.Repeat(" ", 64<<10))
		for i := 0; i < 1024; i++ { // 64 MiB on offer
			n, err := w.Write(chunk)
			written += int64(n)
			if err != nil {
				return
			}
			w.(http.Flusher).Flush()
		}
	}))
	_, err := NewClient(fixedApp(t, srv.URL), srv.Client()).Installation(context.Background(), 1)
	srv.CloseClientConnections()
	srv.Close()
	if err == nil || !strings.Contains(err.Error(), "response too large") {
		t.Fatalf("err = %v", err)
	}
	if written >= 32<<20 {
		t.Errorf("server wrote %d bytes: the client drained the body instead of stopping at the bound", written)
	}
}
