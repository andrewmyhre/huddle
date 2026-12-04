# ADR 0004: Organization integrations

Status: Proposed 2026-12-03. Decision record under parent epic IMM-2979. Owner decisions already made (2026-12-03), recorded in section 11: D1 in-tree and plugin-shaped, D2 organization-wide and admin-configured, D3 GitHub through a new Huddle GitHub App, D4 email becomes an integration and Gmail a third backend, D5 Google Workspace per user, D6 Slack with all four capabilities, D7 notifications to channels and to opted-in users. This ADR settles the shape that carries all four and the order of work. Section 12 lists the questions still open, each with a recommendation.

Every claim about the code was read on `main` at `553aac09` and cites a file and a symbol, not a line. Anything not measured is marked **unverified**. Where the code disagrees with the owner's brief or with the proposal, the text says so (sections 4.3, 7.2, 8.2 and 9.2 hold the four that matter).

## 1. The problem

Huddle reaches the outside world in three unconnected ways (per-project secrets used by scripts in the pod, remote MCP servers, and the built-in `huddle_mail`), and nothing flows in: no webhook route exists and nothing tells a person outside the browser that a session finished or needs an answer. The goal is one framework in which an organization admin turns on GitHub, email, Slack or Google Workspace once, projects opt in and link resources, agents get tools, and events go out and come in. This ADR decides the framework, what each integration adds, who may do what, what a prompt-injected agent can do, and the order of work.

## 2. What exists, measured

| mechanism | where | what it means here |
|---|---|---|
| No integration concept | `server/` has `organizationemail.go`, `mcpstore.go`, `tieredmcpservers.go`, and nothing generic | there is nothing to extend; the framework is new, and the email backend is the one thing to migrate |
| Tiers | `docs/mcp-servers.md` "Tiers": a `project_mcp_servers` row sits at exactly one of project, organization, install or personal; the nearest tier wins by name; `project_mcp_overrides` lets a project switch off an inherited server | the model D2 asks for (admin configures, project opts in) already exists for MCP servers, and an integration should reuse its vocabulary |
| Email backend | table `organization_email_backends` (migration `000040_organization_email.sql`), primary key `organization_id` so one per organization, kind check `ses` or `smtp`; `OrganizationEmailAPI.SenderFor` in `server/organizationemail.go` hands out a `mail.Sender`; the `mail` package has `Sender`, `Message`, `Fake` and the SES and SMTP senders | one row per organization already behaves like "one integration of kind email per organization" |
| Sealed secrets | `secretbox.Box` (`Seal`, `Open` with associated data), key from `HUDDLE_CREDENTIALS_KEY`, one key and no rotation; each caller binds its own data: `organizationEmailAAD`, `mcpOAuthAAD`, `mcpTierHeaderAAD`, `secretAAD` | a new table seals the same way, with its own AAD function; answers carry `has_secret` style booleans, never the value |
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

`unique (organization_id, kind)` means one GitHub App installation, one Slack workspace and one Google client per organization. That matches `organization_email_backends` (one per organization). A second Slack workspace per organization is out of scope.

### 3.4 Routes and audit

`/api/v1/orgs/{orgID}/integrations` (list), `/{kind}` (GET, PUT, DELETE), `/{kind}/test`, and `/api/v1/projects/{projectID}/integrations` (list, link, unlink). Every write is an `organization_audit_events` row of a new kind `integration` (the migration widens the check constraint, as 000040 did for `email`). Responses never carry a secret.

## 4. Inbound events

### 4.1 One route per kind, not per organization

`POST /api/v1/integrations/{kind}/events`, registered `Public`, because GitHub and Slack sign with their own scheme and cannot hold a Huddle token. Public routes skip authorization entirely (`NewAccess`, `IsPublic`), so the route has three jobs the core must do **before** any integration code runs:

