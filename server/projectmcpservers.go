package server

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Project MCP servers (IMM-2673, epic IMM-2672). A project registers remote
// MCP servers its sessions' agents may use; this file is the registry and
// its API. The OAuth client (IMM-2674), the server-side MCP client and hub
// proxy (IMM-2675) and the harness side (IMM-2676) build on it.
//
// Every member reads the list (ProjectMCPServers: Read); registering,
// editing and removing a server is a Project Manager's (Create, Patch,
// Delete), because a connection is shared by the whole project: every
// member's sessions act as the person who connected it.
//
// Nothing here returns a secret. A server's OAuth tokens and client secret
// live in project_mcp_oauth, sealed, and the API shows only whether they
// exist (oauth_connected, client_secret_set). The write-only values reach
// the table through IMM-2674's routes, never these.

// The server's fields.
const (
	// mcpNamePattern is the tool prefix: mcp__<name>__<tool>. The
	// migration's CHECK is the same expression, and also refuses the reserved
	// names (huddle, huddle_goal and the built-in servers, migration 000104).
	mcpNamePattern = `^[a-z]([a-z0-9]|_[a-z0-9])*$`
	// maxMCPName is the longest name. The pattern allows no "__" and no
	// trailing "_", so mcp__<name>__<tool> splits one way only.
	maxMCPName = 20
	// mcpReservedName is the in-process dispatch server's name.
	mcpReservedName = "huddle"
	// mcpReservedGoalName is the in-process goal_report server (IMM-3058). The
	// DB CHECK on project_mcp_servers refuses it too since migration 000104
	// (IMM-3006), which also refuses the built-in server names.
	mcpReservedGoalName = "huddle_goal"
	// mcpPersonalPrefix starts the name of every personal-tier server (so its
	// tools are mcp__my_<name>__) and is reserved at every other tier.
	mcpPersonalPrefix = "my_"
	// maxMCPHeaderName is the longest header name.
	maxMCPHeaderName = 64
)

// MCP server statuses.
const (
	MCPStatusNeedsAuth = "needs_auth"
	MCPStatusConnected = "connected"
	MCPStatusError     = "error"
)

// The redirect an oauth server signs in with (IMM-2708).
const (
	MCPCallbackWeb      = "web"
	MCPCallbackLoopback = "loopback"
)

// mcpCallbackOf is a stored oauth_callback, web when empty (a row built
// without the column, which the database's default and check forbid).
func mcpCallbackOf(v string) string {
	if v == "" {
		return MCPCallbackWeb
	}
	return v
}

var mcpName = regexp.MustCompile(mcpNamePattern)

// mcpHeaderToken is an HTTP header field name (RFC 9110 token).
var mcpHeaderToken = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")

// mcpReservedHeaders are headers a server's credential may not use: the
// ones that frame or route the request, and the MCP protocol's own.
var mcpReservedHeaders = map[string]bool{
	"host": true, "content-length": true, "content-type": true, "content-encoding": true,
	"transfer-encoding": true, "connection": true, "keep-alive": true, "upgrade": true,
	"te": true, "trailer": true, "expect": true, "proxy-authorization": true,
	"accept": true, "accept-encoding": true,
	"mcp-session-id": true, "mcp-protocol-version": true, "last-event-id": true,
}

// errMCPRule is why a server cannot be stored; the answer is 422.
type errMCPRule string

func (e errMCPRule) Error() string { return string(e) }

func validateMCPName(name string) error {
	if len(name) > maxMCPName || !mcpName.MatchString(name) {
		return errMCPRule("a server's name must be 1 to 20 lower-case letters, digits or single underscores, starting with a letter and not ending in an underscore: it prefixes the tool names (mcp__name__tool)")
	}
	if name == mcpReservedName {
		return errMCPRule(mcpReservedName + " is reserved for the session's own dispatch tools")
	}
	if name == mcpReservedGoalName {
		return errMCPRule(mcpReservedGoalName + " is reserved for the session's goal report tool")
	}
	if isBuiltinMCPName(name) {
		return errMCPRule(name + " is reserved for a built-in server")
	}
	return nil
}

// The tiers of an MCP server (IMM-2741).
const (
	MCPTierInstall      = "install"
	MCPTierOrganization = "organization"
	MCPTierProject      = "project"
	MCPTierPersonal     = "personal"
)

// validateMCPServerName is validateMCPName for a server being registered at
// tier: a personal server's name starts my_ (and, with it, is at most 20
// characters, so its own part is at most 17), and no other tier may take a
// name starting my_, so a personal server's tools cannot collide with
// another tier's. validateMCPName alone is the shape rule for a name that
// is only read (a permission rule, the proxy), which any tier's name meets.
//
// The project and personal create routes call it (IMM-2746); the routes of
// plan 4b call it for the organization and install tiers. Only a create is
// checked: an existing project server named my_x is grandfathered, because
// patch, connect and launch never re-validate a stored name, and a personal
// server of the same name shadows it (personalShadow).
func validateMCPServerName(name, tier string) error {
	if err := validateMCPName(name); err != nil {
		return err
	}
	personal := strings.HasPrefix(name, mcpPersonalPrefix)
	switch tier {
	case MCPTierPersonal:
		if !personal {
			return errMCPRule("a personal server's name must start with " + mcpPersonalPrefix + ": its tools are mcp__my_<name>__tool")
		}
	case MCPTierInstall, MCPTierOrganization, MCPTierProject:
		if personal {
			return errMCPRule("a name starting with " + mcpPersonalPrefix + " is reserved for a user's own servers")
		}
	default:
		return errMCPRule("unknown server tier " + tier)
	}
	return nil
}

