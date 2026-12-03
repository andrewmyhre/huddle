package server

import (
	"context"
	"errors"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/secretbox"
)

// The organization and install MCP server registries (IMM-2742, plan item 4b
// of docs/personal-organization.md, epic IMM-2724). An organization registers
// remote MCP servers for all its projects, and the global Admin registers
// them for the whole installation. The row is the project tier's
// (project_mcp_servers, IMM-2741) with the tier columns set differently; the
// server's one connection is project_mcp_oauth's row, shared by everyone the
// tier reaches. This file is the registry and its API; the connection is
// MCPOAuthAPI's, which takes the same realm.
//
// Who may do what:
//
//   - OrganizationMCPServers (Read, Create, Patch, Delete): an Organization
//     Admin, so an Owner. Routes under /orgs/{orgID}, which the guard answers
//     404 for the install organization's id (IMM-2726).
//   - InstallMCPServers (the same four): the global Admin, under
//     /admin/mcp-servers. The install tier is behind admin routes, never
//     /orgs/{orgID}.
//   - Every project member reads the effective list, with each server's tier,
//     on the project's own list (ProjectMCPServers: Read).
//
// A server never moves between tiers: nothing here, in the OAuth routes or
// in the queries they use writes a tier column after the insert. The
// project_mcp_overrides trigger checks inheritance only on its own writes
// (IMM-2741), so a move would leave an override pointing at a server its
// project no longer inherits.
//
// Differences from the project tier, each of them deliberate:
//
//   - A name may not start with my_ (validateMCPServerName): that prefix is
//     the personal tier's.
//   - A header server (IMM-2744) has no project secret to name. Its
//     credential is header_value, written on a create (Create permission) or a
//     patch (Patch permission), sealed in mcp_server_header_secrets and never
//     returned (mcptierheader.go). Leaving auth kind header, or a new url,
//     drops it; a new url on a header server needs a new header_value in the
//     same patch.
//   - The audit event goes to the organization's own audit
//     (organization_audit_events) or the instance's (instance_audit_events),
//     kind mcp_server, never a credential.
//   - Dropping a server, or re-pointing it, drops the always-allow rules of
//     every project that used it, not of one project.

// tieredMCPStore is what the API reads and writes through. pgTieredMCPStore
// is Postgres; a test uses a fake.
type tieredMCPStore interface {
	GetOrganization(ctx context.Context, id pgtype.UUID) (sqlc.Organization, error)
	ListMCPServersInRealm(ctx context.Context, arg sqlc.ListMCPServersInRealmParams) ([]sqlc.ListMCPServersInRealmRow, error)
	GetMCPServerInRealm(ctx context.Context, arg sqlc.GetMCPServerInRealmParams) (sqlc.GetMCPServerInRealmRow, error)
	// inTx runs fn in one transaction, committed only when fn returns nil.
	inTx(ctx context.Context, fn func(tieredMCPTx) error) error
}

// tieredMCPTx is a write's transaction.
type tieredMCPTx interface {
	LockOrganizationForMCPServers(ctx context.Context, id pgtype.UUID) (pgtype.UUID, error)
	LockInstallMCPServers(ctx context.Context) error
	LockMCPServerInRealm(ctx context.Context, arg sqlc.LockMCPServerInRealmParams) (sqlc.ProjectMcpServer, error)
	GetMCPServerIDByNameInRealm(ctx context.Context, arg sqlc.GetMCPServerIDByNameInRealmParams) (pgtype.UUID, error)
	InsertOrganizationMCPServer(ctx context.Context, arg sqlc.InsertOrganizationMCPServerParams) (sqlc.ProjectMcpServer, error)
	InsertInstallMCPServer(ctx context.Context, arg sqlc.InsertInstallMCPServerParams) (sqlc.ProjectMcpServer, error)
	UpdateMCPServerInRealm(ctx context.Context, arg sqlc.UpdateMCPServerInRealmParams) (int64, error)
	DeleteMCPServerInRealm(ctx context.Context, arg sqlc.DeleteMCPServerInRealmParams) (int64, error)
	DeleteProjectMCPOAuth(ctx context.Context, serverID pgtype.UUID) (int64, error)
	UpsertMCPServerHeaderSecret(ctx context.Context, arg sqlc.UpsertMCPServerHeaderSecretParams) error
	DeleteMCPServerHeaderSecret(ctx context.Context, serverID pgtype.UUID) (int64, error)
	DeleteInheritedPermissionRulesByToolPrefix(ctx context.Context, arg sqlc.DeleteInheritedPermissionRulesByToolPrefixParams) ([]pgtype.UUID, error)
	// The organization and install tiers' own rules for the server's tools
	// (IMM-2906).
	DeleteOrgPermissionRulesByToolPrefix(ctx context.Context, arg sqlc.DeleteOrgPermissionRulesByToolPrefixParams) (int64, error)
	DeleteInstallPermissionRulesByToolPrefix(ctx context.Context, prefix string) (int64, error)
	InsertOrganizationAuditEvent(ctx context.Context, arg sqlc.InsertOrganizationAuditEventParams) error
	InsertInstanceAuditEvent(ctx context.Context, arg sqlc.InsertInstanceAuditEventParams) error
}

