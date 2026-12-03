package main

import (
	"net/http"

	"github.com/andrewmyhre/huddle/server"
)

// The personal MCP server routes (IMM-2746): the signed-in user's own
// servers, under /api/v1/me. They are Authenticated and nothing more: the
// handlers key every read and write by the caller's own subject, so there is
// no permission to hold, and the guard refuses a project token on every
// Authenticated route. An Admin has no more reach here than anyone else.
var personalMCPOwn = server.Authenticated

const personalMCPNote = " Only the signed-in user's own servers: another user's is 404, for an Admin too. Every token (project, organization and install) is refused."

// registerPersonalMCPServers registers the registry routes.
func registerPersonalMCPServers(router *server.Router, a *server.PersonalMCPServerAPI) error {
	tags := []string{"personal-mcp-servers"}
	for _, err := range []error{
		server.Register(router, server.Operation{
			OperationID: "list-my-mcp-servers", Method: http.MethodGet, Path: server.MeMCPServersPath,
			Summary:     "List the signed-in user's own MCP servers",
			Description: "The remote MCP servers the user added in their account settings, by name, with each one's status. oauth_connected and client_secret_set say whether a token and a client secret are stored; no route returns either." + personalMCPNote,
			Tags:        tags, Permission: personalMCPOwn,
		}, a.List),
		server.Register(router, server.Operation{
			OperationID: "create-my-mcp-server", Method: http.MethodPost, Path: server.MeMCPServersPath,
			Summary:     "Add an MCP server to the signed-in user's account",
			Description: "Stores the server for the user. The name starts my_ (its tools are mcp__my_<name>__tool). The url must be https and public: 422 for a loopback, private, link-local, shared, multicast or cluster address (the host is resolved and every address checked), for a user name, password or query in the url, for auth_kind header, and for a name or field the rules refuse; 409 for a name the user already uses and when the user has 10 servers. An oauth server starts needs_auth; connect it with the OAuth routes." + personalMCPNote,
			Tags:        tags, Permission: personalMCPOwn, DefaultStatus: http.StatusCreated,
		}, a.Create),
		server.Register(router, server.Operation{
			OperationID: "get-my-mcp-server", Method: http.MethodGet, Path: server.MeMCPServerPath,
			Summary:     "Read one of the signed-in user's own MCP servers",
			Description: "404 for a server the user does not have." + personalMCPNote,
			Tags:        tags, Permission: personalMCPOwn,
		}, a.Get),
		server.Register(router, server.Operation{
			OperationID: "patch-my-mcp-server", Method: http.MethodPatch, Path: server.MeMCPServerPath,
			Summary:     "Change one of the signed-in user's own MCP servers",
			Description: "Edits the url, transport, auth kind, redirect choice and enabled flag; the name is fixed, and so is the tier. A new url, auth kind or redirect choice drops the OAuth connection (a token is never sent to an endpoint it was not issued for) and resets the status. A changed url is checked as on create. 503 while the server's sign-in is busy; try again." + personalMCPNote,
			Tags:        tags, Permission: personalMCPOwn,
		}, a.Patch),
		server.Register(router, server.Operation{
			OperationID: "delete-my-mcp-server", Method: http.MethodDelete, Path: server.MeMCPServerPath,
			Summary:     "Remove one of the signed-in user's own MCP servers",
			Description: "Revokes the server's tokens at its authorization server (best effort), then removes the server and its OAuth connection. 404 for a server the user does not have. 503 while the server's sign-in is busy; try again." + personalMCPNote,
			Tags:        tags, Permission: personalMCPOwn,
		}, a.Delete),
	} {
		if err != nil {
			return err
		}
	}
	return nil
}

// registerPersonalMCPOAuth registers the OAuth routes of the personal
// servers, on the same handlers as the project routes (server.MCPOAuthAPI).
// The web callback is the project flow's own (GET /api/v1/mcp/oauth/callback):
// the pending record says which tier it is for, and a personal sign-in ends at
// /account?mcp_result=... (the account page, IMM-2750).
func registerPersonalMCPOAuth(router *server.Router, a *server.MCPOAuthAPI) error {
	tags := []string{"personal-mcp-servers"}
	for _, err := range []error{
		server.Register(router, server.Operation{
			OperationID: "connect-my-mcp-server", Method: http.MethodPost, Path: server.MeMCPServerConnectPath,
			Summary:     "Start signing in to one of the signed-in user's own MCP servers",
			Description: "As connecting a project's server: discovers the server's authorization server, registers a client unless one is stored, and returns the url to send the browser to. The web sign-in comes back to /api/v1/mcp/oauth/callback, which redirects to /account?mcp_server=<name>&mcp_result=connected, or mcp_result=error with mcp_error. 409 with code needs_manual_client when the server has no dynamic registration and no client is stored; 422 for a server that is not auth_kind oauth; 502 when its metadata is unreachable or refused." + personalMCPNote,
			Tags:        tags, Permission: personalMCPOwn,
		}, a.ConnectPersonal),
		server.Register(router, server.Operation{
			OperationID: "disconnect-my-mcp-server", Method: http.MethodPost, Path: server.MeMCPServerDisconnectPath,
			Summary:     "Disconnect one of the signed-in user's own MCP servers",
			Description: "Revokes the server's tokens at its authorization server (best effort) and drops them. The registered client is kept. Sets status needs_auth." + personalMCPNote,
			Tags:        tags, Permission: personalMCPOwn,
		}, a.DisconnectPersonal),
		server.Register(router, server.Operation{
			OperationID: "set-my-mcp-server-oauth-client", Method: http.MethodPatch, Path: server.MeMCPServerOAuthClientPath,
			Summary:     "Set the OAuth client of one of the signed-in user's own MCP servers by hand",
			Description: "For a server whose authorization server has no dynamic client registration. Replaces any earlier client and drops the tokens. The secret is write-only. 422 for an empty or oversized value or a server that is not auth_kind oauth." + personalMCPNote,
			Tags:        tags, Permission: personalMCPOwn,
		}, a.SetClientPersonal),
		server.Register(router, server.Operation{
			OperationID: "complete-my-mcp-server-oauth", Method: http.MethodPost, Path: server.MeMCPServerOAuthCompletePath,
			Summary:     "Finish a paste-back sign-in to one of the signed-in user's own MCP servers",
			Description: "The second half of a sign-in for a server whose oauth_callback is loopback, exactly as for a project's server: the person pastes the address the browser could not load. The state must name a pending loopback sign-in of this personal server, started by the caller, no older than ten minutes; it is single use and burns on any refusal after it is taken." + personalMCPNote,
			Tags:        tags, Permission: personalMCPOwn,
		}, a.CompletePersonal),
	} {
		if err != nil {
			return err
		}
	}
	return nil
}
