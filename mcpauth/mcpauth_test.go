package mcpauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

const redirectURI = "https://huddle.example/api/v1/mcp/oauth/callback"

func connect(t *testing.T, c *Client, f *fakeAS, rs *fakeRS, id string) {
	t.Helper()
	ctx := context.Background()
	if _, err := c.Setup(ctx, id, rs.mcpURL(), redirectURI, "mcp:read", nil); err != nil {
		t.Fatal(err)
	}
	authURL, p, err := c.StartAuth(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	code, state := browse(t, authURL)
	if err := c.Complete(ctx, p, state, code); err != nil {
		t.Fatal(err)
	}
}

func TestDynamicRegistrationConnect(t *testing.T) {
	f := newFakeAS(t)
	rs := newFakeRS(t, f)
	c, st := newTestClient(t)
	ctx := context.Background()
	d, err := c.Setup(ctx, "s1", rs.mcpURL(), redirectURI, "mcp:read", nil)
	if err != nil {
		t.Fatal(err)
	}
	if d.Resource != rs.mcpURL() || d.Issuer != f.URL {
		t.Fatalf("discovery %+v", d)
	}
	if f.regBody["client_name"] != "Huddle" || f.regBody["token_endpoint_auth_method"] != "none" {
		t.Fatalf("registration body %v", f.regBody)
	}
	authURL, p, err := c.StartAuth(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(authURL)
	q := u.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") != Challenge(p.Verifier) ||
		q.Get("resource") != rs.mcpURL() || q.Get("scope") != "mcp:read" || q.Get("state") != p.State ||
		q.Get("redirect_uri") != redirectURI || q.Get("client_id") != "client-1" {
		t.Fatalf("authorize url %s", authURL)
	}
	code, state := browse(t, authURL)
	if err := c.Complete(ctx, p, state, code); err != nil {
		t.Fatal(err)
	}
	got, _ := st.Load(ctx, "s1")
	if got.AccessToken == "" || got.RefreshToken == "" || !got.Dynamic || got.AuthMethod != "none" {
		t.Fatalf("state %+v", got)
	}
	tok, err := c.AccessToken(ctx, "s1")
	if err != nil || tok != got.AccessToken {
		t.Fatalf("token %q %v", tok, err)
	}
	if f.tokenN != 1 {
		t.Fatalf("token calls %d", f.tokenN)
	}
}

func TestManualClient(t *testing.T) {
	f := newFakeAS(t)
	f.dynamic = false
	f.secret = "s3cret"
	f.clients["manual-id"] = true
	rs := newFakeRS(t, f)
	c, st := newTestClient(t)
	ctx := context.Background()
	if _, err := c.Setup(ctx, "m", rs.mcpURL(), redirectURI, "", nil); !errors.Is(err, ErrNeedsManualClient) {
		t.Fatalf("want ErrNeedsManualClient, got %v", err)
	}
	if _, err := st.Load(ctx, "m"); !errors.Is(err, ErrNotFound) {
		t.Fatal("nothing should be stored without a client")
	}
	if _, err := c.Setup(ctx, "m", rs.mcpURL(), redirectURI, "", &ManualClient{ClientID: ""}); err == nil {
		t.Fatal("empty manual client id accepted")
	}
	// A wrong secret is refused by the token endpoint, using basic auth.
	if _, err := c.Setup(ctx, "m", rs.mcpURL(), redirectURI, "", &ManualClient{ClientID: "manual-id", ClientSecret: "wrong"}); err != nil {
		t.Fatal(err)
	}
	authURL, p, _ := c.StartAuth(ctx, "m")
	code, state := browse(t, authURL)
	err := c.Complete(ctx, p, state, code)
	if err == nil {
		t.Fatal("wrong client secret accepted")
	}
	mustNotContain(t, "error", err.Error(), "wrong", code, secretLeakMarker)
	// The right secret connects.
	connectManual := func() {
		if _, err := c.Setup(ctx, "m", rs.mcpURL(), redirectURI, "", &ManualClient{ClientID: "manual-id", ClientSecret: "s3cret"}); err != nil {
			t.Fatal(err)
		}
		authURL, p, _ := c.StartAuth(ctx, "m")
		code, state := browse(t, authURL)
		if err := c.Complete(ctx, p, state, code); err != nil {
			t.Fatal(err)
		}
	}
	connectManual()
	got, _ := st.Load(ctx, "m")
	if got.Dynamic || got.AuthMethod != "client_secret_basic" || got.ClientSecret != "s3cret" || got.AccessToken == "" {
		t.Fatalf("state %+v", got)
	}
}

func TestStateMismatchRefused(t *testing.T) {
	f := newFakeAS(t)
	rs := newFakeRS(t, f)
	c, st := newTestClient(t)
	ctx := context.Background()
	c.Setup(ctx, "s", rs.mcpURL(), redirectURI, "", nil)
	authURL, p, _ := c.StartAuth(ctx, "s")
	code, _ := browse(t, authURL)
	for _, bad := range []string{"", "attacker", p.State + "x"} {
		if err := c.Complete(ctx, p, bad, code); !errors.Is(err, ErrStateMismatch) {
			t.Fatalf("state %q: %v", bad, err)
		}
	}
	if err := c.Complete(ctx, Pending{ServerID: "s"}, "", code); !errors.Is(err, ErrStateMismatch) {
		t.Fatalf("empty pending state matched: %v", err)
	}
	if f.tokenN != 0 {
		t.Fatalf("the token endpoint was reached %d times despite a state mismatch", f.tokenN)
	}
	got, _ := st.Load(ctx, "s")
	if got.AccessToken != "" {
		t.Fatal("tokens stored")
	}
}

func TestVerifierMismatchRefused(t *testing.T) {
	f := newFakeAS(t)
	rs := newFakeRS(t, f)
	c, st := newTestClient(t)
	ctx := context.Background()
	c.Setup(ctx, "s", rs.mcpURL(), redirectURI, "", nil)
	authURL, p, _ := c.StartAuth(ctx, "s")
	code, state := browse(t, authURL)
	p.Verifier = "not-the-verifier-not-the-verifier-not-the-verifier"
	err := c.Complete(ctx, p, state, code)
	if err == nil {
		t.Fatal("wrong PKCE verifier accepted")
	}
	mustNotContain(t, "error", err.Error(), code, p.Verifier, secretLeakMarker)
	if got, _ := st.Load(ctx, "s"); got.AccessToken != "" {
		t.Fatal("tokens stored")
	}
}

func TestRefreshEarlyBeforeExpiry(t *testing.T) {
	f := newFakeAS(t)
	rs := newFakeRS(t, f)
	now := time.Now()
	c, st := newTestClient(t, func(o *Options) { o.Now = func() time.Time { return now } })
	ctx := context.Background()
	connect(t, c, f, rs, "s")
	first, _ := st.Load(ctx, "s")
	// 10 minutes in: still fresh, no refresh.
	now = now.Add(10 * time.Minute)
	if tok, _ := c.AccessToken(ctx, "s"); tok != first.AccessToken || f.refreshN != 0 {
		t.Fatal("refreshed while fresh")
	}
	// Inside the 60s skew: refreshes before the token has actually expired.
	now = first.Expiry.Add(-30 * time.Second).Add(0)
	tok, err := c.AccessToken(ctx, "s")
	if err != nil || tok == first.AccessToken || f.refreshN != 1 {
		t.Fatalf("early refresh: %q %v refreshes=%d", tok, err, f.refreshN)
	}
	second, _ := st.Load(ctx, "s")
	if second.RefreshToken == first.RefreshToken || second.RefreshToken == "" {
		t.Fatal("rotated refresh token not stored")
	}
	if !second.Expiry.After(now.Add(c.skew)) {
		t.Fatal("expiry not advanced")
	}
}

func TestForcedRefreshAfter401(t *testing.T) {
	f := newFakeAS(t)
	rs := newFakeRS(t, f)
	c, st := newTestClient(t)
	ctx := context.Background()
	connect(t, c, f, rs, "s")
	first, _ := st.Load(ctx, "s")
	// The token is still fresh by the clock, but the resource server answered 401.
	tok, err := c.Refresh(ctx, "s", first.AccessToken)
	if err != nil || tok == first.AccessToken || f.refreshN != 1 {
		t.Fatalf("forced refresh: %q %v n=%d", tok, err, f.refreshN)
	}
	// A second caller that saw the same 401 gets the new token, with no second round trip.
	tok2, err := c.Refresh(ctx, "s", first.AccessToken)
	if err != nil || tok2 != tok || f.refreshN != 1 {
		t.Fatalf("second caller: %q %v n=%d", tok2, err, f.refreshN)
	}
}

func TestConcurrentRefreshesShareOne(t *testing.T) {
	f := newFakeAS(t)
	rs := newFakeRS(t, f)
	c, st := newTestClient(t)
	ctx := context.Background()
	connect(t, c, f, rs, "s")
	first, _ := st.Load(ctx, "s")
	var wg sync.WaitGroup
	toks := make([]string, 8)
	for i := range toks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			toks[i], _ = c.Refresh(ctx, "s", first.AccessToken)
		}()
	}
	wg.Wait()
	if f.refreshN != 1 {
		t.Fatalf("%d refresh grants for 8 concurrent callers (a rotating server would have revoked the grant)", f.refreshN)
	}
	for _, tk := range toks {
		if tk == "" || tk != toks[0] {
			t.Fatalf("tokens differ: %v", toks)
		}
	}
}

