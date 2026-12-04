package server

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/mcpauth"
	"github.com/andrewmyhre/huddle/mcpclient"
)

// The MCP proxy's store and credentials (IMM-2675 Phase 2, epic IMM-2672):
// MCPServers over the project_mcp_servers table, and the credential each
// server's auth_kind asks for.
//
//   - none: no header.
//   - header: the project secret named header_secret_name, opened at each
//     call (never at launch, so a pod never holds it) and sent as header_name.
//     This is IMM-2679's behaviour, built here because it is the same few
//     lines as the other two kinds. A secret that does not exist is
//     mcpclient.ErrCredentialMissing; one that cannot be opened is
//     ErrNeedsAuth. Neither carries the value or the name in its text.
//   - oauth: tokens from IMM-2674's client through MCPOAuthTokens. Until it is
//     wired the store has none and every oauth call is ErrNeedsAuth.

// MCPOAuthTokens is the OAuth side (mcpauth.Client has these methods).
type MCPOAuthTokens interface {
	// AccessToken is the server's current token, refreshed shortly before it
	// expires.
	AccessToken(ctx context.Context, serverID string) (string, error)
	// Refresh renews the token rejected by the server with a 401.
	Refresh(ctx context.Context, serverID, rejected string) (string, error)
}

// MCPSecretOpener opens one project secret.
type MCPSecretOpener interface {
	// OpenSecret returns the value of the project's secret name, and false
	// when it has none of that name.
	OpenSecret(ctx context.Context, project pgtype.UUID, name string) (string, bool, error)
}

// mcpStoreQueries is the part of sqlc.Queries the store reads and writes.
type mcpStoreQueries interface {
	ListEffectiveProjectMCPServers(ctx context.Context, projectID pgtype.UUID) ([]sqlc.ListEffectiveProjectMCPServersRow, error)
	// ListProjectMCPToolSelections is the project's restricted servers
	// (IMM-2870); a server it does not list offers all its tools.
	ListProjectMCPToolSelections(ctx context.Context, projectID pgtype.UUID) ([]sqlc.ProjectMcpToolSelection, error)
	// ListProjectBuiltinToolSelections is the project's restricted built-in
	// servers (IMM-3001); a built-in it does not list offers all its tools.
	ListProjectBuiltinToolSelections(ctx context.Context, projectID pgtype.UUID) ([]sqlc.ProjectBuiltinToolSelection, error)
	SetProjectMCPServerStatus(ctx context.Context, arg sqlc.SetProjectMCPServerStatusParams) (int64, error)
	SetSharedMCPServerStatus(ctx context.Context, arg sqlc.SetSharedMCPServerStatusParams) (int64, error)
	// ListEnabledPersonalMCPServers and GetUsersBySubject: the personal tier
	// of a launch (IMM-2747).
	ListEnabledPersonalMCPServers(ctx context.Context, ownerUserID pgtype.Text) ([]sqlc.ProjectMcpServer, error)
	GetUsersBySubject(ctx context.Context, subjects []string) ([]sqlc.User, error)
}

// MCPStore implements MCPServers.
type MCPStore struct {
	q       mcpStoreQueries
	secrets MCPSecretOpener
	log     *zap.Logger

	mu    sync.RWMutex
	oauth MCPOAuthTokens
	// tierHeaders opens an organization or install server's sealed header
	// credential (IMM-2744); nil until WithTierHeaderSecrets.
	tierHeaders *MCPTierHeaderSecrets
}

// WithTierHeaderSecrets wires the sealed store of the organization and
// install tiers' header credentials and returns s. Without it those servers
// answer credential missing.
func (s *MCPStore) WithTierHeaderSecrets(t *MCPTierHeaderSecrets) *MCPStore {
	s.tierHeaders = t
	return s
}

