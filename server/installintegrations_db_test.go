package server

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/integrations"
	"github.com/andrewmyhre/huddle/integrations/github"
	"github.com/andrewmyhre/huddle/secretbox"
)

// The install tier of integration config (IMM-3040) over the real test
// Postgres and a fake GitHub (httptest). Never the real GitHub API.

const (
	instAdmin        = "100000000000000000010"
	instOtherAdmin   = "100000000000000000011"
	instPublicURL    = "https://huddle.example.com"
	instWebhookValue = "whsec-0123456789abcdef0123"
	instClientSecret = "client-secret-do-not-leak"
	instManifestCode = "manifest-code-1"
)

func instPEM(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
}

type instRig struct {
	t      *testing.T
	api    *InstallIntegrationsAPI
	gh     *github.GitHub
	global *integrations.GlobalConfig
	reg    *integrations.Registry
	box    *secretbox.Box
	q      *sqlc.Queries
	logs   *observer.ObservedLogs
	srv    *httptest.Server
	pem    string
	now    time.Time

	mu    sync.Mutex
	calls []string
	// convert is what the fake GitHub answers to a manifest conversion.
	convert func(code string) (int, map[string]any)
}

func newInstRig(t *testing.T, env map[string]string) *instRig {
	t.Helper()
	pool := testDBPool(t)
	box, err := secretbox.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	gh := github.New()
	reg := integrations.NewRegistry()
	if err := reg.Register(gh); err != nil {
		t.Fatal(err)
	}
	global := integrations.LoadGlobal(context.Background(), reg, func(k string) string { return env[k] }, func(string) ([]byte, error) { return nil, http.ErrMissingFile })
	gh.SetGlobal(func() (integrations.Config, bool) { return global.Config(integrations.KindGitHub) })
	core, logs := observer.New(zapcore.DebugLevel)
	r := &instRig{t: t, gh: gh, global: global, reg: reg, box: box, q: sqlc.New(pool), logs: logs, pem: instPEM(t),
		now: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		r.calls = append(r.calls, req.Method+" "+req.URL.Path)
		fn := r.convert
		r.mu.Unlock()
		code := strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/app-manifests/"), "/conversions")
		if req.Method != http.MethodPost || !strings.HasPrefix(req.URL.Path, "/app-manifests/") || fn == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		status, body := fn(code)
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(r.srv.Close)
	r.api = NewInstallIntegrationsAPI(pool, box, reg, global, instPublicURL, zap.New(core)).WithHTTP(r.srv.Client(), r.srv.URL).WithClock(func() time.Time { return r.now })
	r.convert = func(code string) (int, map[string]any) {
		if code != instManifestCode {
			return http.StatusNotFound, map[string]any{"message": "Not Found"}
		}
		// GitHub's id is a JSON number.
		return http.StatusCreated, map[string]any{"id": 987654, "slug": "huddle-example", "client_id": "Iv1.abc123", "client_secret": instClientSecret,
			"webhook_secret": instWebhookValue, "pem": r.pem}
	}
	return r
}

func (r *instRig) ctx(user string) context.Context {
	return noteRequestSession(context.Background(), &Session{UserID: user, Email: user + "@example.com"})
}

func (r *instRig) validPut() *SetInstallIntegrationInput {
	in := &SetInstallIntegrationInput{Kind: integrations.KindGitHub}
	in.Body.Config = map[string]any{"app_id": "4242", "app_slug": "huddle-test", "client_id": "Iv1.client"}
	in.Body.Secrets = map[string]string{"private_key": r.pem, "webhook_secret": instWebhookValue, "client_secret": instClientSecret}
	return in
}

func (r *instRig) count(sql string, args ...any) int {
	r.t.Helper()
	var n int
	if err := r.api.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

// everythingLogged is all the observed log text, fields included.
func (r *instRig) everythingLogged() string {
	var b strings.Builder
	for _, e := range r.logs.All() {
		b.WriteString(e.Message)
		for _, f := range e.Context {
			b.WriteString(" " + f.Key + "=" + f.String)
			if f.Interface != nil {
				raw, _ := json.Marshal(f.Interface)
				b.Write(raw)
			}
		}
	}
	return b.String()
}

// A save reloads the kind's global config live: the App the integration
// serves changes with no restart, a secret is never returned, logged or
// stored in the clear, and the save is audited in the instance's audit.
func TestInstallIntegrationSaveTakesEffectLive(t *testing.T) {
	t.Parallel()
	r := newInstRig(t, nil)
	ctx := r.ctx(instAdmin)
	if _, ok := r.gh.App(); ok {
		t.Fatal("the App is configured before any save")
	}
	got, err := r.api.Get(ctx, &InstallIntegrationInput{Kind: integrations.KindGitHub})
	if err != nil || got.Body.Status.State != "not_configured" || got.Body.Status.EnvIgnored || len(got.Body.SecretsSet) != 0 {
		t.Fatalf("initial = %+v %v", got, err)
	}
	out, err := r.api.Set(ctx, r.validPut())
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	app, ok := r.gh.App()
	if !ok || app.AppID != "4242" || app.Slug != "huddle-test" {
		t.Fatalf("the save did not reach the live config: %+v %v", app, ok)
	}
	if st := out.Body.Status; st.State != "configured" || st.Source != "stored" || st.EnvIgnored {
		t.Errorf("status = %+v", st)
	}
	if want := []string{"client_secret", "private_key", "webhook_secret"}; strings.Join(out.Body.SecretsSet, ",") != strings.Join(want, ",") {
		t.Errorf("secrets_set = %v, want %v", out.Body.SecretsSet, want)
	}
	if out.Body.Config["app_id"] != "4242" {
		t.Errorf("config = %v", out.Body.Config)
	}

	// No secret in any answer, the stored row, the audit or the logs.
	list, err := r.api.List(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	answers, _ := json.Marshal([]any{out, list})
	row, err := r.q.GetInstallIntegration(ctx, integrations.KindGitHub)
	if err != nil || len(row.SecretsCiphertext) == 0 {
		t.Fatalf("row = %+v %v", row, err)
	}
	var audit string
	if err := r.api.pool.QueryRow(ctx, `SELECT string_agg(actor || ' ' || action || ' ' || subject || ' ' || detail, ';') FROM instance_audit_events WHERE kind = 'integration'`).Scan(&audit); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{instWebhookValue, instClientSecret, "BEGIN RSA PRIVATE KEY"} {
		for where, text := range map[string]string{"answers": string(answers), "stored row": string(row.Config) + string(row.SecretsCiphertext), "audit": audit, "logs": r.everythingLogged()} {
			if strings.Contains(text, secret) {
				t.Errorf("%s hold a secret (%q)", where, secret[:8])
			}
		}
	}
	if !strings.Contains(audit, instAdmin+" patch github") || !strings.Contains(audit, "private_key") {
		t.Errorf("audit = %q, want the actor, the kind and the names of the secrets set", audit)
	}

	// A save that leaves the secrets out keeps them and still reloads live.
	in2 := &SetInstallIntegrationInput{Kind: integrations.KindGitHub}
	in2.Body.Config = map[string]any{"app_id": "4243", "app_slug": "huddle-test", "client_id": "Iv1.client"}
	if _, err := r.api.Set(ctx, in2); err != nil {
		t.Fatalf("set without secrets: %v", err)
	}
	if app, ok := r.gh.App(); !ok || app.AppID != "4243" || app.WebhookSecret != instWebhookValue {
		t.Errorf("after a save without secrets: %+v %v", app, ok)
	}

	// Removing it takes it away live, and is audited.
	del, err := r.api.Delete(ctx, &InstallIntegrationInput{Kind: integrations.KindGitHub})
	if err != nil || del.Body.Status.State != "not_configured" {
		t.Fatalf("delete = %+v %v", del, err)
	}
	if _, ok := r.gh.App(); ok {
		t.Error("the App is still configured after the removal")
	}
	if n := r.count(`SELECT count(*) FROM instance_audit_events WHERE kind = 'integration'`); n != 3 {
		t.Errorf("%d audit rows, want 3 (two saves and a removal)", n)
	}
}

// At startup the stored config is read back and put in use; a box that does
// not open (another kind's) leaves the kind not configured.
func TestInstallIntegrationLoadAtStartup(t *testing.T) {
	t.Parallel()
	r := newInstRig(t, nil)
	if _, err := r.api.Set(r.ctx(instAdmin), r.validPut()); err != nil {
		t.Fatal(err)
	}
	// A fresh process: new GlobalConfig, same database.
	global := integrations.LoadGlobal(context.Background(), r.reg, func(string) string { return "" }, func(string) ([]byte, error) { return nil, http.ErrMissingFile })
	r.gh.SetGlobal(func() (integrations.Config, bool) { return global.Config(integrations.KindGitHub) })
	if _, ok := r.gh.App(); ok {
		t.Fatal("configured before Load")
	}
	NewInstallIntegrationsAPI(r.api.pool, r.box, r.reg, global, instPublicURL, nil).Load(context.Background())
	if app, ok := r.gh.App(); !ok || app.AppID != "4242" {
		t.Errorf("after Load: %+v %v", app, ok)
	}
}

// newEnvInstRig is a rig whose deployment supplies a valid GitHub config.
func newEnvInstRig(t *testing.T) *instRig {
	t.Helper()
	r0 := newInstRig(t, nil)
	cfg := `{"app_id":"777","app_slug":"from-env","client_id":"Iv1.env"}`
	secrets, _ := json.Marshal(map[string]string{"private_key": r0.pem, "webhook_secret": instWebhookValue, "client_secret": instClientSecret})
	return newInstRig(t, map[string]string{"HUDDLE_INTEGRATION_GITHUB_CONFIG": cfg, "HUDDLE_INTEGRATION_GITHUB_SECRETS": string(secrets)})
}

// IMM-3150: the environment only seeds. On a first start with no row the
// value is stored with source seed and an audit row; a second start changes
// nothing; a differing environment is ignored once a row exists.
func TestInstallIntegrationSeedsOnceThenRowWins(t *testing.T) {
	t.Parallel()
	r := newEnvInstRig(t)
	ctx := r.ctx(instAdmin)
	if r.count(`SELECT count(*) FROM install_integrations`) != 0 {
		t.Fatal("a row existed before the seed")
	}
	r.api.Load(ctx)
	if n := r.count(`SELECT count(*) FROM install_integrations WHERE kind = 'github' AND source = 'seed' AND updated_by = 'system:seed'`); n != 1 {
		t.Fatalf("seed rows = %d, want 1", n)
	}
	if n := r.count(`SELECT count(*) FROM instance_audit_events WHERE kind = 'integration' AND action = 'seed' AND actor = 'system:seed' AND subject = 'github'`); n != 1 {
		t.Fatalf("seed audit rows = %d, want 1", n)
	}
	var sealed []byte
	if err := r.api.pool.QueryRow(ctx, `SELECT secrets_ciphertext FROM install_integrations WHERE kind = 'github'`).Scan(&sealed); err != nil || len(sealed) == 0 || strings.Contains(string(sealed), instWebhookValue) {
		t.Fatalf("the seeded secrets are not sealed: %v", err)
	}
	got, err := r.api.Get(ctx, &InstallIntegrationInput{Kind: integrations.KindGitHub})
	if err != nil || got.Body.Status.State != "configured" || got.Body.Status.Source != "seed" || got.Body.Status.EnvIgnored || got.Body.Config["app_id"] != "777" || len(got.Body.SecretsSet) != 3 {
		t.Fatalf("seeded status = %+v %v", got, err)
	}
	r.api.Load(ctx)
	if n := r.count(`SELECT count(*) FROM instance_audit_events WHERE kind = 'integration' AND action = 'seed'`); n != 1 {
		t.Errorf("a second start seeded again: %d audit rows", n)
	}

	// An edit wins over the environment: no 409, source ui, env_ignored.
	put := r.validPut()
	if _, err := r.api.Set(ctx, put); err != nil {
		t.Fatalf("save over a seeded kind = %v", err)
	}
	if app, ok := r.gh.App(); !ok || app.AppID != "4242" {
		t.Errorf("the saved App is not live: %+v %v", app, ok)
	}
	got, _ = r.api.Get(ctx, &InstallIntegrationInput{Kind: integrations.KindGitHub})
	if got.Body.Status.Source != "stored" || !got.Body.Status.EnvIgnored {
		t.Errorf("status after save = %+v", got.Body.Status)
	}
	if n := r.count(`SELECT count(*) FROM install_integrations WHERE source = 'ui'`); n != 1 {
		t.Errorf("the saved row is not source ui")
	}

	// A fresh process with the same environment: the row wins, the log says so
	// and names what differs, never a value.
	r.api.Load(ctx)
	if app, _ := r.gh.App(); app.AppID != "4242" {
		t.Errorf("the environment overrode the stored row: %+v", app)
	}
	var said bool
	for _, e := range r.logs.All() {
		if strings.Contains(e.Message, "the stored value (source ui") && strings.Contains(e.Message, "ignored") && strings.Contains(e.Message, "differs: config") &&
			!strings.Contains(e.Message, instWebhookValue) {
			said = true
		}
	}
	if !said {
		t.Error("no log line says the stored value wins over the environment")
	}

	// DELETE removes the row and seeds the environment's value again at once.
	if _, err := r.api.Delete(ctx, &InstallIntegrationInput{Kind: integrations.KindGitHub}); err != nil {
		t.Fatal(err)
	}
	if app, _ := r.gh.App(); app.AppID != "777" {
		t.Errorf("after delete the environment's App is not in use: %+v", app)
	}
	if n := r.count(`SELECT count(*) FROM install_integrations WHERE kind = 'github' AND source = 'seed'`); n != 1 {
		t.Errorf("delete did not re-seed")
	}
	if n := r.count(`SELECT count(*) FROM instance_audit_events WHERE kind = 'integration' AND action = 'reset'`); n != 1 {
		t.Errorf("reset audit rows = %d, want 1", n)
	}
}

// An environment value that fails the checks writes no row and holds the kind
// invalid; an Admin's save then fixes it.
func TestInstallIntegrationInvalidEnvironmentWritesNoRow(t *testing.T) {
	t.Parallel()
	r := newInstRig(t, map[string]string{"HUDDLE_INTEGRATION_GITHUB_CONFIG": `{"app_id":"x"}`})
	ctx := r.ctx(instAdmin)
	r.api.Load(ctx)
	if r.count(`SELECT count(*) FROM install_integrations`) != 0 {
		t.Error("an invalid environment value was seeded")
	}
	got, err := r.api.Get(ctx, &InstallIntegrationInput{Kind: integrations.KindGitHub})
	if err != nil || got.Body.Status.State != "invalid" {
		t.Fatalf("status = %+v %v", got, err)
	}
	if _, err := r.api.Set(ctx, r.validPut()); err != nil {
		t.Fatal(err)
	}
	if got, _ = r.api.Get(ctx, &InstallIntegrationInput{Kind: integrations.KindGitHub}); got.Body.Status.State != "configured" {
		t.Errorf("status after a valid save = %+v", got.Body.Status)
	}
}

// A refused config says which property and keyword it failed on, never a
// value, whether it was refused on a save or supplied invalid.
func TestInstallIntegrationRefusalNamesPropertyAndKeyword(t *testing.T) {
	t.Parallel()
	r := newInstRig(t, nil)
	ctx := r.ctx(instAdmin)
	in := r.validPut()
	in.Body.Config["app_id"] = "not-digits-VALUE-9"
	_, err := r.api.Set(ctx, in)
	if err == nil || !strings.Contains(err.Error(), "/app_id: pattern") || strings.Contains(err.Error(), "not-digits-VALUE-9") || strings.Contains(err.Error(), instWebhookValue) {
		t.Errorf("422 = %v, want the property and keyword and no value", err)
	}
	if n := r.count(`SELECT count(*) FROM install_integrations`); n != 0 {
		t.Errorf("a refused save wrote %d rows", n)
	}
	// Missing required properties are named.
	empty := &SetInstallIntegrationInput{Kind: integrations.KindGitHub}
	if _, err := r.api.Set(ctx, empty); err == nil || !strings.Contains(err.Error(), "required") || !strings.Contains(err.Error(), "app_id") {
		t.Errorf("empty save = %v", err)
	}

	// A config in use that no longer passes (a stored one after a rules
	// change) is invalid with the reason, on the install list and on the
	// kinds route an organization reads.
	if err := r.global.SetStored(ctx, r.reg, integrations.KindGitHub, map[string]any{"app_id": "x-SECRETISH-y", "app_slug": "s"},
		map[string]string{"private_key": r.pem, "webhook_secret": instWebhookValue}); err != nil {
		t.Fatal(err)
	}
	got, _ := r.api.Get(ctx, &InstallIntegrationInput{Kind: integrations.KindGitHub})
	if st := got.Body.Status; st.State != "invalid" || !strings.Contains(st.Reason, "/app_id: pattern") || strings.Contains(st.Reason, "SECRETISH") {
		t.Errorf("status = %+v", st)
	}
	org, _ := newUUID()
	if _, err := r.q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: org, Slug: "inst-kinds", Name: "x", CreatedBy: instAdmin}); err != nil {
		t.Fatal(err)
	}
	kc := noteAuthScope(ctx, db.Scope{Organization: db.OrganizationDomain(org)})
	kinds, err := NewOrganizationIntegrationsAPI(r.api.pool, r.box, r.reg, nil).WithGlobal(r.global).Kinds(kc, &OrganizationIntegrationsInput{OrgID: uuidString(org)})
	if err != nil || len(kinds.Body.Kinds) != 1 {
		t.Fatalf("kinds = %+v %v", kinds, err)
	}
	g := kinds.Body.Kinds[0].Global
	if g == nil || !g.Present || g.Valid || g.Source != "stored" || !strings.Contains(g.Reason, "/app_id: pattern") || strings.Contains(g.Reason, "SECRETISH") {
		t.Errorf("kinds global = %+v", g)
	}
	// Who wrote it, and when, is for the global Admin only.
	r.global.Stamp(integrations.KindGitHub, "writer-user-id", r.now)
	kinds, err = NewOrganizationIntegrationsAPI(r.api.pool, r.box, r.reg, nil).WithGlobal(r.global).Kinds(kc, &OrganizationIntegrationsInput{OrgID: uuidString(org)})
	if err != nil || kinds.Body.Kinds[0].Global.UpdatedBy != "" || kinds.Body.Kinds[0].Global.UpdatedAt != nil {
		t.Errorf("a caller who is not the global Admin saw the writer: %+v %v", kinds.Body.Kinds[0].Global, err)
	}
	kinds, err = NewOrganizationIntegrationsAPI(r.api.pool, r.box, r.reg, nil).WithGlobal(r.global).WithAuthorizer(allowAll{}).Kinds(kc, &OrganizationIntegrationsInput{OrgID: uuidString(org)})
	if g := kinds.Body.Kinds[0].Global; err != nil || g.UpdatedBy != "writer-user-id" || g.UpdatedAt == nil {
		t.Errorf("the global Admin did not see the writer: %+v %v", g, err)
	}
}

// A box is bound to its kind and column under the install-integration
// domain: moved to another kind, another column or another level's domain it
// does not open.
func TestInstallIntegrationBoxIsBoundToItsKindAndDomain(t *testing.T) {
	t.Parallel()
	r := newInstRig(t, nil)
	if _, err := r.api.Set(r.ctx(instAdmin), r.validPut()); err != nil {
		t.Fatal(err)
	}
	row, err := r.q.GetInstallIntegration(context.Background(), integrations.KindGitHub)
	if err != nil {
		t.Fatal(err)
	}
	if m, err := openMap(r.box, installIntegrationAAD(integrations.KindGitHub, installIntegrationColSecrets), row.SecretsCiphertext); err != nil || m["webhook_secret"] != instWebhookValue {
		t.Fatalf("its own AAD did not open the box: %v", err)
	}
	for name, aad := range map[string][]byte{
		"another kind":   installIntegrationAAD(integrations.KindSlack, installIntegrationColSecrets),
		"another column": installIntegrationAAD(integrations.KindGitHub, "config_secrets"),
		"org domain":     integrationAAD(mustUUID(t, "00000000-0000-4000-8000-000000000001"), integrationColSecrets),
		"project domain": projectIntegrationAAD(mustUUID(t, "00000000-0000-4000-8000-000000000001"), projectIntegrationColSecrets),
	} {
		if _, err := openMap(r.box, aad, row.SecretsCiphertext); err == nil {
			t.Errorf("a box opened under %s", name)
		}
	}
	if string(installIntegrationAAD("github", "secrets")) == string(installIntegrationAAD("email", "secrets")) {
		t.Error("two kinds share an AAD")
	}
}

func (r *instRig) start(user string, org string) *GitHubManifestOutput {
	r.t.Helper()
	in := &GitHubManifestInput{}
	in.Body.Organization = org
	out, err := r.api.ManifestStart(r.ctx(user), in)
	if err != nil {
		r.t.Fatalf("manifest start: %v", err)
	}
	return out
}

// The manifest asks for exactly the permissions and events of ADR 0004
// section 8.2 and every URL is this deployment's own.
func TestGitHubManifestPayload(t *testing.T) {
	t.Parallel()
	r := newInstRig(t, nil)
	out := r.start(instAdmin, "")
	u, err := url.Parse(out.Body.URL)
	if err != nil || u.Host != "github.com" || u.Path != "/settings/apps/new" || u.Query().Get("state") == "" || u.Query().Get("state") != out.Body.State || out.Body.Method != "POST" {
		t.Fatalf("url = %q (%v) state %q", out.Body.URL, err, out.Body.State)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(out.Body.Fields["manifest"]), &m); err != nil || len(out.Body.Fields) != 1 {
		t.Fatalf("manifest field = %q (%v)", out.Body.Fields, err)
	}
	perms, _ := json.Marshal(m["default_permissions"])
	if want := `{"administration":"read","checks":"read","contents":"write","issues":"write","metadata":"read","pull_requests":"write","statuses":"read"}`; string(perms) != want {
		t.Errorf("default_permissions = %s, want exactly %s", perms, want)
	}
	if _, has := m["default_permissions"].(map[string]any)["workflows"]; has {
		t.Error("the manifest asks for workflows")
	}
	events, _ := json.Marshal(m["default_events"])
	if string(events) != `["pull_request","check_suite","check_run","repository"]` {
		t.Errorf("default_events = %s", events)
	}
	hook, _ := m["hook_attributes"].(map[string]any)
	setup := instPublicURL + "/api/v1/integrations/github/setup"
	checks := map[string]any{
		"url": instPublicURL, "redirect_url": instPublicURL + "/api/v1/admin/integrations/github/manifest/callback", "setup_url": setup,
		"request_oauth_on_install": true, "setup_on_update": true, "public": true,
	}
	for k, want := range checks {
		if m[k] != want {
			t.Errorf("%s = %v, want %v", k, m[k], want)
		}
	}
	if hook["url"] != instPublicURL+"/api/v1/integrations/github/events" || hook["active"] != true {
		t.Errorf("hook_attributes = %v", hook)
	}
	if cb, _ := json.Marshal(m["callback_urls"]); string(cb) != `["`+setup+`"]` {
		t.Errorf("callback_urls = %s", cb)
	}
	if name, _ := m["name"].(string); name != "Huddle huddle.example.com" {
		t.Errorf("name = %q", name)
	}
	// The state is stored hashed, never in the clear.
	if n := r.count(`SELECT count(*) FROM integration_manifest_states WHERE user_id = $1 AND octet_length(state_hash) = 32 AND encode(state_hash, 'hex') <> $2 AND encode(state_hash, 'escape') <> $2`, instAdmin, out.Body.State); n != 1 {
		t.Errorf("%d state rows", n)
	}

	// An organization owner of the App changes where the form goes.
	org := r.start(instAdmin, "acme-inc")
	if ou, _ := url.Parse(org.Body.URL); ou.Path != "/organizations/acme-inc/settings/apps/new" || ou.Query().Get("state") == "" {
		t.Errorf("org url = %q", org.Body.URL)
	}
	for _, bad := range []string{"acme/inc", "-x", "a b", "../x", strings.Repeat("a", 40)} {
		in := &GitHubManifestInput{}
		in.Body.Organization = bad
		if _, err := r.api.ManifestStart(r.ctx(instAdmin), in); err == nil {
			t.Errorf("organization %q accepted", bad)
		}
	}
	// Without a public https address there is nothing safe to point GitHub at.
	for _, bad := range []string{"", "http://huddle.example.com", "ftp://x", "https://u:p@x.example"} {
		r.api.publicURL = bad
		if _, err := r.api.ManifestStart(r.ctx(instAdmin), &GitHubManifestInput{}); err == nil || !strings.Contains(err.Error(), "public address") {
			t.Errorf("public url %q = %v", bad, err)
		}
	}
	for _, ok := range []string{"http://localhost:8080", "http://127.0.0.1:8080", "https://huddle.example.com"} {
		r.api.publicURL = ok
		if _, err := r.api.ManifestStart(r.ctx(instAdmin), &GitHubManifestInput{}); err != nil {
			t.Errorf("public url %q = %v", ok, err)
		}
	}
}

func (r *instRig) callback(user, state, code string) (string, error) {
	r.t.Helper()
	out, err := r.api.ManifestCallback(r.ctx(user), &GitHubManifestCallbackInput{Code: code, State: state})
	if err != nil {
		return "", err
	}
	if out.Status != http.StatusSeeOther || !strings.HasPrefix(out.Location, "/settings/integrations?github=") {
		r.t.Fatalf("callback answered %d %q", out.Status, out.Location)
	}
	return strings.TrimPrefix(out.Location, "/settings/integrations?github="), nil
}

func (r *instRig) conversions() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, c := range r.calls {
		if strings.HasSuffix(c, "/conversions") {
			n++
		}
	}
	return n
}

