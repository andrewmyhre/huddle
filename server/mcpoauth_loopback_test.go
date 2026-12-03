package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// Paste-back sign-in with a loopback redirect (IMM-2708) over the same fake
// authorization server as mcpoauth_test.go. The fake redirects the browser to
// the redirect_uri it was given, so for a loopback server the "browser" ends
// up at http://127.0.0.1:33418/callback?code=...&state=..., which is exactly
// the address a person pastes back.

// loopbackRig is an OAuth rig whose one server signs in with the loopback redirect.
func newLoopbackRig(t *testing.T) *oauthRig {
	t.Helper()
	r := newOAuthRig(t, "oauth")
	r.setCallback(MCPCallbackLoopback)
	return r
}

func (r *oauthRig) setCallback(v string) {
	r.db.memMCPStore.mu.Lock()
	defer r.db.memMCPStore.mu.Unlock()
	for i := range r.db.memMCPStore.rows {
		r.db.memMCPStore.rows[i].OauthCallback = v
	}
}

// pasted connects and sends the "browser" to the authorization server; it
// returns the address the browser would show, which a person copies.
func (r *oauthRig) pasted() string {
	r.t.Helper()
	hc := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := hc.Get(r.authorizeURL(`{}`))
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		r.t.Fatalf("authorize answered %d", resp.StatusCode)
	}
	return resp.Header.Get("Location")
}

func (r *oauthRig) complete(pasted, session string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]string{"url": pasted})
	return r.do(http.MethodPost, r.path(ProjectMCPServerOAuthCompletePath), string(body), session)
}

func problemCode(t *testing.T, rec *httptest.ResponseRecorder) (string, string) {
	t.Helper()
	var p struct {
		Code   string `json:"code"`
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("not a problem body: %s", rec.Body)
	}
	return p.Code, p.Detail
}

func (r *oauthRig) pending() int {
	r.states.mu.Lock()
	defer r.states.mu.Unlock()
	n := 0
	for _, d := range r.states.data {
		if d["kind"] == mcpOAuthKind {
			n++
		}
	}
	return n
}

func (r *oauthRig) connected() bool {
	st, _ := r.db.status(r.srv)
	return st == MCPStatusConnected
}

// TestMCPLoopbackRegistersAndAuthorizesWithTheLoopbackRedirect: the fixed
// redirect URI is what the client is registered with, what the authorization
// request carries and what the exchange presents; PKCE S256 and the resource
// indicator are as for the web flow, and the record is a loopback one.
func TestMCPLoopbackRegistersAndAuthorizesWithTheLoopbackRedirect(t *testing.T) {
	r := newLoopbackRig(t)
	pasted := r.pasted()
	if MCPLoopbackRedirectURI != "http://127.0.0.1:33418/callback" {
		t.Fatalf("the loopback redirect is %s", MCPLoopbackRedirectURI)
	}
	if len(r.host.regRedirects) != 1 || len(r.host.regRedirects[0]) != 1 || r.host.regRedirects[0][0] != MCPLoopbackRedirectURI {
		t.Fatalf("registered with %v", r.host.regRedirects)
	}
	a := r.host.asked[0]
	if a.Get("redirect_uri") != MCPLoopbackRedirectURI || a.Get("code_challenge_method") != "S256" || a.Get("resource") != r.host.URL+"/mcp" || a.Get("state") == "" {
		t.Fatalf("authorize query %v", a)
	}
	if !strings.HasPrefix(pasted, MCPLoopbackRedirectURI+"?code=") {
		t.Fatalf("the browser was sent to %q", pasted)
	}
	for id, d := range r.states.data {
		if d["kind"] == mcpOAuthKind && (d["callback"] != MCPCallbackLoopback || r.states.ttl[id] != 10*time.Minute) {
			t.Fatalf("record %v ttl %v", d, r.states.ttl[id])
		}
	}
	// A web server in the same rig still uses the deployment's callback.
	w := newOAuthRig(t, "oauth")
	w.authorizeURL(`{}`)
	if got := w.host.regRedirects[0][0]; got != oauthCallback {
		t.Fatalf("a web server registered with %s", got)
	}
}