type pgTieredMCPStore struct {
	*sqlc.Queries
	pool *pgxpool.Pool
}

func (s pgTieredMCPStore) inTx(ctx context.Context, fn func(tieredMCPTx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return fn(sqlc.New(tx)) })
}

// OrganizationMCPServersInput names an organization's MCP servers.
type OrganizationMCPServersInput struct {
	OrgID string `path:"orgID" doc:"The organization's id or its slug."`
}

// OrganizationMCPServerInput names one MCP server of an organization.
type OrganizationMCPServerInput struct {
	OrgID    string `path:"orgID" doc:"The organization's id or its slug."`
	ServerID string `path:"serverID" format:"uuid" doc:"The server's id."`
}

// InstallMCPServerInput names one MCP server of the installation.
type InstallMCPServerInput struct {
	ServerID string `path:"serverID" format:"uuid" doc:"The server's id."`
}

// TieredMCPServerFields is what a create takes at the organization and
// install tiers: the project's, with a sealed header_value in place of a
// project secret's name (IMM-2744).
type TieredMCPServerFields struct {
	Name          string `json:"name" doc:"1 to 20 lower-case letters, digits or single underscores between them (no \"__\", no trailing underscore), starting with a letter. The server's tools are mcp__name__tool. Not huddle, and not starting with my_, which is a user's own servers. A project's own server of the same name shadows this one in that project."`
	URL           string `json:"url" doc:"The server's endpoint: https, a public host, no user name, password or query. Refused when the host is, or resolves to, a loopback, private, link-local, shared, multicast or cluster address."`
	Transport     string `json:"transport,omitempty" enum:"http,sse" default:"http" doc:"Streamable HTTP or SSE."`
	AuthKind      string `json:"auth_kind,omitempty" enum:"oauth,header,none" default:"oauth" doc:"oauth (the default): connected with a sign-in, one connection for everyone who can use the server. none. header: header_value is sent as header_name on every call, one credential for everyone who can use the server."`
	HeaderName    string `json:"header_name,omitempty" doc:"auth_kind header only: the request header that carries the credential."`
	HeaderValue   string `json:"header_value,omitempty" doc:"auth_kind header only: the credential, sent as header_name to this server's url on every call, so register only a url you trust with it. Sealed at rest, write-only: no route returns it."`
	OAuthCallback string `json:"oauth_callback,omitempty" enum:"web,loopback" default:"web" doc:"auth_kind oauth only: web (the default) or loopback, the paste-back sign-in for a provider that refuses Huddle's callback address."`
	Enabled       *bool  `json:"enabled,omitempty" default:"true"`
}

// TieredMCPServerPatch is what a patch takes at the organization and install
// tiers.
type TieredMCPServerPatch struct {
	URL           *string `json:"url,omitempty" doc:"A new endpoint, checked as on create. Changing it drops the server's OAuth connection (a token is never sent to a different url), sets status needs_auth for oauth, and drops the always-allow rules of every project that used the server."`
	Transport     *string `json:"transport,omitempty" enum:"http,sse"`
	AuthKind      *string `json:"auth_kind,omitempty" enum:"oauth,header,none" doc:"Changing it drops the server's OAuth connection, and leaving header drops its sealed credential."`
	OAuthCallback *string `json:"oauth_callback,omitempty" enum:"web,loopback" doc:"web or loopback (auth_kind oauth only). Changing it drops the server's OAuth connection, the registered client included, because the client was registered for the other redirect address; connect again afterwards."`
	HeaderName    *string `json:"header_name,omitempty" doc:"auth_kind header only: the request header that carries the credential."`
	HeaderValue   *string `json:"header_value,omitempty" doc:"auth_kind header only: a new credential, sealed and write-only. Required when the patch makes the server a header server or changes its url (a credential is never sent to an address it was not set for); otherwise leaving it out keeps the stored one."`
	Enabled       *bool   `json:"enabled,omitempty"`
}

// CreateOrganizationMCPServerInput is the request of POST /orgs/{orgID}/mcp-servers.
type CreateOrganizationMCPServerInput struct {
	OrgID string `path:"orgID" doc:"The organization's id or its slug."`
	Body  TieredMCPServerFields
}