// The callback consumes its state once, for the Admin it was issued to, then
// stores the App's credentials as the install-level config with the id as a
// string of digits.
func TestGitHubManifestCallbackStoresTheApp(t *testing.T) {
	t.Parallel()
	r := newInstRig(t, nil)
	state := r.start(instAdmin, "").Body.State

	// Another Admin's attempt is refused and does not burn the state.
	if _, err := r.callback(instOtherAdmin, state, instManifestCode); err == nil || !strings.Contains(err.Error(), "invalid, expired or was already used") {
		t.Fatalf("another admin's callback = %v, want 400", err)
	}
	if r.conversions() != 0 {
		t.Fatal("GitHub was called for a state that was not the caller's")
	}
	code, err := r.callback(instAdmin, state, instManifestCode)
	if err != nil || code != GitHubManifestCreated {
		t.Fatalf("callback = %q %v", code, err)
	}
	if r.conversions() != 1 {
		t.Errorf("%d conversions, want 1 (POST /app-manifests/{code}/conversions)", r.conversions())
	}
	row, err := r.q.GetInstallIntegration(context.Background(), integrations.KindGitHub)
	if err != nil {
		t.Fatal(err)
	}
	var stored map[string]any
	if err := json.Unmarshal(row.Config, &stored); err != nil {
		t.Fatal(err)
	}
	if id, isString := stored["app_id"].(string); !isString || id != "987654" || stored["app_slug"] != "huddle-example" || stored["client_id"] != "Iv1.abc123" {
		t.Errorf("stored config = %v (app_id must be a string of digits)", stored)
	}
	secrets, err := openMap(r.box, installIntegrationAAD(integrations.KindGitHub, installIntegrationColSecrets), row.SecretsCiphertext)
	if err != nil || secrets["private_key"] != r.pem || secrets["webhook_secret"] != instWebhookValue || secrets["client_secret"] != instClientSecret {
		t.Errorf("sealed secrets = %v (%v)", len(secrets), err)
	}
	if app, ok := r.gh.App(); !ok || app.AppID != "987654" || app.ClientID != "Iv1.abc123" {
		t.Errorf("the created App is not live: %+v %v", app, ok)
	}
	var audit string
	if err := r.api.pool.QueryRow(context.Background(), `SELECT actor || ' ' || action || ' ' || subject || ' ' || detail FROM instance_audit_events WHERE kind = 'integration'`).Scan(&audit); err != nil || !strings.HasPrefix(audit, instAdmin+" patch github manifest") && !strings.Contains(audit, "manifest flow") {
		t.Errorf("audit = %q %v", audit, err)
	}
	if strings.Contains(r.everythingLogged(), instWebhookValue) || strings.Contains(r.everythingLogged(), instClientSecret) {
		t.Error("a secret was logged")
	}

	// A replay is the same 400 and calls GitHub no more.
	if _, err := r.callback(instAdmin, state, instManifestCode); err == nil {
		t.Error("a used state was accepted")
	}
	if r.conversions() != 1 {
		t.Errorf("a replay reached GitHub (%d conversions)", r.conversions())
	}

	// A forged state, an empty one and an expired one have no row.
	for name, st := range map[string]string{"forged": "AAAA", "empty": ""} {
		if _, err := r.callback(instAdmin, st, instManifestCode); err == nil {
			t.Errorf("%s state accepted", name)
		}
	}
	oldIn := &GitHubManifestInput{}
	oldIn.Body.Replace = true
	oldOut, err := r.api.ManifestStart(r.ctx(instAdmin), oldIn)
	if err != nil {
		t.Fatal(err)
	}
	old := oldOut.Body.State
	r.now = r.now.Add(githubManifestStateTTL + time.Second)
	if _, err := r.callback(instAdmin, old, instManifestCode); err == nil {
		t.Error("an expired state was accepted")
	}
}

