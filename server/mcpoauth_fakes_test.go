package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/mcpauth"
)

// oauthDBFake is mcpOAuthDB over the registry's in-memory store plus an
// in-memory project_mcp_oauth.
type oauthDBFake struct {
	*memMCPStore
	omu  sync.Mutex
	rows map[pgtype.UUID]sqlc.ProjectMcpOauth
	// failUpsert and failGet make UpsertProjectMCPOAuth and GetProjectMCPOAuth fail.
	failUpsert bool
	failGet    bool
}

func newOAuthDBFake(m *memMCPStore) *oauthDBFake {
	return &oauthDBFake{memMCPStore: m, rows: map[pgtype.UUID]sqlc.ProjectMcpOauth{}}
}

func (f *oauthDBFake) GetProjectMCPServer(ctx context.Context, a sqlc.GetProjectMCPServerParams) (sqlc.GetProjectMCPServerRow, error) {
	r, err := f.memMCPStore.GetProjectMCPServer(ctx, a)
	if err != nil {
		return r, err
	}
	f.omu.Lock()
	defer f.omu.Unlock()
	o := f.rows[a.ID]
	r.OauthConnected, r.ClientSecretSet = o.AccessCiphertext != nil, o.ClientSecretCiphertext != nil
	return r, nil
}

func (f *oauthDBFake) GetProjectMCPOAuth(_ context.Context, id pgtype.UUID) (sqlc.ProjectMcpOauth, error) {
	f.omu.Lock()
	defer f.omu.Unlock()
	if f.failGet {
		return sqlc.ProjectMcpOauth{}, fmt.Errorf("db down")
	}
	r, ok := f.rows[id]
	if !ok {
		return r, pgx.ErrNoRows
	}
	return r, nil
}

func (f *oauthDBFake) UpsertProjectMCPOAuth(_ context.Context, a sqlc.UpsertProjectMCPOAuthParams) error {
	f.omu.Lock()
	defer f.omu.Unlock()
	if f.failUpsert {
		return fmt.Errorf("db down")
	}
	r := f.rows[a.ServerID]
	r.ServerID, r.Metadata, r.ClientID, r.ClientSecretCiphertext, r.RegistrationKind = a.ServerID, a.Metadata, a.ClientID, a.ClientSecretCiphertext, a.RegistrationKind
	r.AccessCiphertext, r.RefreshCiphertext, r.ExpiresAt, r.Scopes = a.AccessCiphertext, a.RefreshCiphertext, a.ExpiresAt, a.Scopes
	f.rows[a.ServerID] = r
	return nil
}

func (f *oauthDBFake) MarkProjectMCPOAuthConnected(_ context.Context, a sqlc.MarkProjectMCPOAuthConnectedParams) (int64, error) {
	f.omu.Lock()
	defer f.omu.Unlock()
	r, ok := f.rows[a.ServerID]
	if !ok {
		return 0, nil
	}
	r.ConnectedBy = a.ConnectedBy
	f.rows[a.ServerID] = r
	return 1, nil
}

func (f *oauthDBFake) ClearProjectMCPOAuthTokens(_ context.Context, id pgtype.UUID) (int64, error) {
	f.omu.Lock()
	defer f.omu.Unlock()
	r, ok := f.rows[id]
	if !ok {
		return 0, nil
	}
	r.AccessCiphertext, r.RefreshCiphertext, r.ExpiresAt, r.ConnectedBy = nil, nil, pgtype.Timestamptz{}, pgtype.Text{}
	f.rows[id] = r
	return 1, nil
}

func (f *oauthDBFake) ForceProjectMCPServerStatus(_ context.Context, a sqlc.ForceProjectMCPServerStatusParams) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.memMCPStore.rows {
		if r := &f.memMCPStore.rows[i]; r.ID == a.ID && r.ProjectID == a.ProjectID {
			r.Status, r.StatusDetail = a.Status, a.StatusDetail
			return 1, nil
		}
	}
	return 0, nil
}

// inRealm reports whether r is in the realm the two params name: project_id
// and organization_id compared as IS NOT DISTINCT FROM, and never a personal
// server.
func inRealm(r sqlc.ProjectMcpServer, project, org pgtype.UUID) bool {
	return r.ProjectID == project && r.OrganizationID == org && !r.OwnerUserID.Valid
}

