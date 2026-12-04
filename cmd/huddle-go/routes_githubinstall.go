package main

import (
	"net/http"

	"github.com/andrewmyhre/huddle/server"
)

// registerGitHubInstall registers the two routes of the GitHub App install flow
// (IMM-2981, ADR 0004 section 8.1). Start needs OrganizationIntegrations:
// Patch in the organization, the permission that installs an integration.
// Setup is the App's Setup URL: GitHub sends the admin's browser to it, so it
// only needs a signed-in session (Authenticated); the handler then requires
// the one-time state it issued to that same user and re-checks the admin
// permission before it binds anything.
func registerGitHubInstall(router *server.Router, a *server.GitHubInstallAPI) error {
	if err := server.Register(router, server.Operation{
		OperationID: "start-github-install", Method: http.MethodPost, Path: server.GitHubInstallPath,
		Summary:     "Start installing the Huddle GitHub App for an organization",
		Description: "Returns the App's install URL on github.com carrying a one-time state bound to this organization and caller (10 minutes, single use). 409 while the operator has not configured the App. Needs OrganizationIntegrations: Patch in the organization (an Organization Admin or Owner). Every token (project, organization and install) is refused.",
		Permission:  organizationIntegrationsPatch, Tags: []string{"organization-integrations"},
	}, a.Start); err != nil {
		return err
	}
	return server.Register(router, server.Operation{
		OperationID: "github-install-setup", Method: http.MethodGet, Path: server.GitHubSetupPath,
		Summary:     "Finish installing the Huddle GitHub App (the App's Setup URL)",
		Description: "GitHub sends the admin's browser here after the install, with installation_id, setup_action and the state Start issued. The state must be unused, unexpired and issued to the signed-in caller (otherwise 400), and the caller must still hold OrganizationIntegrations: Patch in that organization (otherwise 403). The installation id is never trusted: the caller's own GitHub token (from the OAuth code) must list it among their installations for this App, then it is looked up with the App's own credentials, and an installation another organization holds is refused. Answers 303 to the organization's Integrations page with ?github=<code> (installed, pending_approval, installation_not_found, installation_suspended, installation_claimed, installation_invalid, installation_not_yours, github_unavailable).",
		Permission:  server.Authenticated, Tags: []string{"organization-integrations"},
	}, a.Setup)
}