// TestMCPLoopbackNeedsNoDeploymentCallback: the loopback address is a constant,
// so a deployment with no callback address (503 for web servers) can still
// sign a loopback server in.
func TestMCPLoopbackNeedsNoDeploymentCallback(t *testing.T) {
	r := newLoopbackRig(t)
	r.api.callbackURL = ""
	if rec := r.connect(`{}`); rec.Code != http.StatusOK {
		t.Fatalf("connect without a deployment callback = %d: %s", rec.Code, rec.Body)
	}
	r.setCallback(MCPCallbackWeb)
	if rec := r.connect(`{}`); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("a web server without a callback = %d, want 503", rec.Code)
	}
}

func TestMCPLoopbackCompleteEndToEnd(t *testing.T) {
	r := newLoopbackRig(t)
	rec := r.complete(r.pasted(), testSessionID)
	if rec.Code != http.StatusOK {
		t.Fatalf("complete = %d: %s", rec.Code, rec.Body)
	}
	var out struct {
		Server ProjectMCPServer `json:"server"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Server.Status != MCPStatusConnected || !out.Server.OAuthConnected || out.Server.OAuthCallback != MCPCallbackLoopback {
		t.Fatalf("answer %s (%v)", rec.Body, err)
	}
	row, _ := r.db.GetProjectMCPOAuth(context.Background(), r.srv)
	if row.AccessCiphertext == nil || row.RefreshCiphertext == nil || row.ConnectedBy.String != testSub {
		t.Fatalf("row %+v", row)
	}
	if tok, err := r.api.AccessToken(context.Background(), uuidString(r.srv)); err != nil || !strings.HasPrefix(tok, fakeAccessPrefix) {
		t.Fatalf("access token %q %v", tok, err)
	}
	if r.pending() != 0 {
		t.Fatal("the pending sign-in survived")
	}
}

// TestMCPLoopbackAcceptsTheFormsABrowserShows: the full address, with localhost
// for the host, without the scheme, and the bare query with or without "?".
func TestMCPLoopbackAcceptsTheFormsABrowserShows(t *testing.T) {
	forms := map[string]func(string) string{
		"full":      func(p string) string { return p },
		"localhost": func(p string) string { return strings.Replace(p, "127.0.0.1", "localhost", 1) },
		"noscheme":  func(p string) string { return strings.TrimPrefix(p, "http://") },
		"query":     func(p string) string { return p[strings.Index(p, "?"):] },
		"bare":      func(p string) string { return p[strings.Index(p, "?")+1:] },
		"spaces":    func(p string) string { return "  " + p + "\n" },
		"fragment":  func(p string) string { return p + "#_=_" },
		"upper":     func(p string) string { return strings.Replace(p, "127.0.0.1", "LocalHost", 1) },
	}
	for name, f := range forms {
		t.Run(name, func(t *testing.T) {
			r := newLoopbackRig(t)
			if rec := r.complete(f(r.pasted()), testSessionID); rec.Code != http.StatusOK || !r.connected() {
				t.Fatalf("%s = %d: %s", name, rec.Code, rec.Body)
			}
		})
	}
}

// TestMCPLoopbackRefusesAddressesThatAreNotTheRedirect: the host, port and path
// guards. Each is refused with 422 BEFORE the state is looked at, so the
// pending sign-in is untouched and the right address still finishes it.
func TestMCPLoopbackRefusesAddressesThatAreNotTheRedirect(t *testing.T) {
	r := newLoopbackRig(t)
	pasted := r.pasted()
	q := pasted[strings.Index(pasted, "?"):]
	bad := map[string]string{
		"host":           "http://evil.example:33418/callback" + q,
		"host suffix":    "http://127.0.0.1.evil.example:33418/callback" + q,
		"host prefix":    "http://evil.127.0.0.1:33418/callback" + q,
		"userinfo":       "http://127.0.0.1:33418@evil.example/callback" + q,
		"userinfo 2":     "http://user@127.0.0.1:33418/callback" + q,
		"ipv6":           "http://[::1]:33418/callback" + q,
		"private":        "http://10.0.0.1:33418/callback" + q,
		"port":           "http://127.0.0.1:8080/callback" + q,
		"no port":        "http://127.0.0.1/callback" + q,
		"path":           "http://127.0.0.1:33418/other" + q,
		"path slash":     "http://127.0.0.1:33418/callback/" + q,
		"path root":      "http://127.0.0.1:33418/" + q,
		"path dots":      "http://127.0.0.1:33418/callback/../x" + q,
		"scheme":         "https://127.0.0.1:33418/callback" + q,
		"ftp":            "ftp://127.0.0.1:33418/callback" + q,
		"web callback":   oauthCallback + q,
		"another site":   "https://example.com/some/page" + q,
		"scheme-less":    "evil.example/callback" + q,
		"empty":          "",
		"spaces":         "   ",
		"no code":        "http://127.0.0.1:33418/callback?foo=bar",
		"no query":       "http://127.0.0.1:33418/callback",
		"too long":       "http://127.0.0.1:33418/callback?code=" + strings.Repeat("a", 9000),
		"not an address": "%%%",
	}
	for name, p := range bad {
		rec := r.complete(p, testSessionID)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d, want 422: %s", name, rec.Code, rec.Body)
		}
		if strings.Contains(rec.Body.String(), "evil.example") && !strings.Contains(p, "evil.example") {
			t.Errorf("%s: odd body", name)
		}
	}
	if r.pending() != 1 || r.connected() {
		t.Fatalf("a refused address touched the sign-in: pending %d connected %v", r.pending(), r.connected())
	}
	if rec := r.complete(pasted, testSessionID); rec.Code != http.StatusOK || !r.connected() {
		t.Fatalf("the right address after the refusals = %d: %s", rec.Code, rec.Body)
	}
}

// TestMCPLoopbackStateGuards: the state must be a pending loopback sign-in of
// this server and project, started by this user, unexpired and unused.
func TestMCPLoopbackStateGuards(t *testing.T) {
	t.Run("unknown and missing", func(t *testing.T) {
		r := newLoopbackRig(t)
		pasted := r.pasted()
		if rec := r.complete(MCPLoopbackRedirectURI+"?code=x&state=nope", testSessionID); rec.Code != http.StatusGone {
			t.Errorf("unknown state = %d", rec.Code)
		}
		rec := r.complete(MCPLoopbackRedirectURI+"?code=x", testSessionID)
		if c, _ := problemCode(t, rec); rec.Code != http.StatusUnprocessableEntity || c != "no_state" {
			t.Errorf("no state = %d %s", rec.Code, rec.Body)
		}
		if r.pending() != 1 {
			t.Error("a refusal burned the real sign-in")
		}
		if rec := r.complete(pasted, testSessionID); rec.Code != http.StatusOK {
			t.Errorf("the real address = %d", rec.Code)
		}
	})
	t.Run("session id is not a sign-in and is not consumed", func(t *testing.T) {
		r := newLoopbackRig(t)
		if rec := r.complete(MCPLoopbackRedirectURI+"?code=x&state="+testSessionID, testSessionID); rec.Code != http.StatusGone {
			t.Errorf("session id as state = %d", rec.Code)
		}
		if !r.states.has(testSessionID) {
			t.Fatal("presenting a session id as a state logged the user out")
		}
	})
	t.Run("single use", func(t *testing.T) {
		r := newLoopbackRig(t)
		pasted := r.pasted()
		if rec := r.complete(pasted, testSessionID); rec.Code != http.StatusOK {
			t.Fatalf("first = %d: %s", rec.Code, rec.Body)
		}
		rec := r.complete(pasted, testSessionID)
		if c, _ := problemCode(t, rec); rec.Code != http.StatusGone || c != "expired" {
			t.Errorf("replay = %d %s", rec.Code, rec.Body)
		}
	})
	t.Run("expired", func(t *testing.T) {
		r := newLoopbackRig(t)
		pasted := r.pasted()
		r.skew = 10*time.Minute + time.Second
		rec := r.complete(pasted, testSessionID)
		if c, _ := problemCode(t, rec); rec.Code != http.StatusGone || c != "expired" || r.connected() {
			t.Errorf("an expired sign-in = %d %s connected=%v", rec.Code, rec.Body, r.connected())
		}
	})
	t.Run("just inside the ten minutes", func(t *testing.T) {
		r := newLoopbackRig(t)
		pasted := r.pasted()
		r.skew = 9*time.Minute + 50*time.Second
		if rec := r.complete(pasted, testSessionID); rec.Code != http.StatusOK {
			t.Errorf("inside the window = %d: %s", rec.Code, rec.Body)
		}
	})
	t.Run("a web sign-in's state is not a loopback one", func(t *testing.T) {
		r := newLoopbackRig(t)
		pasted := r.pasted()
		// The same record, as a web flow would have made it.
		for _, d := range r.states.data {
			if d["kind"] == mcpOAuthKind {
				d["callback"] = MCPCallbackWeb
			}
		}
		if rec := r.complete(pasted, testSessionID); rec.Code != http.StatusGone || r.connected() {
			t.Errorf("a web record completed by paste = %d: %s", rec.Code, rec.Body)
		}
	})
	t.Run("another project's or server's sign-in", func(t *testing.T) {
		for _, field := range []string{"server", "project"} {
			r := newLoopbackRig(t)
			pasted := r.pasted()
			other, _ := newUUID()
			for _, d := range r.states.data {
				if d["kind"] == mcpOAuthKind {
					d[field] = uuidString(other)
				}
			}
			if rec := r.complete(pasted, testSessionID); rec.Code != http.StatusGone || r.connected() {
				t.Errorf("a record of another %s = %d: %s", field, rec.Code, rec.Body)
			}
		}
	})
	t.Run("a client replaced since the sign-in began", func(t *testing.T) {
		r := newLoopbackRig(t)
		pasted := r.pasted()
		// A new manual client replaces the registration (and its redirect URI) while the setting stays loopback.
		if rec := r.do(http.MethodPatch, r.path(ProjectMCPServerOAuthClientPath), `{"client_id":"c2"}`, testSessionID); rec.Code != 200 {
			t.Fatalf("set client = %d: %s", rec.Code, rec.Body)
		}
		rec := r.complete(pasted, testSessionID)
		if c, _ := problemCode(t, rec); rec.Code != http.StatusGone || c != "expired" || r.connected() {
			t.Errorf("complete against a replaced client = %d: %s", rec.Code, rec.Body)
		}
	})
	t.Run("a registration replaced since the sign-in began", func(t *testing.T) {
		r := newLoopbackRig(t)
		pasted := r.pasted()
		r.setCallback(MCPCallbackWeb)
		r.connect(`{}`) // re-registers with the web redirect
		if rec := r.complete(pasted, testSessionID); rec.Code != http.StatusUnprocessableEntity && rec.Code != http.StatusGone {
			t.Errorf("complete after the registration changed = %d: %s", rec.Code, rec.Body)
		}
		if r.connected() {
			t.Fatal("connected through a replaced registration")
		}
	})
}

// TestMCPLoopbackWrongUserBurnsTheSignIn: a different user holding Patch is
// refused 403 wrong_user, and the sign-in is gone for the right user too.
func TestMCPLoopbackWrongUserBurnsTheSignIn(t *testing.T) {
	r := newLoopbackRig(t)
	r.authz.setFor("100000000000000000002", grantsIn(r.proj, mcpPatch))
	pasted := r.pasted()
	rec := r.complete(pasted, oauthOtherSession)
	if c, _ := problemCode(t, rec); rec.Code != http.StatusForbidden || c != "wrong_user" {
		t.Fatalf("another user = %d: %s", rec.Code, rec.Body)
	}
	if r.connected() {
		t.Fatal("another user finished the sign-in")
	}
	if rec := r.complete(pasted, testSessionID); rec.Code != http.StatusGone {
		t.Fatalf("the owner after a wrong user's attempt = %d, want 410 (burned)", rec.Code)
	}
}

// TestMCPLoopbackProviderErrorIsShown: error and error_description in the
// pasted address come back as 422 provider_error, cleaned and bounded, and
// finish (burn) the sign-in they belong to.
func TestMCPLoopbackProviderErrorIsShown(t *testing.T) {
	r := newLoopbackRig(t)
	pasted := r.pasted()
	state := mustQuery(t, pasted).Get("state")
	e := MCPLoopbackRedirectURI + "?error=access_denied&error_description=" + url.QueryEscape("The user said no\x00\x1b[31m") + "&state=" + url.QueryEscape(state)
	rec := r.complete(e, testSessionID)
	c, detail := problemCode(t, rec)
	var oe struct {
		OAuthError string `json:"oauth_error"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &oe)
	if rec.Code != http.StatusUnprocessableEntity || c != mcpCodeOAuthRefused || oe.OAuthError != "access_denied" || !strings.Contains(detail, "The user said no") {
		t.Fatalf("provider error = %d %s", rec.Code, rec.Body)
	}
	if strings.ContainsAny(detail, "\x00\x1b") {
		t.Errorf("control characters survived: %q", detail)
	}
	if strings.Contains(detail, state) {
		t.Error("the state was echoed")
	}
	if r.pending() != 0 || r.connected() {
		t.Fatalf("pending %d connected %v after a provider error", r.pending(), r.connected())
	}
	// The same text with no state is shown as well (nothing to burn).
	rec = r.complete("?error=server_error&error_description=down", testSessionID)
	if c, d := problemCode(t, rec); rec.Code != http.StatusUnprocessableEntity || c != mcpCodeOAuthRefused || d != "down" || !strings.Contains(rec.Body.String(), `"oauth_error":"server_error"`) {
		t.Fatalf("stateless provider error = %d %s", rec.Code, rec.Body)
	}
	// A long description is bounded.
	rec = r.complete("?error=x&error_description="+strings.Repeat("a", 5000), testSessionID)
	if _, d := problemCode(t, rec); len(d) > mcpOAuthDetailMax+10 {
		t.Errorf("provider text of %d bytes was echoed", len(d))
	}
	// Another user's provider error does not burn this user's sign-in.
	r2 := newLoopbackRig(t)
	p2 := r2.pasted()
	rec = r2.complete(MCPLoopbackRedirectURI+"?error=x&state="+url.QueryEscape(mustQuery(t, p2).Get("state")), oauthOtherSession)
	if rec.Code != http.StatusForbidden && rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("odd status %d", rec.Code)
	}
}

