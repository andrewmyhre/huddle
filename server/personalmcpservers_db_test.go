package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/secretbox"
)

// The personal MCP server routes (IMM-2746) over the real test Postgres and
// the real Casbin enforcer, with project tokens switched on, so the guard
// decides every caller exactly as in production. Isolation, the Admin, the
// project token, the name rule, the per-user limit, the address check and
// the OAuth flow are each pinned here. Runs only where
// HUDDLE_TEST_DATABASE_URL is set (CI).

const (
	pmUserA = "400000000000000000001"
	pmUserB = "400000000000000000002"
)

type personalMCPRig struct {
	t      *testing.T
	pool   *pgxpool.Pool
	q      *sqlc.Queries
	store  *memStore
	host   *fakeOAuthHost
	oauth  *MCPOAuthAPI
	api    *PersonalMCPServerAPI
	h      http.Handler
	bodies []string
	logs   *lockedLog
}

func newPersonalMCPRig(t *testing.T) *personalMCPRig {
	t.Helper()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	e, err := db.NewEnforcer(ctx, pool, subAdmin)
	if err != nil {
		t.Fatal(err)
	}
	authz := CasbinAuthorizer{Enforcer: e}
	store := newMemStore()
	for _, sub := range []string{pmUserA, pmUserB, subAdmin} {
		if err := q.UpsertUser(ctx, sqlc.UpsertUserParams{Subject: sub, Name: "n" + sub, Email: sub + "@example.com"}); err != nil {
			t.Fatal(err)
		}
		store.data[sessionFor(sub)] = map[string]string{sessionSub: sub, sessionName: "n", sessionEmail: "e@example.com", sessionAvatar: ""}
	}
	rig := &personalMCPRig{t: t, pool: pool, q: q, store: store, host: newFakeOAuthHost(t), logs: &lockedLog{}}
	log := zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.AddSync(rig.logs), zapcore.DebugLevel))
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	box, _ := secretbox.New(key)
	oauth, err := NewMCPOAuthAPI(MCPOAuthConfig{DB: q, Box: box, States: store, Locker: NewPGMCPLocker(pool), Authorizer: authz,
		CallbackURL: oauthCallback, Log: log, AllowHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	rig.oauth = oauth
	rig.api = NewPersonalMCPServerAPI(pool, log).WithOAuthRevoker(oauth.RevokeAndHold)
	rig.api.urls = mcpURLPolicy{resolve: mcpResolve, personal: true}
	r := NewRouter("t", "0").WithAuth(store, authz).WithTokens(q, authz).WithLog(log)
	own := Authenticated
	for _, err := range []error{
		Register(r, op(http.MethodGet, MeMCPServersPath, own), rig.api.List),
		Register(r, Operation{OperationID: "create-my-mcp", Method: http.MethodPost, Path: MeMCPServersPath, Permission: own, DefaultStatus: http.StatusCreated}, rig.api.Create),
		Register(r, op(http.MethodGet, MeMCPServerPath, own), rig.api.Get),
		Register(r, op(http.MethodPatch, MeMCPServerPath, own), rig.api.Patch),
		Register(r, op(http.MethodDelete, MeMCPServerPath, own), rig.api.Delete),
		Register(r, op(http.MethodPost, MeMCPServerConnectPath, own), oauth.ConnectPersonal),
		Register(r, op(http.MethodPost, MeMCPServerDisconnectPath, own), oauth.DisconnectPersonal),
		Register(r, op(http.MethodPatch, MeMCPServerOAuthClientPath, own), oauth.SetClientPersonal),
		Register(r, op(http.MethodPost, MeMCPServerOAuthCompletePath, own), oauth.CompletePersonal),
		Register(r, Operation{OperationID: "cb", Method: http.MethodGet, Path: MCPOAuthCallbackPath, Permission: Authenticated, DefaultStatus: http.StatusFound}, oauth.Callback),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	rig.h = mustBuild(t, r, log)
	t.Cleanup(func() {
		all := strings.Join(rig.bodies, "\n") + rig.logs.String()
		for _, s := range []string{fakeAccessPrefix, "rt-fake-", "code-"} {
			if strings.Contains(all, s) {
				t.Errorf("a secret (%s) was served or logged", s)
			}
		}
	})
	return rig
}

// do sends a request as the signed-in user as, with the Authorization header
// when as starts with "Bearer ", or with no credentials when as is "".
func (rig *personalMCPRig) do(as, method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	switch {
	case strings.HasPrefix(as, "Bearer "):
		req.Header.Set("Authorization", as)
	case as != "":
		req.AddCookie(&http.Cookie{Name: SessionCookie, Value: sessionFor(as)})
	}
	rig.h.ServeHTTP(rec, req)
	rig.bodies = append(rig.bodies, rec.Body.String())
	return rec
}

func pmPath(p, id string) string { return strings.Replace(p, "{serverID}", id, 1) }

// create registers a server as as and returns it; it fails the test unless 201.
func (rig *personalMCPRig) create(as, name string) ProjectMCPServer {
	rig.t.Helper()
	rec := rig.do(as, http.MethodPost, MeMCPServersPath, mcpBody(name, "https://api.example.com/mcp"))
	if rec.Code != http.StatusCreated {
		rig.t.Fatalf("create %s as %s = %d: %s", name, as, rec.Code, rec.Body)
	}
	return decodeMCP(rig.t, rec)
}

// seed stores a personal server of owner at url, without the API's checks, so
// a test can point one at the fake authorization host.
func (rig *personalMCPRig) seed(owner, name, url, callback string) pgtype.UUID {
	rig.t.Helper()
	id, _ := newUUID()
	if _, err := rig.pool.Exec(context.Background(), `INSERT INTO project_mcp_servers (id, owner_user_id, name, url, transport, auth_kind, oauth_callback, enabled, status, created_by, updated_by)
		VALUES ($1, $2, $3, $4, 'http', 'oauth', $5, true, 'needs_auth', $2, $2)`, id, owner, name, url, callback); err != nil {
		rig.t.Fatal(err)
	}
	return id
}

// tiers reads a server's three tier columns.
func (rig *personalMCPRig) tiers(id string) (project, org, owner *string) {
	rig.t.Helper()
	if err := rig.pool.QueryRow(context.Background(), `SELECT project_id::text, organization_id::text, owner_user_id FROM project_mcp_servers WHERE id = $1`, id).Scan(&project, &org, &owner); err != nil {
		rig.t.Fatal(err)
	}
	return
}

func (rig *personalMCPRig) count(owner string) int {
	rig.t.Helper()
	var n int
	if err := rig.pool.QueryRow(context.Background(), `SELECT count(*) FROM project_mcp_servers WHERE owner_user_id = $1`, owner).Scan(&n); err != nil {
		rig.t.Fatal(err)
	}
	return n
}

func (rig *personalMCPRig) listNames(as string) []string {
	rig.t.Helper()
	rec := rig.do(as, http.MethodGet, MeMCPServersPath, "")
	if rec.Code != http.StatusOK {
		rig.t.Fatalf("list as %s = %d: %s", as, rec.Code, rec.Body)
	}
	var out struct {
		Servers []ProjectMCPServer `json:"servers"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		rig.t.Fatal(err)
	}
	var names []string
	for _, s := range out.Servers {
		names = append(names, s.Name)
	}
	return names
}

func TestPersonalMCPServerCRUD(t *testing.T) {
	t.Parallel()
	rig := newPersonalMCPRig(t)
	s := rig.create(pmUserA, "my_monarch")
	if s.Name != "my_monarch" || s.Status != MCPStatusNeedsAuth || s.AuthKind != "oauth" || s.Transport != "http" || !s.Enabled ||
		s.CreatedBy != pmUserA || s.OAuthConnected || s.ClientSecretSet || s.OAuthCallback != MCPCallbackWeb {
		t.Fatalf("created = %+v", s)
	}
	// The tier columns: the owner, and nothing else.
	if p, o, w := rig.tiers(s.ID); p != nil || o != nil || w == nil || *w != pmUserA {
		t.Fatalf("tier columns = %v %v %v, want only the owner", p, o, w)
	}
	if got := rig.listNames(pmUserA); len(got) != 1 || got[0] != "my_monarch" {
		t.Fatalf("list = %v", got)
	}
	if rec := rig.do(pmUserA, http.MethodGet, pmPath(MeMCPServerPath, s.ID), ""); rec.Code != 200 {
		t.Fatalf("get = %d", rec.Code)
	}
	if rec := rig.create2(pmUserA, "my_monarch"); rec.Code != http.StatusConflict {
		t.Fatalf("a second my_monarch = %d, want 409: %s", rec.Code, rec.Body)
	}

	// A sign-in's tokens, so a patch that re-points the server has something to drop.
	ctx := context.Background()
	sid, _ := parseServerID(s.ID)
	if _, err := rig.pool.Exec(ctx, `INSERT INTO project_mcp_oauth (server_id, client_id, access_ciphertext) VALUES ($1, 'c', '\x01')`, sid); err != nil {
		t.Fatal(err)
	}
	// Enabled alone keeps the connection.
	if rec := rig.do(pmUserA, http.MethodPatch, pmPath(MeMCPServerPath, s.ID), `{"enabled":false}`); rec.Code != 200 {
		t.Fatalf("patch enabled = %d: %s", rec.Code, rec.Body)
	}
	if got := decodeMCP(t, rig.do(pmUserA, http.MethodGet, pmPath(MeMCPServerPath, s.ID), "")); got.Enabled || !got.OAuthConnected {
		t.Fatalf("after enabled=false: %+v", got)
	}
	// A new address drops it.
	rec := rig.do(pmUserA, http.MethodPatch, pmPath(MeMCPServerPath, s.ID), `{"url":"https://mcp.example.org/mcp"}`)
	if got := decodeMCP(t, rec); rec.Code != 200 || got.OAuthConnected || got.Status != MCPStatusNeedsAuth || got.URL != "https://mcp.example.org/mcp" {
		t.Fatalf("after a new url: %d %+v", rec.Code, got)
	}
	// The patch did not move the server between tiers.
	if p, o, w := rig.tiers(s.ID); p != nil || o != nil || w == nil || *w != pmUserA {
		t.Fatalf("tier columns after a patch = %v %v %v", p, o, w)
	}
	if rec := rig.do(pmUserA, http.MethodDelete, pmPath(MeMCPServerPath, s.ID), ""); rec.Code != http.StatusNoContent && rec.Code != 200 {
		t.Fatalf("delete = %d: %s", rec.Code, rec.Body)
	}
	if rec := rig.do(pmUserA, http.MethodGet, pmPath(MeMCPServerPath, s.ID), ""); rec.Code != 404 {
		t.Fatalf("get after delete = %d", rec.Code)
	}
	var n int
	if err := rig.pool.QueryRow(ctx, `SELECT count(*) FROM project_mcp_oauth WHERE server_id = $1`, sid).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the connection outlived the server: %d %v", n, err)
	}
}

func (rig *personalMCPRig) create2(as, name string) *httptest.ResponseRecorder {
	return rig.do(as, http.MethodPost, MeMCPServersPath, mcpBody(name, "https://api.example.com/mcp"))
}

// TestPersonalMCPServerIsolation: another user, and the Admin, reach nothing
// of a user's server by any route, and what they ask for is 404, the same as a
// server that does not exist. The owner's server is untouched afterwards.
func TestPersonalMCPServerIsolation(t *testing.T) {
	t.Parallel()
	rig := newPersonalMCPRig(t)
	s := rig.create(pmUserA, "my_monarch")
	sid, _ := parseServerID(s.ID)
	if _, err := rig.pool.Exec(context.Background(), `INSERT INTO project_mcp_oauth (server_id, client_id, access_ciphertext) VALUES ($1, 'c', '\x01')`, sid); err != nil {
		t.Fatal(err)
	}
	for _, who := range []string{pmUserB, subAdmin} {
		for _, c := range []struct{ method, path, body string }{
			{http.MethodGet, MeMCPServerPath, ""},
			{http.MethodPatch, MeMCPServerPath, `{"enabled":false}`},
			{http.MethodPatch, MeMCPServerPath, `{"url":"https://mcp.example.org/mcp"}`},
			{http.MethodDelete, MeMCPServerPath, ""},
			{http.MethodPost, MeMCPServerConnectPath, `{}`},
			{http.MethodPost, MeMCPServerDisconnectPath, ""},
			{http.MethodPatch, MeMCPServerOAuthClientPath, `{"client_id":"x","client_secret":"y"}`},
			{http.MethodPost, MeMCPServerOAuthCompletePath, `{"url":"?code=a&state=b"}`},
		} {
			if rec := rig.do(who, c.method, pmPath(c.path, s.ID), c.body); rec.Code != http.StatusNotFound {
				t.Errorf("%s %s as %s = %d, want 404: %s", c.method, c.path, who, rec.Code, rec.Body)
			}
		}
		if got := rig.listNames(who); len(got) != 0 {
			t.Errorf("%s lists %v of another user's servers", who, got)
		}
	}
	// The same name is free for another user: names are unique per user.
	if b := rig.create(pmUserB, "my_monarch"); b.ID == s.ID {
		t.Fatal("two users share a server")
	}
	got := decodeMCP(t, rig.do(pmUserA, http.MethodGet, pmPath(MeMCPServerPath, s.ID), ""))
	if !got.Enabled || got.URL != "https://api.example.com/mcp" || !got.OAuthConnected || got.Status != MCPStatusNeedsAuth {
		t.Fatalf("the owner's server after the attempts = %+v", got)
	}
	if got := rig.listNames(pmUserB); len(got) != 1 {
		t.Fatalf("B's list = %v, want only B's own", got)
	}
}

// TestPersonalMCPServerRefusesTokensAndAnonymous: a project token (of either
// role) is 403 on every personal route and changes nothing; no credentials is 401.
func TestPersonalMCPServerRefusesTokensAndAnonymous(t *testing.T) {
	t.Parallel()
	rig := newPersonalMCPRig(t)
	ctx := context.Background()
	s := rig.create(pmUserA, "my_monarch")
	project, _ := newUUID()
	if _, err := rig.q.CreateProject(ctx, sqlc.CreateProjectParams{ID: project, Slug: "pmcp", Name: "pmcp", CreatedBy: subAdmin, OrganizationID: db.DefaultOrganization()}); err != nil {
		t.Fatal(err)
	}
	routes := []struct{ method, path, body string }{
		{http.MethodGet, MeMCPServersPath, ""},
		{http.MethodPost, MeMCPServersPath, mcpBody("my_other", "https://api.example.com/mcp")},
		{http.MethodGet, MeMCPServerPath, ""},
		{http.MethodPatch, MeMCPServerPath, `{"enabled":false}`},
		{http.MethodDelete, MeMCPServerPath, ""},
		{http.MethodPost, MeMCPServerConnectPath, `{}`},
		{http.MethodPost, MeMCPServerDisconnectPath, ""},
		{http.MethodPatch, MeMCPServerOAuthClientPath, `{"client_id":"x"}`},
		{http.MethodPost, MeMCPServerOAuthCompletePath, `{"url":"?code=a&state=b"}`},
	}
	for _, role := range []string{db.AgentClientRole, db.ProjectAgentClientRole} {
		secret, _, err := db.MintProjectToken(ctx, rig.q, project, strings.ToLower(strings.ReplaceAll(role, " ", "-")), role, subAdmin, time.Time{}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range routes {
			if rec := rig.do("Bearer "+secret, c.method, pmPath(c.path, s.ID), c.body); rec.Code != http.StatusForbidden {
				t.Errorf("%s token %s %s = %d, want 403: %s", role, c.method, c.path, rec.Code, rec.Body)
			}
		}
	}
	for _, c := range routes {
		if rec := rig.do("", c.method, pmPath(c.path, s.ID), c.body); rec.Code != http.StatusUnauthorized {
			t.Errorf("anonymous %s %s = %d, want 401", c.method, c.path, rec.Code)
		}
	}
	if n := rig.count(pmUserA); n != 1 {
		t.Fatalf("A has %d servers after the refused calls, want 1", n)
	}
	// The handlers refuse too when called without the guard: a bearer caller has no session.
	bearer := context.WithValue(noteRequestSession(ctx, &Session{UserID: pmUserA}), bearerKey{}, true)
	if _, err := rig.api.List(bearer, nil); err == nil {
		t.Error("List answered a caller with no session")
	}
}

func TestPersonalMCPServerNameRule(t *testing.T) {
	t.Parallel()
	rig := newPersonalMCPRig(t)
	for name, want := range map[string]int{
		"monarch":                       http.StatusUnprocessableEntity, // no my_ prefix
		"huddle":                        http.StatusUnprocessableEntity,
		"my":                            http.StatusUnprocessableEntity,
		"my_":                           http.StatusUnprocessableEntity, // trailing underscore
		"my__x":                         http.StatusUnprocessableEntity, // double underscore
		"My_monarch":                    http.StatusUnprocessableEntity,
		"my_" + strings.Repeat("a", 18): http.StatusUnprocessableEntity, // 21 characters
		"my_" + strings.Repeat("a", 17): http.StatusCreated,             // 20: the longest
		"my_ok":                         http.StatusCreated,
	} {
		if rec := rig.create2(pmUserA, name); rec.Code != want {
			t.Errorf("name %q = %d, want %d: %s", name, rec.Code, want, rec.Body)
		}
	}
	if n := rig.count(pmUserA); n != 2 {
		t.Errorf("A has %d servers, want the 2 that were accepted", n)
	}
}

func TestPersonalMCPServerLimit(t *testing.T) {
	t.Parallel()
	rig := newPersonalMCPRig(t)
	for i := 0; i < MaxPersonalMCPServers; i++ {
		rig.create(pmUserA, "my_s"+string(rune('a'+i)))
	}
	rec := rig.create2(pmUserA, "my_over")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "most personal MCP servers") {
		t.Fatalf("the 11th = %d: %s", rec.Code, rec.Body)
	}
	// The limit is per user.
	rig.create(pmUserB, "my_first")
	// Removing one frees a place.
	list := rig.do(pmUserA, http.MethodGet, MeMCPServersPath, "")
	var out struct {
		Servers []ProjectMCPServer `json:"servers"`
	}
	_ = json.Unmarshal(list.Body.Bytes(), &out)
	if rec := rig.do(pmUserA, http.MethodDelete, pmPath(MeMCPServerPath, out.Servers[0].ID), ""); rec.Code >= 300 {
		t.Fatalf("delete = %d", rec.Code)
	}
	rig.create(pmUserA, "my_again")
}

// TestPersonalMCPServerLimitHoldsUnderConcurrency: twenty creates at once
// store exactly the limit, because the count is taken under a lock on the
// user's row.
func TestPersonalMCPServerLimitHoldsUnderConcurrency(t *testing.T) {
	t.Parallel()
	rig := newPersonalMCPRig(t)
	var wg sync.WaitGroup
	var mu sync.Mutex
	created := 0
	for i := 0; i < 2*MaxPersonalMCPServers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rec := rig.create2(pmUserA, "my_c"+string(rune('a'+i)))
			if rec.Code == http.StatusCreated {
				mu.Lock()
				created++
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	if n := rig.count(pmUserA); n != MaxPersonalMCPServers || created != MaxPersonalMCPServers {
		t.Fatalf("stored %d, created answers %d, want %d", n, created, MaxPersonalMCPServers)
	}
}

// TestPersonalMCPServerChecksTheAddress: any signed-in user can now point the
// API pod at a url, so the address check of the project routes runs before
// anything is stored or requested, on create and on a new url.
func TestPersonalMCPServerChecksTheAddress(t *testing.T) {
	t.Parallel()
	rig := newPersonalMCPRig(t)
	for _, u := range []string{
		"http://api.example.com/mcp", "https://127.0.0.1/mcp", "https://10.1.2.3/mcp", "https://rebind.example.com/mcp",
		"https://mixed.example.com/mcp", "https://169.254.169.254/latest", "https://redis/mcp", "https://x.cluster.local/mcp",
		"https://user:pw@api.example.com/mcp", "https://api.example.com/mcp?token=1", "https://[::1]/mcp",
	} {
		if rec := rig.do(pmUserA, http.MethodPost, MeMCPServersPath, mcpBody("my_ssrf", u)); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("create at %s = %d, want 422: %s", u, rec.Code, rec.Body)
		}
	}
	if n := rig.count(pmUserA); n != 0 {
		t.Fatalf("%d servers stored from refused urls", n)
	}
	s := rig.create(pmUserA, "my_ok")
	for _, u := range []string{"https://127.0.0.1/mcp", "https://rebind.example.com/mcp", "http://api.example.com/mcp"} {
		if rec := rig.do(pmUserA, http.MethodPatch, pmPath(MeMCPServerPath, s.ID), `{"url":"`+u+`"}`); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("patch to %s = %d, want 422: %s", u, rec.Code, rec.Body)
		}
	}
	if got := decodeMCP(t, rig.do(pmUserA, http.MethodGet, pmPath(MeMCPServerPath, s.ID), "")); got.URL != "https://api.example.com/mcp" {
		t.Fatalf("url after refused patches = %s", got.URL)
	}
	// A header server sends a project secret: not for a personal server.
	for _, body := range []string{
		`{"name":"my_hdr","url":"https://api.example.com/mcp","auth_kind":"header","header_name":"X-Key","header_secret_name":"K"}`,
		`{"name":"my_hdr","url":"https://api.example.com/mcp","auth_kind":"header"}`,
	} {
		if rec := rig.do(pmUserA, http.MethodPost, MeMCPServersPath, body); rec.Code != http.StatusUnprocessableEntity && rec.Code != http.StatusBadRequest {
			t.Errorf("header create = %d, want 422: %s", rec.Code, rec.Body)
		}
	}
	if rec := rig.do(pmUserA, http.MethodPatch, pmPath(MeMCPServerPath, s.ID), `{"auth_kind":"header"}`); rec.Code != http.StatusUnprocessableEntity && rec.Code != http.StatusBadRequest {
		t.Errorf("patch to header = %d, want 422: %s", rec.Code, rec.Body)
	}
	// none is fine, and leaving oauth resets the redirect choice.
	if rec := rig.do(pmUserA, http.MethodPatch, pmPath(MeMCPServerPath, s.ID), `{"auth_kind":"none"}`); rec.Code != 200 {
		t.Errorf("patch to none = %d: %s", rec.Code, rec.Body)
	}
}

// ---- the OAuth routes ------------------------------------------------------

func (rig *personalMCPRig) connect(as, id, body string) *httptest.ResponseRecorder {
	return rig.do(as, http.MethodPost, pmPath(MeMCPServerConnectPath, id), body)
}

// authorizeURL connects and returns the url the browser would be sent to.
func (rig *personalMCPRig) authorizeURL(as, id string) string {
	rig.t.Helper()
	rec := rig.connect(as, id, `{}`)
	if rec.Code != 200 {
		rig.t.Fatalf("connect %d %s", rec.Code, rec.Body)
	}
	var out struct {
		AuthorizeURL string `json:"authorize_url"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.AuthorizeURL == "" {
		rig.t.Fatalf("connect body %s", rec.Body)
	}
	return out.AuthorizeURL
}

// browse is the browser at the authorization server: the Location it is sent to.
func (rig *personalMCPRig) browse(authURL string) *url.URL {
	rig.t.Helper()
	hc := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := hc.Get(authURL)
	if err != nil {
		rig.t.Fatal(err)
	}
	defer resp.Body.Close()
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || resp.StatusCode != http.StatusFound {
		rig.t.Fatalf("authorize answered %d", resp.StatusCode)
	}
	return loc
}

func (rig *personalMCPRig) callback(as string, loc *url.URL) *url.URL {
	rig.t.Helper()
	rec := rig.do(as, http.MethodGet, MCPOAuthCallbackPath+"?"+loc.RawQuery, "")
	if rec.Code != http.StatusFound {
		rig.t.Fatalf("callback %d %s", rec.Code, rec.Body)
	}
	out, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		rig.t.Fatal(err)
	}
	return out
}

func (rig *personalMCPRig) status(id pgtype.UUID) (string, bool) {
	rig.t.Helper()
	var st string
	var conn bool
	if err := rig.pool.QueryRow(context.Background(), `SELECT s.status, COALESCE(o.access_ciphertext IS NOT NULL, false) FROM project_mcp_servers s LEFT JOIN project_mcp_oauth o ON o.server_id = s.id WHERE s.id = $1`, id).Scan(&st, &conn); err != nil {
		rig.t.Fatal(err)
	}
	return st, conn
}

func TestPersonalMCPOAuthWebSignIn(t *testing.T) {
	t.Parallel()
	rig := newPersonalMCPRig(t)
	id := rig.seed(pmUserA, "my_fake", rig.host.URL+"/mcp", MCPCallbackWeb)
	sid := uuidString(id)
	loc := rig.callback(pmUserA, rig.browse(rig.authorizeURL(pmUserA, sid)))
	q := loc.Query()
	if loc.Path != "/account" || q.Get("mcp_result") != "connected" || q.Get("mcp_server") != "my_fake" || q.Get("mcp_error") != "" {
		t.Fatalf("redirect %s", loc)
	}
	if st, conn := rig.status(id); st != MCPStatusConnected || !conn {
		t.Fatalf("after sign-in: %s connected=%v", st, conn)
	}
	var by string
	if err := rig.pool.QueryRow(context.Background(), `SELECT connected_by FROM project_mcp_oauth WHERE server_id = $1`, id).Scan(&by); err != nil || by != pmUserA {
		t.Fatalf("connected_by = %q %v", by, err)
	}
	// The registered client is the one for this server's callback.
	if a := rig.host.asked[0]; a.Get("redirect_uri") != oauthCallback || a.Get("resource") != rig.host.URL+"/mcp" {
		t.Fatalf("authorize query %v", a)
	}

	// Another user cannot disconnect it; the owner can, and the client stays.
	if rec := rig.do(pmUserB, http.MethodPost, pmPath(MeMCPServerDisconnectPath, sid), ""); rec.Code != 404 {
		t.Fatalf("B disconnect = %d", rec.Code)
	}
	if st, conn := rig.status(id); st != MCPStatusConnected || !conn {
		t.Fatalf("B's disconnect changed the server: %s %v", st, conn)
	}
	rec := rig.do(pmUserA, http.MethodPost, pmPath(MeMCPServerDisconnectPath, sid), "")
	if got := decodeMCP(t, rec); rec.Code != 200 || got.OAuthConnected || got.Status != MCPStatusNeedsAuth || got.StatusDetail != MCPDetailNotConnected.Text() {
		t.Fatalf("disconnect = %d %+v", rec.Code, got)
	}
	if len(rig.host.revoked) == 0 {
		t.Error("the tokens were not revoked at the authorization server")
	}
}

// TestPersonalMCPOAuthStateIsTheOwners: another user who holds the state (a
// stolen redirect) cannot finish a sign-in, and the attempt burns it.
func TestPersonalMCPOAuthStateIsTheOwners(t *testing.T) {
	t.Parallel()
	rig := newPersonalMCPRig(t)
	id := rig.seed(pmUserA, "my_fake", rig.host.URL+"/mcp", MCPCallbackWeb)
	loc := rig.browse(rig.authorizeURL(pmUserA, uuidString(id)))
	if got := rig.callback(pmUserB, loc); got.Query().Get("mcp_result") != "error" || got.Query().Get("mcp_error") != mcpReasonUser {
		t.Fatalf("B's callback = %s", got)
	}
	if st, conn := rig.status(id); st != MCPStatusNeedsAuth || conn {
		t.Fatalf("B finished A's sign-in: %s %v", st, conn)
	}
	if got := rig.callback(pmUserA, loc); got.Query().Get("mcp_error") != mcpReasonExpired {
		t.Fatalf("A's callback after B's = %s, want expired (the state was burned)", got)
	}
	if st, conn := rig.status(id); st != MCPStatusNeedsAuth || conn {
		t.Fatalf("the server connected anyway: %s %v", st, conn)
	}
}

// TestPersonalMCPOAuthCallbackReadsTheServerAsTheCaller: a sign-in whose
// server was removed, or is another user's, ends in an error and connects nothing.
func TestPersonalMCPOAuthCallbackReadsTheServerAsTheCaller(t *testing.T) {
	t.Parallel()
	rig := newPersonalMCPRig(t)
	id := rig.seed(pmUserA, "my_fake", rig.host.URL+"/mcp", MCPCallbackWeb)
	loc := rig.browse(rig.authorizeURL(pmUserA, uuidString(id)))
	if _, err := rig.pool.Exec(context.Background(), `DELETE FROM project_mcp_servers WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if got := rig.callback(pmUserA, loc); got.Query().Get("mcp_error") != mcpReasonServer {
		t.Fatalf("callback for a removed server = %s", got)
	}
	// A record naming A's server but carrying B as its user: B reads it as B, so it is not found.
	other := rig.seed(pmUserA, "my_other", rig.host.URL+"/mcp", MCPCallbackWeb)
	rig.store.data["forged-state"] = map[string]string{"kind": mcpOAuthKind, "user": pmUserB, "server": uuidString(other), "tier": mcpTierPersonalRec,
		"verifier": "v", "callback": MCPCallbackWeb, "exp": "9999999999"}
	if got := rig.callback(pmUserB, &url.URL{RawQuery: "state=forged-state&code=x"}); got.Query().Get("mcp_error") != mcpReasonServer {
		t.Fatalf("a forged record for another user's server = %s", got)
	}
}

func (rig *personalMCPRig) complete(as, id, pasted string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]string{"url": pasted})
	return rig.do(as, http.MethodPost, pmPath(MeMCPServerOAuthCompletePath, id), string(body))
}

func TestPersonalMCPOAuthLoopbackPasteBack(t *testing.T) {
	t.Parallel()
	rig := newPersonalMCPRig(t)
	id := rig.seed(pmUserA, "my_fake", rig.host.URL+"/mcp", MCPCallbackLoopback)
	sid := uuidString(id)
	pasted := rig.browse(rig.authorizeURL(pmUserA, sid)).String()
	if !strings.HasPrefix(pasted, MCPLoopbackRedirectURI) {
		t.Fatalf("the browser was sent to %s", pasted)
	}
	// B cannot finish it (404: not B's server), and the attempt does not burn A's sign-in.
	if rec := rig.complete(pmUserB, sid, pasted); rec.Code != 404 {
		t.Fatalf("B complete = %d", rec.Code)
	}
	rec := rig.complete(pmUserA, sid, pasted)
	if got := decodeMCP(t, rec); rec.Code != 200 || got.Status != MCPStatusConnected || !got.OAuthConnected {
		t.Fatalf("complete = %d %s", rec.Code, rec.Body)
	}
	if rec := rig.complete(pmUserA, sid, pasted); rec.Code != http.StatusGone {
		t.Fatalf("a second complete = %d, want 410", rec.Code)
	}
	// A web server is not completed by pasting.
	web := rig.seed(pmUserA, "my_web", rig.host.URL+"/mcp", MCPCallbackWeb)
	if rec := rig.complete(pmUserA, uuidString(web), pasted); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("complete on a web server = %d, want 422", rec.Code)
	}
}

// TestPersonalMCPOAuthTiersDoNotMix: a pending sign-in belongs to the tier
// that started it. A record without the personal tier (a project's) cannot be
// finished through the personal complete route, and a personal one cannot be
// finished against another of the user's servers.
func TestPersonalMCPOAuthTiersDoNotMix(t *testing.T) {
	t.Parallel()
	rig := newPersonalMCPRig(t)
	a := rig.seed(pmUserA, "my_one", rig.host.URL+"/mcp", MCPCallbackLoopback)
	b := rig.seed(pmUserA, "my_two", rig.host.URL+"/mcp", MCPCallbackLoopback)
	pasted := rig.browse(rig.authorizeURL(pmUserA, uuidString(a))).String()
	if rec := rig.complete(pmUserA, uuidString(b), pasted); rec.Code != http.StatusGone {
		t.Fatalf("a sign-in of my_one finished against my_two = %d, want 410", rec.Code)
	}
	if st, conn := rig.status(b); st != MCPStatusNeedsAuth || conn {
		t.Fatalf("my_two connected: %s %v", st, conn)
	}
	// Strip the tier from a pending record, as a project sign-in's would be.
	pasted = rig.browse(rig.authorizeURL(pmUserA, uuidString(a))).String()
	pu, _ := url.Parse(pasted)
	state := pu.Query().Get("state")
	rig.store.mu.Lock()
	delete(rig.store.data[state], "tier")
	rig.store.mu.Unlock()
	if rec := rig.complete(pmUserA, uuidString(a), pasted); rec.Code != http.StatusGone {
		t.Fatalf("a record without the personal tier finished a personal server = %d, want 410", rec.Code)
	}
	if st, conn := rig.status(a); st != MCPStatusNeedsAuth || conn {
		t.Fatalf("my_one connected: %s %v", st, conn)
	}
}

func TestPersonalMCPOAuthManualClientAndKinds(t *testing.T) {
	t.Parallel()
	rig := newPersonalMCPRig(t)
	id := rig.seed(pmUserA, "my_fake", rig.host.URL+"/mcp", MCPCallbackWeb)
	sid := uuidString(id)
	if rec := rig.do(pmUserB, http.MethodPatch, pmPath(MeMCPServerOAuthClientPath, sid), `{"client_id":"x","client_secret":"s"}`); rec.Code != 404 {
		t.Fatalf("B set client = %d", rec.Code)
	}
	if rec := rig.do(pmUserA, http.MethodPatch, pmPath(MeMCPServerOAuthClientPath, sid), `{"client_id":" x ","client_secret":"s"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("a padded client id = %d, want 422", rec.Code)
	}
	rec := rig.do(pmUserA, http.MethodPatch, pmPath(MeMCPServerOAuthClientPath, sid), `{"client_id":"client-1","client_secret":"s3cret-value"}`)
	if got := decodeMCP(t, rec); rec.Code != 200 || !got.ClientSecretSet || got.Status != MCPStatusNeedsAuth {
		t.Fatalf("set client = %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "s3cret-value") {
		t.Fatal("the client secret was returned")
	}
	// A server that is not oauth has no sign-in.
	none := rig.create(pmUserA, "my_none")
	if rec := rig.do(pmUserA, http.MethodPatch, pmPath(MeMCPServerPath, none.ID), `{"auth_kind":"none"}`); rec.Code != 200 {
		t.Fatal(rec.Body)
	}
	if rec := rig.connect(pmUserA, none.ID, `{}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("connect on a none server = %d, want 422", rec.Code)
	}
	if rec := rig.connect(pmUserA, sid, `{"scope":"a\"b"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("a bad scope = %d, want 422", rec.Code)
	}
}

// TestPersonalMCPQueriesAreKeyedByTheOwner: every query takes the owner and
// finds, locks, changes or removes nothing of another user's server. The API
// reads before it writes, so these second layers are not reachable through a
// route; they are what holds if a route ever stops reading first.
func TestPersonalMCPQueriesAreKeyedByTheOwner(t *testing.T) {
	t.Parallel()
	rig := newPersonalMCPRig(t)
	ctx := context.Background()
	id := rig.seed(pmUserA, "my_fake", "https://api.example.com/mcp", MCPCallbackWeb)
	b := ownerText(pmUserB)
	if _, err := rig.q.GetPersonalMCPServer(ctx, sqlc.GetPersonalMCPServerParams{OwnerUserID: b, ID: id}); err == nil {
		t.Error("GetPersonalMCPServer found another user's server")
	}
	if rows, err := rig.q.ListPersonalMCPServers(ctx, b); err != nil || len(rows) != 0 {
		t.Errorf("ListPersonalMCPServers = %d rows, %v", len(rows), err)
	}
	if n, err := rig.q.CountPersonalMCPServers(ctx, b); err != nil || n != 0 {
		t.Errorf("CountPersonalMCPServers = %d, %v", n, err)
	}
	if _, err := rig.q.GetPersonalMCPServerIDByName(ctx, sqlc.GetPersonalMCPServerIDByNameParams{OwnerUserID: b, Name: "my_fake"}); err == nil {
		t.Error("GetPersonalMCPServerIDByName found another user's name")
	}
	if _, err := rig.q.LockPersonalMCPServer(ctx, sqlc.LockPersonalMCPServerParams{OwnerUserID: b, ID: id}); err == nil {
		t.Error("LockPersonalMCPServer locked another user's server")
	}
	if n, err := rig.q.UpdatePersonalMCPServer(ctx, sqlc.UpdatePersonalMCPServerParams{ID: id, OwnerUserID: pmUserB, Url: "https://x.example.com", Transport: "http", AuthKind: "none",
		OauthCallback: MCPCallbackWeb, Enabled: false, Status: MCPStatusConnected}); err != nil || n != 0 {
		t.Errorf("UpdatePersonalMCPServer = %d, %v", n, err)
	}
	// The sign-in routes read and write a personal server through the realm
	// queries with the owner set: another user's server is not found there
	// either (the personal status write was folded into this one, IMM-2746).
	if n, err := rig.q.ForceMCPServerStatusInRealm(ctx, sqlc.ForceMCPServerStatusInRealmParams{ID: id, OwnerUserID: b, Status: MCPStatusError}); err != nil || n != 0 {
		t.Errorf("ForceMCPServerStatusInRealm as another user = %d, %v", n, err)
	}
	if _, err := rig.q.GetMCPServerInRealm(ctx, sqlc.GetMCPServerInRealmParams{ID: id, OwnerUserID: b}); err == nil {
		t.Error("GetMCPServerInRealm found another user's server")
	}
	if n, err := rig.q.DeletePersonalMCPServer(ctx, sqlc.DeletePersonalMCPServerParams{ID: id, OwnerUserID: b}); err != nil || n != 0 {
		t.Errorf("DeletePersonalMCPServer = %d, %v", n, err)
	}
	got, err := rig.q.GetPersonalMCPServer(ctx, sqlc.GetPersonalMCPServerParams{OwnerUserID: ownerText(pmUserA), ID: id})
	if err != nil || got.ProjectMcpServer.Url != "https://api.example.com/mcp" || !got.ProjectMcpServer.Enabled || got.ProjectMcpServer.Status != MCPStatusNeedsAuth {
		t.Fatalf("the owner's server after the attempts = %+v, %v", got.ProjectMcpServer, err)
	}
	// No query a personal route runs changes the tier columns.
	if p, o, w := rig.tiers(uuidString(id)); p != nil || o != nil || w == nil || *w != pmUserA {
		t.Errorf("tier columns = %v %v %v", p, o, w)
	}
	// A user who is not in the users table cannot be given a server (the lock finds no row).
	if _, err := rig.q.LockMCPOwner(ctx, "no-such-user"); err == nil {
		t.Error("LockMCPOwner locked a user who does not exist")
	}
}

// TestPersonalMCPCreateRefusesHeaderAuth: the route's schema already refuses
// auth_kind header; the handler refuses it too, for a caller that skips the schema.
func TestPersonalMCPCreateRefusesHeaderAuth(t *testing.T) {
	t.Parallel()
	rig := newPersonalMCPRig(t)
	ctx := noteRequestSession(context.Background(), &Session{UserID: pmUserA})
	in := &CreatePersonalMCPServerInput{}
	in.Body.Name, in.Body.URL, in.Body.AuthKind = "my_hdr", "https://api.example.com/mcp", "header"
	if _, err := rig.api.Create(ctx, in); err == nil || !strings.Contains(err.Error(), "header") {
		t.Fatalf("create with header auth = %v, want a 422 about header", err)
	}
	if n := rig.count(pmUserA); n != 0 {
		t.Fatalf("%d servers stored", n)
	}
	s := rig.create(pmUserA, "my_ok")
	sid, _ := parseServerID(s.ID)
	pin := &PatchPersonalMCPServerInput{ServerID: s.ID}
	hdr := "header"
	pin.Body.AuthKind = &hdr
	if _, err := rig.api.Patch(ctx, pin); err == nil {
		t.Error("a patch to header auth was accepted")
	}
	if got, _ := rig.api.read(ctx, pmUserA, sid); got.Body.Server.AuthKind != "oauth" {
		t.Errorf("auth kind after the refused patch = %s", got.Body.Server.AuthKind)
	}
}

// hookPersonalStore runs after once, after the next GetPersonalMCPServer: a
// test's way of changing the world between a handler's early read and its locked one.
type hookPersonalStore struct {
	personalMCPStore
	after func()
}

func (h *hookPersonalStore) GetPersonalMCPServer(ctx context.Context, a sqlc.GetPersonalMCPServerParams) (sqlc.GetPersonalMCPServerRow, error) {
	r, err := h.personalMCPStore.GetPersonalMCPServer(ctx, a)
	if f := h.after; f != nil {
		h.after = nil
		f()
	}
	return r, err
}

// TestPersonalMCPPatchChecksTheURLAgainstTheLockedRow: a url that was
// "unchanged" at the early read is a change if another edit moved the row
// meanwhile, and is then checked like any new url.
func TestPersonalMCPPatchChecksTheURLAgainstTheLockedRow(t *testing.T) {
	t.Parallel()
	rig := newPersonalMCPRig(t)
	ctx := noteRequestSession(context.Background(), &Session{UserID: pmUserA})
	// A server whose stored url resolves to a private address (seeded past the checks).
	id := rig.seed(pmUserA, "my_old", "https://rebind.example.com/mcp", MCPCallbackWeb)
	rig.api.store = &hookPersonalStore{personalMCPStore: rig.api.store, after: func() {
		if _, err := rig.pool.Exec(context.Background(), `UPDATE project_mcp_servers SET url = 'https://api.example.com/mcp' WHERE id = $1`, id); err != nil {
			t.Error(err)
		}
	}}
	in := &PatchPersonalMCPServerInput{ServerID: uuidString(id)}
	same := "https://rebind.example.com/mcp"
	in.Body.URL = &same
	if _, err := rig.api.Patch(ctx, in); err == nil || !strings.Contains(err.Error(), "address") && !strings.Contains(err.Error(), "private") && !strings.Contains(err.Error(), "public") {
		t.Fatalf("patch to a url that became a change = %v, want a refusal of the address", err)
	}
	if got, _ := rig.api.read(ctx, pmUserA, id); got.Body.Server.URL != "https://api.example.com/mcp" {
		t.Fatalf("url = %s", got.Body.Server.URL)
	}
}

// TestPersonalMCPPatchDropsTheConnectionOnEachTerm: a new auth kind, and a
// new redirect choice, each drop the connection (and the url does, in the
// CRUD test); a flag alone does not.
func TestPersonalMCPPatchDropsTheConnectionOnEachTerm(t *testing.T) {
	t.Parallel()
	rig := newPersonalMCPRig(t)
	ctx := context.Background()
	for _, c := range []struct{ name, body string }{
		{"authkind", `{"auth_kind":"none"}`},
		{"callback", `{"oauth_callback":"loopback"}`},
		{"transport", `{"transport":"sse"}`},
	} {
		s := rig.create(pmUserA, "my_"+c.name)
		sid, _ := parseServerID(s.ID)
		if _, err := rig.pool.Exec(ctx, `INSERT INTO project_mcp_oauth (server_id, client_id, access_ciphertext) VALUES ($1, 'c', '\x01')`, sid); err != nil {
			t.Fatal(err)
		}
		rec := rig.do(pmUserA, http.MethodPatch, pmPath(MeMCPServerPath, s.ID), c.body)
		got := decodeMCP(t, rec)
		if rec.Code != 200 {
			t.Fatalf("%s patch = %d: %s", c.name, rec.Code, rec.Body)
		}
		wantConnected := c.name == "transport"
		if got.OAuthConnected != wantConnected {
			t.Errorf("%s: oauth_connected = %v after the patch, want %v", c.name, got.OAuthConnected, wantConnected)
		}
	}
}

// TestPersonalMCPServerAddressAndCredentialAnswers (IMM-2746): over the route,
// a url with a credential is told no header secret exists for it, and an
// unresolvable host and a private one get the same 422 text.
func TestPersonalMCPServerAddressAndCredentialAnswers(t *testing.T) {
	t.Parallel()
	rig := newPersonalMCPRig(t)
	for _, u := range []string{"https://api.example.com/mcp?key=abc", "https://u:p@api.example.com/mcp"} {
		rec := rig.do(pmUserA, http.MethodPost, MeMCPServersPath, mcpBody("my_q", u))
		if rec.Code != http.StatusUnprocessableEntity || strings.Contains(rec.Body.String(), "header secret") {
			t.Errorf("create with %s = %d: %s, want 422 with no header advice", u, rec.Code, rec.Body)
		}
	}
	var details []string
	for _, u := range []string{"https://nowhere.example.net/mcp", "https://rebind.example.com/mcp", "https://10.1.2.3/mcp"} {
		rec := rig.do(pmUserA, http.MethodPost, MeMCPServersPath, mcpBody("my_p", u))
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "the address is not reachable as a public address") {
			t.Errorf("create with %s = %d: %s, want the generic address answer", u, rec.Code, rec.Body)
		}
		details = append(details, rec.Body.String())
	}
	if details[0] != details[1] || details[1] != details[2] {
		t.Errorf("the three address refusals differ: %q", details)
	}
}

// TestPersonalMCPServerIsNotAProjectServer (IMM-2746): a project member's
// project route answers 404 for a personal server's id, whatever the verb,
// and the project's list does not show it.
func TestPersonalMCPServerIsNotAProjectServer(t *testing.T) {
	t.Parallel()
	rig := newPersonalMCPRig(t)
	ctx := context.Background()
	s := rig.create(pmUserA, "my_secret")
	project, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.q.CreateProject(ctx, sqlc.CreateProjectParams{ID: project, Slug: "pm-" + strings.ToLower(uuidString(project)[:8]), Name: "pm", CreatedBy: pmUserA, OrganizationID: db.DefaultOrganization()}); err != nil {
		t.Fatal(err)
	}
	pa := NewProjectMCPServerAPI(rig.pool, nil)
	pa.urls = mcpURLPolicy{resolve: mcpResolve}
	sctx := noteRequestSession(ctx, &Session{UserID: pmUserA})
	pid := uuidString(project)
	notFound := func(what string, err error) {
		t.Helper()
		if he, ok := err.(huma.StatusError); !ok || he.GetStatus() != http.StatusNotFound {
			t.Errorf("%s = %v, want 404", what, err)
		}
	}
	_, err = pa.Get(sctx, &ProjectMCPServerInput{ProjectID: pid, ServerID: s.ID})
	notFound("project get of a personal server", err)
	off := false
	patch := &PatchProjectMCPServerInput{ProjectID: pid, ServerID: s.ID}
	patch.Body.Enabled = &off
	_, err = pa.Patch(sctx, patch)
	notFound("project patch of a personal server", err)
	_, err = pa.Delete(sctx, &ProjectMCPServerInput{ProjectID: pid, ServerID: s.ID})
	notFound("project delete of a personal server", err)
	if l, err := pa.List(sctx, &ProjectMCPServersInput{ProjectID: pid}); err != nil || len(l.Body.Servers) != 0 {
		t.Errorf("project list = %+v, %v, want empty", l, err)
	}
	if got := rig.listNames(pmUserA); len(got) != 1 {
		t.Errorf("the personal server was disturbed: %v", got)
	}
}

// A personal server's create, change and delete tell the running sessions,
// with no project (IMM-2774). A refused create does not.
// Kills: dropping a notify call (assertion: count).
func TestPersonalMCPServerTellsTheSessions(t *testing.T) {
	rig := newPersonalMCPRig(t)
	var told []pgtype.UUID
	rig.api.mcpChanged = func(_ context.Context, p pgtype.UUID) { told = append(told, p) }
	s := rig.create(pmUserA, "my_notes")
	if rec := rig.do(pmUserA, http.MethodPatch, pmPath(MeMCPServerPath, s.ID), `{"enabled":false}`); rec.Code != http.StatusOK {
		t.Fatalf("patch %d %s", rec.Code, rec.Body)
	}
	if rec := rig.do(pmUserA, http.MethodDelete, pmPath(MeMCPServerPath, s.ID), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete %d", rec.Code)
	}
	if len(told) != 3 || told[0].Valid || told[1].Valid || told[2].Valid {
		t.Fatalf("told %v, want three calls with no project", told)
	}
	if rec := rig.do(pmUserA, http.MethodPost, MeMCPServersPath, mcpBody("not_prefixed name", "https://api.example.com/mcp")); rec.Code == http.StatusCreated || len(told) != 3 {
		t.Errorf("a refused create: %d, told %d times", rec.Code, len(told))
	}
}