func (f *oauthDBFake) GetMCPServerInRealm(_ context.Context, a sqlc.GetMCPServerInRealmParams) (sqlc.GetMCPServerInRealmRow, error) {
	f.mu.Lock()
	rows := append([]sqlc.ProjectMcpServer(nil), f.memMCPStore.rows...)
	f.mu.Unlock()
	f.omu.Lock()
	defer f.omu.Unlock()
	for _, r := range rows {
		if r.ID == a.ID && inRealm(r, a.ProjectID, a.OrganizationID) {
			o := f.rows[a.ID]
			return sqlc.GetMCPServerInRealmRow{ProjectMcpServer: r, OauthConnected: o.AccessCiphertext != nil, ClientSecretSet: o.ClientSecretCiphertext != nil}, nil
		}
	}
	return sqlc.GetMCPServerInRealmRow{}, pgx.ErrNoRows
}

func (f *oauthDBFake) ForceMCPServerStatusInRealm(_ context.Context, a sqlc.ForceMCPServerStatusInRealmParams) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.memMCPStore.rows {
		if r := &f.memMCPStore.rows[i]; r.ID == a.ID && inRealm(*r, a.ProjectID, a.OrganizationID) {
			r.Status, r.StatusDetail = a.Status, a.StatusDetail
			return 1, nil
		}
	}
	return 0, nil
}

func (f *oauthDBFake) status(id pgtype.UUID) (string, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.memMCPStore.rows {
		if r.ID == id {
			return r.Status, r.StatusDetail
		}
	}
	return "", ""
}

// mutexLocker is a per-server in-process lock.
type mutexLocker struct {
	mu    sync.Mutex
	locks map[pgtype.UUID]*sync.Mutex
	// onLock, when set, runs once, before the next Lock is taken (a test's
	// way of changing the world between a handler's early reads and its locked ones).
	onLock func()
}

func (l *mutexLocker) Lock(_ context.Context, id pgtype.UUID) (func(), error) {
	l.mu.Lock()
	if h := l.onLock; h != nil {
		l.onLock = nil
		l.mu.Unlock()
		h()
		l.mu.Lock()
	}
	if l.locks == nil {
		l.locks = map[pgtype.UUID]*sync.Mutex{}
	}
	m, ok := l.locks[id]
	if !ok {
		m = &sync.Mutex{}
		l.locks[id] = m
	}
	l.mu.Unlock()
	m.Lock()
	return m.Unlock, nil
}

// fakeOAuthHost is one compliant host that is both the MCP resource server
// (401 with resource_metadata) and its authorization server.
type fakeOAuthHost struct {
	*httptest.Server
	mu          sync.Mutex
	dynamic     bool
	scopes      []string
	registry    map[string]bool
	codes       map[string]string // code -> challenge
	refresh     map[string]bool
	seq         int
	asked       []url.Values // authorize queries
	revoked     []string
	failRefresh int
	regs        int
	// regRedirects are the redirect_uris of each registration, in order;
	// codeRedirect the redirect_uri each code was issued for (RFC 6749 4.1.3
	// requires the exchange to present the same one).
	regRedirects [][]string
	codeRedirect map[string]string
	// regRefuse, when set, is the body /register answers with a 400.
	regRefuse string
	// accepted are the access tokens the resource server honours; seenTokens
	// the ones it served.
	accepted   map[string]bool
	seenTokens []string
}

const fakeAccessPrefix = "at-fake-"

