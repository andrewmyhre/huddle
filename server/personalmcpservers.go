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
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Personal MCP servers (IMM-2746, plan item 4f of docs/personal-organization.md,
// epic IMM-2724). A server a user adds in their own account settings connects
// the user's own account: its one OAuth connection is theirs, and only they
// ever see or use it. Its name starts my_ (validateMCPServerName), so its tools
// are mcp__my_<name>__tool.
//
// Authorization is ownership and nothing else. The routes are Authenticated,
// which refuses a project token (a token is not a person), and every query is
// keyed by the signed-in user's own subject, which the handler reads from the
// session and never from the request. So there is no permission an Admin
// could hold that reaches another user's server: asking for one by id is the
// same 404 as asking for one that does not exist.
//
// Differences from the project registry (projectmcpservers.go):
//   - auth_kind is oauth or none. A header server sends a project secret, and
//     a user has no secrets to name.
//   - at most MaxPersonalMCPServers per user, counted under a lock on the
//     user's row.
//   - no audit row (the audit log is per project) and no always-allow rules
//     to drop (rules are per project).
//   - a server never changes tier: no write here sets project_id,
//     organization_id or owner_user_id after the insert. The
//     project_mcp_overrides trigger does not re-check inheritance when those
//     change (IMM-2741's review), so that is a property to keep.
//
// Nothing here returns a secret. The tokens and client secret live in
// project_mcp_oauth, sealed, and are reached through the OAuth routes of
// personalmcpoauth.go.

// MaxPersonalMCPServers is how many servers one user may have. Any signed-in
// user can make the API pod connect to a URL of their choosing, so the count
// is small.
const MaxPersonalMCPServers = 10

// The personal routes' paths.
const (
	// MeMCPServersPath lists (GET) and registers (POST) the signed-in user's
	// own MCP servers, and MeMCPServerPath reads, edits and removes one.
	MeMCPServersPath = MePath + "/mcp-servers"
	MeMCPServerPath  = MeMCPServersPath + "/{serverID}"
)

// personalMCPStore is what the API reads and writes through. pgPersonalMCPStore
// is Postgres; a test may use a fake.
type personalMCPStore interface {
	ListPersonalMCPServers(ctx context.Context, owner pgtype.Text) ([]sqlc.ListPersonalMCPServersRow, error)
	GetPersonalMCPServer(ctx context.Context, arg sqlc.GetPersonalMCPServerParams) (sqlc.GetPersonalMCPServerRow, error)
	inTx(ctx context.Context, fn func(personalMCPTx) error) error
}

// personalMCPTx is a write's transaction.
type personalMCPTx interface {
	LockMCPOwner(ctx context.Context, subject string) (string, error)
	CountPersonalMCPServers(ctx context.Context, owner pgtype.Text) (int64, error)
	GetPersonalMCPServerIDByName(ctx context.Context, arg sqlc.GetPersonalMCPServerIDByNameParams) (pgtype.UUID, error)
	InsertPersonalMCPServer(ctx context.Context, arg sqlc.InsertPersonalMCPServerParams) (sqlc.ProjectMcpServer, error)
	LockPersonalMCPServer(ctx context.Context, arg sqlc.LockPersonalMCPServerParams) (sqlc.ProjectMcpServer, error)
	UpdatePersonalMCPServer(ctx context.Context, arg sqlc.UpdatePersonalMCPServerParams) (int64, error)
	DeletePersonalMCPServer(ctx context.Context, arg sqlc.DeletePersonalMCPServerParams) (int64, error)
	DeleteProjectMCPOAuth(ctx context.Context, serverID pgtype.UUID) (int64, error)
}

type pgPersonalMCPStore struct {
	*sqlc.Queries
	pool *pgxpool.Pool
}

func (s pgPersonalMCPStore) inTx(ctx context.Context, fn func(personalMCPTx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return fn(sqlc.New(tx)) })
}

