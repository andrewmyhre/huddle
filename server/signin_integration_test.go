package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"

	"github.com/andrewmyhre/go-web-base/core/redis"
	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/db/testdb"
	"github.com/andrewmyhre/huddle/settings"
)

// The integration tests below run sign-in against the real test Postgres
// (role bindings, through the Casbin enforcer) and the real test Redis
// (sessions and attempts), so the gate is checked over the stores
// production uses. Both must be configured: unset fails rather than skips
// (deploy/test-services/README.md).

// testEnforcer migrates a fresh schema in the test Postgres and returns
// the RBAC enforcer over it, with adminSub bootstrapped as the global
// Admin. The schema is dropped when the test ends.
func testEnforcer(t *testing.T, adminSub string) *db.Enforcer {
	t.Helper()
	e, err := db.NewEnforcer(context.Background(), testDBPool(t), adminSub)
	if err != nil {
		t.Fatalf("NewEnforcer: %v", err)
	}
	return e
}

// migratedTemplate is the database every testDBPool copy starts from. It is
// migrated once per test process, on first use, and dropped by TestMain
// (IMM-2524).
var migratedTemplate = testdb.New(db.MigrateWithConfig)

// TestMain drops the migrated template database once the package's tests
// are done, so a CI run leaves nothing on the shared Postgres.
func TestMain(m *testing.M) {
	code := m.Run()
	fmt.Fprintln(os.Stderr, migratedTemplate.Stats())
	migratedTemplate.Close()
	os.Exit(code)
}

// testDBPool returns a pool over a database of its own, copied from the
// migrated template. The database is dropped when the test ends.
func testDBPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	cfg := migratedTemplate.Clone(t)
	pool, err := db.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("open pool: %v", err)
	}
	t.Cleanup(pool.Close)
	// Migration 000031 deletes the empty default organization; these
	// fixtures put their projects in it, so recreate it (as 000015 did).
	if _, err := pool.Exec(ctx, `INSERT INTO organizations (id, slug, name, created_by) VALUES ($1, 'default', 'Default', 'system') ON CONFLICT DO NOTHING`, db.DefaultOrganizationID); err != nil {
		t.Fatalf("seed the default organization: %v", err)
	}
	return pool
}