func validateMCPHeaderName(name string) error {
	if len(name) > maxMCPHeaderName || !mcpHeaderToken.MatchString(name) {
		return errMCPRule("header_name must be a valid HTTP header name of at most 64 characters")
	}
	if mcpReservedHeaders[strings.ToLower(name)] {
		return errMCPRule("header_name " + name + " is reserved: it frames or routes the request")
	}
	return nil
}

// mcpFields is a server's editable part, validated as a whole.
type mcpFields struct {
	url, transport, authKind string
	headerName, headerSecret string // empty: none
	oauthCallback            string // web or loopback
	// sealed is a header server of the organization or install tier: its
	// credential is its own sealed row (IMM-2744), so it names no project secret.
	sealed bool
}

// validateShape checks everything but the url's host, which needs DNS.
func (f mcpFields) validateShape() error {
	switch f.transport {
	case "http", "sse":
	default:
		return errMCPRule("transport must be http or sse")
	}
	switch mcpCallbackOf(f.oauthCallback) {
	case MCPCallbackWeb:
	case MCPCallbackLoopback:
		if f.authKind != "oauth" {
			return errMCPRule("oauth_callback loopback is for auth_kind oauth only")
		}
	default:
		return errMCPRule("oauth_callback must be web or loopback")
	}
	switch f.authKind {
	case "oauth", "none":
		if f.headerName != "" || f.headerSecret != "" {
			return errMCPRule("header_name and header_secret_name are for auth_kind header only")
		}
	case "header":
		if f.sealed {
			if f.headerName == "" {
				return errMCPRule("auth_kind header needs header_name")
			}
			if f.headerSecret != "" {
				return errMCPRule("header_secret_name is a project secret's name; an organization or install server takes header_value")
			}
			return validateMCPHeaderName(f.headerName)
		}
		if f.headerName == "" || f.headerSecret == "" {
			return errMCPRule("auth_kind header needs header_name and header_secret_name")
		}
		if err := validateMCPHeaderName(f.headerName); err != nil {
			return err
		}
		if err := validateSecretName(f.headerSecret); err != nil {
			return errMCPRule("header_secret_name: " + err.Error())
		}
	default:
		return errMCPRule("auth_kind must be oauth, header or none")
	}
	return nil
}

// checkHeaderSecret refuses a header server whose secret does not exist: a
// server registered against a typo would fail every call. It is checked
// inside the project's lock, so a secret deleted at the same moment cannot
// slip through. A header server sends its secret's value to its url: the
// roles test (TestMCPWritersCanWriteSecrets) pins that whoever may register
// one may already read secrets into a session.
func checkHeaderSecret(ctx context.Context, tx projectMCPTx, project pgtype.UUID, f mcpFields) error {
	if f.authKind != "header" {
		return nil
	}
	_, err := tx.GetProjectSecretID(ctx, sqlc.GetProjectSecretIDParams{ProjectID: project, Name: f.headerSecret})
	if errors.Is(err, pgx.ErrNoRows) {
		return errMCPRule("header_secret_name: the project has no secret named " + f.headerSecret + "; set it first")
	}
	return err
}

// initialStatus is a new server's status. An oauth server must be connected
// first; header and none servers have no such step, so they start connected
// and a failing call turns them to error (IMM-2675).
func initialMCPStatus(authKind string) string {
	if authKind == "oauth" {
		return MCPStatusNeedsAuth
	}
	return MCPStatusConnected
}

// MCPDetailKind is why a server's status is what it is. status_detail holds
// only the fixed text of one of these, never an upstream response body, an
// error string from the remote server or anything a caller supplied: the
// column is shown to every member of the project, and a remote server's text
// can carry a token or a url with one. Whoever sets a detail (IMM-2674's
// refresh, IMM-2675's client) goes through MCPDetailKind.Text.
type MCPDetailKind string

const (
	MCPDetailNone          MCPDetailKind = ""
	MCPDetailNotConnected  MCPDetailKind = "not_connected"
	MCPDetailRefreshFailed MCPDetailKind = "refresh_failed"
	MCPDetailUnreachable   MCPDetailKind = "unreachable"
	MCPDetailRejected      MCPDetailKind = "rejected"
	MCPDetailSecretMissing MCPDetailKind = "secret_missing"
	MCPDetailSecretInvalid MCPDetailKind = "secret_invalid"
)

var mcpDetailText = map[MCPDetailKind]string{
	MCPDetailNotConnected:  "Not connected: sign in to connect this server.",
	MCPDetailRefreshFailed: "The sign-in expired and could not be renewed: reconnect.",
	MCPDetailUnreachable:   "The server could not be reached.",
	MCPDetailRejected:      "The server refused the credential.",
	MCPDetailSecretMissing: "The header's project secret is not set.",
	MCPDetailSecretInvalid: "The header's project secret is not a valid header value.",
}

// Text is the fixed text of k, and "" for MCPDetailNone or any kind this
// package does not know, so a caller cannot smuggle text in.
func (k MCPDetailKind) Text() string { return mcpDetailText[k] }

