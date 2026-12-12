# ADR 0004: Organization integrations

Status: Accepted 2026-12-03. Amended 2026-12-04 (IMM-3025) and 2026-12-09 (IMM-3148, section 3.3: global level in the database, storage through the Volumes integration). The owner accepted every open question as recommended, O1 to O9 (section 12). Proposed the same day. Decision record under parent epic IMM-2979. Owner decisions already made (2026-12-03), recorded in section 11: D1 in-tree and plugin-shaped, D2 organization-wide and admin-configured, D3 GitHub through a new Huddle GitHub App, D4 email becomes an integration and Gmail a third backend, D5 Google Workspace per user, D6 Slack with all four capabilities, D7 notifications to channels and to opted-in users. This ADR settles the shape that carries all four and the order of work. Section 12 lists the questions that were open, each with the recommendation the owner accepted.

Every claim about the code was read on `main` at `553aac09` and cites a file and a symbol, not a line. Anything not measured is marked **unverified**. Where the code disagrees with the owner's brief or with the proposal, the text says so (sections 4.3, 7.2, 8.2 and 9.2 hold the four that matter).

## 1. The problem

Huddle reaches the outside world in three unconnected ways (per-project secrets used by scripts in the pod, remote MCP servers, and the built-in `huddle_mail`), and nothing flows in: no webhook route exists and nothing tells a person outside the browser that a session finished or needs an answer. The goal is one framework in which an organization admin turns on GitHub, email, Slack or Google Workspace once, projects opt in and link resources, agents get tools, and events go out and come in. This ADR decides the framework, what each integration adds, who may do what, what a prompt-injected agent can do, and the order of work.

## 2. What exists, measured

| mechanism | where | what it means here |
|---|---|---|
| No integration concept | `server/` has `organizationemail.go`, `mcpstore.go`, `tieredmcpservers.go`, and nothing generic | there is nothing to extend; the framework is new, and the email backend is the one thing to migrate |
| Tiers | `docs/mcp-servers.md` "Tiers": a `project_mcp_servers` row sits at exactly one of project, organization, install or personal; the nearest tier wins by name; `project_mcp_overrides` lets a project switch off an inherited server | the model D2 asks for (admin configures, project opts in) already exists for MCP servers, and an integration should reuse its vocabulary |
| Email backend | table `organization_email_backends` (migration `000040_organization_email.sql`), primary key `organization_id` so one per organization, kind check `ses` or `smtp`; `OrganizationEmailAPI.SenderFor` in `server/organizationemail.go` hands out a `mail.Sender`; the `mail` package has `Sender`, `Message`, `Fake` and the SES and SMTP senders | one row per organization already behaves like "one integration of kind email per organization" |
| Sealed secrets | `secretbox.Box` (`Seal`, `Open` with associated data), key from `HUDDLE_CREDENTIALS_KEY`, one key and no rotation; each caller binds its own data: `organizationEmailAAD` (retired by IMM-3006, now `integrationAAD`), `mcpOAuthAAD`, `mcpTierHeaderAAD`, `secretAAD` | a new table seals the same way, with its own AAD function; answers carry `has_secret` style booleans, never the value |
| Huddle Mail | `HuddleMailServer = "huddle_mail"` in `server/huddlemail.go`; served by `sessionRun.huddleMailList` and `huddleMailCall` in `server/mcpproxy.go`, with no URL, no credential and no pod; project opt-in row, recipients must be verified Huddle users, approval on every call, no always-allow rule, per-session and per-organization rate limit, audit rows `huddle_mail_sends` | the pattern for an integration's agent tools: built in, credentials stay on the server, human approval on every call |
| MCP proxy | `sessionRun.mcpResolve` and `mcpCheck` in `server/mcpproxy.go`: the call must be in the session's launch config (`HUDDLE_MCP_SERVERS`), the project must have the server, and it must be enabled; the harness never holds a credential | the same path carries any built-in integration server |
| Whose account a tool acts as | `mcpRequester`, `resolveRequester`, `personalCallRefusal` in `server/mcprequester.go`: a personal server is usable only when one person asked for the whole turn and that person owns the server (IMM-2782); a child session keeps its parent's requester | D5's "act as the person who started the session" is this rule applied to a new kind of connection |
| OAuth client | `mcpauth/` (discovery from `WWW-Authenticate` resource metadata, dynamic client registration, PKCE, refresh under a lock); the `mcpauth.Store` interface (`Load`, `Save`, `Delete`, `Lock`) is keyed by an MCP **server id**; `mcpOAuthStore` in `server/mcpoauth.go` implements it over `project_mcp_oauth` | reusable for the token mechanics; not for Google as is (section 8.2) |
| Inbound HTTP | `server.Public` (`server/permission.go`) serves the file view (`ViewHandler`), OpenAPI (`OpenAPIPath`) and health; `NewAccess` refuses every non-Public route until an authorizer is set; no HMAC verification exists in `server/`, `cmd/` or `mcpauth/` (**unverified** elsewhere) | a webhook is Public plus its own signature check; no helper exists |
| Notifications | an in-app session notice (`sessionRun.notice`, `SessionNotice`), the listing stream (`listingBroker` in `server/listingbroker.go`: in memory, subscribed per user, scoped by organization and project), and the activity and request views | all in memory, per API process. Nothing is durable and nothing leaves the browser |
| Replicas | `deploy/dev/api.yaml` has `replicas: 1`; `docs/sessions.md` says the provider slots live in the API process; a permission request lives on the `sessionRun` of the replica that runs the session (`AnswerPermission` in `server/sessionpermissions.go` answers 409 when `activeSession` finds none here) | everything in this ADR may assume one replica, but must say where it would break on two |

## 3. The shape: an `Integration` in-tree (D1)

### 3.1 Why in-tree

D1 is decided. The measured reason it is also right: everything an integration needs (the secretbox key, the MCP proxy, the session store, the Casbin enforcer) is an in-process Go value, and the only out-of-process boundary today, the harness hub stream, carries MCP calls and nothing else. The interface below passes plain values and a narrow `Host`, so it could cross a process boundary later; nothing here builds that.

### 3.2 The interface

One Go package per integration under `integrations/<kind>/`, registered in a table in `cmd/huddle-go`. The core in `integrations/` owns persistence, permissions, audit and routing; an integration owns protocol logic only.

```go
type Integration interface {
    Kind() string          // "github", "email", "slack", "google"
    Display() Display      // name, description, icon, docs link

    // Config describes what an admin sets: public fields and write-only
    // secret fields. The core validates, seals and stores; Validate adds
    // kind rules (an SMTP host is public, a Slack token has the right shape).
    Config() ConfigSchema
    Validate(ctx context.Context, cfg Config) error
    Test(ctx context.Context, h Host, cfg Config) (TestResult, error)

    // Capabilities are optional, discovered by interface assertion.
    // AuthModel says how the connection is made: AuthKeys (secrets
    // typed in), AuthAppInstall, AuthOrgOAuth, or AuthUserOAuth.
    AuthModel() AuthModel
}

type ToolProvider interface {            // agent tools, served as a built-in MCP server
    ServerName() string                   // "huddle_slack", "huddle_google"
    Tools(ctx context.Context, h Host, c Call) ([]Tool, error)
    CallTool(ctx context.Context, h Host, c Call, name string, args []byte) (ToolResult, error)
}

type EventReceiver interface {            // inbound webhooks or sockets
    Verify(r *http.Request, body []byte, cfg Config) (Event, error) // signature, timestamp, replay key
    Handle(ctx context.Context, h Host, ev Event) error
}

type Notifier interface {                 // outbound sink fed by the outbox
    Notify(ctx context.Context, h Host, cfg Config, n Notification) error
}

type Linker interface {                   // resources a project may associate
    Candidates(ctx context.Context, h Host, cfg Config, userID string) ([]Resource, error)
    Allowed(ctx context.Context, h Host, cfg Config, r Resource) error
}
```

`Host` is what the core hands in: `Open(sealed)` for the integration's own secrets, `Audit(kind, subject)`, `Outbox`, `HTTP` (a client with the public-address dialer rules the MCP and email code already apply, `docs/email.md` "SMTP host rule"), and `Actor` lookups. `Call` carries the organization, project, session and the **requester** (section 5.2). An integration never sees a database handle. This is the part that keeps a later move out of process possible.

Not every integration has every capability: GitHub is `EventReceiver`, `Linker` and `ToolProvider`; email is `ToolProvider` (the existing `huddle_mail`) and a sender backend; Slack is all of them but `Linker` is channels; Google is `ToolProvider` with `AuthUserOAuth`.

### 3.3 Storage

```sql
organization_integrations (
  id uuid primary key,
  organization_id uuid not null references organizations on delete cascade,
  kind text not null check (kind in ('github','email','slack','google')),
  enabled boolean not null default true,
  config jsonb not null,            -- public fields only
  secrets_ciphertext bytea,         -- JSON object of secret fields, sealed as one box
  secrets_version int not null default 1,
  updated_by text not null, created_at, updated_at,
  unique (organization_id, kind)
)
project_integration_links (
  id uuid primary key, project_id uuid references projects on delete cascade,
  integration_id uuid references organization_integrations on delete cascade,
  resource_kind text not null, resource_id text not null, resource_label text not null,
  created_by text not null, created_at,
  unique (project_id, integration_id, resource_kind, resource_id)
)
user_integration_connections (...)   -- section 5.2
integration_outbox (...)             -- section 6
```