// PersonalMCPServerAPI serves the signed-in user's own MCP server routes.
type PersonalMCPServerAPI struct {
	store   personalMCPStore
	log     *zap.Logger
	urls    mcpURLPolicy
	revoker MCPOAuthRevoker
	// mcpChanged tells running sessions that a personal server was created,
	// changed or deleted (IMM-2774); the project is the zero UUID, a personal
	// server having none.
	mcpChanged func(ctx context.Context, project pgtype.UUID)
}

// NewPersonalMCPServerAPI returns the personal MCP server handlers. pool is
// used only when a handler runs, so the OpenAPI command passes nil.
func NewPersonalMCPServerAPI(pool *pgxpool.Pool, log *zap.Logger) *PersonalMCPServerAPI {
	if log == nil {
		log = zap.NewNop()
	}
	a := &PersonalMCPServerAPI{log: log.With(zap.String("scope", logging.ScopeAPI)), urls: mcpURLPolicy{personal: true}}
	if pool != nil {
		a.store = pgPersonalMCPStore{Queries: sqlc.New(pool), pool: pool}
	}
	return a
}

// WithMCPChanged sets the hook run after a personal server is created,
// changed or deleted (SessionAPI.MCPChanged, IMM-2774).
func (a *PersonalMCPServerAPI) WithMCPChanged(fn func(ctx context.Context, project pgtype.UUID)) *PersonalMCPServerAPI {
	a.mcpChanged = fn
	return a
}

func (a *PersonalMCPServerAPI) notifyMCP(ctx context.Context) {
	if a.mcpChanged != nil {
		a.mcpChanged(ctx, pgtype.UUID{})
	}
}

// WithOAuthRevoker sets the hook that revokes a server's tokens before a
// patch or delete drops them (MCPOAuthRevoker) and returns a.
func (a *PersonalMCPServerAPI) WithOAuthRevoker(r MCPOAuthRevoker) *PersonalMCPServerAPI {
	a.revoker = r
	return a
}

func errPersonalMCPCaller() error {
	return huma.Error403Forbidden("only a signed-in user has personal MCP servers")
}

func (a *PersonalMCPServerAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the MCP server store failed; try again")
}

// owner is the caller: the one subject every query below is keyed by.
func personalOwner(ctx context.Context) (string, error) {
	s, ok := SessionFromContext(ctx)
	if !ok || s.UserID == "" {
		return "", errPersonalMCPCaller()
	}
	return s.UserID, nil
}

func ownerText(sub string) pgtype.Text { return pgtype.Text{String: sub, Valid: true} }

// PersonalMCPServerInput names one of the caller's servers.
type PersonalMCPServerInput struct {
	ServerID string `path:"serverID" format:"uuid" doc:"The server's id."`
}

// CreatePersonalMCPServerInput is the request of POST /api/v1/me/mcp-servers.
type CreatePersonalMCPServerInput struct {
	Body struct {
		Name          string `json:"name" doc:"Starts with my_, then lower-case letters, digits or single underscores between them; at most 20 characters in all (so 17 after my_), no trailing underscore. The server's tools are mcp__my_<name>__tool."`
		URL           string `json:"url" doc:"The server's endpoint: https, a public host, no user name, password or query. Refused when the host is, or resolves to, a loopback, private, link-local, shared, multicast or cluster address."`
		Transport     string `json:"transport,omitempty" enum:"http,sse" default:"http" doc:"Streamable HTTP or SSE."`
		AuthKind      string `json:"auth_kind,omitempty" enum:"oauth,none" default:"oauth" doc:"oauth (the default): connected with a sign-in. none. A header credential is not available to a personal server."`
		OAuthCallback string `json:"oauth_callback,omitempty" enum:"web,loopback" default:"web" doc:"auth_kind oauth only: web (the default) or loopback, the paste-back sign-in for a provider that refuses Huddle's callback address."`
		Enabled       *bool  `json:"enabled,omitempty" default:"true"`
	}
}

