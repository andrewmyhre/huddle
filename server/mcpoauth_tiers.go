package server

import (
	"context"

	"github.com/andrewmyhre/huddle/db"
)

// The sign-in routes of the organization and install tiers (IMM-2742). They
// are the project tier's routes (mcpoauth.go, mcpoauth_loopback.go) over
// another realm: one shared connection per server, the connecting user's
// account serving everyone the tier reaches, with the same lock, the same
// address checks and the same re-check of the permission when the sign-in
// finishes (OrganizationMCPServers: Patch or InstallMCPServers: Patch).

// The paths of the tiers' OAuth routes.
const (
	OrganizationMCPServerConnectPath       = OrganizationMCPServerPath + "/connect"
	OrganizationMCPServerDisconnectPath    = OrganizationMCPServerPath + "/disconnect"
	OrganizationMCPServerOAuthClientPath   = OrganizationMCPServerPath + "/oauth-client"
	OrganizationMCPServerOAuthCompletePath = OrganizationMCPServerPath + "/oauth/complete"

	AdminMCPServerConnectPath       = AdminMCPServerPath + "/connect"
	AdminMCPServerDisconnectPath    = AdminMCPServerPath + "/disconnect"
	AdminMCPServerOAuthClientPath   = AdminMCPServerPath + "/oauth-client"
	AdminMCPServerOAuthCompletePath = AdminMCPServerPath + "/oauth/complete"
)

// ConnectOrganizationMCPServerInput is the request of POST /orgs/{orgID}/mcp-servers/{serverID}/connect.
type ConnectOrganizationMCPServerInput struct {
	OrgID    string `path:"orgID" doc:"The organization's id or its slug."`
	ServerID string `path:"serverID" format:"uuid" doc:"The server's id."`
	Body     struct {
		AllowWrite bool   `json:"allow_write,omitempty" doc:"Ask for every scope the authorization server offers, write scopes included. Off by default: the connection then asks for the offered scopes without any whose name contains \"write\"."`
		Scope      string `json:"scope,omitempty" doc:"Overrides the scope asked for, space separated. Empty uses the rule above."`
	}
}

// ConnectInstallMCPServerInput is the request of POST /admin/mcp-servers/{serverID}/connect.
type ConnectInstallMCPServerInput struct {
	ServerID string `path:"serverID" format:"uuid" doc:"The server's id."`
	Body     struct {
		AllowWrite bool   `json:"allow_write,omitempty" doc:"Ask for every scope the authorization server offers, write scopes included. Off by default: the connection then asks for the offered scopes without any whose name contains \"write\"."`
		Scope      string `json:"scope,omitempty" doc:"Overrides the scope asked for, space separated. Empty uses the rule above."`
	}
}

// SetOrganizationMCPOAuthClientInput is the request of PATCH /orgs/{orgID}/mcp-servers/{serverID}/oauth-client.
type SetOrganizationMCPOAuthClientInput struct {
	OrgID    string `path:"orgID" doc:"The organization's id or its slug."`
	ServerID string `path:"serverID" format:"uuid" doc:"The server's id."`
	Body     struct {
		ClientID     string `json:"client_id" doc:"The OAuth client id registered with the authorization server by hand."`
		ClientSecret string `json:"client_secret,omitempty" doc:"Write-only: never returned. Absent for a public client."`
	}
}

// SetInstallMCPOAuthClientInput is the request of PATCH /admin/mcp-servers/{serverID}/oauth-client.
type SetInstallMCPOAuthClientInput struct {
	ServerID string `path:"serverID" format:"uuid" doc:"The server's id."`
	Body     struct {
		ClientID     string `json:"client_id" doc:"The OAuth client id registered with the authorization server by hand."`
		ClientSecret string `json:"client_secret,omitempty" doc:"Write-only: never returned. Absent for a public client."`
	}
}

// CompleteOrganizationMCPOAuthInput is the request of POST /orgs/{orgID}/mcp-servers/{serverID}/oauth/complete.
type CompleteOrganizationMCPOAuthInput struct {
	OrgID    string `path:"orgID" doc:"The organization's id or its slug."`
	ServerID string `path:"serverID" format:"uuid" doc:"The server's id."`
	Body     struct {
		URL string `json:"url" doc:"The address the browser showed after signing in (http://127.0.0.1:33418/callback?code=...&state=...), or just its query (?code=...&state=...)."`
	}
}