// PatchOrganizationMCPServerInput is the request of PATCH /orgs/{orgID}/mcp-servers/{serverID}.
type PatchOrganizationMCPServerInput struct {
	OrgID    string `path:"orgID" doc:"The organization's id or its slug."`
	ServerID string `path:"serverID" format:"uuid" doc:"The server's id."`
	Body     TieredMCPServerPatch
}

// CreateInstallMCPServerInput is the request of POST /admin/mcp-servers.
type CreateInstallMCPServerInput struct {
	Body TieredMCPServerFields
}

// PatchInstallMCPServerInput is the request of PATCH /admin/mcp-servers/{serverID}.
type PatchInstallMCPServerInput struct {
	ServerID string `path:"serverID" format:"uuid" doc:"The server's id."`
	Body     TieredMCPServerPatch
}

// TieredMCPServerAPI serves the organization and install MCP server routes.
type TieredMCPServerAPI struct {
	store tieredMCPStore
	log   *zap.Logger
	urls  mcpURLPolicy
	// box seals header credentials (IMM-2744); nil in a test that writes none.
	box     *secretbox.Box
	revoker MCPOAuthRevoker
	// rulesChanged tells a project's running sessions its always-allow rules
	// changed (IMM-2678); nil in a test.
	rulesChanged func(ctx context.Context, project pgtype.UUID)
	// mcpChanged tells running sessions that a server was created, changed or
	// deleted (IMM-2774): the project's, for a project realm, else the zero
	// UUID (an organization's or the install's server may reach any project).
	mcpChanged func(ctx context.Context, project pgtype.UUID)
}

// NewTieredMCPServerAPI returns the handlers. pool is used only when a
// handler runs, so the OpenAPI command passes nil.
func NewTieredMCPServerAPI(pool *pgxpool.Pool, log *zap.Logger) *TieredMCPServerAPI {
	if log == nil {
		log = zap.NewNop()
	}
	a := &TieredMCPServerAPI{log: log.With(zap.String("scope", logging.ScopeAPI))}
	if pool != nil {
		a.store = pgTieredMCPStore{Queries: sqlc.New(pool), pool: pool}
	}
	return a
}

// WithSecretBox sets the key header credentials are sealed with and returns a.
// Without one a write that carries a header_value answers 503.
func (a *TieredMCPServerAPI) WithSecretBox(box *secretbox.Box) *TieredMCPServerAPI {
	a.box = box
	return a
}

// HasOAuthRevoker reports whether WithOAuthRevoker has been called.
func (a *TieredMCPServerAPI) HasOAuthRevoker() bool { return a.revoker != nil }

// WithOAuthRevoker sets the hook of MCPOAuthRevoker and returns a.
func (a *TieredMCPServerAPI) WithOAuthRevoker(r MCPOAuthRevoker) *TieredMCPServerAPI {
	a.revoker = r
	return a
}

// WithMCPChanged sets the hook run after a server is created, changed or
// deleted (SessionAPI.MCPChanged, IMM-2774).
func (a *TieredMCPServerAPI) WithMCPChanged(fn func(ctx context.Context, project pgtype.UUID)) *TieredMCPServerAPI {
	a.mcpChanged = fn
	return a
}

// notifyMCP tells running sessions a server of realm changed.
func (a *TieredMCPServerAPI) notifyMCP(ctx context.Context, realm mcpRealm) {
	if a.mcpChanged != nil {
		a.mcpChanged(ctx, realm.project)
	}
}

// WithRulesChanged sets the hook run for each project whose always-allow
// rules were dropped with the server, and returns a.
func (a *TieredMCPServerAPI) WithRulesChanged(fn func(ctx context.Context, project pgtype.UUID)) *TieredMCPServerAPI {
	a.rulesChanged = fn
	return a
}

func (a *TieredMCPServerAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the MCP server store failed; try again")
}

// orgRealm resolves an organization route's id to its realm. The guard has
// already turned a slug into the id and answered 404 for the install
// organization; the check here keeps a caller that reaches the handler
// another way from the install tier's rows through it.
func (a *TieredMCPServerAPI) orgRealm(ctx context.Context, raw string) (mcpRealm, error) {
	id, err := parseUUID(raw)
	if err != nil || !id.Valid || uuidString(id) == db.InstallOrganizationID {
		return mcpRealm{}, errNoSuchOrganization()
	}
	if _, err := a.store.GetOrganization(ctx, id); errors.Is(err, pgx.ErrNoRows) {
		return mcpRealm{}, errNoSuchOrganization()
	} else if err != nil {
		return mcpRealm{}, a.internal(ctx, "read organization", err)
	}
	return organizationMCPRealm(id), nil
}

