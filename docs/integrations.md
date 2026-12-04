# Organization integrations

The routes that install and configure an organization's integrations (IMM-2995, epic IMM-2989, ADR 0004 sections 3.3 and 3.4). The table is `organization_integrations` (migration 000086, one row per organization and kind). An `integrations.Integration` (the registry, by kind) says which fields it has, which are secret and its own validation; the core in `server/organizationintegrations.go` owns the row, the sealing and the audit.

| Route | Permission | Notes |
|---|---|---|
| `GET /api/v1/orgs/{orgID}/integrations` | `OrganizationIntegrations: Read` | `{integrations: [...]}`, installed kinds only |
| `GET /api/v1/orgs/{orgID}/integrations/kinds` | `OrganizationIntegrations: Read` | `{kinds: [...]}`, the registered kinds with their field schemas (IMM-2999); empty while none is compiled in |
| `GET /api/v1/orgs/{orgID}/integrations/{kind}` | `OrganizationIntegrations: Read` | 404 while not installed |
| `PUT /api/v1/orgs/{orgID}/integrations/{kind}` | `OrganizationIntegrations: Patch` | install or replace; 404 for an unregistered kind, 409 for a GitHub installation or Slack team another organization holds, 422 names the rule broken |
| `DELETE /api/v1/orgs/{orgID}/integrations/{kind}` | `OrganizationIntegrations: Delete` | removes the row and its project links; 404 while not installed |

An answer is `{id, kind, enabled, config, secrets_set, updated_by, created_at, updated_at}`. `config` is the public fields; `secrets_set` names the secret fields that have a value. A secret is never returned.

## Secrets

A PUT carries `config` (public fields, by name) and `secrets` (secret fields, by name). All of an integration's secret fields are one JSON object sealed as one secretbox into `secrets_ciphertext`, with the additional data `integrationAAD(row id, "secrets")`, so a box moved to another integration's row does not open. A secret left out keeps its stored value (an empty string counts as left out); a required secret with none stored is 422. To clear one, remove the integration. Unlike the email backend, no destination check ties a kept secret to unchanged fields: the framework cannot know which public fields a secret is sent to, so an integration whose secret must not follow a changed destination checks that in its `Validate` (which sees the kept secrets).

## Server-set fields

`integrations.Field.ServerSet` marks a public field only the server writes. A request that names one is 422, and a save keeps the stored value. Whatever an integration declares, `installation_id` for GitHub and `team_id` for Slack are server-set: the binding to a GitHub installation happens only through GitHub's setup callback (ADR 0004 G1), so no route takes a typed installation id as proof of ownership.

## Audit

Each save and removal writes an `organization_audit_events` row in the same transaction (kind `integration`, action `set` or `delete`, the integration kind as subject), never carrying a secret.

## Kinds

`GET .../integrations/kinds` is what the settings screen draws from: for each registered kind, `{kind, name, description, icon, docs_url, auth_model, linkable, fields}`, and each field `{name, label, secret, required, server_set}`. `server_set` is true for a field the integration declares `ServerSet` and for the ones the core reserves (`installation_id` of GitHub, `team_id` of Slack), which the screen shows read-only. `linkable` says the kind implements `integrations.Linker`. The list is empty until a story registers an integration, and the screens say so.

## Project links (IMM-2999)

A project links the resources (a repository, a channel) an installed integration offers. The table is `project_integration_links` (migration 000086, one row per project, integration, resource kind and resource id).

| Route | Permission | Notes |
|---|---|---|
| `GET /api/v1/projects/{projectID}/integrations` | `ProjectIntegrations: Read` | every member: `{links, linkable}`; `linkable` is the enabled integrations of the project's organization that implement `Linker` |
| `GET /api/v1/projects/{projectID}/integrations/candidates/{kind}` | `ProjectIntegrations: Create` | what `Linker.Candidates` offers the caller, each marked `linked`; 404 while the organization has not installed the kind, 422 while it is turned off or has nothing to link, 502 when the provider fails |
| `POST /api/v1/projects/{projectID}/integrations` | `ProjectIntegrations: Create` | body `{kind, resource_kind, resource_id}`; 201 with the link; 409 for a resource already linked |
| `DELETE /api/v1/projects/{projectID}/integrations/links/{linkID}` | `ProjectIntegrations: Delete` | 404 for a link the project does not have, including another project's |

There is no Patch: a link is made or removed. The candidates route needs Create, not Read, because it shows the provider's resources as the caller; a member who can only read sees the links.

The client names a kind, a resource kind and a resource id and nothing else. The server finds the integration in the project's own organization (never one named by the client), asks `Linker.Candidates` for the caller and takes the link only when that exact pair is offered and `Linker.Allowed` agrees, then stores the label the integration gave. A resource that is not offered, does not exist or the caller cannot see is 422 with the same words. The `Linker` runs with the integration's stored secrets opened for it and a `Host` whose HTTP client refuses every request until the public-address client is wired (a `Linker` that needs the network fails closed).

Each link and unlink writes an `organization_audit_events` row on the project's organization (kind `integration`, action `set` or `delete`, subject `<kind> link <resource kind>:<resource id>`, cut to 200 characters), in the same transaction. `project_audit_events` has no `integration` kind and this story adds no migration.

## UI

The organization's Integrations tab (Organization Admin or Owner) lists the kinds, installs, edits, turns on and off and removes (an in-page confirmation) each. A secret input is always empty, with a "Stored. Leave empty to keep it." placeholder while one is stored; the screen never receives a secret. The project's Integrations tab (project settings, every member) lists the links, and a Project Manager links from the candidates and unlinks. With no integration compiled in, both say so.

## Your own connections

IMM-3002, ADR 0004 section 5.2. A person's own tokens for an organization's integration (their Google account, their Slack user) live in `user_integration_connections`, one row per (user, organization integration), and go with the integration when it is deleted (foreign key cascade).

- `GET /api/v1/me/integrations` lists the caller's own connections: kind, account label, scopes, status (`connected` or `needs_reauth`) and times.
- `DELETE /api/v1/me/integrations/{connectionID}` revokes one: the row and its sealed tokens are deleted and the answer is 204. An id that is not the caller's is 404, the same as one that does not exist, for an Organization Owner and the global Admin too.
- Both routes are `Authenticated`: any signed-in user, every token refused. No answer carries a token.
- There is **no connect route**. A client can never post a token for itself. A provider's own callback (the Google OAuth callback, the Slack link flow) calls `UserIntegrationsAPI.ConnectUser` on the server with the tokens the provider returned; a second call for the same person replaces the first and keeps the row id. It refuses an integration the organization has not installed or has disabled.
- The tokens (access, refresh, expiry) are one JSON object sealed as one box under `userIntegrationAAD(connection id, "tokens")`, so a box copied to another row or column does not open. Server-side code reads them with `OpenTokens`.
- **Gap against ADR 0004 5.2:** the ADR says a revoke calls the provider (RFC 7009) before deleting the row. This does not, because no provider is registered yet. It is deferred to each provider story (IMM-3009 Slack, IMM-3016 and IMM-3017 Google); until then a revoke only forgets the tokens and the grant stays live at the provider.
- The row id is a version 5 UUID of the person and the integration, so concurrent connects all seal under the id the stored row has. `ConnectUser` refuses a person who is not bound in the integration's organization (the organization or one of its projects) with `ErrNotOrganizationMember`. `OpenTokens` answers `ErrNoConnection` when the integration is disabled or the person is no longer bound there; `List` still shows the row so it can be revoked.
- Connections are not written to the organization audit log: they are a person's own, not an organization setting.

Not here: the connection test (`/{kind}/test`).