1. Read at most 1 MiB of body .
2. Resolve the organization **from the signed payload**, never from the URL: a GitHub delivery names its installation id, a Slack event its team id. The lookup is `config->>'installation_id'` or `config->>'team_id'` on `organization_integrations`; an unknown id is a 202 with no work, so the route cannot be used to probe which organizations exist.
3. Call `EventReceiver.Verify`, which checks the HMAC over the raw body in constant time against the stored secret, rejects a timestamp more than 5 minutes off (Slack carries one; GitHub does not, so GitHub replay protection is the delivery id), and returns a replay key.

A replay key is inserted into `integration_event_seen (integration_id, key, seen_at)` with a primary key on the pair; a conflict is a 200 and no work. Rows older than 24 hours are deleted by the same sweeper as the outbox.

A per-organization path would not work for GitHub, which allows one webhook URL per App (**unverified here**), so the operator could not register one per organization. **Recommend the shared route.**

### 4.2 Edge

The route is under `/api`, so ingress, reserved slugs and the service worker need no change. The Cloudflare bot check may challenge GitHub or Slack, which `docs/cutover.md` itself marks unverified for non-browser clients; the first Framework story measures it with a GitHub redelivery.

### 4.3 Slack: Socket Mode, and what it assumes

Slack offers Events API over HTTP, or Socket Mode, where the API opens an outbound WebSocket to Slack and receives events and interactive payloads (button presses) on it. **Recommend Socket Mode.** It needs no public route, so it avoids the Cloudflare question entirely, and it needs no request-signature check on the socket (the connection itself is authenticated by the app-level token), though the code still checks the envelope.

The cost: the socket belongs to one process. With `replicas: 1` that is true (section 2) but a rollout runs two pods at once (`docs/activity.md` describes this), and Slack would then deliver each event to one of two connections. Both would hold sessions only for what they run (`activeSession`), so a button press could land on the pod that does not run the session and answer 409. Two things follow. First, the Slack integration must hold a Postgres advisory lock so only one pod opens the socket; the other retries. Second, a request the lock holder does not run must be handed to the right pod, which does not exist today; **in the single replica case this is unreachable except during a rollout, and during a rollout the 409 is shown to the Slack user as "that session has moved, try again"**. Leader election and cross-pod handoff are not built in this ADR.

The Events API fits two replicas better (any pod can verify a signature) but still has the 409 problem, since the session lives on one pod, and it needs the public route. GitHub cannot use Socket Mode, so the webhook route exists either way. **Contradiction with the proposal:** it said Socket Mode avoids the edge problem. It does, but trades it for a process-affinity problem the code already has for permission requests.

## 5. Connections

### 5.1 Organization-level (GitHub, Slack, Google client, email)

One `organization_integrations` row, created by an Organization Admin. GitHub (`AuthAppInstall`): the App's id, key and webhook secret are install-level settings, the organization stores only the installation id, and the API verifies it by minting an installation token before saving. Slack (`AuthOrgOAuth`): bot token, app-level token, signing secret (HTTP mode only), team id; which Slack app is O1. Email (`AuthKeys`): what the email backend stores today.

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

`listingBroker` is the wrong base: it is in memory, keyed by user and scope, and carries only "something changed in this project" wakeups (`notify`, `notifyEvents`, `notifyAll`), not facts. A notification that a session failed must survive a restart and must be sendable once.

```sql
integration_outbox (
  id bigserial primary key,
  organization_id uuid not null, project_id uuid, session_id uuid,
  kind text not null,       -- session_finished, session_failed, approval_needed, question_asked
  actor_user_id text,       -- who started the session, for DMs
  payload jsonb not null,   -- ids and short labels, never message text
  created_at timestamptz not null default now(),
  delivered_at timestamptz,
  attempts int not null default 0,
  next_attempt_at timestamptz not null default now()
)
```

Rows are written where the session already changes state: `sessionRun.finish` and `sessionRun.fail` in `server/sessionrun.go`, and the permission and question paths in `server/sessionpermissions.go` (exact insertion points **unverified**; the child story reads them), in the same function that writes the stored status.

