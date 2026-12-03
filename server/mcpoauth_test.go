package server

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/mcpauth"
	"github.com/andrewmyhre/huddle/mcpclient"
	"github.com/andrewmyhre/huddle/secretbox"
)

// The MCP OAuth routes (IMM-2674) over in-memory stores and a fake compliant
// authorization server. The Postgres half (the queries) is
// mcpoauth_db_test.go, which runs only where HUDDLE_TEST_DATABASE_URL is set.

const (
	oauthCallback     = "https://huddle.test" + MCPOAuthCallbackPath
	oauthOtherSession = "0000000000000000000000000000000000000000000000000000000000000002"
	oauthManualSecret = "MANUAL-CLIENT-SECRET-5d1e77"
)

type oauthRig struct {
	t      *testing.T
	db     *oauthDBFake
	states *memStore
	host   *fakeOAuthHost
	api    *MCPOAuthAPI
	authz  *domainGrants
	h      http.Handler
	logs   *lockedLog
	box    *secretbox.Box
	bodies []string
	locker *mutexLocker
	proj   string
	pid    pgtype.UUID
	srv    pgtype.UUID
	// tier is the realm the server is in (empty and project: the project's);
	// org is the organization of the project and of an organization-tier
	// server (IMM-2742).
	tier string
	org  pgtype.UUID
	// skew moves the API's clock forward (IMM-2708).
	skew time.Duration
	// relaysRefusals lets the fake's refusal text (LEAK) appear in an answer:
	// the paste-back route shows the provider's own error (IMM-2707, IMM-2708).
	relaysRefusals bool
}

func newOAuthRig(t *testing.T, authKind string) *oauthRig {
	t.Helper()
	m := &memMCPStore{projects: map[pgtype.UUID]sqlc.Project{}, oauth: map[pgtype.UUID]memMCPOAuth{}}
	org, _ := newUUID()
	pid, _ := newUUID()
	m.projects[pid] = sqlc.Project{ID: pid, OrganizationID: org}
	srv, _ := newUUID()
	r := &oauthRig{t: t, db: newOAuthDBFake(m), states: newMemStore(), host: newFakeOAuthHost(t), authz: &domainGrants{},
		logs: &lockedLog{}, pid: pid, srv: srv, proj: uuidString(pid)}
	r.locker = &mutexLocker{}
	r.states.data[oauthOtherSession] = map[string]string{sessionSub: "100000000000000000002"}
	m.rows = append(m.rows, sqlc.ProjectMcpServer{ID: srv, ProjectID: pid, Name: "fake", Url: r.host.URL + "/mcp", Transport: "http",
		AuthKind: authKind, Enabled: true, Status: MCPStatusNeedsAuth, CreatedBy: testSub, UpdatedBy: testSub})
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	r.box, _ = secretbox.New(key)
	log := zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.AddSync(r.logs), zapcore.DebugLevel))
	api, err := NewMCPOAuthAPI(MCPOAuthConfig{DB: r.db, Box: r.box, States: r.states, Locker: r.locker, Authorizer: r.authz, CallbackURL: oauthCallback, Log: log, AllowHTTP: true,
		Now: func() time.Time { return time.Now().Add(r.skew) }})
	if err != nil {
		t.Fatal(err)
	}
	r.api = api
	r.authz.set(grantsIn(r.proj, mcpPatch, mcpDelete, mcpRead))
	r.org = org
	rt := NewRouter("t", "0").WithAuth(newMemStore2(r.states), r.authz).WithLog(log)
	for _, err := range []error{
		Register(rt, op(http.MethodPost, ProjectMCPServerConnectPath, InProject(mcpPatch)), api.Connect),
		Register(rt, Operation{OperationID: "cb", Method: http.MethodGet, Path: MCPOAuthCallbackPath, Permission: Authenticated, DefaultStatus: http.StatusFound}, api.Callback),
		Register(rt, op(http.MethodPost, ProjectMCPServerDisconnectPath, InProject(mcpDelete)), api.Disconnect),
		Register(rt, op(http.MethodPatch, ProjectMCPServerOAuthClientPath, InProject(mcpPatch)), api.SetClient),
		Register(rt, op(http.MethodPost, ProjectMCPServerOAuthCompletePath, InProject(mcpPatch)), api.Complete),
		// The organization and install tiers' routes (IMM-2742).
		Register(rt, op(http.MethodPost, OrganizationMCPServerConnectPath, InOrganization(orgMCPPatch)), api.ConnectOrganization),
		Register(rt, op(http.MethodPost, OrganizationMCPServerDisconnectPath, InOrganization(orgMCPDelete)), api.DisconnectOrganization),
		Register(rt, op(http.MethodPatch, OrganizationMCPServerOAuthClientPath, InOrganization(orgMCPPatch)), api.SetOrganizationClient),
		Register(rt, op(http.MethodPost, OrganizationMCPServerOAuthCompletePath, InOrganization(orgMCPPatch)), api.CompleteOrganization),
		Register(rt, op(http.MethodPost, AdminMCPServerConnectPath, instMCPPatch), api.ConnectInstall),
		Register(rt, op(http.MethodPost, AdminMCPServerDisconnectPath, instMCPDelete), api.DisconnectInstall),
		Register(rt, op(http.MethodPatch, AdminMCPServerOAuthClientPath, instMCPPatch), api.SetInstallClient),
		Register(rt, op(http.MethodPost, AdminMCPServerOAuthCompletePath, instMCPPatch), api.CompleteInstall),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	r.h = mustBuild(t, rt, log)
	t.Cleanup(func() {
		all := strings.Join(r.bodies, "\n") + r.logs.String()
		for _, s := range []string{fakeAccessPrefix, "rt-fake-", "code-", oauthManualSecret, "LEAK"} {
			if s == "LEAK" && r.relaysRefusals {
				continue
			}
			if strings.Contains(all, s) {
				t.Errorf("a secret (%s) was served or logged", s)
			}
		}
	})
	return r
}

