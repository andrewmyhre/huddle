package main

import (
	"net/http"

	"github.com/andrewmyhre/huddle/server"
)

// The organization and install MCP server routes (IMM-2742, epic IMM-2724).
// An organization's are an Organization Admin's (OrganizationMCPServers,
// organization scope, under /orgs/{orgID}); the installation's are the global
// Admin's (InstallMCPServers, global, under /admin/mcp-servers, because the
// guard answers 404 for the install organization's id on every /orgs/{orgID}
// route, IMM-2726). A project member reads both through the project's own
// list. Neither project token role holds any of them.
//
// Connecting is Patch and disconnecting Delete, as at the project tier.
var (
	organizationMCPRead   = server.InOrganization(server.Permission{Resource: server.OrganizationMCPServers, Verb: server.Read})
	organizationMCPCreate = server.InOrganization(server.Permission{Resource: server.OrganizationMCPServers, Verb: server.Create})
	organizationMCPPatch  = server.InOrganization(server.Permission{Resource: server.OrganizationMCPServers, Verb: server.Patch})
	organizationMCPDelete = server.InOrganization(server.Permission{Resource: server.OrganizationMCPServers, Verb: server.Delete})
	installMCPRead        = server.Permission{Resource: server.InstallMCPServers, Verb: server.Read}
	installMCPCreate      = server.Permission{Resource: server.InstallMCPServers, Verb: server.Create}
	installMCPPatch       = server.Permission{Resource: server.InstallMCPServers, Verb: server.Patch}
	installMCPDelete      = server.Permission{Resource: server.InstallMCPServers, Verb: server.Delete}
)