// projectMCPStore is what the API reads and writes through. pgMCPStore is
// Postgres; a test uses a fake.
type projectMCPStore interface {
	GetProject(ctx context.Context, id pgtype.UUID) (sqlc.Project, error)
	// ListEffectiveProjectMCPServers is the project's effective list: its own
	// servers and those it inherits (IMM-2742).
	ListEffectiveProjectMCPServers(ctx context.Context, projectID pgtype.UUID) ([]sqlc.ListEffectiveProjectMCPServersRow, error)
	GetProjectMCPServer(ctx context.Context, arg sqlc.GetProjectMCPServerParams) (sqlc.GetProjectMCPServerRow, error)
	// ListProjectMCPToolSelections is the project's choice of tools per
	// server (IMM-2870).
	ListProjectMCPToolSelections(ctx context.Context, projectID pgtype.UUID) ([]sqlc.ProjectMcpToolSelection, error)
	// inTx runs fn in one transaction, committed only when fn returns nil.
	inTx(ctx context.Context, fn func(projectMCPTx) error) error
}

// projectMCPTx is a write's transaction.
type projectMCPTx interface {
	LockProjectForSecrets(ctx context.Context, id pgtype.UUID) (pgtype.UUID, error)
	// GetProjectSecretID is how a header server's secret is checked to exist.
	GetProjectSecretID(ctx context.Context, arg sqlc.GetProjectSecretIDParams) (pgtype.UUID, error)
	LockProjectMCPServer(ctx context.Context, arg sqlc.LockProjectMCPServerParams) (sqlc.ProjectMcpServer, error)
	GetProjectMCPServerIDByName(ctx context.Context, arg sqlc.GetProjectMCPServerIDByNameParams) (pgtype.UUID, error)
	InsertProjectMCPServer(ctx context.Context, arg sqlc.InsertProjectMCPServerParams) (sqlc.ProjectMcpServer, error)
	UpdateProjectMCPServer(ctx context.Context, arg sqlc.UpdateProjectMCPServerParams) (int64, error)
	DeleteProjectMCPServer(ctx context.Context, arg sqlc.DeleteProjectMCPServerParams) (int64, error)
	DeleteProjectMCPOAuth(ctx context.Context, serverID pgtype.UUID) (int64, error)
	// HasInheritedMCPServerNamed is whether a create shadows a server the
	// project inherits (IMM-2742).
	HasInheritedMCPServerNamed(ctx context.Context, arg sqlc.HasInheritedMCPServerNamedParams) (bool, error)
	// DeleteProjectPermissionRulesByToolPrefix drops a server's always-allow rules (IMM-2678).
	DeleteProjectPermissionRulesByToolPrefix(ctx context.Context, arg sqlc.DeleteProjectPermissionRulesByToolPrefixParams) (int64, error)
	InsertProjectAuditEvent(ctx context.Context, arg sqlc.InsertProjectAuditEventParams) error
	// UpsertProjectMCPOverride and DeleteProjectMCPOverride write the project's
	// choice about an inherited server (IMM-2745).
	UpsertProjectMCPOverride(ctx context.Context, arg sqlc.UpsertProjectMCPOverrideParams) error
	DeleteProjectMCPOverride(ctx context.Context, arg sqlc.DeleteProjectMCPOverrideParams) (int64, error)
	// UpsertProjectMCPToolSelection and DeleteProjectMCPToolSelection write
	// the project's choice of a server's tools (IMM-2870).
	UpsertProjectMCPToolSelection(ctx context.Context, arg sqlc.UpsertProjectMCPToolSelectionParams) error
	DeleteProjectMCPToolSelection(ctx context.Context, arg sqlc.DeleteProjectMCPToolSelectionParams) (int64, error)
}

type pgMCPStore struct {
	*sqlc.Queries
	pool *pgxpool.Pool
}

func (s pgMCPStore) inTx(ctx context.Context, fn func(projectMCPTx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return fn(sqlc.New(tx)) })
}