// testRedis connects to the test Redis and returns the client and a unique
// key prefix for this test.
func testRedis(t *testing.T) (*goredis.Client, string) {
	t.Helper()
	addr := os.Getenv("HUDDLE_TEST_REDIS_ADDR")
	if addr == "" {
		t.Fatal("HUDDLE_TEST_REDIS_ADDR is not set; see deploy/test-services/README.md")
	}
	client, err := redis.NewClient(context.Background(), redis.Config{Addr: addr, Password: os.Getenv("HUDDLE_TEST_REDIS_PASSWORD")})
	if err != nil {
		t.Fatalf("connect to test redis: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	id, err := randomHex(8)
	if err != nil {
		t.Fatal(err)
	}
	return client, "huddle-go:test:" + id + ":"
}

// integrationRig is sign-in, /api/v1/me and a role route (Projects Read, decided
// in the global domain like every role route today) over the real stores.
type integrationRig struct {
	google   *fakeGoogle
	enforcer *db.Enforcer
	pool     *pgxpool.Pool
	redis    *goredis.Client
	prefix   string
	sessions *redis.Store
	h        http.Handler
	logs     *syncBuffer
	blocked  *BlockedUsers
}

const integrationAdmin = "100000000000000000099"

func newIntegrationRig(t *testing.T) *integrationRig {
	t.Helper()
	return newIntegrationRigWith(t, integrationAdmin, settings.SignupInviteOnly)
}

// newIntegrationRigWith is newIntegrationRig with adminSub bound at
// startup (empty binds nobody, a fresh instance) and the given sign-up
// mode. The one-time first-sign-in Admin is wired as in production.
func newIntegrationRigWith(t *testing.T, adminSub, signup string) *integrationRig {
	t.Helper()
	client, prefix := testRedis(t)
	pool := testDBPool(t)
	enforcer, err := db.NewEnforcer(context.Background(), pool, adminSub)
	if err != nil {
		t.Fatalf("NewEnforcer: %v", err)
	}
	rig := &integrationRig{
		google:   newFakeGoogle(t),
		enforcer: enforcer,
		pool:     pool,
		redis:    client,
		prefix:   prefix,
		sessions: redis.NewStore(client, prefix+"session:"),
		logs:     &syncBuffer{},
	}
	attempts := redis.NewStore(client, prefix+"signin:")
	g, err := NewGoogle(rig.google.config())
	if err != nil {
		t.Fatal(err)
	}
	authz := CasbinAuthorizer{Enforcer: rig.enforcer, Personal: db.NoPersonalDomains{}}
	log := bufferLogger(rig.logs)
	gate := NewSignInGate(authz, log).
		WithSignup(signup).
		WithBootstrap(db.Bootstrap{Pool: pool, Enforcer: enforcer}).
		WithUsers(sqlc.New(pool)).
		WithBlocked(sqlc.New(pool))
	auth := NewAuth(g, rig.sessions, attempts, gate, log, fakeClientSecret)
	rig.blocked = NewBlockedUsers(sqlc.New(pool), log)
	r := NewRouter("t", "0").WithAuth(rig.sessions, authz).WithBlocked(rig.blocked).WithLog(log)
	adminUsers := NewAdminUserAPI(sqlc.New(pool), authz, rig.blocked, log)
	if err := Register(r, op(http.MethodPost, AdminUserBlockPath, Permission{Resource: Users, Verb: Delete}), adminUsers.Block); err != nil {
		t.Fatal(err)
	}
	if err := Register(r, op(http.MethodDelete, AdminUserBlockPath, Permission{Resource: Users, Verb: Delete}), adminUsers.Unblock); err != nil {
		t.Fatal(err)
	}
	if err := Register(r, op(http.MethodGet, MePath, Authenticated), NewMe(authz, nil, log)); err != nil {
		t.Fatal(err)
	}
	// A global permission the Admin holds (Users: Read): the route stands for
	// "a global role route", and since IMM-2254 the Admin holds no project
	// permission to stand in for it.
	if err := Register(r, op(http.MethodGet, "/projects", Permission{Resource: Users, Verb: Read}), okHandler); err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct {
		path string
		h    http.Handler
	}{{AuthStartPath, auth.Start()}, {AuthCallbackPath, auth.Callback()}} {
		if err := RegisterHandler(r, op(http.MethodGet, x.path, Public), x.h); err != nil {
			t.Fatal(err)
		}
	}
	if err := Register(r, op(http.MethodPost, LogoutPath, Public), auth.Logout); err != nil {
		t.Fatal(err)
	}
	rig.h = mustBuild(t, r, log)
	return rig
}

func (rig *integrationRig) do(method, target string, cookies ...*http.Cookie) *http.Response {
	sr := &signInRig{h: rig.h}
	return sr.do(method, target, cookies...).Result()
}

// sessionKeys counts the session keys this test has in Redis.
func (rig *integrationRig) sessionKeys(t *testing.T) int {
	t.Helper()
	keys, err := rig.redis.Keys(context.Background(), rig.prefix+"session:*").Result()
	if err != nil {
		t.Fatalf("list session keys: %v", err)
	}
	return len(keys)
}

// signIn runs the whole flow as sub and returns the callback's response.
func (rig *integrationRig) signIn(t *testing.T, sub string, cookies ...*http.Cookie) *http.Response {
	t.Helper()
	rig.google.claims = func(auth url.Values) map[string]any {
		c := map[string]any{
			"iss": rig.google.srv.URL, "aud": fakeClientID, "azp": fakeClientID, "sub": sub,
			"exp": 4102444800, "iat": 1700000000, "nonce": auth.Get("nonce"),
			"email": "person@example.com", "email_verified": true, "name": "Person",
		}
		return c
	}
	start := rig.do(http.MethodGet, AuthStartPath)
	if start.StatusCode != http.StatusFound {
		t.Fatalf("start = %d", start.StatusCode)
	}
	state, code := rig.google.authorize(start.Header.Get("Location"))
	var stateCookie *http.Cookie
	for _, c := range start.Cookies() {
		if c.Name == StateCookie {
			stateCookie = c
		}
	}
	callback := AuthCallbackPath + "?" + url.Values{"state": {state}, "code": {code}}.Encode()
	return rig.do(http.MethodGet, callback, append([]*http.Cookie{stateCookie}, cookies...)...)
}

func sessionCookieOf(res *http.Response) *http.Cookie {
	for _, c := range res.Cookies() {
		if c.Name == SessionCookie {
			return c
		}
	}
	return nil
}

// TestIntegrationUnboundUserIsRefused: with no binding in any domain, the
// callback answers 403 and Redis holds no session for this test, not even
// the one the browser had before.
func TestIntegrationUnboundUserIsRefused(t *testing.T) {
	t.Parallel()
	rig := newIntegrationRig(t)
	// The browser already holds a valid session (the admin's).
	first := rig.signIn(t, integrationAdmin)
	old := sessionCookieOf(first)
	if first.StatusCode != http.StatusFound || old == nil || rig.sessionKeys(t) != 1 {
		t.Fatalf("admin sign-in = %d with cookie %v and %d keys, want 302, a cookie and 1 key", first.StatusCode, old, rig.sessionKeys(t))
	}

	res := rig.signIn(t, "100000000000000000777", old)
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("unbound callback = %d, want 403", res.StatusCode)
	}
	if c := sessionCookieOf(res); c == nil || c.MaxAge >= 0 {
		t.Fatalf("unbound callback session cookie = %v, want it cleared", c)
	}
	if n := rig.sessionKeys(t); n != 0 {
		t.Fatalf("redis holds %d session keys after the refusal, want 0", n)
	}
	if me := rig.do(http.MethodGet, MePath, old); me.StatusCode != http.StatusUnauthorized {
		t.Fatalf("GET /api/v1/me with the old cookie = %d, want 401", me.StatusCode)
	}
}

// TestIntegrationGlobalAdminIsLetIn: the admin bootstrapped from
// HUDDLE_ADMIN_SUB, bound only in the global domain, signs in and holds a
// role permission.
func TestIntegrationGlobalAdminIsLetIn(t *testing.T) {
	t.Parallel()
	rig := newIntegrationRig(t)
	res := rig.signIn(t, integrationAdmin)
	s := sessionCookieOf(res)
	if res.StatusCode != http.StatusFound || s == nil || s.MaxAge <= 0 {
		t.Fatalf("admin callback = %d with cookie %v, want 302 and a session", res.StatusCode, s)
	}
	if n := rig.sessionKeys(t); n != 1 {
		t.Fatalf("redis holds %d session keys, want 1", n)
	}
	if me := rig.do(http.MethodGet, MePath, s); me.StatusCode != http.StatusOK {
		t.Fatalf("admin GET /api/v1/me = %d, want 200", me.StatusCode)
	}
	if p := rig.do(http.MethodGet, "/projects", s); p.StatusCode != http.StatusOK {
		t.Fatalf("admin GET /projects = %d, want 200", p.StatusCode)
	}
}

// TestIntegrationProjectBindingIsScoped: a user bound only in project A
// may sign in, holds a Contributor permission in A, is denied the same
// permission in project B, and, through HTTP, is denied a role route (all
// role routes are decided in the global domain today).
func TestIntegrationProjectBindingIsScoped(t *testing.T) {
	t.Parallel()
	rig := newIntegrationRig(t)
	const sub = "100000000000000000555"
	if _, err := rig.enforcer.AddGroupingPolicy(sub, "Contributor", "proj-a"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		project string
		want    bool
	}{{"proj-a", true}, {"proj-b", false}, {db.Global, false}} {
		got, err := db.Authorize(rig.enforcer, sub, c.project, "Projects", "Read")
		if err != nil || got != c.want {
			t.Errorf("Authorize(%s, Projects Read) = %v, %v; want %v", c.project, got, err, c.want)
		}
	}

	res := rig.signIn(t, sub)
	s := sessionCookieOf(res)
	if res.StatusCode != http.StatusFound || s == nil || s.MaxAge <= 0 {
		t.Fatalf("project-bound callback = %d with cookie %v, want 302 and a session", res.StatusCode, s)
	}
	if me := rig.do(http.MethodGet, MePath, s); me.StatusCode != http.StatusOK {
		t.Fatalf("project-bound GET /api/v1/me = %d, want 200", me.StatusCode)
	}
	if p := rig.do(http.MethodGet, "/projects", s); p.StatusCode != http.StatusForbidden {
		t.Fatalf("project-bound GET /projects (global domain) = %d, want 403", p.StatusCode)
	}
}

// TestIntegrationLogoutEndsSession: signing out over the real Redis store
// deletes the session, clears the cookie with the same flags it was set
// with, and a request carrying the old cookie afterwards is signed out.
func TestIntegrationLogoutEndsSession(t *testing.T) {
	t.Parallel()
	rig := newIntegrationRig(t)
	s := sessionCookieOf(rig.signIn(t, integrationAdmin))
	if s == nil || rig.sessionKeys(t) != 1 {
		t.Fatalf("admin sign-in left cookie %v and %d keys, want a cookie and 1 key", s, rig.sessionKeys(t))
	}
	if me := rig.do(http.MethodGet, MePath, s); me.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/me before logout = %d, want 200", me.StatusCode)
	}

	out := rig.do(http.MethodPost, LogoutPath, s)
	if out.StatusCode != http.StatusNoContent {
		t.Fatalf("logout = %d, want 204", out.StatusCode)
	}
	c := sessionCookieOf(out)
	if c == nil || c.MaxAge >= 0 || c.Value != "" || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != "/" {
		t.Fatalf("logout cookie = %+v, want huddle_session cleared, HttpOnly, Secure, SameSite=Lax, Path=/", c)
	}
	if n := rig.sessionKeys(t); n != 0 {
		t.Fatalf("redis holds %d session keys after logout, want 0", n)
	}
	if me := rig.do(http.MethodGet, MePath, s); me.StatusCode != http.StatusUnauthorized {
		t.Fatalf("GET /api/v1/me with the old cookie after logout = %d, want 401", me.StatusCode)
	}
}