// PatchPersonalMCPServerInput is the request of PATCH /api/v1/me/mcp-servers/{serverID}.
type PatchPersonalMCPServerInput struct {
	ServerID string `path:"serverID" format:"uuid" doc:"The server's id."`
	Body     struct {
		URL           *string `json:"url,omitempty" doc:"A new endpoint, checked as on create. Changing it drops the server's OAuth connection (a token is never sent to a different url) and sets status needs_auth for oauth."`
		Transport     *string `json:"transport,omitempty" enum:"http,sse"`
		AuthKind      *string `json:"auth_kind,omitempty" enum:"oauth,none" doc:"Changing it drops the server's OAuth connection."`
		OAuthCallback *string `json:"oauth_callback,omitempty" enum:"web,loopback" doc:"web or loopback (auth_kind oauth only). Changing it drops the server's OAuth connection, the registered client included; connect again afterwards."`
		Enabled       *bool   `json:"enabled,omitempty"`
	}
}

// List is GET /api/v1/me/mcp-servers: the caller's own servers, by name.
func (a *PersonalMCPServerAPI) List(ctx context.Context, _ *struct{}) (*ListProjectMCPServersOutput, error) {
	owner, err := personalOwner(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := a.store.ListPersonalMCPServers(ctx, ownerText(owner))
	if err != nil {
		return nil, a.internal(ctx, "list personal MCP servers", err)
	}
	out := &ListProjectMCPServersOutput{}
	out.Body.Servers = make([]ProjectMCPServer, 0, len(rows))
	for _, r := range rows {
		out.Body.Servers = append(out.Body.Servers, mcpServerOut(r.ProjectMcpServer, r.OauthConnected, r.ClientSecretSet))
	}
	return out, nil
}

// Get is GET /api/v1/me/mcp-servers/{serverID}. Another user's server is 404.
func (a *PersonalMCPServerAPI) Get(ctx context.Context, in *PersonalMCPServerInput) (*ProjectMCPServerOutput, error) {
	owner, err := personalOwner(ctx)
	if err != nil {
		return nil, err
	}
	srv, err := parseServerID(in.ServerID)
	if err != nil {
		return nil, err
	}
	return a.read(ctx, owner, srv)
}

func (a *PersonalMCPServerAPI) read(ctx context.Context, owner string, srv pgtype.UUID) (*ProjectMCPServerOutput, error) {
	r, err := a.store.GetPersonalMCPServer(ctx, sqlc.GetPersonalMCPServerParams{OwnerUserID: ownerText(owner), ID: srv})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchMCPServer()
	} else if err != nil {
		return nil, a.internal(ctx, "read personal MCP server", err)
	}
	out := &ProjectMCPServerOutput{}
	out.Body.Server = mcpServerOut(r.ProjectMcpServer, r.OauthConnected, r.ClientSecretSet)
	return out, nil
}

