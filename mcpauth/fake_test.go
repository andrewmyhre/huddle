package mcpauth

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

const (
	secretLeakMarker = "LEAKME"
)

// fakeAS is a compliant authorization server (RFC 8414, 7591, 7009, PKCE).
type fakeAS struct {
	*httptest.Server
	mu           sync.Mutex
	dynamic      bool
	revocation   bool
	secret       string // when set, the token endpoint demands this client secret
	expiresIn    int
	noPKCE       bool
	issuerSuffix string // a path component on the issuer

	codes         map[string]codeInfo
	refresh       map[string]bool
	clients       map[string]bool
	seq           int
	tokenN        int // token endpoint calls
	refreshN      int // refresh grants served
	revoked       []string
	failRefresh   int // status to answer refresh grants with, 0 for ok
	regBody       map[string]any
	omitRefresh   bool
	noAccessToken bool
	regAuthEcho   bool
	tokenType     string
	errorCode     string
}

type codeInfo struct{ challenge, clientID, redirect, resource string }

func newFakeAS(t *testing.T) *fakeAS {
	f := &fakeAS{dynamic: true, revocation: true, expiresIn: 3600,
		codes: map[string]codeInfo{}, refresh: map[string]bool{}, clients: map[string]bool{}}
	mux := http.NewServeMux()
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	mux.HandleFunc("/.well-known/oauth-authorization-server", f.meta)
	mux.HandleFunc("/.well-known/oauth-authorization-server/tenant", f.meta)
	mux.HandleFunc("/register", f.register)
	mux.HandleFunc("/authorize", f.authorize)
	mux.HandleFunc("/token", f.token)
	mux.HandleFunc("/revoke", f.revoke)
	return f
}

func (f *fakeAS) issuer() string { return f.URL + f.issuerSuffix }

func (f *fakeAS) meta(w http.ResponseWriter, r *http.Request) {
	m := map[string]any{
		"issuer": f.issuer(), "authorization_endpoint": f.URL + "/authorize", "token_endpoint": f.URL + "/token",
		"code_challenge_methods_supported":      []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"none", "client_secret_basic", "client_secret_post"},
		"scopes_supported":                      []string{"mcp:read", "mcp:write"},
	}
	if f.noPKCE {
		delete(m, "code_challenge_methods_supported")
	}
	if f.dynamic {
		m["registration_endpoint"] = f.URL + "/register"
	}
	if f.revocation {
		m["revocation_endpoint"] = f.URL + "/revoke"
	}
	json.NewEncoder(w).Encode(m)
}

func (f *fakeAS) register(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var body map[string]any
	json.NewDecoder(r.Body).Decode(&body)
	f.regBody = body
	f.seq++
	id := fmt.Sprintf("client-%d", f.seq)
	f.clients[id] = true
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]any{"client_id": id, "token_endpoint_auth_method": "none"})
}

// authorize is what the browser would hit: it answers 302 to the redirect_uri.
func (f *fakeAS) authorize(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	q := r.URL.Query()
	if q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
		http.Error(w, "bad request", 400)
		return
	}
	if !f.clients[q.Get("client_id")] {
		http.Error(w, "unknown client", 400)
		return
	}
	f.seq++
	code := fmt.Sprintf("code-%d", f.seq)
	f.codes[code] = codeInfo{q.Get("code_challenge"), q.Get("client_id"), q.Get("redirect_uri"), q.Get("resource")}
	loc, _ := url.Parse(q.Get("redirect_uri"))
	lq := loc.Query()
	lq.Set("code", code)
	lq.Set("state", q.Get("state"))
	loc.RawQuery = lq.Encode()
	http.Redirect(w, r, loc.String(), http.StatusFound)
}

func (f *fakeAS) clientAuthOK(r *http.Request) (string, bool) {
	id := r.PostForm.Get("client_id")
	sec := r.PostForm.Get("client_secret")
	if u, p, ok := r.BasicAuth(); ok {
		id, sec = u, p
	}
	if f.secret != "" && sec != f.secret {
		return id, false
	}
	return id, true
}