// lock takes the realm's write lock inside tx: the organization's row, or the
// install tier's advisory lock.
func (a *TieredMCPServerAPI) lock(ctx context.Context, tx tieredMCPTx, realm mcpRealm) error {
	if realm.tier == MCPTierInstall {
		if err := tx.LockInstallMCPServers(ctx); err != nil {
			return a.internal(ctx, "lock install MCP servers", err)
		}
		return nil
	}
	if _, err := tx.LockOrganizationForMCPServers(ctx, realm.org); errors.Is(err, pgx.ErrNoRows) {
		return errNoSuchOrganization()
	} else if err != nil {
		return a.internal(ctx, "lock organization", err)
	}
	return nil
}

func (a *TieredMCPServerAPI) read(ctx context.Context, realm mcpRealm, srv pgtype.UUID) (*ProjectMCPServerOutput, error) {
	r, err := a.store.GetMCPServerInRealm(ctx, sqlc.GetMCPServerInRealmParams{ID: srv, ProjectID: realm.project, OrganizationID: realm.org})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchMCPServer()
	} else if err != nil {
		return nil, a.internal(ctx, "read MCP server", err)
	}
	out := &ProjectMCPServerOutput{}
	out.Body.Server = mcpServerOut(r.ProjectMcpServer, r.OauthConnected, r.ClientSecretSet)
	out.Body.Server.HeaderValueSet = r.HeaderValueSet
	return out, nil
}

func (a *TieredMCPServerAPI) list(ctx context.Context, realm mcpRealm) (*ListProjectMCPServersOutput, error) {
	rows, err := a.store.ListMCPServersInRealm(ctx, sqlc.ListMCPServersInRealmParams{ProjectID: realm.project, OrganizationID: realm.org})
	if err != nil {
		return nil, a.internal(ctx, "list MCP servers", err)
	}
	out := &ListProjectMCPServersOutput{}
	out.Body.Servers = make([]ProjectMCPServer, 0, len(rows))
	for _, r := range rows {
		srv := mcpServerOut(r.ProjectMcpServer, r.OauthConnected, r.ClientSecretSet)
		srv.HeaderValueSet = r.HeaderValueSet
		out.Body.Servers = append(out.Body.Servers, srv)
	}
	return out, nil
}

// seal seals a header value for server, or answers 503 when the server has no
// credentials key.
func (a *TieredMCPServerAPI) seal(ctx context.Context, server pgtype.UUID, value string) ([]byte, error) {
	if a.box == nil {
		return nil, huma.Error503ServiceUnavailable("header credentials are off: this server has no credentials key")
	}
	ct, err := sealMCPTierHeader(a.box, server, value)
	if err != nil {
		return nil, a.internal(ctx, "seal MCP header credential", err)
	}
	return ct, nil
}

// audit writes the registry's audit event in the write's transaction: the
// organization's own audit (set, delete) or the instance's (create, patch,
// delete), as the tier's tables allow.
func (a *TieredMCPServerAPI) audit(ctx context.Context, tx tieredMCPTx, realm mcpRealm, actor, action, subject string) error {
	id, err := newUUID()
	if err != nil {
		return a.internal(ctx, "mint audit id", err)
	}
	if realm.tier == MCPTierInstall {
		if err := tx.InsertInstanceAuditEvent(ctx, sqlc.InsertInstanceAuditEventParams{ID: id, Actor: actor, Kind: "mcp_server",
			Action: action, Subject: subject}); err != nil {
			return a.internal(ctx, "write instance audit event", err)
		}
		return nil
	}
	// The organization's audit has set and delete only: a create and a
	// replace are both set.
	if action == "create" || action == "patch" {
		action = "set"
	}
	if err := tx.InsertOrganizationAuditEvent(ctx, sqlc.InsertOrganizationAuditEventParams{ID: id, OrganizationID: realm.org, Actor: actor,
		Kind: "mcp_server", Action: action, Subject: subject}); err != nil {
		return a.internal(ctx, "write organization audit event", err)
	}
	return nil
}

