# Project MCP servers (IMM-2680)

A project can register remote MCP servers, and its agent sessions can use their tools. This page is the user and operator guide. The registry is IMM-2673, the OAuth client is IMM-2674 ([mcp-oauth.md](mcp-oauth.md)), the server-side client and the proxy are IMM-2675 and the session notices and permissions are IMM-2678 ([sessions.md](sessions.md)). The harness side is in [harness-contract.md](harness-contract.md).

## What it is

Each project has a list of remote MCP servers, by name, in project settings under the MCP servers tab. Each session's agent sees the enabled ones as tools named `mcp__<server>__<tool>`.

The agent pod never holds a token or a server's address. The harness asks the API for a server's tools and calls them through the API's proxy, which holds the credential and makes the remote call. A session that runs for days therefore never sees an expired token, and the pod needs no egress to the server.

## Who can do what

Every member can see the list and whether each server is connected. A Project Manager (and any role that inherits one) adds, connects, edits and removes servers. The exact grants are in [roles.md](roles.md).

A connection is shared by the whole project. Every member's sessions act as the person who connected the server, so connecting is a manager's decision.

## Tiers (schema, IMM-2741)

A server definition has a tier. The table is still `project_mcp_servers`, kept by name to avoid churn, and a row sits at exactly one tier:

| tier | which column is set | who can use it |
|---|---|---|
| project | `project_id` (every row that existed before tiers) | the project |
| organization | `organization_id` | every project of the organization |
| install | none of the three | every project |
| personal | `owner_user_id` | the owner's own sessions |

A table check refuses a row with more than one of the three set. Deleting the project, organization or user deletes their servers, and their connection with them.

The project, organization and install tiers have registry and sign-in routes (*Organization and install servers* below, IMM-2742) and are launched and proxied (IMM-2743, below); the personal tier's routes are under *Personal servers* below, and its launch rules are under *Personal servers in a session* (IMM-2747).

**Launch and proxy resolution (IMM-2743).** A session's launch config (`HUDDLE_MCP_SERVERS`) lists the names of the effective list's servers that are on, and every proxied call resolves its server by name from that same list (`MCPStore.effectiveMCPServers`, over `ListEffectiveProjectMCPServers`). The project's own launch list reads the project, organization and install tiers; the session's starter's personal servers are added to it by the launch rules (*Personal servers in a session*). So a session can reach only a server its project inherits: another organization's server, a personal server and a server shadowed by a nearer tier are not found, and a server an override or its own flag turns off is found but not enabled, so the call is refused with `not available to this session`, whatever the launch config says. The status a call records (`needs_auth`, `error`) is written only for a project-tier server: an organization or install server is one row shared by many projects, so one project's failing call must not stamp what every other project sees, and `MCPStore.SetMCPServerStatus` skips it (as it does a personal server). Per-project `error` status for inherited servers is not planned; a reader sees a live failure as the call's own error. A `header` server's secret is a project secret, so only a project-tier server can read one; an organization or install `header` server reads its own sealed credential (IMM-2744, `MCPTierHeaderSecrets`), and one without a stored value answers credential missing rather than reading the session's project's secret of that name. A personal server cannot use `header` at all: the personal routes refuse it with a 422 (a user has no secret store), so there is no such row.

**Names are unique per tier.** The same name can exist at two tiers. Where a project sees both, the nearest tier wins: a project's server shadows its organization's, which shadows the install's, by name, because the agent sees tools as `mcp__<name>__<tool>` and a name must mean one server. `ListEffectiveProjectMCPServers` returns that one list, with each row's tier. Personal servers are never inherited.

**Reserved names.** `huddle` is reserved at every tier, and so are `huddle_goal` and the built-in servers `huddle_mail`, `huddle_github`, `huddle_slack` and `huddle_google`: the create routes refuse them with 422 and, since migration 000104 (IMM-3006), so does the `project_mcp_servers` name check. A personal server's name starts with `my_` (so its tools are `mcp__my_<name>__`), which leaves 17 characters for the rest, and the table requires the prefix. No other tier may take a `my_` name: `validateMCPServerName` enforces both halves, and the personal and project create routes call it (IMM-2746), so a new project server named `my_x` is refused with a 422. The organization and install routes (IMM-2742) call it too. Only a create is checked: nothing re-validates the name of a row that exists (patch, connect and launch read it as stored), so a project server named `my_x` made before the reservation keeps working.