Sealing: AAD is the integration id plus `secrets`, through a new `integrationAAD` beside `organizationEmailAAD`. A PUT that omits a secret keeps it only while the destination it protects is unchanged, the rule `docs/email.md` "Secrets" states. A closed `kind` check means a new integration needs a migration, which is intended: the set is compiled in.

Two partial unique indexes make inbound routing unambiguous: on `(config->>'installation_id') WHERE kind = 'github'` and on `(config->>'team_id') WHERE kind = 'slack'`. A second organization that tries to claim an installation or a Slack team already bound gets 409.

`unique (organization_id, kind)` means one GitHub App installation, one Slack workspace and one Google client per organization. That matches `organization_email_backends` (one per organization). A second Slack workspace per organization is out of scope.

**Amended 2026-12-04 (IMM-3025), owner: config is per level, not per field.** The `Integration` interface lists the levels a kind needs (`Levels() []Level`: `global`, `org`, `project`, `user`, any subset) and a JSON Schema for each (`Schema(level)`), replacing the org-only field list `Config() ConfigSchema`. A property marked `"writeOnly": true` is a secret (sealed, returned only as set or not set); one marked `"readOnly": true` is set by the server only (the old `ServerSet`). `Requires() []Kind` names kinds that must be installed and enabled in the same organization first. Storage by level (the `global` row below is superseded by the 2026-12-09 amendment, and was already stored by IMM-3040): `global` is deploy config read at startup (`HUDDLE_INTEGRATION_<KIND>_CONFIG`, `..._SECRETS`, `..._SECRETS_FILE`), never in the database and never returned (the kinds route says only whether it is present and valid); `org` is `organization_integrations` as above; `project` is the new `project_integration_configs (project_id, integration_id, config, secrets_ciphertext)`, separate from the links; `user` is two columns on `user_integration_connections` (`config`, `config_secrets_ciphertext`), the smaller change, so a user's settings need a connection. Each sealed box is bound to its row id and column under a domain string of its own level (`huddle-go/org-integration/v1:`, `huddle-go/project-integration/v1:`, `huddle-go/user-integration/v1:`). Every level is validated against its schema on every write, and "empty means keep" holds for secrets at every level. Installing or enabling a kind is refused while a kind it requires is not installed and enabled; disabling or removing a kind is refused while an enabled kind requires it, both inside the organization lock. See `docs/integrations.md`.

#### Amended 2026-12-09 (IMM-3148), owner: the global level lives in the database, and all storage is configured through the Volumes integration

Three owner decisions (epic IMM-3148, 2026-12-09): (1) the global level is stored in Postgres for every kind and edited in the UI, deploy env only seeds it; (2) the platform keeps a cluster-admin cap of admitted storage classes for every claim kind Huddle creates, and the UI picks freely inside it; (3) a volume whose live claim no longer matches its settings is migrated automatically, without losing files or SDK transcripts. This subsection decides each concretely enough for IMM-3150 to IMM-3154 to be built without more design. It supersedes the 2026-12-04 amendment above where it says global config is "deploy config, never in the database and never returned", and where `docs/integrations.md` says "the environment wins". The first half of that statement was already untrue after IMM-3040 (`install_integrations`, `db/migrations/000100_install_integrations.sql:11`), which stored the global level but let the environment win (`integrations/global.go:93-96`, `server/installintegrations.go:193`). Implementation issues: IMM-3150 (A), IMM-3151 (B), IMM-3152 (C), IMM-3153 and IMM-3154 (D).

**What is measured today** (`main` at `5fcbb77d`):

- The three built-in volumes take class, access mode and size from env read at startup: `HUDDLE_VOLUMES_FILES_*`, `HUDDLE_VOLUMES_SESSIONS_*`, `HUDDLE_REPO_WORKSPACE_CLASS/SIZE` (`charts/huddle/templates/api.yaml:92-100`, chart values `charts/huddle/values.yaml:70-81`, settings keys `settings/settings.go:76-97`). `repo_workspace_class` and `repo_workspace_size` in the GitHub kind's global config win over the repo env (`settings/settings.go:93-95`, `integrations/github/github.go:42-43`).
- `volumes.Kube.Provision` creates the files and sessions claims by fixed names (`volumes/volumes.go:107-108`), and an existing files claim whose class or access mode differs is an error, `ErrClaimMismatch` (`volumes/volumes.go:288-309`). An existing sessions claim is never compared (`volumes/volumes.go:275-277`). A session's repository workspace is created once and never compared or resized (`volumes/sessionrepos.go:62-65,90`), always ReadWriteOnce.
- The Volumes integration covers extra `/mnt/<name>` volumes only (`integrations/volumes/volumes.go:145-206`; levels `global` and `project`).
- Admission: `project-<uuid>-files|sessions` are admitted in any class and mode (`charts/huddle-platform/templates/agents-policy.yaml:408-419`), `session-<uuid>-repos` only as ReadWriteOnce up to 1Ti in any class (`agents-policy.yaml:468-480`), `-vol-<name>` only in `projectVolumeClasses` (`agents-policy.yaml:460-466`, `api-pvc-policy.yaml:53-58`), and a Claude auth claim only as `longhorn`, ReadWriteMany, at most 128Mi (`agents-policy.yaml:446-455`). The api learns the volume list from the `huddle-go-platform` ConfigMap key `projectVolumeClasses` (`cmd/huddle-go/platformgate.go:136-139,165-196`; `charts/huddle-platform/templates/platform-version.yaml:17`).
- The files broker reads a project's files at `<export root>/project-<uuid>-files` (`files/broker/store.go:23`), the csi-driver-nfs layout of the claim name, through the one static claim `huddle-files-root` (`charts/huddle-platform/templates/files-root-pv.yaml`). So today a files claim only works in a class that lands under that export (`nfs`). The owner decided (2026-12-09) that this stops being a constraint on the files role: see "Files broker rework" in section D. The host tool `huddle-files-links` builds its symlinks from the same layout (`cmd/huddle-files-links/main.go:5-11,91`).

##### A. Global level in Postgres for every kind (IMM-3150)

*Table.* No new table: `install_integrations` (migration 000100) already has the shape the decision names: `kind` (primary key, the closed kind check), `config jsonb` (public values), `secrets_ciphertext bytea`, `secrets_version`, `updated_by`, timestamps. One migration (number taken from `main` when it lands) adds `source text not null default 'ui' check (source in ('seed','ui'))`, so the UI can say "set from the deployment's environment at first start" and an audit reader can tell a seed from an edit. IMM-3150's draft name `global_integration_configs` is not used: a second table for the same data would have to be merged with the first.

*Sealing.* Unchanged: the secrets are one JSON object in one secretbox under the credentials key, domain string `huddle-go/install-integration/v1:` plus the kind plus the column, the global level's own domain beside `huddle-go/org-integration/v1:`, `project-integration` and `user-integration` (`docs/integrations.md`, Install-level config). A seeded secret is sealed under the same domain, so a row never holds plaintext whatever wrote it.

