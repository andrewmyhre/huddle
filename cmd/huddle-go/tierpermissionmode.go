package main

import (
	"net/http"

	"github.com/andrewmyhre/huddle/server"
)

// The default permission mode above the project (IMM-2928). It is stored and
// guarded as the always-allow rules of the same tier are: an organization's is
// an Organization Admin's (OrganizationPermissionRules, in the organization),
// the install's the global Admin's (InstallPermissionRules, under /admin),
// because turning Auto on for every project is the same decision as storing a
// tier-wide always-allow rule. Every write, including back to inherit, needs
// Create. No token of any kind holds either.
const tierModeTokens = "; every token (project, organization and install) is refused."

// registerTierPermissionMode registers the organization and install routes.
func registerTierPermissionMode(router *server.Router, a *server.TierPermissionModeAPI) error {
	org := []string{"organization-permission-rules"}
	install := []string{"admin", "install-permission-rules"}
	for _, err := range []error{
		server.Register(router, server.Operation{
			OperationID: "get-organization-permission-mode", Method: http.MethodGet, Path: server.OrganizationPermissionModePath,
			Summary:     "Read an organization's default permission mode",
			Description: "`mode` is what a new session of a project with no default of its own gets and `source` the tier it comes from; `own_mode` is the organization's own setting (null: unset, so it inherits the install's); `inherited_mode` and `inherited_source` are what `mode` would be if the organization were unset. Needs OrganizationPermissionRules: Read in the organization (an Organization Admin or Owner)" + tierModeTokens + " The install organization is no organization here: 404.",
			Tags:        org, Permission: organizationPermissionRulesRead,
		}, a.GetOrganization),
		server.Register(router, server.Operation{
			OperationID: "set-organization-permission-mode", Method: http.MethodPut, Path: server.OrganizationPermissionModePath,
			Summary:     "Set an organization's default permission mode",
			Description: "Body `{\"mode\": \"ask\" | \"accept_edits\" | \"auto\" | null}`; null clears it so the organization inherits the install's. The mode a new session starts in when its project has no default of its own and the request names none (IMM-2928); a project's own default overrides it, and may be more permissive. Existing sessions are not changed and resume never reads it. Audited when it changes (kind permission_mode, in the organization's audit, `organization default: ask -> auto`). Needs OrganizationPermissionRules: Create in the organization (an Organization Admin or Owner), for every value including null, because inheriting can land on auto" + tierModeTokens,
			Tags:        org, Permission: organizationPermissionRulesCreate,
		}, a.SetOrganization),
		server.Register(router, server.Operation{
			OperationID: "get-install-permission-mode", Method: http.MethodGet, Path: server.AdminPermissionModePath,
			Summary:     "Read the install's default permission mode",
			Description: "`own_mode` is the install's own setting (null: unset, so ask); the rest as for an organization. Global Admin only (InstallPermissionRules: Read)" + tierModeTokens,
			Tags:        install, Permission: installPermissionRulesRead,
		}, a.GetInstall),
		server.Register(router, server.Operation{
			OperationID: "set-install-permission-mode", Method: http.MethodPut, Path: server.AdminPermissionModePath,
			Summary:     "Set the install's default permission mode",
			Description: "Body `{\"mode\": \"ask\" | \"accept_edits\" | \"auto\" | null}`; null clears it (the built-in ask). The last tier a new session falls back to, after its project's and its organization's. Existing sessions are not changed. Audited when it changes (kind permission_mode, in the instance's audit, action patch or delete). Global Admin only (InstallPermissionRules: Create)" + tierModeTokens,
			Tags:        install, Permission: installPermissionRulesCreate,
		}, a.SetInstall),
	} {
		if err != nil {
			return err
		}
	}
	return nil
}