// TestIntegrationMeRolesFromBindings: /api/v1/me reports the roles the user is
// bound to, read from Casbin, not a fixed value. The bootstrapped admin is
// Admin in the global domain; a user bound in two projects gets both.
func TestIntegrationMeRolesFromBindings(t *testing.T) {
	t.Parallel()
	rig := newIntegrationRig(t)
	const sub = "100000000000000000444"
	for _, b := range [][]string{{sub, "Manager", "proj-b"}, {sub, "Contributor", "proj-a"}} {
		if _, err := rig.enforcer.AddGroupingPolicy(b[0], b[1], b[2]); err != nil {
			t.Fatal(err)
		}
	}
	for who, want := range map[string]string{
		integrationAdmin: `[{"role":"Admin","domain":"global"}]`,
		sub:              `[{"role":"Contributor","domain":"proj-a"},{"role":"Manager","domain":"proj-b"}]`,
	} {
		s := sessionCookieOf(rig.signIn(t, who))
		me := rig.do(http.MethodGet, MePath, s)
		if me.StatusCode != http.StatusOK {
			t.Fatalf("GET /api/v1/me as %s = %d, want 200", who, me.StatusCode)
		}
		var body struct {
			Roles json.RawMessage `json:"roles"`
		}
		if err := json.NewDecoder(me.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if got := string(body.Roles); got != want {
			t.Errorf("GET /api/v1/me as %s roles = %s, want %s", who, got, want)
		}
	}
}

const integrationOther = "100000000000000000777"

func (rig *integrationRig) allowed(t *testing.T, res *http.Response) *http.Cookie {
	t.Helper()
	c := sessionCookieOf(res)
	if res.StatusCode != http.StatusFound || c == nil || c.MaxAge <= 0 {
		t.Fatalf("callback = %d with cookie %v, want 302 and a session", res.StatusCode, c)
	}
	return c
}

// TestIntegrationFirstSignInBecomesAdminOnce: on a fresh database the first
// sign-in becomes the global Admin, the second is refused, and deleting
// every Admin binding afterwards does not make the next sign-in an Admin,
// neither on the running server nor after a restart (IMM-2246).
func TestIntegrationFirstSignInBecomesAdminOnce(t *testing.T) {
	t.Parallel()
	rig := newIntegrationRigWith(t, "", settings.SignupInviteOnly)
	s := rig.allowed(t, rig.signIn(t, integrationOther))
	if p := rig.do(http.MethodGet, "/projects", s); p.StatusCode != http.StatusOK {
		t.Fatalf("first user GET /projects = %d, want 200 (it is Admin)", p.StatusCode)
	}
	second := "100000000000000000888"
	if res := rig.signIn(t, second); res.StatusCode != http.StatusForbidden {
		t.Fatalf("second sign-in = %d, want 403", res.StatusCode)
	}

	if _, err := rig.enforcer.RemoveGroupingPolicy(integrationOther, db.AdminRole, db.Global); err != nil {
		t.Fatal(err)
	}
	if res := rig.signIn(t, second); res.StatusCode != http.StatusForbidden {
		t.Fatalf("sign-in after every Admin binding was deleted = %d, want 403", res.StatusCode)
	}
	// A restart (a new enforcer over the same database, no HUDDLE_ADMIN_SUB).
	e2, err := db.NewEnforcer(context.Background(), rig.pool, "")
	if err != nil {
		t.Fatal(err)
	}
	rig.enforcer = e2
	if ok, err := db.HasRoleBinding(e2, second); err != nil || ok {
		t.Fatalf("second holds a binding after restart: %v, %v", ok, err)
	}
	var rows int
	if err := rig.pool.QueryRow(context.Background(), `SELECT count(*) FROM instance_bootstrap`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("instance_bootstrap rows = %d, %v; want 1", rows, err)
	}
}

// TestIntegrationConfiguredAdminClosesFirstSignIn: an install whose Admin
// came from HUDDLE_ADMIN_SUB (dev, prod) never lets a stranger become
// Admin, also once that Admin's binding is gone.
func TestIntegrationConfiguredAdminClosesFirstSignIn(t *testing.T) {
	t.Parallel()
	rig := newIntegrationRig(t)
	if res := rig.signIn(t, integrationOther); res.StatusCode != http.StatusForbidden {
		t.Fatalf("stranger sign-in = %d, want 403", res.StatusCode)
	}
	if _, err := rig.enforcer.RemoveGroupingPolicy(integrationAdmin, db.AdminRole, db.Global); err != nil {
		t.Fatal(err)
	}
	if res := rig.signIn(t, integrationOther); res.StatusCode != http.StatusForbidden {
		t.Fatalf("stranger sign-in after the Admin was removed = %d, want 403", res.StatusCode)
	}
}

// TestIntegrationOpenSignup: in open mode a subject with no binding signs
// in (and reaches /me), but holds no role: a role route is still 403.
func TestIntegrationOpenSignup(t *testing.T) {
	t.Parallel()
	rig := newIntegrationRigWith(t, integrationAdmin, settings.SignupOpen)
	s := rig.allowed(t, rig.signIn(t, integrationOther))
	if me := rig.do(http.MethodGet, MePath, s); me.StatusCode != http.StatusOK {
		t.Fatalf("open-mode user GET /api/v1/me = %d, want 200", me.StatusCode)
	}
	if p := rig.do(http.MethodGet, "/projects", s); p.StatusCode != http.StatusForbidden {
		t.Fatalf("open-mode user GET /projects = %d, want 403", p.StatusCode)
	}
	// Open does not turn an empty instance's first sign-in into anything else.
	if ok, _ := db.HasRoleBinding(rig.enforcer, integrationOther); ok {
		t.Fatal("open sign-in created a binding")
	}
}

// TestIntegrationFirstSignInRace: simultaneous first sign-ins yield exactly
// one Admin.
func TestIntegrationFirstSignInRace(t *testing.T) {
	t.Parallel()
	rig := newIntegrationRigWith(t, "", settings.SignupInviteOnly)
	// One claims function for every goroutine: it finds the subject by the
	// attempt's nonce, which each goroutine registers after starting.
	var mu sync.Mutex
	subByNonce := map[string]string{}
	rig.google.claims = func(auth url.Values) map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return map[string]any{
			"iss": rig.google.srv.URL, "aud": fakeClientID, "azp": fakeClientID, "sub": subByNonce[auth.Get("nonce")],
			"exp": 4102444800, "iat": 1700000000, "nonce": auth.Get("nonce"),
			"email": "person@example.com", "email_verified": true, "name": "Person",
		}
	}
	const n = 8
	codes := make(chan int, n)
	var wg sync.WaitGroup
	gate := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(sub string) {
			defer wg.Done()
			start := rig.do(http.MethodGet, AuthStartPath)
			loc, err := url.Parse(start.Header.Get("Location"))
			if err != nil || start.StatusCode != http.StatusFound {
				codes <- -1
				return
			}
			mu.Lock()
			subByNonce[loc.Query().Get("nonce")] = sub
			mu.Unlock()
			state, code := rig.google.authorize(start.Header.Get("Location"))
			var stateCookie *http.Cookie
			for _, c := range start.Cookies() {
				if c.Name == StateCookie {
					stateCookie = c
				}
			}
			callback := AuthCallbackPath + "?" + url.Values{"state": {state}, "code": {code}}.Encode()
			<-gate
			codes <- rig.do(http.MethodGet, callback, stateCookie).StatusCode
		}(fmt.Sprintf("1000000000000000009%02d", i))
	}
	close(gate)
	wg.Wait()
	close(codes)
	ok := 0
	for c := range codes {
		switch c {
		case http.StatusFound:
			ok++
		case http.StatusForbidden:
		default:
			t.Fatalf("callback = %d", c)
		}
	}
	if ok != 1 {
		t.Fatalf("%d sign-ins succeeded, want exactly 1", ok)
	}
	admins, err := rig.enforcer.GetFilteredGroupingPolicy(1, db.AdminRole, db.Global)
	if err != nil || len(admins) != 1 {
		t.Fatalf("global admins = %v, %v; want 1", admins, err)
	}
}
