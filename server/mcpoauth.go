package server

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/mcpauth"
	"github.com/andrewmyhre/huddle/mcpclient"
	"github.com/andrewmyhre/huddle/secretbox"
)

// MCP OAuth (IMM-2674, epic IMM-2672). The routes that connect a project's
// MCP server to its authorization server, the sealed store behind mcpauth,
// and the credentials the server-side MCP client (IMM-2675) calls with.
//
// A connection is shared by the project: whoever connects it, every member's
// sessions act as that person. Connecting needs ProjectMCPServers: Patch and
// disconnecting Delete, a Project Manager's.
//
// Secrets. The access token, the refresh token and the client secret are
// sealed with secretbox, the server's id and the column's name as additional
// data, so a ciphertext moved to another server or another column does not
// open. No route returns one, no log line carries one, and an error shown to
// a caller is one of a fixed set of texts: never a remote body, a url with a
// query, or an error string that came from the network.
//
// The pending sign-in is a record in core's session store (Redis-backed),
// under an unguessable state (the record's id, single use, 10 minutes), bound
// to the user, project and server that started it, and carrying the PKCE
// verifier. core exposes no other Redis client to the app, so the record sits
// in the session store's keyspace with no "sub" field, which core reads as
// "not a session": it cannot be presented as a login. The callback looks at
// the record (Get) before it takes it (Take, a GETDEL), so a state that is
// somebody's session id is not consumed; it then takes it before anything
// else is checked, so a replay, or a wrong user, burns it.
//
// Concurrency. A server's row is read-modify-written by a connect, a
// disconnect, a new client, a refresh and a sign-in finishing. Each takes the
// server's lock (MCPOAuthLocker, a Postgres advisory lock behind a per-server
// in-process lock) around its read and write, so none loses another's update
// and a refresh in flight cannot bring back tokens a disconnect just dropped.
//
// Network. Every request mcpauth makes goes through mcpclient.SafeTransport:
// the name is resolved through LookupMCPHost, every address is checked with
// CheckMCPAddr, and the checked address is dialled itself, so neither a
// private address nor a rebinding answer is ever connected to.

// The paths of the OAuth routes.
const (
	// MCPOAuthCallbackPath is the browser route the authorization server
	// redirects back to. The ingress already routes /api/v1.
	MCPOAuthCallbackPath = APIPrefix + "/mcp/oauth/callback"
	// ProjectMCPServerConnectPath, ...DisconnectPath and ...OAuthClientPath
	// are the per-server routes.
	ProjectMCPServerConnectPath     = ProjectMCPServerPath + "/connect"
	ProjectMCPServerDisconnectPath  = ProjectMCPServerPath + "/disconnect"
	ProjectMCPServerOAuthClientPath = ProjectMCPServerPath + "/oauth-client"
)

const (
	// mcpOAuthStateTTL is how long a started sign-in may take.
	mcpOAuthStateTTL = 10 * time.Minute
	// mcpOAuthKind marks a pending-sign-in record in the shared store.
	mcpOAuthKind = "mcp_oauth"
	// mcpOAuthRevokeTimeout bounds the best-effort revoke on delete.
	mcpOAuthRevokeTimeout = 10 * time.Second
	// maxMCPClientID and maxMCPClientSecret bound a manual client.
	maxMCPClientID     = 512
	maxMCPClientSecret = 2048
	// maxMCPScope bounds a requested scope string.
	maxMCPScope = 1024
	// mcpOAuthAADVersion versions the additional data of the sealed columns.
	mcpOAuthAADVersion = "huddle-go/mcp-oauth/v1:"
)

// MCPOAuthStateStore keeps pending sign-ins: Create stores a record under a
// fresh unguessable id for ttl, Take returns and deletes it in one step. It
// is core's SessionStore, which *redis.Store implements.
type MCPOAuthStateStore interface {
	Create(ctx context.Context, ttl time.Duration, data map[string]string) (string, error)
	Get(ctx context.Context, id string) (map[string]string, error)
	Take(ctx context.Context, id string) (map[string]string, error)
}

// mcpOAuthDB is what the OAuth routes read and write. *sqlc.Queries is it.
type mcpOAuthDB interface {
	GetProjectMCPServer(ctx context.Context, arg sqlc.GetProjectMCPServerParams) (sqlc.GetProjectMCPServerRow, error)
	GetProjectMCPOAuth(ctx context.Context, serverID pgtype.UUID) (sqlc.ProjectMcpOauth, error)
	UpsertProjectMCPOAuth(ctx context.Context, arg sqlc.UpsertProjectMCPOAuthParams) error
	MarkProjectMCPOAuthConnected(ctx context.Context, arg sqlc.MarkProjectMCPOAuthConnectedParams) (int64, error)
	ClearProjectMCPOAuthTokens(ctx context.Context, serverID pgtype.UUID) (int64, error)
	ForceProjectMCPServerStatus(ctx context.Context, arg sqlc.ForceProjectMCPServerStatusParams) (int64, error)
	GetProject(ctx context.Context, id pgtype.UUID) (sqlc.Project, error)
	// The two reads and writes of a server of the organization and install
	// tiers (IMM-2742); the project tier keeps its own pair above.
	GetMCPServerInRealm(ctx context.Context, arg sqlc.GetMCPServerInRealmParams) (sqlc.GetMCPServerInRealmRow, error)
	ForceMCPServerStatusInRealm(ctx context.Context, arg sqlc.ForceMCPServerStatusInRealmParams) (int64, error)
}

// MCPOAuthLocker serialises refreshes of one server across API pods.
type MCPOAuthLocker interface {
	Lock(ctx context.Context, server pgtype.UUID) (unlock func(), err error)
}

// MCPOAuthAPI serves the OAuth routes and gives the MCP proxy its credentials.
type MCPOAuthAPI struct {
	db          mcpOAuthDB
	box         *secretbox.Box
	states      MCPOAuthStateStore
	callbackURL string
	log         *zap.Logger
	client      *mcpauth.Client
	store       *mcpOAuthStore
	authz       Authorizer
	// clock is MCPOAuthConfig.Now, nil for time.Now (IMM-2708).
	clock func() time.Time
}