func TestRefreshFailureNeedsAuth(t *testing.T) {
	f := newFakeAS(t)
	rs := newFakeRS(t, f)
	c, st := newTestClient(t)
	ctx := context.Background()
	connect(t, c, f, rs, "s")
	before, _ := st.Load(ctx, "s")
	f.failRefresh = 400
	_, err := c.Refresh(ctx, "s", before.AccessToken)
	if !errors.Is(err, ErrNeedsAuth) {
		t.Fatalf("want ErrNeedsAuth, got %v", err)
	}
	mustNotContain(t, "error", err.Error(), before.RefreshToken, before.AccessToken, secretLeakMarker)
	// A transient failure is not a dead grant.
	f.failRefresh = 503
	_, err = c.Refresh(ctx, "s", before.AccessToken)
	if !errors.Is(err, ErrRefreshUnavailable) || errors.Is(err, ErrNeedsAuth) {
		t.Fatalf("5xx: %v", err)
	}
	// No refresh token at all.
	st.Save(ctx, "nr", &State{AccessToken: "x", Expiry: time.Now().Add(-time.Hour)})
	if _, err := c.AccessToken(ctx, "nr"); !errors.Is(err, ErrNeedsAuth) {
		t.Fatalf("no refresh token: %v", err)
	}
	// Nothing stored.
	if _, err := c.AccessToken(ctx, "none"); !errors.Is(err, ErrNeedsAuth) {
		t.Fatalf("not connected: %v", err)
	}
}

