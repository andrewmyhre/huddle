package main

import (
	"net/http"

	"github.com/andrewmyhre/huddle/server"
)

// The always-allow rule routes above the project (IMM-2906, epic IMM-2903). An
// organization's are an Organization Admin's (OrganizationPermissionRules,
// organization scope, under /orgs/{orgID}); the installation's are the global
// Admin's (InstallPermissionRules, global, under /admin/permission-rules,
// because the guard answers 404 for the install organization's id on every
// /orgs/{orgID} route, IMM-2726). A project member reads both through the
// project's own list. No token of any kind holds any of them, and a project's
// switch-off of an inherited rule is PermissionRules: Delete in the project (a
// Project Manager), as docs/roles.md explains.
var (
	organizationPermissionRulesRead   = server.InOrganization(server.Permission{Resource: server.OrganizationPermissionRules, Verb: server.Read})
	organizationPermissionRulesCreate = server.InOrganization(server.Permission{Resource: server.OrganizationPermissionRules, Verb: server.Create})
	organizationPermissionRulesDelete = server.InOrganization(server.Permission{Resource: server.OrganizationPermissionRules, Verb: server.Delete})
	installPermissionRulesRead        = server.Permission{Resource: server.InstallPermissionRules, Verb: server.Read}
	installPermissionRulesCreate      = server.Permission{Resource: server.InstallPermissionRules, Verb: server.Create}
	installPermissionRulesDelete      = server.Permission{Resource: server.InstallPermissionRules, Verb: server.Delete}
)

const (
	tierRuleCreateDesc = "Stores an always-allow rule (a tool name, and a pattern in rule_content or none for the whole tool), as for a project's own rules: 422 for a tool name that is not a tool's own name, a tool no rule can name (AskUserQuestion and the sub-agent tools), a Bash rule with a wildcard, pipe, separator or substitution, a WebFetch rule that is not domain:<host>, and a rule for a personal (mcp__my_) or Huddle Mail tool. An MCP rule must name a server this tier can see: 422 otherwise. A rule the tier already has is returned as it was and not audited. "
	tierRuleNotLive    = " Delivery to sessions comes with IMM-2907: until then a session receives only its project's own rules, so the rule is stored and listed but not yet enforced."
	tierRuleTokens     = "; every token (project, organization and install) is refused."
)

// registerTierPermissionRules registers the organization and install rule
// routes and a project's override routes.
func registerTierPermissionRules(router *server.Router, a *server.TierPermissionRuleAPI) error {
	org := []string{"organization-permission-rules"}
	install := []string{"admin", "install-permission-rules"}
	for _, err := range []error{
		server.Register(router, server.Operation{
			OperationID: "list-organization-permission-rules", Method: http.MethodGet, Path: server.OrganizationPermissionRulesPath,
			Summary:     "List an organization's always-allow rules",
			Description: "The rules the organization set for all its projects, oldest first. A project's members see them, with their tier, in the project's own list. Needs OrganizationPermissionRules: Read in the organization (an Organization Admin or Owner)" + tierRuleTokens + " The install organization is no organization here: 404.",
			Tags:        org, Permission: organizationPermissionRulesRead,
		}, a.ListOrganization),
		server.Register(router, server.Operation{
			OperationID: "create-organization-permission-rule", Method: http.MethodPost, Path: server.OrganizationPermissionRulesPath,
			Summary:     "Add an always-allow rule for an organization",
			Description: tierRuleCreateDesc + "An MCP rule needs a server registered for the organization or for the installation. Writes an audit event (kind permission_rule, in the organization's audit)." + tierRuleNotLive + " Needs OrganizationPermissionRules: Create in the organization (an Organization Admin or Owner)" + tierRuleTokens,
			Tags:        org, Permission: organizationPermissionRulesCreate, DefaultStatus: http.StatusCreated,
		}, a.CreateOrganization),
		server.Register(router, server.Operation{
			OperationID: "delete-organization-permission-rule", Method: http.MethodDelete, Path: server.OrganizationPermissionRulePath,
			Summary:     "Remove an organization's always-allow rule",
			Description: "Removes the rule, its switch-offs in the organization's projects with it, and writes an audit event (kind permission_rule). 404 for a rule the organization does not have: a project's, another organization's and the install tier's are not found here. Needs OrganizationPermissionRules: Delete in the organization (an Organization Admin or Owner)" + tierRuleTokens,
			Tags:        org, Permission: organizationPermissionRulesDelete,
		}, a.DeleteOrganization),

		server.Register(router, server.Operation{
			OperationID: "list-install-permission-rules", Method: http.MethodGet, Path: server.AdminPermissionRulesPath,
			Summary:     "List the installation's always-allow rules",
			Description: "The rules the Admin set for every project of every organization, oldest first. Global Admin only (InstallPermissionRules: Read)" + tierRuleTokens,
			Tags:        install, Permission: installPermissionRulesRead,
		}, a.ListInstall),
		server.Register(router, server.Operation{
			OperationID: "create-install-permission-rule", Method: http.MethodPost, Path: server.AdminPermissionRulesPath,
			Summary:     "Add an always-allow rule for the installation",
			Description: tierRuleCreateDesc + "An MCP rule needs a server registered for the installation. Writes an audit event (kind permission_rule, in the instance's audit)." + tierRuleNotLive + " Global Admin only (InstallPermissionRules: Create)" + tierRuleTokens,
			Tags:        install, Permission: installPermissionRulesCreate, DefaultStatus: http.StatusCreated,
		}, a.CreateInstall),
		server.Register(router, server.Operation{
			OperationID: "delete-install-permission-rule", Method: http.MethodDelete, Path: server.AdminPermissionRulePath,
			Summary:     "Remove the installation's always-allow rule",
			Description: "Removes the rule, its switch-offs in every project with it, and writes an audit event (kind permission_rule). 404 for a rule that is not the installation's. Global Admin only (InstallPermissionRules: Delete)" + tierRuleTokens,
			Tags:        install, Permission: installPermissionRulesDelete,
		}, a.DeleteInstall),

		server.Register(router, server.Operation{
			OperationID: "put-project-permission-rule-override", Method: http.MethodPut, Path: server.ProjectPermissionRuleOverridePath,
			Summary:     "Switch an inherited always-allow rule off for a project",
			Description: "For a rule the project inherits from its organization or the installation, and that no nearer tier's copy of the same rule hides. A project's own rule is deleted instead (404 here), as is an unknown id or another organization's rule. Stores the project's choice not to use the rule and answers the rule as the project's list now shows it (switched_off true). Idempotent; only a change writes an audit event (kind permission_rule, action disable). Switching off the organization's copy of a rule the installation also holds removes the rule from the project and does not uncover the install copy. Needs PermissionRules: Delete in the project (a Project Manager)" + tierRuleTokens,
			Tags:        []string{"conversations"}, Permission: permissionRulesDelete,
		}, a.PutOverride),
		server.Register(router, server.Operation{
			OperationID: "delete-project-permission-rule-override", Method: http.MethodDelete, Path: server.ProjectPermissionRuleOverridePath,
			Summary:     "Use an inherited always-allow rule in a project again",
			Description: "Removes the project's switch-off, so it inherits the rule as its tier set it. Idempotent: 200 with the rule whether or not a switch-off was stored, and only a change writes an audit event (action enable). 404 for a rule the project does not inherit. Needs PermissionRules: Delete in the project (a Project Manager)" + tierRuleTokens,
			Tags:        []string{"conversations"}, Permission: permissionRulesDelete,
		}, a.DeleteOverride),
	} {
		if err != nil {
			return err
		}
	}
	return nil
}