// NewMCPStore returns the store. secrets may be nil (header servers then fail
// with ErrCredentialMissing); oauth may be nil until IMM-2674's client is
// wired (SetOAuth).
func NewMCPStore(q mcpStoreQueries, secrets MCPSecretOpener, log *zap.Logger) *MCPStore {
	if log == nil {
		log = zap.NewNop()
	}
	return &MCPStore{q: q, secrets: secrets, log: log}
}

// HasOAuth reports whether SetOAuth has been called.
func (s *MCPStore) HasOAuth() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.oauth != nil
}

// SetOAuth wires IMM-2674's token client. Until then every oauth server
// answers ErrNeedsAuth.
func (s *MCPStore) SetOAuth(t MCPOAuthTokens) {
	s.mu.Lock()
	s.oauth = t
	s.mu.Unlock()
}

// effectiveMCPServers is the one list a session's launch and the proxy both
// read (IMM-2743): the project's own servers, its organization's and the
// install's, the nearest tier winning a name, a server's own flag and the
// project's override both applied (ListEffectiveProjectMCPServers), and then
// personalShadow. A server not in it does not exist for the session, so
// another organization's, a personal one and a shadowed one cannot be named.
func (s *MCPStore) effectiveMCPServers(ctx context.Context, project pgtype.UUID) ([]sqlc.ListEffectiveProjectMCPServersRow, error) {
	rows, err := s.q.ListEffectiveProjectMCPServers(ctx, project)
	if err != nil {
		return nil, err
	}
	// The personal tier is the session's starter's alone, named by the run
	// (withMCPOwner), never by who is calling now. A list with no owner has
	// none, so a project's own launch list and a read of the registry never
	// see a personal row.
	var personal []sqlc.ProjectMcpServer
	if owner := mcpOwnerOf(ctx); owner != "" {
		if personal, err = s.q.ListEnabledPersonalMCPServers(ctx, pgtype.Text{String: owner, Valid: true}); err != nil {
			return nil, err
		}
	}
	return personalShadow(rows, personal), nil
}

// mcpOwnerKey carries the user whose personal servers a lookup may see.
type mcpOwnerKey struct{}

// withMCPOwner is ctx with starter as the owner whose personal servers
// MCPServer resolves (IMM-2747). It is the owner the run's launch decided on
// (sessionRun.mcpOwner: the starter when the launch attached their servers,
// empty when it withheld them), not whoever sent the message that launched
// the run and not the caller of a route.
// A starter that is no person (empty, or a project token) names no owner.
func withMCPOwner(ctx context.Context, starter string) context.Context {
	if starter == "" || strings.HasPrefix(starter, "token:") {
		return ctx
	}
	return context.WithValue(ctx, mcpOwnerKey{}, starter)
}

func mcpOwnerOf(ctx context.Context) string {
	s, _ := ctx.Value(mcpOwnerKey{}).(string)
	return s
}

// PersonalLaunch is the owner's enabled personal servers and the name the
// session's notices call the owner (IMM-2747): the user's name, else their
// email, else "its owner". It lists the owner's rows only; whether a session
// may have them is SessionAPI's decision (withMCPServers).
func (s *MCPStore) PersonalLaunch(ctx context.Context, owner string) (names []string, ownerName string, err error) {
	if owner == "" || strings.HasPrefix(owner, "token:") {
		return nil, "", nil
	}
	rows, err := s.q.ListEnabledPersonalMCPServers(ctx, pgtype.Text{String: owner, Valid: true})
	if err != nil {
		return nil, "", err
	}
	for _, r := range rows {
		if strings.HasPrefix(r.Name, mcpPersonalPrefix) {
			names = append(names, r.Name)
		}
	}
	if len(names) == 0 {
		return nil, "", nil
	}
	ownerName = "its owner"
	// A name that cannot be read is not worth failing a launch for.
	if us, uerr := s.q.GetUsersBySubject(ctx, []string{owner}); uerr == nil && len(us) == 1 {
		switch {
		case strings.TrimSpace(us[0].Name) != "":
			ownerName = strings.TrimSpace(us[0].Name)
		case strings.TrimSpace(us[0].Email) != "":
			ownerName = strings.TrimSpace(us[0].Email)
		}
	}
	return names, ownerName, nil
}