// dropRules deletes the always-allow rules for the server's tools in every
// project that used it, in the write's transaction, and returns the projects
// that lost some. A rule must not outlive the server it was stored for: the
// name can be taken again by a different server, which would then run those
// tools unasked (IMM-2678).
func (a *TieredMCPServerAPI) dropRules(ctx context.Context, tx tieredMCPTx, realm mcpRealm, name string) ([]pgtype.UUID, error) {
	ids, err := tx.DeleteInheritedPermissionRulesByToolPrefix(ctx, sqlc.DeleteInheritedPermissionRulesByToolPrefixParams{
		OrganizationID: realm.org, Prefix: mcpToolPrefix + name + "__", Name: name})
	if err != nil {
		return nil, a.internal(ctx, "drop the server's always-allow rules", err)
	}
	// The tiers' own rules for the server's tools go too (IMM-2906): an
	// organization's rule names a server of the organization or the install's,
	// an install rule the install's, and none may outlive it. The install's
	// server going takes every organization's rule that relied on it, but not
	// those of an organization with a server of that name of its own. No
	// session receives these rules before IMM-2907, so nobody is told.
	prefix := mcpToolPrefix + name + "__"
	if _, err := tx.DeleteOrgPermissionRulesByToolPrefix(ctx, sqlc.DeleteOrgPermissionRulesByToolPrefixParams{OrganizationID: realm.org, Prefix: prefix, Name: name}); err != nil {
		return nil, a.internal(ctx, "drop the server's organization always-allow rules", err)
	}
	if realm.tier == MCPTierInstall {
		if _, err := tx.DeleteInstallPermissionRulesByToolPrefix(ctx, prefix); err != nil {
			return nil, a.internal(ctx, "drop the server's install always-allow rules", err)
		}
	}
	return ids, nil
}

// notifyRules tells each project in ids that its rules changed, once.
func (a *TieredMCPServerAPI) notifyRules(ctx context.Context, ids []pgtype.UUID) {
	if a.rulesChanged == nil {
		return
	}
	seen := map[pgtype.UUID]bool{}
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			a.rulesChanged(ctx, id)
		}
	}
}

func (a *TieredMCPServerAPI) holdOAuth(ctx context.Context, realm mcpRealm, srv pgtype.UUID, revoke func(context.Context) (bool, error)) (func(), error) {
	release, err := a.revoker(ctx, realm.owner(), srv, revoke)
	if err != nil {
		var se huma.StatusError
		if errors.As(err, &se) {
			return nil, err
		}
		a.log.Warn("lock the MCP server failed", zap.String("server", uuidString(srv)), zap.Error(err))
		return nil, huma.Error503ServiceUnavailable("the MCP server's sign-in is busy; try again")
	}
	if release == nil {
		release = func() {}
	}
	return release, nil
}

func (a *TieredMCPServerAPI) create(ctx context.Context, realm mcpRealm, b TieredMCPServerFields) (*ProjectMCPServerOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, errMCPCaller()
	}
	if b.Transport == "" {
		b.Transport = "http"
	}
	if b.AuthKind == "" {
		b.AuthKind = "oauth"
	}
	if b.OAuthCallback == "" {
		b.OAuthCallback = MCPCallbackWeb
	}
	enabled := b.Enabled == nil || *b.Enabled
	if err := validateMCPServerName(b.Name, realm.tier); err != nil {
		return nil, refusal(err)
	}
	f := mcpFields{url: b.URL, transport: b.Transport, authKind: b.AuthKind, oauthCallback: b.OAuthCallback, headerName: b.HeaderName, sealed: true}
	if err := f.validateShape(); err != nil {
		return nil, refusal(err)
	}
	if f.authKind == "header" {
		if err := validateMCPHeaderValue(b.HeaderValue); err != nil {
			return nil, refusal(err)
		}
	} else if b.HeaderValue != "" {
		return nil, refusal(errMCPRule("header_value is for auth_kind header only"))
	}
	if err := a.urls.Validate(ctx, f.url); err != nil {
		return nil, refusal(err)
	}
	id, err := newUUID()
	if err != nil {
		return nil, a.internal(ctx, "mint MCP server id", err)
	}
	var sealed []byte
	if f.authKind == "header" {
		if sealed, err = a.seal(ctx, id, b.HeaderValue); err != nil {
			return nil, err
		}
	}
	var shadowed []pgtype.UUID
	err = a.store.inTx(ctx, func(tx tieredMCPTx) error {
		shadowed = nil
		if err := a.lock(ctx, tx, realm); err != nil {
			return err
		}
		if _, err := tx.GetMCPServerIDByNameInRealm(ctx, sqlc.GetMCPServerIDByNameInRealmParams{
			Name: b.Name, ProjectID: realm.project, OrganizationID: realm.org}); err == nil {
			return huma.Error409Conflict("this " + realm.tier + " already has an MCP server named " + b.Name)
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return a.internal(ctx, "read MCP server", err)
		}
		if realm.tier == MCPTierInstall {
			_, err = tx.InsertInstallMCPServer(ctx, sqlc.InsertInstallMCPServerParams{
				ID: id, Name: b.Name, Url: f.url, Transport: f.transport, AuthKind: f.authKind, OauthCallback: f.oauthCallback,
				HeaderName: textOrNull(f.headerName), Enabled: enabled, Status: initialMCPStatus(f.authKind), CreatedBy: s.UserID})
		} else {
			_, err = tx.InsertOrganizationMCPServer(ctx, sqlc.InsertOrganizationMCPServerParams{
				ID: id, OrganizationID: realm.org, Name: b.Name, Url: f.url, Transport: f.transport, AuthKind: f.authKind,
				OauthCallback: f.oauthCallback, HeaderName: textOrNull(f.headerName), Enabled: enabled, Status: initialMCPStatus(f.authKind), CreatedBy: s.UserID})
		}
		if err != nil {
			return a.internal(ctx, "store MCP server", err)
		}
		if sealed != nil {
			if err := tx.UpsertMCPServerHeaderSecret(ctx, sqlc.UpsertMCPServerHeaderSecretParams{ServerID: id, ValueCiphertext: sealed, UpdatedBy: s.UserID}); err != nil {
				return a.internal(ctx, "store MCP header credential", err)
			}
		}
		// A server that shadows a farther one takes over its name: the rules
		// stored for the install's server must not run the organization's
		// tools unasked (IMM-2678). Only the organization tier has a farther
		// tier.
		if realm.tier == MCPTierOrganization {
			if _, err := tx.GetMCPServerIDByNameInRealm(ctx, sqlc.GetMCPServerIDByNameInRealmParams{Name: b.Name}); err == nil {
				if shadowed, err = a.dropRules(ctx, tx, realm, b.Name); err != nil {
					return err
				}
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return a.internal(ctx, "read MCP server", err)
			}
		}
		return a.audit(ctx, tx, realm, s.UserID, "create", droppedSubject(b.Name, int64(len(shadowed))))
	})
	if err != nil {
		return nil, err
	}
	a.notifyRules(ctx, shadowed)
	a.notifyMCP(ctx, realm)
	a.log.Info("MCP server registered", append(realm.logFields(), zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("name", b.Name), zap.String("by", s.UserID))...)
	return a.read(ctx, realm, id)
}