// ProjectMCPServer is a project's MCP server as the API shows it. It never
// carries a token, a client secret or any ciphertext.
type ProjectMCPServer struct {
	ID               string    `json:"id" format:"uuid"`
	Name             string    `json:"name" doc:"The tool prefix: the server's tools are mcp__name__tool. Fixed once created."`
	Tier             string    `json:"tier" enum:"install,organization,project,personal" doc:"Whose registry the server is in (IMM-2742): project (this project's own), organization (every project of the organization inherits it) or install (every project of the installation does). One shared connection serves everyone the tier reaches. A project's list shows the three, the nearest tier winning a name; personal servers are the owner's alone and never appear in it."`
	OverrideEnabled  *bool     `json:"override_enabled,omitempty" doc:"A project's list only, for an inherited server: the project's own choice to use it (true) or not (false). Absent when the project has made none."`
	EffectiveEnabled *bool     `json:"effective_enabled,omitempty" doc:"A project's list only: whether new sessions of the project are offered the server, the server's own enabled flag and the project's override together."`
	URL              string    `json:"url" doc:"The server's https endpoint. It carries no credential: no user name, password or query."`
	Transport        string    `json:"transport" enum:"http,sse"`
	AuthKind         string    `json:"auth_kind" enum:"oauth,header,none"`
	OAuthCallback    string    `json:"oauth_callback" enum:"web,loopback" doc:"auth_kind oauth only. web: the sign-in returns to Huddle's own callback address. loopback: for a provider that refuses that address, it returns to http://127.0.0.1:33418/callback, which the browser cannot load, and the person pastes that page's address back into Huddle (paste-back sign-in)."`
	HeaderName       string    `json:"header_name,omitempty" doc:"auth_kind header only: the request header that carries the credential."`
	HeaderSecretName string    `json:"header_secret_name,omitempty" doc:"auth_kind header only: the name of the project secret that holds the header's value. The value is never returned. The server sends that secret's value, as the header, to this server's url on every call, so register only a url you trust with it. The secret must exist when this is set."`
	Enabled          bool      `json:"enabled" doc:"A disabled server is not offered to new sessions."`
	Status           string    `json:"status" enum:"needs_auth,connected,error" doc:"needs_auth: an oauth server that is not connected, or whose refresh failed (shown as Connect or Reconnect). connected. error: see status_detail."`
	StatusDetail     string    `json:"status_detail" doc:"A short reason for the status: one of a fixed set of strings, never an upstream response body, a token or a url."`
	OAuthConnected   bool      `json:"oauth_connected" doc:"True when the server holds an access token. The token is never returned."`
	ClientSecretSet  bool      `json:"client_secret_set" doc:"True when an OAuth client secret is stored for the server. Write-only: never returned."`
	HeaderValueSet   bool      `json:"header_value_set,omitempty" doc:"An organization or install server with auth_kind header: true when its sealed header credential is stored. Write-only: the value is never returned."`
	CreatedBy        string    `json:"created_by" doc:"The OIDC subject of the person who registered it."`
	UpdatedBy        string    `json:"updated_by" doc:"The OIDC subject of the person who last changed it."`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

func mcpServerOut(s sqlc.ProjectMcpServer, connected, secretSet bool) ProjectMCPServer {
	return ProjectMCPServer{
		ID: uuidString(s.ID), Name: s.Name, Tier: mcpTierOf(s), URL: s.Url, Transport: s.Transport, AuthKind: s.AuthKind,
		OAuthCallback: mcpCallbackOf(s.OauthCallback), HeaderName: s.HeaderName.String, HeaderSecretName: s.HeaderSecretName.String, Enabled: s.Enabled,
		Status: s.Status, StatusDetail: s.StatusDetail, OAuthConnected: connected, ClientSecretSet: secretSet,
		CreatedBy: s.CreatedBy, UpdatedBy: s.UpdatedBy, CreatedAt: s.CreatedAt.Time, UpdatedAt: s.UpdatedAt.Time,
	}
}

// ProjectMCPServersInput names a project's MCP servers.
type ProjectMCPServersInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
}

// ListProjectMCPServersOutput is the response of GET .../mcp-servers.
type ListProjectMCPServersOutput struct {
	Body struct {
		Servers []ProjectMCPServer `json:"servers" nullable:"false" doc:"By name: the project's own servers and those it inherits from its organization and the installation, one per name, each with its tier. The nearest tier wins a name."`
	}
}

// CreateProjectMCPServerInput is the request of POST .../mcp-servers.
type CreateProjectMCPServerInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	Body      struct {
		Name             string `json:"name" doc:"1 to 20 lower-case letters, digits or single underscores between them (no \"__\", no trailing underscore), starting with a letter. The server's tools are mcp__name__tool. Not huddle."`
		URL              string `json:"url" doc:"The server's endpoint: https, a public host, no user name, password or query. Refused when the host is, or resolves to, a loopback, private, link-local, shared, multicast or cluster address."`
		Transport        string `json:"transport,omitempty" enum:"http,sse" default:"http" doc:"Streamable HTTP or SSE."`
		AuthKind         string `json:"auth_kind,omitempty" enum:"oauth,header,none" default:"oauth" doc:"oauth (the default): connected with a sign-in. header: a project secret is sent as a request header (needs header_name and header_secret_name). none."`
		OAuthCallback    string `json:"oauth_callback,omitempty" enum:"web,loopback" default:"web" doc:"auth_kind oauth only: web (the default) or loopback, the paste-back sign-in for a provider that refuses Huddle's callback address."`
		HeaderName       string `json:"header_name,omitempty" doc:"auth_kind header only."`
		HeaderSecretName string `json:"header_secret_name,omitempty" doc:"auth_kind header only: the name of a project secret, which must exist. Its value is sent as the header to this server's url on every call."`
		Enabled          *bool  `json:"enabled,omitempty" default:"true"`
	}
}

// ProjectMCPServerOutput is the response of a single-server route.
type ProjectMCPServerOutput struct {
	// Status is the success status Register applies (Operation.DefaultStatus).
	Status int
	Body   struct {
		Server ProjectMCPServer `json:"server"`
	}
}

// ProjectMCPServerInput names one server of a project.
type ProjectMCPServerInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	ServerID  string `path:"serverID" format:"uuid" doc:"The server's id."`
}

// PatchProjectMCPServerInput is the request of PATCH .../mcp-servers/{serverID}.
type PatchProjectMCPServerInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	ServerID  string `path:"serverID" format:"uuid" doc:"The server's id."`
	Body      struct {
		URL              *string `json:"url,omitempty" doc:"A new endpoint, checked as on create. Changing it drops the server's OAuth connection (a token is never sent to a different url) and sets status needs_auth for oauth."`
		Transport        *string `json:"transport,omitempty" enum:"http,sse"`
		AuthKind         *string `json:"auth_kind,omitempty" enum:"oauth,header,none" doc:"Changing it drops the server's OAuth connection."`
		OAuthCallback    *string `json:"oauth_callback,omitempty" enum:"web,loopback" doc:"web or loopback (auth_kind oauth only). Changing it drops the server's OAuth connection, the registered client included, because the client was registered for the other redirect address; connect again afterwards."`
		HeaderName       *string `json:"header_name,omitempty" doc:"An empty string clears it."`
		HeaderSecretName *string `json:"header_secret_name,omitempty" doc:"An empty string clears it."`
		Enabled          *bool   `json:"enabled,omitempty"`
	}
}