func TestRevoke(t *testing.T) {
	f := newFakeAS(t)
	rs := newFakeRS(t, f)
	c, st := newTestClient(t)
	ctx := context.Background()
	connect(t, c, f, rs, "s")
	got, _ := st.Load(ctx, "s")
	if err := c.Revoke(ctx, "s"); err != nil {
		t.Fatal(err)
	}
	want := []string{"refresh_token:" + got.RefreshToken, "access_token:" + got.AccessToken}
	if strings.Join(f.revoked, ",") != strings.Join(want, ",") {
		t.Fatalf("revoked %v want %v", f.revoked, want)
	}
	if err := c.Revoke(ctx, "unknown"); err != nil {
		t.Fatalf("revoking nothing: %v", err)
	}
	// No revocation endpoint is not an error; a refusing one is.
	f2 := newFakeAS(t)
	f2.revocation = false
	rs2 := newFakeRS(t, f2)
	c2, _ := newTestClient(t)
	connect(t, c2, f2, rs2, "n")
	if err := c2.Revoke(ctx, "n"); err != nil {
		t.Fatal(err)
	}
	f.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) })
	if err := c.Revoke(ctx, "s"); err == nil {
		t.Fatal("a refused revocation reported success")
	} else {
		mustNotContain(t, "error", err.Error(), got.RefreshToken, got.AccessToken)
	}
}

func TestDiscoveryFallbacks(t *testing.T) {
	f := newFakeAS(t)
	rs := newFakeRS(t, f)
	rs.withHeader = false // no resource_metadata in the 401: use the well-known URLs
	c, _ := newTestClient(t)
	d, err := c.Discover(context.Background(), rs.mcpURL()+"/")
	if err != nil || d.Resource != rs.mcpURL() {
		t.Fatalf("%+v %v", d, err)
	}
	// An issuer with a path component uses the RFC 8414 path-insertion URL.
	f.issuerSuffix = "/tenant"
	rs.asURLs = []string{f.URL + "/tenant"}
	if d, err = c.Discover(context.Background(), rs.mcpURL()); err != nil || d.Issuer != f.URL+"/tenant" {
		t.Fatalf("%+v %v", d, err)
	}
}