func (a *TieredMCPServerAPI) patch(ctx context.Context, realm mcpRealm, rawServer string, b TieredMCPServerPatch) (*ProjectMCPServerOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, errMCPCaller()
	}
	srv, err := parseServerID(rawServer)
	if err != nil {
		return nil, err
	}
	var sealed []byte
	if b.HeaderValue != nil {
		if err := validateMCPHeaderValue(*b.HeaderValue); err != nil {
			return nil, refusal(err)
		}
		if sealed, err = a.seal(ctx, srv, *b.HeaderValue); err != nil {
			return nil, err
		}
	}
	prev, err := a.read(ctx, realm, srv)
	if err != nil {
		return nil, err
	}
	// The url is resolved and checked only when it changes, so a server whose
	// host has since moved can still be disabled.
	validated := ""
	if b.URL != nil && *b.URL != prev.Body.Server.URL {
		if err := a.urls.Validate(ctx, *b.URL); err != nil {
			return nil, refusal(err)
		}
		validated = *b.URL
	}
	// apply is the server after the patch, and whether that drops its OAuth
	// connection: a new url, auth kind or redirect address.
	apply := func(cur sqlc.ProjectMcpServer) (mcpFields, bool) {
		f := mcpFields{url: cur.Url, transport: cur.Transport, authKind: cur.AuthKind, oauthCallback: mcpCallbackOf(cur.OauthCallback),
			headerName: cur.HeaderName.String, sealed: true}
		if b.HeaderName != nil {
			f.headerName = *b.HeaderName
		}
		if b.URL != nil {
			f.url = *b.URL
		}
		if b.Transport != nil {
			f.transport = *b.Transport
		}
		if b.AuthKind != nil {
			f.authKind = *b.AuthKind
			if f.authKind != "oauth" {
				// Leaving oauth leaves its redirect choice behind.
				f.oauthCallback = MCPCallbackWeb
			}
			if f.authKind != "header" && b.HeaderName == nil {
				// Leaving header leaves its header name behind.
				f.headerName = ""
			}
		}
		if b.OAuthCallback != nil {
			f.oauthCallback = *b.OAuthCallback
		}
		return f, f.url != cur.Url || f.authKind != cur.AuthKind || f.oauthCallback != mcpCallbackOf(cur.OauthCallback)
	}
	// The server's lock is taken before the transaction that drops the row
	// and kept until it is over (MCPOAuthRevoker), exactly as the project
	// tier does.
	if a.revoker != nil && (b.URL != nil || b.AuthKind != nil || b.OAuthCallback != nil) {
		release, err := a.holdOAuth(ctx, realm, srv, func(ctx context.Context) (bool, error) {
			now, err := a.read(ctx, realm, srv)
			if err != nil {
				return false, err
			}
			ps := now.Body.Server
			f, drops := apply(sqlc.ProjectMcpServer{Url: ps.URL, Transport: ps.Transport, AuthKind: ps.AuthKind, OauthCallback: ps.OAuthCallback,
				HeaderName: textOrNull(ps.HeaderName)})
			return drops && f.validateShape() == nil, nil
		})
		if err != nil {
			return nil, err
		}
		defer release()
	}
	var dropped []pgtype.UUID
	err = a.store.inTx(ctx, func(tx tieredMCPTx) error {
		dropped = nil
		if err := a.lock(ctx, tx, realm); err != nil {
			return err
		}
		cur, err := tx.LockMCPServerInRealm(ctx, sqlc.LockMCPServerInRealmParams{ID: srv, ProjectID: realm.project, OrganizationID: realm.org})
		if errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchMCPServer()
		} else if err != nil {
			return a.internal(ctx, "read MCP server", err)
		}
		// The url is judged against the locked row, not the read made before
		// the transaction.
		if b.URL != nil && *b.URL != cur.Url && *b.URL != validated {
			if err := a.urls.Validate(ctx, *b.URL); err != nil {
				return refusal(err)
			}
		}
		f, drops := apply(cur)
		if err := f.validateShape(); err != nil {
			return refusal(err)
		}
		// The sealed credential follows the server's address and kind. A
		// header server needs a value of its own: new on becoming one, and
		// new when its url changes, because the stored one was set for the
		// old address. Leaving header drops it.
		if f.authKind != "header" && b.HeaderValue != nil {
			return refusal(errMCPRule("header_value is for auth_kind header only"))
		}
		if f.authKind == "header" && b.HeaderValue == nil && (cur.AuthKind != "header" || f.url != cur.Url) {
			return refusal(errMCPRule("header_value is required when a server becomes a header server or its url changes: the stored credential is not sent to another address"))
		}
		status, detail := cur.Status, cur.StatusDetail
		if drops {
			if _, err := tx.DeleteProjectMCPOAuth(ctx, srv); err != nil {
				return a.internal(ctx, "drop MCP connection", err)
			}
			status, detail = initialMCPStatus(f.authKind), ""
			// A server at a new address is a different server: the rules a
			// person stored for the old one do not follow it (IMM-2678). A new
			// redirect address alone leaves the server, and its rules, as they are.
			if f.url != cur.Url || f.authKind != cur.AuthKind {
				if dropped, err = a.dropRules(ctx, tx, realm, cur.Name); err != nil {
					return err
				}
			}
		}
		enabled := cur.Enabled
		if b.Enabled != nil {
			enabled = *b.Enabled
		}
		n, err := tx.UpdateMCPServerInRealm(ctx, sqlc.UpdateMCPServerInRealmParams{
			ID: srv, ProjectID: realm.project, OrganizationID: realm.org, Url: f.url, Transport: f.transport, AuthKind: f.authKind,
			OauthCallback: f.oauthCallback, HeaderName: textOrNull(f.headerName), Enabled: enabled, Status: status, StatusDetail: detail, UpdatedBy: s.UserID})
		if err == nil && n == 0 {
			err = errors.New("the MCP server row vanished under its realm's lock")
		}
		if err != nil {
			return a.internal(ctx, "update MCP server", err)
		}
		if f.authKind != "header" {
			if _, err := tx.DeleteMCPServerHeaderSecret(ctx, srv); err != nil {
				return a.internal(ctx, "drop MCP header credential", err)
			}
		} else if sealed != nil {
			if err := tx.UpsertMCPServerHeaderSecret(ctx, sqlc.UpsertMCPServerHeaderSecretParams{ServerID: srv, ValueCiphertext: sealed, UpdatedBy: s.UserID}); err != nil {
				return a.internal(ctx, "store MCP header credential", err)
			}
		}
		return a.audit(ctx, tx, realm, s.UserID, "patch", droppedSubject(cur.Name, int64(len(dropped))))
	})
	if err != nil {
		return nil, err
	}
	a.notifyRules(ctx, dropped)
	a.notifyMCP(ctx, realm)
	a.log.Info("MCP server changed", append(realm.logFields(), zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("server", uuidString(srv)), zap.String("by", s.UserID))...)
	return a.read(ctx, realm, srv)
}

