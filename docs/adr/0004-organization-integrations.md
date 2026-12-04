# ADR 0004: Organization integrations

Status: Accepted 2026-12-03. The owner accepted every open question as recommended, O1 to O9 (section 12). Proposed the same day. Decision record under parent epic IMM-2979. Owner decisions already made (2026-12-03), recorded in section 11: D1 in-tree and plugin-shaped, D2 organization-wide and admin-configured, D3 GitHub through a new Huddle GitHub App, D4 email becomes an integration and Gmail a third backend, D5 Google Workspace per user, D6 Slack with all four capabilities, D7 notifications to channels and to opted-in users. This ADR settles the shape that carries all four and the order of work. Section 12 lists the questions that were open, each with the recommendation the owner accepted.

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

**Amended 2026-12-04 (IMM-3025), owner: config is per level, not per field.** The `Integration` interface lists the levels a kind needs (`Levels() []Level`: `global`, `org`, `project`, `user`, any subset) and a JSON Schema for each (`Schema(level)`), replacing the org-only field list `Config() ConfigSchema`. A property marked `"writeOnly": true` is a secret (sealed, returned only as set or not set); one marked `"readOnly": true` is set by the server only (the old `ServerSet`). `Requires() []Kind` names kinds that must be installed and enabled in the same organization first. Storage by level: `global` is deploy config read at startup (`HUDDLE_INTEGRATION_<KIND>_CONFIG`, `..._SECRETS`, `..._SECRETS_FILE`), never in the database and never returned (the kinds route says only whether it is present and valid); `org` is `organization_integrations` as above; `project` is the new `project_integration_configs (project_id, integration_id, config, secrets_ciphertext)`, separate from the links; `user` is two columns on `user_integration_connections` (`config`, `config_secrets_ciphertext`), the smaller change, so a user's settings need a connection. Each sealed box is bound to its row id and column under a domain string of its own level (`huddle-go/org-integration/v1:`, `huddle-go/project-integration/v1:`, `huddle-go/user-integration/v1:`). Every level is validated against its schema on every write, and "empty means keep" holds for secrets at every level. Installing or enabling a kind is refused while a kind it requires is not installed and enabled; disabling or removing a kind is refused while an enabled kind requires it, both inside the organization lock. See `docs/integrations.md`.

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
