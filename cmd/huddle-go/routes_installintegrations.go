package main

import (
	"net/http"

	"github.com/andrewmyhre/huddle/server"
)

// The install tier of an integration's config (IMM-3040): Read for the list
// and a kind, Patch for every change including the GitHub App manifest flow.
// The global Admin alone holds both; no token can.
var (
	installIntegrationsRead  = server.Permission{Resource: server.InstallIntegrations, Verb: server.Read}
	installIntegrationsPatch = server.Permission{Resource: server.InstallIntegrations, Verb: server.Patch}
)

const installIntegrationsNote = " Global Admin only (InstallIntegrations); every token (project, organization and install) is refused. A secret is never returned: an answer says only which are set. The stored value wins: the deployment environment only seeds the first value, and DELETE returns to it."

// registerInstallIntegrations registers the Admin's integration config routes
// and the GitHub App manifest flow.
func registerInstallIntegrations(router *server.Router, a *server.InstallIntegrationsAPI) error {
	tags := []string{"admin", "integrations"}
	ops := []func() error{
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "list-install-integrations", Method: http.MethodGet, Path: server.AdminIntegrationsPath,
				Summary:     "List the install-level config of every integration kind that has one",
				Description: "For each registered kind that lists the global level: its schema, its status (not_configured, configured or invalid, its source seed or stored, env_ignored, with the properties and keywords an invalid config failed on) and the stored public values and the names of the stored secrets." + installIntegrationsNote,
				Tags:        tags, Permission: installIntegrationsRead,
			}, a.List)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "get-install-integration", Method: http.MethodGet, Path: server.AdminIntegrationPath,
				Summary:     "Read one kind's install-level config",
				Description: "404 for a kind that is not registered or has no global level." + installIntegrationsNote,
				Tags:        tags, Permission: installIntegrationsRead,
			}, a.Get)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "set-install-integration", Method: http.MethodPut, Path: server.AdminIntegrationPath,
				Summary:     "Set one kind's install-level config",
				Description: "The request is {config, secrets}: replaces the stored public values and keeps any stored secret the request leaves out. The whole document is validated against the kind's global schema and the kind's own rules (422 names each property and keyword, never a value), sealed, stored and audited in the instance's audit (kind integration), then takes effect at once with no restart." + installIntegrationsNote,
				Tags:        tags, Permission: installIntegrationsPatch,
			}, a.Set)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "delete-install-integration", Method: http.MethodDelete, Path: server.AdminIntegrationPath,
				Summary:     "Remove one kind's stored install-level config",
				Description: "Removes the stored row. When the deployment environment supplied a valid value at startup, that value is stored again at once as the seed (audit action reset); otherwise the kind reads as not configured. Audited. 404 when nothing is stored." + installIntegrationsNote,
				Tags:        tags, Permission: installIntegrationsPatch,
			}, a.Delete)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "start-github-app-manifest", Method: http.MethodPost, Path: server.GitHubManifestPath,
				Summary:     "Start creating the Huddle GitHub App from its manifest",
				Description: "Returns GitHub's new-App URL (carrying a one-time state bound to the caller, 30 minutes, single use) and the form field manifest, built from this deployment's public address (HUDDLE_PUBLIC_URL): webhook, callback and setup URLs, the permissions metadata read, contents write, pull_requests write, checks read, statuses read, issues write and administration read (never workflows), and the events pull_request, check_suite, check_run and repository. The browser POSTs the form to GitHub; GitHub redirects back to the callback. Optional organization names the GitHub organization that should own the App. 409 while the deployment has no public address." + installIntegrationsNote,
				Tags:        tags, Permission: installIntegrationsPatch,
			}, a.ManifestStart)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "github-app-manifest-callback", Method: http.MethodGet, Path: server.GitHubManifestCallbackPath,
				Summary:     "Finish creating the Huddle GitHub App (the manifest's redirect URL)",
				Description: "GitHub sends the Admin's browser here with a one-time code and the state ManifestStart issued. The state must be unused, unexpired and issued to the signed-in caller (otherwise 400). The code is exchanged at GitHub for the App's id, slug, client id and secret, private key and webhook secret, which are stored as the install-level GitHub config (the id as a string of digits). Answers 303 to the Integrations page with ?github=<code> (created, github_unavailable, app_invalid, replace_not_confirmed)." + installIntegrationsNote,
				Tags:        tags, Permission: installIntegrationsPatch,
			}, a.ManifestCallback)
		},
	}
	for _, op := range ops {
		if err := op(); err != nil {
			return err
		}
	}
	return nil
}