// GitHub failing, or answering something the schema refuses, ends in a
// redirect with a code and stores nothing.
func TestGitHubManifestCallbackFailures(t *testing.T) {
	t.Parallel()
	r := newInstRig(t, nil)
	if code, err := r.callback(instAdmin, r.start(instAdmin, "").Body.State, "wrong-code"); err != nil || code != GitHubManifestUnavailable {
		t.Errorf("a code GitHub refuses = %q %v", code, err)
	}
	r.convert = func(string) (int, map[string]any) {
		return http.StatusCreated, map[string]any{"id": 5, "slug": "s", "client_id": "Iv1.x", "client_secret": instClientSecret, "webhook_secret": instWebhookValue, "pem": "not a pem"}
	}
	if code, err := r.callback(instAdmin, r.start(instAdmin, "").Body.State, instManifestCode); err != nil || code != GitHubManifestInvalid {
		t.Errorf("an unusable key = %q %v", code, err)
	}
	if n := r.count(`SELECT count(*) FROM install_integrations`); n != 0 {
		t.Errorf("a failed conversion stored %d rows", n)
	}
	if app, ok := r.gh.App(); ok {
		t.Errorf("a failed conversion configured an App: %+v", app)
	}
}

// Replacing a stored App orphans its installations, so it needs a confirmation
// at the start and the callback honours only what the state recorded.
func TestGitHubManifestReplaceNeedsConfirmation(t *testing.T) {
	t.Parallel()
	r := newInstRig(t, nil)
	ctx := r.ctx(instAdmin)
	// An unconfirmed state, issued while nothing was stored.
	early := r.start(instAdmin, "").Body.State
	if _, err := r.api.Set(ctx, r.validPut()); err != nil {
		t.Fatal(err)
	}
	// Starting again with an App stored is 409 naming it, writing no state.
	before := r.count(`SELECT count(*) FROM integration_manifest_states`)
	_, err := r.api.ManifestStart(ctx, &GitHubManifestInput{})
	if err == nil || !strings.Contains(err.Error(), "huddle-test, id 4242") || !strings.Contains(err.Error(), "replace: true") {
		t.Fatalf("start over a stored App = %v", err)
	}
	if r.count(`SELECT count(*) FROM integration_manifest_states`) != before {
		t.Error("a refused start wrote a state")
	}
	// The early state is not a confirmation: the callback does not call GitHub.
	if code, err := r.callback(instAdmin, early, instManifestCode); err != nil || code != GitHubManifestNotConfirmed {
		t.Errorf("unconfirmed callback = %q %v", code, err)
	}
	if r.conversions() != 0 {
		t.Error("an unconfirmed replace reached GitHub")
	}
	if app, _ := r.gh.App(); app.AppID != "4242" {
		t.Errorf("the stored App was replaced: %+v", app)
	}
	// Confirmed, it replaces.
	in := &GitHubManifestInput{}
	in.Body.Replace = true
	out, err := r.api.ManifestStart(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if code, err := r.callback(instAdmin, out.Body.State, instManifestCode); err != nil || code != GitHubManifestCreated {
		t.Fatalf("confirmed callback = %q %v", code, err)
	}
	if app, _ := r.gh.App(); app.AppID != "987654" {
		t.Errorf("not replaced: %+v", app)
	}
}

// Replacing the App through the manifest flow keeps the installation's own
// settings (IMM-3041: the repository workspace size and class) and drops the
// old App's other values.
// Kills: building the callback's config from the App alone (the settings are
// lost), and keeping every old key (the old App's client_id survives).
func TestGitHubManifestReplaceKeepsInstallSettings(t *testing.T) {
	t.Parallel()
	r := newInstRig(t, nil)
	ctx := r.ctx(instAdmin)
	put := r.validPut()
	put.Body.Config["repo_workspace_size"] = "40Gi"
	put.Body.Config["repo_workspace_class"] = "fast"
	put.Body.Config["client_id"] = "Iv1.oldapp"
	put.Body.Secrets["client_secret"] = "old-client-secret-value"
	if _, err := r.api.Set(ctx, put); err != nil {
		t.Fatal(err)
	}
	in := &GitHubManifestInput{}
	in.Body.Replace = true
	out, err := r.api.ManifestStart(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if code, err := r.callback(instAdmin, out.Body.State, instManifestCode); err != nil || code != GitHubManifestCreated {
		t.Fatalf("callback = %q %v", code, err)
	}
	row, err := r.q.GetInstallIntegration(context.Background(), integrations.KindGitHub)
	if err != nil {
		t.Fatal(err)
	}
	var stored map[string]any
	if err := json.Unmarshal(row.Config, &stored); err != nil {
		t.Fatal(err)
	}
	if stored["app_id"] != "987654" || stored["client_id"] != "Iv1.abc123" {
		t.Errorf("the App was not replaced: %v", stored)
	}
	if stored["repo_workspace_size"] != "40Gi" || stored["repo_workspace_class"] != "fast" {
		t.Errorf("the installation's settings were lost: %v", stored)
	}
	if size, class := r.gh.RepoWorkspace(); size != "40Gi" || class != "fast" {
		t.Errorf("live settings = %q %q", size, class)
	}
}

// A seeded App is an App like any other: the callback replaces it only when
// the Admin confirmed replacing it when the flow began.
func TestGitHubManifestCallbackOverASeededAppNeedsConfirmation(t *testing.T) {
	t.Parallel()
	r := newEnvInstRig(t)
	r.api.Load(context.Background())
	state := "env-state-0123456789"
	if err := r.q.CreateIntegrationManifestState(context.Background(), sqlc.CreateIntegrationManifestStateParams{StateHash: hashState(state), UserID: instAdmin,
		Kind: integrations.KindGitHub, ExpiresAt: pgTime(r.now.Add(time.Hour))}); err != nil {
		t.Fatal(err)
	}
	if code, err := r.callback(instAdmin, state, instManifestCode); err != nil || code != GitHubManifestNotConfirmed {
		t.Fatalf("callback = %q %v, want 303 ?github=%s", code, err, GitHubManifestNotConfirmed)
	}
	if r.conversions() != 0 {
		t.Error("the callback acted on a seeded App without confirmation")
	}
}

// A code that is not URL-safe is never put in a path.
func TestGitHubManifestCallbackRejectsOddCodes(t *testing.T) {
	t.Parallel()
	r := newInstRig(t, nil)
	for _, code := range []string{"../../x", "a/b", "a b", "a?b=1", "a%2fb"} {
		if got, err := r.callback(instAdmin, r.start(instAdmin, "").Body.State, code); err != nil || got != GitHubManifestUnavailable {
			t.Errorf("code %q = %q %v", code, got, err)
		}
	}
	if r.conversions() != 0 {
		t.Error("GitHub was called with an odd code")
	}
}

// Concurrent saves and removals leave the live config equal to the row.
func TestInstallIntegrationConcurrentSavesEndInSync(t *testing.T) {
	t.Parallel()
	r := newInstRig(t, nil)
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			in := r.validPut()
			in.Body.Config["app_id"] = strconv.Itoa(1000 + i)
			if i%5 == 4 {
				_, _ = r.api.Delete(r.ctx(instAdmin), &InstallIntegrationInput{Kind: integrations.KindGitHub})
				return
			}
			_, _ = r.api.Set(r.ctx(instAdmin), in)
		}(i)
	}
	wg.Wait()
	row, err := r.q.GetInstallIntegration(context.Background(), integrations.KindGitHub)
	app, live := r.gh.App()
	if err != nil {
		if live {
			t.Fatalf("row removed but the live config is %+v", app)
		}
		return
	}
	var stored map[string]any
	_ = json.Unmarshal(row.Config, &stored)
	if !live || app.AppID != stored["app_id"] {
		t.Errorf("live %q (%v) differs from the stored row %v", app.AppID, live, stored["app_id"])
	}
}

