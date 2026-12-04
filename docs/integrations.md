# Organization integrations

The routes that install and configure an organization's integrations (IMM-2995, epic IMM-2989, ADR 0004 sections 3.3 and 3.4). The table is `organization_integrations` (migration 000086, one row per organization and kind). An `integrations.Integration` (the registry, by kind) says which levels it needs, a JSON Schema for each (secrets marked `writeOnly`, server-set properties `readOnly`) and its own validation; see *Levels* below; the core in `server/organizationintegrations.go` owns the row, the sealing and the audit.

| Route | Permission | Notes |
|---|---|---|
| `GET /api/v1/orgs/{orgID}/integrations` | `OrganizationIntegrations: Read` | `{integrations: [...]}`, installed kinds only |
| `GET /api/v1/orgs/{orgID}/integrations/kinds` | `OrganizationIntegrations: Read` | `{kinds: [...]}`, the registered kinds with their levels and schemas, requirements and global status (IMM-2999, IMM-3025); empty while none is compiled in |
| `GET /api/v1/orgs/{orgID}/integrations/{kind}` | `OrganizationIntegrations: Read` | 404 while not installed |
| `PUT /api/v1/orgs/{orgID}/integrations/{kind}` | `OrganizationIntegrations: Patch` | install or replace; 404 for an unregistered kind, 409 for a GitHub installation or Slack team another organization holds, 422 names the rule broken |
| `DELETE /api/v1/orgs/{orgID}/integrations/{kind}` | `OrganizationIntegrations: Delete` | removes the row and its project links; 404 while not installed |

An answer is `{id, kind, enabled, config, secrets_set, updated_by, created_at, updated_at}`. `config` is the public properties of the org-level schema; `secrets_set` names the secret (`writeOnly`) properties that have a value. A secret is never returned.

## Secrets

A PUT carries `config` (public properties, by name) and `secrets` (secret properties, by name). All of an integration's secret properties are one JSON object sealed as one secretbox into `secrets_ciphertext`, with the additional data `integrationAAD(row id, "secrets")`, so a box moved to another integration's row does not open. A secret left out keeps its stored value (an empty string counts as left out); a required secret with none stored is 422. To clear one, remove the integration: clearing a single secret by sending an empty value is not supported (an empty value keeps it), a known limitation at every level. Unlike the email backend, no destination check ties a kept secret to unchanged fields: the framework cannot know which public fields a secret is sent to, so an integration whose secret must not follow a changed destination checks that in its `Validate` (which sees the kept secrets).

## Server-set fields

A property whose schema says `"readOnly": true` is public and written only by the server (it is never required of a request). A request that names one is 422, and a save keeps the stored value. Whatever an integration declares, `installation_id` for GitHub and `team_id` for Slack are server-set: the binding to a GitHub installation happens only through GitHub's setup callback (ADR 0004 G1), so no route takes a typed installation id as proof of ownership.

## Schema rules the core enforces

`writeOnly` and `readOnly` are honoured only on a direct top-level property. A schema that puts either anywhere else (inside an object or array item, `$defs`, `allOf`/`anyOf`/`oneOf`, `if`/`then`, `additionalProperties`) or uses any `$ref`, `$dynamicRef` or `$recursiveRef` is refused when the kind is registered, because a nested flag would be stored and returned as ordinary public JSON. The compiler loads nothing from `file://` or the network. A 422 from schema validation reports `/path: keyword` for each failure (and the property names a `required` is missing), never a value: kept secrets are part of the validated document, so the validator's own message text is not used. A save keeps only the stored secrets the schema declares now.

## Audit

Each save and removal writes an `organization_audit_events` row in the same transaction (kind `integration`, action `set` or `delete`, the integration kind as subject), never carrying a secret.

## Levels (IMM-3025)

A kind lists the levels it needs, any subset of four, and a JSON Schema (draft 2020-12, an object schema) for each. The schema is compiled when the kind is registered, so a schema that does not compile, a secret that is not a string, a `required` name that is not a property, an unknown or repeated level or a kind that requires itself is refused at startup. The validator is `github.com/santhosh-tekuri/jsonschema/v6`, already a dependency (structured output), so no new module.

