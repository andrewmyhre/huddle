# huddle

The huddle API module: an HTTP server with configuration, structured
logging, and permission-gated route registration.

## Stack

- [chi](https://github.com/go-chi/chi) for HTTP routing, with
  [Huma](https://huma.rocks) on top (through its `humachi` adapter) for
  typed operations and a generated OpenAPI 3.1 spec.
- [zap](https://github.com/uber-go/zap) for structured JSON logging,
  including the per-request access log and panic recovery (chi
  middleware).
- [Cobra](https://github.com/spf13/cobra) for the command line and
  [Viper](https://github.com/spf13/viper) for configuration, both through core.

## Layout

- The command line, configuration, connections, migrations, the Casbin
  enforcer, sign-in and serving are go-web-base `core`'s (`app.NewRootCmd`,
  IMM-2288). `settings/` declares huddle-go's own 25 settings on core's
  `Options.Settings` (core owns the other nine: address, log level, the
  database and Redis, the admin and the Google OAuth client), each read from
  its `HUDDLE_` variable or `serve` flag, and checks them together.
- The zap JSON logger, the log schema (`logging`) and the Redis client and
  `Store` (per-key expiry, holding the one-shot OAuth state records and the
  sessions) come from go-web-base `core` (`logger`, `logging`, `redis`),
  pinned at `core/v0.5.0`. The service name on every log line, `huddle-go`,
  is `serviceName` in `cmd/huddle-go`.
- `server/`: the permission-gated routes and the Guard that decides them, the
  bearer-token middleware and the sign-in policy core calls.
- `cmd/huddle-go/`: the `huddle-go` binary: `wiring.go` builds the
  `app.Options`, `routes.go` is the route table and `hub.go` is what runs
  beside the listener (the harness hub, the sessions).

## Route permissions

Every route is a Huma operation that declares the permission a caller
needs to invoke it:

```go
type HealthOutput struct {
    Body struct {
        Status string `json:"status"`
    }
}

server.Register(router, server.Operation{
    OperationID: "get-health",
    Method:      http.MethodGet,
    Path:        "/health",
    Permission:  server.Public,
}, func(ctx context.Context, _ *struct{}) (*HealthOutput, error) {
    out := &HealthOutput{}
    out.Body.Status = "ok"
    return out, nil
})
```

Registration, the permission type and the startup check are go-web-base
core's (v0.5.0): `server.Register` here wraps core's `Register` (adding
`DefaultStatus`, which core's `Operation` lacks), and core refuses a route
without a valid permission when the server starts. A route without a
declared permission can therefore never be served: an unprotected route
cannot exist. What huddle-go adds is the Guard (`server/authz.go`), core's
`Guard` hook, which decides every route in the project, organization and
global chain.

The router is built by chaining, as the call sites read:

```go
router := server.NewRouter("huddle-go", version).WithLog(log).
    WithAuth(sessions, authorizer).WithProjectSlugs(slugs).
    WithProjectOrganizations(projectOrgs).WithOrganizationSlugs(orgSlugs).
    WithTokens(tokens, tokenRoles).WithBlocked(blocked)
```

Each `With*` is optional and a missing one switches that feature off;
`Validate` refuses a token store with no roles.

### Permissions are typed

A `server.Permission` (core's type) is a `Resource` and a `Verb`, in the form
`docs/roles.md` uses (`String()` gives
`"Projects: Read"`):

```go
server.Permission{Resource: server.Projects, Verb: server.Read}
```

- Resources are the 18 that `Resources()` in `roles/roles.go` names (`docs/roles.md` lists them): `Projects`,
  `AgentConversations`, `AgentMessages`, `PermissionPrompts`, `Requests`,
  `ProjectFiles`, `Workflows`, `WorkflowSteps`, `Secrets`,
  `UserInvitation`, `WorkflowLink`, `Users`, `AccessReviews`, `Providers`
  and `HarnessLab`.
- Verbs are `Read`, `Create`, `Patch` and `Delete` on any resource, plus
  two that apply to named resources only: `Answer` (only
  `PermissionPrompts: Answer`) and `Run` (only `Workflows: Run`, granted to
  Contributors, and `HarnessLab: Run`, granted to Admin).
- `server.Public` declares a route that needs no role, such as `/health`
  and `/api/v1/openapi.json`. It is a deliberate declaration: the zero value
  `Permission{}` is refused with `ErrNoPermission`, and `Public` is core's
  (`server.Public` re-exports it). `p.IsPublic()` tells an authorisation middleware
  to let the route through.

Core's `Build` refuses the zero value (`ErrNoPermission`), an
unknown resource (`ErrUnknownResource`), an unknown verb
(`ErrUnknownVerb`) and a one-resource verb on any other resource
(`ErrVerbNotAllowed`).

`server.Register` is the only way to add a route. The chi router and the
`huma.API` are built inside core's `Build` and never handed out (`Build`
returns a plain `http.Handler`), so no caller can register an unchecked
route. The declared `Permission` value is stored in the operation's Huma
`Metadata` under `permission`, is available to handlers through
`server.PermissionFromContext`, and is recorded in the access log in its
`String()` form (`"Projects: Read"` or `"public"`).

### The OpenAPI spec and Huma's own routes

Huma normally registers its own routes (`/openapi.json`, `/openapi.yaml`
and the 3.0 variants, `/docs` and `/schemas/{schema}`) directly on the
router, outside `server.Register`. Those are all switched off. The spec is
served instead at `GET /api/v1/openapi.json` as an ordinary registration
declared `server.Public`, so it goes through the same check as every
other route. There are no exempt routes: public is a declaration, not an
absence.

As a last check, `Build` walks the chi router and refuses to start if it
holds any route that did not come through a permission-checked
registration. Turning Huma's automatic routes back on therefore stops the
server at startup instead of serving them unchecked.

### Duplicates and conflicts

chi does not panic on a conflicting pattern such as `/things/{name}` next
to `/things/{id}`: it silently replaces the earlier route. `Register`
refuses a method and path that match an existing route once parameter
names are ignored, and `Build` refuses to start if any checked route is
missing from the router afterwards. Routes chi or Huma panic on (for
example an unclosed `{` or a non-struct input type) come back from `Build`
as errors.

## Sign-in (Google OAuth)

Users sign in with Google's OpenID Connect authorization-code flow, with
PKCE (S256) and a nonce. The Google account ID (the ID token's `sub`) is the
identity; the email is shown, never matched on. Sign-in is off while
`HUDDLE_GOOGLE_CLIENT_ID` is empty, and needs Redis when it is on: `serve`
refuses to start with a client id and no `HUDDLE_REDIS_ADDR`.

| route | permission | behaviour |
|---|---|---|
| `GET /auth/google` | public | records a sign-in attempt, sets the state cookie, 302 to Google |
| `GET /auth/google/callback` | public | checks and consumes the attempt, verifies the ID token, starts a session, 302 to `/` (the UI) |
| `POST /api/v1/auth/logout` | public | deletes the session and clears its cookie, 204 |
| `GET /api/v1/me` | authenticated | the signed-in user's `id`, `name`, `email` and `avatar`, or 401 |

### The sign-in attempt

`GET /auth/google` stores a PKCE verifier and a nonce in Redis under a random
256-bit id with a 10 minute TTL. That id is the OAuth `state`, and it is also
set in the `huddle_oauth_state` cookie (`Path=/auth/google`). The callback
refuses a `state` that does not equal the cookie, so an attempt only
completes in the browser that started it, and takes the attempt with
`GETDEL`, so it completes at most once.

The code is exchanged with the verifier. The ID token from the token
endpoint is verified with go-oidc: its RS256 signature against Google's JWKS,
`iss`, `aud` equal to the client id, and `exp`; then `nonce` must equal the
attempt's and `azp`, when present, the client id. The email is kept only when
`email_verified` is true.

### Sessions

A successful callback ends any session the browser already had and creates a
new one under a fresh random 256-bit id, so a planted id never becomes a
signed-in session. The session lives in Redis for 7 days from sign-in, not
refreshed on use. The `huddle_session` cookie carries only the id and is
`HttpOnly`, `Secure`, `SameSite=Lax` and `Path=/`.

There is no return-to parameter: the callback always lands on `/`, the UI's landing page (the Sessions dashboard), so
there is no open redirect.

### Authorization

A route that is not `server.Public` needs a session: without one it answers
401, and with an unreachable Redis 503. `server.Authenticated` routes (like
`/api/v1/me`) need nothing more. Any other permission is checked with Casbin,
403 on a denial: in the global domain; or, for a project-scoped permission
(`server.InProject`), in the domain of the project named by the route's
`{projectID}` path parameter, then its organization's, then global; or, for
an organization-scoped permission (`server.InOrganization`), in the domain
of the organization named by `{orgID}`, then global. A route with
`{projectID}` must declare a project-scoped permission, a route with
`{orgID}` an organization-scoped one, and a project-scoped permission needs
its parameter; `Register` refuses a mismatch. The guard reads the database
to resolve slugs and to find a project's organization, but a caller without
the permission still gets the same 403 for a project or organization that
exists and one that does not. Every check of a non-public route logs one
`rbac` line, allow or deny (`docs/logging.md`). `Build` refuses to start a
router holding a non-public route it has no session store for, or a role
route it has no authorizer for.

A request may instead carry `Authorization: Bearer hgo_...`, a project token
(IMM-2149). A request with an `Authorization` header is authenticated by it
alone: its session cookie is not read. A token holds one of three roles, or a
chosen set of permissions (a Custom token, IMM-2468), in its
one project, Agent Client (the default: only the sessions it started),
Project Agent Client (every session) or Project Files Writer (files only, for `huddle-import`), or exactly the permissions it was minted with, and is refused (403)
everywhere else, including
`/api/v1/me`; an unknown, revoked or expired one is 401. See
`docs/project-tokens.md`.

### Configuration

| setting | flag | environment |
|---|---|---|
| Google client id | `--google-client-id` | `HUDDLE_GOOGLE_CLIENT_ID` |
| Google client secret | none | `HUDDLE_GOOGLE_CLIENT_SECRET` |
| Google redirect URI | `--google-redirect-uri` | `HUDDLE_GOOGLE_REDIRECT_URI` |
| Redis address | `--redis-addr` | `HUDDLE_REDIS_ADDR` |
| Redis password | none | `HUDDLE_REDIS_PASSWORD` |

The client secret and Redis password are environment only, so they never
appear in process arguments. The redirect URI is required and must be
registered with the Google OAuth client; it is never derived from a
request's `Host` header. With `HUDDLE_DATABASE_DSN` set, `serve` applies the
migrations at startup, then builds the Casbin enforcer and binds
`HUDDLE_ADMIN_SUB` (a Google account ID) to Admin.

Who may sign in is the sign-up switch, `--signup` / `HUDDLE_SIGNUP`:
`invite-only` (the default) lets in only an account that holds a role
binding, `open` lets any Google account in (it then holds no role until it
is bound). Any other value fails startup. On top of either, an instance
that has never had a global Admin makes its first sign-in the Admin. That is
recorded once in the `instance_bootstrap` table (written by that sign-in, by
or by the `HUDDLE_ADMIN_SUB` bind at startup, which marks an install that
already has an Admin) and is never cleared, so deleting every Admin binding
later does not make the next sign-in an Admin; recover with
`HUDDLE_ADMIN_SUB`. On a public URL set `HUDDLE_ADMIN_SUB` before the first
sign-in.

## LLM providers

Providers are stored in Postgres, with the credential encrypted by
`secretbox` (AES-256-GCM, keyed by `HUDDLE_CREDENTIALS_KEY`). The API never
returns it, only `credential_set`. The kinds are `anthropic_api_key`,
`openai_compatible`, `litellm`, `ollama` and `deepseek`.

**Provider addresses are checked at connect time (IMM-2259).** The API's own
fetch of a provider's model list (`Models` and `ListedModels`) connects only
to a public address. The check runs in the dialer on the address actually
connected to, after DNS and on every connection, so a name that resolves to a
public address when saved and a private one when dialled is refused too.
Loopback, private, link-local (the metadata address 169.254.169.254
included), CGNAT, unspecified, multicast and IPv6 forms that embed an IPv4
address are refused, redirects are never followed and no proxy is used. A
refusal answers 502 "the provider's address is not allowed" and never names
the address. The check is tier-aware (IMM-2732). `HUDDLE_PROVIDER_PRIVATE_CIDRS`
(comma separated CIDRs, empty by default) lists the private networks an
**install** provider (one the Admin registers) may use: homelab lists
llama-swap's `192.168.77.11/32`. `HUDDLE_ORG_PROVIDER_PRIVATE_CIDRS` (same
form, empty by default) is the list for an **organization's** providers. A
cloud install sets the first and leaves the second empty, so the Admin can use
a private address and no organization can. Homelab organization providers that
point at llama-swap need the second list too, as dev and prod set it. The
lists are separate: neither opens the other tier. Set them before a private
provider is used, and before any install sets `HUDDLE_SIGNUP=open`.

**Anthropic: API key or your own Claude subscription.** An API key remains
supported: add it as an `anthropic_api_key` provider. A Claude plan can still
pay for the key: on a Max or Ultra plan, link a Claude Console organization in
claude.ai Billing to claim the plan's monthly API credits, then create an API
key in that organization. See
https://platform.claude.com/docs/en/about-claude/api-credits-for-subscribers.
Pro plans do not include API credits.

A user may also sign in to Claude Code in Huddle with their own Claude
subscription (Account, Subscriptions), through the login relay: Claude Code's
own `claude auth login` runs in a short-lived pod and the user finishes it in a
browser. The credential stays in a per-subscription volume, written and
refreshed only by Claude Code, and Huddle never copies it or stores it as a
secret. Anthropic's terms may not permit a third-party app to offer Claude.ai
sign-in, so read them before you use this: "Authentication and credential use"
at https://code.claude.com/docs/en/legal-and-compliance.
It is not a provider kind (`anthropic_subscription` stays removed). See
`docs/subscriptions.md`; the launch of sessions on a subscription is IMM-2958,
in progress.

Providers belong to an organization (`docs/self-service-organizations.md`).
The routes under it, each authorized in the organization's domain, so a
Provider Manager or Organization Owner there holds them and a binding in
another organization gives nothing:

| route | permission |
|---|---|
| `GET /api/v1/orgs/{orgID}/providers` | `Providers: Read` in the organization (an Organization Manager has it too) |
| `POST /api/v1/orgs/{orgID}/providers` | `Providers: Create` in the organization |
| `PATCH /api/v1/orgs/{orgID}/providers/{providerID}` | `Providers: Patch` in the organization |
| `DELETE /api/v1/orgs/{orgID}/providers/{providerID}` | `Providers: Delete` in the organization |
| `GET /api/v1/orgs/{orgID}/providers/{providerID}/models` | `Providers: Read` in the organization |
| `GET` and `POST /api/v1/admin/providers`, `PATCH` and `DELETE .../{providerID}`, `GET .../{providerID}/models` | `InstallProviders: Read`, `Create`, `Patch`, `Delete`, `Read`: the global Admin only (IMM-2727). The install-wide providers, outside `/orgs/{orgID}` |

A provider id of another organization is 404 on every one of them. A PATCH
that changes `base_url` to a different address clears the stored credential
unless the same request sends a new one (`credential_set` then reads false),
so whoever may edit a provider cannot send a key it did not paste to a host
of its choosing. The flat `/api/v1/providers` routes were removed (IMM-2245): every provider
route is under an organization.

## Projects

Every project belongs to one organization (`docs/organizations.md`). A
project is a Casbin domain named by its generated uuid id, so a role
binding in that domain applies only in that project; a binding in its
organization's domain applies in every project of the organization. Every
project path names the project by its id or its slug (IMM-2179); the guard
resolves a slug to the id (`guard.projectRef`) and the handler sees the id.
A slug is unique only within its organization, so it is resolved in one
organization: the one the `Huddle-Organization` header or `?organization=`
names, else a project token's own, else a signed-in user's only one, and
400 when that is not settled; an id works anywhere (rules in
`docs/organizations.md`). A value that parses as a uuid is always an id, so
create refuses a slug shaped like one with 422, and a reserved slug
(`server/reserved_slugs.go`) with 422 too. An unknown slug is answered as an
unknown id. Each project row carries `organization_id` and
`organization_slug`. The routes:

| route | permission |
|---|---|
| `GET /api/v1/projects` | signed in, or a project token; lists only the projects the caller has `Projects: Read` in (globally, in the project's organization or in the project), and for a token only its own project, without `created_by`; `?organization=` keeps one organization's |
| `POST /api/v1/orgs/{orgID}/projects` | `Projects: Create` in the organization (an Organization Manager there) |
| `GET /api/v1/projects/{projectID}` | `Projects: Read` in the project |
| `PATCH /api/v1/projects/{projectID}` | `Projects: Patch` in the project |
| `DELETE /api/v1/projects/{projectID}` | `Projects: Delete` in the project; also removes its role bindings |

`allowed_providers` null (the default) allows every provider; a list allows
only those, each with `models` null (every model the provider allows) or a
subset, and an empty list allows none, so the project cannot send agent
requests. A project only narrows what a provider allows
(`db.ProjectModelAllowed`). Deleting a provider takes it off every project
(the delete logs the affected project ids).

Sending `allowed_providers` at all, on create or PATCH and even as null,
also needs `Providers: Read` in the project's organization (a global grant
counts; a Provider Manager or Organization Manager there holds it), checked
before any provider is looked up; otherwise 403. A project's
other fields need only the route's own permission.

### Project volumes

With `HUDDLE_VOLUMES_ENABLED=true`, each project gets two Kubernetes
PersistentVolumeClaims in the API's own namespace (`volumes/`):
`project-<id>-files` and `project-<id>-sessions`, labelled
`app.kubernetes.io/part-of: huddle-go` and `huddle-go/project: <id>`. Create
provisions them after inserting the row and before committing it; if that
fails it removes any claim it made, the row is not kept, and the answer is
503. Delete removes the claims first; if that fails the row is kept and the
answer is 503, so a retry finishes the job. Both calls are idempotent.

The files claim's access mode is `HUDDLE_VOLUMES_FILES_ACCESS_MODE`,
`ReadWriteMany` by default (`ReadWriteOnce` is the other value; anything else
fails startup). The sessions claim is always ReadWriteOnce. Access modes and
storage classes are immutable on a claim, so an existing files claim whose
access mode or class differ from the configuration is not changed: Provision
fails with an error naming the claim (`ErrClaimMismatch`), and create and
launch report it.

Switching the files claim to a new mode or class, in order:

1. Apply the broker's infrastructure (IMM-2423 for dev and prod).
2. Set `HUDDLE_VOLUMES_FILES_STORAGE_CLASS=nfs` and `HUDDLE_VOLUMES_FILES_ACCESS_MODE=ReadWriteMany`.
3. Delete each existing `project-<id>-files` claim once. This is safe because huddle-go data is disposable and nothing is migrated; the next create or launch makes the claim again.

Until step 3 is done for a project, its files claim keeps the old mode and
class, and the mismatch error stays in place.

| setting | environment | default |
|---|---|---|
| on or off | `HUDDLE_VOLUMES_ENABLED` | `false` |
| files class | `HUDDLE_VOLUMES_FILES_STORAGE_CLASS` | `nfs` (empty also means `nfs`) |
| files access mode | `HUDDLE_VOLUMES_FILES_ACCESS_MODE` | `ReadWriteMany` (or `ReadWriteOnce`) |
| files size | `HUDDLE_VOLUMES_FILES_SIZE` | `5Gi` |
| sessions class | `HUDDLE_VOLUMES_SESSIONS_STORAGE_CLASS` | `longhorn` (empty: the cluster default) |
| sessions access mode | `HUDDLE_VOLUMES_SESSIONS_ACCESS_MODE` | `ReadWriteMany` (or `ReadWriteOnce`) |
| repo workspace class and size | `HUDDLE_REPO_WORKSPACE_CLASS`, `HUDDLE_REPO_WORKSPACE_SIZE` | `longhorn`, `10Gi` |
| sessions size | `HUDDLE_VOLUMES_SESSIONS_SIZE` | `1Gi` |
| namespace | `HUDDLE_AGENTS_NAMESPACE` | empty: the API's own; also where harness pods run (`docs/harness-runtime-kubernetes.md`) |
| files broker URL | `HUDDLE_FILES_BROKER_URL` | empty: the broker is disabled, project delete skips it (IMM-2425, `docs/files-broker.md`) |
| files broker token | `HUDDLE_FILES_TOKEN` | environment only; at least 32 bytes when the URL is set, else `serve` refuses to start |
| public address | `HUDDLE_PUBLIC_URL` | the sign-in link in invitation emails (IMM-2690); empty turns invitation emails off |
| invitation From address | `HUDDLE_INVITE_EMAIL_FROM` | default `rik@immutablesoftware.dev` |
| SES region | `HUDDLE_SES_REGION` | with the two below, turns invitation emails on (`docs/organizations.md`) |
| SES key id, secret | `HUDDLE_SES_ACCESS_KEY_ID`, `HUDDLE_SES_SECRET_ACCESS_KEY` | environment only |

It is off by default, so `serve` and the tests run without a cluster;
switched on, `serve` uses the pod's ServiceAccount and refuses to start
outside a cluster. Off, projects have no storage and create and delete touch
only the database (`serve` logs that once at startup). Dev and prod deploy through
ArgoCD from the Helm charts (`docs/install.md`, `docs/deploy-config.md`).

### Project files

Each project's files live on its `project-<id>-files` claim, which the agent
mounts at `/workspace` and the files broker (`cmd/huddle-files`) mounts too, so
people can browse, view, upload, manage, zip and link them from the project's
Files tab and attach them to a message. `docs/files.md` is the overview (storage
design, limits, the upload Ingress and its host-wide `use-regex` effect, the
broker's knobs and the known limits); `docs/files-broker.md` has the broker and
`docs/sessions.md` the attachments.

## Installing in a cluster

To run huddle on your own Kubernetes cluster with the two Helm charts
(`charts/huddle-platform` and `charts/huddle`), follow
[docs/install.md](docs/install.md): prerequisites, the Secrets to create, the
install commands, an optional ArgoCD setup and a reference of every chart value.

## Running

```sh
go run ./cmd/huddle-go serve
go run ./cmd/huddle-go serve --addr :9090 --log-level debug
HUDDLE_ADDR=:9090 HUDDLE_LOG_LEVEL=debug go run ./cmd/huddle-go serve
```

| setting   | flag          | environment        | default |
|-----------|---------------|--------------------|---------|
| address   | `--addr`      | `HUDDLE_ADDR`      | `:8080` |
| log level | `--log-level` | `HUDDLE_LOG_LEVEL` | `info`  |

The database, admin-sub, Redis and Google OAuth settings are environment
variables (and some, like `--google-client-id`, also flags); see the
[Sign-in](#sign-in-google-oauth) section for the full table.

A flag given on the command line wins over the environment, which wins
over the default. Log levels are `debug`, `info`, `warn` and `error`.

## Development

```sh
go test ./...
go vet ./...
gofmt -l .
```

## Container image

`deploy/api.Dockerfile` builds a static binary into a distroless,
non-root image that runs `huddle-go serve` on port 8080:

```sh
docker build -f deploy/api.Dockerfile -t huddle-go-api .
docker run --rm -p 8080:8080 huddle-go-api
```

On every push to `main`, after `test` and `lint` pass, the `build-api`
step in `.woodpecker.yml` builds it on the cluster's BuildKit daemon and
pushes:

```
192.168.77.10:30500/huddle-go-api:<full 40-character commit sha>
```

There is no moving tag such as `main` or `latest`: a deployment names
the commit it runs. Pull requests run on GitHub Actions only and never push
an image; `pipeline_test.go` pins that Woodpecker has no pull request trigger.

## UI

`ui/` is a SvelteKit PWA served on the same origin as the API, with its
own image (`deploy/ui.Dockerfile`, pushed by `build-ui` as
`192.168.77.10:30500/huddle-go-ui:<sha>`). Its typed API client is generated
from `ui/openapi.json`, which is the output of:

```sh
go run ./cmd/huddle-go openapi > ui/openapi.json
```

`TestCommittedOpenAPISpecIsCurrent` fails when that file is stale, and the
`ui` pipeline step fails when the generated client is. See
[ui/README.md](ui/README.md).

## Licence

AGPL-3.0-only, see [LICENSE](LICENSE). Commercial licences are available from Immutable Software LLC.

Contributions need a signed Contributor License Agreement, see [CLA.md](CLA.md) and [CONTRIBUTING.md](CONTRIBUTING.md).