A worker in the API polls `WHERE delivered_at IS NULL AND next_attempt_at <= now()` with `FOR UPDATE SKIP LOCKED`, calls each enabled `Notifier` for the organization, and sets `delivered_at`. A failure backs off (1 minute, then doubling to 1 hour) and gives up after 8 attempts, recording the last error text with secrets removed (the `mail.Redact` approach). `SKIP LOCKED` is what makes a second replica safe without leader election, which is the point of a table over an in-memory channel.

The payload carries identifiers and short labels (project name, session title cut to 100 characters, a link), never message text, tool input or file content, so a notification cannot leak what the session said.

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
| Slack post | exfiltrate session content to a channel, or post a link that leads somewhere hostile | the tool posts only to channels linked to the project (the `Linker` allow-list), never to a channel id the model supplies; approval on every post, no always-allow rule (the `huddle_mail` precedent, `validateMCPToolRule`); message text cut to 4 KiB; no tool lists workspace users or channels beyond the project's links |
| Slack read | read a channel the bot is in | **not provided in v1**: agents post, they do not read history; start-work messages enter as a user prompt, not a tool result |
| Drive, Docs | read any file the user can read and move its content into a session; share a file with an outsider | read tools need approval like any MCP tool (never auto-allowed, `docs/mcp-servers.md` "Permissions"); sharing is not a tool in v1 (no permission change, no external link); create and edit tools ask every time |
| Calendar | read private events; create an event inviting an outsider | invitations to anyone outside the user's domain are refused by the tool; approval on write |
| Gmail (agent tool) | read all mail; send as the person | send needs approval every time with no always-allow; recipient rules are **not** the Huddle-user rule here, because the person's own mail goes to anyone: the approval prompt showing the whole input is the guard, and this is the integration with the largest blast radius, so it ships last and behind its own project switch (section 9) |
| GitHub | push code, comment, merge | git push uses the linked repositories only (section 8); API tools that merge or delete are not provided; comment and PR creation ask |

A prompt a person approves without reading is not a defence, so every row removes capability first and asks second, and the prompt shows the whole input (the cuts in `docs/email.md` "Approval" are the model).

### 7.3 Link allow-lists and inbound

`Linker.Allowed` runs on every tool call, not only at link time, so unlinking stops a running session on its next call (as `huddle_mail` re-reads its opt-in row). A channel or repository the integration cannot see is refused with the same words as one that does not exist. Every inbound route verifies a signature in constant time, bounds the body, checks the timestamp where there is one and deduplicates (section 4.1).

## 7A. Tool surface and context budget

Each integration exposes a small, coarse set (5 to 8 tools): `drive_search` and `docs_read` rather than one tool per endpoint, tight descriptions, and outputs bounded server-side (paginate, truncate, and end with a note on how to fetch more).

**Selection exists and applies.** `project_mcp_tool_selections` (migration 000061, `server/mcptoolselect.go`) stores per server the tool names a project wants; the launch config carries it as `HUDDLE_MCP_TOOLS`, and the proxy filters both the list and each call. It is keyed by `server_id` over `project_mcp_servers`, and a built-in server has no such row, so the Framework story must give built-in servers an equivalent (key by integration id and server name). Tools also reach a session only for integrations the project enabled.

**Deferred loading is not on for us today.** `mcptoolselect.go` records that the Claude harness runs without tool search off the Anthropic provider (IMM-2788); `harnesses/claude/src/runner.ts` sets `ENABLE_TOOL_SEARCH=false` for those providers, so every enabled server's definitions are fixed starting context. Whether tool search is active for an Anthropic-provider session, and whether it covers MCP tools served through the hub, is **unverified**: the SDK (`@anthropic-ai/claude-agent-sdk` 0.3.322 in `harnesses/claude/package.json`) is not installed in this tree, so its own docs were not read. Open question O9, recommendation: confirm, then rely on it for Anthropic providers and keep the small sets for the rest.