// TestMCPLoopbackExchangeFailure: a code the provider refuses is 502 and
// shows the provider's own refusal as an OAuthError (IMM-2707): its error
// code and description, and nothing of the pasted address.
func TestMCPLoopbackExchangeFailure(t *testing.T) {
	r := newLoopbackRig(t)
	r.relaysRefusals = true
	pasted := r.pasted()
	state := mustQuery(t, pasted).Get("state")
	rec := r.complete(MCPLoopbackRedirectURI+"?code=forged&state="+url.QueryEscape(state), testSessionID)
	c, d := problemCode(t, rec)
	if rec.Code != http.StatusBadGateway || c != mcpCodeOAuthRefused || !strings.Contains(rec.Body.String(), `"oauth_error":"invalid_grant"`) || !strings.HasPrefix(d, "LEAK") {
		t.Fatalf("a refused code = %d: %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), state) || strings.Contains(r.logs.String(), "LEAK") || strings.Contains(r.logs.String(), "forged") {
		t.Fatal("the state was echoed or the provider's description was logged")
	}
	if r.connected() {
		t.Fatal("connected through a refused code")
	}
}

// TestMCPLoopbackRouteChecks: only a loopback oauth server is completed by paste.
func TestMCPLoopbackRouteChecks(t *testing.T) {
	r := newOAuthRig(t, "oauth") // web
	if rec := r.complete(MCPLoopbackRedirectURI+"?code=x&state=y", testSessionID); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a web server = %d: %s", rec.Code, rec.Body)
	}
	h := newOAuthRig(t, "header")
	if rec := h.complete(MCPLoopbackRedirectURI+"?code=x&state=y", testSessionID); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a header server = %d: %s", rec.Code, rec.Body)
	}
	l := newLoopbackRig(t)
	l.authz.set(grantsIn(l.proj, mcpRead))
	if rec := l.complete(MCPLoopbackRedirectURI+"?code=x&state=y", testSessionID); rec.Code != http.StatusForbidden {
		t.Errorf("a reader = %d, want 403", rec.Code)
	}
	if rec := l.do(http.MethodPost, l.path(ProjectMCPServerOAuthCompletePath), `{"url":"x"}`, ""); rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
		t.Errorf("no session = %d", rec.Code)
	}
}