// personalShadow is the collision rule for the personal tier's my_ names
// (IMM-2743, for IMM-2747): a personal server's tools are mcp__my_<name>__,
// the same prefix as a project, organization or install server that was
// named my_<name> before the reservation (validateMCPServerName) reaches the
// routes, and the agent must see one server by that name. The personal
// server wins, and the shared one of that name is not listed, so a call is
// never sent to a shared server's connection by a name the user chose for
// their own account. A shared my_ server nobody's personal server collides
// with is listed as before, so setups that exist keep working. personal is
// the owner's servers (the personal tier, IMM-2746), already
// limited to the session's owner by the caller.
func personalShadow(rows []sqlc.ListEffectiveProjectMCPServersRow, personal []sqlc.ProjectMcpServer) []sqlc.ListEffectiveProjectMCPServersRow {
	if len(personal) == 0 {
		return rows
	}
	// A personal row without the prefix is one the table refuses; it is
	// ignored rather than allowed to shadow a shared server.
	var mine []sqlc.ProjectMcpServer
	own := make(map[string]bool, len(personal))
	for _, p := range personal {
		if strings.HasPrefix(p.Name, mcpPersonalPrefix) {
			mine = append(mine, p)
			own[p.Name] = true
		}
	}
	out := make([]sqlc.ListEffectiveProjectMCPServersRow, 0, len(rows)+len(mine))
	for _, r := range rows {
		if own[r.ProjectMcpServer.Name] {
			continue
		}
		out = append(out, r)
	}
	for _, p := range mine {
		out = append(out, sqlc.ListEffectiveProjectMCPServersRow{ProjectMcpServer: p, Tier: MCPTierPersonal, EffectiveEnabled: p.Enabled})
	}
	return out
}

// EnabledNames is the names of the servers the project's sessions launch
// with: the effective list's enabled servers, sorted (SessionAPI.WithMCPServers).
func (s *MCPStore) EnabledNames(ctx context.Context, project pgtype.UUID) ([]string, error) {
	rows, err := s.effectiveMCPServers(ctx, project)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, r := range rows {
		if r.EffectiveEnabled {
			names = append(names, r.ProjectMcpServer.Name)
		}
	}
	sort.Strings(names)
	return names, nil
}

// MCPServer implements MCPServers: the effective list's server of that name,
// of whichever tier it is at, with Enabled the server's flag and the
// project's override together. A name outside the list is not found.
func (s *MCPStore) MCPServer(ctx context.Context, projectID, name string) (MCPServerConfig, bool, error) {
	var pid pgtype.UUID
	if err := pid.Scan(projectID); err != nil {
		return MCPServerConfig{}, false, err
	}
	rows, err := s.effectiveMCPServers(ctx, pid)
	if err != nil {
		return MCPServerConfig{}, false, err
	}
	var found *sqlc.ListEffectiveProjectMCPServersRow
	for i := range rows {
		if rows[i].ProjectMcpServer.Name == name {
			found = &rows[i]
			break
		}
	}
	if found == nil {
		return MCPServerConfig{}, false, nil
	}
	row := found.ProjectMcpServer
	limited, tools, err := s.toolSelectionOf(ctx, pid, row.ID, found.Tier)
	if err != nil {
		return MCPServerConfig{}, false, err
	}
	cfg := MCPServerConfig{
		ToolsLimited: limited, Tools: tools,
		URL: row.Url, Transport: mcpclient.Transport(row.Transport), Enabled: found.EffectiveEnabled,
		Tier: found.Tier, ID: uuidString(row.ID), AuthKind: row.AuthKind, Status: row.Status, StatusDetail: row.StatusDetail,
		Fingerprint: strings.Join([]string{uuidString(row.ID), row.AuthKind, row.HeaderName.String, row.HeaderSecretName.String}, "|"),
	}
	switch row.AuthKind {
	case "header":
		// A project server sends a project secret. An organization or install
		// server's credential is its own sealed row (IMM-2744): reading the
		// session's project's secret of the same name would hand one
		// project's value to a shared server. Anything else (a tier with no
		// store wired) answers credential missing.
		creds := &mcpHeaderCredentials{header: row.HeaderName.String}
		switch {
		case found.Tier == MCPTierProject && s.secrets != nil:
			secrets, secret := s.secrets, row.HeaderSecretName.String
			creds.open = func(ctx context.Context) (string, bool, error) { return secrets.OpenSecret(ctx, pid, secret) }
		case (found.Tier == MCPTierOrganization || found.Tier == MCPTierInstall) && s.tierHeaders != nil:
			tier, server := s.tierHeaders, row.ID
			creds.open = func(ctx context.Context) (string, bool, error) { return tier.Open(ctx, server) }
		}
		cfg.Credentials = creds
	case "oauth":
		s.mu.RLock()
		t := s.oauth
		s.mu.RUnlock()
		cfg.Credentials = &mcpOAuthCredentials{tokens: t, serverID: uuidString(row.ID)}
	}
	return cfg, true, nil
}