**Estimate, not a measurement.** `huddleMailToolsJSON` (`send_email`, one tool with five parameters) is 1,388 bytes, about 350 tokens at 4 bytes per token. Allowing 250 to 450 per coarse tool: Slack 3 tools (post, reply, list linked channels) about 1,000; GitHub 6 about 2,200; email 1 about 350; Google 8 across Drive, Docs, Calendar and Gmail about 3,000. All four on is roughly 6,500 tokens, paid every turn unless deferred, and Google's share is why each Google service has its own project switch.

## 8. GitHub (D3)

### 8.1 What D3 builds

A Huddle GitHub App registered once per install by the operator (App id, private key and webhook secret are install settings), installed by an organization admin; the installation id is the organization's config. Projects link repositories the installation can see; PR and check state arrive as `pull_request`, `check_suite` and `check_run` webhooks on the shared route. Existing stories: IMM-2980 settings screen, IMM-2981 the App and install flow, IMM-2982 webhook endpoint, IMM-2983 repository association, IMM-2954 PR state for a session's branch.

### 8.2 Where the code contradicts the brief

D3 says linking a repository "grants them access". Today access means a secret delivered as env at launch (`GITHUB_APP_*` in `docs/issue-flow.md`), and the principle this ADR keeps is that credentials never reach the pod. The two collide in git itself: a `git push` from the pod needs a credential in the pod. Options:

| option | how | cost |
|---|---|---|
| A. Server-side tools only | GitHub API actions are MCP tools served by the API (`huddle_github`); the pod never pushes | agents cannot use ordinary git push; the whole coding flow, including `issue-flow` (`docs/issue-flow.md`), assumes it can |
| B. Short-lived scoped token in the pod | at launch, mint an installation token limited to the project's linked repositories and the permissions it needs (the installation token request takes `repositories` and `permissions`), and deliver it as an env var like a project secret | an installation token lasts **1 hour** (GitHub's rule, **unverified here**), a session runs for days, and the pod's env is fixed at launch, so it goes stale; a leaked token is valid for an hour and for only the linked repositories |
| C. B plus a refresh through the hub | a git credential helper in the pod asks the API through the hub stream for a fresh token on each use, with the pod holding nothing between calls | needs a new hub message and harness change; no existing message carries it (`McpListTools` and `McpCallTool` are the nearest, and are MCP-shaped) |

**Recommend A for tools (PR, issue, check state) now, and C for push, with B as the interim** if C slips: a token minted at launch and at every resume, scoped to the linked repositories. State plainly in the project's UI that git access is a short-lived token in the pod, which is a weaker guarantee than the MCP tools give. This needs the owner's confirmation (open question O5).

## 9. Email and Google

### 9.1 Email (D4): migrate, do not rebuild

The row in `organization_email_backends` keeps its table and its code. The framework gets an `email` integration row whose `config` is a pointer, not a copy: the migration inserts an `organization_integrations` row of kind `email` for every existing backend and the API reads the backend through it, while the table stays the store until the SES and SMTP secret columns can be moved without a window where a backend is half-written. A second sealed copy of the secrets would be worse than none, so **the framework reads the email table and does not duplicate it** in this phase. `OrganizationEmail: Read/Patch` stays as the permission, with the new `OrganizationIntegrations` including it, so existing role bindings keep working. `huddle_mail` stays as it is (name reserved, `HuddleMailServer`), and its project opt-in row stays.

The Gmail kind adds a third value to the `kind` check on `organization_email_backends` and a `mail.Sender` that sends through the Gmail API using a stored connection. D5's "whose" is open: **recommend the org admin designates one connected mailbox as the organization's sender** (a `sender_connection_id` on the backend), so mail does not depend on who started the session, and a revoked connection turns the backend into `needs_reauth` and refuses sends with the existing "backend unavailable" text. A Gmail backend sends as that person, so the From address is theirs, not a template address; the `Reply-To` rule stays. Marked **open question O2** because it makes one person's mailbox the organization's voice.

### 9.2 Google Workspace (D5)

An admin registers a Google OAuth client for the organization (client id and secret, sealed). Each user connects once at `GET /api/v1/me/integrations/google/connect`, consenting to a per-service scope set. Scopes are requested per service (Drive, Docs, Calendar, Gmail), incrementally, so a person who only wants Calendar consents to Calendar. Tools are one built-in server per service switch under `huddle_google`, off by default per project, with the requester rule of section 5.2.