func (f *fakeAS) token(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokenN++
	r.ParseForm()
	jerr := func(status int, code string) {
		w.WriteHeader(status)
		if f.errorCode != "" {
			code = f.errorCode
		}
		// The description carries the secrets on purpose: the client must not echo it.
		json.NewEncoder(w).Encode(map[string]any{"error": code, "error_description": secretLeakMarker + " " + r.PostForm.Get("code") + r.PostForm.Get("refresh_token")})
	}
	if _, ok := f.clientAuthOK(r); !ok {
		jerr(401, "invalid_client")
		return
	}
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		ci, ok := f.codes[r.PostForm.Get("code")]
		if !ok {
			jerr(400, "invalid_grant")
			return
		}
		delete(f.codes, r.PostForm.Get("code"))
		if Challenge(r.PostForm.Get("code_verifier")) != ci.challenge || ci.redirect != r.PostForm.Get("redirect_uri") || ci.resource != r.PostForm.Get("resource") {
			jerr(400, "invalid_grant")
			return
		}
	case "refresh_token":
		if f.failRefresh != 0 {
			jerr(f.failRefresh, "invalid_grant")
			return
		}
		rt := r.PostForm.Get("refresh_token")
		if !f.refresh[rt] {
			jerr(400, "invalid_grant")
			return
		}
		delete(f.refresh, rt) // rotation
		f.refreshN++
		if r.PostForm.Get("resource") == "" {
			jerr(400, "invalid_target")
			return
		}
	default:
		jerr(400, "unsupported_grant_type")
		return
	}
	f.seq++
	rt := fmt.Sprintf("rt-%d", f.seq)
	f.refresh[rt] = true
	out := map[string]any{"access_token": fmt.Sprintf("at-%d", f.seq), "token_type": "Bearer",
		"expires_in": f.expiresIn, "refresh_token": rt}
	if f.tokenType != "" {
		out["token_type"] = f.tokenType
	}
	if f.noAccessToken {
		delete(out, "access_token")
	}
	if f.omitRefresh {
		delete(out, "refresh_token")
		delete(f.refresh, rt)
	}
	json.NewEncoder(w).Encode(out)
}

func (f *fakeAS) revoke(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r.ParseForm()
	f.revoked = append(f.revoked, r.PostForm.Get("token_type_hint")+":"+r.PostForm.Get("token"))
	w.WriteHeader(200)
}

// fakeRS is an MCP resource server that answers 401 with resource_metadata.
type fakeRS struct {
	*httptest.Server
	as               *fakeAS
	path             string
	withHeader       bool // 401 carries resource_metadata
	resourceOverride string
	asURLs           []string // authorization_servers override
	omitResource     bool
}

func newFakeRS(t *testing.T, as *fakeAS) *fakeRS {
	r := &fakeRS{as: as, path: "/mcp", withHeader: true}
	mux := http.NewServeMux()
	r.Server = httptest.NewServer(mux)
	t.Cleanup(r.Close)
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, req *http.Request) {
		if r.withHeader {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="mcp", resource_metadata="%s/.well-known/oauth-protected-resource/mcp"`, r.URL))
		}
		w.WriteHeader(401)
	})
	prm := func(w http.ResponseWriter, req *http.Request) {
		res := r.URL + "/mcp"
		if r.resourceOverride != "" {
			res = r.resourceOverride
		}
		servers := []string{as.issuer()}
		if r.omitResource {
			res = ""
		}
		if r.asURLs != nil {
			servers = r.asURLs
		}
		json.NewEncoder(w).Encode(map[string]any{"resource": res, "authorization_servers": servers, "scopes_supported": []string{"mcp:read"}})
	}
	mux.HandleFunc("/.well-known/oauth-protected-resource/mcp", prm)
	mux.HandleFunc("/.well-known/oauth-protected-resource", prm)
	return r
}

func (r *fakeRS) mcpURL() string { return r.URL + "/mcp" }

func newTestClient(t *testing.T, opts ...func(*Options)) (*Client, *MemStore) {
	st := NewMemStore()
	o := Options{Store: st, AllowHTTP: true}
	for _, f := range opts {
		f(&o)
	}
	c, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	return c, st
}

// browse plays the browser: GET the authorization URL without following the
// redirect, and return the code and state it carries.
func browse(t *testing.T, authURL string) (code, state string) {
	t.Helper()
	hc := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := hc.Get(authURL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("authorize answered %d", resp.StatusCode)
	}
	loc, _ := url.Parse(resp.Header.Get("Location"))
	return loc.Query().Get("code"), loc.Query().Get("state")
}

func mustNotContain(t *testing.T, what, s string, secrets ...string) {
	t.Helper()
	for _, sec := range secrets {
		if sec != "" && strings.Contains(s, sec) {
			t.Fatalf("%s leaks %q: %s", what, sec, s)
		}
	}
}