// registerTieredMCPServers registers the organization and install registry routes.
func registerTieredMCPServers(router *server.Router, a *server.TieredMCPServerAPI) error {
	org := []string{"organization-mcp-servers"}
	install := []string{"admin", "install-mcp-servers"}
	for _, err := range []error{
		server.Register(router, server.Operation{
			OperationID: "list-organization-mcp-servers", Method: http.MethodGet, Path: server.OrganizationMCPServersPath,
			Summary:     "List an organization's MCP servers",
			Description: "The remote MCP servers registered for the organization, which every project of the organization inherits, by name, with each one's status. oauth_connected and client_secret_set say whether a token and a client secret are stored; no route returns either. A project's members see them, with their tier, in the project's own list. Needs OrganizationMCPServers: Read in the organization (an Organization Admin or Owner); every token (project, organization and install) is refused. The install organization is no organization here: 404.",
			Tags:        org, Permission: organizationMCPRead,
		}, a.ListOrganization),
		server.Register(router, server.Operation{
			OperationID: "create-organization-mcp-server", Method: http.MethodPost, Path: server.OrganizationMCPServersPath,
			Summary:     "Register an MCP server for an organization",
			Description: "Stores the server and writes an audit event (kind mcp_server, in the organization's audit). The url must be https and public: 422 for a loopback, private, link-local, shared, multicast or cluster address (the host is resolved and every address checked), for a user name, password or query in the url, and for a name or field the rules refuse, including a name starting with my_ (a user's own servers) and a header server with no header_name or header_value (the value is sealed and write-only, 503 when the server has no credentials key); 409 for a name the organization already uses. A project's own server of the same name shadows it in that project. An oauth server starts needs_auth; connect it with the OAuth routes. The connection is shared: every member of the organization, in every project, acts as the person who connects it. Needs OrganizationMCPServers: Create in the organization (an Organization Admin or Owner); every token (project, organization and install) is refused.",
			Tags:        org, Permission: organizationMCPCreate, DefaultStatus: http.StatusCreated,
		}, a.CreateOrganization),
		server.Register(router, server.Operation{
			OperationID: "get-organization-mcp-server", Method: http.MethodGet, Path: server.OrganizationMCPServerPath,
			Summary:     "Read one of an organization's MCP servers",
			Description: "404 for a server the organization does not have: a project's, another organization's and the install tier's are not found here. Needs OrganizationMCPServers: Read in the organization; every token (project, organization and install) is refused.",
			Tags:        org, Permission: organizationMCPRead,
		}, a.GetOrganization),
		server.Register(router, server.Operation{
			OperationID: "patch-organization-mcp-server", Method: http.MethodPatch, Path: server.OrganizationMCPServerPath,
			Summary:     "Change an organization's MCP server",
			Description: "Edits the url, transport, auth kind, redirect choice and enabled flag; the name and the tier are fixed. A new url or auth kind drops the OAuth connection (a token is never sent to an endpoint it was not issued for), resets the status, and drops the always-allow rules of every project of the organization that used the server. A changed url is checked as on create. A header server's header_value is sealed and write-only: a patch that changes its url or makes it a header server must carry a new header_value (422 otherwise), leaving auth_kind header drops it, and a write that carries one answers 503 when the server has no credentials key. Writes an audit event. 503 while the server's sign-in is busy; try again. Needs OrganizationMCPServers: Patch in the organization; every token (project, organization and install) is refused.",
			Tags:        org, Permission: organizationMCPPatch,
		}, a.PatchOrganization),
		server.Register(router, server.Operation{
			OperationID: "delete-organization-mcp-server", Method: http.MethodDelete, Path: server.OrganizationMCPServerPath,
			Summary:     "Remove an organization's MCP server",
			Description: "Removes the server, its OAuth connection and its per-project overrides, drops the always-allow rules of every project that used it, and writes an audit event. A running session keeps the server it started with. 404 for a server the organization does not have. 503 while the server's sign-in is busy; try again. Needs OrganizationMCPServers: Delete in the organization; every token (project, organization and install) is refused.",
			Tags:        org, Permission: organizationMCPDelete,
		}, a.DeleteOrganization),

		server.Register(router, server.Operation{
			OperationID: "list-install-mcp-servers", Method: http.MethodGet, Path: server.AdminMCPServersPath,
			Summary:     "List the installation's MCP servers",
			Description: "The remote MCP servers registered for the whole installation, which every project of every organization inherits, by name, with each one's status. No route returns a token or a client secret. Global Admin only (InstallMCPServers: Read), and an install token holding it; a project token and an organization token are refused.",
			Tags:        install, Permission: installMCPRead,
		}, a.ListInstall),
		server.Register(router, server.Operation{
			OperationID: "create-install-mcp-server", Method: http.MethodPost, Path: server.AdminMCPServersPath,
			Summary:     "Register an MCP server for the installation",
			Description: "As for an organization (422 for the url, the name and the fields, 409 for a name the installation already uses), except that it is shared by every user of this installation, with the audit event in the instance's audit. Use it for shared-data servers only (a team wiki, a documentation host): personal-data servers belong in a user's own servers. An organization's or a project's server of the same name shadows it there. Global Admin only (InstallMCPServers: Create); every token (project, organization and install) is refused.",
			Tags:        install, Permission: installMCPCreate, DefaultStatus: http.StatusCreated,
		}, a.CreateInstall),
		server.Register(router, server.Operation{
			OperationID: "get-install-mcp-server", Method: http.MethodGet, Path: server.AdminMCPServerPath,
			Summary:     "Read one of the installation's MCP servers",
			Description: "404 for a server that is not the installation's: an organization's or a project's is not found here. Global Admin only (InstallMCPServers: Read), and an install token holding it; a project token and an organization token are refused.",
			Tags:        install, Permission: installMCPRead,
		}, a.GetInstall),
		server.Register(router, server.Operation{
			OperationID: "patch-install-mcp-server", Method: http.MethodPatch, Path: server.AdminMCPServerPath,
			Summary:     "Change the installation's MCP server",
			Description: "As for an organization's server; a new url or auth kind drops the connection and the always-allow rules of every project that used the server. A header server's header_value is sealed and write-only, needs a new header_value when the patch changes its url or makes it a header server (422 otherwise), is dropped when the server leaves auth_kind header, and answers 503 when the server has no credentials key. Global Admin only (InstallMCPServers: Patch).",
			Tags:        install, Permission: installMCPPatch,
		}, a.PatchInstall),
		server.Register(router, server.Operation{
			OperationID: "delete-install-mcp-server", Method: http.MethodDelete, Path: server.AdminMCPServerPath,
			Summary:     "Remove the installation's MCP server",
			Description: "As for an organization's server, across every project that used it. Global Admin only (InstallMCPServers: Delete).",
			Tags:        install, Permission: installMCPDelete,
		}, a.DeleteInstall),
	} {
		if err != nil {
			return err
		}
	}
	return nil
}

