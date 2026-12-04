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

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/integrations"
	"github.com/andrewmyhre/huddle/integrations/github"
)

// The GitHub App install flow (IMM-2981) over the real test Postgres and a
// fake GitHub (httptest). Never the real GitHub API.

type fakeInstallation struct {
	login     string
	typ       string
	suspended bool
	// reportedID overrides the id GitHub's answer carries (0: the one asked).
	reportedID int64
}

// fakeGitHub answers GET /app/installations/{id} for the ids it knows and 404
// for any other, and records every request.
type fakeGitHub struct {
	srv   *httptest.Server
	mu    sync.Mutex
	known map[int64]fakeInstallation
	calls []string
	auth  []string
	// The user's own view (their token): every known installation is listed
	// unless hidden, plus extra ones the App itself cannot read, and appOf
	// overrides the App an installation belongs to (default 77).
	hidden map[int64]bool
	extra  map[int64]bool
	appOf  map[int64]int64
	forms  []string
}

const (
	fakeUserToken = "ghu_usertoken0001_do_not_leak"
	fakeGoodCode  = "good-code"
)

func newFakeGitHub(t *testing.T) *fakeGitHub {
	f := &fakeGitHub{known: map[int64]fakeInstallation{}, hidden: map[int64]bool{}, extra: map[int64]bool{}, appOf: map[int64]int64{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.calls = append(f.calls, r.Method+" "+r.URL.Path)
		f.auth = append(f.auth, r.Header.Get("Authorization"))
		f.mu.Unlock()
		switch r.URL.Path {
		case "/login/oauth/access_token":
			_ = r.ParseForm()
			f.mu.Lock()
			f.forms = append(f.forms, r.PostForm.Encode())
			f.mu.Unlock()
			if r.PostForm.Get("code") == fakeGoodCode && r.PostForm.Get("client_id") == "Iv1.client" && r.PostForm.Get("client_secret") == "client-secret-do-not-leak" {
				_, _ = w.Write([]byte(`{"access_token":"` + fakeUserToken + `","token_type":"bearer"}`))
				return
			}
			_, _ = w.Write([]byte(`{"error":"bad_verification_code"}`))
			return
		case "/user/installations":
			if r.Header.Get("Authorization") != "Bearer "+fakeUserToken {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			var list []map[string]any
			add := func(id int64) {
				app := int64(77)
				if o, ok := f.appOf[id]; ok {
					app = o
				}
				list = append(list, map[string]any{"id": id, "app_id": app})
			}
			for id := range f.known {
				if !f.hidden[id] {
					add(id)
				}
			}
			for id := range f.extra {
				add(id)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(list), "installations": list})
			return
		}
		idText := strings.TrimPrefix(r.URL.Path, "/app/installations/")
		id, _ := strconv.ParseInt(idText, 10, 64)
		inst, ok := f.known[id]
		if !ok || r.Method != http.MethodGet {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
			return
		}
		if inst.reportedID != 0 {
			id = inst.reportedID
		}
		body := map[string]any{"id": id, "account": map[string]any{"login": inst.login, "type": inst.typ}, "permissions": map[string]string{"metadata": "read"}}
		if inst.suspended {
			body["suspended_at"] = "2026-12-01T00:00:00Z"
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeGitHub) requests() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// admins is an Authorizer that grants OrganizationIntegrations: Patch in an
// organization to the users it lists.
type admins struct {
	mu sync.Mutex
	in map[string]bool
}

func (a *admins) Authorize(sub string, scope db.Scope, object, action string) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.in[sub] && object == string(OrganizationIntegrations) && action == string(Patch) && scope.Organization != "", nil
}

type fakeApp struct{ cfg github.AppConfig }

func (f fakeApp) App() (github.AppConfig, bool) { return f.cfg, true }

type ghInstallRig struct {
	t      *testing.T
	api    *GitHubInstallAPI
	gh     *fakeGitHub
	admins *admins
	q      *sqlc.Queries
	now    time.Time
	orgs   map[string]pgtype.UUID
	exec   func(sql string, args ...any) error
	count  func(sql string, args ...any) int
}

const (
	adminA = "100000000000000000001"
	adminB = "100000000000000000002"
	other  = "100000000000000000003"
)

func newGHInstallRig(t *testing.T) *ghInstallRig {
	t.Helper()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	gh := newFakeGitHub(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemText := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	app, err := github.ParseGlobal(integrations.Config{
		Public:  map[string]any{"app_id": "77", "app_slug": "huddle-test", "api_base_url": gh.srv.URL, "client_id": "Iv1.client"},
		Secrets: map[string]string{"private_key": pemText, "webhook_secret": "0123456789abcdef0123", "client_secret": "client-secret-do-not-leak"}})
	if err != nil {
		t.Fatal(err)
	}
	r := &ghInstallRig{t: t, gh: gh, admins: &admins{in: map[string]bool{adminA: true, adminB: true}}, q: q,
		now: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC), orgs: map[string]pgtype.UUID{}}
	r.api = NewGitHubInstallAPI(pool, fakeApp{app}, r.admins, nil).WithHTTP(gh.srv.Client()).WithClock(func() time.Time { return r.now })
	for _, slug := range []string{"inst-a", "inst-b"} {
		id, _ := newUUID()
		if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: id, Slug: slug, Name: slug, CreatedBy: adminA}); err != nil {
			t.Fatal(err)
		}
		r.orgs[slug] = id
	}
	r.exec = func(sql string, args ...any) error { _, err := pool.Exec(ctx, sql, args...); return err }
	r.count = func(sql string, args ...any) int {
		var n int
		if err := pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	return r
}

func (r *ghInstallRig) ctx(org, user string) context.Context {
	c := noteRequestSession(context.Background(), &Session{UserID: user, Email: user + "@example.com"})
	return noteAuthScope(c, db.Scope{Organization: db.OrganizationDomain(r.orgs[org])})
}

// start issues a state for user in org and returns it (the value GitHub will
// hand back), checking the install URL on the way.
func (r *ghInstallRig) start(org, user string) string {
	r.t.Helper()
	out, err := r.api.Start(r.ctx(org, user), &GitHubInstallInput{OrgID: uuidString(r.orgs[org])})
	if err != nil {
		r.t.Fatalf("start: %v", err)
	}
	u, err := url.Parse(out.Body.URL)
	if err != nil || u.Host != "github.com" || u.Path != "/apps/huddle-test/installations/new" || u.Query().Get("state") == "" {
		r.t.Fatalf("install url = %q (%v)", out.Body.URL, err)
	}
	return u.Query().Get("state")
}

// setup calls the Setup URL as user and returns the ?github= code of the
// redirect, or the error.
func (r *ghInstallRig) setup(user, state, installation, action string) (string, error) {
	r.t.Helper()
	return r.setupWithCode(user, state, installation, action, fakeGoodCode)
}

func (r *ghInstallRig) setupWithCode(user, state, installation, action, code string) (string, error) {
	r.t.Helper()
	out, err := r.api.Setup(r.ctx("inst-a", user), &GitHubSetupInput{InstallationID: installation, SetupAction: action, State: state, Code: code})
	if err != nil {
		return "", err
	}
	if out.Status != http.StatusSeeOther {
		r.t.Fatalf("status = %d, want 303", out.Status)
	}
	u, err := url.Parse(out.Location)
	if err != nil || !strings.HasPrefix(out.Location, "/orgs/") || !strings.Contains(u.Path, "/integrations") {
		r.t.Fatalf("location = %q (%v)", out.Location, err)
	}
	return u.Query().Get("github"), nil
}

func (r *ghInstallRig) row(org string) (sqlc.OrganizationIntegration, bool) {
	row, err := r.q.GetOrganizationIntegration(context.Background(), sqlc.GetOrganizationIntegrationParams{OrganizationID: r.orgs[org], Kind: integrations.KindGitHub})
	return row, err == nil
}

func (r *ghInstallRig) bound(org string) (id float64, login string, ok bool) {
	row, found := r.row(org)
	if !found {
		return 0, "", false
	}
	cfg, _ := publicOf(row.Config)
	id, _ = cfg["installation_id"].(float64)
	login, _ = cfg["account_login"].(string)
	return id, login, true
}

func wantError(t *testing.T, err error, status int, what string) {
	t.Helper()
	se, ok := err.(interface{ GetStatus() int })
	if !ok || se.GetStatus() != status {
		t.Fatalf("%s: err = %v, want status %d", what, err, status)
	}
}

func TestGitHubInstallSuccessBindsAndAudits(t *testing.T) {
	t.Parallel()
	r := newGHInstallRig(t)
	r.gh.known[4242] = fakeInstallation{login: "acme-co", typ: "Organization"}
	state := r.start("inst-a", adminA)
	code, err := r.setup(adminA, state, "4242", "install")
	if err != nil || code != GitHubInstalled {
		t.Fatalf("setup = %q, %v", code, err)
	}
	id, login, ok := r.bound("inst-a")
	if !ok || id != 4242 || login != "acme-co" {
		t.Errorf("stored installation = %v %q (row %v), want 4242 acme-co", id, login, ok)
	}
	row, _ := r.row("inst-a")
	cfg, _ := publicOf(row.Config)
	if cfg["account_type"] != "Organization" || !row.Enabled || row.UpdatedBy != adminA {
		t.Errorf("row = %+v cfg %v", row, cfg)
	}
	if n := r.count(`SELECT count(*) FROM organization_audit_events WHERE organization_id = $1 AND kind = 'integration' AND action = 'set' AND subject = 'github' AND actor = $2`, r.orgs["inst-a"], adminA); n != 1 {
		t.Errorf("%d audit rows, want 1", n)
	}
	// The lookup used the App's own JWT, never a token from the query.
	wantCalls := []string{"POST /login/oauth/access_token", "GET /user/installations", "GET /app/installations/4242"}
	if strings.Join(r.gh.calls, ",") != strings.Join(wantCalls, ",") {
		t.Errorf("github saw %v, want %v", r.gh.calls, wantCalls)
	} else if r.gh.auth[1] != "Bearer "+fakeUserToken || !strings.HasPrefix(r.gh.auth[2], "Bearer ") || strings.Count(r.gh.auth[2], ".") != 2 {
		// The listing used the user's own token; the lookup used the App's JWT.
		t.Errorf("auth headers = %q", r.gh.auth)
	}
}

func TestGitHubInstallForgedState(t *testing.T) {
	t.Parallel()
	r := newGHInstallRig(t)
	r.gh.known[1] = fakeInstallation{login: "x", typ: "User"}
	for name, state := range map[string]string{"empty": "", "random": "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", "too long": strings.Repeat("a", 500)} {
		_, err := r.setup(adminA, state, "1", "install")
		wantError(t, err, http.StatusBadRequest, name)
	}
	if _, _, ok := r.bound("inst-a"); ok || r.gh.requests() != 0 {
		t.Errorf("a forged state bound %v or reached GitHub (%d requests)", ok, r.gh.requests())
	}
}

func TestGitHubInstallExpiredState(t *testing.T) {
	t.Parallel()
	r := newGHInstallRig(t)
	r.gh.known[1] = fakeInstallation{login: "x", typ: "User"}
	state := r.start("inst-a", adminA)
	r.now = r.now.Add(GitHubInstallStateTTL + time.Second)
	_, err := r.setup(adminA, state, "1", "install")
	wantError(t, err, http.StatusBadRequest, "expired")
	if _, _, ok := r.bound("inst-a"); ok || r.gh.requests() != 0 {
		t.Error("an expired state bound an installation or reached GitHub")
	}
	// Just inside the window it still works.
	r.now = r.now.Add(-2 * time.Second)
	state = r.start("inst-a", adminA)
	r.now = r.now.Add(GitHubInstallStateTTL - time.Second)
	if code, err := r.setup(adminA, state, "1", "install"); err != nil || code != GitHubInstalled {
		t.Errorf("state inside its window = %q, %v", code, err)
	}
}

func TestGitHubInstallReplayedState(t *testing.T) {
	t.Parallel()
	r := newGHInstallRig(t)
	r.gh.known[1] = fakeInstallation{login: "x", typ: "User"}
	r.gh.known[2] = fakeInstallation{login: "y", typ: "User"}
	state := r.start("inst-a", adminA)
	if code, err := r.setup(adminA, state, "1", "install"); err != nil || code != GitHubInstalled {
		t.Fatalf("first use = %q, %v", code, err)
	}
	_, err := r.setup(adminA, state, "2", "install")
	wantError(t, err, http.StatusBadRequest, "replay")
	if id, _, _ := r.bound("inst-a"); id != 1 {
		t.Errorf("a replay moved the binding to %v", id)
	}
}

func TestGitHubInstallDifferentUser(t *testing.T) {
	t.Parallel()
	r := newGHInstallRig(t)
	r.gh.known[1] = fakeInstallation{login: "x", typ: "User"}
	state := r.start("inst-a", adminA)
	// Another admin presenting this state is refused the same way as a forgery...
	_, err := r.setup(adminB, state, "1", "install")
	wantError(t, err, http.StatusBadRequest, "different user")
	if _, _, ok := r.bound("inst-a"); ok || r.gh.requests() != 0 {
		t.Error("another user's state bound an installation or reached GitHub")
	}
	// ...and does not burn it: the user it was issued to can still finish.
	if code, err := r.setup(adminA, state, "1", "install"); err != nil || code != GitHubInstalled {
		t.Errorf("the owner of the state after a stranger's try = %q, %v", code, err)
	}
}

func TestGitHubInstallNonAdmin(t *testing.T) {
	t.Parallel()
	r := newGHInstallRig(t)
	r.gh.known[1] = fakeInstallation{login: "x", typ: "User"}
	// Issued to someone who then lost the role (or never had it: Start's own
	// guard is the route's permission, not this handler).
	state := r.start("inst-a", other)
	_, err := r.setup(other, state, "1", "install")
	wantError(t, err, http.StatusForbidden, "non-admin")
	// An admin demoted between the two steps is refused too.
	state = r.start("inst-a", adminA)
	r.admins.mu.Lock()
	r.admins.in[adminA] = false
	r.admins.mu.Unlock()
	_, err = r.setup(adminA, state, "1", "install")
	wantError(t, err, http.StatusForbidden, "demoted")
	if _, _, ok := r.bound("inst-a"); ok || r.gh.requests() != 0 {
		t.Error("a non-admin bound an installation or reached GitHub")
	}
}

func TestGitHubInstallLookupDenied(t *testing.T) {
	t.Parallel()
	r := newGHInstallRig(t)
	// GitHub does not know 999 for this App, and answers 7 with a different id.
	r.gh.known[7] = fakeInstallation{login: "x", typ: "User", reportedID: 8}
	r.gh.extra[999] = true // the user lists it, but the App's own lookup is denied
	for name, id := range map[string]string{"unknown id": "999", "id mismatch": "7", "not a number": "abc", "zero": "0", "negative": "-5", "empty": ""} {
		state := r.start("inst-a", adminA)
		code, err := r.setup(adminA, state, id, "install")
		want := GitHubNotFound
		if name == "not a number" || name == "zero" || name == "negative" || name == "empty" {
			want = GitHubBadInstallation
		}
		if err != nil || code != want {
			t.Errorf("%s = %q, %v, want %q", name, code, err, want)
		}
	}
	if _, _, ok := r.bound("inst-a"); ok {
		t.Error("an installation GitHub denied was bound")
	}
	if n := r.count(`SELECT count(*) FROM organization_audit_events WHERE kind = 'integration' AND action = 'set'`); n != 0 {
		t.Errorf("%d audit rows for refused installs, want 0", n)
	}
}

func TestGitHubInstallSuspendedAndPending(t *testing.T) {
	t.Parallel()
	r := newGHInstallRig(t)
	r.gh.known[5] = fakeInstallation{login: "x", typ: "User", suspended: true}
	state := r.start("inst-a", adminA)
	if code, err := r.setup(adminA, state, "5", "install"); err != nil || code != GitHubSuspended {
		t.Errorf("suspended = %q, %v", code, err)
	}
	before := r.gh.requests()
	state = r.start("inst-a", adminA)
	if code, err := r.setup(adminA, state, "", "request"); err != nil || code != GitHubPendingApproval {
		t.Errorf("request = %q, %v", code, err)
	}
	if r.gh.requests() != before {
		t.Error("a pending approval called GitHub")
	}
	if _, _, ok := r.bound("inst-a"); ok {
		t.Error("a suspended or pending installation was bound")
	}
}

func TestGitHubInstallClaimedByAnotherOrganization(t *testing.T) {
	t.Parallel()
	r := newGHInstallRig(t)
	r.gh.known[11] = fakeInstallation{login: "acme-co", typ: "Organization"}
	// Organization B holds installation 11.
	state := r.start("inst-b", adminB)
	if out, err := r.api.Setup(r.ctx("inst-b", adminB), &GitHubSetupInput{InstallationID: "11", SetupAction: "install", State: state, Code: fakeGoodCode}); err != nil || !strings.Contains(out.Location, "github=installed") {
		t.Fatalf("org b install = %+v, %v", out, err)
	}
	state = r.start("inst-a", adminA)
	code, err := r.setup(adminA, state, "11", "install")
	if err != nil || code != GitHubClaimed {
		t.Fatalf("org a claiming 11 = %q, %v", code, err)
	}
	if _, _, ok := r.bound("inst-a"); ok {
		t.Error("an installation another organization holds was bound a second time")
	}
	if id, _, _ := r.bound("inst-b"); id != 11 {
		t.Errorf("organization b lost its installation: %v", id)
	}
	if n := r.count(`SELECT count(*) FROM organization_audit_events WHERE organization_id = $1 AND action = 'set'`, r.orgs["inst-a"]); n != 0 {
		t.Errorf("%d audit rows for the refused claim, want 0", n)
	}
}

// An organization that already has the row (turned off, with a sealed box) keeps
// its id, enabled flag, other settings and box; only the installation changes.
func TestGitHubInstallKeepsTheExistingRow(t *testing.T) {
	t.Parallel()
	r := newGHInstallRig(t)
	r.gh.known[21] = fakeInstallation{login: "new-co", typ: "User"}
	rowID, _ := newUUID()
	if err := r.exec(`INSERT INTO organization_integrations (id, organization_id, kind, enabled, config, secrets_ciphertext, updated_by) VALUES ($1, $2, 'github', false, '{"installation_id":20,"account_login":"old-co","suspended":true,"note":"keep"}'::jsonb, '\x0102', 'u')`, rowID, r.orgs["inst-a"]); err != nil {
		t.Fatal(err)
	}
	state := r.start("inst-a", adminA)
	if code, err := r.setup(adminA, state, "21", "update"); err != nil || code != GitHubInstalled {
		t.Fatalf("setup = %q, %v", code, err)
	}
	row, _ := r.row("inst-a")
	cfg, _ := publicOf(row.Config)
	if row.ID != rowID || row.Enabled || string(row.SecretsCiphertext) != "\x01\x02" || cfg["note"] != "keep" || cfg["installation_id"] != float64(21) || cfg["account_login"] != "new-co" || cfg["suspended"] != false {
		t.Errorf("row after reinstall = %+v cfg %v", row, cfg)
	}
}

// The default HTTP client is the public-address one: pointed at a loopback
// server (which the dialer rule refuses) the lookup fails closed and the fake
// is never reached.
func TestGitHubInstallDefaultClientRefusesPrivateAddresses(t *testing.T) {
	t.Parallel()
	r := newGHInstallRig(t)
	r.gh.known[1] = fakeInstallation{login: "x", typ: "User"}
	r.api.hc = newProviderClient(nil) // what NewGitHubInstallAPI sets
	state := r.start("inst-a", adminA)
	code, err := r.setup(adminA, state, "1", "install")
	if err != nil || code != GitHubUnavailable {
		t.Errorf("setup through the default client = %q, %v, want %q", code, err, GitHubUnavailable)
	}
	if r.gh.requests() != 0 {
		t.Error("the default client reached a loopback address")
	}
	if _, _, ok := r.bound("inst-a"); ok {
		t.Error("a failed lookup bound an installation")
	}
}

func TestGitHubInstallStartNeedsTheApp(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	a := NewGitHubInstallAPI(pool, noApp{}, &admins{}, nil)
	id, _ := newUUID()
	ctx := noteAuthScope(noteRequestSession(context.Background(), &Session{UserID: adminA}), db.Scope{Organization: db.OrganizationDomain(id)})
	_, err := a.Start(ctx, &GitHubInstallInput{OrgID: uuidString(id)})
	wantError(t, err, http.StatusConflict, "unconfigured app")
}

type noApp struct{}

func (noApp) App() (github.AppConfig, bool) { return github.AppConfig{}, false }

// The ownership check (ADR 0004 section 5.1): the installation id in the
// callback must be one the signed-in person can access, as GitHub says when
// asked with their own token, and must belong to this App.
func TestGitHubInstallRefusesAnInstallationTheUserCannotSee(t *testing.T) {
	t.Parallel()
	r := newGHInstallRig(t)
	// The App can read installation 31 (anyone's id is readable by the App) but
	// the person's token does not list it.
	r.gh.known[31] = fakeInstallation{login: "victim-co", typ: "Organization"}
	r.gh.hidden[31] = true
	r.gh.known[30] = fakeInstallation{login: "mine-co", typ: "User"} // the user's own, so their list is not empty
	state := r.start("inst-a", adminA)
	code, err := r.setup(adminA, state, "31", "install")
	if err != nil || code != GitHubNotYours {
		t.Fatalf("setup = %q, %v, want %q", code, err, GitHubNotYours)
	}
	if _, _, ok := r.bound("inst-a"); ok {
		t.Error("an installation outside the user's list was bound")
	}
	for _, c := range r.gh.calls {
		if strings.HasPrefix(c, "GET /app/installations/") {
			t.Errorf("the App-JWT lookup ran before the ownership check: %v", r.gh.calls)
		}
	}
	if n := r.count(`SELECT count(*) FROM organization_audit_events WHERE kind = 'integration'`); n != 0 {
		t.Errorf("%d audit rows, want 0", n)
	}
	// The state was consumed even so.
	if _, err := r.setup(adminA, state, "31", "install"); err == nil {
		t.Error("the state of a refused attempt can be used again")
	}
}

func TestGitHubInstallRefusesAnotherAppsInstallation(t *testing.T) {
	t.Parallel()
	r := newGHInstallRig(t)
	r.gh.known[32] = fakeInstallation{login: "x", typ: "User"}
	r.gh.appOf[32] = 999 // in the user's list, but an installation of a different App
	state := r.start("inst-a", adminA)
	if code, err := r.setup(adminA, state, "32", "install"); err != nil || code != GitHubNotYours {
		t.Fatalf("setup = %q, %v, want %q", code, err, GitHubNotYours)
	}
	if _, _, ok := r.bound("inst-a"); ok {
		t.Error("another App's installation was bound")
	}
}

func TestGitHubInstallRefusesAMissingOrBadCode(t *testing.T) {
	t.Parallel()
	r := newGHInstallRig(t)
	r.gh.known[33] = fakeInstallation{login: "x", typ: "User"}
	for name, c := range map[string]string{"missing": "", "bad": "not-the-code"} {
		state := r.start("inst-a", adminA)
		code, err := r.setupWithCode(adminA, state, "33", "install", c)
		if err != nil || code != GitHubNotYours {
			t.Errorf("%s code = %q, %v, want %q", name, code, err, GitHubNotYours)
		}
	}
	if _, _, ok := r.bound("inst-a"); ok {
		t.Error("an installation was bound without a valid code")
	}
	// setup_action=update (re-entry) takes the same path.
	state := r.start("inst-a", adminA)
	if code, err := r.setupWithCode(adminA, state, "33", "update", ""); err != nil || code != GitHubNotYours {
		t.Errorf("update without a code = %q, %v", code, err)
	}
	state = r.start("inst-a", adminA)
	if code, err := r.setup(adminA, state, "33", "update"); err != nil || code != GitHubInstalled {
		t.Errorf("update with a code = %q, %v", code, err)
	}
}

// The user's token is used for two calls and goes nowhere else: not into the
// redirect, an error, a log line or the database.
func TestGitHubInstallNeverLeaksTheUserToken(t *testing.T) {
	t.Parallel()
	r := newGHInstallRig(t)
	core, logs := observer.New(zapcore.DebugLevel)
	r.api.log = zap.New(core)
	r.gh.known[34] = fakeInstallation{login: "ok-co", typ: "User"}
	r.gh.known[35] = fakeInstallation{login: "hidden-co", typ: "User"}
	r.gh.hidden[35] = true
	seen := []string{}
	for _, id := range []string{"34", "35", "36"} {
		state := r.start("inst-a", adminA)
		out, err := r.api.Setup(r.ctx("inst-a", adminA), &GitHubSetupInput{InstallationID: id, SetupAction: "install", State: state, Code: fakeGoodCode})
		if err != nil {
			seen = append(seen, err.Error())
		} else {
			seen = append(seen, out.Location)
		}
	}
	for _, e := range logs.All() {
		b, _ := json.Marshal(append([]any{e.Message}, e.Context))
		seen = append(seen, string(b))
	}
	row, _ := r.row("inst-a")
	seen = append(seen, string(row.Config))
	for _, text := range seen {
		for _, secret := range []string{fakeUserToken, fakeGoodCode, "client-secret-do-not-leak"} {
			if strings.Contains(text, secret) {
				t.Errorf("%q leaked into %q", secret, text)
			}
		}
	}
	if len(logs.All()) == 0 {
		t.Error("expected the refused attempts to be logged (the leak check needs something to read)")
	}
}

func TestGitHubInstallStartNeedsTheOAuthClient(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	app := fakeApp{github.AppConfig{AppID: "77", Slug: "x"}}
	a := NewGitHubInstallAPI(pool, app, &admins{}, nil)
	id, _ := newUUID()
	ctx := noteAuthScope(noteRequestSession(context.Background(), &Session{UserID: adminA}), db.Scope{Organization: db.OrganizationDomain(id)})
	_, err := a.Start(ctx, &GitHubInstallInput{OrgID: uuidString(id)})
	wantError(t, err, http.StatusConflict, "no oauth client")
}