// SetMCPServerStatus implements MCPServers. The detail is only ever the fixed
// text of c.Kind, and the write is a compare-and-set on the server and the
// status the call saw.
func (s *MCPStore) SetMCPServerStatus(ctx context.Context, c MCPStatusChange) error {
	// A project server has a status of its own. An organization or install
	// server is one row shared by many projects, so a per-call failure
	// (`error`: unreachable, rejected, a missing secret) is one project's
	// view and is not written. A dead grant (`needs_auth`, the refresh
	// failed) is a fact about the shared connection itself, which every
	// project that inherits the server needs to see, so it is written. A
	// personal server's status waits for plan 4f. An empty or unknown tier
	// writes nothing.
	shared := c.Tier == MCPTierOrganization || c.Tier == MCPTierInstall
	if c.Tier != MCPTierProject && !(shared && c.Status == MCPStatusNeedsAuth) {
		return nil
	}
	var pid, id pgtype.UUID
	if err := pid.Scan(c.ProjectID); err != nil {
		return err
	}
	if err := id.Scan(c.ServerID); err != nil {
		return err
	}
	if shared {
		_, err := s.q.SetSharedMCPServerStatus(ctx, sqlc.SetSharedMCPServerStatusParams{
			ID: id, Status: c.Status, StatusDetail: c.Kind.Text(),
			SeenStatus: c.SeenStatus, SeenDetail: c.SeenDetail,
		})
		return err
	}
	_, err := s.q.SetProjectMCPServerStatus(ctx, sqlc.SetProjectMCPServerStatusParams{
		ProjectID: pid, ID: id, Status: c.Status, StatusDetail: c.Kind.Text(),
		SeenStatus: c.SeenStatus, SeenDetail: c.SeenDetail,
	})
	return err
}

// mcpHeaderCredentials sends a stored secret as a header. open reads it at
// each call (a project secret, or the sealed credential of an organization or
// install server); nil means the server has no store to read.
type mcpHeaderCredentials struct {
	open   func(ctx context.Context) (string, bool, error)
	header string
}

func (c *mcpHeaderCredentials) Headers(ctx context.Context, _ bool) (http.Header, error) {
	if c.open == nil {
		return nil, mcpclient.ErrCredentialMissing
	}
	v, ok, err := c.open(ctx)
	if err != nil {
		return nil, mcpclient.ErrNeedsAuth
	}
	if !ok || v == "" {
		return nil, mcpclient.ErrCredentialMissing
	}
	if !validMCPHeaderValue(v) {
		// A line break would split the header (or net/http would refuse it
		// and the call would read as unreachable).
		return nil, mcpclient.ErrCredentialInvalid
	}
	return http.Header{c.header: {v}}, nil
}