func (a *TieredMCPServerAPI) del(ctx context.Context, realm mcpRealm, rawServer string) (*struct{}, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, errMCPCaller()
	}
	srv, err := parseServerID(rawServer)
	if err != nil {
		return nil, err
	}
	prev, err := a.read(ctx, realm, srv)
	if err != nil {
		return nil, err
	}
	if a.revoker != nil {
		release, err := a.holdOAuth(ctx, realm, srv, func(context.Context) (bool, error) { return true, nil })
		if err != nil {
			return nil, err
		}
		defer release()
	}
	var dropped []pgtype.UUID
	err = a.store.inTx(ctx, func(tx tieredMCPTx) error {
		dropped = nil
		if err := a.lock(ctx, tx, realm); err != nil {
			return err
		}
		n, err := tx.DeleteMCPServerInRealm(ctx, sqlc.DeleteMCPServerInRealmParams{ID: srv, ProjectID: realm.project, OrganizationID: realm.org})
		if err != nil {
			return a.internal(ctx, "delete MCP server", err)
		}
		if n == 0 {
			return errNoSuchMCPServer()
		}
		// The rules are dropped after the server is gone: the query keeps the
		// rules of a project with a nearer server of the same name, and this
		// server no longer counts as one.
		if dropped, err = a.dropRules(ctx, tx, realm, prev.Body.Server.Name); err != nil {
			return err
		}
		return a.audit(ctx, tx, realm, s.UserID, "delete", droppedSubject(prev.Body.Server.Name, int64(len(dropped))))
	})
	if err != nil {
		return nil, err
	}
	a.notifyRules(ctx, dropped)
	a.notifyMCP(ctx, realm)
	a.log.Info("MCP server deleted", append(realm.logFields(), zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("name", prev.Body.Server.Name), zap.String("by", s.UserID))...)
	return nil, nil
}