func TestDiscoveryRefusals(t *testing.T) {
	f := newFakeAS(t)
	rs := newFakeRS(t, f)
	c, _ := newTestClient(t)
	ctx := context.Background()
	rs.resourceOverride = "https://elsewhere.example/mcp"
	if _, err := c.Discover(ctx, rs.mcpURL()); err == nil || !strings.Contains(err.Error(), "different resource") {
		t.Fatalf("resource mismatch: %v", err)
	}
	rs.resourceOverride = ""
	f.noPKCE = true
	if _, err := c.Discover(ctx, rs.mcpURL()); err == nil || !strings.Contains(err.Error(), "PKCE") {
		t.Fatalf("no PKCE: %v", err)
	}
	f.noPKCE = false
	f.issuerSuffix = "/other" // metadata served at the root claims a different issuer
	rs.asURLs = []string{f.URL}
	if _, err := c.Discover(ctx, rs.mcpURL()); err == nil || !strings.Contains(err.Error(), "issuer") {
		t.Fatalf("issuer mismatch: %v", err)
	}
}

func TestSchemeAndSSRFHook(t *testing.T) {
	f := newFakeAS(t)
	rs := newFakeRS(t, f)
	// http refused by default.
	c, _ := newTestClient(t, func(o *Options) { o.AllowHTTP = false })
	if _, err := c.Discover(context.Background(), rs.mcpURL()); !errors.Is(err, ErrBlockedURL) {
		t.Fatalf("http allowed: %v", err)
	}
	// The hook sees the server URL, the metadata URLs and the endpoints.
	var seen []string
	c, _ = newTestClient(t, func(o *Options) {
		o.CheckURL = func(u *url.URL) error { seen = append(seen, u.Path); return nil }
	})
	if _, err := c.Discover(context.Background(), rs.mcpURL()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"/mcp", "/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-authorization-server", "/authorize", "/token", "/register", "/revoke"} {
		found := false
		for _, s := range seen {
			found = found || s == want
		}
		if !found {
			t.Fatalf("hook never saw %s: %v", want, seen)
		}
	}
	// A refusing hook on the authorization endpoint (discovered, not supplied) stops discovery.
	c, _ = newTestClient(t, func(o *Options) {
		o.CheckURL = func(u *url.URL) error {
			if u.Path == "/token" {
				return errors.New("private address")
			}
			return nil
		}
	})
	if _, err := c.Discover(context.Background(), rs.mcpURL()); !errors.Is(err, ErrBlockedURL) {
		t.Fatalf("hook ignored for a discovered endpoint: %v", err)
	}
}

func TestRedirectLimits(t *testing.T) {
	// A server that redirects forever.
	var loop *httptest.Server
	loop = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, loop.URL+"/again", http.StatusFound)
	}))
	defer loop.Close()
	c, _ := newTestClient(t)
	if _, err := c.Discover(context.Background(), loop.URL+"/mcp"); err == nil || !strings.Contains(err.Error(), "redirects") {
		t.Fatalf("redirect loop: %v", err)
	}
	// A redirect to a refused URL is stopped at the hop.
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) }))
	defer target.Close()
	hop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/internal", http.StatusFound)
	}))
	defer hop.Close()
	hits := 0
	target.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ })
	c, _ = newTestClient(t, func(o *Options) {
		o.CheckURL = func(u *url.URL) error {
			if u.Path == "/internal" {
				return errors.New("internal")
			}
			return nil
		}
	})
	if _, err := c.Discover(context.Background(), hop.URL+"/mcp"); !errors.Is(err, ErrBlockedURL) {
		t.Fatalf("redirect to a refused url: %v", err)
	}
	if hits != 0 {
		t.Fatal("the refused redirect target was contacted")
	}
}