| Level | Stored in | Written by | Read by |
|---|---|---|---|
| `global` | nowhere: deploy config at startup | the deployment | server code only (`GlobalConfig.Config`); the kinds route says present and valid, never a value |
| `org` | `organization_integrations` (`config`, sealed `secrets_ciphertext`) | `PUT /api/v1/orgs/{orgID}/integrations/{kind}`, `OrganizationIntegrations: Patch` | `GET`, `OrganizationIntegrations: Read` |
| `project` | `project_integration_configs` (migration 000091, one row per project and integration; cascades with either) | `PUT /api/v1/projects/{projectID}/integrations/config/{kind}`, `ProjectIntegrations: Create` (nobody holds Patch); `DELETE` needs Delete | `GET` the same path, and `configurable` on the project list, `ProjectIntegrations: Read` |
| `user` | columns `config` and `config_secrets_ciphertext` of `user_integration_connections` | `PUT /api/v1/me/integrations/{connectionID}` (Authenticated, own connection only) | `GET /api/v1/me/integrations` |

Every write at every level goes the same way: the request is `{config, secrets}`; a name the schema does not declare, a secret in `config`, a public value in `secrets` or a `readOnly` property is 422; the stored secrets a request leaves out (or sends empty) are kept; server-set values are kept; the whole document (public and secrets together) is validated against the level's schema (422 naming the failing properties and keywords, never a value of a secret); then the kind's own `Validate(ctx, level, cfg)` runs, with secrets redacted from its message. Secrets are returned only as `secrets_set`, a list of names.