// TestMCPWebCallbackRefusesALoopbackSignIn: a loopback sign-in's state is not
// finished by the web callback, and the web callback burns it.
func TestMCPWebCallbackRefusesALoopbackSignIn(t *testing.T) {
	r := newLoopbackRig(t)
	pasted := r.pasted()
	cb := MCPOAuthCallbackPath + pasted[strings.Index(pasted, "?"):]
	if q := r.callback(cb, testSessionID).Query(); q.Get("mcp_result") != "error" || q.Get("mcp_error") != "failed" {
		t.Fatalf("web callback for a loopback sign-in: %v", q)
	}
	if r.connected() {
		t.Fatal("the web callback finished a loopback sign-in")
	}
}

// TestMCPLoopbackNeverLogsTheAddress: no log line, and no response, carries the
// code, the state or the pasted address, on success or on any refusal.
func TestMCPLoopbackNeverLogsTheAddress(t *testing.T) {
	r := newLoopbackRig(t)
	r.relaysRefusals = true
	var secrets, answers []string
	complete := func(pasted, session string) {
		answers = append(answers, r.complete(pasted, session).Body.String())
	}
	for i := 0; i < 5; i++ {
		p := r.pasted()
		q := mustQuery(t, p)
		secrets = append(secrets, q.Get("code"), q.Get("state"))
		switch i {
		case 0:
			complete(p, testSessionID)
		case 1:
			complete(p, oauthOtherSession)
		case 2:
			r.skew = time.Hour
			complete(p, testSessionID)
			r.skew = 0
		case 3:
			complete(MCPLoopbackRedirectURI+"?code=forged&state="+url.QueryEscape(q.Get("state")), testSessionID)
		case 4:
			complete("http://evil.example/callback"+p[strings.Index(p, "?"):], testSessionID)
			complete(p, testSessionID)
		}
	}
	// The logs hold neither secret; the answers to complete hold neither
	// either (the connect answers do carry the state, in the authorize url,
	// which is the person's own).
	all := strings.Join(answers, "\n") + r.logs.String()
	for _, s := range secrets {
		if s == "" || strings.Contains(all, s) {
			t.Errorf("%q was logged or served by a complete", s)
		}
	}
	if strings.Contains(all, "33418/callback?") || strings.Contains(all, "evil.example") {
		t.Error("a pasted address was logged or served")
	}
}