// Create is POST /api/v1/me/mcp-servers: it checks the name, the fields and
// the url (SSRF, mcpurl.go) before anything is stored, then, under a lock on
// the user's row, the per-user limit and the name's uniqueness. 422 for a
// name or field the rules refuse or a url they refuse, 409 for a name the
// user already uses and for the limit.
func (a *PersonalMCPServerAPI) Create(ctx context.Context, in *CreatePersonalMCPServerInput) (*ProjectMCPServerOutput, error) {
	owner, err := personalOwner(ctx)
	if err != nil {
		return nil, err
	}
	b := in.Body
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
	if err := validateMCPServerName(b.Name, MCPTierPersonal); err != nil {
		return nil, refusal(err)
	}
	// auth_kind header is refused by validateShape: it needs header fields,
	// and this input has none (a user has no secret to name).
	f := mcpFields{url: b.URL, transport: b.Transport, authKind: b.AuthKind, oauthCallback: b.OAuthCallback}
	if err := f.validateShape(); err != nil {
		return nil, refusal(err)
	}
	if err := a.urls.Validate(ctx, f.url); err != nil {
		return nil, refusal(err)
	}
	id, err := newUUID()
	if err != nil {
		return nil, a.internal(ctx, "mint MCP server id", err)
	}
	err = a.store.inTx(ctx, func(tx personalMCPTx) error {
		if _, err := tx.LockMCPOwner(ctx, owner); errors.Is(err, pgx.ErrNoRows) {
			return errPersonalMCPCaller()
		} else if err != nil {
			return a.internal(ctx, "lock user", err)
		}
		n, err := tx.CountPersonalMCPServers(ctx, ownerText(owner))
		if err != nil {
			return a.internal(ctx, "count personal MCP servers", err)
		}
		if n >= MaxPersonalMCPServers {
			return huma.Error409Conflict("you already have the most personal MCP servers allowed; remove one first")
		}
		if _, err := tx.GetPersonalMCPServerIDByName(ctx, sqlc.GetPersonalMCPServerIDByNameParams{OwnerUserID: ownerText(owner), Name: b.Name}); err == nil {
			return huma.Error409Conflict("you already have an MCP server named " + b.Name)
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return a.internal(ctx, "read personal MCP server", err)
		}
		if _, err := tx.InsertPersonalMCPServer(ctx, sqlc.InsertPersonalMCPServerParams{
			ID: id, OwnerUserID: ownerText(owner), Name: b.Name, Url: f.url, Transport: f.transport, AuthKind: f.authKind,
			OauthCallback: f.oauthCallback, Enabled: enabled, Status: initialMCPStatus(f.authKind),
		}); err != nil {
			return a.internal(ctx, "store personal MCP server", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	a.notifyMCP(ctx)
	a.log.Info("personal MCP server registered", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("server", uuidString(id)), zap.String("name", b.Name), zap.String("by", owner))
	return a.read(ctx, owner, id)
}

// mcpPatchFields is mcpFields after a patch: the url, transport, auth kind
// and redirect choice a patch may change, from cur and the patch's own
// fields, and whether the result drops the OAuth connection (a new url, auth
// kind or redirect address).
func mcpPatchFields(cur sqlc.ProjectMcpServer, url, transport, authKind, callback *string) (mcpFields, bool) {
	f := mcpFields{url: cur.Url, transport: cur.Transport, authKind: cur.AuthKind, oauthCallback: mcpCallbackOf(cur.OauthCallback)}
	if url != nil {
		f.url = *url
	}
	if transport != nil {
		f.transport = *transport
	}
	if authKind != nil {
		f.authKind = *authKind
		if f.authKind != "oauth" {
			// Leaving oauth leaves its redirect choice behind.
			f.oauthCallback = MCPCallbackWeb
		}
	}
	if callback != nil {
		f.oauthCallback = *callback
	}
	return f, f.url != cur.Url || f.authKind != cur.AuthKind || f.oauthCallback != mcpCallbackOf(cur.OauthCallback)
}

// Patch is PATCH /api/v1/me/mcp-servers/{serverID}. The name never changes,
// and neither does the tier. A new url, auth kind or redirect address drops
// the server's OAuth connection, because a token must never be sent to an
// endpoint it was not issued for.
func (a *PersonalMCPServerAPI) Patch(ctx context.Context, in *PatchPersonalMCPServerInput) (*ProjectMCPServerOutput, error) {
	owner, err := personalOwner(ctx)
	if err != nil {
		return nil, err
	}
	srv, err := parseServerID(in.ServerID)
	if err != nil {
		return nil, err
	}
	prev, err := a.read(ctx, owner, srv)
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
	asRow := func(s ProjectMCPServer) sqlc.ProjectMcpServer {
		return sqlc.ProjectMcpServer{Url: s.URL, Transport: s.Transport, AuthKind: s.AuthKind, OauthCallback: s.OAuthCallback}
	}
	// Take the server's lock before the transaction that drops the row, and
	// keep it until the transaction is over (MCPOAuthRevoker).
	if a.revoker != nil && (b.URL != nil || b.AuthKind != nil || b.OAuthCallback != nil) {
		release, err := a.holdOAuth(ctx, srv, func(ctx context.Context) (bool, error) {
			now, err := a.read(ctx, owner, srv)
			if err != nil {
				return false, err
			}
			f, drops := mcpPatchFields(asRow(now.Body.Server), b.URL, b.Transport, b.AuthKind, b.OAuthCallback)
			return drops && f.validateShape() == nil, nil
		})
		if err != nil {
			return nil, err
		}
		defer release()
	}
	err = a.store.inTx(ctx, func(tx personalMCPTx) error {
		cur, err := tx.LockPersonalMCPServer(ctx, sqlc.LockPersonalMCPServerParams{OwnerUserID: ownerText(owner), ID: srv})
		if errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchMCPServer()
		} else if err != nil {
			return a.internal(ctx, "read personal MCP server", err)
		}
		// The url is judged against the locked row, not the read made before
		// the transaction.
		if b.URL != nil && *b.URL != cur.Url && *b.URL != validated {
			if err := a.urls.Validate(ctx, *b.URL); err != nil {
				return refusal(err)
			}
		}
		f, drops := mcpPatchFields(cur, b.URL, b.Transport, b.AuthKind, b.OAuthCallback)
		// A header server needs header fields a personal server never has, so
		// validateShape refuses auth_kind header here.
		if err := f.validateShape(); err != nil {
			return refusal(err)
		}
		status, detail := cur.Status, cur.StatusDetail
		if drops {
			if _, err := tx.DeleteProjectMCPOAuth(ctx, srv); err != nil {
				return a.internal(ctx, "drop personal MCP connection", err)
			}
			status, detail = initialMCPStatus(f.authKind), ""
		}
		enabled := cur.Enabled
		if b.Enabled != nil {
			enabled = *b.Enabled
		}
		n, err := tx.UpdatePersonalMCPServer(ctx, sqlc.UpdatePersonalMCPServerParams{
			ID: srv, OwnerUserID: owner, Url: f.url, Transport: f.transport, AuthKind: f.authKind, OauthCallback: f.oauthCallback,
			Enabled: enabled, Status: status, StatusDetail: detail,
		})
		if err == nil && n == 0 {
			err = errors.New("the MCP server row vanished under its lock")
		}
		if err != nil {
			return a.internal(ctx, "update personal MCP server", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	a.notifyMCP(ctx)
	a.log.Info("personal MCP server changed", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("server", uuidString(srv)), zap.String("by", owner))
	return a.read(ctx, owner, srv)
}

// Delete is DELETE /api/v1/me/mcp-servers/{serverID}: it removes the server
// and, with it, its OAuth row, after revoking its tokens (best effort).
func (a *PersonalMCPServerAPI) Delete(ctx context.Context, in *PersonalMCPServerInput) (*struct{}, error) {
	owner, err := personalOwner(ctx)
	if err != nil {
		return nil, err
	}
	srv, err := parseServerID(in.ServerID)
	if err != nil {
		return nil, err
	}
	prev, err := a.read(ctx, owner, srv)
	if err != nil {
		return nil, err
	}
	if a.revoker != nil {
		release, err := a.holdOAuth(ctx, srv, func(context.Context) (bool, error) { return true, nil })
		if err != nil {
			return nil, err
		}
		defer release()
	}
	err = a.store.inTx(ctx, func(tx personalMCPTx) error {
		n, err := tx.DeletePersonalMCPServer(ctx, sqlc.DeletePersonalMCPServerParams{ID: srv, OwnerUserID: ownerText(owner)})
		if err != nil {
			return a.internal(ctx, "delete personal MCP server", err)
		}
		if n == 0 {
			return errNoSuchMCPServer()
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	a.notifyMCP(ctx)
	a.log.Info("personal MCP server deleted", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("name", prev.Body.Server.Name), zap.String("by", owner))
	return nil, nil
}

// holdOAuth runs the MCPOAuthRevoker for a personal server (it has no
// project, so the project argument is the zero UUID, which the revoker only
// logs) and returns the release of the lock it took.
func (a *PersonalMCPServerAPI) holdOAuth(ctx context.Context, srv pgtype.UUID, revoke func(context.Context) (bool, error)) (func(), error) {
	release, err := a.revoker(ctx, pgtype.UUID{}, srv, revoke)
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