// MCPOAuthRevoker is called before a server's OAuth connection may be
// dropped: when the server is deleted, or a patch names a url or auth_kind.
//
// It takes the server's refresh lock FIRST, then asks revoke whether this
// write really drops the connection (decided under the lock, from the row as
// it is now), and only if so reads the server's project_mcp_oauth row and
// revokes the refresh and access tokens at the authorization server (RFC
// 7009) on a best-effort basis; a failure is logged and never blocks the
// write. It returns release with the lock STILL HELD. The caller runs its
// transaction that drops the row, then calls release. Holding the lock
// across both is what keeps a refresh or a sign-in that was in flight from
// rewriting the row between the revoke and the drop, which would leave
// tokens minted for the old url on the re-pointed server (IMM-2701). It is
// called whether or not a token is stored yet: a client row with no token
// is a sign-in that may finish a moment later. The revoke runs before the
// transaction, and outside it, so no network call holds the project's lock.
// An error means the lock was not taken (or revoke failed) and the write is
// refused. Until the hook is set the tokens are dropped locally and left
// valid at the remote server.
//
// The lock holds one pooled connection for the length of the transaction,
// which needs a second one: a registry drop is a 1+1 connection shape. The
// locker bounds how many such holders run at once (see pgMCPLocker).
type MCPOAuthRevoker func(ctx context.Context, project, server pgtype.UUID, revoke func(ctx context.Context) (bool, error)) (release func(), err error)

// ProjectMCPServerAPI serves the project MCP server routes.
type ProjectMCPServerAPI struct {
	store   projectMCPStore
	log     *zap.Logger
	urls    mcpURLPolicy
	revoker MCPOAuthRevoker
	// rulesChanged tells the project's running sessions its always-allow
	// rules changed (IMM-2678); nil in a test.
	rulesChanged func(ctx context.Context, project pgtype.UUID)
	// mcpChanged tells the project's running sessions that one of its MCP
	// servers was created, changed or deleted (IMM-2774).
	mcpChanged func(ctx context.Context, project pgtype.UUID)
	// toolServers and toolClient list a server's tools for the tools route
	// (IMM-2870); nil
	// answers a list with tools_error.
	toolServers MCPServers
	toolClient  MCPClient
}

// NewProjectMCPServerAPI returns the project MCP server handlers. pool is
// used only when a handler runs, so the OpenAPI command passes nil.
func NewProjectMCPServerAPI(pool *pgxpool.Pool, log *zap.Logger) *ProjectMCPServerAPI {
	if log == nil {
		log = zap.NewNop()
	}
	a := &ProjectMCPServerAPI{log: log.With(zap.String("scope", logging.ScopeAPI))}
	if pool != nil {
		a.store = pgMCPStore{Queries: sqlc.New(pool), pool: pool}
	}
	return a
}

// HasOAuthRevoker reports whether WithOAuthRevoker has been called.
func (a *ProjectMCPServerAPI) HasOAuthRevoker() bool { return a.revoker != nil }

// WithOAuthRevoker sets the hook of MCPOAuthRevoker and returns a.
func (a *ProjectMCPServerAPI) WithOAuthRevoker(r MCPOAuthRevoker) *ProjectMCPServerAPI {
	a.revoker = r
	return a
}

// WithMCPChanged sets the hook run after a server of the project is created,
// changed or deleted (SessionAPI.MCPChanged, IMM-2774).
func (a *ProjectMCPServerAPI) WithMCPChanged(fn func(ctx context.Context, project pgtype.UUID)) *ProjectMCPServerAPI {
	a.mcpChanged = fn
	return a
}

// WithRulesChanged sets the hook run after a server's always-allow rules were
// dropped with the server (IMM-2678), which gives the running harnesses the
// shorter list, and returns a.
func (a *ProjectMCPServerAPI) WithRulesChanged(fn func(ctx context.Context, project pgtype.UUID)) *ProjectMCPServerAPI {
	a.rulesChanged = fn
	return a
}

// dropMCPRules deletes the project's always-allow rules for the server's
// tools (every rule named mcp__<name>__...) in the write's transaction, and
// returns how many. A rule must not outlive the server it was stored for: the
// name can be taken again by a different server, which would then run those
// tools unasked (IMM-2678).
func (a *ProjectMCPServerAPI) dropMCPRules(ctx context.Context, tx projectMCPTx, project pgtype.UUID, name string) (int64, error) {
	n, err := tx.DeleteProjectPermissionRulesByToolPrefix(ctx, sqlc.DeleteProjectPermissionRulesByToolPrefixParams{ProjectID: project, Prefix: mcpToolPrefix + name + "__"})
	if err != nil {
		return 0, a.internal(ctx, "drop the server's always-allow rules", err)
	}
	return n, nil
}

func errMCPCaller() error {
	return huma.Error403Forbidden("only a signed-in user can manage a project's MCP servers")
}

func errNoSuchMCPServer() error { return huma.Error404NotFound("no such MCP server") }

func (a *ProjectMCPServerAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the MCP server store failed; try again")
}

func (a *ProjectMCPServerAPI) project(ctx context.Context, raw string) (pgtype.UUID, error) {
	id, err := parseProjectID(raw)
	if err != nil {
		return id, err
	}
	if _, err := a.store.GetProject(ctx, id); errors.Is(err, pgx.ErrNoRows) {
		return id, errNoSuchProject()
	} else if err != nil {
		return id, a.internal(ctx, "read project", err)
	}
	return id, nil
}