Two facts from outside the repository bear on this and are **unverified here**: Google restricts the Gmail and some Drive scopes (a verification and security assessment for an external app), and a Workspace admin can block third-party OAuth clients. Either could make the Gmail tool and the Gmail backend impossible for some customers, which is why Gmail is last in the Google epic and its stories carry that caveat.

**Coexistence.** Existing per-project Slack or Google MCP servers stay. The built-in servers use reserved names (`huddle_slack`, `huddle_google`, `huddle_github`) added to what `validateMCPServerName` refuses, as `huddle_mail` did; the migration refuses, rather than shadows, a project that already has one.

## 10. Slack (D6, D7)

### 10.1 Identity

A Slack user maps to a Huddle user by email, but only when both are verified: Slack's `email` for the user is read through `users.info` and matched, case-insensitively, against a Huddle user whose email was kept because the sign-in provider verified it (`docs/email.md` "Secrets", `TestUnverifiedEmailIsNotShown`). Where that fails the person gets a link-once flow: the bot replies with a Huddle URL that signs them in and writes a `user_integration_connections` row for Slack (`external_id` is the Slack user id). An unlinked Slack user cannot start work, post to a session, or answer a request, and is told to link.

### 10.2 What a linked Slack user can do, and as whom

Every inbound action runs as the linked Huddle user and must pass the same permission check as the same action from the browser. Calling the existing handlers in-process needs an actor in context (`actorFromContext` in `server/sessionpermissions.go`) but the Casbin check is made earlier, by the router guard (`Access`), so an in-process call **skips authorization unless the Slack handler performs the check itself**. The Slack story builds one function, `AuthorizeAs(ctx, userID, permission, project)`, that wraps the enforcer, and every Slack action passes through it. This is the highest-risk implementation detail in the ADR, and a test must pin that a Slack user without `Requests: Patch` cannot approve a prompt.

| Slack action | what happens | permission |
|---|---|---|
| `/huddle` or an app mention in a channel linked to a project | creates a session in that project, as the linked user, with the message text as the first prompt; replies in the thread | whatever creating a session needs today |
| a reply in that thread | a follow-up message in the same session, as the sender, each author recorded (so the personal-connection rule of 5.2 sees the right requester) | the participant rules in `docs/participants.md` |
| Allow or Deny on a permission request | an interactive message calls the same code as `AnswerPermission`, as the linked user | `PermissionPrompts: Answer`, and the personal-tool rule that only the owner answers a `my_` tool applies unchanged |
| answer to an agent question | the same path as a question answer in `docs/sessions.md` "Agent questions" | the session's participants |
| notifications | posted by the notifier | none (outbound) |

A channel not linked to a project does nothing: the bot says which project to link. Two people in a thread starting different turns follow `requesterSeveral`, which blocks personal tools for that turn, as in the browser.

### 10.3 Notifications (D7)

Channel posts (finished, failed, needs approval) go to the channel the project linked; DMs go to users who opted in (`notify_dm` on their Slack connection, default off), about sessions they started, using the outbox's `actor_user_id`. A needs-approval post names the tool and project, never the input, which may hold what the agent read (O6).

## 11. Owner decisions

D1 to D7 are listed in the status line. The one the code refines is D3: "which grants them access" cannot mean a durable credential in the pod (section 8.2). Nothing else in D1 to D7 is contradicted.

## 12. Open questions