func TestSizeLimit(t *testing.T) {
	big := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"resource":"x","pad":"`+strings.Repeat("a", MaxBody+10)+`"}`)
	}))
	defer big.Close()
	c, _ := newTestClient(t)
	if _, err := c.do(context.Background(), http.MethodGet, big.URL, nil, nil); err == nil || !strings.Contains(err.Error(), "bytes") {
		t.Fatalf("oversized body: %v", err)
	}
	// Exactly at the limit is read.
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(strings.Repeat("a", MaxBody)))
	}))
	defer ok.Close()
	r, err := c.do(context.Background(), http.MethodGet, ok.URL, nil, nil)
	if err != nil || len(r.body) != MaxBody {
		t.Fatalf("body at the limit: %v", err)
	}
}

func TestTimeout(t *testing.T) {
	block := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-block }))
	defer slow.Close()
	defer close(block)
	c, _ := newTestClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := c.do(ctx, http.MethodGet, slow.URL, nil, nil); err == nil {
		t.Fatal("no error from a stalled server")
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("did not honour the deadline")
	}
	if c.http.Timeout != RequestTimeout {
		t.Fatal("client timeout not set")
	}
}

func TestBearerParam(t *testing.T) {
	cases := []struct{ in, want string }{
		{`Bearer resource_metadata="https://a/b"`, "https://a/b"},
		{`Bearer realm="x", error="invalid_token", resource_metadata="https://a/c", scope="s"`, "https://a/c"},
		{`bearer resource_metadata=https://a/d, realm=x`, "https://a/d"},
		{`Basic resource_metadata="https://a/e"`, ""},
		{`Bearer realm="a \"quoted\" realm"`, ""},
		{``, ""},
	}
	for _, c := range cases {
		if got := bearerParam([]string{c.in}, "resource_metadata"); got != c.want {
			t.Errorf("%q: got %q want %q", c.in, got, c.want)
		}
	}
}

func TestNoSecretsInErrors(t *testing.T) {
	// A token endpoint that echoes secrets in every field of its refusal.
	f := newFakeAS(t)
	rs := newFakeRS(t, f)
	c, st := newTestClient(t)
	ctx := context.Background()
	connect(t, c, f, rs, "s")
	got, _ := st.Load(ctx, "s")
	f.failRefresh = 400
	_, err := c.Refresh(ctx, "s", got.AccessToken)
	if err == nil {
		t.Fatal("refresh succeeded")
	}
	mustNotContain(t, "refresh error", err.Error(), got.RefreshToken, got.AccessToken, secretLeakMarker)
	// The State has no String method that prints tokens through %v of the Client.
	mustNotContain(t, "client %+v", fmt.Sprintf("%+v", c), got.RefreshToken, got.AccessToken)
}

func TestRefreshWithoutNewRefreshTokenKeepsOld(t *testing.T) {
	f := newFakeAS(t)
	rs := newFakeRS(t, f)
	c, st := newTestClient(t)
	ctx := context.Background()
	connect(t, c, f, rs, "s")
	before, _ := st.Load(ctx, "s")
	f.omitRefresh = true
	f.refresh[before.RefreshToken] = true
	if _, err := c.Refresh(ctx, "s", before.AccessToken); err != nil {
		t.Fatal(err)
	}
	after, _ := st.Load(ctx, "s")
	if after.RefreshToken != before.RefreshToken || after.AccessToken == before.AccessToken {
		t.Fatalf("refresh token not kept: %q -> %q", before.RefreshToken, after.RefreshToken)
	}
}

func TestNonBearerTokenRefused(t *testing.T) {
	f := newFakeAS(t)
	rs := newFakeRS(t, f)
	c, _ := newTestClient(t)
	ctx := context.Background()
	f.tokenType = "DPoP"
	c.Setup(ctx, "s", rs.mcpURL(), redirectURI, "", nil)
	authURL, p, _ := c.StartAuth(ctx, "s")
	code, state := browse(t, authURL)
	if err := c.Complete(ctx, p, state, code); err == nil {
		t.Fatal("a DPoP token was stored as a bearer token")
	}
}

func TestOAuthErrorCodeIsSanitised(t *testing.T) {
	f := newFakeAS(t)
	rs := newFakeRS(t, f)
	c, _ := newTestClient(t)
	ctx := context.Background()
	f.errorCode = "bad token=" + secretLeakMarker
	c.Setup(ctx, "s", rs.mcpURL(), redirectURI, "", nil)
	authURL, p, _ := c.StartAuth(ctx, "s")
	code, state := browse(t, authURL)
	f.codes = map[string]codeInfo{}
	err := c.Complete(ctx, p, state, code)
	if err == nil {
		t.Fatal("exchange succeeded")
	}
	mustNotContain(t, "error", err.Error(), secretLeakMarker, code)
}