func parseServerID(raw string) (pgtype.UUID, error) {
	var u pgtype.UUID
	if err := u.Scan(raw); err != nil || !u.Valid {
		return u, errNoSuchMCPServer()
	}
	return u, nil
}

func refusal(err error) error {
	var r errMCPRule
	var u errMCPURL
	if errors.As(err, &r) || errors.As(err, &u) {
		return huma.Error422UnprocessableEntity(err.Error())
	}
	return err
}

// List is GET /api/v1/projects/{projectID}/mcp-servers.
func (a *ProjectMCPServerAPI) List(ctx context.Context, in *ProjectMCPServersInput) (*ListProjectMCPServersOutput, error) {
	id, err := a.project(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	rows, err := a.store.ListEffectiveProjectMCPServers(ctx, id)
	if err != nil {
		return nil, a.internal(ctx, "list project MCP servers", err)
	}
	out := &ListProjectMCPServersOutput{}
	out.Body.Servers = make([]ProjectMCPServer, 0, len(rows))
	for _, r := range rows {
		srv := mcpServerOut(r.ProjectMcpServer, r.OauthConnected, r.ClientSecretSet)
		eff := r.EffectiveEnabled
		srv.EffectiveEnabled = &eff
		if r.OverrideEnabled.Valid {
			ov := r.OverrideEnabled.Bool
			srv.OverrideEnabled = &ov
		}
		out.Body.Servers = append(out.Body.Servers, srv)
	}
	return out, nil
}

// Get is GET /api/v1/projects/{projectID}/mcp-servers/{serverID}. A server of
// another project is 404.
func (a *ProjectMCPServerAPI) Get(ctx context.Context, in *ProjectMCPServerInput) (*ProjectMCPServerOutput, error) {
	project, err := a.project(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	srv, err := parseServerID(in.ServerID)
	if err != nil {
		return nil, err
	}
	return a.read(ctx, project, srv)
}

func (a *ProjectMCPServerAPI) read(ctx context.Context, project, srv pgtype.UUID) (*ProjectMCPServerOutput, error) {
	r, err := a.store.GetProjectMCPServer(ctx, sqlc.GetProjectMCPServerParams{ProjectID: project, ID: srv})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchMCPServer()
	} else if err != nil {
		return nil, a.internal(ctx, "read project MCP server", err)
	}
	out := &ProjectMCPServerOutput{}
	out.Body.Server = mcpServerOut(r.ProjectMcpServer, r.OauthConnected, r.ClientSecretSet)
	return out, nil
}

// Create is POST /api/v1/projects/{projectID}/mcp-servers: it checks the
// fields and the url (SSRF, mcpurl.go), stores the server and writes the
// audit row in one transaction. 422 for a name or field the rules refuse or
// a url they refuse, 409 for a name the project already uses.
func (a *ProjectMCPServerAPI) Create(ctx context.Context, in *CreateProjectMCPServerInput) (*ProjectMCPServerOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, errMCPCaller()
	}
	b := in.Body
	if b.Transport == "" {
		b.Transport = "http"
	}
	if b.AuthKind == "" {
		b.AuthKind = "oauth"
	}
	enabled := b.Enabled == nil || *b.Enabled
	// Create only: an existing row's name is never re-validated (patch, connect
	// and launch read it as stored), so a pre-existing my_ server is grandfathered.
	if err := validateMCPServerName(b.Name, MCPTierProject); err != nil {
		return nil, refusal(err)
	}
	if b.OAuthCallback == "" {
		b.OAuthCallback = MCPCallbackWeb
	}
	f := mcpFields{url: b.URL, transport: b.Transport, authKind: b.AuthKind, headerName: b.HeaderName, headerSecret: b.HeaderSecretName,
		oauthCallback: b.OAuthCallback}
	if err := f.validateShape(); err != nil {
		return nil, refusal(err)
	}
	if err := a.urls.Validate(ctx, f.url); err != nil {
		return nil, refusal(err)
	}
	project, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	id, err := newUUID()
	if err != nil {
		return nil, a.internal(ctx, "mint MCP server id", err)
	}
	var shadowed int64
	err = a.store.inTx(ctx, func(tx projectMCPTx) error {
		shadowed = 0
		if _, err := tx.LockProjectForSecrets(ctx, project); errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchProject()
		} else if err != nil {
			return a.internal(ctx, "lock project", err)
		}
		if err := checkHeaderSecret(ctx, tx, project, f); err != nil {
			var rule errMCPRule
			if errors.As(err, &rule) {
				return refusal(err)
			}
			return a.internal(ctx, "read project secret", err)
		}
		if _, err := tx.GetProjectMCPServerIDByName(ctx, sqlc.GetProjectMCPServerIDByNameParams{ProjectID: project, Name: b.Name}); err == nil {
			return huma.Error409Conflict("the project already has an MCP server named " + b.Name)
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return a.internal(ctx, "read project MCP server", err)
		}
		if _, err := tx.InsertProjectMCPServer(ctx, sqlc.InsertProjectMCPServerParams{
			ID: id, ProjectID: project, Name: b.Name, Url: f.url, Transport: f.transport, AuthKind: f.authKind,
			OauthCallback: f.oauthCallback, HeaderName: textOrNull(f.headerName), HeaderSecretName: textOrNull(f.headerSecret),
			Enabled: enabled, Status: initialMCPStatus(f.authKind), CreatedBy: s.UserID,
		}); err != nil {
			return a.internal(ctx, "store project MCP server", err)
		}
		// A server that shadows an inherited one takes over its name: the
		// project's rules stored for the inherited server must not run this
		// one's tools unasked (IMM-2678).
		inherited, err := tx.HasInheritedMCPServerNamed(ctx, sqlc.HasInheritedMCPServerNamedParams{ProjectID: project, Name: b.Name})
		if err != nil {
			return a.internal(ctx, "read inherited MCP servers", err)
		}
		if inherited {
			if shadowed, err = a.dropMCPRules(ctx, tx, project, b.Name); err != nil {
				return err
			}
		}
		return a.audit(ctx, tx, project, s.UserID, "set", droppedSubject(b.Name, shadowed))
	})
	if err != nil {
		return nil, err
	}
	if shadowed > 0 && a.rulesChanged != nil {
		a.rulesChanged(ctx, project)
	}
	if a.mcpChanged != nil {
		a.mcpChanged(ctx, project)
	}
	a.log.Info("project MCP server registered", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("project", uuidString(project)), zap.String("name", b.Name), zap.String("by", s.UserID))
	out, err := a.read(ctx, project, id)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Patch is PATCH /api/v1/projects/{projectID}/mcp-servers/{serverID}. The