// validMCPHeaderValue is RFC 9110's field value: no control characters but
// tab, and no DEL.
func validMCPHeaderValue(v string) bool {
	for i := 0; i < len(v); i++ {
		if b := v[i]; (b < 0x20 && b != '\t') || b == 0x7f {
			return false
		}
	}
	return true
}

// errMCPAuthServerBusy is a passing failure to renew a token: not a status
// change, and not "connect again".
var errMCPAuthServerBusy = mcpclient.ErrCredentialBusy

// mcpOAuthCredentials sends the server's OAuth access token.
type mcpOAuthCredentials struct {
	tokens   MCPOAuthTokens
	serverID string

	mu   sync.Mutex
	last string
}

func (c *mcpOAuthCredentials) Headers(ctx context.Context, force bool) (http.Header, error) {
	if c.tokens == nil {
		return nil, mcpclient.ErrNeedsAuth
	}
	c.mu.Lock()
	rejected := c.last
	c.mu.Unlock()
	var tok string
	var err error
	if force {
		tok, err = c.tokens.Refresh(ctx, c.serverID, rejected)
	} else {
		tok, err = c.tokens.AccessToken(ctx, c.serverID)
	}
	if errors.Is(err, mcpauth.ErrNeedsAuth) || (err == nil && tok == "") {
		// The grant is dead, or there is none: connect again.
		return nil, mcpclient.ErrNeedsAuth
	}
	if err != nil {
		// Anything else is not the user's doing and says nothing about the
		// grant: the authorization server did not answer, the lock or the
		// database failed, the context ended, a stored secret does not open
		// (a key problem, logged by MCPOAuthAPI). It names no status change
		// and does not tell the user to connect again.
		return nil, errMCPAuthServerBusy
	}
	c.mu.Lock()
	c.last = tok
	c.mu.Unlock()
	return http.Header{"Authorization": {"Bearer " + tok}}, nil
}

// OpenSecret opens one of the project's secrets, for an MCP server's header
// credential. Like LaunchEnv it is a reader of values: it logs none, and
// opens only the row asked for.
func (a *ProjectSecretAPI) OpenSecret(ctx context.Context, project pgtype.UUID, name string) (string, bool, error) {
	if a.store == nil {
		return "", false, nil
	}
	rows, err := a.store.ListProjectSecretValues(ctx, project)
	if err != nil {
		return "", false, err
	}
	for _, r := range rows {
		if r.Name != name {
			continue
		}
		if a.box == nil {
			return "", false, errors.New("project secrets: this server has no credentials key")
		}
		plain, err := a.box.Open(r.ValueCiphertext, secretAAD(r.ID, project, r.Name))
		if err != nil {
			return "", false, errSecretUnopenable{name: r.Name}
		}
		return string(plain), true, nil
	}
	return "", false, nil
}

// ProjectTokenCreator is the person who created the project token named name
// (mcpTokenOwners): the requester of a personal MCP call made for a message
// that token sent (IMM-2782). A store whose queries cannot read tokens finds
// none, which resolves such a message to nobody.
func (s *MCPStore) ProjectTokenCreator(ctx context.Context, projectID, name string) (string, bool, error) {
	q, ok := s.q.(interface {
		GetProjectTokenCreator(ctx context.Context, arg sqlc.GetProjectTokenCreatorParams) (string, error)
	})
	if !ok {
		return "", false, nil
	}
	var pid pgtype.UUID
	if err := pid.Scan(projectID); err != nil {
		return "", false, nil
	}
	by, err := q.GetProjectTokenCreator(ctx, sqlc.GetProjectTokenCreatorParams{ProjectID: pid, Name: name})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return by, err == nil, err
}