*Seeding.* At startup, once per kind that lists `global`, after migrations: if the environment supplies anything (`HUDDLE_INTEGRATION_<KIND>_CONFIG`, `_SECRETS`, `_SECRETS_FILE`, read as `integrations/global.go:115` does) **and no row exists**, validate it as any save (schema, then the kind's own `Validate`) and, only if valid, insert the row with `source = 'seed'`, `updated_by = 'system:seed'`, using `INSERT ... ON CONFLICT (kind) DO NOTHING` in one transaction with the audit row. An invalid supply writes no row, is held as invalid and logged with the reason and no secret, exactly as today (`integrations/global.go:100-105`). If a row exists, the environment is **ignored**: nothing is merged, nothing is overwritten, and one `info` line per kind says so, for example `integration global config for github: the stored value (source ui, updated 2026-12-09T10:00:00Z) wins; the environment also supplies a value for this kind and it is ignored (differs: config, secrets github_app_private_key)`. "Differs" compares the public JSON and the set of secret names with the sealed row's, never a secret value. The kinds route and the admin routes carry the same fact as `env_ignored: true`, so the UI can show "the deployment also supplies a value; it is not used".

*Deleting.* `DELETE /api/v1/admin/integrations/{kind}` removes the row. When the process started with an environment value for that kind it then re-seeds from that startup snapshot at once (audit action `reset`, `source = 'seed'`); otherwise the kind is `not_configured`. This is the only way back to the deployment's value, and it is explicit.

*Behaviour changes for existing installs.* (1) A kind with an environment value and no row is seeded on the first start of this version with that same value, so nothing observable changes. (2) A kind with **both** (a row saved from the UI while the environment also supplied the kind: until now the row was stored and ignored, the environment won) must keep what was in use, not flip to the stale row. Migration 000116 therefore marks every existing row `source = 'legacy'`, and the first start settles each once, under the kind's advisory lock so two pods settle it once: if the environment still supplies a valid value it replaces the row as a seed (`source = 'seed'`, audit action `seed`); otherwise the row is kept and becomes `ui`. No `legacy` row remains after that start. (3) The `locked`, `set_by_deployment` and 409-on-save behaviour (`server/installintegrations.go:193,403,491`) and the status `source: env` are removed. `status.source` becomes `seed` or `stored` (`ui`), and `state` is `not_configured`, `configured` or `invalid`.

*Applying a change without restart.* Unchanged mechanism: after the save transaction commits, the handler calls `GlobalConfig.SetStored` (`integrations/global.go:244`), which swaps the kind's whole `Config` under a lock, so the next `GlobalConfig.Config` call sees it; a reader holding an old `Config` keeps it for that call. The api is one replica (`charts/huddle/templates/api.yaml`), so no cross-process notification is built; a second replica would see a save at its next start, the caveat `docs/integrations.md` already states. Readers that cached a value (the volumes kind builds its limits per call, `integrations/volumes/volumes.go:330`) must read through `GlobalConfig.Config` per use, never at startup.

*Audit.* `instance_audit_events`, kind `integration`, subject the kind, action `patch`, `delete`, plus new `seed` and `reset`, actor the Admin's id or `system:seed`, detail the names (never values) of the secrets set and, for a patch, the list of public keys that changed. The migration widens the action check if there is one. A volumes global save that changes `builtin` also writes the migration trigger (section D).

*Who may edit.* The global Admin alone: `InstallIntegrations: Read` and `Patch`, unchanged (`roles.TestInstallIntegrationsAdminOnly`). Organization roles and tokens are refused.

*What the kinds route returns.* `global` becomes `{present, valid, source, reason, updated_at, updated_by, env_ignored}` with `source` in `seed|stored`. It never returns a value; the admin `GET /api/v1/admin/integrations/{kind}` returns the public values and `secrets_set` as today.

##### B. The three built-in volume roles in the Volumes integration (IMM-3151)

*Roles.* `files` (project files, claim `project-<uuid>-files`, mounted at `/workspace`), `sessions` (SDK state, `project-<uuid>-sessions`, `/sessions`) and `repos` (a session's repository workspace, `session-<uuid>-repos`, `/repos`). `claude-auth` is not a role (section C). Extra `/mnt/<name>` volumes keep their own project list.

*Schema.* A `builtin` object, the same shape at every level, every field optional below global:

```json
"builtin": {
  "files":    {"class": "nfs",      "access_mode": "ReadWriteMany", "size": "5Gi"},
  "sessions": {"class": "longhorn", "access_mode": "ReadWriteMany", "size": "1Gi"},
  "repos":    {"class": "longhorn",                                "size": "10Gi"}
}
```

`class` carries `"x-options": "storage-classes"`, sizes carry `examples`, `access_mode` is an enum. `files.access_mode` has the single value `ReadWriteMany`; `repos` has no access mode (ReadWriteOnce is fixed by admission, `agents-policy.yaml:468-480`, and by `volumes/sessionrepos.go:90`). The global level adds `builtin.max_size` (default `1Ti`, the repos policy's own ceiling): the largest size an org or project override may ask for, since the per-class `largest` of the `classes` list is for extra volumes. Levels: the Volumes kind now lists `global`, `org` and `project` (it listed `global` and `project`). The `org` schema is `builtin` only; the `project` schema is `volumes` (extras, unchanged) plus `builtin`.

*Precedence.* Per role and **per field**: project override, then org override, then global, then the code default (`nfs`/`ReadWriteMany`/`5Gi` for files, `longhorn`/`ReadWriteMany`/`1Gi` for sessions, `longhorn`/`10Gi` for repos: `volumes/volumes.go:44-66`, `volumes/sessionrepos.go:38`). A session's repository workspace uses its project's resolved `repos` settings. The resolver is one function, `Effective(ctx, projectID, role) {class, access_mode, size, source}`, where `source` says which level supplied each field, so the storage view can show it.

*When the settings apply.* The built-in volumes are not gated by the kind's `enabled` flag or by the organization having installed the kind: the global `builtin` always applies, and an org or project override applies only where the organization has installed the kind (that is where an org or project row can exist). `enabled` keeps meaning "extra volumes are on". `HUDDLE_VOLUMES_ENABLED` stays a deploy setting: it says the api may touch the cluster at all, not a storage setting.

*Who may edit.* Global: the Admin (install route). Org: `OrganizationIntegrations: Patch` (Organization Admin and Owner). Project: `ProjectIntegrations: Create` (a Project Manager and above, as extras). All three are bounded by the platform cap and `max_size`, so a lower level cannot exceed what the Admin allows.

*Validation, on every save at every level* (this also closes the review note on IMM-3145 that a global save was not checked against the admitted classes):

1. `class` is in the platform cap (section C), or the save is 422 naming the class and the reason.
2. `files.access_mode` is `ReadWriteMany` (below). Any RWX class inside the cap may be chosen **once the files broker rework below has landed**; until then a files class other than `nfs` would leave the project's files invisible to the Files tab, so IMM-3151 must not allow it before the rework (it keeps the files class `nfs` only, as a temporary 422 reason naming the rework).
3. An RWO files class is refused (the broker and every pod of the project mount the claim together).
4. Sizes are whole-byte positive quantities, at most `builtin.max_size`.
5. Changing a value that has live claims is accepted: it creates a pending migration (section D). It is not refused, which replaces the "no resize" rule for the three built-in roles (extras keep it, section D).

*Seeds.* The old env values become the **first value of the global row**, with no new chart values:

| Chart value (`charts/huddle/values.yaml`) | Env var | Seeds |
|---|---|---|
| `api.volumes.filesStorageClass`, `filesAccessMode`, `filesSize` | `HUDDLE_VOLUMES_FILES_STORAGE_CLASS`, `_ACCESS_MODE`, `_SIZE` | `builtin.files.class`, `.access_mode`, `.size` |
| `api.volumes.sessionsStorageClass`, `sessionsAccessMode`, `sessionsSize` | `HUDDLE_VOLUMES_SESSIONS_*` | `builtin.sessions.*` |
| `api.volumes.repoWorkspaceClass`, `repoWorkspaceSize` | `HUDDLE_REPO_WORKSPACE_CLASS`, `_SIZE` | `builtin.repos.class`, `.size` |
| GitHub global `repo_workspace_class`, `repo_workspace_size` | (stored GitHub row) | `builtin.repos.*`, and **wins over** the two rows above, as today (`settings/settings.go:93-95`) |

Because the Volumes row may already exist (the owner set `classes` and `org_cap` on dev and prod), the seed is keyed on the **absence of the `builtin` key**, not of the row: at startup, if the volumes global row has no `builtin`, the api writes one computed from those sources (stored GitHub values first, then env, then code defaults), `source` of the row unchanged, audit action `seed` with detail `builtin from environment`. If the row does not exist the normal seeding in A creates it with `builtin` included. After that the row wins and the env vars are logged as ignored like any seeded env (A). In the same transaction the two GitHub keys are removed from the stored GitHub row (`repo_workspace_*` leave the GitHub schema, so they fold into Volumes rather than live twice); a GitHub config supplied by env that still names them has them ignored with a log line. `HUDDLE_VOLUMES_EXTRA_STORAGE_CLASSES` is retired: the offered list is the cluster's classes intersected with the platform cap, and the global `classes` list keeps its job of naming limits per class. The chart values stay in `values.yaml`, marked "seed only: used on first start, then edit it in Settings, Integrations" (docs, IMM-3151); they are not deleted, because a fresh install needs them for its first row (this covers the seed values, not `api.volumes.extraStorageClasses`, which was removed in IMM-3283). `HUDDLE_VOLUMES_ENABLED`, `HUDDLE_AGENTS_NAMESPACE` and `HUDDLE_CLAUDE_AUTH_STORAGE_CLASS` are not seeds: they are not settings of these three roles.

*Code.* `volumes.Config.Files/Sessions` and `SessionRepos` arguments are replaced by a resolver passed to `Provision` and `ProvisionSessionRepos` (`volumes/volumes.go:262`, `volumes/sessionrepos.go:75`), called at every launch, so a saved change applies from the next claim made with no restart.

##### C. The platform cap (IMM-3152)

*One list for every claim kind.* The platform chart value `projectVolumeClasses` (default `[longhorn]`, `charts/huddle-platform/values.yaml`) is renamed `admittedStorageClasses` and defaults to `[longhorn, nfs]`. Both claim policies apply it, on CREATE, to `-files`, `-sessions`, `-vol-<name>` and `session-<uuid>-repos` claims alike: the `allowedVolumeClasses` variable and the volume-only check at `agents-policy.yaml:460-466` and `api-pvc-policy.yaml:53-58` lose their `-vol-` condition. A claim with no class is still refused (the empty class means the cluster default, which could be any class). The existing repos rules (RWO, at most 1Ti) stay. The default `[longhorn, nfs]` admits every live shape: files on `nfs`, sessions and repos on `longhorn`, extras on `longhorn` (IMM-3152 proves it with the CEL tests in `deploy_volclaim_cel_test.go` and `deploy_repoclaim_cel_test.go`, extended to every role). Claims that already exist in another class (the old `fast` ones) are unaffected: the policies check CREATE only, and they are exactly what migration moves (section D).

*Claude auth does not join.* `claude-auth-<uuid>` keeps its own rule, `longhorn` only, ReadWriteMany, at most 128Mi (`agents-policy.yaml:446-455`). Its class must have reclaim policy Delete so deleting a subscription deletes its credential, and `nfs` retains volumes (`settings/settings.go:99-103`); letting the cap govern it would let an admin admit a class that keeps a credential after delete. It is not migrated either: it is a login credential and is re-created by logging in again.

*How the api learns it.* The `huddle-go-platform` ConfigMap (`platform-version.yaml`) publishes `admittedStorageClasses` (comma separated). For one release it also keeps the old key `projectVolumeClasses` with the same content, so an older api still reads it. The api reads the new key, then the old one, then falls back to `longhorn` with the "older platform" reason it already gives (`platformgate.go:165-196`); the read is cached with the existing TTL.

*What the UI does with classes outside the cap.* Unchanged from IMM-3146 and extended to every role: the class picker lists them greyed out with the reason, `GET .../storage-classes` marks them `admitted: false`, and every save naming one (global, org, project) is 422 naming the class. A stored value that **falls outside the cap later** (the admin shrank the list) stays in the row, the storage view flags it "configured class is not admitted", existing claims keep working, no migration targets it, and a launch that must create a new claim in it fails with that reason instead of an opaque admission error.

*Quota.* The cap is not a quota. The namespace quota stays `requests.storage` 3Ti and 400 claims (`agents-namespace.yaml:93-96`); section D adds headroom for one copy pod.

##### D. Automatic migration (IMM-3152 detects and migrates, IMM-3153 shows, IMM-3154 is the split-out copy and verification)

**Detection.** A claim is **out of date** when its spec differs from `Effective(...)` in class, access mode or requested size (`resource.Quantity.Cmp`, compared on `spec.resources.requests`, not on bound capacity, which storage drivers round). It is checked at startup, on every volumes or GitHub-fold save, every 5 minutes (one list of the project and session claims by label), and at every launch. Roles: `files`, `sessions`, `repos`. Extra `/mnt/<name>` volumes are **not** migrated in this epic: they keep the IMM-3029 rule (a changed class or size is refused, `ErrClaimMismatch`), because their config is a per-volume list a Project Manager edits and "re-adding a kept name reattaches the same claim" would need a new rule. The slot name for them is reserved (below) and is a follow-up if the owner wants it. Shrinking a size is a migration like any other, with the fit check below; growing is too (no in-place expansion: it would need `patch` on claims and an UPDATE branch in both policies, and one mechanism is simpler to verify).

**Claim naming: two fixed slots, not a generation suffix and not temp-then-rename.** Every volume has two possible claim names:

| Role | Slot `a` (today's name, always the first) | Slot `b` |
|---|---|---|
| files | `project-<uuid>-files` | `project-<uuid>-files-b` |
| sessions | `project-<uuid>-sessions` | `project-<uuid>-sessions-b` |
| repos | `session-<uuid>-repos` | `session-<uuid>-repos-b` |
| extra (reserved, not built) | `project-<uuid>-vol-<name>` | `project-<uuid>-vob-<name>` |

A migration copies from the active slot into the other one, flips the active slot in the database in one transaction, then deletes the old claim. A later migration goes back, so a volume alternates a and b. The active slot is stored in a new table `volume_claims (project_id, session_id null, role, slot, updated_at)`; **no row means slot `a`**, so every existing volume is already correct and the table starts empty. Why this and not the alternatives:

- *Generation suffix (`-g2`, `-g3`).* Claim names are 63 characters at most, and a 14-character extra volume name already uses all 63 (`volumes/extra.go:37-38`), so a suffix cannot be added to the shape that exists; the pods and claims admission policies match claim names by regex (`agents-policy.yaml:266-277,396,408-419`, `api-pvc-policy.yaml:43`) and an open suffix means an unbounded name set to admit. Two fixed names are two exact alternatives in each regex, the same length for `-vob-` and one or two characters more for the others (`session-<36>-repos-b` is 52, `project-<36>-sessions-b` is 55).
- *Temp-then-rename.* A claim cannot be renamed, so "rename" means copy to a temp claim, **delete the original**, create the original name in the new class, copy back and delete the temp. That leaves the only copy of a project's files in a temp claim through two copies, doubles the copy time, and goes through the same name twice: with a Retain class (`nfs`, `docs/deploy-config.md:124`) the deleted original's directory stays on the NFS server, and the new claim of the same name in `nfs` adopts that directory with its old contents. The slot scheme keeps the original untouched until the new copy is verified, so a failure at any point leaves the old claim in use, which is the requirement.

The same adoption hazard exists when a volume returns to slot `a` or `b` in a Retain class; the copy makes the target an exact mirror (`rsync --delete`, below) and the verification would fail on a stale file, so adopted contents cannot survive. The old claim of a Retain class leaves its PV and directory behind on delete; the audit line and the storage view say so ("the data of `<claim>` remains on the storage server until an admin deletes the released volume"). Nothing in the api can delete a PV and none is added.

What every consumer must learn: the **active claim name** comes from one function, `volumes.ActiveClaim(ctx, projectID, sessionID, role)` (the table, defaulting to slot a), used by the launch plan (`harness/runtime/kube/kube.go`), the session delete and project delete paths, the repos sweep (`volumes/sessionreposweep.go`) and the files client. The files broker and the host link tool learn it through the rework below. Admission: both claim policies, the pods policy volumes rule and the delete branch of `api-pvc-policy.yaml` gain the slot-b names as exact alternatives, and the sessions and repos labels (`huddle-go/project`, `huddle-go/session`, `huddle-go/volume-kind`) are required on both.

**When it runs.** One migration at a time install-wide (the namespace quota and one copy pod's load, below), by a reconciler in the api, which is one replica. It starts a migration only when **no session of the project is running or launching** for `files` and `sessions` (any session of the project, sub-agents included: status running, starting or idle with a live pod, and no `harness-*` pod with the project label), and when **that session** is not running for `repos`. `repos` is migrated lazily: only at the next resume of its session (which waits, below) and never for a session that has ended and awaits the sweep (`volumes/sessionreposweep.go`), so no throwaway data is copied. The start is decided in one transaction that takes the project row `FOR UPDATE` and checks the sessions, and every launch takes the same row `FOR SHARE` while it reads the active slot and any active migration, the pattern the volumes save already uses (`docs/integrations.md`, `GuardProjectConfig`), so a launch and a migration start cannot cross. A project that is never idle keeps its migration pending (it is shown); migration never stops a session.

**The copy.** A `volume_migrations` table records `id, project_id, session_id, role, from_slot, to_slot, from_claim, to_claim, from_spec, to_spec (jsonb {class, access_mode, size}), state, attempt, reason, started_at, finished_at, files, bytes` with `state` in `pending, copying, verifying, cutover, done, failed`. Steps:

1. *Create the target claim* (slot b, or a): preflight that the target name is gone or fully deleted (wait out `Terminating`), then create it in the new class, mode and size with the same labels as the original plus `huddle-go/migration=<id>`. Admission checks it like any claim (cap, repos RWO).
2. *Copy pod.* The api creates a bare **Pod** (not a Job: the api's Role has `pods` create, get, list, delete but no `jobs`, `agents-rbac.yaml`, and the api itself retries, so a Job controller adds RBAC and a second retry loop for nothing) named `volcopy-<first 20 hex of the migration id>`, in the agents namespace, labelled `component=volume-copy`, `huddle-go/project`, `huddle-go/migration`. Image: a new small image `huddle-go-volcopy` (Alpine with `rsync` and nothing else), built by the pipeline like the files broker and admitted by `@sha256:` digest only under the install registry, its digest set by an api env `HUDDLE_VOLCOPY_IMAGE` the chart renders. Security context, which the namespace's `restricted` Pod Security Standard admits (`agents-namespace.yaml:72`): `runAsNonRoot`, uid and gid 10001 (the harness and broker uid, `harness/runtime/kube/kube.go:81`, which owns every file on all three volumes), `seccompProfile: RuntimeDefault`, no privilege escalation, every capability dropped, read-only root filesystem with an `emptyDir` at `/tmp`, no service account token, `restartPolicy: Never`, `activeDeadlineSeconds` from `HUDDLE_VOLCOPY_TIMEOUT` (default 2h), requests 100m cpu and 128Mi memory, limits 1 cpu and 512Mi. The source claim is mounted **read-only** at `/src`, the target at `/dst`. No NetworkPolicy is made: the namespace default-deny leaves the pod with no traffic, and rsync is local.
3. *Pre-check and copy, in the pod:* if `du` of `/src` exceeds 90% of the target size the pod exits with `does not fit` before copying (the shrink case); else `rsync -rltDHS --delete --no-owner --no-group /src/ /dst/`. Hidden files, hard links and sparse files are kept; ownership is not changed because the pod is the owner of everything already.
4. *Verify, in the same pod:* `rsync -rltDHc --delete --dry-run --itemize-changes /src/ /dst/` must itemize nothing (a full checksum comparison, which is why the source is still the live copy). The pod writes `{files, bytes, differences[:20]}` to its termination message (`/dev/termination-log`, writable under a read-only root, so the api needs no `pods/log` right) and exits 0 only on zero differences. The api also requires the target claim to be `Bound`.
5. *Cut over:* in one transaction, upsert the `volume_claims` row to the new slot and set the migration `done`. From the commit, launches use the new claim.
6. *Delete the old claim and the pod.* A failed delete is logged and retried by the reconciler (it deletes any claim labelled for the volume that is not the active slot, after a 10 minute grace); it never blocks the cut-over.

**Admission of the copy pod.** The platform chart gets a fifth Deny policy `<prefix>-volume-copy-pods` matching only `huddle-go-api` creating pods with `component=volume-copy`, and `<prefix>-harness-pods` gets a matchCondition that skips them (`agents-policy.yaml:122-124`), so exactly one policy decides each shape. It admits only: that name and label shape; the image `huddle-go-volcopy@sha256:` under `registry`; the security context above field by field; no env, no envFrom, no ports, no host namespaces, default service account with no token, no node, priority or scheduler overrides, the limits above; and volumes of exactly two claims, both of the pod's own `huddle-go/project` (and `huddle-go/session` for repos) in the slot-a and slot-b names for the same role, the source `readOnly`, plus one `emptyDir`. CEL tests evaluate it against the driver's real pod and a mutant table, as the other policies. Two other platform changes: `agents-namespace.yaml` quota `pods` 21 to 22 and `requests.cpu` and `requests.memory` plus 100m and 128Mi, so one copy pod fits beside 20 harnesses and the broker (`agents-namespace.yaml:93-95`); and a ClusterRole giving the api `get` and `list` on `persistentvolumes` for the storage view's node pin (IMM-3153), nothing more.

**How launches wait.** While a migration of the volume a launch needs is `copying`, `verifying` or `cutover`, that launch waits in the existing launch queue (`docs/design/launch-queue.md`, quota wait 2.2): the session shows `queued` with no pod and a `launch_waiting` notice, stored once and every 10 minutes after, reading `Waiting for storage migration: <role> volume of <project> is moving from <class> to <class> (copying, started <time>)`. The wait has no timer, selects on the migration's completion as the quota gate does, and a stop or delete of the waiting session leaves the line. A migration that is only `pending` (waiting for sessions to end) or `failed` does **not** block a launch: it uses the old claim, which is intact and in use. A launch of a session whose **own** `repos` claim is out of date and which no session holds starts that migration and waits.

**Failure and retry.** Any failure (quota or admission refusal, image pull, pod deadline, `does not fit`, a verify difference, the target claim not binding in 10 minutes) sets the migration `failed` with `reason`, deletes the copy pod and the half-written target claim (freeing quota), leaves the old claim active and every launch unblocked. The reconciler retries up to 3 times (5 minutes, 15 minutes, 1 hour) while the settings still differ and the project is idle; after that the state stays `failed` until the settings change (which starts a new migration) or an owner presses Retry (`POST /api/v1/projects/{projectID}/volumes/migrations/{id}/retry`, `ProjectIntegrations: Create`). A settings change made while a migration runs does not interrupt it: when it finishes the claim is checked again and a further migration starts if it still differs. A change **back** to what the live claim already is cancels a pending migration (state `done`, reason `settings changed back`).

**Audit.** One `project_audit_events` row per step (kind `volume`, actions `migration_started`, `copy_done`, `verified`, `cut_over`, `old_claim_deleted`, `failed`, `retry`), detail `{role, from_claim, to_claim, from_spec, to_spec, files, bytes, reason}`, the migration widening the kind check; for `repos`, the same lines as session events so they show in the session's stream next to the clone lines. Each line names the old claim, and for a Retain class says its data remains on the storage server. Never a path or a file name from the volume.

**Files-specific rule.** While a `files` migration is `copying` or `verifying`, the broker answers **writes** with 409 "the project's files are being moved" and keeps serving reads from the old claim (a write during the copy would be lost at cut-over); the project's sessions are idle by construction, so nothing but people write.

**Files broker rework (owner decision 2026-12-09; its own issue, a prerequisite of a non-`nfs` files class and of files migration).** The broker stops reading the one static `huddle-files-root` export and mounts each project's own files claim. Only what IMM-3151 and IMM-3154 need is fixed here:

- *Mounts.* The broker pod mounts the claim of each project it serves, read-write, at `/data/<project uuid>` (the active claim, whichever slot). Pods cannot gain a volume at runtime, so the rework chooses how the broker gets a claim into its pod (one broker pod per active project, a sidecar-free per-project broker Job-style pod started on demand by the api and reaped when idle, or a node-side mount); that choice, its admission policy (the files guard today admits exactly one claim, `huddle-files-root`, `agents-policy.yaml` files guard) and its quota are the rework's. Whatever it chooses, it mounts by the **active claim name** and the claim must be ReadWriteMany so the broker and the project's session pods share it.
- *Learning the active slot.* The api passes the claim name (or the slot) in each broker request, from `volumes.ActiveClaim`; the broker accepts only `project-<id>-files` or `project-<id>-files-b` for the project id it was asked about, and refuses a claim that is not labelled for that project. A cut-over (D) changes what the next request names; no broker restart is needed beyond the mount change above.
- *`huddle-files-links` and SMB.* The host tool and the Samba shares (`docs/files.md:134-146`) work only for volumes that live under the host's NFS export. After the rework a files claim in a class served from that export (`nfs`) still appears there and the tool must follow the **active slot** (it reads each project's active claim from the api, `cmd/huddle-files-links/main.go:91` builds `project-<id>-files` today); a files claim in any other class (`longhorn`) has no host path, so the tool skips that project, the Files tab through the broker is its only file access, and the project screen says so. The owner chooses the files class knowing that.
- *Existing projects move off `huddle-files-root`.* Their data is under the export as `project-<id>-files` directories of claims that the csi-driver-nfs provisioner made, so the first start after the rework needs no copy: the broker mounts those claims directly. `huddle-files-root`, its PV and the files guard's single-claim rule are then removed in a platform release after the app release that stops using them (apply order, D).
- *Dependency.* The `builtin.files` class choice (B) and the files migration (D) are not allowed for any class but `nfs` until this rework is merged and deployed; IMM-3151 and IMM-3154 build the schema and the migration for all roles, and gate the files role on a platform capability flag `filesPerProjectMount` published in the `huddle-go-platform` ConfigMap (default false, set true by the rework's platform chart).

**What the storage view shows (IMM-3153).** For each project and session volume: role, active claim name and slot, live class, access mode and size, `Bound`/`Pending`, the node pin from the PV's affinity, the pods that mount it, the configured values with the level that supplied each (`source` from the resolver), and one state: `in sync`; `pending: waiting for N running sessions` (or `waiting for session <title>`); `migrating: <step>, started <time>, <files> files and <bytes> so far if known`; `failed: <reason>, attempt N of 3` with Retry; `configured class not admitted by the platform`; or `old claim <name> still present` after a cut-over whose delete is retrying. A pending migration is exactly "live differs from configured and no migration row says done".

**First start, from today's env-configured volumes.** Seeding (A, B) writes the global `builtin` from the very env values the existing claims were created with (and the stored GitHub repo values that already won), so `Effective` equals the live spec for every claim made under them: **nothing migrates**, and `volume_claims` is empty (all slot a). Two honest exceptions, both because the claim never matched the setting: claims made under older defaults (the 12 `project-*-sessions` and 4 `session-*-repos` claims on `fast` that IMM-3134's `scripts/owner/replace-node-pinned-sessions-claims.sh` replaces) and any sessions or repos claim whose env was changed after it was made (`volumes/volumes.go:275-277`, `volumes/sessionrepos.go:62-65` never compared them). Each of those becomes one normal migration, one at a time, when its project is idle. The owner therefore need not run the replace script: unreplaced claims move with their data. The first-start reconciler pass logs how many claims are out of date before it starts any.

**Operator steps** (apply order, since the app refuses a platform that is too old, `platformgate.go:76`): sync the platform chart (cap, copy-pod policy, slot-b names, quota, PV read), then deploy the app (volcopy image, seeds, resolver). Dev first.

**Delivery (owner, 2026-12-09).** The design above is delivered in two epics. **MVP, IMM-3148:** the global level stored and UI-editable for every kind (IMM-3150); `builtin.sessions` and `builtin.repos` at the **global level only**, applying to **new** claims (IMM-3151); the platform cap for sessions, repos and extra volume claims, with the files claim keeping its current admission rule (IMM-3152); and the storage view (IMM-3153). **Phase 2, IMM-3156:** org and project overrides (IMM-3157), the files broker rework (IMM-3155), the files role (IMM-3158) and automatic migration (IMM-3154). Section A applies to the MVP in full; section B's org and project levels, the `files` role and section D are phase 2. Until migration lands, an existing claim is replaced with `scripts/owner/replace-node-pinned-sessions-claims.sh`, as today: a changed global setting applies to new claims only.

**Owner decisions on the open questions (2026-12-09).** (1) The files role is not limited to a `filesClasses` list: the files broker is reworked to mount each project's own claim (section D), and until then only `nfs`. (2) Extra `/mnt/<name>` volumes stay outside migration in this epic; the `-vob-` slot name is reserved so they can join later. (3) Project Managers may override the built-in class and size for their own project, bounded by the platform cap and `builtin.max_size`. There are no open questions left.

Not decided here: in-place volume expansion, migrating extras, migrating a claude-auth claim, a second api replica, a cross-cluster move.

### 3.4 Routes and audit

`/api/v1/orgs/{orgID}/integrations` (list), `/{kind}` (GET, PUT, DELETE), `/{kind}/test`, and `/api/v1/projects/{projectID}/integrations` (list, link, unlink). Every write is an `organization_audit_events` row of a new kind `integration` (the migration widens the check constraint, as 000040 did for `email`). Responses never carry a secret.

## 4. Inbound events

### 4.1 One route per kind, not per organization

`POST /api/v1/integrations/{kind}/events`, registered `Public`, because GitHub and Slack sign with their own scheme and cannot hold a Huddle token. Public routes skip authorization entirely (`NewAccess`, `IsPublic`), so the route has three jobs the core must do **before** any integration code runs:

1. Read at most 1 MiB of body.
2. Verify the signature **first**. GitHub's webhook secret is install-level, so the HMAC is checked against it before any lookup; Slack's signing secret (HTTP mode only) is per organization, so the route finds candidate rows by the id in the payload and verifies against each stored secret. An unknown id, a missing row and a bad signature return the **same** response (401, same body, same timing path: the HMAC is computed against a dummy secret when no row exists), so the route cannot probe which organizations or installations exist.
3. Only then resolve the organization, **from the verified payload**, never from the URL: a GitHub delivery names its installation id, a Slack event its team id, looked up through the unique indexes of section 3.3 so routing is unambiguous. `EventReceiver.Verify` also rejects a timestamp more than 5 minutes off (Slack carries one; GitHub does not, so its replay key is the delivery id).

A replay key is inserted into `integration_event_seen (integration_id, key, seen_at)` with a primary key on the pair; a conflict is a 200 and no work. Rows older than 24 hours are deleted by the same sweeper as the outbox.

A per-organization path would not work for GitHub, which allows one webhook URL per App (**unverified here**), so the operator could not register one per organization. **Recommend the shared route.**

### 4.2 Edge

The route is under `/api`, so ingress, reserved slugs and the service worker need no change. The Cloudflare bot check may challenge GitHub or Slack, which `docs/cutover.md` itself marks unverified for non-browser clients; the first Framework story measures it with a GitHub redelivery.

### 4.3 Slack: Socket Mode, and what it assumes

Slack offers Events API over HTTP, or Socket Mode, where the API opens an outbound WebSocket to Slack and receives events and interactive payloads (button presses) on it. **Recommend Socket Mode.** It needs no public route, so it avoids the Cloudflare question entirely, and it needs no request-signature check on the socket (the connection itself is authenticated by the app-level token), though the code still checks the envelope.

The cost: the socket belongs to one process. With `replicas: 1` that is true (section 2) but a rollout runs two pods at once (`docs/activity.md` describes this), and Slack would then deliver each event to one of two connections. Both would hold sessions only for what they run (`activeSession`), so a button press could land on the pod that does not run the session and answer 409. Two things follow. First, the Slack integration must hold a Postgres advisory lock so only one pod opens the socket; the other retries. Second, a request the lock holder does not run must be handed to the right pod, which does not exist today; **in the single replica case this is unreachable except during a rollout, and during a rollout the 409 is shown to the Slack user as "that session has moved, try again"**. Leader election and cross-pod handoff are not built in this ADR. With O1 recommending one Slack app per organization, each organization with Slack holds its own socket and its own advisory lock, so N organizations are N sockets in one process, and that is the scaling cost of the recommendation.

The Events API fits two replicas better (any pod can verify a signature) but still has the 409 problem, since the session lives on one pod, and it needs the public route. GitHub cannot use Socket Mode, so the webhook route exists either way. **Contradiction with the proposal:** it said Socket Mode avoids the edge problem. It does, but trades it for a process-affinity problem the code already has for permission requests.

## 5. Connections

### 5.1 Organization-level (GitHub, Slack, Google client, email)

One `organization_integrations` row, created by an Organization Admin.

**GitHub (`AuthAppInstall`).** An installation id is not proof of ownership: the install-level App key can mint a token for any installation, so an admin who types a stranger's id would be granted that installation. The id is therefore **never accepted typed**. Huddle starts the install with a signed, single-use `state` (HMAC under a server key, 10 minutes, carrying the organization id and the admin's user id, consumed on first use). GitHub's setup callback returns `installation_id` and `state`; the API checks the state, then runs GitHub's user-to-server OAuth for the admin on the same callback and confirms the installation appears in that user's accessible installations (**the exact GitHub endpoint is unverified**), and only then writes the row. A second organization claiming a bound installation gets 409.

**Slack (`AuthOrgOAuth`).** Bot token, app-level token, signing secret (HTTP mode only), team id; the team id is verified by `auth.test` on save. Which Slack app is O1. **Email (`AuthKeys`):** what the backend stores today.

### 5.2 Per user (Google, Slack linking)

```sql
user_integration_connections (
  id uuid primary key, user_id text not null,
  integration_id uuid not null references organization_integrations on delete cascade,
  external_id text not null,          -- Google subject, Slack user id
  external_label text not null,       -- the email shown to the person
  scopes text[] not null,
  tokens_ciphertext bytea not null,   -- access, refresh, expiry, sealed
  status text not null,               -- connected, needs_reauth
  created_at, updated_at,
  unique (user_id, integration_id)
)
```

Sealed with AAD of the connection id and `tokens`. A route returns the label, the scopes and the status, never a token (`GET /api/v1/me/integrations`), and a delete revokes at the provider before deleting the row (RFC 7009 where offered, as `mcpauth` already does). **The tokens never leave the server**: tools run in the API and the pod sees only results, as `huddle_mail` does.

The acting rule is the one in `server/mcprequester.go`: a tool call on a user connection is allowed only when `resolveRequester` finds one person for the whole turn and that person owns the connection. In a collaborative session where several people have sent messages in the turn, the call is refused with the words `requesterSeveral` already produces, and a child session keeps its parent's requester. The check goes where `mcpResolve` runs the personal check today (the `checkRequester` flag), so the integration's `CallTool` never has to repeat it; a test pins that a call with the wrong requester never reaches `CallTool`.

**Reuse of `mcpauth/`.** Token refresh, PKCE, revocation and the per-key lock fit Google. Discovery does not: Google publishes no RFC 9728 metadata or dynamic registration, and `mcpauth.Store` is keyed by an MCP server id (`mcpOAuthStore` is over `project_mcp_oauth`). Google needs a second `Store` over `user_integration_connections` with fixed endpoints. Whether `mcpauth.Client` runs with fixed endpoints and a manual client without discovery is **unverified** (the manual client fallback in `docs/mcp-oauth.md` suggests yes); the Google story reads the entry points first and falls back to a small shared helper.

## 6. Events out: an outbox

`listingBroker` is the wrong base: it is in memory, keyed by user and scope, and carries only "something changed in this project" wakeups (`notify`, `notifyEvents`, `notifyAll`), not facts. A notification that a session failed must survive a restart. Delivery is **at-least-once**: a crash between the post and `delivered_at` sends a duplicate, so the Slack notifier passes an idempotency key where the API offers one and otherwise accepts the rare duplicate.

```sql
integration_outbox (
  id bigserial primary key,
  organization_id uuid not null, project_id uuid, session_id uuid,
  kind text not null,       -- session_finished, session_failed, approval_needed, question_asked
  actor_user_id text,       -- who started the session, for DMs
  payload jsonb not null,   -- ids and short labels; titles are untrusted
  created_at timestamptz not null default now(),
  delivered_at timestamptz,
  attempts int not null default 0,
  next_attempt_at timestamptz not null default now()
)
```

Rows are written where the session already changes state: `sessionRun.finish` and `sessionRun.fail` in `server/sessionrun.go`, and the permission and question paths in `server/sessionpermissions.go` (exact insertion points **unverified**; the child story reads them), and the outbox row is inserted **in the same database transaction** as the status change, so there is no status without its row and no row without its status.

A worker in the API polls `WHERE delivered_at IS NULL AND next_attempt_at <= now()` with `FOR UPDATE SKIP LOCKED`, calls each enabled `Notifier` for the organization, and sets `delivered_at`. A failure backs off (1 minute, then doubling to 1 hour) and gives up after 8 attempts, recording the last error text with secrets removed (the `mail.Redact` approach). `SKIP LOCKED` is what makes a second replica safe without leader election, which is the point of a table over an in-memory channel.

The payload carries identifiers and short labels (project name, session title cut to 100 characters, a link) and never message text, tool input or file content. A session title is derived from user input, so it is untrusted text: notifiers escape it (and neutralise mentions, section 7.2) rather than trusting it.

Retention: delivered rows older than 7 days and undelivered ones older than 30 are deleted by the sweeper. That is the recommendation in O3, not a measured need.

## 7. Permissions and security

### 7.1 Casbin resources

| resource | verbs | who |
|---|---|---|
| `OrganizationIntegrations` | Read, Create, Patch, Delete | Organization Admin and Owner |
| `ProjectIntegrations` | Read, Create, Delete | Read: every member (as `ProjectEgress: Read`); Create and Delete: Project Manager, to link what the organization integration already shows the project |
| own connections | none | any signed-in user, for their own `/api/v1/me/integrations`; a token is refused (the "Personal servers" rule in `docs/mcp-servers.md`) |

`roles.TestRolesMatchDocs` fails until `docs/roles.md` and `roles/roles.go` agree, so the Framework story changes both together. A Project Manager links only within what the admin installed, so cannot widen reach, as `ProjectMCPServers` differs from `OrganizationMCPServers`.

### 7.2 What each integration's tools can do under prompt injection

Assume the agent reads attacker text (a GitHub issue, an email, a document) and is told to misuse its tools. The guards below are structural, not the model's judgement.

| integration | worst thing a tool call can do | guard |
|---|---|---|
| email | send mail from the organization's address to a Huddle user | exists: recipients must be verified Huddle users, approval on every send with no always-allow rule, 10 per session and 50 per organization per hour (`docs/email.md`) |
| Slack post | exfiltrate session content to a channel, or post a link that leads somewhere hostile | the tool posts only to channels linked to the project (the `Linker` allow-list), never to a channel id the model supplies; approval on every post, no always-allow rule (the `huddle_mail` precedent, `validateMCPToolRule`); message text cut to 4 KiB; `@channel`, `@here`, `@everyone` and `<!...>` broadcast forms are neutralised (escaped) before posting; no tool lists workspace users or channels beyond the project's links |
| Slack read | read a channel the bot is in | **not provided in v1**: agents post, they do not read history; start-work messages enter as a user prompt, not a tool result |
| Drive, Docs | read any file the user can read and move its content into a session; share a file with an outsider | read tools need approval like any MCP tool (never auto-allowed, `docs/mcp-servers.md` "Permissions"); sharing is not a tool in v1 (no permission change, no external link); create and edit tools ask every time |
| Calendar | read private events; create an event inviting an outsider | invitations to anyone outside the user's domain are refused by the tool; approval on write |
| Gmail (agent tool) | read all mail; send as the person | send needs approval every time with no always-allow; recipient rules are **not** the Huddle-user rule here, because the person's own mail goes to anyone: the approval prompt showing the whole input is the guard, and this is the integration with the largest blast radius, so it ships last and behind its own project switch (section 9) |
| cross-tool | read a Drive or Docs file, then send it out through a Slack post, an email, or a web fetch | each outbound tool asks on every call and shows its whole input, so the person sees the content leaving; the approval prompt is the only control between the two calls, and no tool combination is blocked structurally, which is why a project enables only the integrations it needs and Google read tools are behind their own switch |
| GitHub | push code, comment, merge | git push uses the linked repositories only (section 8); API tools that merge or delete are not provided; comment and PR creation ask |

A prompt a person approves without reading is not a defence, so every row removes capability first and asks second, and the prompt shows the whole input (the cuts in `docs/email.md` "Approval" are the model).

### 7.3 Link allow-lists and inbound

`Linker.Allowed` runs on every tool call, not only at link time, so unlinking stops a running session on its next call (as `huddle_mail` re-reads its opt-in row). A channel or repository the integration cannot see is refused with the same words as one that does not exist. Every inbound route verifies a signature in constant time, bounds the body, checks the timestamp where there is one and deduplicates (section 4.1).

## 7A. Tool surface and context budget

Each integration exposes a small, coarse set (5 to 8 tools): `drive_search` and `docs_read` rather than one tool per endpoint, tight descriptions, and outputs bounded server-side (paginate, truncate, and end with a note on how to fetch more).

**Selection exists and applies.** `project_mcp_tool_selections` (migration 000061, `server/mcptoolselect.go`) stores per server the tool names a project wants; the launch config carries it as `HUDDLE_MCP_TOOLS`, and the proxy filters both the list and each call. It is keyed by `server_id` over `project_mcp_servers`, and a built-in server has no such row, so the Framework story must give built-in servers an equivalent (key by integration id and server name). Tools also reach a session only for integrations the project enabled.

**Deferred loading is not on for us today.** `mcptoolselect.go` records that the Claude harness runs without tool search off the Anthropic provider (IMM-2788); `harnesses/claude/src/runner.ts` sets `ENABLE_TOOL_SEARCH=false` for those providers, so every enabled server's definitions are fixed starting context. An `anthropic` provider with a custom base URL also runs without it (IMM-2835, `HUDDLE_TOOL_SEARCH=off`, `harnesses/claude/src/env.ts`). Whether tool search is active for an Anthropic-provider session, and whether it covers MCP tools served through the hub, is **unverified**: the SDK (`@anthropic-ai/claude-agent-sdk` 0.3.322 in `harnesses/claude/package.json`) is not installed in this tree, so its own docs were not read. Open question O9, recommendation: confirm, then rely on it for Anthropic providers and keep the small sets for the rest.

**Estimate, not a measurement.** `huddleMailToolsJSON` (`send_email`, one tool with five parameters) is 1,357 bytes, about 350 tokens at 4 bytes per token. Allowing 250 to 450 per coarse tool: Slack 3 tools (post, reply, list linked channels) about 1,000; GitHub 6 about 2,200; email 1 about 350; Google 8 across Drive, Docs, Calendar and Gmail about 3,000. All four on is roughly 6,500 tokens, paid every turn unless deferred, and Google's share is why each Google service has its own project switch.

## 8. GitHub (D3)

### 8.1 What D3 builds

A Huddle GitHub App registered once per install by the operator (App id, private key and webhook secret are install settings), installed by an organization admin; the installation id is the organization's config. Projects link repositories the installation can see; PR and check state arrive as `pull_request`, `check_suite` and `check_run` webhooks on the shared route. Existing stories: IMM-2980 settings screen, IMM-2981 the App and install flow, IMM-2982 webhook endpoint, IMM-2983 repository association, IMM-2954 PR state for a session's branch.

### 8.2 Where the code contradicts the brief

D3 says linking a repository "grants them access". Today access means a secret delivered as env at launch (`GITHUB_APP_*` in `docs/issue-flow.md`), and the principle this ADR keeps is that credentials never reach the pod. The two collide in git itself: a `git push` from the pod needs a credential in the pod. Options:

| option | how | cost |
|---|---|---|
| A. Server-side tools only | GitHub API actions are MCP tools served by the API (`huddle_github`); the pod never pushes | agents cannot use ordinary git push; the whole coding flow, including `issue-flow` (`docs/issue-flow.md`), assumes it can |
| B. Short-lived scoped token in the pod | at launch, mint an installation token limited to the project's linked repositories and the permissions it needs (the installation token request takes `repositories` and `permissions`), and deliver it as an env var like a project secret | an installation token lasts **1 hour** (GitHub's rule, **unverified here**), a session runs for days, and the pod's env is fixed at launch, so it goes stale; a leaked token is valid for an hour and for only the linked repositories |
| C. B plus a refresh through the hub | a git credential helper in the pod asks the API through the hub for a fresh token on each use | needs a new hub message and a harness change; and it is **not stronger than B** against a prompt-injected agent, which can run `git credential fill` and read the token as the helper hands it over. C only shortens a token's life |

**Recommend A for tools (PR, issue, check state) plus B for push**: a token minted at launch and at every resume, scoped to the linked repositories, with contents read/write and pull requests only and **never `workflows`**. C moves to section 14 as later work and carries no points here. Because a leaked or abused token can push, require branch protection on the linked repositories' default branches (pull request required, no direct push) or, at minimum, have Huddle read the setting when linking and warn the admin and project manager if it is absent (the read is **unverified** as to which permission it needs). The project's UI says plainly that git access is a one-hour token in the pod, a weaker guarantee than the MCP tools. Open question O5 asks the owner to confirm.

## 10. Slack (D6, D7)

### 10.1 Identity

There is **no automatic email matching**. Slack has no verified-email flag, and a workspace admin or SCIM provisioning can set any member's email to anyone's, so a match on email would let a Slack admin act as any Huddle user. Linking is only through a signed, single-use, 10-minute link tied to the Slack user id, which the bot sends privately; the person opens it in a browser where they are **already signed in to Huddle** (the flow never creates a Huddle session, and a signed-out visitor is told to sign in first and reopen it) and confirms. It writes a `user_integration_connections` row (`external_id` is the Slack user id) and is refused unless that Huddle user is a member of the organization that owns the Slack team. An unlinked Slack user cannot start work, post to a session or answer a request, and is told to link.

### 10.2 What a linked Slack user can do, and as whom

Every inbound action runs as the linked Huddle user and must pass the same permission check as the same action from the browser. Calling the existing handlers in-process needs an actor in context (`actorFromContext` in `server/sessionpermissions.go`) but the router guard (`Access`) is not the only check: some handlers check in-handler through `SessionAPI.mayHold` and `mayAnswerPrompts` in `server/permissionrules.go`, which call the same authorizer for a subject, a project and a permission. Calling a handler in-process skips the guard, so the Slack handler must perform the check itself. `AuthorizeAs(ctx, userID, permission, project)` reuses the `mayHold` path rather than a second one, and every Slack action passes through it. This is the highest-risk implementation detail in the ADR, and a test must pin that a Slack user without `PermissionPrompts: Answer` cannot approve a prompt.

| Slack action | what happens | permission |
|---|---|---|
| `/huddle` or an app mention in a channel linked to a project | creates a session in that project, as the linked user, with the message text as the first prompt; replies in the thread | whatever creating a session needs today |
| a reply in that thread | a follow-up message in the same session, as the sender, each author recorded (so the personal-connection rule of 5.2 sees the right requester) | the participant rules in `docs/participants.md` |
| Allow or Deny on a permission request | an interactive message calls the same code as `AnswerPermission`, as the linked user | `PermissionPrompts: Answer`, and the personal-tool rule that only the owner answers a `my_` tool applies unchanged |
| answer to an agent question | the same path as a question answer in `docs/sessions.md` "Agent questions" | the session's participants |
| notifications | posted by the notifier | none (outbound) |

A thread reply from an unlinked Slack user is ignored with an ephemeral "link your account" reply; it is never attributed to the session starter. A channel not linked to a project does nothing: the bot says which project to link. Two people in a thread starting different turns follow `requesterSeveral`, which blocks personal tools for that turn, as in the browser.

### 10.3 Notifications (D7)

Channel posts (finished, failed, needs approval) go to the channel the project linked; DMs go to users who opted in (`notify_dm` on their Slack connection, default off), about sessions they started, using the outbox's `actor_user_id`. A needs-approval post names the tool and project, never the input, which may hold what the agent read (O6).

## 11. Owner decisions

- **D1** in-tree and plugin-shaped: Go packages implementing one `Integration` interface, compiled in, clean enough to move out of process later, no plugin protocol now.
- **D2** organization-wide integrations configured by an organization admin; projects opt in and associate resources (repositories, channels).
- **D3** GitHub through a new Huddle GitHub App, one per install, registered by the operator and installed by an org admin; projects link repositories the installation sees; PR and check state by webhook, not polling.
- **D4** the organization email backend becomes the email integration (migrated, not rebuilt); Gmail becomes a third backend kind beside SES and SMTP.
- **D5** each user connects their own Google account by OAuth and agents act as the session starter; the org admin registers the OAuth client; tools are Drive, Docs, Calendar and Gmail.
- **D6** Slack, all four: notifications, agent posts, start work from Slack, reply to agent questions; sessions from Slack run as the linked Huddle user with their permissions; unlinked users cannot start work.
- **D7** notifications go both to per-project channels and, by opt-in, to a user's DMs about their own sessions.

D3 is the one the code refines: "which grants them access" cannot mean a durable credential in the pod (section 8.2).

## 12. Open questions (accepted as recommended, 2026-12-03)

The owner accepted every recommendation below as written. O3's numbers and O9's confirmation remain to be measured in the stories that build them.

| id | question | recommendation |
|---|---|---|
| O1 | One Slack app per install (the operator registers it) or one per organization? | **Per organization.** A per-install app must be distributed across workspaces and pass Slack review to be listed; a per-organization app is made in the customer's workspace and needs no review. The cost: one Socket Mode connection and one advisory lock per organization (section 4.3), and each admin pastes a manifest the settings screen supplies |
| O2 | Whose mailbox does the Gmail backend send from? | the admin designates one connected mailbox (section 9.1); revisit if organizations want per-user From |
| O3 | Outbox retention | 7 days delivered, 30 days undelivered (section 6); no measurement behind either number |
| O4 | Retire existing per-project Slack and Google MCP servers? | **Coexist.** Nothing here replaces a server a person registered by URL; reserved names prevent a clash |
| O5 | GitHub credentials in the pod (section 8.2) | A for tools plus B for push (one-hour token scoped to linked repositories, contents and pull requests only, never `workflows`), with branch protection required or warned on; C is not stronger than B and is deferred. Owner to confirm a one-hour scoped token in the pod is acceptable |
| O6 | Show tool input in Slack approval messages? | No in v1 (section 10.3); an approval from Slack of an input nobody read is the prompt-injection case in section 7.2 |
| O7 | Slack Socket Mode leader election and cross-pod handoff | Advisory lock now (section 4.3); build handoff only when a second replica is planned |
| O8 | Should `ProjectIntegrations: Create` let a Project Manager link any channel or repository the organization integration sees, or only those an admin marked linkable? | Any the integration sees, since linking grants only that project's own agent tools, and the admin chose to install the integration at all; revisit if a workspace has private channels the admin does not want agents posting to |
| O9 | Is tool search active for MCP tools on Anthropic providers? | Unverified. It is off for non-Anthropic providers (IMM-2788) and for an `anthropic` provider with a custom base URL (IMM-2835, `HUDDLE_TOOL_SEARCH=off`). Confirm from the SDK docs, then enable and rely on it where it applies (section 7A) |

## 13. Order of work and issues

Order: framework, GitHub, email, Slack, Google. Sizes are estimates, not measurements.

| epic | story | pts |
|---|---|---|
| **A. Framework** | migration: `organization_integrations` with the two unique indexes, `project_integration_links`, audit kind; `Integration` interface and registry | 5 |
| | org routes, secret sealing, `integrationAAD`, tests including write-only and keep-on-omit | 5 |
| | `OrganizationIntegrations` and `ProjectIntegrations` resources, `docs/roles.md` and `roles/roles.go` together | 3 |
| | shared Public route, body bound, signature-first handling, `integration_event_seen`, and the Cloudflare measurement | 5 |
| | `integration_outbox` in the status transaction, worker with `SKIP LOCKED`, insertion points, sweeper | 8 |
| | organization settings screen and project integrations tab | 5 |
| | built-in MCP server dispatch generalizing `huddleMailList` and `huddleMailCall`, with reserved names | 5 |
| | tool selection for built-in servers | 3 |
| | `user_integration_connections` migration and `/me/integrations` routes | 5 |
| **B. GitHub** | operator App settings; IMM-2980 settings screen | 3 |
| | IMM-2981 the App, signed-state install callback, user-to-server check, 409 on a claimed installation | 8 |
| | IMM-2982 webhook endpoint with signature check | 3 |
| | IMM-2983 associate project with repositories, branch-protection check | 5 |
| | IMM-2954 PR number and state for a session's branch | 3 |
| | `huddle_github` tools (PR, issue, check state), approvals | 5 |
| | scoped installation token at launch and resume (option B) | 5 |
| **C. Email** | `email` integration reads the existing table, permissions folded | 3 |
| | email-row migration that reserves the built-in names and refuses a project that already has one | 3 |
| **D. Slack** | Slack settings, manifest, bot token, `auth.test`, test | 3 |
| | Socket Mode client, per-organization advisory lock, envelope checks | 5 |
| | signed link flow, membership check, `AuthorizeAs` | 5 |
| | Slack channel-link UI and `Linker` | 3 |
| | notifier: channel posts | 5 |
| | `notify_dm` opt-in and DMs | 2 |
| | start work and thread replies | 8 |
| | interactive permission and question answers | 5 |
| | `huddle_slack` post tool with approval, mention neutralising and channel allow-list | 3 |
| **E. Google** | OAuth client settings and the per-user token store (decide the `mcpauth` reuse first, section 5.2) | 8 |
| | connect and revoke routes, account page section | 5 |
| | per-service project switches | 2 |
| | Drive and Docs tools | 5 |
| | Calendar tools | 3 |
| | Gmail tools, behind its own project switch | 5 |
| | Gmail backend kind and sender (needs the Google connection) | 5 |

**Status 2026-12-04 (IMM-3005, story C1 done).** The `email` kind reads the existing `organization_email_backends` table and appears in the organization integrations list with the backend's status; no data moved and no migration was needed. The email routes are checked as `OrganizationIntegrations: Read` and `Patch` and the `OrganizationEmail` resource was removed from `roles/roles.go`, `docs/roles.md` and the golden policy (4 fewer p rules); the same Organization Admin and Owner hold the new ones, so no one's access changed. The generic PUT and DELETE refuse `email` with 409 until IMM-3006 (C2) moves the rows. See `docs/integrations.md` "Email".

**Status 2026-12-04 (IMM-3006, story C2 done).** The email rows moved: migration 000104 drops `organization_email_backends` and the backend is the organization's `organization_integrations` row of kind `email`, with a real org-level schema and its secrets in the single sealed box of section 3.3. The code could not convert the old data (each old secret was its own box under the organization id, and only the application holds the credentials key), so by owner decision nothing is carried across and each organization enters its email settings once. The same migration refuses to run, naming the project, organization or install tier and the server, when any MCP server already uses a reserved built-in name (`huddle`, `huddle_mail`, `huddle_goal`, `huddle_github`, `huddle_slack`, `huddle_google`), and widens the `project_mcp_servers` name check to them. The generic PUT and DELETE for `email` stay 409: the email route holds checks a schema cannot (public SMTP host, sender identity, keep-secret rule) and the `email` audit kind. The `ExternalOrganizationState` shim of IMM-3005 is gone, reduced to `RouteManaged` (the 409 only). See `docs/email.md` for rollback.

Totals from the table: A 44, B 32, C 6, D 39, E 33, **154 points**. The Framework is 44 of them and everything else depends on it, so it is the first epic to cut into stories and the one to review hardest.

## 14. Not decided here

No plugin protocol (D1); no hub-fed git credential helper (option C, 8.2), which is later work and not stronger than B; no second replica, leader election or cross-pod request handoff; no Slack read tools, Drive sharing, outside calendar invitations or GitHub merge tool; no secret rotation (`HUDDLE_CREDENTIALS_KEY` stays one key, and each new sealed column adds to what a rotation must re-seal).