// name never changes. A new url or auth_kind drops the server's OAuth
// connection, because a token must never be sent to an endpoint it was not
// issued for.
func (a *ProjectMCPServerAPI) Patch(ctx context.Context, in *PatchProjectMCPServerInput) (*ProjectMCPServerOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, errMCPCaller()
	}
	project, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	srv, err := parseServerID(in.ServerID)
	if err != nil {
		return nil, err
	}
	prev, err := a.read(ctx, project, srv)
	if err != nil {
		return nil, err
	}
	b := in.Body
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
	// connection: a new url or auth kind.
	apply := func(cur sqlc.ProjectMcpServer) (mcpFields, bool) {
		f := mcpFields{url: cur.Url, transport: cur.Transport, authKind: cur.AuthKind,
			headerName: cur.HeaderName.String, headerSecret: cur.HeaderSecretName.String, oauthCallback: mcpCallbackOf(cur.OauthCallback)}
		if b.URL != nil {
			f.url = *b.URL
		}
		if b.Transport != nil {
			f.transport = *b.Transport
		}
		if b.AuthKind != nil {
			f.authKind = *b.AuthKind
			if f.authKind != cur.AuthKind && f.authKind != "header" {
				// Leaving header auth leaves its fields behind.
				f.headerName, f.headerSecret = "", ""
			}
			if f.authKind != "oauth" {
				// Leaving oauth leaves its redirect choice behind.
				f.oauthCallback = MCPCallbackWeb
			}
		}
		if b.OAuthCallback != nil {
			f.oauthCallback = *b.OAuthCallback
		}
		if b.HeaderName != nil {
			f.headerName = *b.HeaderName
		}
		if b.HeaderSecretName != nil {
			f.headerSecret = *b.HeaderSecretName
		}
		// A new redirect address drops the connection too (the registered client
		// was made for the other one) but not the always-allow rules: the server
		// is the same server (IMM-2708).
		return f, f.url != cur.Url || f.authKind != cur.AuthKind || f.oauthCallback != mcpCallbackOf(cur.OauthCallback)
	}
	// Take the server's lock before the transaction that drops the row, and
	// keep it until the transaction is over (MCPOAuthRevoker). Any patch that
	// names a url or auth kind may drop the connection, so it takes the lock;
	// whether it does is decided under the lock, from the row as it is then.
	if a.revoker != nil && (b.URL != nil || b.AuthKind != nil || b.OAuthCallback != nil) {
		release, err := a.holdOAuth(ctx, project, srv, func(ctx context.Context) (bool, error) {
			now, err := a.read(ctx, project, srv)
			if err != nil {
				return false, err
			}
			ps := now.Body.Server
			cur := sqlc.ProjectMcpServer{Url: ps.URL, Transport: ps.Transport, AuthKind: ps.AuthKind,
				HeaderName: textOrNull(ps.HeaderName), HeaderSecretName: textOrNull(ps.HeaderSecretName), OauthCallback: ps.OAuthCallback}
			f, drops := apply(cur)
			return drops && f.validateShape() == nil, nil
		})
		if err != nil {
			return nil, err
		}
		defer release()
	}
	var dropped int64
	err = a.store.inTx(ctx, func(tx projectMCPTx) error {
		dropped = 0
		if _, err := tx.LockProjectForSecrets(ctx, project); errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchProject()
		} else if err != nil {
			return a.internal(ctx, "lock project", err)
		}
		cur, err := tx.LockProjectMCPServer(ctx, sqlc.LockProjectMCPServerParams{ProjectID: project, ID: srv})
		if errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchMCPServer()
		} else if err != nil {
			return a.internal(ctx, "read project MCP server", err)
		}
		// The url is judged against the locked row, not the read made before
		// the transaction: if another edit moved it since, a url that was
		// "unchanged" then is a change now and is resolved now.
		if b.URL != nil && *b.URL != cur.Url && *b.URL != validated {
			if err := a.urls.Validate(ctx, *b.URL); err != nil {
				return refusal(err)
			}
		}
		f, drops := apply(cur)
		if err := f.validateShape(); err != nil {
			return refusal(err)
		}
		if f.authKind == "header" && (cur.AuthKind != "header" || f.headerSecret != cur.HeaderSecretName.String) {
			// Only a new secret name is checked: a toggle of enabled must
			// still work after the secret was deleted.
			if err := checkHeaderSecret(ctx, tx, project, f); err != nil {
				var rule errMCPRule
				if errors.As(err, &rule) {
					return refusal(err)
				}
				return a.internal(ctx, "read project secret", err)
			}
		}
		status, detail := cur.Status, cur.StatusDetail
		if drops {
			if _, err := tx.DeleteProjectMCPOAuth(ctx, srv); err != nil {
				return a.internal(ctx, "drop project MCP connection", err)
			}
			status, detail = initialMCPStatus(f.authKind), ""
			// A server at a new address is a different server: the rules a
			// person stored for the old one do not follow it (IMM-2678). A new
			// redirect address alone leaves the server, and its rules, as they are.
			if f.url != cur.Url || f.authKind != cur.AuthKind {
				if dropped, err = a.dropMCPRules(ctx, tx, project, cur.Name); err != nil {
					return err
				}
			}
		}
		enabled := cur.Enabled
		if b.Enabled != nil {
			enabled = *b.Enabled
		}
		n, err := tx.UpdateProjectMCPServer(ctx, sqlc.UpdateProjectMCPServerParams{
			ID: srv, ProjectID: project, Url: f.url, Transport: f.transport, AuthKind: f.authKind, OauthCallback: f.oauthCallback,
			HeaderName: textOrNull(f.headerName), HeaderSecretName: textOrNull(f.headerSecret),
			Enabled: enabled, Status: status, StatusDetail: detail, UpdatedBy: s.UserID,
		})
		if err == nil && n == 0 {
			err = errors.New("the MCP server row vanished under its project's lock")
		}
		if err != nil {
			return a.internal(ctx, "update project MCP server", err)
		}
		return a.audit(ctx, tx, project, s.UserID, "replace", droppedSubject(cur.Name, dropped))
	})
	if err != nil {
		return nil, err
	}
	if dropped > 0 && a.rulesChanged != nil {
		a.rulesChanged(ctx, project)
	}
	if a.mcpChanged != nil {
		a.mcpChanged(ctx, project)
	}
	a.log.Info("project MCP server changed", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("project", uuidString(project)), zap.String("server", uuidString(srv)), zap.String("by", s.UserID))
	return a.read(ctx, project, srv)
}