// ---- organization tier ----------------------------------------------------

// ListOrganization is GET /api/v1/orgs/{orgID}/mcp-servers.
func (a *TieredMCPServerAPI) ListOrganization(ctx context.Context, in *OrganizationMCPServersInput) (*ListProjectMCPServersOutput, error) {
	realm, err := a.orgRealm(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	return a.list(ctx, realm)
}

// GetOrganization is GET /api/v1/orgs/{orgID}/mcp-servers/{serverID}. A
// server of another organization, of the install tier or of a project is 404.
func (a *TieredMCPServerAPI) GetOrganization(ctx context.Context, in *OrganizationMCPServerInput) (*ProjectMCPServerOutput, error) {
	realm, err := a.orgRealm(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	srv, err := parseServerID(in.ServerID)
	if err != nil {
		return nil, err
	}
	return a.read(ctx, realm, srv)
}

// CreateOrganization is POST /api/v1/orgs/{orgID}/mcp-servers.
func (a *TieredMCPServerAPI) CreateOrganization(ctx context.Context, in *CreateOrganizationMCPServerInput) (*ProjectMCPServerOutput, error) {
	realm, err := a.orgRealm(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	return a.create(ctx, realm, in.Body)
}

// PatchOrganization is PATCH /api/v1/orgs/{orgID}/mcp-servers/{serverID}.
func (a *TieredMCPServerAPI) PatchOrganization(ctx context.Context, in *PatchOrganizationMCPServerInput) (*ProjectMCPServerOutput, error) {
	realm, err := a.orgRealm(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	return a.patch(ctx, realm, in.ServerID, in.Body)
}

// DeleteOrganization is DELETE /api/v1/orgs/{orgID}/mcp-servers/{serverID}.
func (a *TieredMCPServerAPI) DeleteOrganization(ctx context.Context, in *OrganizationMCPServerInput) (*struct{}, error) {
	realm, err := a.orgRealm(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	return a.del(ctx, realm, in.ServerID)
}

// ---- install tier ---------------------------------------------------------

// ListInstall is GET /api/v1/admin/mcp-servers.
func (a *TieredMCPServerAPI) ListInstall(ctx context.Context, _ *struct{}) (*ListProjectMCPServersOutput, error) {
	return a.list(ctx, installMCPRealm())
}

// GetInstall is GET /api/v1/admin/mcp-servers/{serverID}. A server of an
// organization or a project is 404.
func (a *TieredMCPServerAPI) GetInstall(ctx context.Context, in *InstallMCPServerInput) (*ProjectMCPServerOutput, error) {
	srv, err := parseServerID(in.ServerID)
	if err != nil {
		return nil, err
	}
	return a.read(ctx, installMCPRealm(), srv)
}

// CreateInstall is POST /api/v1/admin/mcp-servers.
func (a *TieredMCPServerAPI) CreateInstall(ctx context.Context, in *CreateInstallMCPServerInput) (*ProjectMCPServerOutput, error) {
	return a.create(ctx, installMCPRealm(), in.Body)
}

// PatchInstall is PATCH /api/v1/admin/mcp-servers/{serverID}.
func (a *TieredMCPServerAPI) PatchInstall(ctx context.Context, in *PatchInstallMCPServerInput) (*ProjectMCPServerOutput, error) {
	return a.patch(ctx, installMCPRealm(), in.ServerID, in.Body)
}

// DeleteInstall is DELETE /api/v1/admin/mcp-servers/{serverID}.
func (a *TieredMCPServerAPI) DeleteInstall(ctx context.Context, in *InstallMCPServerInput) (*struct{}, error) {
	return a.del(ctx, installMCPRealm(), in.ServerID)
}