// newMemStore2 is the session store the router reads: the rig's states
// store, which holds the two test sessions.
func newMemStore2(s *memStore) *memStore { return s }

func (r *oauthRig) do(method, path, body, session string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: session})
	r.h.ServeHTTP(rec, req)
	r.bodies = append(r.bodies, rec.Body.String())
	return rec
}

func (r *oauthRig) path(p string) string {
	// A server of another tier is reached through that tier's routes: the
	// project's path becomes the organization's or the installation's.
	switch r.tier {
	case MCPTierOrganization:
		p = strings.Replace(p, ProjectMCPServerPath, OrganizationMCPServerPath, 1)
	case MCPTierInstall:
		p = strings.Replace(p, ProjectMCPServerPath, AdminMCPServerPath, 1)
	}
	return strings.NewReplacer("{"+ProjectIDParam+"}", r.proj, "{"+OrganizationIDParam+"}", uuidString(r.org), "{serverID}", uuidString(r.srv)).Replace(p)
}

func (r *oauthRig) connect(body string) *httptest.ResponseRecorder {
	return r.do(http.MethodPost, r.path(ProjectMCPServerConnectPath), body, testSessionID)
}

// authorizeURL connects and returns the url the browser would be sent to.
func (r *oauthRig) authorizeURL(body string) string {
	r.t.Helper()
	rec := r.connect(body)
	if rec.Code != 200 {
		r.t.Fatalf("connect %d %s", rec.Code, rec.Body)
	}
	var out struct {
		AuthorizeURL string `json:"authorize_url"`
		ExpiresIn    int    `json:"expires_in"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.ExpiresIn != 600 {
		r.t.Fatalf("connect body %s", rec.Body)
	}
	return out.AuthorizeURL
}

// browse is the browser at the authorization server: it returns the path and
// query of the callback it is sent to.
func (r *oauthRig) browse(authURL string) string {
	r.t.Helper()
	hc := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := hc.Get(authURL)
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || resp.StatusCode != http.StatusFound {
		r.t.Fatalf("authorize answered %d", resp.StatusCode)
	}
	return MCPOAuthCallbackPath + "?" + loc.RawQuery
}

func (r *oauthRig) callback(path, session string) *url.URL {
	r.t.Helper()
	rec := r.do(http.MethodGet, path, "", session)
	if rec.Code != http.StatusFound {
		r.t.Fatalf("callback %d %s", rec.Code, rec.Body)
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		r.t.Fatal(err)
	}
	return loc
}

// signIn runs connect, the browser and the callback, and returns the redirect.
func (r *oauthRig) signIn(body string) *url.URL {
	return r.callback(r.browse(r.authorizeURL(body)), testSessionID)
}

func TestMCPOAuthConnectEndToEnd(t *testing.T) {
	r := newOAuthRig(t, "oauth")
	loc := r.signIn(`{}`)
	q := loc.Query()
	if loc.Path != "/projects" || q.Get("edit") != r.proj || q.Get("tab") != "mcp" || q.Get("mcp_server") != "fake" || q.Get("mcp_result") != "connected" || q.Get("mcp_error") != "" {
		t.Fatalf("redirect %s", loc)
	}
	if len(r.host.asked) != 1 {
		t.Fatal("the browser never reached the authorization server")
	}
	a := r.host.asked[0]
	if a.Get("scope") != "mcp:read" || a.Get("resource") != r.host.URL+"/mcp" || a.Get("code_challenge_method") != "S256" || a.Get("redirect_uri") != oauthCallback {
		t.Fatalf("authorize query %v", a)
	}
	if st, detail := r.db.status(r.srv); st != MCPStatusConnected || detail != "" {
		t.Fatalf("status %q %q", st, detail)
	}
	row, _ := r.db.GetProjectMCPOAuth(context.Background(), r.srv)
	if row.AccessCiphertext == nil || row.RefreshCiphertext == nil || row.ConnectedBy.String != testSub || row.RegistrationKind.String != "dynamic" {
		t.Fatalf("row %+v", row)
	}
	for _, ct := range [][]byte{row.AccessCiphertext, row.RefreshCiphertext} {
		if strings.Contains(string(ct), fakeAccessPrefix) || strings.Contains(string(ct), "rt-fake-") {
			t.Fatal("a token is stored in the clear")
		}
	}
	tok, err := r.api.AccessToken(context.Background(), uuidString(r.srv))
	if err != nil || !strings.HasPrefix(tok, fakeAccessPrefix) {
		t.Fatalf("access token %q %v", tok, err)
	}
}

func TestMCPOAuthScopeDefaults(t *testing.T) {
	r := newOAuthRig(t, "oauth")
	r.signIn(`{"allow_write":true}`)
	if got := r.host.asked[0].Get("scope"); got != "mcp:read mcp:write" {
		t.Fatalf("allow_write scope %q", got)
	}
	r.signIn(`{"scope":"custom:one"}`)
	if got := r.host.asked[1].Get("scope"); got != "custom:one" {
		t.Fatalf("override scope %q", got)
	}
	if rec := r.connect(`{"scope":"bad\"quote"}`); rec.Code != 422 {
		t.Fatalf("bad scope %d", rec.Code)
	}
	// Reconnect reuses the registered client and registers nothing new.
	if r.host.regs != 1 {
		t.Fatalf("%d registrations for three connects", r.host.regs)
	}
}

func TestMCPOAuthStateIsSingleUseAndBound(t *testing.T) {
	r := newOAuthRig(t, "oauth")
	// The record lives ten minutes and holds no "sub", so it is no session.
	authURL := r.authorizeURL(`{}`)
	for id, d := range r.states.data {
		if d["kind"] == mcpOAuthKind {
			if r.states.ttl[id] != 10*time.Minute || d[sessionSub] != "" {
				t.Fatalf("record ttl %v data %v", r.states.ttl[id], d)
			}
		}
	}
	cb := r.browse(authURL)
	// Another signed-in user cannot finish it, and that burns it.
	if q := r.callback(cb, oauthOtherSession).Query(); q.Get("mcp_result") != "error" || q.Get("mcp_error") != "user" || q.Get("mcp_server") != "" {
		t.Fatalf("wrong user: %v", q)
	}
	if q := r.callback(cb, testSessionID).Query(); q.Get("mcp_error") != "expired" || q.Get("edit") != "" {
		t.Fatalf("after a wrong user's attempt: %v", q)
	}
	if st, _ := r.db.status(r.srv); st == MCPStatusConnected {
		t.Fatal("connected through a burned state")
	}
	// A replay of a finished sign-in is refused.
	cb = r.browse(r.authorizeURL(`{}`))
	if q := r.callback(cb, testSessionID).Query(); q.Get("mcp_result") != "connected" {
		t.Fatalf("%v", q)
	}
	if q := r.callback(cb, testSessionID).Query(); q.Get("mcp_error") != "expired" {
		t.Fatalf("replay: %v", q)
	}
	// A state that is somebody's session id is not a sign-in, and is not
	// consumed by being presented as one.
	if q := r.callback(MCPOAuthCallbackPath+"?code=x&state="+testSessionID, testSessionID).Query(); q.Get("mcp_error") != "expired" {
		t.Fatalf("session id as state: %v", q)
	}
	if !r.states.has(testSessionID) {
		t.Fatal("presenting a session id as a state logged the user out")
	}
	// A state nobody issued, and none at all.
	for _, p := range []string{MCPOAuthCallbackPath + "?code=x&state=nope", MCPOAuthCallbackPath + "?code=x"} {
		if q := r.callback(p, testSessionID).Query(); q.Get("mcp_error") != "expired" || q.Get("mcp_result") != "error" {
			t.Fatalf("%s: %v", p, q)
		}
	}
}

func TestMCPOAuthCallbackFailures(t *testing.T) {
	r := newOAuthRig(t, "oauth")
	// The user refuses: the authorization server's own text is not echoed.
	cb := r.browse(r.authorizeURL(`{}`))
	state := mustQuery(t, cb).Get("state")
	loc := r.callback(MCPOAuthCallbackPath+"?error=access_denied&error_description=LEAK&state="+url.QueryEscape(state), testSessionID)
	if loc.Query().Get("mcp_error") != "denied" || strings.Contains(loc.String(), "LEAK") {
		t.Fatalf("%s", loc)
	}
	cb = r.browse(r.authorizeURL(`{}`))
	state = mustQuery(t, cb).Get("state")
	if q := r.callback(MCPOAuthCallbackPath+"?error=server_error&state="+url.QueryEscape(state), testSessionID).Query(); q.Get("mcp_error") != "failed" {
		t.Fatalf("%v", q)
	}
	// A code the authorization server refuses.
	cb = r.browse(r.authorizeURL(`{}`))
	state = mustQuery(t, cb).Get("state")
	if q := r.callback(MCPOAuthCallbackPath+"?code=forged&state="+url.QueryEscape(state), testSessionID).Query(); q.Get("mcp_error") != "exchange" {
		t.Fatalf("%v", q)
	}
	// The server removed mid sign-in.
	cb = r.browse(r.authorizeURL(`{}`))
	r.db.memMCPStore.rows = nil
	if q := r.callback(cb, testSessionID).Query(); q.Get("mcp_error") != "server" {
		t.Fatalf("%v", q)
	}
	// A store failure while saving the tokens is not a connection.
	r2 := newOAuthRig(t, "oauth")
	cb = r2.browse(r2.authorizeURL(`{}`))
	r2.db.failUpsert = true
	if q := r2.callback(cb, testSessionID).Query(); q.Get("mcp_error") != "exchange" {
		t.Fatalf("%v", q)
	}
	if st, _ := r2.db.status(r2.srv); st == MCPStatusConnected {
		t.Fatal("connected although the tokens were not stored")
	}
}

func mustQuery(t *testing.T, pathAndQuery string) url.Values {
	t.Helper()
	u, err := url.Parse(pathAndQuery)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query()
}

func TestMCPOAuthManualClient(t *testing.T) {
	r := newOAuthRig(t, "oauth")
	r.host.dynamic = false
	rec := r.connect(`{}`)
	var prob struct {
		Code   string `json:"code"`
		Status int    `json:"status"`
	}
	json.Unmarshal(rec.Body.Bytes(), &prob)
	if rec.Code != 409 || prob.Code != "needs_manual_client" || prob.Status != 409 {
		t.Fatalf("no registration: %d %s", rec.Code, rec.Body)
	}
	r.host.registry["manual-id"] = true
	patch := func(body, session string) *httptest.ResponseRecorder {
		return r.do(http.MethodPatch, r.path(ProjectMCPServerOAuthClientPath), body, session)
	}
	for _, bad := range []string{`{"client_id":""}`, `{"client_id":" x"}`, `{"client_id":"` + strings.Repeat("a", 513) + `"}`} {
		if rec := patch(bad, testSessionID); rec.Code != 422 {
			t.Fatalf("%s: %d", bad, rec.Code)
		}
	}
	rec = patch(`{"client_id":"manual-id","client_secret":"`+oauthManualSecret+`"}`, testSessionID)
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var out struct {
		Server ProjectMCPServer `json:"server"`
	}
	json.Unmarshal(rec.Body.Bytes(), &out)
	if !out.Server.ClientSecretSet || out.Server.OAuthConnected || strings.Contains(rec.Body.String(), oauthManualSecret) {
		t.Fatalf("response %s", rec.Body)
	}
	row, _ := r.db.GetProjectMCPOAuth(context.Background(), r.srv)
	if row.RegistrationKind.String != "manual" || strings.Contains(string(row.ClientSecretCiphertext), oauthManualSecret) || row.ClientSecretCiphertext == nil {
		t.Fatalf("row %+v", row)
	}
	loc := r.signIn(`{}`)
	if loc.Query().Get("mcp_result") != "connected" {
		t.Fatalf("%s", loc)
	}
	if r.host.regs != 0 || r.host.asked[0].Get("client_id") != "manual-id" {
		t.Fatalf("the manual client was not used: regs=%d %v", r.host.regs, r.host.asked)
	}
	// Setting a client again drops the tokens issued to the old one.
	if rec := patch(`{"client_id":"manual-id"}`, testSessionID); rec.Code != 200 {
		t.Fatalf("%d", rec.Code)
	}
	if tok, err := r.api.AccessToken(context.Background(), uuidString(r.srv)); !errors.Is(err, mcpauth.ErrNeedsAuth) {
		t.Fatalf("a token survived a new client: %q %v", tok, err)
	}
}

func TestMCPOAuthDisconnect(t *testing.T) {
	r := newOAuthRig(t, "oauth")
	r.signIn(`{}`)
	row, _ := r.db.GetProjectMCPOAuth(context.Background(), r.srv)
	rec := r.do(http.MethodPost, r.path(ProjectMCPServerDisconnectPath), "", testSessionID)
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var out struct {
		Server ProjectMCPServer `json:"server"`
	}
	json.Unmarshal(rec.Body.Bytes(), &out)
	if out.Server.Status != MCPStatusNeedsAuth || out.Server.StatusDetail != MCPDetailNotConnected.Text() || out.Server.OAuthConnected {
		t.Fatalf("%+v", out.Server)
	}
	if len(r.host.revoked) != 2 {
		t.Fatalf("revoked %v", r.host.revoked)
	}
	after, _ := r.db.GetProjectMCPOAuth(context.Background(), r.srv)
	if after.AccessCiphertext != nil || after.RefreshCiphertext != nil || after.ClientID != row.ClientID || !after.ClientID.Valid {
		t.Fatalf("after %+v", after)
	}
	// Connect works again with the kept client.
	if r.signIn(`{}`).Query().Get("mcp_result") != "connected" || r.host.regs != 1 {
		t.Fatal("reconnect after disconnect")
	}
	// The registry's delete hook revokes too.
	r.host.revoked = nil
	r.api.Revoke(context.Background(), r.pid, r.srv)
	if len(r.host.revoked) != 2 {
		t.Fatalf("hook revoked %v", r.host.revoked)
	}
}

func TestMCPOAuthPermissionsAndKinds(t *testing.T) {
	r := newOAuthRig(t, "oauth")
	r.authz.set(grantsIn(r.proj, mcpRead, mcpDelete))
	if rec := r.connect(`{}`); rec.Code != 403 {
		t.Fatalf("connect without Patch: %d", rec.Code)
	}
	if rec := r.do(http.MethodPatch, r.path(ProjectMCPServerOAuthClientPath), `{"client_id":"x"}`, testSessionID); rec.Code != 403 {
		t.Fatalf("oauth-client without Patch: %d", rec.Code)
	}
	r.authz.set(grantsIn(r.proj, mcpRead, mcpPatch))
	if rec := r.do(http.MethodPost, r.path(ProjectMCPServerDisconnectPath), "", testSessionID); rec.Code != 403 {
		t.Fatalf("disconnect without Delete: %d", rec.Code)
	}
	r.authz.set(grantsIn(r.proj, mcpPatch, mcpDelete))
	if rec := r.connect(`{}`); rec.Code != 200 {
		t.Fatalf("%d", rec.Code)
	}
	// A header server is not connected with a sign-in.
	h := newOAuthRig(t, "header")
	if rec := h.connect(`{}`); rec.Code != 422 {
		t.Fatalf("header server: %d", rec.Code)
	}
	if rec := h.do(http.MethodPatch, h.path(ProjectMCPServerOAuthClientPath), `{"client_id":"x"}`, testSessionID); rec.Code != 422 {
		t.Fatalf("header server client: %d", rec.Code)
	}
	// A server of another project is not found.
	r.srv, _ = newUUID()
	if rec := r.connect(`{}`); rec.Code != 404 {
		t.Fatalf("unknown server: %d", rec.Code)
	}
}

func TestMCPOAuthOffWithoutCallbackOrStates(t *testing.T) {
	r := newOAuthRig(t, "oauth")
	r.api.callbackURL = ""
	if rec := r.connect(`{}`); rec.Code != 503 {
		t.Fatalf("no callback url: %d", rec.Code)
	}
	cb := MCPOAuthCallbackPath + "?code=x&state=y"
	if q := r.callback(cb, testSessionID).Query(); q.Get("mcp_result") != "error" {
		t.Fatalf("%v", q)
	}
	r.api.callbackURL = oauthCallback
	r.api.states = nil
	if rec := r.connect(`{}`); rec.Code != 503 {
		t.Fatalf("no state store: %d", rec.Code)
	}
}

func TestMCPOAuthSealedStoreBindsServerAndColumn(t *testing.T) {
	r := newOAuthRig(t, "oauth")
	r.signIn(`{}`)
	ctx := context.Background()
	st := r.api.store
	if _, err := st.Load(ctx, uuidString(r.srv)); err != nil {
		t.Fatal(err)
	}
	row, _ := r.db.GetProjectMCPOAuth(ctx, r.srv)
	// Moved to another server's row: does not open.
	other, _ := newUUID()
	moved := row
	moved.ServerID = other
	r.db.rows[other] = moved
	if _, err := st.Load(ctx, uuidString(other)); err == nil || strings.Contains(err.Error(), fakeAccessPrefix) {
		t.Fatalf("a ciphertext opened under another server: %v", err)
	}
	// One column's ciphertext in another column: does not open.
	swapped := row
	swapped.AccessCiphertext, swapped.RefreshCiphertext = row.RefreshCiphertext, row.AccessCiphertext
	r.db.rows[r.srv] = swapped
	if _, err := st.Load(ctx, uuidString(r.srv)); err == nil {
		t.Fatal("columns were interchangeable")
	}
	// Damage is an error, never a half-read state.
	bad := row
	bad.Metadata = []byte("{")
	r.db.rows[r.srv] = bad
	if _, err := st.Load(ctx, uuidString(r.srv)); err == nil {
		t.Fatal("damaged metadata accepted")
	}
}

func TestMCPDefaultScope(t *testing.T) {
	off := []string{"mcp:read", "mcp:write", "admin:Write", "profile"}
	for _, c := range []struct {
		allow    bool
		override string
		want     string
	}{
		{false, "", "mcp:read profile"}, {true, "", "mcp:read mcp:write admin:Write profile"},
		{false, "x y", "x y"}, {true, "x y", "x y"},
	} {
		if got := mcpDefaultScope(off, c.allow, c.override); got != c.want {
			t.Errorf("%v %q: %q want %q", c.allow, c.override, got, c.want)
		}
	}
	if got := mcpDefaultScope(nil, false, ""); got != "" {
		t.Errorf("no scopes offered: %q", got)
	}
}

// The sign-in's user may have lost the permission since it started.
func TestMCPOAuthCallbackRechecksThePermission(t *testing.T) {
	r := newOAuthRig(t, "oauth")
	cb := r.browse(r.authorizeURL(`{}`))
	r.authz.set(grantsIn(r.proj, mcpRead, mcpDelete)) // Patch gone
	q := r.callback(cb, testSessionID).Query()
	if q.Get("mcp_result") != "error" || q.Get("mcp_error") != "denied" || q.Get("mcp_server") != "fake" {
		t.Fatalf("%v", q)
	}
	if st, _ := r.db.status(r.srv); st == MCPStatusConnected {
		t.Fatal("connected by a user without the permission")
	}
	if row, err := r.db.GetProjectMCPOAuth(context.Background(), r.srv); err == nil && row.AccessCiphertext != nil {
		t.Fatal("tokens stored for a user without the permission")
	}
	// No authorizer at all fails closed.
	r2 := newOAuthRig(t, "oauth")
	cb = r2.browse(r2.authorizeURL(`{}`))
	r2.api.authz = nil
	if q := r2.callback(cb, testSessionID).Query(); q.Get("mcp_error") != "denied" {
		t.Fatalf("no authorizer: %v", q)
	}
}

// countingLocker records the locks taken.
type countingLocker struct {
	MCPOAuthLocker
	mu sync.Mutex
	n  int
}

func (c *countingLocker) Lock(ctx context.Context, srv pgtype.UUID) (func(), error) {
	c.mu.Lock()
	c.n++
	c.mu.Unlock()
	return c.MCPOAuthLocker.Lock(ctx, srv)
}

func (c *countingLocker) count() int { c.mu.Lock(); defer c.mu.Unlock(); return c.n }

// Connect, Disconnect, SetClient and the registry's revoke each hold the lock.
func TestMCPOAuthWritersTakeTheServerLock(t *testing.T) {
	r := newOAuthRig(t, "oauth")
	cl := &countingLocker{MCPOAuthLocker: r.locker}
	r.api.store.locker = cl
	for name, run := range map[string]func(){
		"connect":    func() { r.connect(`{}`) },
		"disconnect": func() { r.do(http.MethodPost, r.path(ProjectMCPServerDisconnectPath), "", testSessionID) },
		"set client": func() {
			r.do(http.MethodPatch, r.path(ProjectMCPServerOAuthClientPath), `{"client_id":"c"}`, testSessionID)
		},
		"revoke hook": func() { r.api.Revoke(context.Background(), r.pid, r.srv) },
	} {
		before := cl.count()
		run()
		if cl.count() <= before {
			t.Errorf("%s took no lock", name)
		}
	}
}

// A refresh in flight (it holds the lock and writes tokens) cannot have its
// tokens survive a disconnect: the disconnect waits, then drops them.
func TestMCPOAuthDisconnectWaitsForARefreshAndDropsItsTokens(t *testing.T) {
	r := newOAuthRig(t, "oauth")
	r.signIn(`{}`)
	ctx := context.Background()
	unlock, err := r.locker.Lock(ctx, r.srv)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		r.do(http.MethodPost, r.path(ProjectMCPServerDisconnectPath), "", testSessionID)
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("disconnect ran while a refresh held the lock")
	case <-time.After(150 * time.Millisecond):
	}
	// The refresh's own write, then it lets go.
	st, _ := r.api.store.Load(ctx, uuidString(r.srv))
	st.AccessToken, st.RefreshToken = "refreshed-a", "refreshed-r"
	if err := r.api.store.Save(ctx, uuidString(r.srv), st); err != nil {
		t.Fatal(err)
	}
	unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("disconnect never finished")
	}
	row, _ := r.db.GetProjectMCPOAuth(ctx, r.srv)
	if row.AccessCiphertext != nil || row.RefreshCiphertext != nil {
		t.Fatal("a refresh's tokens survived the disconnect")
	}
}

// A new client revokes the tokens of the old one before dropping them.
func TestMCPOAuthSetClientRevokesTheOldTokens(t *testing.T) {
	r := newOAuthRig(t, "oauth")
	r.signIn(`{}`)
	rec := r.do(http.MethodPatch, r.path(ProjectMCPServerOAuthClientPath), `{"client_id":"c2"}`, testSessionID)
	if rec.Code != 200 || len(r.host.revoked) != 2 {
		t.Fatalf("%d, revoked %v", rec.Code, r.host.revoked)
	}
	row, _ := r.db.GetProjectMCPOAuth(context.Background(), r.srv)
	if row.AccessCiphertext != nil || row.ClientID.String != "c2" {
		t.Fatalf("row %+v", row)
	}
}

// The default transport refuses an address the lookup answers with after the
// url was checked (DNS rebinding): the name is resolved once more by the
// dialer's own lookup, checked, and the checked address is the one dialled.
func TestMCPOAuthTransportRefusesARebindingAnswer(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	var calls atomic.Int32
	lookup := func(_ context.Context, host string) ([]netip.Addr, error) {
		if calls.Add(1) <= 2 { // the url is checked twice before the request is made
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil // what the url check saw
		}
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil // what the dial would get
	}
	a, err := NewMCPOAuthAPI(MCPOAuthConfig{Log: zap.NewNop(), LookupHost: lookup})
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.client.Discover(context.Background(), "https://as.example.com:"+port+"/mcp")
	if !errors.Is(err, mcpclient.ErrForbiddenAddr) {
		t.Fatalf("err = %v, want ErrForbiddenAddr", err)
	}
	if hits.Load() != 0 {
		t.Fatal("the loopback server was reached")
	}
	if calls.Load() != 3 {
		t.Fatalf("%d lookups: two url checks and one resolution by the dialer", calls.Load())
	}
}

// Failures that say nothing about the grant write no status and do not tell
// the user to connect again; a dead grant does.
func TestMCPOAuthUnrelatedFailuresAreNotNeedsAuth(t *testing.T) {
	for name, break_ := range map[string]func(o *oauthRig){
		"database down":    func(o *oauthRig) { o.db.failGet = true },
		"lock unavailable": func(o *oauthRig) { o.api.store.locker = nil; o.expire() },
		"does not open": func(o *oauthRig) {
			row := o.db.rows[o.srv]
			row.AccessCiphertext = []byte("not a ciphertext")
			o.db.rows[o.srv] = row
		},
	} {
		t.Run(name, func(t *testing.T) {
			o, _, q, s := proxyOAuthRig(t)
			break_(o)
			s.send(mcpCallMsg("c1", "fake", "echo", `{}`))
			c := s.waitMCPCall(t, "c1")
			if c.GetError() == "" {
				t.Fatalf("call %+v", c)
			}
			if !strings.Contains(o.logs.String(), "token unavailable") {
				t.Fatal("the failure was not logged")
			}
			if strings.Contains(c.GetError(), "connected again") {
				t.Fatalf("told the user to connect again: %s", c.GetError())
			}
			q.mu.Lock()
			defer q.mu.Unlock()
			if len(q.sets) != 0 {
				t.Fatalf("a status was written: %+v", q.sets)
			}
		})
	}
}

// A refusal from the authorization server's registration endpoint reaches the
// caller as the server's own error_description, plain text, capped, and the log
// carries status and code (IMM-2707).
func TestMCPOAuthConnectRelaysRegistrationRefusal(t *testing.T) {
	r := newOAuthRig(t, "oauth")
	const desc = "Redirect URI is not supported. Request it at https://app.example.com/settings/integrations."
	r.host.regRefuse = `{"error":"invalid_redirect_uri","error_description":"` + desc + `"}`
	rec := r.connect(`{}`)
	var prob struct {
		Status     int    `json:"status"`
		Detail     string `json:"detail"`
		Code       string `json:"code"`
		OAuthError string `json:"oauth_error"`
	}
	json.Unmarshal(rec.Body.Bytes(), &prob)
	if rec.Code != 502 || prob.Detail != desc || prob.Code != "oauth_refused" || prob.OAuthError != "invalid_redirect_uri" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	logged := r.logs.String()
	for _, want := range []string{`"oauth_status":400`, `"oauth_error":"invalid_redirect_uri"`, "Redirect URI is not supported"} {
		if !strings.Contains(logged, want) {
			t.Errorf("log lacks %s: %s", want, logged)
		}
	}

	// A long description is cut to 300 characters, ending in an ellipsis.
	r.host.regRefuse = `{"error":"invalid_client_metadata","error_description":"` + strings.Repeat("x", 450) + `"}`
	rec = r.connect(`{}`)
	json.Unmarshal(rec.Body.Bytes(), &prob)
	if rec.Code != 502 || len([]rune(prob.Detail)) != 300 || !strings.HasSuffix(prob.Detail, "...") {
		t.Fatalf("%d detail of %d chars", rec.Code, len([]rune(prob.Detail)))
	}

	// No description, or not JSON: the fixed text, with no code to branch on.
	for _, body := range []string{`{"error":"invalid_redirect_uri"}`, `<html>nope</html>`} {
		r.host.regRefuse = body
		rec = r.connect(`{}`)
		prob.Code = ""
		json.Unmarshal(rec.Body.Bytes(), &prob)
		if rec.Code != 502 || prob.Code != "" || !strings.Contains(rec.Body.String(), "could not be set up") {
			t.Fatalf("%q: %d %s", body, rec.Code, rec.Body)
		}
	}
}

func TestTruncateChars(t *testing.T) {
	if got := truncateChars("short", 300); got != "short" {
		t.Fatal(got)
	}
	if got := truncateChars(strings.Repeat("é", 10), 8); got != "ééééé..." {
		t.Fatal(got)
	}
	if got := truncateChars(strings.Repeat("a", 300), 300); len(got) != 300 || strings.HasSuffix(got, "...") {
		t.Fatal("a string of exactly n characters was cut")
	}
}