// IMM-3150 upgrade: a row from before the environment became a seed is
// 'legacy'. Where the environment still supplies a valid value, that value was
// the one in use (the row was ignored), so it replaces the row as a seed.
func TestInstallIntegrationLegacyRowReplacedByEnvironment(t *testing.T) {
	t.Parallel()
	r := newEnvInstRig(t)
	ctx := r.ctx(instAdmin)
	if _, err := r.api.pool.Exec(ctx, `INSERT INTO install_integrations (kind, config, updated_by, source) VALUES ('github', '{"app_id":"1","app_slug":"stale"}', 'old-admin', 'legacy')`); err != nil {
		t.Fatal(err)
	}
	r.api.Load(ctx)
	if n := r.count(`SELECT count(*) FROM install_integrations WHERE kind = 'github' AND source = 'seed' AND updated_by = 'system:seed' AND config->>'app_id' = '777' AND secrets_ciphertext IS NOT NULL`); n != 1 {
		t.Fatalf("the legacy row was not replaced by the environment's value: %d", n)
	}
	if n := r.count(`SELECT count(*) FROM instance_audit_events WHERE kind = 'integration' AND action = 'seed' AND subject = 'github'`); n != 1 {
		t.Errorf("seed audit rows = %d, want 1", n)
	}
	if app, _ := r.gh.App(); app.AppID != "777" {
		t.Errorf("the stale row won: %+v", app)
	}
	r.api.Load(ctx)
	if n := r.count(`SELECT count(*) FROM instance_audit_events WHERE action = 'seed'`); n != 1 {
		t.Errorf("a second start settled again: %d", n)
	}
	if n := r.count(`SELECT count(*) FROM install_integrations WHERE source = 'legacy'`); n != 0 {
		t.Error("a legacy row remains")
	}
}