// TestParsePastedCallback pins the parser's tolerance and limits directly.
func TestParsePastedCallback(t *testing.T) {
	got, err := parsePastedCallback("http://127.0.0.1:33418/callback?code=C&state=S")
	if err != nil || got.code != "C" || got.state != "S" {
		t.Fatalf("%+v %v", got, err)
	}
	got, err = parsePastedCallback("?error=access_denied&error_description=No&state=S")
	if err != nil || got.errCode != "access_denied" || got.errDescription != "No" || got.state != "S" {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := parsePastedCallback("http://127.0.0.1:33418/callback?code=a%zz"); err == nil {
		t.Fatal("a malformed query was accepted")
	}
}

// TestMCPLoopbackStoreFailureIsNotAConnection: tokens that could not be stored
// are a 502 with fixed text, no connection, and the logged error carries
// neither the code nor the state.
func TestMCPLoopbackStoreFailureIsNotAConnection(t *testing.T) {
	r := newLoopbackRig(t)
	pasted := r.pasted()
	r.db.failUpsert = true
	rec := r.complete(pasted, testSessionID)
	if c, _ := problemCode(t, rec); rec.Code != http.StatusBadGateway || c != "exchange" || r.connected() {
		t.Fatalf("a failed store = %d: %s connected=%v", rec.Code, rec.Body, r.connected())
	}
	q := mustQuery(t, pasted)
	logs := r.logs.String()
	if !strings.Contains(logs, "MCP loopback sign-in failed") {
		t.Fatalf("the failure was not logged: %s", logs)
	}
	if strings.Contains(logs, q.Get("code")) || strings.Contains(logs, q.Get("state")) || strings.Contains(logs, "33418") {
		t.Fatal("the failure log carries the pasted address")
	}
}

// flipRedirect rewrites the stored registration's redirect URI, as a connect
// with another oauth_callback would.
func (r *oauthRig) flipRedirect(uri string) {
	r.db.omu.Lock()
	defer r.db.omu.Unlock()
	row := r.db.rows[r.srv]
	var m map[string]any
	if err := json.Unmarshal(row.Metadata, &m); err != nil {
		r.t.Fatal(err)
	}
	m["redirect_uri"] = uri
	row.Metadata, _ = json.Marshal(m)
	r.db.rows[r.srv] = row
}

func (r *oauthRig) hasTokens() bool {
	row, err := r.db.GetProjectMCPOAuth(context.Background(), r.srv)
	return err == nil && (row.AccessCiphertext != nil || row.RefreshCiphertext != nil)
}

// TestMCPLoopbackRegistrationFlippedBetweenThePeekAndTheExchange: the
// redirect-URI check is made again under the server's lock, where the
// registration is read for the exchange. The flip happens as the lock is
// taken, after every earlier read, so only the check under the lock can see it.
func TestMCPLoopbackRegistrationFlippedBetweenThePeekAndTheExchange(t *testing.T) {
	r := newLoopbackRig(t)
	pasted := r.pasted()
	r.locker.onLock = func() { r.flipRedirect(oauthCallback) }
	rec := r.complete(pasted, testSessionID)
	if c, _ := problemCode(t, rec); rec.Code != http.StatusGone || c != "expired" {
		t.Fatalf("complete after a flip under the lock = %d: %s", rec.Code, rec.Body)
	}
	if r.connected() || r.hasTokens() {
		t.Fatal("tokens were saved against a registration for another redirect")
	}
}

// TestMCPWebCallbackRegistrationFlippedBetweenTheStateAndTheExchange: the same
// for the web callback, with the web URI.
func TestMCPWebCallbackRegistrationFlippedBetweenTheStateAndTheExchange(t *testing.T) {
	r := newOAuthRig(t, "oauth")
	cb := r.browse(r.authorizeURL(`{}`))
	r.locker.onLock = func() { r.flipRedirect(MCPLoopbackRedirectURI) }
	q := r.callback(cb, testSessionID).Query()
	if q.Get("mcp_result") != "error" || q.Get("mcp_error") != "expired" {
		t.Fatalf("web callback after a flip under the lock: %v", q)
	}
	if r.connected() || r.hasTokens() {
		t.Fatal("tokens were saved against a registration for another redirect")
	}
}

// TestMCPWebFlowInFlightWhenTheServerMovesToLoopback: Connect on web, the
// server is switched to loopback and connected again, then the first web
// callback arrives. It fails visibly and saves no tokens.
func TestMCPWebFlowInFlightWhenTheServerMovesToLoopback(t *testing.T) {
	r := newOAuthRig(t, "oauth")
	cb := r.browse(r.authorizeURL(`{}`))
	r.setCallback(MCPCallbackLoopback)
	r.connect(`{}`) // registers again with the loopback redirect
	q := r.callback(cb, testSessionID).Query()
	if q.Get("mcp_result") != "error" || q.Get("mcp_error") != "expired" {
		t.Fatalf("web callback for a server that moved to loopback: %v", q)
	}
	if r.connected() || r.hasTokens() {
		t.Fatal("tokens were saved by a stale web sign-in")
	}
}