// MCPOAuthConfig is what NewMCPOAuthAPI needs. HTTP and AllowHTTP are for
// tests; production leaves them zero.
type MCPOAuthConfig struct {
	DB     mcpOAuthDB
	Box    *secretbox.Box
	States MCPOAuthStateStore
	Locker MCPOAuthLocker
	// CallbackURL is the absolute public url of MCPOAuthCallbackPath. Empty
	// switches connecting off (503).
	CallbackURL string
	Log         *zap.Logger
	// Authorizer re-checks ProjectMCPServers: Patch when a sign-in finishes. A
	// nil one denies every callback (fail closed).
	Authorizer Authorizer
	// HTTP, AllowHTTP and LookupHost are for tests. Nil HTTP gets
	// mcpclient.SafeTransport over LookupHost (nil is LookupMCPHost) and
	// CheckMCPAddr.
	HTTP       *http.Client
	AllowHTTP  bool
	LookupHost func(ctx context.Context, host string) ([]netip.Addr, error)
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// NewMCPOAuthAPI builds the OAuth routes' handlers. Every url mcpauth fetches
// goes through LookupMCPHost and CheckMCPAddr, the check the registry used
// on the server's own url, so discovery cannot be steered at a private host.
func NewMCPOAuthAPI(c MCPOAuthConfig) (*MCPOAuthAPI, error) {
	log := c.Log
	if log == nil {
		log = zap.NewNop()
	}
	a := &MCPOAuthAPI{db: c.DB, box: c.Box, states: c.States, callbackURL: c.CallbackURL, authz: c.Authorizer, clock: c.Now,
		log: log.With(zap.String("scope", "mcp_oauth"))}
	lookup := c.LookupHost
	if lookup == nil {
		lookup = LookupMCPHost
	}
	hc := c.HTTP
	if hc == nil && !c.AllowHTTP {
		hc = &http.Client{Transport: mcpclient.SafeTransport(mcpclient.Options{CheckAddr: CheckMCPAddr, LookupHost: lookup})}
	}
	store := &mcpOAuthStore{db: c.DB, box: c.Box, locker: c.Locker}
	cl, err := mcpauth.New(mcpauth.Options{
		Store: store, HTTP: hc, AllowHTTP: c.AllowHTTP, ClientName: "Huddle", Now: c.Now,
		CheckURL: func(u *url.URL) error { return checkMCPAuthURL(context.Background(), u, c.AllowHTTP, lookup) },
	})
	if err != nil {
		return nil, err
	}
	a.client, a.store = cl, store
	return a, nil
}

// checkMCPAuthURL is mcpauth's SSRF hook: an IP literal is checked as it
// stands, a name is resolved and every address checked, so a url is refused
// early with a reason; the dial itself is checked again by the transport.
// allowHTTP skips it entirely (tests dial 127.0.0.1).
func checkMCPAuthURL(ctx context.Context, u *url.URL, allowHTTP bool, lookup func(context.Context, string) ([]netip.Addr, error)) error {
	if allowHTTP {
		return nil
	}
	host := u.Hostname()
	if addr, err := netip.ParseAddr(host); err == nil {
		return CheckMCPAddr(addr)
	}
	lctx, cancel := context.WithTimeout(ctx, mcpDNSTimeout)
	defer cancel()
	addrs, err := lookup(lctx, strings.ToLower(host))
	if err != nil || len(addrs) == 0 {
		return errors.New("the host could not be resolved")
	}
	for _, a := range addrs {
		if err := CheckMCPAddr(a); err != nil {
			return err
		}
	}
	return nil
}

// ---- the sealed store -----------------------------------------------------

// mcpOAuthMeta is the non-secret part of a mcpauth.State, kept in the row's
// metadata column.
type mcpOAuthMeta struct {
	Resource              string   `json:"resource,omitempty"`
	Issuer                string   `json:"issuer,omitempty"`
	AuthorizationEndpoint string   `json:"authorization_endpoint,omitempty"`
	TokenEndpoint         string   `json:"token_endpoint,omitempty"`
	RevocationEndpoint    string   `json:"revocation_endpoint,omitempty"`
	RedirectURI           string   `json:"redirect_uri,omitempty"`
	Scope                 string   `json:"scope,omitempty"`
	ScopesSupported       []string `json:"scopes_supported,omitempty"`
	AuthMethod            string   `json:"auth_method,omitempty"`
}

// mcpOAuthAAD binds a ciphertext to its server and its column.
func mcpOAuthAAD(server pgtype.UUID, column string) []byte {
	b := make([]byte, 0, len(mcpOAuthAADVersion)+16+1+len(column))
	b = append(b, mcpOAuthAADVersion...)
	b = append(b, server.Bytes[:]...)
	b = append(b, ':')
	return append(b, column...)
}

// mcpOAuthStore is mcpauth.Store over project_mcp_oauth.
type mcpOAuthStore struct {
	db     mcpOAuthDB
	box    *secretbox.Box
	locker MCPOAuthLocker
}

func parseMCPServerUUID(id string) (pgtype.UUID, error) {
	var u pgtype.UUID
	if err := u.Scan(id); err != nil || !u.Valid {
		return u, errors.New("mcpoauth: bad server id")
	}
	return u, nil
}

func (s *mcpOAuthStore) Load(ctx context.Context, serverID string) (*mcpauth.State, error) {
	id, err := parseMCPServerUUID(serverID)
	if err != nil {
		return nil, err
	}
	row, err := s.db.GetProjectMCPOAuth(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, mcpauth.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("mcpoauth: read the connection: %w", err)
	}
	var m mcpOAuthMeta
	if err := json.Unmarshal(row.Metadata, &m); err != nil {
		return nil, errors.New("mcpoauth: the connection's metadata is damaged")
	}
	st := &mcpauth.State{
		Resource: m.Resource, Issuer: m.Issuer, AuthorizationEndpoint: m.AuthorizationEndpoint,
		TokenEndpoint: m.TokenEndpoint, RevocationEndpoint: m.RevocationEndpoint, RedirectURI: m.RedirectURI,
		Scope: m.Scope, ScopesSupported: m.ScopesSupported, AuthMethod: m.AuthMethod,
		ClientID: row.ClientID.String, Dynamic: row.RegistrationKind.String == "dynamic",
	}
	if row.ExpiresAt.Valid {
		st.Expiry = row.ExpiresAt.Time
	}
	open := func(ct []byte, column string) (string, error) {
		if len(ct) == 0 {
			return "", nil
		}
		p, err := s.box.Open(ct, mcpOAuthAAD(id, column))
		if err != nil {
			return "", fmt.Errorf("mcpoauth: the stored %s does not open", column)
		}
		return string(p), nil
	}
	if st.ClientSecret, err = open(row.ClientSecretCiphertext, "client_secret"); err != nil {
		return nil, err
	}
	if st.AccessToken, err = open(row.AccessCiphertext, "access_token"); err != nil {
		return nil, err
	}
	if st.RefreshToken, err = open(row.RefreshCiphertext, "refresh_token"); err != nil {
		return nil, err
	}
	return st, nil
}

func (s *mcpOAuthStore) Save(ctx context.Context, serverID string, st *mcpauth.State) error {
	id, err := parseMCPServerUUID(serverID)
	if err != nil {
		return err
	}
	meta, err := json.Marshal(mcpOAuthMeta{
		Resource: st.Resource, Issuer: st.Issuer, AuthorizationEndpoint: st.AuthorizationEndpoint,
		TokenEndpoint: st.TokenEndpoint, RevocationEndpoint: st.RevocationEndpoint, RedirectURI: st.RedirectURI,
		Scope: st.Scope, ScopesSupported: st.ScopesSupported, AuthMethod: st.AuthMethod,
	})
	if err != nil {
		return err
	}
	seal := func(v, column string) ([]byte, error) {
		if v == "" {
			return nil, nil
		}
		ct, err := s.box.Seal([]byte(v), mcpOAuthAAD(id, column))
		if err != nil {
			return nil, errors.New("mcpoauth: could not seal a secret")
		}
		return ct, nil
	}
	p := sqlc.UpsertProjectMCPOAuthParams{ServerID: id, Metadata: meta, Scopes: strings.Fields(st.Scope)}
	if p.ClientSecretCiphertext, err = seal(st.ClientSecret, "client_secret"); err != nil {
		return err
	}
	if p.AccessCiphertext, err = seal(st.AccessToken, "access_token"); err != nil {
		return err
	}
	if p.RefreshCiphertext, err = seal(st.RefreshToken, "refresh_token"); err != nil {
		return err
	}
	if st.ClientID != "" {
		p.ClientID = pgtype.Text{String: st.ClientID, Valid: true}
		kind := "manual"
		if st.Dynamic {
			kind = "dynamic"
		}
		p.RegistrationKind = pgtype.Text{String: kind, Valid: true}
	}
	if !st.Expiry.IsZero() {
		p.ExpiresAt = pgtype.Timestamptz{Time: st.Expiry, Valid: true}
	}
	if err := s.db.UpsertProjectMCPOAuth(ctx, p); err != nil {
		return fmt.Errorf("mcpoauth: store the connection: %w", err)
	}
	return nil
}

func (s *mcpOAuthStore) Delete(ctx context.Context, serverID string) error {
	id, err := parseMCPServerUUID(serverID)
	if err != nil {
		return err
	}
	_, err = s.db.ClearProjectMCPOAuthTokens(ctx, id)
	return err
}

func (s *mcpOAuthStore) Lock(ctx context.Context, serverID string) (func(), error) {
	id, err := parseMCPServerUUID(serverID)
	if err != nil {
		return nil, err
	}
	if s.locker == nil {
		return nil, errors.New("mcpoauth: no refresh lock is configured")
	}
	return s.locker.Lock(ctx, id)
}

// ---- tokens for the MCP proxy ---------------------------------------------

// AccessToken and Refresh make MCPOAuthAPI the MCPOAuthTokens of MCPStore
// (IMM-2675): the store's credentials send the Bearer header, ask for the
// token before each call and for a refresh after a 401, and the proxy writes
// the status that follows (needs_auth with refresh_failed for a grant that
// cannot be renewed). One path: mcpauth's client, under the refresh lock.

// AccessToken is the server's current token, refreshed shortly before it
// expires. A dead grant is mcpauth.ErrNeedsAuth, a passing failure
// mcpauth.ErrRefreshUnavailable.
func (a *MCPOAuthAPI) AccessToken(ctx context.Context, serverID string) (string, error) {
	tok, err := a.client.AccessToken(ctx, serverID)
	a.noteTokenError(serverID, err)
	return tok, err
}

// Refresh renews the token the server rejected with a 401. If another call
// already did, that newer token is returned.
func (a *MCPOAuthAPI) Refresh(ctx context.Context, serverID, rejected string) (string, error) {
	tok, err := a.client.Refresh(ctx, serverID, rejected)
	a.noteTokenError(serverID, err)
	return tok, err
}

// noteTokenError logs a failure that is neither a dead grant nor a passing
// authorization-server failure: a lock or database error, a context error, or
// a stored secret that does not open (the credentials key changed, or a row
// was moved: an operator's problem, not the user's). MCPStore maps all of
// them to "try again later", which writes no status, so this log is how they
// are seen. The errors are fixed texts: no token, secret or response body.
func (a *MCPOAuthAPI) noteTokenError(serverID string, err error) {
	if err == nil || errors.Is(err, mcpauth.ErrNeedsAuth) || errors.Is(err, mcpauth.ErrRefreshUnavailable) {
		return
	}
	a.log.Warn("MCP OAuth token unavailable; the server's status is left alone", zap.String("server", serverID), zap.Error(err))
}

var _ MCPOAuthTokens = (*MCPOAuthAPI)(nil)

// setStatus writes the server's status and its fixed detail text after a
// user's own action (connect, disconnect, a new client): their intent, so it
// is not the proxy's compare-and-set.
func (a *MCPOAuthAPI) setStatus(ctx context.Context, realm mcpRealm, srv pgtype.UUID, status string, kind MCPDetailKind) {
	var err error
	if realm.tier == MCPTierProject {
		_, err = a.db.ForceProjectMCPServerStatus(ctx, sqlc.ForceProjectMCPServerStatusParams{
			ID: srv, ProjectID: realm.project, Status: status, StatusDetail: kind.Text()})
	} else {
		_, err = a.db.ForceMCPServerStatusInRealm(ctx, sqlc.ForceMCPServerStatusInRealmParams{
			ID: srv, ProjectID: realm.project, OrganizationID: realm.org, OwnerUserID: realm.ownerUser(),
			Status: status, StatusDetail: kind.Text()})
	}
	if err != nil {
		a.log.Warn("set MCP server status failed", zap.String("server", uuidString(srv)), zap.Error(err))
	}
}

// getServer is the server of realm with its connection flags: found only in
// its own realm, so another realm's id is 404.
func (a *MCPOAuthAPI) getServer(ctx context.Context, realm mcpRealm, srv pgtype.UUID) (sqlc.ProjectMcpServer, bool, bool, error) {
	if realm.tier == MCPTierProject {
		r, err := a.db.GetProjectMCPServer(ctx, sqlc.GetProjectMCPServerParams{ProjectID: realm.project, ID: srv})
		return r.ProjectMcpServer, r.OauthConnected, r.ClientSecretSet, err
	}
	r, err := a.db.GetMCPServerInRealm(ctx, sqlc.GetMCPServerInRealmParams{ID: srv, ProjectID: realm.project, OrganizationID: realm.org, OwnerUserID: realm.ownerUser()})
	return r.ProjectMcpServer, r.OauthConnected, r.ClientSecretSet, err
}

// RevokeAndHold is the registry's MCPOAuthRevoker: it takes the server's
// lock, asks revoke whether the write drops the connection (under the lock),
// revokes the server's tokens at the authorization server if so (best effort,
// a failure is logged), and returns the lock's release without calling it.
// The registry drops the row in its own transaction and then releases, so a
// refresh or sign-in cannot rewrite the row in between. The lock is taken
// once: the revoke runs on revokeLocked, not on Revoke.
func (a *MCPOAuthAPI) RevokeAndHold(ctx context.Context, project, srv pgtype.UUID, revoke func(context.Context) (bool, error)) (func(), error) {
	unlock, err := a.store.Lock(ctx, uuidString(srv))
	if err != nil {
		return nil, err
	}
	drop, err := revoke(ctx)
	if err != nil {
		unlock()
		return nil, err
	}
	if drop {
		a.revokeLocked(ctx, project, srv)
	}
	return unlock, nil
}

// Revoke revokes the server's tokens at the authorization server, best
// effort, under the lock, and lets go of it. A failure is logged and never
// blocks the caller.
func (a *MCPOAuthAPI) Revoke(ctx context.Context, project, srv pgtype.UUID) {
	if err := a.withLock(ctx, srv, func() error { a.revokeLocked(ctx, project, srv); return nil }); err != nil {
		a.log.Warn("revoking an MCP server's tokens skipped: the lock was not taken",
			zap.String("project", uuidString(project)), zap.String("server", uuidString(srv)))
	}
}

// revokeLocked is Revoke for a caller that holds the server's lock.
func (a *MCPOAuthAPI) revokeLocked(ctx context.Context, project, srv pgtype.UUID) {
	ctx, cancel := context.WithTimeout(ctx, mcpOAuthRevokeTimeout)
	defer cancel()
	if err := a.client.Revoke(ctx, uuidString(srv)); err != nil {
		a.log.Warn("revoking an MCP server's tokens failed; they were dropped locally",
			zap.String("project", uuidString(project)), zap.String("server", uuidString(srv)), zap.Error(err))
	}
}

// ---- routes ---------------------------------------------------------------

// ConnectProjectMCPServerInput is the request of POST .../connect.
type ConnectProjectMCPServerInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	ServerID  string `path:"serverID" format:"uuid" doc:"The server's id."`
	Body      struct {
		AllowWrite bool   `json:"allow_write,omitempty" doc:"Ask for every scope the authorization server offers, write scopes included. Off by default: the connection then asks for the offered scopes without any whose name contains \"write\"."`
		Scope      string `json:"scope,omitempty" doc:"Overrides the scope asked for, space separated. Empty uses the rule above."`
	}
}