| id | question | recommendation |
|---|---|---|
| O1 | One Slack app per install (the operator registers it, like the GitHub App) or one per organization (each admin creates their own)? | **Per organization.** A per-install Slack app must be distributed to many workspaces and pass Slack's review to be listed; a per-organization app is created in the customer's workspace and needs no review. It costs each admin a manifest paste, and the Framework settings screen offers the manifest |
| O2 | Whose mailbox does the Gmail backend send from? | the admin designates one connected mailbox (section 9.1); revisit if organizations want per-user From |
| O3 | Outbox retention | 7 days delivered, 30 days undelivered (section 6); no measurement behind either number |
| O4 | Retire existing per-project Slack and Google MCP servers? | **Coexist.** Nothing here replaces a server a person registered by URL; reserved names prevent a clash |
| O5 | GitHub credentials in the pod (section 8.2) | A for tools, C for push, B as the interim; owner to confirm that a one-hour scoped token in the pod is acceptable until C exists |
| O6 | Show tool input in Slack approval messages? | No in v1 (section 10.3); an approval from Slack of an input nobody read is the prompt-injection case in section 7.2 |
| O7 | Slack Socket Mode leader election and cross-pod handoff | Advisory lock now (section 4.3); build handoff only when a second replica is planned |
| O8 | Should `ProjectIntegrations: Create` let a Project Manager link any channel or repository the organization integration sees, or only those an admin marked linkable? | Any the integration sees, since linking grants only that project's own agent tools, and the admin chose to install the integration at all; revisit if a workspace has private channels the admin does not want agents posting to |
| O9 | Is tool search active for MCP tools on Anthropic providers? | Confirm from the SDK docs, then enable and rely on it there (section 7A) |

## 13. Order of work and issues

Order: framework, GitHub, email, Slack, Google. Each child epic's stories are sized in Fibonacci points; sizes are estimates, not measurements.

| epic | story | pts |
|---|---|---|
| **A. Framework** | migration: `organization_integrations`, `project_integration_links`, audit kind; `Integration` interface and registry | 5 |
| | org routes, secret sealing, `integrationAAD`, tests including write-only and keep-on-omit | 5 |
| | `OrganizationIntegrations` and `ProjectIntegrations` resources, `docs/roles.md` and `roles/roles.go` together | 3 |
| | shared Public route, body bound, replay table, signature helper, and the Cloudflare measurement | 5 |
| | `integration_outbox`, worker with `SKIP LOCKED`, insertion points, sweeper | 8 |
| | organization settings screen and project integrations tab | 5 |
| | built-in MCP server dispatch generalizing `huddleMailList` and `huddleMailCall`, with reserved names | 5 |
| **B. GitHub** | operator App settings; IMM-2980 settings screen | 3 |
| | IMM-2981 the App, install flow, installation verification | 5 |
| | IMM-2982 webhook endpoint with signature check | 3 |
| | IMM-2983 associate project with repositories | 5 |
| | IMM-2954 PR number and state for a session's branch | 3 |
| | `huddle_github` tools (PR, issue, check state), approvals | 5 |
| | scoped installation token at launch (interim B), then hub credential helper (C) | 8 |
| **C. Email** | `email` integration reads the existing table, permissions folded | 3 |
| | Gmail backend kind and sender (after Google connection) | 5 |
| **D. Slack** | Slack settings, manifest, bot token, test | 3 |
| | Socket Mode client, advisory lock, envelope checks | 5 |
| | user linking and verified-email match, `AuthorizeAs` | 5 |
| | notifier: channel posts and opt-in DMs | 5 |
| | start work and thread replies | 8 |
| | interactive permission and question answers | 5 |
| | `huddle_slack` post tool with approval and channel allow-list | 3 |
| **E. Google** | OAuth client settings and the per-user connection store (decide the `mcpauth` reuse first, section 5.2) | 8 |
| | connect and revoke routes, account page section | 5 |
| | Drive and Docs tools | 5 |
| | Calendar tools | 3 |
| | Gmail tools, behind its own project switch | 5 |

Total is about 130 points across five epics. The Framework is 36 of them and everything else depends on it, so it is the first thing to cut into stories and the one to review hardest, because every later epic inherits its security properties.

## 14. Not decided here

No plugin protocol (D1); no second replica, leader election or cross-pod request handoff; no Slack read tools, Drive sharing, outside calendar invitations or GitHub merge tool; no secret rotation (`HUDDLE_CREDENTIALS_KEY` stays one key, and each new sealed column adds to what a rotation must re-seal).