func newFakeOAuthHost(t *testing.T) *fakeOAuthHost {
	h := &fakeOAuthHost{dynamic: true, scopes: []string{"mcp:read", "mcp:write"}, accepted: map[string]bool{}, registry: map[string]bool{}, codes: map[string]string{}, codeRedirect: map[string]string{}, refresh: map[string]bool{}}
	mux := http.NewServeMux()
	h.Server = httptest.NewServer(mux)
	t.Cleanup(h.Close)
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		ok := h.accepted[tok]
		if ok {
			h.seenTokens = append(h.seenTokens, tok)
		}
		h.mu.Unlock()
		if ok {
			b, _ := io.ReadAll(r.Body)
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			_ = json.Unmarshal(b, &req)
			if len(req.ID) == 0 {
				w.WriteHeader(202)
				return
			}
			result := `{}`
			switch req.Method {
			case "tools/list":
				result = `{"tools":[{"name":"echo","inputSchema":{"type":"object"}}]}`
			case "tools/call":
				result = `{"content":[{"type":"text","text":"pong"}]}`
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, req.ID, result)
			return
		}
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource/mcp"`, h.URL))
		w.WriteHeader(401)
	})
	mux.HandleFunc("/.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"resource": h.URL + "/mcp", "authorization_servers": []string{h.URL}, "scopes_supported": h.scopes})
	})
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		m := map[string]any{"issuer": h.URL, "authorization_endpoint": h.URL + "/authorize", "token_endpoint": h.URL + "/token",
			"revocation_endpoint": h.URL + "/revoke", "code_challenge_methods_supported": []string{"S256"},
			"token_endpoint_auth_methods_supported": []string{"none", "client_secret_basic"}}
		if h.dynamic {
			m["registration_endpoint"] = h.URL + "/register"
		}
		json.NewEncoder(w).Encode(m)
	})
	mux.HandleFunc("/register", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.regRefuse != "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(400)
			io.WriteString(w, h.regRefuse)
			return
		}
		h.regs++
		var reg struct {
			RedirectURIs []string `json:"redirect_uris"`
		}
		_ = json.NewDecoder(r.Body).Decode(&reg)
		h.regRedirects = append(h.regRedirects, reg.RedirectURIs)
		id := fmt.Sprintf("dyn-%d", h.regs)
		h.registry[id] = true
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(map[string]any{"client_id": id, "token_endpoint_auth_method": "none"})
	})
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		q := r.URL.Query()
		h.asked = append(h.asked, q)
		if !h.registry[q.Get("client_id")] {
			http.Error(w, "unknown client", 400)
			return
		}
		h.seq++
		code := fmt.Sprintf("code-%d", h.seq)
		h.codes[code] = q.Get("code_challenge")
		h.codeRedirect[code] = q.Get("redirect_uri")
		http.Redirect(w, r, q.Get("redirect_uri")+"?code="+code+"&state="+url.QueryEscape(q.Get("state")), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		r.ParseForm()
		bad := func(s int) {
			w.WriteHeader(s)
			json.NewEncoder(w).Encode(map[string]any{"error": "invalid_grant", "error_description": "LEAK " + r.PostForm.Get("code")})
		}
		switch r.PostForm.Get("grant_type") {
		case "authorization_code":
			ch, ok := h.codes[r.PostForm.Get("code")]
			delete(h.codes, r.PostForm.Get("code"))
			if !ok || mcpauth.Challenge(r.PostForm.Get("code_verifier")) != ch || h.codeRedirect[r.PostForm.Get("code")] != r.PostForm.Get("redirect_uri") {
				bad(400)
				return
			}
		case "refresh_token":
			if h.failRefresh != 0 {
				bad(h.failRefresh)
				return
			}
			if !h.refresh[r.PostForm.Get("refresh_token")] {
				bad(400)
				return
			}
			delete(h.refresh, r.PostForm.Get("refresh_token"))
		}
		h.seq++
		rt := fmt.Sprintf("rt-fake-%d", h.seq)
		h.refresh[rt] = true
		h.accepted[fmt.Sprintf("%s%d", fakeAccessPrefix, h.seq)] = true
		json.NewEncoder(w).Encode(map[string]any{"access_token": fmt.Sprintf("%s%d", fakeAccessPrefix, h.seq), "token_type": "Bearer", "expires_in": 3600, "refresh_token": rt})
	})
	mux.HandleFunc("/revoke", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		r.ParseForm()
		h.revoked = append(h.revoked, r.PostForm.Get("token"))
	})
	return h
}

// expire marks the stored access token as expired, so the next use refreshes.
func (r *oauthRig) expire() {
	row := r.db.rows[r.srv]
	row.ExpiresAt = pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), Valid: true}
	r.db.rows[r.srv] = row
}