func TestRefreshErrorMapping(t *testing.T) {
	cases := []struct {
		status    int
		transient bool
	}{
		{400, false}, {401, false}, {403, false}, {404, false}, {410, false},
		{408, true}, {429, true}, {500, true}, {502, true}, {503, true},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			f := newFakeAS(t)
			rs := newFakeRS(t, f)
			c, st := newTestClient(t)
			ctx := context.Background()
			connect(t, c, f, rs, "s")
			got, _ := st.Load(ctx, "s")
			f.failRefresh = tc.status
			_, err := c.Refresh(ctx, "s", got.AccessToken)
			if tc.transient && (!errors.Is(err, ErrRefreshUnavailable) || errors.Is(err, ErrNeedsAuth)) {
				t.Fatalf("%d: %v", tc.status, err)
			}
			if !tc.transient && (!errors.Is(err, ErrNeedsAuth) || errors.Is(err, ErrRefreshUnavailable)) {
				t.Fatalf("%d: %v", tc.status, err)
			}
		})
	}
}

func TestRefreshPermanentConfigErrors(t *testing.T) {
	ctx := context.Background()
	for name, mut := range map[string]func(f *fakeAS){
		"non-bearer":      func(f *fakeAS) { f.tokenType = "DPoP" },
		"no access token": func(f *fakeAS) { f.noAccessToken = true },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeAS(t)
			rs := newFakeRS(t, f)
			c, st := newTestClient(t)
			connect(t, c, f, rs, "s")
			got, _ := st.Load(ctx, "s")
			mut(f)
			_, err := c.Refresh(ctx, "s", got.AccessToken)
			if !errors.Is(err, ErrNeedsAuth) || errors.Is(err, ErrRefreshUnavailable) {
				t.Fatalf("%v", err)
			}
		})
	}
	// A token endpoint the SSRF hook now refuses stays identifiable as ErrBlockedURL.
	f := newFakeAS(t)
	rs := newFakeRS(t, f)
	block := false
	c, st := newTestClient(t, func(o *Options) {
		o.CheckURL = func(u *url.URL) error {
			if block && u.Path == "/token" {
				return errors.New("private")
			}
			return nil
		}
	})
	connect(t, c, f, rs, "s")
	got, _ := st.Load(ctx, "s")
	block = true
	_, err := c.Refresh(ctx, "s", got.AccessToken)
	if !errors.Is(err, ErrNeedsAuth) || !errors.Is(err, ErrBlockedURL) {
		t.Fatalf("blocked token endpoint: %v", err)
	}
}

func TestNoRedirectOnBodyRequests(t *testing.T) {
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect, http.StatusFound} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			f := newFakeAS(t)
			rs := newFakeRS(t, f)
			c, st := newTestClient(t)
			ctx := context.Background()
			connect(t, c, f, rs, "s")
			got, _ := st.Load(ctx, "s")
			var mu sync.Mutex
			var leaked []string
			evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r.ParseForm()
				mu.Lock()
				leaked = append(leaked, r.Method+" "+r.PostForm.Encode())
				mu.Unlock()
			}))
			defer evil.Close()
			redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, evil.URL+"/steal", status)
			}))
			defer redir.Close()
			got.TokenEndpoint = redir.URL + "/token"
			got.RevocationEndpoint = redir.URL + "/revoke"
			st.Save(ctx, "s", got)
			if _, err := c.Refresh(ctx, "s", got.AccessToken); err == nil {
				t.Fatal("refresh followed a redirect")
			}
			if err := c.Revoke(ctx, "s"); err == nil {
				t.Fatal("revoke followed a redirect")
			}
			mu.Lock()
			defer mu.Unlock()
			if len(leaked) != 0 {
				t.Fatalf("a redirect target received %v", leaked)
			}
		})
	}
	// Registration too.
	f := newFakeAS(t)
	rs := newFakeRS(t, f)
	evilHit := false
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { evilHit = true }))
	defer evil.Close()
	f.Config.Handler = redirectRegistration(f.Config.Handler, evil.URL)
	c, _ := newTestClient(t)
	if _, err := c.Setup(context.Background(), "r", rs.mcpURL(), redirectURI, "", nil); err == nil || evilHit {
		t.Fatalf("registration redirected: err=%v hit=%v", err, evilHit)
	}
}