Each level's secrets are one JSON object sealed as one secretbox bound to the row id and a column under that level's own domain string: `huddle-go/org-integration/v1:` (column `secrets`), `huddle-go/project-integration/v1:` (`secrets`) and `huddle-go/user-integration/v1:` (`config_secrets`, beside the tokens' `tokens`). A box moved to another row, column or level does not open.

A kind that does not list the org level can still be installed (and so enabled and required) with an empty config; any property is 422.

**Global config** comes from the environment only, read once at startup for each registered kind that lists `global`: `HUDDLE_INTEGRATION_<KIND>_CONFIG` (JSON object), `HUDDLE_INTEGRATION_<KIND>_SECRETS` (JSON object of strings) or, when that is empty, `HUDDLE_INTEGRATION_<KIND>_SECRETS_FILE` (a mounted file with the same object). It is checked like any level. A kind whose supplied config fails is held as invalid (logged with the reason, no secret value) and does not stop the server. A user connection for the user level needs the connection row, so a kind whose user level has settings but no provider sign-in would need a connection-less row, which is not built.

## Requires

`Requires() []Kind` names kinds that must be installed and enabled in the same organization. Installing a kind, or turning on a disabled one, is 422 while a required kind is not installed and enabled there. Turning off or removing a kind is 422 while an enabled kind requires it. Both checks run inside the organization lock the saves already take, so two requests cannot cross. A kind installed but disabled does not block its requirement from being disabled. `Registry.CheckRequires` runs once at startup: a required kind that is not registered, or a cycle, stops the server.

## Kinds

`GET .../integrations/kinds` is what the settings screens draw from: for each registered kind, `{kind, name, description, icon, docs_url, auth_model, linkable, levels, requires, global}`. `levels` is the levels the kind lists, widest first, each `{level, schema}` with the JSON Schema as written; `requires` the kinds it needs first; `global` (only for a kind that lists the level) is `{present, valid}`. `linkable` says the kind implements `integrations.Linker`. The list is empty until a story registers an integration, and the screens say so.

## Project links (IMM-2999)

A project links the resources (a repository, a channel) an installed integration offers. The table is `project_integration_links` (migration 000086, one row per project, integration, resource kind and resource id).

| Route | Permission | Notes |
|---|---|---|
| `GET /api/v1/projects/{projectID}/integrations` | `ProjectIntegrations: Read` | every member: `{links, linkable, configurable}`; `linkable` is the enabled integrations of the project's organization that implement `Linker`, `configurable` those whose kind lists the project level, with the schema and the project's config (no secret) |
| `GET /api/v1/projects/{projectID}/integrations/candidates/{kind}` | `ProjectIntegrations: Create` | what `Linker.Candidates` offers the caller, each marked `linked`; 404 while the organization has not installed the kind, 422 while it is turned off or has nothing to link, 502 when the provider fails |
| `GET /api/v1/projects/{projectID}/integrations/volumes/classes` | `ProjectIntegrations: Read` | every member: the storage classes a volume may use, `{classes: [{name, provisioner, default, smallest, largest}]}`, by name: only classes the cluster has and the global config allows (`ClassLister`). 404 while the organization has not installed volumes, 422 while it is turned off, 502 when the cluster cannot be asked |
| `POST /api/v1/projects/{projectID}/integrations` | `ProjectIntegrations: Create` | body `{kind, resource_kind, resource_id}`; 201 with the link (plus `check` when the kind has a `LinkChecker`, never blocking); 409 for a resource already linked |
| `DELETE /api/v1/projects/{projectID}/integrations/links/{linkID}` | `ProjectIntegrations: Delete` | 404 for a link the project does not have, including another project's |

There is no Patch: a link is made or removed. The candidates route needs Create, not Read, because it shows the provider's resources as the caller; a member who can only read sees the links.

The client names a kind, a resource kind and a resource id and nothing else. The server finds the integration in the project's own organization (never one named by the client), asks `Linker.Candidates` for the caller and takes the link only when that exact pair is offered and `Linker.Allowed` agrees, then stores the label the integration gave. A resource that is not offered, does not exist or the caller cannot see is 422 with the same words. The `Linker` runs with the integration's stored secrets opened for it and a `Host` whose HTTP client refuses every request until the public-address client is wired (a `Linker` that needs the network fails closed).

Each link and unlink writes an `organization_audit_events` row on the project's organization (kind `integration`, action `set` or `delete`, subject `<kind> link <resource kind>:<resource id>`, cut to 200 characters), in the same transaction. `project_audit_events` has no `integration` kind and this story adds no migration.

## UI

The organization's Integrations tab (Organization Admin or Owner) lists the kinds, installs, edits, turns on and off and removes (an in-page confirmation) each. A secret input is always empty, with a "Stored. Leave empty to keep it." placeholder while one is stored; the screen never receives a secret. The form is drawn from the org-level JSON Schema by one shared component (`SchemaForm.svelte`: text, enum, integer, number, boolean, and a JSON box for anything else). The project's Integrations tab (project settings, every member) lists the links and the project-level settings (a Project Manager configures and removes them with the same form), and a Project Manager links from the candidates and unlinks. There is no user-level screen yet. With no integration compiled in, both say so.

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

## Your own config (IMM-3025)

`PUT /api/v1/me/integrations/{connectionID}` saves the caller's user-level config for a connection's integration, with the body and rules of every level above. `GET /api/v1/me/integrations` now carries, for each connection, `config_schema` (the kind's user-level schema, absent when the kind does not list it), `config` and `secrets_set`. A reconnect (`ConnectUser`) leaves both the config and its sealed box alone. 422 for a kind that does not list the user level or is turned off; another person's connection id is 404; a person no longer bound in the organization is 403 (as `OpenTokens` refuses their tokens). Like the connections, a person's own config is not written to the organization audit log, by design. In the list, a row whose secrets box does not open (a rotated key) is returned with `secrets_error: true` and an empty `secrets_set`; the project `configurable` entries do the same.

## GitHub (IMM-2980)

Kind `github`, auth model `app_install` (`integrations/github`). The deployment owns one GitHub App; an organization only binds an installation of it.

**Operator setup.** Create a GitHub App with these repository permissions: pull requests read, checks read, metadata read, contents read and write (write is for the push token in a later story). Pull requests may be raised to write for that token too (ADR 0004 section 8.2: contents read/write and pull requests only), and the App must never hold the `workflows` permission. Subscribe it to the webhook events `pull_request`, `check_suite`, `check_run` and `repository` (renames). For the branch protection check, add the repository permission Administration: read (optional: without it the check reads `unknown` unless a ruleset applies). Then set, on the api:

| Variable | Holds |
|---|---|
| `HUDDLE_INTEGRATION_GITHUB_CONFIG` | JSON: `app_id` (numeric id), `app_slug`, optional `api_base_url` (GitHub Enterprise Server or a test server; default `https://api.github.com`) |
| `HUDDLE_INTEGRATION_GITHUB_SECRETS` or `..._SECRETS_FILE` | JSON: `private_key` (the App's RSA private key, PEM) and `webhook_secret` (at least 16 characters) |

Without this config the kind is listed as "needs operator configuration" and cannot be used; a refused config is logged without any value and never stops the server. The key is checked at startup (it must be a PEM RSA key).

**Org level.** `installation_id` and `account_login` are server-set (`readOnly`): only the install callback (IMM-2981) writes them, never a request. Until then the organization shows "Not installed yet". The org PUT accepts an empty config.

**Repository association (IMM-2983).** `GitHub` is a `Linker`, so a project links repositories through the project link routes above; nothing GitHub-specific is added to the routes. The resource kind is `repository`; the resource id is the lowercased `owner/name` (the webhook lowercases names too) and the label keeps GitHub's casing.

- *Candidates* are the repositories the organization's installation can see: `GET /installation/repositories` (paged, at most 2000 and the answer says `truncated: true` when the cap was hit, so a manager is told a repository may be missing), read with an installation token narrowed to `metadata: read`. Each carries `attributes` `visibility` (`public` or `private`), `default_branch` and `archived`. Candidates is refused with 422 while the organization has no installation or the installation is `suspended`.
- *Link* re-verifies against GitHub and never trusts the client's list: the server takes only an id the candidates list offers, then `Allowed` asks GitHub for a token narrowed to that one repository (GitHub refuses one the installation does not hold) and reads the repository with it to confirm GitHub's numeric id is the one that was listed. Another organization's installation therefore cannot link this organization's repository, and a repository deleted and recreated under the same name is a different repository. The caller needs `ProjectIntegrations: Create` (Project Manager); link and unlink are audited as the other links are (`github link repository:owner/name`).
- *Rename.* GitHub's numeric repository id is stored with the link (`resource_external_id`, migration 000096). A `repository` webhook event with action `renamed` or `transferred` rewrites the name of every link of that organization that holds the id, so a rename keeps the link. The App must subscribe to the `repository` event for that; without it a renamed repository's events are dropped until it is linked again. A project that already has a link under the new name is left alone (logged at warn). A `transferred` event to an owner that is not the installation's `account_login` (case-insensitive) renames nothing: the link keeps its old name, no longer matches the repository's events and is logged at warn, so it reads as unreachable rather than following the repository out of the organization's reach. A rename applies even while the integration is turned off, so links are right when it is turned back on.
- *Branch protection.* After the link is allowed, `GitHub` (a `LinkChecker`) reads the default branch's protection, read-only, and the link answer carries `check: {status, message}` with status `protected`, `not_protected` or `unknown`. Classic protection (`GET /repos/{o}/{r}/branches/{branch}/protection`) needs the App's Administration: read permission; rulesets (`GET /repos/{o}/{r}/rules/branches/{branch}`) need only metadata. A missing permission, a failed call or no default branch is `unknown`. The check never blocks the link; the manager reads it and decides.
- *Routing.* `server.GitHubRepositoryLinks` implements the webhook's `RepositoryLinks` over `project_integration_links`: the projects of the delivery's organization whose enabled GitHub integration links that repository. It matches the name and GitHub's numeric repository id (`repository.id` of the event), so a repository deleted and recreated under the same name does not reach the old link; a turned-off integration routes nothing. A repository nobody linked, or one linked only in another organization, is dropped. Unlinking removes the routing at once.
- *Network.* Every call goes through `Host.HTTP()`, which for link calls is the public-address client the provider fetches use (no private address, no proxy, no redirect followed). A GitHub Enterprise Server on a private network is therefore refused (it fails closed); only a publicly addressable `api_base_url` works until an operator allow-list exists. A `Linker` holds the integration's secrets and must send them only to URLs it built itself.

**Client.** `github.Client` signs the App JWT (RS256, `iss` the App id, `iat` 60 seconds back, `exp` nine minutes ahead), reads `GET /app/installations/{id}` and mints installation tokens (`POST .../access_tokens`, optionally narrowed by `repositories` and `permissions`). A token is never stored or logged; `Token` prints and marshals as redacted and only `Reveal` returns it. `Test` reports whether the global config is present and, once installed, whether GitHub still answers for the installation.

## Volumes (IMM-3029)

The `volumes` kind (`integrations/volumes`, migration 000092 widens the kind check) gives a project named volumes backed by any storage class the cluster offers, mounted in its sessions at `/mnt/<name>`. Levels: `global` and `project`. An organization installs it with an empty config to turn it on.

**Global config** (`HUDDLE_INTEGRATION_VOLUMES_CONFIG`): `enabled`; `classes`, each `{name, access_mode (default ReadWriteMany), smallest (default 1Gi), largest}`; `org_cap`, the total of all an organization's volumes (kept ones included); `max_volumes`, the most volumes one project may hold, kept ones included (default 10). The kind is registered only where the cluster provisioner supports extra claims and refuses saves and mounts nothing until `enabled` is true. A class is offered when the cluster has it (`volumes.StorageClasses`, which uses the install allow-list) and the global config names it.

**Project screen** (Integrations tab, IMM-3031): a Volumes section over the config route above, not the generic form, because the list needs a class picker and a read-only view of what was made. It lists the mounted volumes (name, size, class) and the kept ones, and a Project Manager adds a volume (name, size, class from `volumes/classes` with the cluster default preselected) or removes one after a confirmation that says the data is kept until the project is deleted; re-adding a kept name reattaches it. Other members see it read-only. A server refusal (limit, cap, resize, class not offered) is shown as the server wrote it. A volume's class and size cannot be changed once made. The screen sends the `updated_at` it read as `expected_updated_at` on every save (the zero time when nothing was saved); the generic config PUT answers 409 and writes nothing when the stored row has changed since, so a stale tab cannot silently unmount or reattach a sibling volume. Omitting it keeps the replace behaviour for other clients.

**Project config**: `volumes`, each `{name, size, class}`. The name is a DNS label of at most 14 characters, unique in the project. The size is a whole number of bytes (a fractional size such as `1n` is refused, so the cap cannot be slipped under with many tiny claims) between the class's smallest and largest. `class` is an offered class, or `default` (or empty) for the cluster's default, which is resolved to its concrete name on save: a claim never carries an empty class. On an existing or kept volume `default` means the class it was made with. `retained` is server-set (readOnly): volumes taken out whose claim and data are kept until the project is deleted. They count toward the organization cap and the project's volume limit. Re-adding a kept name with the same size and class reattaches the same claim; any other size or class is refused, and so is resizing or moving a volume that is mounted (no resize in v1).

**Capabilities this kind added to the framework**

| Capability | Called | Effect |
|---|---|---|
| `ProjectConfigGuard.GuardProjectConfig` | on a project config save, after schema and `Validate`, inside the transaction that holds the organization lock and a share lock on the project row | returns the config to store (so it may set server-set properties) or a `Refusal` (422); any other error is a 502 and stores nothing. The volumes kind checks the limits, sums the organization's volumes over every other project's config (so two saves cannot both fit under the cap), and provisions the claims for new and reattached volumes before the row is stored. Its cluster calls carry a 20 second deadline so a hung API cannot hold the lock. |
| `ProjectConfigGuard.GuardProjectConfigRemove` | before a project's saved config is removed | refuses while the project holds volumes or kept ones, so the record of kept data is not dropped |
| `OrganizationRemoveGuard.GuardOrganizationRemove` | before an organization integration is removed, under the organization lock | refuses while any project of the organization holds volumes or kept ones, because removal cascades the project configs (resetting the cap and orphaning the claims). Turning the integration off is not guarded: the row and the configs are kept. |
| `SessionMounter.SessionMounts` | at session launch (IMM-3030 wires it) | one `Mount` per volume mounted now (never a kept one), claim `project-<id>-vol-<name>`, path `/mnt/<name>` |

Claims are deleted only when the project is deleted (IMM-3030).
