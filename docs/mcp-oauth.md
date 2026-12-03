# MCP OAuth (IMM-2674)

How a project's MCP server is signed in to. The registry (IMM-2673) says which servers exist; this says how an `oauth` one gets and keeps a token. The generic client is `mcpauth/` (no vendor code); the routes, the sealed store and the credentials are `server/mcpoauth.go`.

## Routes (all under `/api/v1`)

| route | permission |
|---|---|
| `POST /projects/{projectID}/mcp-servers/{serverID}/connect` | `ProjectMCPServers: Patch` |
| `GET /mcp/oauth/callback` | a session (the user who started the sign-in) |
| `POST /projects/{projectID}/mcp-servers/{serverID}/disconnect` | `ProjectMCPServers: Delete` |
| `PATCH /projects/{projectID}/mcp-servers/{serverID}/oauth-client` | `ProjectMCPServers: Patch` |
| `POST /projects/{projectID}/mcp-servers/{serverID}/oauth/complete` | `ProjectMCPServers: Patch` |

The organization and install tiers (IMM-2742) have the same four per-server routes over their own realm, and share the one callback:

| route | permission |
|---|---|
| `POST /orgs/{orgID}/mcp-servers/{serverID}/connect`, `.../oauth-client`, `.../oauth/complete` | `OrganizationMCPServers: Patch` |
| `POST /orgs/{orgID}/mcp-servers/{serverID}/disconnect` | `OrganizationMCPServers: Delete` |
| `POST /admin/mcp-servers/{serverID}/connect`, `.../oauth-client`, `.../oauth/complete` | `InstallMCPServers: Patch` |
| `POST /admin/mcp-servers/{serverID}/disconnect` | `InstallMCPServers: Delete` |

A server is found only through its own realm's routes (another realm's id is 404). The pending sign-in's record carries its realm (`tier`, plus `project` or `organization`; a record with no tier is a project's), the callback re-checks the realm's Patch permission when the sign-in finishes, and it redirects to `/projects?edit=<project>&tab=mcp...`, `/orgs/<organization id>?tab=mcp...` or `/admin?tab=mcp...` (which the UI redirects to `/settings/mcp-servers`) with the same `mcp_server`, `mcp_result` and `mcp_error`. A paste-back sign-in started in one realm is `410 expired` in another.

`connect` discovers the server's authorization server (401 `resource_metadata`, RFC 9728, RFC 8414), registers a client (RFC 7591) unless one is stored, and returns `authorize_url` (PKCE S256, `resource=`, `scope`). The scope is the offered scopes without any containing `write`, unless the body says `allow_write` or gives `scope`. A server with no dynamic registration answers 409 with `code: "needs_manual_client"`; `oauth-client` stores a client id and a write-only secret, then connect again. The callback always redirects to `/projects?edit=<project>&tab=mcp&mcp_server=<server name>&mcp_result=connected` or `mcp_result=error&mcp_error=denied|expired|user|server|exchange|failed`.

## Personal servers