// ConnectProjectMCPServerOutput is the response of POST .../connect.
type ConnectProjectMCPServerOutput struct {
	Body struct {
		AuthorizeURL string `json:"authorize_url" doc:"Where to send the browser to sign in. Single use; valid for expires_in seconds."`
		ExpiresIn    int    `json:"expires_in" doc:"Seconds the sign-in may take."`
	}
}

func errMCPOAuthOff() error {
	return huma.Error503ServiceUnavailable("connecting MCP servers is not configured on this deployment")
}

// mcpDefaultScope is the scope a connection asks for: override when set;
// otherwise what the server offers, without any "write" scope unless
// allowWrite. Nothing offered means no scope parameter.
func mcpDefaultScope(offered []string, allowWrite bool, override string) string {
	if override != "" {
		return override
	}
	var out []string
	for _, s := range offered {
		if !allowWrite && strings.Contains(strings.ToLower(s), "write") {
			continue
		}
		out = append(out, s)
	}
	return strings.Join(out, " ")
}

func validMCPScope(s string) bool {
	if len(s) > maxMCPScope {
		return false
	}
	for _, r := range s {
		// RFC 6749 section 3.3: scope-token = 1*( %x21 / %x23-5B / %x5D-7E ), space separated.
		if r != ' ' && (r < 0x21 || r > 0x7e || r == '"' || r == '\\') {
			return false
		}
	}
	return true
}