// CompleteInstallMCPOAuthInput is the request of POST /admin/mcp-servers/{serverID}/oauth/complete.
type CompleteInstallMCPOAuthInput struct {
	ServerID string `path:"serverID" format:"uuid" doc:"The server's id."`
	Body     struct {
		URL string `json:"url" doc:"The address the browser showed after signing in (http://127.0.0.1:33418/callback?code=...&state=...), or just its query (?code=...&state=...)."`
	}
}

// orgRealmOf is the realm of an organization route's id. The guard has
// resolved a slug to the id and answered 404 for the install organization;
// the install organization's id is refused here too, so a caller that
// reaches the handler another way finds no server of the install tier, whose
// rows belong to the admin routes.
func orgRealmOf(raw string) (mcpRealm, error) {
	id, err := parseUUID(raw)
	if err != nil || !id.Valid || uuidString(id) == db.InstallOrganizationID {
		return mcpRealm{}, errNoSuchOrganization()
	}
	return organizationMCPRealm(id), nil
}

// ConnectOrganization is POST /api/v1/orgs/{orgID}/mcp-servers/{serverID}/connect.
func (a *MCPOAuthAPI) ConnectOrganization(ctx context.Context, in *ConnectOrganizationMCPServerInput) (*ConnectProjectMCPServerOutput, error) {
	realm, err := orgRealmOf(in.OrgID)
	if err != nil {
		return nil, err
	}
	return a.connect(ctx, realm, in.ServerID, in.Body.AllowWrite, in.Body.Scope)
}

// DisconnectOrganization is POST /api/v1/orgs/{orgID}/mcp-servers/{serverID}/disconnect.
func (a *MCPOAuthAPI) DisconnectOrganization(ctx context.Context, in *OrganizationMCPServerInput) (*ProjectMCPServerOutput, error) {
	realm, err := orgRealmOf(in.OrgID)
	if err != nil {
		return nil, err
	}
	return a.disconnect(ctx, realm, in.ServerID)
}

// SetOrganizationClient is PATCH /api/v1/orgs/{orgID}/mcp-servers/{serverID}/oauth-client.
func (a *MCPOAuthAPI) SetOrganizationClient(ctx context.Context, in *SetOrganizationMCPOAuthClientInput) (*ProjectMCPServerOutput, error) {
	realm, err := orgRealmOf(in.OrgID)
	if err != nil {
		return nil, err
	}
	return a.setClient(ctx, realm, in.ServerID, in.Body.ClientID, in.Body.ClientSecret)
}

// CompleteOrganization is POST /api/v1/orgs/{orgID}/mcp-servers/{serverID}/oauth/complete.
func (a *MCPOAuthAPI) CompleteOrganization(ctx context.Context, in *CompleteOrganizationMCPOAuthInput) (*ProjectMCPServerOutput, error) {
	realm, err := orgRealmOf(in.OrgID)
	if err != nil {
		return nil, err
	}
	return a.complete(ctx, realm, in.ServerID, in.Body.URL)
}

// ConnectInstall is POST /api/v1/admin/mcp-servers/{serverID}/connect.
func (a *MCPOAuthAPI) ConnectInstall(ctx context.Context, in *ConnectInstallMCPServerInput) (*ConnectProjectMCPServerOutput, error) {
	return a.connect(ctx, installMCPRealm(), in.ServerID, in.Body.AllowWrite, in.Body.Scope)
}

// DisconnectInstall is POST /api/v1/admin/mcp-servers/{serverID}/disconnect.
func (a *MCPOAuthAPI) DisconnectInstall(ctx context.Context, in *InstallMCPServerInput) (*ProjectMCPServerOutput, error) {
	return a.disconnect(ctx, installMCPRealm(), in.ServerID)
}

// SetInstallClient is PATCH /api/v1/admin/mcp-servers/{serverID}/oauth-client.
func (a *MCPOAuthAPI) SetInstallClient(ctx context.Context, in *SetInstallMCPOAuthClientInput) (*ProjectMCPServerOutput, error) {
	return a.setClient(ctx, installMCPRealm(), in.ServerID, in.Body.ClientID, in.Body.ClientSecret)
}

// CompleteInstall is POST /api/v1/admin/mcp-servers/{serverID}/oauth/complete.
func (a *MCPOAuthAPI) CompleteInstall(ctx context.Context, in *CompleteInstallMCPOAuthInput) (*ProjectMCPServerOutput, error) {
	return a.complete(ctx, installMCPRealm(), in.ServerID, in.Body.URL)
}