// With no environment value the pre-upgrade row was the one in use: it is kept
// and becomes an ordinary stored row.
func TestInstallIntegrationLegacyRowKeptWithoutEnvironment(t *testing.T) {
	t.Parallel()
	r := newInstRig(t, nil)
	ctx := r.ctx(instAdmin)
	if _, err := r.api.Set(ctx, r.validPut()); err != nil {
		t.Fatal(err)
	}
	if _, err := r.api.pool.Exec(ctx, `UPDATE install_integrations SET source = 'legacy'`); err != nil {
		t.Fatal(err)
	}
	global := integrations.LoadGlobal(context.Background(), r.reg, func(string) string { return "" }, func(string) ([]byte, error) { return nil, http.ErrMissingFile })
	r.gh.SetGlobal(func() (integrations.Config, bool) { return global.Config(integrations.KindGitHub) })
	NewInstallIntegrationsAPI(r.api.pool, r.box, r.reg, global, instPublicURL, nil).Load(ctx)
	if n := r.count(`SELECT count(*) FROM install_integrations WHERE kind = 'github' AND source = 'ui' AND config->>'app_id' = '4242'`); n != 1 {
		t.Fatalf("the legacy row was not kept as a ui row: %d", n)
	}
	if app, ok := r.gh.App(); !ok || app.AppID != "4242" {
		t.Errorf("the kept row is not in use: %+v %v", app, ok)
	}
	if n := r.count(`SELECT count(*) FROM instance_audit_events WHERE action = 'seed'`); n != 0 {
		t.Errorf("keeping a row audited a seed: %d", n)
	}
}