**A `my_` name that both a shared server and a personal server hold (IMM-2743).** A project, organization or install server made before the reservation may already be named `my_x`, and the same user may then add a personal `my_x`; both would be `mcp__my_x__`. The rule, implemented in `personalShadow` and used by the one effective list: **the personal server wins and the shared server of that name is not listed** for that user's session, so a call by that name never goes to a shared connection the user did not choose. A pre-existing project `my_x` is therefore shadowed by a personal `my_x` in a session that has the owner's personal servers (IMM-2747); a lookup with no owner (the project's own list) still sees the shared one. A shared `my_` server with no personal twin is listed as before. The read-only check for existing `my_*` names on dev and prod has not been run, so how many such rows exist is unknown.

**Project overrides.** `project_mcp_overrides (project_id, server_id, enabled)` lets a project switch off an organization or install server it inherits (the server's own `enabled` and the override must both allow it, so an override can only turn a server off). There is no row for a server a project has not touched. The table refuses a server the project does not inherit: a project's own server (it has its own flag), another organization's, or a personal one. A shadowed server is not listed, so its override does nothing, and a project's own disabled server still shadows an inherited server of the same name.

**One connection per server, at every tier.** `project_mcp_oauth` is keyed by `server_id` and does not change. Everyone who can use an install, organization or project server acts through the one connection; a personal server's one connection is its owner's. Nothing is keyed by user.

## Organization and install servers (IMM-2742)

An Organization Admin (and so an Owner) registers servers for the whole organization under `/orgs/{orgID}/mcp-servers`, and the global Admin registers them for the whole installation under `/admin/mcp-servers`. The install tier is behind the admin routes because every `/orgs/{orgID}` route answers 404 for the install organization's id. Both have list, create, get, patch and delete, with `connect`, `disconnect`, `oauth-client` and `oauth/complete` beside them, the project's routes over another realm. The permissions are `OrganizationMCPServers` and `InstallMCPServers` ([roles.md](roles.md)); a Project Manager holds neither, so a project cannot widen its own reach.

Every project member reads the effective list on the project's own list (`GET /projects/{projectID}/mcp-servers`): its own servers and the inherited ones, one per name with the nearest tier winning, each with `tier`, and `override_enabled` and `effective_enabled` for the project's choice. An inherited server cannot be changed through the project's routes (404). A server never moves between tiers: no route changes a tier, and the overrides trigger (IMM-2741) only checks inheritance on its own writes.

**Turning an inherited server off for one project (IMM-2745).** The project's list shows each inherited server with its tier (Organization or Install) and, to a Project Manager, a "Use in this project" switch. Off stores the project's override with `PUT /projects/{projectID}/mcp-servers/{serverID}/override` (`{"enabled": false}`); on clears it with `DELETE` on the same path (a `PUT` with `enabled: true` is the same as the `DELETE`), so no row ever records a no-op. Both need `ProjectMCPServers: Patch`, answer with the server as the project's list shows it, and are 404 for anything the project does not inherit: its own server, a server shadowed by a nearer tier, another organization's, a personal server. The audit event is kind `mcp_server` with action `disable` or `enable` and the server's name as subject; clearing an override that was not set changes and audits nothing. A server disabled at its own tier cannot be switched on from a project (the override only turns a server off). A running session keeps the servers it started with.

What differs from a project's server:

- A name may not start with `my_`.
- **A header server has its own sealed credential (IMM-2744).** A project's header server names one of the project's secrets; an organization or install server has no project to look in, so it takes `header_name` and a write-only `header_value` on its own routes instead (it names no `header_secret_name`). The value is sealed with the credentials key (secretbox, bound to the server's id) in `mcp_server_header_secrets`, and the server answers 503 to a write that carries one when it has no key. No route, log line or audit row returns it: the server shows `header_value_set` only. Only the MCP proxy opens it, on each call, and never into a session pod. It is written by the tier's own permission, `Create` to register a header server and `Patch` to set or rotate its value (an Organization Admin, or the global Admin at the install tier), and it goes with the server, when a patch moves the server off `header`, and when a patch changes its url: a re-point of a header server must carry a new `header_value`, because a credential is never sent to an address it was not set for. The header is sent to every project and user the tier reaches, so register only a url you trust with it. The personal tier still refuses header auth (plan 4f gives it its own store).
- The audit event (kind `mcp_server`) goes to the organization's audit, or the instance's for the install tier.
- Removing or re-pointing a server drops the always-allow rules for its tools in every project that used it, except a project that has a nearer server of the same name. Registering a server that shadows a farther one (an organization server over the install's, or a project's over an inherited one) drops the affected projects' rules for that name as well, so rules stored for the old server never run the new one's tools unasked.

### Whose account a shared connection acts as

One connection serves everyone the tier reaches. At the organization tier every member of the organization acts as the person who connected it, in every project. At the install tier every user of this installation acts through that account, and the connect dialog is to name the account being connected. The organization screen is the MCP servers tab of the organization page (`/orgs/{org}/mcp-servers`, Organization Admin and Owner) and the install screen is the MCP Servers section of Settings (`/settings/mcp-servers`, the global Admin; was the Admin page's tab at `/admin`); both are the project tab's list over another registry (IMM-2745), so their connect dialogs carry the extended warning below, and the routes' descriptions carry the same words. Huddle cannot see which account a person signs in with on the MCP host, so the install dialog names the host and tells the person to use a service account; it cannot name the account itself. **Accepted risk (owner decision, 2026-11-24):** an install OAuth server is connected by the Admin, so every user's sessions act through the Admin's account on that host, with their data and their audit trail. Connect a dedicated service account, never a personal one, and use the install tier for shared-data servers only (a team wiki, a documentation host). Personal-data servers belong in the personal tier. The same applies to the connecting Organization Admin at organization tier. Write access stays off by default at every tier.

## Personal servers (IMM-2746)

A server a user adds in their own account settings connects the user's own account (plan item 4f of [personal-organization.md](personal-organization.md)). Its tools are `mcp__my_<name>__<tool>`.

| route (under `/api/v1/me/mcp-servers`) | does |
|---|---|
| `GET`, `POST` | list the caller's servers, add one |
| `GET`, `PATCH`, `DELETE` `/{serverID}` | read, change, remove one |
| `POST /{serverID}/connect`, `/disconnect`, `/oauth/complete`; `PATCH /{serverID}/oauth-client` | the OAuth routes of [mcp-oauth.md](mcp-oauth.md), for the caller's server |

- **Owner only.** The routes need a signed-in user and nothing else: no project permission, no role. Every read and write is keyed by the caller's own subject, taken from the session and never from the request, so another user's server, an Admin's included, is a 404 exactly like one that does not exist. An Admin therefore cannot read, edit or connect another user's server, or see its tokens (no route returns a token at any tier). A project token is refused (403): a token is not a person.
- **Name.** `my_` then lower-case letters, digits and single underscores, at most 20 characters in all (17 after `my_`), unique per user. The name and the tier never change after the server is added, and no personal write sets `project_id`, `organization_id` or `owner_user_id` (the overrides trigger does not re-check inheritance when those move).
- **Sign-in.** `oauth` or `none`. A header server sends a project secret and a user has none, so `header` is refused (422). The refusal of a url that carries a credential says so without pointing at a header secret, and a host that cannot be resolved and one that resolves to a non-public address get the same answer ("the address is not reachable as a public address"), so a user cannot probe the API pod's resolver and network.
- **Limit.** At most 10 servers per user (409 over it). The count is taken under a lock on the user's row, so two adds at once cannot pass it.
- **Address check.** Any signed-in user can now make the API pod connect to a url of their choosing, so the project rules apply unchanged: `https`, a public host, every resolved address public, no credential in the url, checked on add and on a new url, and again by the transport on every request (`CheckMCPAddr`, `LookupMCPHost`).
- **Web sign-in.** The callback is the project flow's `GET /api/v1/mcp/oauth/callback`. The pending record carries `tier=personal`, and a personal sign-in ends at `/account?mcp_server=<name>&mcp_result=connected` (or `mcp_result=error` with `mcp_error`), the account page below (`personalSettingsURL`).
- **Approval (IMM-2748).** Only the session's owner (the person who started it) may answer a permission prompt for a `mcp__my_<name>__` tool, allow or deny; a participant, a Project Manager and a project token get 403, and the request stays pending. An allow for one carries no suggestion ids to the harness, so no rule for the rest of the session applies either. The server checks it in the answer route and in the Always allow route, from the live prompt's tool name, so the UI is not the guard. A child session takes its parent's starter, and a request held by a child agent in the same session is found in the tree, so a child's prompts go to the owner as a root's do. No always-allow rule is stored for a personal tool: `validateMCPToolRule` refuses any server named `my_*`, so no option is offered and the route answers 422, and a `my_` rule stored before this change is not sent to a harness (`effectiveRulesWire`). A grandfathered shared server named `my_x` is treated the same way (it fails closed). Auto mode never allows an MCP tool, as before.
- **Not here.** The `allow_personal_mcp` switches are *The allow_personal_mcp switches* below. The launch rules and the session notice are *Personal servers in a session* below. No audit row is written (the audit log is per project) and there are no always-allow rules to drop.

## Adding a server

A Project Manager fills in the "Add a server" form:

- **Server name.** It prefixes the tool names. It is 1 to 20 characters: lower-case letters, digits and single underscores, starting with a letter and not ending in an underscore. `huddle`, `huddle_goal` and the built-in names `huddle_mail`, `huddle_github`, `huddle_slack` and `huddle_google` are reserved (`huddle_mail` is the built-in Huddle Mail server, [email.md](email.md#huddle-mail-the-send_email-tool-imm-2754)). The name cannot be changed later.
- **Server address.** The url must be `https`, with no user name, password, query or fragment, and at most 2048 bytes. The host must be a public host name or a public IP address, and every address it resolves to must be public. Loopback, private, link-local, shared, multicast, reserved and cluster addresses are refused (422). Any port is allowed. Put a credential in a header secret, never in the url.
- **Sign-in.** One of three kinds:
  - **OAuth**: the server is connected with a sign-in (see below). A new OAuth server starts as `needs_auth`.
  - **A secret in a request header**: the value of a project secret is sent as a named header on every call. The secret must exist first (422 otherwise), and the header name must be a valid HTTP header name that is not one the request framing or MCP protocol uses. The value is never shown.
  - **None**: no credential. The server starts `connected`.
- **Transport.** Streamable HTTP or SSE.

A new server is enabled. A disabled server is not listed to new launches, and its tools are not offered.

### The shared-connection warning

Connecting an OAuth server shows this before the sign-in starts: every member's sessions in the project will act as you on that host. At organization tier it says every member of the organization will, in every project, and at install tier every user of this installation will act as the account the person signs in with on the host, in every organization and project, and to connect a dedicated service account (see *Whose account a shared connection acts as*: the dialog names the host, not the account, which Huddle cannot see). The sign-in of an organization server returns to `/orgs/<organization id>?tab=mcp...`, which the Details tab forwards to the MCP servers tab with the outcome; an install server's returns to `/admin?tab=mcp...`, which redirects to `/settings/mcp-servers` with the outcome. Write access is off by default. Tick "Allow changes (write access)" only if the agent should be able to change things on the server. Without it, the sign-in asks only for the scopes whose names do not contain `write`.

## Connecting with OAuth

1. **Connect** (or **Reconnect** when a sign-in already exists) opens the warning dialog. Connect is `ProjectMCPServers: Patch`.
2. The API finds the server's authorization server from the server's own 401 challenge and its metadata, and registers a client if the server supports dynamic registration. It then returns the authorization address, and the browser goes there. The sign-in must finish within ten minutes, once.
3. The server sends the browser back to `/api/v1/mcp/oauth/callback`, which redirects to the project's MCP tab with the result. Only the user who started the sign-in can finish it. A success shows the server as Connected. An error shows a fixed message for `denied`, `expired`, `user`, `server`, `exchange` or `failed`.
4. **Reconnect** starts the same sign-in again. The registered client is reused, and the old tokens stay until the new sign-in completes.
5. **Disconnect** (`ProjectMCPServers: Delete`) revokes the tokens at the authorization server, on a best-effort basis, and drops them. The registered client is kept, so Connect works again. The server becomes `needs_auth` with the text "Not connected: sign in to connect this server." Disconnect does not remove the server's always-allow rules.

### The manual client fallback

Some servers have no dynamic client registration. Connect then answers 409 with `needs_manual_client`, and the page opens "OAuth client for <name>". Enter the client id (and a client secret, if the server issued one). The secret is write-only and is never shown again. Saving replaces any earlier client and drops its tokens, which were issued to it (`ProjectMCPServers: Patch`). Then press Connect again.

### Paste-back sign-in (a provider that refuses Huddle's callback)

Some providers only accept redirect addresses they have allow-listed, and answer Huddle's own callback with `invalid_redirect_uri` (Monarch does). Many of them accept a loopback redirect, the native-app pattern of RFC 8252. The server's setting `oauth_callback` chooses: `web` (the default) is Huddle's callback above; `loopback` registers and authorizes with the fixed address `http://127.0.0.1:33418/callback` instead. Tick "Sign in by pasting the address back" in the Connect dialog, or set `oauth_callback` when adding or editing the server (`ProjectMCPServers: Patch`). Changing it signs the server out and drops its registered client, because the client was registered for the other address; press Connect again.

With `loopback`, Connect does not send the browser away. The tab shows "Open the sign-in page" and a box:

1. Open the sign-in page and sign in. Then your browser shows a page that cannot be reached: nothing listens on `127.0.0.1:33418`. That is expected.
2. Copy that page's address (it begins `http://127.0.0.1:33418/callback?code=...&state=...`) and paste it into the box. On a phone the address of the failed page is copyable. Pasting just the part from `?` on works too.
3. Press Finish. Huddle checks the address (host `127.0.0.1` or `localhost`, port 33418, path `/callback`; anything else is refused before it is looked at), then that the state belongs to a sign-in of this server that you started, under ten minutes old and not already used, and exchanges the code. A reload loses the Open link but not the sign-in: the row's "Paste address" button brings the box back while the ten minutes last.

The pasted address holds a single-use authorization code. It is sent once, never logged and never shown again; the box is emptied whatever the answer. If the provider's own error is in the address (`error` and `error_description`), that text is shown. The route is `POST /api/v1/projects/{projectID}/mcp-servers/{serverID}/oauth/complete` ([mcp-oauth.md](mcp-oauth.md#paste-back-sign-in-loopback-redirect)).

### Allow changes (write access)

Off, the sign-in asks only for scopes that do not contain `write`. On, it asks for every scope the server offers, write scopes included. The choice applies to that sign-in. Changing it means connecting again.

## Permissions

- **MCP tools always ask.** Every MCP tool call waits for a person's answer in every permission mode, including Auto and Auto-accept edits. The mode cannot allow an `mcp__*` call. Ask mode asks as it does for any tool.
- **Always allow stores a rule for one tool.** The prompt offers `mcp__<server>__<tool>` for that exact tool. A rule is for the project: it applies to every session of the project until someone deletes it. There is no wildcard and no whole-server rule. A Contributor adds a rule. A Project Manager deletes one (`PermissionRules: Delete`).
- **A rule is dropped with its server.** Deleting the server, or changing its url or auth kind, deletes that server's rules in the same transaction. The name can be taken again by a different server, so the rules must not outlive it. Disabling a server or disconnecting it keeps the rules.

Sessions and the rule format are described in [sessions.md](sessions.md).

### Choosing a server's tools (IMM-2870)

By default a session loads every tool of every enabled server. On a provider that cannot defer tool definitions (every provider but Anthropic runs without tool search, IMM-2788) those definitions are part of the fixed starting context, and a server with dozens of tools can fill a small local model's window before any work starts. A Project Manager can therefore choose, per server, which tools the project's sessions load.

- **Where.** The server's row on the project's MCP servers tab has a Tools button (to a member it only shows the selection; managing needs `ProjectMCPServers: Patch`). It lists the tools the server offers now with a checkbox each, and an All tools option. All tools is the default and is today's behaviour: a tool the server adds later is offered. Choosing tools stores exactly those names, so a tool the server adds later is **not** offered until someone selects it.
- **Which servers.** The project's own and the ones it inherits from its organization or the install (the choice is the project's, stored per project and server, so another project sees all tools). Personal servers have no selection.
- **Routes.** `GET /api/v1/projects/{projectID}/mcp-servers/{serverID}/tools` (`ProjectMCPServers: Read`) answers `{all, selected, tools, tools_error}`: `tools` is what the server lists now (name and a short description), `tools_error` says in fixed words why it could not be listed (not connected, off, unreachable, timed out) and the selection is returned anyway. `PUT` (`Patch`) takes `{all: true}` (clears the choice) or `{all: false, tools: [...]}` (1 to 500 names of at most 128 bytes, no control characters, repeats dropped, 422 otherwise); a name the server does not currently list is kept. A save writes an audit event (kind `mcp_server`, action `set`; `delete` when All tools clears a stored choice; subject `<server> tools`). Deleting the server or the project removes the choice.
- **What it does.** Sessions launched from now on register only the selected tools (`HUDDLE_MCP_TOOLS`, [harness-contract.md](harness-contract.md)), so the model never sees the others. The API also enforces it at once, in a running session too: `tools/list` answers only the selected tools and a call to any other is refused with nothing dialled. A call the harness would deny anyway is denied like an unknown `mcp__*` name.
- **With the permission rules.** The selection only narrows. An always-allow rule for an unselected tool (IMM-2678) stays stored and does nothing; the tools that remain still ask as before, and a rule for one of them still applies.

## Statuses

The registry status is one of `connected`, `needs_auth` or `error`. The page shows them as Connected, Needs sign-in and Error. `status_detail` says why, with one of a fixed set of texts.

| Status | Detail | Meaning | What to do |
|---|---|---|---|
| `connected` | none | The server is ready. A call that works clears an `error`. | Nothing |
| `needs_auth` | `not_connected` | An OAuth server whose sign-in was disconnected. A new OAuth server, or one moved to a new url or auth kind, is `needs_auth` with no detail. | Connect |
| `needs_auth` | `refresh_failed` | The sign-in could not be renewed (the token was revoked, or expired without a refresh). The session notice is `mcp_refresh_failed`. The page shows Reconnect. | Reconnect |
| `error` | `unreachable` | The server could not be reached, or its address is refused. The session notice is `mcp_unreachable`. | Check the address and the server |
| `error` | `rejected` | A server without OAuth refused its credential. | Check the header secret and the server |
| `error` | `secret_missing` | The header's project secret does not exist. | Set the secret |
| `error` | `secret_invalid` | The secret's value is not a valid header value. | Fix the secret |

`needs_auth` with `refresh_failed` is shown as Needs sign-in with the text "The sign-in expired and could not be renewed: reconnect." A server that is `needs_auth` for either reason raises one notice per server per run (`mcp_needs_auth` and `mcp_refresh_failed` share a slot), so a session does not repeat it on every call.

The session read adds two values for a server a session uses: `unavailable` when the project has since disabled or removed it, and `unknown` when the registry cannot be read.

### "Busy, try again" (503)

A 503 with "the MCP server is busy; try again" (connect, disconnect, the manual client) or "the MCP server's sign-in is busy; try again" (edit or delete) means another operation holds that server's lock. A token refresh or a sign-in finishing is the usual holder. The wait is bounded; when it runs out the request gives up and changes nothing. Retry in a moment. The bound and the lock's behaviour are in [mcp-oauth.md](mcp-oauth.md#locking-and-the-network).

This is not the same as the in-session message "too many MCP requests are in flight": a session runs at most eight MCP calls at once. A call over that cap is answered to the model as a tool error, not a 503.

## Unattended sessions

An unattended session gets no MCP servers. Its launch lists none, its agent has no MCP tools, and it sees none in the session read. This is fixed for the session's life, like the rest of unattended mode ([sessions.md](sessions.md)).

## Operator notes

- **Deploy order.** Deploy the API before the harness image. The harness asks the API for a server's tools, so a harness that uses the proxy needs an API that answers.
- **`HUDDLE_MCP_OAUTH_CALLBACK_URL`.** The public callback address, for example `https://huddle-dev.immutablesoftware.dev/api/v1/mcp/oauth/callback`. It is set in `charts/huddle/templates/api.yaml` and `charts/huddle/templates/api.yaml`. When it is empty, connecting is off, and Connect answers 503 "connecting MCP servers is not configured on this deployment".
- **Ingress.** The `/api` prefix routes the callback to the API (`charts/huddle/templates/ingress.yaml`). No change is needed there.
- **Cloudflare Access.** No separate Access rule is needed for the callback: both hosts' Access applications are a Bypass-everyone policy (IMM-2936), so the callback reaches the API with the browser's Huddle session. The callback itself checks that session, the single-use state and `ProjectMCPServers: Patch`.
- **Locks and the connection pool.** Connect, disconnect, the client, edits, refreshes and sign-ins each take the server's lock. [mcp-oauth.md](mcp-oauth.md#locking-and-the-network) describes the advisory lock, the pool limits and the 30 second wait.

## Worked example: Monarch

Monarch's MCP server is at `https://api.monarch.com/mcp`. The facts about it (a 401 with a `resource_metadata` challenge, dynamic client registration, PKCE S256, token auth `none`, and the scopes `mcp:read` and `mcp:write`) are recorded in epic IMM-2672 from a probe on 2026-11-23. They were not re-probed for this guide. The scope default is verified in code: `mcpDefaultScope` skips any scope whose name contains `write`.

1. A Project Manager opens the project's MCP servers tab and chooses Add a server.
2. Address `https://api.monarch.com/mcp`. Name `monarch`. Sign-in OAuth. Transport: Streamable HTTP (the probe did not record the transport; confirm it).
3. The server appears as Needs sign-in. Press Connect. The dialog shows the shared-connection warning. Leave "Allow changes (write access)" off, so the sign-in asks for `mcp:read` only.
4. Sign in at Monarch. The browser returns to the project, and the server shows Connected.
5. A new session lists `monarch`. Each Monarch tool is `mcp__monarch__<tool>`. Each call asks for permission. "Always allow" on one tool stores a rule for that tool only.
6. Revoke the token in Monarch. The next call that needs it fails, the server becomes Needs sign-in with `refresh_failed`, and the page shows Reconnect. Reconnect starts the sign-in again.

Every member's sessions in the project can read the finances of the person who connected Monarch. That is why the warning is shown and write access is off by default.

Monarch refuses Huddle's web callback (`invalid_redirect_uri`, IMM-2680) but accepts loopback redirect addresses (DCR with `http://127.0.0.1:33418/callback` returned a client, checked by the owner on 2026-11-24, not by this change), so tick "Sign in by pasting the address back" in step 3 and finish the sign-in by pasting as described above.

The owner's live check (sign-in, a list and a call from a session, and Reconnect after revoking) has not been run. It is the open item on IMM-2680.

### The account page (IMM-2750)

`/account` (menu entry Account, for any signed-in user) is plan item 4h. Its Connections section lists the caller's personal servers from `GET /api/v1/me/mcp-servers` and offers Add (name starting `my_`, address, OAuth or none, Streamable HTTP or SSE; a `header` server is not offered), Connect (or Reconnect once connected, with the write-access and paste-back choices and the manual client form), Disconnect, the enabled switch and Delete, each through the personal routes above. Connect says that sessions the user starts act as them on that host and nobody else can use the connection. The server's own error text is shown as text, as on the project tab, and the sign-in outcome the callback puts in the address is shown once and then dropped from it. Servers of the organization, project and install tiers are managed in their own realm's settings, not here. Targets are 44px and the layout is one column, so it fits a 390px phone (the visual is not verified in a browser).

**`account` is a reserved slug.** `/account` is a top-level UI route, so `account` is in `reservedSlugs` (`server/reserved_slugs.go`) and a new organization or project cannot take it; `TestReservedSlugsCoverTheTopLevelPaths` fails for any top-level route that is not reserved. Reserved slugs apply at creation only, so a row made earlier with the slug `account` would be shadowed by the page: `WarnReservedSlugs` logs each one at the next startup (`slug is reserved for a path of the app`), and the fix is to recreate it under another slug. The read-only check of dev and prod for such a row was not run when this shipped; read the API's startup log for that warning after the deploy.

## Personal servers in a session (IMM-2747, IMM-2782)

Plan item 4g1 of [personal-organization.md](personal-organization.md). A personal server is the owner's own account, and a tool's result is stored as a session event that every participant and every member of the project can read. One rule keeps the account the owner's: **a call to a personal server (`my_*`) goes through only if the person who asked for the current turn owns that connection.** Who else is in the session does not matter, and nothing is attached or detached when someone joins or leaves. The rule is checked on every call (`sessionRun.mcpCheck`, `server/mcprequester.go`), so it holds for a harness that never learns the list changed.

A launch lists the starter's personal servers under these rules (`SessionAPI.personalMCPNames`, in `server/personalmcplaunch.go`):

| rule | what happens |
|---|---|
| Whose | The session's **starter** (`created_by`) is the owner. Only the starter's enabled personal servers are listed, by their stored name, `my_<name>`, so the tools are `mcp__my_<name>__<tool>`. A session a project token started has no owner and gets none. |
| Switches | The `allow_personal_mcp` switches of the organization and the project must both allow them (*The allow_personal_mcp switches* below). |
| Unattended | An unattended session gets no MCP server and no notice about one. |
| Children | A sub-agent takes its parent's starter and unattended flag, so it inherits the starter's servers and never has more than its parent. It gets its own notices. |
| Notice | Each personal server a launch lists leaves a `personal_mcp_attached` notice in the session's stream, which every participant reads: `this session uses <name>'s <server>` (the owner's name, else their email, and the server's stored name, `my_` included). |

The servers stay in the session's list however many people are in it, and a relaunch by someone else's message lists them too. What changes from call to call is the requester:

| turn | the requester |
|---|---|
| Started by a person's message | That person. The steps the agent takes within the turn have the same requester. |
| A message sent while the turn runs, that the agent then reads | The turn has both authors from then on. A message the agent has not read yet, or that still waits to be sent, is not part of the turn. |
| Messages from several people in one turn | Refused, unless every author is the owner. |
| A message from a project token | The person who created the token (`project_tokens.created_by`). A token made by a token, one that is gone and one that cannot be read have nobody. |
| A turn the harness began by itself (a background sub-agent finished) | Nobody: no message started it, so no person asked. |
| A child session | The requester of the parent's turn that dispatched it, fixed when the child launched. The child's own message does not change it. A child launched again from its row has nobody, because the requester is not stored. |
| An unattended or scheduled run | There is no MCP server in an unattended run, so there is no call to check. |

A call is let through only when the requester is the person who owns the server. Otherwise it is refused as `not configured` with words the agent can relay, for example `the MCP server "my_gmail" belongs to Alice, who did not ask for this turn. Ask Alice to send this request.` or, with nobody or several people as the requester, `... and it cannot be used now: several people asked for this turn. Ask Alice to send this request.` Project, organization and install servers are never checked this way. The turn is read when the request arrives, not when it is served, so a message taken in meanwhile does not change a request already made. A `tools/list` is never refused for the requester: it names tools only, and the harness keeps the answer for the life of its server, so refusing it in one person's turn would leave the owner's later turns without the tools. Participants can read the results of your personal-server calls in the session's history. A call already in flight when a message arrives finishes; accepted for two trusted users. The old rules (the participant count at launch, the per-session opt-in `PUT .../personal-mcp`, the `personal_mcp_detached` and `personal_mcp_refused` notices and the join recompute of IMM-2777 and IMM-2778) are gone: nothing reads `session_personal_mcp` any more, and its table is left in the schema.

The proxy resolves a personal server for the owner the run's launch decided on (the starter when that launch attached their servers, nobody when it withheld them; an automatic resume with no sender still has the starter), never by who sent the launching message or who is calling now: a participant, a project manager and another user's run find nothing by that name, and a connection is cached by the server row's id, so two users' `my_x` never share one. A personal server's **status** is not written by a failing call (`MCPStore.SetMCPServerStatus` skips the tier); the session read shows the registry's status as it is.

## The allow_personal_mcp switches (IMM-2749)

Plan item 4g3 of [personal-organization.md](personal-organization.md). A personal server is a person's own account, so an agent that reads a project file can post it through the owner's Gmail. The organization and the project each have an `allow_personal_mcp` switch, and a launch attaches personal servers only when **both** allow: the narrower wins. The server enforces it where the launch is made (`SessionAPI.personalMCPAllowed`, called from `personalMCPNames`, so a child and the session read go through it too); the toggles are only a way to set it.

| | team organization and its projects | personal organization and its projects |
|---|---|---|
| default (no choice stored) | off | on |

- **Storage.** Two side tables, `organization_mcp_settings` and `project_mcp_settings` (migration 000053), keyed by the organization or the project, holding the choice and who made it. **No row is the default of the organization's kind**, so a personal organization needs no backfill. Side tables rather than columns, as `organization_settings` (IMM-2730) and `install_settings` do (the organization's switch is not folded into `organization_settings`: that table's row requires a `provider_organization_id` and its provider and model checks, and its `SetOrganizationDefault` upsert would have to learn to leave a switch alone, which costs more than a second two-column table): every organizations and projects query returns the full column list, so a column would change the row type of each of them. Deleting the organization or project deletes its row.
- **Routes.** `GET` and `PUT /api/v1/orgs/{org}/personal-mcp` (Organizations: Read, Patch: an Organization Admin or Owner) and `GET` and `PUT /api/v1/projects/{project}/personal-mcp` (Projects: Read, Patch). `PUT` takes `{"allow_personal_mcp": bool}`. A project token cannot set either, whatever it holds, because the switch decides whether people's accounts reach project data. The project's answer also carries the organization's switch and `effective`. The install organization has no switch (404).
- **UI.** A checkbox on the organization's Details tab, and under the project's MCP servers tab (for those who may patch the project).
- **A launch.** A switch that is off leaves the personal servers out **without a notice**: it is policy, not a surprise, and a team project would otherwise carry one on every launch. A switch that cannot be read leaves them out too. The project's own enabled servers are unaffected. Setting a switch recomputes the MCP servers of every affected running session (IMM-2774), so turning one off takes the owner's personal servers out of running sessions at once.
- **Write scope.** A server's `allow_write` does not change the default: an on switch with write access is the case the owner should choose deliberately.
- **Not audited.** Changes are logged with the actor and stored with `updated_by`, but no audit row is written: the organization audit kinds are a closed set and adding one is a separate change.
