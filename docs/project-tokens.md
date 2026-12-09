# API tokens: project, organization and install

An API token lets a non-browser client, such as acme-app's backend, call the
API with no Google sign-in (IMM-2131, epic IMM-2836). There are three kinds,
one `hgo_` credential shape and one table (`project_tokens`, so the file keeps
its old name; renaming it would break every link in the code, the OpenAPI
text and the client docs for no reader's gain). The `scope` column says which
kind a row is (`db.TokenScope`, migration 000057). This page covers the three
kinds side by side first (a fourth, the personal token of IMM-2871, has its
own section at the end), then each part in detail: storage and
authentication (IMM-2149), the management APIs (IMM-2150, IMM-2839,
IMM-2840), rotation (IMM-2842), custom permission sets (IMM-2468) and the Go
client's token option (IMM-2151).

## The three kinds

| | project token | organization token | install token |
|---|---|---|---|
| Use it for | one project's sessions or files (a backend, an import) | every project of one organization (a platform that creates projects, a fleet runner) | install-wide operator reads (a dashboard or monitor) |
| Who mints it | a person with `Projects: Patch` in the project: an Organization Manager, Organization Admin or Owner | a person with `Organizations: Patch` in the organization: an Organization Admin or Owner | the global Admin only, through `InstallTokens: Create` |
| Mint, list, revoke, rotate | `/api/v1/projects/{projectID}/tokens` | `/api/v1/orgs/{orgID}/tokens` | `/api/v1/admin/tokens` |
| In the UI | the project's settings, Tokens tab | the organization's Tokens tab (shown when `canManageOrganizationTokens`) | Settings > Tokens (was the Admin page) |
| Role | `Agent Client` (default), `Project Agent Client`, `Project Files Writer`, or `Custom` | the same three roles and `Custom`, each applied in every project of the organization | never a role: `Custom`, a chosen set, is required |
| Custom set may hold | the project allow-list (`grantable` in `db/project_tokens.go`) | the project allow-list plus `Projects: Read` and `Projects: Create` (`grantableOrganization`) | six reads only: `Organizations`, `ActivityCounts`, `Users`, `InstallProviders`, `InstallMCPServers`, `HarnessImages` (`grantableInstall`) |
| Expiry | optional | optional; the UI proposes 90 days (`ORGANIZATION_TOKEN_DEFAULT_DAYS`) | required, in the future and at most 365 days (`db.InstallTokenMaxLifetime`; 422 otherwise); the UI proposes 90 (`INSTALL_TOKEN_DEFAULT_DAYS`) |
| Name is unique in | its project | its organization | the install |
| `created_by` on what it makes | `token:<name>` | `token:org:<organization id>:<name>` | `token:install:<name>` |
| Refusal text names it | `a project token` | `an organization token` | `an install token` |

Every kind: the secret is shown once, in the answer to the create; a name is
never reused, revoked tokens included; `last_used_at` is written at most once
a minute; a token never mints, lists, revokes or rotates a token (every
management handler wants a signed-in person); a creator who is blocked stops
every token they minted (403, IMM-2256) until unblocked; and a token keeps the
set it was minted with when its creator later loses rights (decision 2 of
IMM-2836). The ceiling, which is that the creator must hold each permission
in the token's own scope (the project, the organization, or globally), is
checked once at mint (`TokenCeilingMissing`, `server/tokenceiling.go`; `ceilingMissing` for a project).

### What each kind reaches

The authority is `cmd/huddle-go/testdata/token-reach.golden`, a list of every
route the guard lets each kind of token through to its handler, generated over
the real router (`TestTokenReachOverTheRealRouter`; regenerate with `-update-token-reach`).
Read its sections by name: `project agent-client`, `project
project-agent-client` and `project project-files-writer` for a project token;
`organization agent-client`, `organization project-agent-client`,
`organization project-files-writer`, `organization custom` and `other
organization project-agent-client` (an organization token aimed at a
different organization) for an organization token; `install (the six operator
reads)` for an install token. Some handlers then refuse any token themselves
(the file's header names them: project secret names, audit list, instructions
read, personal-MCP read, members, participants), so a route in the golden is
a route that is not refused by the guard, not a promise of a 200. Every route
that is in none of the sections answers 403 to every kind of token, and its
OpenAPI description says so ("every token (project, organization and install)
is refused", or which kinds are, where one may pass).

In words: a project token reaches the session, message, request and file
routes of its project. An organization token reaches the same routes in every
project of its organization, `GET /api/v1/projects` for that organization,
`GET /api/v1/orgs` for that organization only, the organization's live
activity (`GET /api/v1/activity`), and, only when a Custom set holds
`Projects: Create`, `POST /api/v1/orgs/{orgID}/projects`. An install token
reaches the operator reads only, on global routes: it reaches no project, no
organization route, no session and no file, and neither `GET /api/v1/projects`
nor `GET /api/v1/orgs`. The table under "Routes widened for organization and
install tokens (IMM-2841)" below gives the per-route reasons.

### Expiry and rotation

- An organization or project token with no `expires_at` never expires. An
  install token always has one, and it cannot be longer than 365 days from
  the moment it is minted: that limit lives in `db.MintTokenWith` alone, which
  every insert goes through (`TestEveryTokenInsertGoesThroughMintTokenWith`),
  so a rotation is clamped by it too.
- Rotation, for all three kinds, is described under "Rotating a token":
  `POST .../tokens/{tokenID}/rotate` mints `<name>-2` (or the first free
  `-N`) with a fresh lifetime, and the old token keeps working for 24 hours
  (`TokenRotationGrace`) or until its own expiry if that is sooner. A token is
  rotated once, so a token already in its grace is 409 and its replacement is
  the one to rotate. Revoking the rotated original later ends only that token;
  its replacement stays live.

### Audit rows

Create, revoke and rotate each write one audit row, kind `token`, action
`create`, `revoke` or `rotate`, actor the signed-in person, subject `name
(role)` (a rotation: `name (role) -> replacement name`), never the permission
set and never a secret. Project tokens write `project_audit_events`
(`GET /api/v1/projects/{projectID}/audit-events?kind=token`); organization
tokens write `organization_audit_events` under the organization; install
tokens write the same table under the reserved install organization
(`db.InstallOrganizationID`, via `InstallTokenAuditWriter`). No route reads
the organization and install rows yet; they are for the operator's database.
A project an organization token creates is audited too (end of this page).

### The per-organization project limit and organization tokens

An organization holds at most 50 projects unless the Admin sets another limit
(`db.DefaultProjectLimit`, IMM-2849; `docs/organizations.md`, "The project
limit"). The limit applies to every creator, so an organization token holding
`Projects: Create` that creates past it gets 409 before anything is made, the
same as a person: a leaked token with that permission can fill an
organization to its limit and no further, and deleting projects frees room.
The limit's own routes are out of every token's reach (`PUT
/api/v1/admin/organizations/{organizationID}/project-limit` needs
`OrganizationLimits: Patch`, which no token can hold, and `GET
/api/v1/orgs/{orgID}/project-limit` is in none of the golden's sections). No
per-token rate limit exists.

## Managing tokens (IMM-2150)

A project's admins create, list and revoke its tokens, over the API
(`server/projecttokens.go`, registered in `cmd/huddle-go`) or in the
project's settings (Projects, Edit, the Tokens section:
`ui/src/lib/components/ProjectTokens.svelte`).

| route | answers |
|---|---|
| `POST /api/v1/projects/{projectID}/tokens` | 201 `{token, secret}`; the secret is in this answer only |
| `GET /api/v1/projects/{projectID}/tokens` | 200 `{tokens}`, newest first, revoked and expired ones included |
| `DELETE /api/v1/projects/{projectID}/tokens/{tokenID}` | 204; sets `revoked_at` |

- **Permission.** All three need `Projects: Patch` in the project, the
  permission the project's own settings (`PATCH /api/v1/projects/{projectID}`)
  need: an Organization Manager, Organization Admin or Organization Owner in the project's organization. The global Admin holds it only where it is bound in the organization (IMM-2254). A caller without
  it gets 403 whether or not the project exists. Listing needs it too,
  because the list shows which credentials exist. Neither token role holds
  `Projects: Patch`, so the guard refuses every token, and the handlers also
  refuse any caller that is not a signed-in user, so a token stays out even
  if a route's permission were widened.
- **Create** takes `name` (the slug above), `role` (`Agent Client` when
  omitted, `Project Agent Client` or `Project Files Writer`; anything else is
  422) **or** `permissions` (a chosen set, below; both is 422) and an optional
  `expires_at` in the future (422 otherwise). A name the project already
  has, revoked tokens included, is 409. `created_by` is the caller's OIDC
  subject.
- **List** items carry `id`, `name`, `role`, `status` (`revoked` once
  revoked, `expired` once `expires_at` has passed, otherwise `active`),
  `created_by`, `created_at`, `last_used_at`, `expires_at` and
  `revoked_at`. Never the secret or its hash: `ListProjectTokens` does not
  select `secret_sha256`.
- **Revoke** keeps the row, so the name stays taken and `token:<name>` still
  names it. Revoking a revoked token answers 204 and keeps the first
  `revoked_at`. A token the project does not have, another project's
  included, is 404, and an unknown project is 404 on every route.
- **Logs.** Create and revoke log one `api` line each naming the project,
  the token id and the user; no line carries the secret.

The UI shows the Tokens section only to a caller `/me` says may edit the
project, and still handles a 403. It shows the project's slug and id, the
values a path takes, with an example sessions path. Creating reveals the secret once, with a
copy button and a note that it cannot be shown again; Done drops it from
the page. Each listed token shows its status, role and dates, and an active
or expired one has a Revoke button behind a confirmation.

### Audit rows for every token (IMM-2839)

Creating and revoking a project token writes a `project_audit_events` row,
kind `token`, action `create` or `revoke`, actor the signed-in user, in the
same transaction as the change (migration 000058). The subject is the token's
name and role, `ci (Project Agent Client)`; for a `Custom` token the role is
`Custom` and the permission set is never in the row. A revoke of a token that
was already revoked writes nothing. A failed audit write rolls the change
back. The rows are read with `GET /api/v1/projects/{projectID}/audit-events`.

## Organization tokens: the management API (IMM-2839)

An organization token reaches every project of one organization (the guard
side is under "Organization and install tokens" below). Its admins manage them
over the API (`server/orgtokens.go`, registered in `cmd/huddle-go`):

| route | answers |
|---|---|
| `POST /api/v1/orgs/{orgID}/tokens` | 201 `{token, secret}`; the secret is in this answer only |
| `GET /api/v1/orgs/{orgID}/tokens` | 200 `{tokens}`, newest first, revoked and expired ones included; only the organization's own tokens, never its projects' |
| `DELETE /api/v1/orgs/{orgID}/tokens/{tokenID}` | 204; sets `revoked_at` |

- **Permission.** All three need `Organizations: Patch` in the organization
  (an Organization Admin or Owner; decision 5 of IMM-2836), whether or not the
  organization exists (403 reads the same for another organization and for a
  missing one). `{orgID}` is the id or the slug, and the install
  organization's id is 404 as everywhere. No token role and no grantable
  custom permission includes `Organizations: Patch`, so the guard refuses
  every token, and the handlers also refuse any caller that is not a
  signed-in user.
- **Create** takes `name` (the slug rules above, unique in the organization,
  revoked tokens included: 409), a `role` (`Agent Client` by default,
  `Project Agent Client` or `Project Files Writer`; the role applies in every
  project of the organization) or a `permissions` set, never both (422), and
  an optional `expires_at` in the future (an organization token never has to
  expire; the Tokens tab proposes 90 days, IMM-2843). The set is checked
  against the organization allow-list, which is the project list plus
  `Projects: Read` and `Projects: Create` (422 for anything else), and then
  against what the creator holds in the organization (403): the ceiling,
  checked once at mint. Only a custom token may hold `Projects: Create`; no
  preset role includes it.
- **Revoke** is idempotent (a second revoke is 204 and keeps the first
  `revoked_at`); a token the organization does not have, another
  organization's or a project's included, is 404, the same text as an id that
  exists nowhere.
- **Audit.** Create and revoke each write an `organization_audit_events` row,
  kind `token`, action `create` or `revoke`, actor the signed-in user,
  subject `name (role)`, in the same transaction as the change (migration
  000058). The permission set is never in the row. A rotation writes the
  action `rotate` (see Rotating a token).

## Rotating a token (IMM-2842)

Every kind of token can be rotated through its own management route, with the
permission its revoke needs (Projects: Patch, Organizations: Patch,
InstallTokens: Create and Delete, since rotating mints one token and ends
another) and from a signed-in person only: a token never rotates a token, so
every rotation, including a rotation of a replacement, needs a person.

| Route | Answers |
| -- | -- |
| `POST /api/v1/projects/{projectID}/tokens/{tokenID}/rotate` | 201 `{token, secret, previous}` |
| `POST /api/v1/orgs/{orgID}/tokens/{tokenID}/rotate` | 201 `{token, secret, previous}` |
| `POST /api/v1/admin/tokens/{tokenID}/rotate` | 201 `{token, secret, previous}` |

- **The replacement** is a new token minted through `db.MintTokenWith`, so the
  install 365 day cap and the allow-lists apply as they do to any mint. It
  keeps the old token's scope, target, role and permission set, and gets a new
  secret, shown once in this answer. Its `created_by` is the person who
  rotated. It expires after the lifetime the old token had (its `expires_at`
  minus its `created_at`), counted from now, or never if the old one never
  expired; an install token's lifetime is capped at 365 days. A token in its
  grace period has been rotated, so rotating it is 409 and its replacement is
  the one to rotate.
- **The name** is the old name plus `-2`, or the first free `-N` after it.
  Rotating a replacement drops its own `-N` first, so `a` gives `a-2`, then
  `a-3`, then `a-4` (never `a-2-2`); `a-9` gives `a-10`. A name that merely
  ends in a number (`build-2024`) is not a replacement and becomes
  `build-2024-2`; what marks a replacement is the link below, not the name.
  Names stay unique in their scope: the old row keeps its own name, revoked
  names stay taken, and a name another request takes first is 409. A name that
  would pass 64 characters is 422, and 50 taken suffixes in a row is 409.
- **A token is rotated once.** Migration 000060 adds `rotated_at` and
  `replaced_by` to `project_tokens`, written in the same transaction as the
  grace under a row lock. Rotating it again is 409 ("rotate its
  replacement"), and two concurrent rotations leave exactly one replacement.
- **Each rotation grants a fresh lifetime.** The replacement lasts as long as
  the old token did, from now, so a chain of rotations never expires unless the
  tokens are revoked; an install token is re-clamped to 365 days on every
  rotation.
- **The old token** keeps working until `expires_at` becomes the earlier of
  now plus 24 hours (`TokenRotationGrace`) and its own expiry: a grace never
  extends an expiry, and an already expired token stays expired. Then it is
  refused like any expired token (401). `previous` in the answer shows it with
  that new `expires_at`.
- **Revoking a rotated original.** Revoking the old token before its grace
  ends is how an operator cuts the grace short once the service has switched
  over. It ends only that row: the revoke queries never follow `replaced_by`,
  so the replacement stays live and can itself be rotated
  (`TestRevokingARotatedOriginalLeavesTheReplacementLive`). A revoked token
  cannot be rotated afterwards (409).
- **Refusals.** A revoked or already rotated token is 409. A token of another scope or target
  (another project's, another organization's, a project token on an
  organization route, an install token anywhere else) or one that does not
  exist is 404, the same text. A `Custom` token is checked against what the
  rotating person holds, like a mint (403 naming the missing permission, or
  without an authorizer), so a rotation cannot give a person a credential
  holding more than they hold.
- **The UI** offers Rotate beside Revoke on all three pages (the project's
  Tokens tab, the organization's Tokens tab, the Admin's Tokens tab) through
  the `rowActions` snippet of `ProjectTokens.svelte` (`TokenRotateAction.svelte`).
  It confirms in the page ("the old token keeps working for 24 hours"), then
  shows the replacement's secret once with Copy, as a create does, and reloads
  the list. It is hidden on a revoked token and on one whose `rotated_at` is
  set (the list carries `rotated_at`).
- **Audit.** One row, action `rotate`, kind `token`, in the same transaction as
  the change (the install row is recorded after the commit, like its create
  and revoke): the subject is the old token's `name (role) -> replacement name`, never its set.
  A failed audit write rolls the replacement and the grace back.

## Custom permission sets (IMM-2468)

Instead of a role, a token can be minted with `permissions`: a list of
`Resource: Verb` strings it holds exactly, and nothing else. The design and
the owner's overridable decisions are in `docs/design/token-permissions.md`.

- **What may be asked for** is `db.GrantableTokenPermissions`, an allow-list
  and also the OpenAPI enum of the field: `AgentConversations` (Read, ReadOwn,
  Create, Patch, Delete), `AgentMessages` (Read, ReadOwn, Create, CreateOwn,
  Patch), `Requests` (Read, ReadOwn, Patch, PatchOwn) and `ProjectFiles`
  (Read, Create, Patch, Delete). Anything else, Secrets, ProjectEgress,
  RoleBindings, Projects and every organization permission included, is 422,
  whatever the creator holds. An empty list is 422 too, never read as the
  default role. `"permissions": null`, or the field omitted, with no `role`
  mints the default Agent Client. The set is stored sorted and de-duplicated.
- **The ceiling.** Each permission must be one the creator holds in this
  project, else 403 naming it; an Own verb needs the creator to hold the
  full verb. The check is made once, at mint. A later loss of the creator's
  rights does not change the token (a blocked creator still stops it,
  IMM-2256).
- **Storage.** `project_tokens.permissions` (migration `000031`) and the role
  `Custom`; a CHECK makes the two agree. The row is the record of what the
  token was minted with: it is never updated and is kept after a revoke, the
  list shows it, and the `project token created` log line carries it.
- **Enforcement.** `Token.Allows` (`server/token.go`) is what the guard and
  the project-files check ask: a `Custom` token holds exactly its stored set,
  any other reads its role's Casbin rules as before. The guard's fallback
  from a permission to its Own variant applies to a stored set too, so a token
  holding only `AgentMessages: ReadOwn` still answers a route declaring
  `AgentMessages: Read`, narrowed to its own sessions.
- **The roles are presets.** The UI fills the grid from a preset and sends
  the role when the grid still equals it, so a preset keeps following its
  role's definition in `roles/roles.go`; a set the user changed is sent as
  `permissions`. The presets' sets in `ui/src/lib/api/index.ts` are written by hand, and
  `TestTokenPresetsMatchRoles` (`roles/roles_test.go`) reads them from that
  file and fails when they differ from `roles/roles.go`.

## The credential

A secret is `hgo_` followed by 32 random bytes in unpadded base64url: 47
characters. `db.NewProjectTokenSecret` mints one and `db.MintTokenWith` stores a token,
returning the secret once. Nothing stores the secret:
`project_tokens.secret_sha256` holds the SHA-256 of the whole string, prefix
included, and a request is matched by hashing what it presents. The secret is
random, so a fast hash is enough.

`project_tokens` (migration `000012`) has `id`, `project_id`, `name`,
`secret_sha256`, `role`, `created_by` (the minting user's subject),
`created_at`, `last_used_at`, `expires_at` (null never expires) and
`revoked_at`. Migration `000057` adds `scope` (`project`, `organization` or
`install`, NOT NULL), makes `project_id` nullable and adds `organization_id`
(deleted with its organization), with CHECKs that a project token names a
project only, an organization token an organization only and an install token
neither; migration `000060` adds `rotated_at` and `replaced_by`. `name` is a
lowercase slug of 1-64 characters, unique in its project, its organization or
the install, revoked tokens included, so the actor (`db.TokenActor`) always
names one token. `role` is `Agent Client`, `Project Agent Client` or `Project
Files Writer` (below; the third needed migration `000011`, which widens the
table's role check), or `Custom` with a non-empty `permissions` set
(migration `000031`, above); `db.MintTokenWith` takes a role or a set and the
create routes default to `Agent Client`, as does the role picker. Tokens are
deleted with their project or organization.

## Authentication

A caller sends `Authorization: Bearer hgo_...`. `bearerMiddleware`
(`server/token.go`) is core's `WithMiddleware`, which runs after core's
session middleware (IMM-2286):

- A request with **any** `Authorization` header is authenticated by that
  header alone. Core resolves the `huddle_session` cookie of every request
  before the middleware runs and has no bearer skip, so the guard and
  `SessionFromContext` ignore that session, and a session store failure,
  for a request that carries the header: a bearer request can never borrow
  a browser session, and a session outage is not a bearer request's outage
  (`TestBearerWinsOverACookie`). That includes
  `POST /api/v1/auth/logout`, which reads the cookie itself: with an
  `Authorization` header it answers 204 and neither ends the session nor
  clears the cookie.
- The header must be exactly one `Bearer` value (the scheme is
  case-insensitive) whose secret has the minted shape. Anything else is
  refused without a database lookup.
- An unknown, revoked or expired token (an expiry at or before now has
  passed) is refused. Every refusal answers 401 `the token is not valid` on
  any route that is not Public, with no hint of which it was; the operator's
  `bearer token refused` log line carries the reason and, for a known token,
  its id, never the secret.
- A failing token store answers 503, so an outage never reads as a revoked
  token.
- A token used a minute or more after its last recorded use has
  `last_used_at` written; within the minute nothing is written.

## Authorization

A token is not a signed-in user: it is never put on the request as a
`Session`, so a handler that needs one never sees it. The guard
(`guard.checkToken` in `server/authz.go`) lets a token through only when:

1. the route's permission is checked in a domain the token's scope reaches
   (`guard.tokenReaches`, below). For a project token that is its own
   project's domain only: a route in another project, a global route
   (providers) and an Authenticated route (`/api/v1/me`) are all checked in
   another domain, so all answer 403; and
2. the token holds the permission (`Token.Allows`): a fixed role's own
   Casbin `p` rules through `db.AuthorizeRole`, the same definitions a user's
   binding draws from, or, for a `Custom` token, exactly its stored set.

### Organization and install tokens (IMM-2838, epic IMM-2836)

The guard reads the token's scope (`db.TokenScope`, migration 000057) and asks
which domains it reaches (`guard.tokenReaches`), then the same `Token.Allows`:

| scope | reaches | refused |
| -- | -- | -- |
| project | its project's domain | everything else |
| organization | its organization's own domain, and any project the organization owns (the project's organization is read from the store) | another organization's domain and projects, a project that does not exist, a path that names no project, every global route, and every Authenticated route except the three listed under IMM-2841 below |
| install | the global domain of a plain role route, so the six operator reads it can hold (`Organizations`, `ActivityCounts`, `Users`, `InstallProviders`, `InstallMCPServers`, `HarnessImages`: Read) | every project and organization domain, every Authenticated route (`GET /api/v1/projects`, `GET /api/v1/orgs` and `GET /api/v1/activity` too), and the install organization's `/orgs/{id}` (404 as for everyone) |
| anything else | nothing | a scope outside the three is no token (the column is NOT NULL and CHECKed; an empty scope is no longer read as a project's) |

An install token is kept to the global domain on purpose, even though its
design table says "any project or organization domain": `Organizations: Read`
is also declared by organization-scoped routes (the organization, its
instructions, its personal-MCP setting), and passing the organization domain
would let an operator-read token read content the Admin's operator view omits.
A target a token cannot reach is refused with one text per kind of token
(`an organization token does not have <permission> here ...`), the same for a
project that exists, one in another organization, one hidden by the
`Huddle-Organization` header and one that does not exist. A blocked creator
stops a token of any scope (403, IMM-2256); revoked and expired ones are 401.

An organization token resolves a project slug in its own organization (a
slug only another organization has is the usual 403), `GET /api/v1/projects`
answers it every project of its organization (never created_by), and a
`ProjectFiles` read checks the project's organization
(`SessionAPI.tokenInProject`). Its `created_by` actor is
`token:org:<organization id>:<name>`, because two organizations may each have
a token of one name; an install token's is `token:install:<name>`.

#### Routes widened for organization and install tokens (IMM-2841)

Only what the epic's design lists. Each route, with what a token needs and who
is refused (a refusal is a 403 naming the kind of token, the same text for a
target that exists and one that does not):

| route | organization token | install token | project token |
| -- | -- | -- | -- |
| `GET /api/v1/projects` | its organization's projects, no `created_by` (IMM-2838) | refused | its own project, as before |
| `GET /api/v1/orgs` | its own organization only, no `created_by`; any role or set | refused | refused |
| `GET /api/v1/activity` | the live sessions of its own organization's projects; needs `AgentConversations: Read` (Project Agent Client, or a Custom set holding it). Agent Client holds only `ReadOwn`, so it is refused, naming the permission. `organization_id`, `project_id` and `session_id` can only narrow | refused | refused (as before) |
| `POST /api/v1/orgs/{orgID}/projects` | only in its own organization, only with `Projects: Create`, which no preset holds (a Custom set does). `created_by` is the token's actor, `token:org:<organization id>:<name>`; the answer does not show it. Volumes are provisioned and the 503/409/422 rules are a person's. `allowed_providers`, even null, is 403 (no token holds `Providers: Read`) | refused | refused |
| `GET /api/v1/activity/counts` | refused (a global route) | needs `ActivityCounts: Read`; every organization's counts, as for the Admin (it reads no session content) | refused |
| `GET /api/v1/admin/organizations`, `/admin/users`, `/admin/providers` (list, models, default), `/admin/mcp-servers` (list, one), `/admin/images` (list, audit) | refused | needs the matching `Organizations`, `Users`, `InstallProviders`, `InstallMCPServers` or `HarnessImages`: Read | refused |

Everything else stays refused, as in IMM-2838: a project's secret names,
audit list, instructions read and personal-MCP read are refused to every token
by their handlers, and every person-bound and settings route is unchanged.
`created_by` is blank for a token on every project read and on the create
answer.

Every insert into `project_tokens` goes through `db.MintTokenWith`, which holds
the 365-day install maximum, the per-scope allow-lists and the target rules
(the table cannot hold them). A test (`TestEveryTokenInsertGoesThroughMintTokenWith`)
fails if any other non-test code calls the sqlc insert, so the install API and
rotation must mint through it.

#### Install token management API (IMM-2840)

`POST`, `GET` and `DELETE /api/v1/admin/tokens` (`.../{tokenID}`) are the
global Admin's: each needs the new `InstallTokens` permission (Read, Create,
Delete; the role also holds Patch) checked globally, which only the Admin holds.
An Organization Owner or Admin gets 403, and no token can: `InstallTokens` is
not in the install allow-list, and the handlers also refuse any caller without
a session. An install token is operator reads only, never a role: `permissions`
is required and drawn from `Organizations`, `ActivityCounts`, `Users`,
`InstallProviders`, `InstallMCPServers` and `HarnessImages` Read, each of which
the caller must hold (403), so no session or file content can be granted (422).
`expires_at` is required, in the future and at most 365 days away (422); a
repeated name, a revoked token's included, is 409. The answer to the create is
the only place the secret appears. Revoke is idempotent and 404 for a token of
another scope. Every insert goes through `db.MintTokenWith`.

Audit: create, revoke and rotate hand an `InstallTokenAuditor` (name, role and
actor, never the set) the event; `InstallTokenAuditWriter`, wired in
`cmd/huddle-go/wiring.go` through `WithAudit`, writes it to
`organization_audit_events` under `db.InstallOrganizationID`.

The path may name the project by its slug or its id (IMM-2179): the guard
resolves a slug to the id before this check (`guard.projectRef`), so the
domain is the same either way. Every refusal reads `a project token does not
have <permission> here (a path names a project by its id or slug, and a
token reaches only its own project)`, byte for byte the same for another
project's slug or id, a slug or id no project has, and a value that is
neither (a display name, say), so a token learns what to send without
learning which projects exist. A failing slug lookup is 503.

A project slug is unique within its organization, not across the
instance, so a slug in a path is resolved in exactly one organization, and
never by searching the others (IMM-2184). The organization is, in order:

1. the one the request names: the `Huddle-Organization` header or the
   `organization` query parameter, by id or slug. Both sent and naming
   different organizations is 400. Naming an organization the caller cannot
   reach answers exactly as naming one that does not exist: the slug finds
   nothing the caller may see.
2. for a project token, its own project's organization. A slug only another
   organization has is the token's usual 403, never anything that says the
   slug exists elsewhere.
3. for a signed-in user, the instance's only organization, or else the only
   one the user can reach (`Projects: Read` in it or in one of its
   projects). Any other count, none reachable or several, makes a slug a
   400 asking for the organization; the guard never guesses.

A project id works in any organization context. If the request names an
organization and the id's project is in another, it is treated as a project
that does not exist: 403 for everyone, because the check is made in the
global domain alone and no global role holds a project permission since
IMM-2254 (a binding in the project or its organization does not count). Because a
slug is looked up only in its own organization, another organization
creating a project with the same slug changes nothing for this one.

A token client can keep its project's id, which `GET /api/v1/projects` returns.

**One global route lets a token in:** `GET /api/v1/projects` declares
`Authenticated` and is listed in `signedInOrTokenRoutes`
(`server/permission.go`, core's `Permission` cannot carry the flag), which the
guard passes for a token, and its handler then answers only the token's own project: `id`,
`slug`, `name`, `allowed_providers`, `default` and the times, but no `created_by`
(the field is left out), so a narrow Agent Client token never learns the
creator's Google subject. That is how a client holding nothing but a token
learns its project's slug and which providers it may use. No other Authenticated or global route is in
that list, so `/api/v1/me`, providers and project create still
answer 403.

The token's row is its binding: there is no Casbin `g` rule for a token, so
revoking or expiring the row ends its access at once and `HasRoleBinding`
never counts a token.

**A project token stays bound to one project when there are organizations**
(IMM-2181). It never draws on an organization: an Organization
Manager's or Organization Admin's binding does not apply to it, it passes no
organization-scoped route (`server.InOrganization`, everything under
`/api/v1/orgs/{orgID}`), and `GET /api/v1/orgs` refuses it. An organization
token is the kind that reaches its organization's domain, and nothing outside
it. Its own
project's organization matters only for resolving a slug, as above. See
`docs/organizations.md`.

## The two token roles

All are in `docs/roles.md`, outside the user graph, and
both apply only in the token's own project; a project's settings route
answers 403 to either.

| role | grants | reaches |
|---|---|---|
| **Agent Client** (default, narrow) | `AgentConversations: Create`, `AgentConversations: ReadOwn`, `AgentMessages: CreateOwn`, `AgentMessages: ReadOwn`, `Requests: ReadOwn`, `Requests: PatchOwn` | starts sessions; lists, reads, messages, pages the events of and stops only the ones it started |
| **Project Agent Client** (wide) | `AgentConversations: Create`, `AgentConversations: Read`, `AgentMessages: Create`, `AgentMessages: Read` | every session of the project |
| **Project Files Writer** (import) | `ProjectFiles: Read`, `ProjectFiles: Create`, `ProjectFiles: Patch` | reads every file, creates files at any path and replaces or moves existing ones (`Patch` is destructive: `overwrite=true` replaces the target and an empty body wipes a file; the token can write `.git/hooks` and scripts an agent may later run, so mint it with `expires_at` about an hour ahead and revoke it after the import) (named by id or by slug, looked up in the token's own organization); the role `huddle-import -token-file` needs (`docs/import-project.md`). No delete, sessions, secrets, egress, tokens or settings |

`ReadOwn` and `CreateOwn` are `Read` and `Create` limited to sessions
whose `created_by` is the caller. No route declares them. A route declares
the full permission, and when the caller lacks it the guard checks the Own
variant (`ownVariant` in `server/permission.go`: `AgentConversations: Read`
falls back to `ReadOwn`, `AgentMessages: Read` to `ReadOwn`,
`AgentMessages: Create` to `CreateOwn`; `AgentConversations: Create` has
none; and, for requests (IMM-2024), `Requests: Read` falls back to `ReadOwn`
and `Requests: Patch` to `PatchOwn`, own meaning the caller sent the message). A caller that passes only that way is marked on the request
(`OwnOnly`), and then:

- the list is filtered in SQL to `created_by` = the caller, before the page
  is cut, so a page is a page of its own;
- every route on one session (read, events, send, stop) answers 404
  for a session the caller did not create, the same answer as an
  unknown id or one from another project, so another caller's ids are not
  confirmed. The 403 is kept for a permission the caller lacks outright.

The caller is `token:<name>` for a token and the OIDC subject for a user,
so the same mechanism works for people later; no human role grants an Own
verb yet. Stop keeps its gate (`AgentMessages: Create`), so an Agent Client
stops only its own sessions.

The `rbac` and `api` log lines name a token as `token:<id>`.

## CSRF

Cookie requests keep their existing protection (`SameSite=Lax`). A bearer
request needs none: the secret is read only from the `Authorization` header,
never from a cookie, query parameter or body, so a browser never sends it on
its own, and a cross-site page cannot set that header without a CORS
preflight, which this API does not answer. Because the header switches the
cookie off, adding it to a request can only narrow what the request may do.

## created_by

A session started with a token records `created_by` `token:<name>`.
Every message now records its sender too (`session_messages.created_by`,
served as each message's `created_by`): a user's OIDC subject, or
`token:<name>`. Messages stored before migration `000012` have `''`.

## Personal tokens (IMM-2871)

A personal token acts as one user. It is the fourth value of `scope` (`user`,
migration 000062), made on `/account` by the user it acts as, so that an
assistant on a host (Claude Code, say) can read the user's sessions, and
optionally send messages, without the user minting a project token per
project. It is not a project, organization or install token: it is the
user, narrowed by scopes.

| | |
|---|---|
| Mint, list, revoke, rotate | `POST`/`GET /api/v1/me/tokens`, `DELETE /api/v1/me/tokens/{tokenID}`, `POST /api/v1/me/tokens/{tokenID}/rotate` (Authenticated: any signed-in person, their own tokens only, another user's id is 404; every token, a personal one included, is refused) |
| In the UI | `/account`, Tokens section (name, scopes, expiry; the secret shown once; list, rotate, revoke) |
| Scopes, chosen at creation | `read_sessions`: the project list and the activity list, a project's session list, one session, its events and event stream (messages and attachment records are events), and the project files a session shows (list, content, download, thumbnail, the `/files/{projectID}/*` link). `send_messages`: `POST .../sessions/{sessionID}/messages` (and the `/conversations` twin). `manage_workflows` (IMM-3079): an organization's workflow routes (list, read, create, patch, delete, and the YAML export and import, IMM-3082), their steps (including the layout `PUT`), links and inputs (inputs are part of the workflow `PATCH`), and the step editor's `workflow-step-options` route. `run_workflows` (IMM-3079): a project's workflow list, starting and cancelling runs, and listing and reading runs. The user's own role still decides each call (Workflow Manager or Owner to manage, `Workflows: Run` or `WorkflowRuns: Read` in the project to run), a run started with the token has the user as `started_by`, and an existing token gains nothing: scopes are fixed at issue, so create or rotate-and-recreate a token to add one. At least one scope is required |
| Reach | everything the user can see: every organization and project they hold a role in, the personal organization's General project included. No more: it loses access when the user loses membership, and a blocked user's tokens are refused (403) until unblocked |
| Never | an admin route, token management (any kind), settings, `/me`, starting, stopping, renaming or deleting a session, project or organization writes (other than the workflow routes the two workflow scopes open). These answer 403 whatever roles the user holds |
| Expiry | required: 30 days when the request names none, in the future, at most 365 days (`db.PersonalTokenMaxLifetime`; 422 otherwise) |
| Stored | `project_tokens`, role `Custom`, `permissions` holding the scopes, `created_by` the user, no project or organization; names unique per user, revoked ones included; only the secret's SHA-256 |
| Rotation | as for the other kinds (24 hour grace, once, fresh lifetime, `-N` names), scoped to the user's own tokens |
| `created_by` on what it makes | the user's own subject: the token is the user |
| Refusal text | `a personal token does not have the <scope> scope here` (a listed route the token lacks the scope for) or `a personal token does not have access here: ...` (any route not listed) |

How a request is decided (`server/personal.go`). Core's session middleware is
skipped for a request carrying an `Authorization` header, and
`bearerMiddleware` resolves a `user` row to a `PersonalToken` (not a `Token`:
`TokenFromContext` is false for it) and notes the user for the access log.
`SessionFromContext` then answers the user, so every handler and the
authorizer see the user. The guard first runs `personalGate`: the route must
be in `personalRoutes` for a scope the token holds, and **every route not
listed is denied** (a new route never widens a personal token). Only then does
the normal check run as the user, so what the token reaches is exactly what the
user's roles reach there, with nothing stored on the token to go stale. The
token-management handlers refuse a personal token by name as a second lock
(`signedIn`, `signedInPerson`).

Owner decision on `send_messages` (IMM-2871, PR 555 review): it is the user
sending a message, all of it. A personal token may resume a session that has
no run (the send falls through to resume) and may carry mentions, which invite
people into the session; a project token gets 422 for mentions, a personal
token is the user and can. The reason is that the token acts as the user, who
could do both by hand. Resume is bounded: a relaunch resets the session to Ask
permission mode unless a rollout or a person's restart kept the mode (IMM-2591,
`resetPermissionMode`), so a resume does not by itself start unattended tool
runs. `TestPersonalTokenMayResumeAndMention` pins this so it stays a deliberate
choice. To tell such a message from one the person typed (the stored message
names the user alone) every message sent with a personal token writes a project
audit row, `kind token`, `action message` (actor the user, subject the token's
name and id and the session; migration 000062 adds the action), listed by
`GET /api/v1/projects/{projectID}/audit-events?kind=token`, and an api log line.
A new message field was not added: it would reach the prompt, the stored row
and every message view, which is far larger than an audit row.

Audit: every use is logged at info as `personal token used` with the user, the
token's id and name and the route; create, rotate and revoke are logged under
the user. A denied route writes an rbac deny line under the user. (No audit
table rows: the organization and project audit tables name an organization or
project, and a personal token has neither.)

Reach is pinned by the `personal ...` sections (one per scope and the combinations) of
`cmd/huddle-go/testdata/token-reach.golden` (the user there is the install
Admin and an Owner of an organization, the most a personal token could borrow),
by `TestPersonalRoutesAreRegisteredRoutes`, and by `server/personal_test.go`
(refused on every admin, token and settings route, loses access with
membership, refused when blocked, revoked or expired).

## The Go client

`client.New(base, httpClient, client.WithToken("hgo_..."))` (IMM-2151) sends
the token as the bearer header on every call, `Watch`'s and `WaitForReply`'s polls included, and
surfaces each message's `created_by` as `SessionMessage.CreatedBy`. The
token is never put in an error, and a `Client` formats with its base URL
only. The package doc in `client/client.go` has a acme-app style example, and
`TestGoClientAuthenticatesWithTokenOnly` (`server/client_token_test.go`)
drives the real router with nothing but a token.

`WithToken` takes a token of any kind; the server decides what it reaches. With
only a project token, `c.ListProjects(ctx)` answers the token's own project,
so the client can read its slug; with an organization token it answers every
project of the organization, and a project is then named by slug within that
organization (an install token is refused: it reaches no project). Every
method's project argument takes that slug (or the id). A new session (`SendMessage` with an empty
`SessionID`) takes the provider's name in `SendMessageRequest.Provider`'s
`ID` too (IMM-2204: one `client.Provider` type for a listing, a default and
a request); a provider the
project's `allowed_providers` leaves out answers exactly as one that does
not exist (422 `no such provider`), so a token cannot probe which providers
exist outside its project. `c.ListProjectProviders(ctx, slug)` (`GET
/api/v1/projects/{projectID}/providers`, IMM-2180) lists the providers it
may use by id and name, with `accepts_temperature` (IMM-2403: whether a message may carry a temperature on it) and the model ids allowed on each (where neither
the provider nor the project limits them, the ids its upstream lists, and
a create refuses any other; an empty list means that upstream could not be
listed right now; one the project may use no model of is left out) and the project's default: its permission is `AgentConversations: Create`, which both token
roles hold, and like every project route it answers a token only in its own
project (another project's is the same 403 as one that does not exist).
With a project default set, a token can leave `Provider` nil on a new
session's `SendMessageRequest` altogether. `client.WithHost` and
`client.WithHeader` reach a server through an ingress by IP or behind an
access proxy (`docs/sessions.md`, Go client).

A project an organization token creates (custom token holding `Projects: Create`, `POST /api/v1/orgs/{orgID}/projects`) is also audited: one `organization_audit_events` row, kind `project`, action `create`, actor the token's actor, subject `<slug> (by token <name>)`, written in the same transaction as the project insert (a failed audit write rolls the project back). A person's create writes no such row.