A personal server (IMM-2746, [mcp-servers.md](mcp-servers.md)) has the same four routes under `/api/v1/me/mcp-servers/{serverID}` (`connect`, `disconnect`, `oauth-client`, `oauth/complete`) and uses the web callback above. They need a session and nothing else: the server is found by the caller's own subject, so another user's is a 404. The pending record adds `tier=personal` and has no project; the callback and the paste-back route refuse a record of the other tier, so a project sign-in cannot finish a personal server or the reverse. The web sign-in ends at `/account?mcp_server=<name>&mcp_result=...`, the account page (IMM-2750). The code is `server/personalmcpoauth.go`; all four routes are thin entries over the shared `connect`, `complete`, `disconnect` and `setClient` bodies, run in the personal `mcpRealm` (owner = the caller's subject).

## Paste-back sign-in (loopback redirect)

IMM-2708. A server's `oauth_callback` (`project_mcp_servers`, migration 000035) is `web` or `loopback`. `loopback` registers and authorizes with the fixed redirect URI `MCPLoopbackRedirectURI` (`http://127.0.0.1:33418/callback`), for a provider that refuses Huddle's web callback but accepts a loopback one (RFC 8252). It needs no `HUDDLE_MCP_OAUTH_CALLBACK_URL`. The PKCE S256 challenge, the state and the resource indicator are as for the web flow. Changing the setting through the registry's PATCH drops the server's OAuth row (the registered client was made for the other address) and revokes its tokens, but keeps the server's always-allow rules; `loopback` is for `auth_kind` oauth only.

After signing in the browser is sent to the loopback address, which fails to load. The person pastes that page's address, and `POST /projects/{projectID}/mcp-servers/{serverID}/oauth/complete` with `{"url": "..."}` (`ProjectMCPServers: Patch`) finishes it: the full address or only its query. Guards, in order (`server/mcpoauth_loopback.go`):

1. The server's setting is `loopback` (else 422).
2. The address: scheme http, host `127.0.0.1` or `localhost`, port 33418, path `/callback`, no user info (else 422, nothing looked up, the pending sign-in untouched). A bare query names no host and is accepted. A web callback address is refused here.
3. The state is looked at (`Get`) and refused unless it is a pending sign-in record (a session id is never consumed), then taken (`Take`, single use): an unknown, used or old state is 410 `expired`.
4. After the take, so any refusal burns the sign-in: the record's user is the caller (else 403 `wrong_user`); its server and project are the route's; it was made for `loopback` (a web record is not finished by paste); its stamped expiry (`exp`, ten minutes, the same TTL as the web flow, read against the API's clock) has not passed.
5. `error` in the pasted address is shown (422, code `oauth_refused`, the cleaned `error_description` as detail and `error` as `oauth_error`, the typed `mcpauth.OAuthError` of IMM-2707). The registration must still be the loopback one (a replaced client is 410).
6. The code is exchanged with the stored verifier and the loopback redirect URI. A provider refusal is a 502 with the same `oauth_refused` shape; anything else is 502 `exchange` with fixed text.

The pasted address, the code and the state are never logged and never echoed. The web callback refuses a loopback record.

## State

A pending sign-in is a record in core's session store (Redis-backed; core exposes no other Redis client to the app), under an unguessable id that is also the OAuth `state`: kind, user, project, server and the PKCE verifier, ten minutes, single use. It has no `sub`, so it is not a session. The callback looks (Get) before it takes (Take): a session id presented as a state is not consumed. It takes the record before checking anything else, refuses a different user, and checks `ProjectMCPServers: Patch` again for the user who finishes (a role lost since the sign-in started gives `mcp_error=denied`).

## Secrets

Access token, refresh token and client secret are sealed with `secretbox` (`HUDDLE_CREDENTIALS_KEY`), additional data = a version, the server's id and the column name, so a ciphertext moved to another server or column does not open. Nothing returns one: the registry shows only `oauth_connected` and `client_secret_set`. Logs and errors carry fixed texts, never a remote body. `status_detail` is only ever `MCPDetailKind.Text()`.

## Locking and the network

Connect, disconnect, a new client, the registry's Patch and Delete, a refresh and a sign-in finishing each take the server's lock around their read and write, so none loses another's update and a refresh in flight cannot bring back tokens a disconnect just dropped (the disconnect revokes and drops under the lock). The lock is a Postgres advisory lock held on one pooled connection, behind a per-server in-process lock, so a pod spends at most one connection per server however many callers wait (waiters holding connections would starve the holder of its own Load and Save). The wait is bounded (30 s) and a cancelled wait closes its connection rather than returning it to the pool.

The registry's Delete, and its Patch when the request names a `url` or `auth_kind`, take the lock BEFORE their transaction and keep it until the transaction has committed (IMM-2701; `MCPOAuthRevoker` returns the release). Under the lock the registry re-reads the server and decides whether the write drops the connection; if so the tokens are revoked at the authorization server, then the row is dropped. So a refresh or a sign-in that was in flight finishes first and its write is dropped with the rest, and tokens minted for the old url cannot outlive a url change. The lock is taken even when no token is stored yet (a client row with a sign-in about to finish). If the lock cannot be taken within the 30 s wait, Patch and Delete answer 503 ("the server's sign-in is busy; try again") and change nothing.

Connection shape: a lock holder spends one pooled connection on the lock and needs a second for its own work (a Load and a Save, or the registry's transaction), so it is 1+1. To keep holders of different servers from taking every connection and leaving none for the second one, the locker also caps lock holders process-wide at max(1, pool max / 2); the wait for a slot counts against the same 30 s and ends in the same 503. The server's own in-process lock is taken first, so a waiter for a busy server holds no slot.

Every request `mcpauth` makes (discovery, registration, token, revocation) uses `mcpclient.SafeTransport`, the same dialer as the proxy's calls: no proxy, the name resolved through `LookupMCPHost`, every address checked with `CheckMCPAddr`, the checked address dialled itself and checked again on connect. A rebinding answer is never connected to.

## Refresh

`MCPOAuthAPI` is the `MCPOAuthTokens` of `MCPStore` (IMM-2675; `mcpStore.SetOAuth` in `wiring.go`): its `AccessToken` and `Refresh` are the one path that reads, renews and saves tokens, through `mcpauth` under a Postgres advisory lock so two API pods do not both spend a rotating refresh token. The store's credentials send the Bearer header, ask for a token before each call (renewed 60 s before expiry) and for a refresh after a 401. The proxy writes the status that follows, as a compare-and-set from the status the call saw: a grant that cannot be renewed is `needs_auth` with `refresh_failed`; everything else that goes wrong while getting a token (the authorization server did not answer, a lock, database or context error, a stored secret that does not open) is `mcpclient.ErrCredentialBusy`, which changes no status and does not tell the user to connect again; a secret that does not open means the credentials key changed or a row was moved, and is logged for an operator rather than shown. A 4xx from the token endpoint is a dead grant on purpose, including `invalid_client` (401) and a 404 (the endpoint moved): reconnecting re-discovers the endpoints and registers again, which is the remedy for all of them. The routes' own writes (connect, disconnect, a new client) are `ForceProjectMCPServerStatus`, not compare-and-set: they are the user's intent. Deleting a server, or changing its url or auth kind, revokes first (best effort, RFC 7009).

## Configuration

`HUDDLE_MCP_OAUTH_CALLBACK_URL` is the public callback address (dev and prod set it in `deploy/*/api.yaml`). Empty switches connecting off (503). The ingress routes it under `/api`. Cloudflare Access is a Bypass-everyone policy on both hosts (IMM-2936), so no per-path rule is needed. The callback checks the browser's Huddle session, the single-use state and `ProjectMCPServers: Patch` itself, which is why it needs no gate in front.
