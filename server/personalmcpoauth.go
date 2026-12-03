package server

import (
	"context"
	"strings"
)

// The OAuth routes of a personal MCP server (IMM-2746): the flow of
// mcpoauth.go and mcpoauth_loopback.go over the personal realm (mcprealm.go)
// of the signed-in user. Every route is a thin entry that takes the caller's
// own subject as the realm's owner and runs the shared body, so a server is
// found by the caller's subject and never by a project, an id alone or a
// permission: another user's server is 404, as one that does not exist.
//
// A pending sign-in record carries tier=personal, and the shared steps check
// the record's realm against the route's own, so a project sign-in cannot be
// finished through a personal route or the other way round. The state's user
// is the caller as before, and the server is read again by that same user
// when the sign-in finishes, so a server that was removed meanwhile ends the
// sign-in.

// The paths of the personal OAuth routes.
const (
	MeMCPServerConnectPath       = MeMCPServerPath + "/connect"
	MeMCPServerDisconnectPath    = MeMCPServerPath + "/disconnect"
	MeMCPServerOAuthClientPath   = MeMCPServerPath + "/oauth-client"
	MeMCPServerOAuthCompletePath = MeMCPServerPath + "/oauth/complete"
)

// mcpTierPersonalRec is the "tier" value of a personal server's pending
// sign-in record.
const mcpTierPersonalRec = MCPTierPersonal

// personalCaller is the caller's subject, or the personal routes' refusal.
func personalCaller(ctx context.Context) (string, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return "", errPersonalMCPCaller()
	}
	return s.UserID, nil
}

// ConnectPersonalMCPServerInput is the request of POST /api/v1/me/mcp-servers/{serverID}/connect.
type ConnectPersonalMCPServerInput struct {
	ServerID string `path:"serverID" format:"uuid" doc:"The server's id."`
	Body     struct {
		AllowWrite bool   `json:"allow_write,omitempty" doc:"Ask for every scope the authorization server offers, write scopes included. Off by default: the connection then asks for the offered scopes without any whose name contains \"write\"."`
		Scope      string `json:"scope,omitempty" doc:"Overrides the scope asked for, space separated. Empty uses the rule above."`
	}
}

// ConnectPersonal is POST /api/v1/me/mcp-servers/{serverID}/connect.
func (a *MCPOAuthAPI) ConnectPersonal(ctx context.Context, in *ConnectPersonalMCPServerInput) (*ConnectProjectMCPServerOutput, error) {
	user, err := personalCaller(ctx)
	if err != nil {
		return nil, err
	}
	return a.connect(ctx, personalMCPRealm(user), in.ServerID, in.Body.AllowWrite, in.Body.Scope)
}

// CompletePersonalMCPOAuthInput is the request of POST /api/v1/me/mcp-servers/{serverID}/oauth/complete.
type CompletePersonalMCPOAuthInput struct {
	ServerID string `path:"serverID" format:"uuid" doc:"The server's id."`
	Body     struct {
		URL string `json:"url" doc:"The address the browser showed after signing in (http://127.0.0.1:33418/callback?code=...&state=...), or just its query (?code=...&state=...)."`
	}
}

// CompletePersonal is POST /api/v1/me/mcp-servers/{serverID}/oauth/complete.
func (a *MCPOAuthAPI) CompletePersonal(ctx context.Context, in *CompletePersonalMCPOAuthInput) (*ProjectMCPServerOutput, error) {
	user, err := personalCaller(ctx)
	if err != nil {
		return nil, err
	}
	return a.complete(ctx, personalMCPRealm(user), in.ServerID, in.Body.URL)
}

// DisconnectPersonal is POST /api/v1/me/mcp-servers/{serverID}/disconnect.
func (a *MCPOAuthAPI) DisconnectPersonal(ctx context.Context, in *PersonalMCPServerInput) (*ProjectMCPServerOutput, error) {
	user, err := personalCaller(ctx)
	if err != nil {
		return nil, err
	}
	return a.disconnect(ctx, personalMCPRealm(user), in.ServerID)
}

// SetPersonalMCPOAuthClientInput is the request of PATCH /api/v1/me/mcp-servers/{serverID}/oauth-client.
type SetPersonalMCPOAuthClientInput struct {
	ServerID string `path:"serverID" format:"uuid" doc:"The server's id."`
	Body     struct {
		ClientID     string `json:"client_id" doc:"The OAuth client id registered with the authorization server by hand."`
		ClientSecret string `json:"client_secret,omitempty" doc:"Write-only: never returned. Absent for a public client."`
	}
}

// SetClientPersonal is PATCH /api/v1/me/mcp-servers/{serverID}/oauth-client.
func (a *MCPOAuthAPI) SetClientPersonal(ctx context.Context, in *SetPersonalMCPOAuthClientInput) (*ProjectMCPServerOutput, error) {
	user, err := personalCaller(ctx)
	if err != nil {
		return nil, err
	}
	return a.setClient(ctx, personalMCPRealm(user), in.ServerID, in.Body.ClientID, in.Body.ClientSecret)
}

// validMCPClient is the size rule of a manual client.
func validMCPClient(id, secret string) bool {
	return id != "" && id == strings.TrimSpace(id) && len(id) <= maxMCPClientID && len(secret) <= maxMCPClientSecret
}