func (a *MCPOAuthAPI) ready() bool {
	return a != nil && a.states != nil && a.callbackURL != "" && a.box != nil
}

// readyFor is ready for a server's redirect choice: a loopback sign-in needs
// no callback address of the deployment's.
func (a *MCPOAuthAPI) readyFor(callback string) bool {
	if callback == MCPCallbackLoopback {
		return a != nil && a.states != nil && a.box != nil
	}
	return a.ready()
}

// projectRealm parses a project route's id into the project realm.
func projectRealmOf(rawProject string) (mcpRealm, error) {
	project, err := parseProjectID(rawProject)
	if err != nil {
		return mcpRealm{}, err
	}
	return projectMCPRealm(project), nil
}

// oauthServer reads the server and checks it is an oauth one of the realm.
func (a *MCPOAuthAPI) oauthServer(ctx context.Context, realm mcpRealm, rawServer string) (pgtype.UUID, sqlc.ProjectMcpServer, error) {
	var zero sqlc.ProjectMcpServer
	srv, err := parseServerID(rawServer)
	if err != nil {
		return srv, zero, err
	}
	row, _, _, err := a.getServer(ctx, realm, srv)
	if errors.Is(err, pgx.ErrNoRows) {
		return srv, zero, errNoSuchMCPServer()
	}
	if err != nil {
		return srv, zero, a.internal(ctx, "read MCP server", err)
	}
	if row.AuthKind != "oauth" {
		return srv, zero, huma.Error422UnprocessableEntity("only a server with auth_kind oauth is connected with a sign-in")
	}
	return srv, row, nil
}

