package main

import (
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/secretbox"
	"github.com/andrewmyhre/huddle/server"
)

// wireMCPOAuth builds the MCP OAuth API and connects it: it revokes a deleted
// server's tokens through the registry, and it is the token source of the
// proxy's store. d.projectMCP and d.mcpStore must exist.
func wireMCPOAuth(d *deps, pool *pgxpool.Pool, box *secretbox.Box, sessions server.SessionStore, authz server.Authorizer, callback string, log *zap.Logger) error {
	a, err := server.NewPGMCPOAuthAPI(pool, box, mcpStates(sessions), authz, callback, log)
	if err != nil {
		return fmt.Errorf("mcp oauth: %w", err)
	}
	d.projectMCPOAuth = a
	d.projectMCP.WithOAuthRevoker(a.RevokeAndHold)
	d.tieredMCP.WithOAuthRevoker(a.RevokeAndHold)
	d.personalMCP = server.NewPersonalMCPServerAPI(pool, log).WithOAuthRevoker(a.RevokeAndHold)
	d.mcpStore.SetOAuth(a)
	return nil
}

// mcpStates is the pending-sign-in store: core's session store, or none
// without Redis. A nil interface, not a typed nil, so the API can tell.
func mcpStates(s server.SessionStore) server.MCPOAuthStateStore {
	if s == nil {
		return nil
	}
	return s
}

// The MCP OAuth permissions (IMM-2674): connecting changes the server, so it
// is ProjectMCPServers: Patch; disconnecting removes its credentials, so
// Delete. The callback needs only a session: the record the sign-in
// started with names the user who may finish it.
var (
	mcpOAuthConnect    = projectMCPPatch
	mcpOAuthDisconnect = projectMCPDelete
)

// registerMCPOAuth registers the MCP OAuth routes.
func registerMCPOAuth(router *server.Router, a *server.MCPOAuthAPI) error {
	tags := []string{"project-mcp-servers"}
	for _, err := range []error{
		server.Register(router, server.Operation{
			OperationID: "connect-project-mcp-server", Method: http.MethodPost, Path: server.ProjectMCPServerConnectPath,
			Summary:     "Start signing in to a project's MCP server",
			Description: "Discovers the server's authorization server (RFC 9728, RFC 8414), registers a client with it (RFC 7591) unless one is stored, and returns the url to send the browser to (PKCE S256, resource indicator). The sign-in must finish within expires_in seconds, once. The scope asked for is the offered scopes without any whose name contains write, unless allow_write is true or scope overrides. Connecting again (Reconnect) reuses the registered client and leaves the old tokens in place until the new sign-in completes. 409 with code needs_manual_client when the server has no dynamic registration and no client is stored (PATCH .../oauth-client first); 422 for a server that is not auth_kind oauth, or whose authorization endpoints are not public; 502 when its metadata or registration is unreachable or refused; 503 when this deployment has no callback address. The connection is shared: every member's sessions act as the person who connects it. Needs ProjectMCPServers: Patch in the project (a Project Manager); every token (project, organization and install) is refused.",
			Tags:        tags, Permission: mcpOAuthConnect,
		}, a.Connect),
		server.Register(router, server.Operation{
			OperationID: "mcp-oauth-callback", Method: http.MethodGet, Path: server.MCPOAuthCallbackPath,
			Summary:     "Finish signing in to an MCP server (browser route)",
			Description: "Where the authorization server sends the browser back to. Always answers 302 to /projects?edit=<project>&tab=mcp&mcp_server=<server name>&mcp_result=connected (for an organization server /orgs/<organization id>?tab=mcp..., for an install server /admin?tab=mcp...), or mcp_result=error with mcp_error denied, expired, user, server, exchange or failed (an unknown or timed-out state names no project). The state is single use and ten minutes old at most; only the user who started the sign-in may finish it. Never echoes the authorization server's own text. Needs a session; every token (project, organization and install) is refused.",
			Tags:        tags, Permission: server.Authenticated, DefaultStatus: http.StatusFound,
		}, a.Callback),
		server.Register(router, server.Operation{
			OperationID: "disconnect-project-mcp-server", Method: http.MethodPost, Path: server.ProjectMCPServerDisconnectPath,
			Summary:     "Disconnect a project's MCP server",
			Description: "Revokes the server's tokens at its authorization server (RFC 7009, best effort: a failure never blocks) and drops them. The registered client is kept, so Connect works again. Sets status needs_auth. Needs ProjectMCPServers: Delete in the project; every token (project, organization and install) is refused.",
			Tags:        tags, Permission: mcpOAuthDisconnect,
		}, a.Disconnect),
		server.Register(router, server.Operation{
			OperationID: "set-project-mcp-server-oauth-client", Method: http.MethodPatch, Path: server.ProjectMCPServerOAuthClientPath,
			Summary:     "Set the OAuth client of an MCP server by hand",
			Description: "For a server whose authorization server has no dynamic client registration: the client id (and secret, write-only and never returned) registered with it by hand. Replaces any earlier client and drops the tokens, which were issued to it. Connect afterwards. 422 for an empty or oversized value or a server that is not auth_kind oauth. Needs ProjectMCPServers: Patch in the project; every token (project, organization and install) is refused.",
			Tags:        tags, Permission: projectMCPPatch,
		}, a.SetClient),
		server.Register(router, server.Operation{
			OperationID: "complete-project-mcp-server-oauth", Method: http.MethodPost, Path: server.ProjectMCPServerOAuthCompletePath,
			Summary:     "Finish a paste-back sign-in to an MCP server",
			Description: "The second half of a sign-in for a server whose oauth_callback is loopback (a provider that refuses Huddle's own callback address). After signing in, the browser is sent to http://127.0.0.1:33418/callback and fails to load it; the person pastes that page's address as url (the whole address, or just its query ?code=...&state=...). Refused with 422 unless the address names 127.0.0.1 or localhost, port 33418, path /callback, and for a provider's own error (error and error_description in the address) with 422 code provider_error and its cleaned text. The state must name a pending loopback sign-in of this server and project, started by the caller, no older than ten minutes; it is single use and is taken before the caller, server and age are judged, so any refusal after it burns the sign-in (410 code expired for an unknown, used, old or mismatched one; 403 code wrong_user for another person's). Then exchanges the code with the stored PKCE verifier and the loopback redirect URI, and returns the server (connected). The address is never logged. Needs ProjectMCPServers: Patch in the project; every token (project, organization and install) is refused.",
			Tags:        tags, Permission: projectMCPPatch,
		}, a.Complete),
	} {
		if err != nil {
			return err
		}
	}
	return nil
}