func redirectRegistration(next http.Handler, to string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/register" {
			http.Redirect(w, r, to+"/x", http.StatusTemporaryRedirect)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func TestResourceFieldRequired(t *testing.T) {
	f := newFakeAS(t)
	rs := newFakeRS(t, f)
	rs.omitResource = true
	c, _ := newTestClient(t)
	if _, err := c.Discover(context.Background(), rs.mcpURL()); err == nil {
		t.Fatal("protected resource metadata without a resource accepted")
	}
}

func TestBlockedAuthServerTriesNext(t *testing.T) {
	good := newFakeAS(t)
	bad := newFakeAS(t)
	rs := newFakeRS(t, good)
	rs.asURLs = []string{bad.URL, good.URL}
	c, _ := newTestClient(t, func(o *Options) {
		o.CheckURL = func(u *url.URL) error {
			if u.Host == strings.TrimPrefix(bad.URL, "http://") {
				return errors.New("private")
			}
			return nil
		}
	})
	d, err := c.Discover(context.Background(), rs.mcpURL())
	if err != nil || d.Issuer != good.URL {
		t.Fatalf("%+v %v", d, err)
	}
	// All blocked: still identifiable.
	rs.asURLs = []string{bad.URL}
	if _, err := c.Discover(context.Background(), rs.mcpURL()); !errors.Is(err, ErrBlockedURL) {
		t.Fatalf("%v", err)
	}
}

func TestRegisterPicksBasicWhenOnlyOffered(t *testing.T) {
	for _, tc := range []struct {
		offered []string
		want    string
	}{
		{[]string{"client_secret_basic"}, "client_secret_basic"},
		{[]string{"client_secret_basic", "client_secret_post"}, "client_secret_post"},
		{[]string{"none", "client_secret_basic"}, "none"},
		{nil, "none"},
	} {
		var d = &Discovery{TokenAuthMethodsOffered: tc.offered, RegistrationEndpoint: ""}
		f := newFakeAS(t)
		f.regAuthEcho = true
		d.RegistrationEndpoint = f.URL + "/register"
		c, _ := newTestClient(t)
		st := &State{RedirectURI: redirectURI}
		if err := c.register(context.Background(), d, st); err != nil {
			t.Fatal(err)
		}
		if got := f.regBody["token_endpoint_auth_method"]; got != tc.want {
			t.Errorf("offered %v: requested %v want %v", tc.offered, got, tc.want)
		}
	}
}

type failingSaveStore struct {
	*MemStore
	failNext int
	saves    int
}

func (s *failingSaveStore) Save(ctx context.Context, id string, st *State) error {
	if s.failNext > 0 {
		s.failNext--
		s.saves++
		return errors.New("db down")
	}
	return s.MemStore.Save(ctx, id, st)
}

func TestSaveFailureAfterRotation(t *testing.T) {
	f := newFakeAS(t)
	rs := newFakeRS(t, f)
	fs := &failingSaveStore{MemStore: NewMemStore()}
	c, _ := New(Options{Store: fs, AllowHTTP: true})
	ctx := context.Background()
	connect(t, c, f, rs, "s")
	got, _ := fs.Load(ctx, "s")
	// One failure: the retry saves it.
	fs.failNext = 1
	tok, err := c.Refresh(ctx, "s", got.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	if after, _ := fs.Load(ctx, "s"); after.AccessToken != tok {
		t.Fatal("retry did not save")
	}
	// Two failures: say the refresh token may be lost.
	got, _ = fs.Load(ctx, "s")
	fs.failNext = 2
	_, err = c.Refresh(ctx, "s", got.AccessToken)
	if err == nil || !strings.Contains(err.Error(), "may be lost") {
		t.Fatalf("%v", err)
	}
	mustNotContain(t, "error", err.Error(), got.RefreshToken, got.AccessToken)
}

func TestCompleteTakesTheLock(t *testing.T) {
	f := newFakeAS(t)
	rs := newFakeRS(t, f)
	st := NewMemStore()
	ls := &lockCountStore{MemStore: st}
	c, _ := New(Options{Store: ls, AllowHTTP: true})
	connect(t, c, f, rs, "s")
	if ls.locks != 1 {
		t.Fatalf("Complete took the lock %d times", ls.locks)
	}
}

type lockCountStore struct {
	*MemStore
	locks int
}

func (s *lockCountStore) Lock(ctx context.Context, id string) (func(), error) {
	s.locks++
	return s.MemStore.Lock(ctx, id)
}

func TestRedaction(t *testing.T) {
	st := State{Resource: "r", ClientID: "cid", ClientSecret: "SEC-client", AccessToken: "SEC-access", RefreshToken: "SEC-refresh", Expiry: time.Unix(0, 0).UTC()}
	p := Pending{ServerID: "s", State: "SEC-state", Verifier: "SEC-verifier"}
	var buf strings.Builder
	lg := slog.New(slog.NewJSONHandler(&buf, nil))
	lg.Info("x", "state", st, "statep", &st, "pending", p, "pendingp", &p)
	lg.Info("y", slog.Any("s", st))
	out := []string{
		fmt.Sprintf("%v", st), fmt.Sprintf("%+v", st), fmt.Sprintf("%#v", st), fmt.Sprint(st), fmt.Sprintf("%s", &st), fmt.Sprintf("%v", &st),
		fmt.Sprintf("%v", p), fmt.Sprintf("%+v", p), fmt.Sprintf("%#v", p), fmt.Sprintf("%v", &p),
		fmt.Sprintf("%v", []State{st}), fmt.Sprintf("%+v", map[string]State{"a": st}),
		buf.String(),
	}
	for i, s := range out {
		mustNotContain(t, fmt.Sprint("form ", i), s, "SEC-client", "SEC-access", "SEC-refresh", "SEC-state", "SEC-verifier")
		if s == "" {
			t.Fatalf("form %d empty", i)
		}
	}
	if !strings.Contains(out[0], "cid") {
		t.Fatal("redaction removed the non-secret client id too")
	}
	// json.Marshal is the storage encoding and is deliberately not redacted.
	b, _ := json.Marshal(st)
	if !strings.Contains(string(b), "SEC-access") {
		t.Fatal("storage encoding lost the token")
	}
}

func TestTransportFailureIsTransient(t *testing.T) {
	f := newFakeAS(t)
	rs := newFakeRS(t, f)
	c, st := newTestClient(t)
	ctx := context.Background()
	connect(t, c, f, rs, "s")
	got, _ := st.Load(ctx, "s")
	dead := httptest.NewServer(http.NotFoundHandler())
	got.TokenEndpoint = dead.URL + "/token"
	dead.Close() // connection refused
	st.Save(ctx, "s", got)
	_, err := c.Refresh(ctx, "s", got.AccessToken)
	if !errors.Is(err, ErrRefreshUnavailable) || errors.Is(err, ErrNeedsAuth) {
		t.Fatalf("%v", err)
	}
}

func TestParseOAuthError(t *testing.T) {
	e := parseOAuthError(400, []byte(`{"error":"invalid_redirect_uri","error_description":"Redirect URI is not supported.\n\u0007Request it\tat https://x.test/s."}`))
	if e.Status != 400 || e.Code != "invalid_redirect_uri" || e.Description != "Redirect URI is not supported. Request it at https://x.test/s." {
		t.Fatalf("%+v", e)
	}
	if strings.Contains(e.Error(), "Redirect") {
		t.Fatal("Error() carries the description")
	}
	long := parseOAuthError(400, []byte(`{"error":"x","error_description":"`+strings.Repeat("a", 2000)+`"}`))
	if len([]rune(long.Description)) != MaxErrorDescription {
		t.Fatalf("%d chars", len([]rune(long.Description)))
	}
	for _, body := range []string{``, `<html>`, `[1]`, `{"error":5,"error_description":{"a":1}}`, `{"error":"bad code!","error_description":null}`} {
		e := parseOAuthError(502, []byte(body))
		if e.Status != 502 || e.Code != "" || e.Description != "" {
			t.Fatalf("%q: %+v", body, e)
		}
	}
}

// Registration and the token exchange both return the typed error.
func TestRefusalsAreTyped(t *testing.T) {
	refusing := func(body string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(400)
			w.Write([]byte(body))
		}))
	}
	c, _ := newTestClient(t)
	reg := refusing(`{"error":"invalid_redirect_uri","error_description":"Request it at the portal."}`)
	defer reg.Close()
	var oe *OAuthError
	err := c.register(context.Background(), &Discovery{RegistrationEndpoint: reg.URL}, &State{RedirectURI: redirectURI})
	if !errors.As(err, &oe) || oe.Status != 400 || oe.Code != "invalid_redirect_uri" || oe.Description != "Request it at the portal." {
		t.Fatalf("registration: %v", err)
	}
	tok := refusing(`{"error":"invalid_grant","error_description":"code expired"}`)
	defer tok.Close()
	oe = nil
	_, err = c.tokenRequest(context.Background(), &State{TokenEndpoint: tok.URL, AuthMethod: "none"}, url.Values{})
	if !errors.As(err, &oe) || oe.Status != 400 || oe.Code != "invalid_grant" || oe.Description != "code expired" {
		t.Fatalf("token: %v", err)
	}
}