// withLock runs fn holding the server's lock (see the header's Concurrency).
func (a *MCPOAuthAPI) withLock(ctx context.Context, srv pgtype.UUID, fn func() error) error {
	unlock, err := a.store.Lock(ctx, uuidString(srv))
	if err != nil {
		a.log.Warn("lock the MCP server failed", zap.String("server", uuidString(srv)), zap.Error(err))
		return huma.Error503ServiceUnavailable("the MCP server is busy; try again")
	}
	defer unlock()
	return fn()
}

func (a *MCPOAuthAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the MCP server store failed; try again")
}

// mcpauthFailure turns an mcpauth error into the response a caller sees: fixed
// text, never the error's own, which could name a remote host's answer.
func (a *MCPOAuthAPI) mcpauthFailure(ctx context.Context, what string, err error) error {
	var oe *mcpauth.OAuthError
	if errors.As(err, &oe) {
		// The refusal's own words, already stripped and capped by mcpauth. They
		// are logged as fields (the error's own text carries only status and
		// code), and one is shown to the owner below as plain text.
		a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)),
			zap.Int("oauth_status", oe.Status), zap.String("oauth_error", oe.Code),
			zap.String("oauth_error_description", oe.Description), zap.Error(err))
	} else {
		a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	}
	switch {
	case errors.Is(err, mcpauth.ErrNeedsManualClient):
		return mcpCodedError{Status: http.StatusConflict, Title: "Conflict", Code: "needs_manual_client",
			Detail: "this server has no dynamic client registration; set a client id and secret on it (PATCH .../oauth-client) and connect again"}
	case errors.Is(err, mcpauth.ErrBlockedURL):
		return huma.Error422UnprocessableEntity("the server's authorization endpoints are not public addresses")
	case oe != nil && oe.Description != "":
		return mcpCodedError{Status: http.StatusBadGateway, Title: "Bad Gateway",
			Detail: truncateChars(oe.Description, mcpOAuthDetailMax), Code: mcpCodeOAuthRefused, OAuthError: oe.Code}
	}
	return huma.Error502BadGateway("the server's sign-in could not be set up: its authorization metadata or registration was refused or unreachable")
}