// Delete is DELETE /api/v1/projects/{projectID}/mcp-servers/{serverID}: it
// removes the server and, with it, its OAuth row, and writes the audit row in
// the same transaction. A running session keeps the server it started with.
func (a *ProjectMCPServerAPI) Delete(ctx context.Context, in *ProjectMCPServerInput) (*struct{}, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, errMCPCaller()
	}
	project, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	srv, err := parseServerID(in.ServerID)
	if err != nil {
		return nil, err
	}
	prev, err := a.read(ctx, project, srv)
	if err != nil {
		return nil, err
	}
	if a.revoker != nil {
		release, err := a.holdOAuth(ctx, project, srv, func(context.Context) (bool, error) { return true, nil })
		if err != nil {
			return nil, err
		}
		defer release()
	}
	var dropped int64
	err = a.store.inTx(ctx, func(tx projectMCPTx) error {
		dropped = 0
		if _, err := tx.LockProjectForSecrets(ctx, project); errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchProject()
		} else if err != nil {
			return a.internal(ctx, "lock project", err)
		}
		n, err := tx.DeleteProjectMCPServer(ctx, sqlc.DeleteProjectMCPServerParams{ID: srv, ProjectID: project})
		if err != nil {
			return a.internal(ctx, "delete project MCP server", err)
		}
		if n == 0 {
			return errNoSuchMCPServer()
		}
		if dropped, err = a.dropMCPRules(ctx, tx, project, prev.Body.Server.Name); err != nil {
			return err
		}
		return a.audit(ctx, tx, project, s.UserID, "delete", droppedSubject(prev.Body.Server.Name, dropped))
	})
	if err != nil {
		return nil, err
	}
	if dropped > 0 && a.rulesChanged != nil {
		a.rulesChanged(ctx, project)
	}
	if a.mcpChanged != nil {
		a.mcpChanged(ctx, project)
	}
	a.log.Info("project MCP server deleted", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("project", uuidString(project)), zap.String("name", prev.Body.Server.Name), zap.String("by", s.UserID))
	return nil, nil
}

// holdOAuth runs the MCPOAuthRevoker and returns the release of the lock it
// took. A lock that could not be taken refuses the write: going on without it
// is the race the lock closes. An API error from revoke (a 404) is returned
// as it is.
func (a *ProjectMCPServerAPI) holdOAuth(ctx context.Context, project, srv pgtype.UUID, revoke func(context.Context) (bool, error)) (func(), error) {
	release, err := a.revoker(ctx, project, srv, revoke)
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

// droppedSubject is the audit subject of a write that dropped always-allow
// rules: the server's name, and how many rules went with it.
func droppedSubject(name string, dropped int64) string {
	if dropped == 0 {
		return name
	}
	return fmt.Sprintf("%s (dropped %d always-allow rules)", name, dropped)
}

func (a *ProjectMCPServerAPI) audit(ctx context.Context, tx projectMCPTx, project pgtype.UUID, actor, action, name string) error {
	id, err := newUUID()
	if err != nil {
		return a.internal(ctx, "mint audit id", err)
	}
	if err := tx.InsertProjectAuditEvent(ctx, sqlc.InsertProjectAuditEventParams{ID: id, ProjectID: project, Actor: actor,
		Kind: "mcp_server", Action: action, Subject: name}); err != nil {
		return a.internal(ctx, "write project audit event", err)
	}
	return nil
}