// registerTieredMCPOAuth registers the organization and install sign-in
// routes: the project tier's (mcpoauth.go) over another realm. The browser
// callback is the one route, GET /mcp/oauth/callback: the pending sign-in's
// record names its realm.
func registerTieredMCPOAuth(router *server.Router, a *server.MCPOAuthAPI) error {
	org := []string{"organization-mcp-servers"}
	install := []string{"admin", "install-mcp-servers"}
	const shared = " The connection is shared: whoever connects it, "
	for _, err := range []error{
		server.Register(router, server.Operation{
			OperationID: "connect-organization-mcp-server", Method: http.MethodPost, Path: server.OrganizationMCPServerConnectPath,
			Summary:     "Start signing in to an organization's MCP server",
			Description: "As for a project's server (discovery, client registration, PKCE; the browser returns to GET /mcp/oauth/callback, which answers 302 to /orgs/<organization id>?tab=mcp&mcp_server=<server name>&mcp_result=connected or error)." + shared + "every member of the organization, in every project, acts as that person on that host: connect a dedicated account, not a personal one. allow_write is off by default. Needs OrganizationMCPServers: Patch in the organization; every token (project, organization and install) is refused.",
			Tags:        org, Permission: organizationMCPPatch,
		}, a.ConnectOrganization),
		server.Register(router, server.Operation{
			OperationID: "disconnect-organization-mcp-server", Method: http.MethodPost, Path: server.OrganizationMCPServerDisconnectPath,
			Summary:     "Disconnect an organization's MCP server",
			Description: "Revokes the server's tokens at its authorization server (best effort) and drops them; the registered client is kept. Sets status needs_auth. Needs OrganizationMCPServers: Delete in the organization.",
			Tags:        org, Permission: organizationMCPDelete,
		}, a.DisconnectOrganization),
		server.Register(router, server.Operation{
			OperationID: "set-organization-mcp-server-oauth-client", Method: http.MethodPatch, Path: server.OrganizationMCPServerOAuthClientPath,
			Summary:     "Set the OAuth client of an organization's MCP server by hand",
			Description: "As for a project's server: the client id and the write-only client secret, replacing any earlier client and dropping the tokens. Needs OrganizationMCPServers: Patch in the organization.",
			Tags:        org, Permission: organizationMCPPatch,
		}, a.SetOrganizationClient),
		server.Register(router, server.Operation{
			OperationID: "complete-organization-mcp-server-oauth", Method: http.MethodPost, Path: server.OrganizationMCPServerOAuthCompletePath,
			Summary:     "Finish a paste-back sign-in to an organization's MCP server",
			Description: "The second half of a sign-in for a server whose oauth_callback is loopback, as for a project's server. Only the person who started the sign-in may finish it, and the permission is checked again now. Needs OrganizationMCPServers: Patch in the organization.",
			Tags:        org, Permission: organizationMCPPatch,
		}, a.CompleteOrganization),

		server.Register(router, server.Operation{
			OperationID: "connect-install-mcp-server", Method: http.MethodPost, Path: server.AdminMCPServerConnectPath,
			Summary:     "Start signing in to the installation's MCP server",
			Description: "As for a project's server (the browser returns to GET /mcp/oauth/callback, which answers 302 to /admin?tab=mcp&mcp_server=<server name>&mcp_result=connected or error)." + shared + "every user of this installation acts through that account on that host, their data and their audit trail: connect a dedicated service account, never a personal one, and use the install tier for shared-data servers only. allow_write is off by default. Global Admin only (InstallMCPServers: Patch).",
			Tags:        install, Permission: installMCPPatch,
		}, a.ConnectInstall),
		server.Register(router, server.Operation{
			OperationID: "disconnect-install-mcp-server", Method: http.MethodPost, Path: server.AdminMCPServerDisconnectPath,
			Summary:     "Disconnect the installation's MCP server",
			Description: "As for an organization's server. Global Admin only (InstallMCPServers: Delete).",
			Tags:        install, Permission: installMCPDelete,
		}, a.DisconnectInstall),
		server.Register(router, server.Operation{
			OperationID: "set-install-mcp-server-oauth-client", Method: http.MethodPatch, Path: server.AdminMCPServerOAuthClientPath,
			Summary:     "Set the OAuth client of the installation's MCP server by hand",
			Description: "As for a project's server. Global Admin only (InstallMCPServers: Patch).",
			Tags:        install, Permission: installMCPPatch,
		}, a.SetInstallClient),
		server.Register(router, server.Operation{
			OperationID: "complete-install-mcp-server-oauth", Method: http.MethodPost, Path: server.AdminMCPServerOAuthCompletePath,
			Summary:     "Finish a paste-back sign-in to the installation's MCP server",
			Description: "The second half of a sign-in for a server whose oauth_callback is loopback. Global Admin only (InstallMCPServers: Patch).",
			Tags:        install, Permission: installMCPPatch,
		}, a.CompleteInstall),
	} {
		if err != nil {
			return err
		}
	}
	return nil
}