// mcpCodedError is a problem response with a machine-readable code, for the
// one failure a UI must branch on.
type mcpCodedError struct {
	Status int    `json:"status"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
	Code   string `json:"code"`
	// OAuthError is the authorization server's own error code, when the
	// problem relays its refusal (mcpCodeOAuthRefused).
	OAuthError string `json:"oauth_error,omitempty"`
}

// mcpCodeOAuthRefused is the problem code of a 502 whose detail is the
// authorization server's own error_description, as plain text.
const mcpCodeOAuthRefused = "oauth_refused"

// mcpOAuthDetailMax is the most characters of that description in a problem.
const mcpOAuthDetailMax = 300

// truncateChars cuts s to at most n characters, ending in "..." when it cut.
func truncateChars(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-3]) + "..."
}

func (e mcpCodedError) Error() string  { return e.Detail }
func (e mcpCodedError) GetStatus() int { return e.Status }

// Connect is POST .../mcp-servers/{serverID}/connect.
func (a *MCPOAuthAPI) Connect(ctx context.Context, in *ConnectProjectMCPServerInput) (*ConnectProjectMCPServerOutput, error) {
	realm, err := projectRealmOf(in.ProjectID)
	if err != nil {
		return nil, err
	}
	return a.connect(ctx, realm, in.ServerID, in.Body.AllowWrite, in.Body.Scope)
}

// connect is Connect for any realm: the sign-in of the server's one shared
// connection. Who may start it is the route's permission (Patch on the
// realm's resource), checked again when the sign-in finishes.
func (a *MCPOAuthAPI) connect(ctx context.Context, realm mcpRealm, rawServer string, allowWrite bool, scopeOverride string) (*ConnectProjectMCPServerOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, errMCPCaller()
	}
	if a == nil || a.states == nil || a.box == nil {
		return nil, errMCPOAuthOff()
	}
	if !validMCPScope(scopeOverride) {
		return nil, huma.Error422UnprocessableEntity("scope may hold only space-separated printable scope tokens, up to 1024 bytes")
	}
	srv, row, err := a.oauthServer(ctx, realm, rawServer)
	if err != nil {
		return nil, err
	}
	id := uuidString(srv)
	callback := mcpCallbackOf(row.OauthCallback)
	if !a.readyFor(callback) {
		return nil, errMCPOAuthOff()
	}
	redirect := a.mcpRedirectFor(callback)
	// The read of the stored client, a registration and the scope write are
	// one step under the lock: a refresh or a disconnect cannot slip between
	// them and have its write overwritten by ours.
	err = a.withLock(ctx, srv, func() error {
		old, err := a.store.Load(ctx, id)
		if err != nil && !errors.Is(err, mcpauth.ErrNotFound) {
			return a.internal(ctx, "read MCP connection", err)
		}
		st := old
		if !mcpReusable(st, row.Url, redirect) {
			var manual *mcpauth.ManualClient
			if st != nil && !st.Dynamic && st.ClientID != "" {
				manual = &mcpauth.ManualClient{ClientID: st.ClientID, ClientSecret: st.ClientSecret}
			}
			if _, err := a.client.Setup(ctx, id, row.Url, redirect, "", manual); err != nil {
				return a.mcpauthFailure(ctx, "MCP sign-in setup", err)
			}
			if st, err = a.store.Load(ctx, id); err != nil {
				return a.internal(ctx, "read MCP connection", err)
			}
		}
		scope := mcpDefaultScope(st.ScopesSupported, allowWrite, scopeOverride)
		if scope != st.Scope {
			st.Scope = scope
			if err := a.store.Save(ctx, id, st); err != nil {
				return a.internal(ctx, "store MCP connection", err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	verifier, err := mcpauth.NewVerifier()
	if err != nil {
		return nil, a.internal(ctx, "mint verifier", err)
	}
	rec := realm.state()
	rec["kind"], rec["user"], rec["server"], rec["verifier"] = mcpOAuthKind, s.UserID, id, verifier
	rec["callback"], rec["exp"] = callback, strconv.FormatInt(a.now().Add(mcpOAuthStateTTL).Unix(), 10)
	state, err := a.states.Create(ctx, mcpOAuthStateTTL, rec)
	if err != nil {
		return nil, a.internal(ctx, "store sign-in state", err)
	}
	authURL, err := a.client.BuildAuthURL(ctx, id, state, verifier)
	if err != nil {
		return nil, a.mcpauthFailure(ctx, "MCP authorization url", err)
	}
	a.log.Info("MCP sign-in started", append(realm.logFields(), zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("project", uuidString(realm.project)), zap.String("server", id), zap.String("by", s.UserID))...)
	out := &ConnectProjectMCPServerOutput{}
	out.Body.AuthorizeURL = authURL
	out.Body.ExpiresIn = int(mcpOAuthStateTTL / time.Second)
	return out, nil
}

// mcpReusable reports whether a stored registration can serve another
// sign-in: it was made for this url and this callback and holds what
// authorizing needs. A reconnect then registers nothing new and leaves the
// old tokens in place until the new sign-in completes.
func mcpReusable(st *mcpauth.State, serverURL, callback string) bool {
	if st == nil || st.ClientID == "" || st.AuthorizationEndpoint == "" || st.TokenEndpoint == "" || st.RedirectURI != callback {
		return false
	}
	return mcpSameResource(st.Resource, serverURL)
}

func mcpSameResource(resource, serverURL string) bool {
	a, err1 := url.Parse(resource)
	b, err2 := url.Parse(serverURL)
	if err1 != nil || err2 != nil {
		return false
	}
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Host, b.Host) &&
		strings.TrimRight(a.Path, "/") == strings.TrimRight(b.Path, "/")
}

// MCPOAuthCallbackInput is the query the authorization server sends back.
type MCPOAuthCallbackInput struct {
	Code  string `query:"code" doc:"The authorization code."`
	State string `query:"state" doc:"The state the sign-in was started with."`
	Error string `query:"error" doc:"Set when the user refused or the authorization server failed."`
}

// MCPOAuthCallbackOutput is a redirect.
type MCPOAuthCallbackOutput struct {
	Status   int
	Location string `header:"Location"`
}

// Callback reasons: the only texts that leave the server in a redirect.
const (
	mcpReasonDenied   = "denied"
	mcpReasonExpired  = "expired"
	mcpReasonUser     = "user"
	mcpReasonServer   = "server"
	mcpReasonExchange = "exchange"
	mcpReasonFailed   = "failed"
)

// mcpSettingsURL is the edit page of the project on its MCP tab, with the
// outcome: mcp_result connected or error, mcp_server the server's name (when
// known) and mcp_error one of the fixed reasons.
func mcpSettingsURL(project, name, outcome, reason string) string {
	q := url.Values{}
	if project != "" {
		q.Set("edit", project)
		q.Set("tab", "mcp")
		if name != "" {
			q.Set("mcp_server", name)
		}
	}
	q.Set("mcp_result", outcome)
	if reason != "" {
		q.Set("mcp_error", reason)
	}
	return "/projects?" + q.Encode()
}

func redirectTo(loc string) *MCPOAuthCallbackOutput {
	return &MCPOAuthCallbackOutput{Status: http.StatusFound, Location: loc}
}

// Callback is GET /api/v1/mcp/oauth/callback. It always redirects.
func (a *MCPOAuthAPI) Callback(ctx context.Context, in *MCPOAuthCallbackInput) (*MCPOAuthCallbackOutput, error) {
	if !a.ready() {
		return redirectTo(mcpSettingsURL("", "", "error", mcpReasonFailed)), nil
	}
	if in.State == "" {
		return redirectTo(mcpSettingsURL("", "", "error", mcpReasonExpired)), nil
	}
	// The store holds sessions too, so look before taking: a state that is
	// not a pending sign-in (a session id, say) must not be consumed.
	peek, err := a.states.Get(ctx, in.State)
	if err != nil || peek["kind"] != mcpOAuthKind {
		return redirectTo(mcpSettingsURL("", "", "error", mcpReasonExpired)), nil
	}
	// Then taken, before anything else is checked: a replay, a wrong user
	// and a refusal all burn the record, and of two concurrent callers one wins.
	rec, err := a.states.Take(ctx, in.State)
	if err != nil || rec["kind"] != mcpOAuthKind {
		return redirectTo(mcpSettingsURL("", "", "error", mcpReasonExpired)), nil
	}
	srvID := rec["server"]
	// The realm the sign-in was started for: a record with no tier is a
	// project's. One that names a realm that does not parse is sent to the
	// plain error page, as an unknown state is.
	realm, realmOK := mcpRealmOfState(rec)
	// name is the server's name, known once the server is read; the state's
	// user is checked before that, so another user is told nothing of it.
	name := ""
	fail := func(reason string) (*MCPOAuthCallbackOutput, error) {
		if !realmOK {
			return redirectTo(mcpSettingsURL("", "", "error", reason)), nil
		}
		return redirectTo(realm.settingsURL(name, "error", reason)), nil
	}
	s, ok := SessionFromContext(ctx)
	if !ok || s.UserID != rec["user"] {
		return fail(mcpReasonUser)
	}
	// A loopback sign-in finishes by pasting, not here (IMM-2708).
	if rec["callback"] == MCPCallbackLoopback {
		return fail(mcpReasonFailed)
	}
	su, err2 := parseServerID(srvID)
	if !realmOK || err2 != nil {
		return fail(mcpReasonFailed)
	}
	row, _, _, err := a.getServer(ctx, realm, su)
	if err != nil || row.AuthKind != "oauth" {
		return fail(mcpReasonServer)
	}
	name = row.Name
	// The sign-in may have been started long ago by someone whose role has
	// since changed: the permission is checked again, now.
	if !a.mayPatch(ctx, s.UserID, realm) {
		return fail(mcpReasonDenied)
	}
	if in.Error != "" {
		// The code is the OAuth error code (access_denied, ...) and is not
		// echoed: the only distinction the user needs is "you refused".
		if in.Error == "access_denied" {
			return fail(mcpReasonDenied)
		}
		return fail(mcpReasonFailed)
	}
	err = a.client.Complete(ctx, mcpauth.Pending{ServerID: srvID, State: in.State, Verifier: rec["verifier"], RedirectURI: a.callbackURL}, in.State, in.Code)
	if err != nil {
		a.log.Warn("MCP sign-in failed", append(realm.logFields(), zap.String("request_id", RequestIDFromContext(ctx)),
			zap.String("server", srvID), zap.Error(err))...)
		if errors.Is(err, mcpauth.ErrRedirectChanged) {
			return fail(mcpReasonExpired)
		}
		if errors.Is(err, mcpauth.ErrBlockedURL) || errors.Is(err, mcpauth.ErrNotFound) {
			return fail(mcpReasonServer)
		}
		return fail(mcpReasonExchange)
	}
	if _, err := a.db.MarkProjectMCPOAuthConnected(ctx, sqlc.MarkProjectMCPOAuthConnectedParams{
		ServerID: su, ConnectedBy: pgtype.Text{String: s.UserID, Valid: true}}); err != nil {
		a.log.Warn("mark MCP connection failed", zap.String("server", srvID), zap.Error(err))
	}
	a.setStatus(ctx, realm, su, MCPStatusConnected, MCPDetailNone)
	a.log.Info("MCP server connected", append(realm.logFields(), zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("server", srvID), zap.String("by", s.UserID))...)
	return redirectTo(realm.settingsURL(name, "connected", "")), nil
}

// mayPatch reports whether sub holds the realm's Patch permission on its
// servers: ProjectMCPServers in the project, OrganizationMCPServers in the
// organization, InstallMCPServers globally. It fails closed: no authorizer, an
// unreadable project or an error is a no.
func (a *MCPOAuthAPI) mayPatch(ctx context.Context, sub string, realm mcpRealm) bool {
	if a.authz == nil {
		return false
	}
	var scope db.Scope
	switch realm.tier {
	case MCPTierProject:
		p, err := a.db.GetProject(ctx, realm.project)
		if err != nil {
			return false
		}
		scope = db.Scope{Project: uuidString(realm.project), Organization: organizationDomainOf(uuidString(p.OrganizationID))}
	case MCPTierOrganization:
		// The install organization is no organization to any caller (IMM-2726).
		if uuidString(realm.org) == db.InstallOrganizationID {
			return false
		}
		scope = db.Scope{Organization: organizationDomainOf(uuidString(realm.org))}
	case MCPTierInstall:
		scope = db.Scope{}
	case MCPTierPersonal:
		// A personal server is its owner's by subject, not by a permission:
		// the sign-in's user, checked against the session by the caller, is
		// the realm's owner, and getServer found the row only under that
		// subject.
		return realm.user != "" && realm.user == sub
	default:
		return false
	}
	perm := realm.permission()
	ok, err := a.authz.Authorize(sub, scope, string(perm.Resource), string(perm.Verb))
	return err == nil && ok
}

// Disconnect is POST .../mcp-servers/{serverID}/disconnect.
func (a *MCPOAuthAPI) Disconnect(ctx context.Context, in *ProjectMCPServerInput) (*ProjectMCPServerOutput, error) {
	realm, err := projectRealmOf(in.ProjectID)
	if err != nil {
		return nil, err
	}
	return a.disconnect(ctx, realm, in.ServerID)
}

// disconnect is Disconnect for any realm.
func (a *MCPOAuthAPI) disconnect(ctx context.Context, realm mcpRealm, rawServer string) (*ProjectMCPServerOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, errMCPCaller()
	}
	srv, _, err := a.oauthServer(ctx, realm, rawServer)
	if err != nil {
		return nil, err
	}
	project := realm.owner()
	// Revoke and drop under the lock: a refresh in flight finishes first, and
	// the next one finds no tokens, so none is brought back after the drop.
	err = a.withLock(ctx, srv, func() error {
		a.revokeLocked(ctx, project, srv)
		if _, err := a.db.ClearProjectMCPOAuthTokens(ctx, srv); err != nil {
			return a.internal(ctx, "drop MCP tokens", err)
		}
		a.setStatus(ctx, realm, srv, MCPStatusNeedsAuth, MCPDetailNotConnected)
		return nil
	})
	if err != nil {
		return nil, err
	}
	a.log.Info("MCP server disconnected", append(realm.logFields(), zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("server", uuidString(srv)), zap.String("by", s.UserID))...)
	return a.read(ctx, realm, srv)
}

// SetMCPOAuthClientInput is the request of PATCH .../oauth-client.
type SetMCPOAuthClientInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	ServerID  string `path:"serverID" format:"uuid" doc:"The server's id."`
	Body      struct {
		ClientID     string `json:"client_id" doc:"The OAuth client id registered with the authorization server by hand."`
		ClientSecret string `json:"client_secret,omitempty" doc:"Write-only: never returned. Absent for a public client."`
	}
}

// SetClient is PATCH .../mcp-servers/{serverID}/oauth-client.
func (a *MCPOAuthAPI) SetClient(ctx context.Context, in *SetMCPOAuthClientInput) (*ProjectMCPServerOutput, error) {
	realm, err := projectRealmOf(in.ProjectID)
	if err != nil {
		return nil, err
	}
	return a.setClient(ctx, realm, in.ServerID, in.Body.ClientID, in.Body.ClientSecret)
}

// setClient is SetClient for any realm.
func (a *MCPOAuthAPI) setClient(ctx context.Context, realm mcpRealm, rawServer, clientID, clientSecret string) (*ProjectMCPServerOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, errMCPCaller()
	}
	if !a.ready() {
		return nil, errMCPOAuthOff()
	}
	b := struct{ ClientID, ClientSecret string }{clientID, clientSecret}
	if !validMCPClient(b.ClientID, b.ClientSecret) {
		return nil, huma.Error422UnprocessableEntity("client_id is required, up to 512 bytes with no surrounding space; client_secret is up to 2048 bytes")
	}
	srv, row, err := a.oauthServer(ctx, realm, rawServer)
	if err != nil {
		return nil, err
	}
	project := realm.owner()
	// A new client invalidates tokens issued to the old one, so they go (after
	// a best-effort revoke, below); the endpoints discovery found are
	// re-found at the next connect.
	method := "none"
	if b.ClientSecret != "" {
		method = "client_secret_basic"
	}
	st := &mcpauth.State{Resource: row.Url, ClientID: b.ClientID, ClientSecret: b.ClientSecret, AuthMethod: method}
	err = a.withLock(ctx, srv, func() error {
		// The old tokens were issued to the old client: revoke them (best
		// effort) before they are dropped, so they are not left valid.
		a.revokeLocked(ctx, project, srv)
		if err := a.store.Save(ctx, uuidString(srv), st); err != nil {
			return a.internal(ctx, "store MCP client", err)
		}
		a.setStatus(ctx, realm, srv, MCPStatusNeedsAuth, MCPDetailNotConnected)
		return nil
	})
	if err != nil {
		return nil, err
	}
	a.log.Info("MCP manual client set", append(realm.logFields(), zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("server", uuidString(srv)), zap.String("by", s.UserID))...)
	return a.read(ctx, realm, srv)
}

func (a *MCPOAuthAPI) read(ctx context.Context, realm mcpRealm, srv pgtype.UUID) (*ProjectMCPServerOutput, error) {
	r, connected, secretSet, err := a.getServer(ctx, realm, srv)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchMCPServer()
	} else if err != nil {
		return nil, a.internal(ctx, "read MCP server", err)
	}
	out := &ProjectMCPServerOutput{}
	out.Body.Server = mcpServerOut(r, connected, secretSet)
	return out, nil
}

// pgMCPOAuthDB adds the pool-less pieces; *sqlc.Queries is the db.
var _ mcpOAuthDB = (*sqlc.Queries)(nil)

// NewPGMCPOAuthAPI builds the handlers over Postgres, the session-store states
// and a Postgres advisory-lock refresh lock. authz re-checks the permission
// when a sign-in finishes.
func NewPGMCPOAuthAPI(pool *pgxpool.Pool, box *secretbox.Box, states MCPOAuthStateStore, authz Authorizer, callbackURL string, log *zap.Logger) (*MCPOAuthAPI, error) {
	c := MCPOAuthConfig{Box: box, States: states, CallbackURL: callbackURL, Log: log, Authorizer: authz}
	if pool != nil {
		c.DB = sqlc.New(pool)
		c.Locker = NewPGMCPLocker(pool)
	}
	return NewMCPOAuthAPI(c)
}

// mcpLockWait bounds how long a lock may be waited for, in-process and in
// Postgres together.
const mcpLockWait = 30 * time.Second

// pgMCPLocker is the server's refresh lock: a session-level Postgres advisory
// lock on a connection held for the critical section, so refreshes across API
// pods serialise, and Postgres releases it if a pod dies.
//
// An in-process lock per server is taken first. Without it every waiter for a
// server would hold a pooled connection while it waited for Postgres, so
// enough of them (more than the pool has) would leave the holder with no
// connection for its own Load and Save, and nothing would ever finish. With
// it a pod has at most one connection spent on a server's lock, however many
// callers want it.
//
// A holder needs a second pooled connection for its own work inside the lock
// (a Load and a Save, or the registry's transaction), so holders of DIFFERENT
// servers could each take a lock connection and leave none for anyone's
// second one. slots is a process-wide cap on holders, max(1, pool max / 2):
// at most that many connections are spent on locks, so at least as many are
// free for the holders' own work. The wait for a slot is bounded by
// mcpLockWait with the rest of Lock, and a caller sees the same error as for
// a busy lock (the routes answer 503).
type pgMCPLocker struct {
	pool  *pgxpool.Pool
	mu    sync.Mutex
	sem   map[pgtype.UUID]chan struct{}
	slots chan struct{}
}

// NewPGMCPLocker returns the Postgres refresh lock over pool.
func NewPGMCPLocker(pool *pgxpool.Pool) MCPOAuthLocker {
	n := int(pool.Config().MaxConns) / 2
	if n < 1 {
		n = 1
	}
	return &pgMCPLocker{pool: pool, sem: map[pgtype.UUID]chan struct{}{}, slots: make(chan struct{}, n)}
}

func (l *pgMCPLocker) local(srv pgtype.UUID) chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	c, ok := l.sem[srv]
	if !ok {
		c = make(chan struct{}, 1)
		l.sem[srv] = c
	}
	return c
}

func (l *pgMCPLocker) Lock(ctx context.Context, srv pgtype.UUID) (func(), error) {
	ctx, cancel := context.WithTimeout(ctx, mcpLockWait)
	defer cancel()
	sem := l.local(srv)
	select {
	case sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	// The server's own lock is held first, so the slots are held by distinct
	// servers and a waiter for a busy server holds no slot.
	select {
	case l.slots <- struct{}{}:
	case <-ctx.Done():
		<-sem
		return nil, ctx.Err()
	}
	conn, err := l.pool.Acquire(ctx)
	if err != nil {
		<-l.slots
		<-sem
		return nil, err
	}
	key := int64(binary.BigEndian.Uint64(srv.Bytes[:8]))
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", key); err != nil {
		// The statement may still be queued or running in Postgres: it could
		// take the lock after we gave up. Closing the connection ends it, so
		// a lock can never be taken on behalf of nobody; releasing it to the
		// pool would hand that connection to the next caller still holding it.
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = conn.Hijack().Close(closeCtx)
		closeCancel()
		<-l.slots
		<-sem
		return nil, err
	}
	return func() {
		// A fresh context: the caller's may be done, and the lock must go.
		uctx, ucancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer ucancel()
		if _, err := conn.Exec(uctx, "SELECT pg_advisory_unlock($1)", key); err != nil {
			_ = conn.Hijack().Close(uctx) // closing the session releases the lock
		} else {
			conn.Release()
		}
		<-l.slots
		<-sem
	}, nil
}
