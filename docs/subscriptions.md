# Claude subscriptions

A user can connect their own Claude subscription (Pro or Max) so their
sessions can run on it (IMM-2958; epic
IMM-2955). This reverses the earlier "API key only" decision (IMM-2046): a user
signs in to Claude Code in Huddle with their own subscription. Anthropic's
terms may not permit a third-party app to offer Claude.ai sign-in, so users
should read them before use
(https://code.claude.com/docs/en/legal-and-compliance, "Authentication and
credential use"). The credential stays in a per-subscription volume and is
never copied or stored as a secret. API keys remain supported
(`anthropic_api_key` providers).

This page covers signing a subscription in and out (IMM-2961) and the
subscription registry behind it (IMM-2956: the `user_claude_subscriptions`
table, its routes and its volume), described under "The registry" below.

## Signing in (the login relay)

Huddle never sees, stores or refreshes the subscription's credential. Claude
Code's own sign-in does all of that, in a pod whose credential store is the
subscription's volume (`claude-auth-<subscription id>`). The API only relays
the address the sign-in prints and the code the user pastes back.

1. `POST /api/v1/me/subscriptions/{subscriptionID}/login` starts a
   `claude-login` launch running `claude auth login --claudeai`, records the
   start (a first sign-in is `pending_login`) and answers, once the CLI has
   printed it, with `{url, expires_at}`. The user opens the URL in a browser and signs in.
2. The page then shows a code (`code#state`). The user sends it with
   `POST .../login/code` `{code}`. The API writes it to the CLI's stdin and
   answers with the outcome: `{status: "active", account_email, account_org}`
   (the account as `claude auth status --json` reports it; either may be
   empty), or 422 with the CLI's reason.
3. `DELETE .../login` cancels a sign-in: the pod is deleted and the
   cancel is recorded as a failure ("the sign-in was cancelled").

**Statuses.** Only a first sign-in moves the subscription's status:
`pending_login`, then `active` or `error`. A re-login of an `active`
subscription keeps it `active` throughout, since its credential still works
until the CLI replaces it; a success records the new login and account, and
a failure or cancel records the error beside the `active` status. The relay
reports the same events either way (`SubscriptionLoginStore`); which status
results is the registry's rule (IMM-2956).

One code per sign-in: a wrong code fails the sign-in and a new one is needed.
A code the API cannot relay (the harness's stream is gone) ends the sign-in at
once: the pod is deleted, "the code could not be relayed to the sign-in" is
recorded, and the 502 says to start a new one, which may start straight away.
A failure reason, which comes from the CLI's output, is capped at 300
characters after the code is scrubbed from it.
A sign-in nobody finishes ends after ten minutes (`runtime.LoginTimeout`): the
pod's `activeDeadlineSeconds` is 600 and the API stops it at the same time,
recording "the sign-in timed out".

**The code is a secret.** It is relayed and forgotten: no log line, stored row
or answer carries it. The harness scrubs it, and its halves of 8 characters or
more, from the failure reason it reports, and the API scrubs that reason again
before it logs or stores it. The hub logs only `hub: login code relayed` and
the launch id. Tests check every one of these with a positive control.

**Signing out.** `POST .../logout` runs `claude auth logout` against the
volume, which deletes the credential file (and tells Anthropic, best effort),
and answers `{status: "signed_out"}`. A failed sign-out answers 502 and leaves
the status alone, since the credential may still be there.

**Who may.** The routes are `Authenticated` and keyed by the caller's own
subject, as the personal MCP routes are: another user's subscription is 404
(for an Admin too, and also while it is signing in), and every token is
refused.

**One at a time.** A second sign-in or sign-out of a subscription while one
runs is 409. The API's registry refuses it in process (the API runs one
replica), and the driver refuses it across processes: the pod's name is
derived from the subscription id, so a second create fails with
`AlreadyExists` (`runtime.ErrLoginBusy`), also while the previous pod is still
terminating. Another subscription of the same user is not blocked.

**Orphaned pods do not lock a subscription out.** The pod name is the lock,
so a pod a crashed API left would otherwise answer every later start with
409. On `AlreadyExists` the driver reads the pod: if it has ended (Succeeded
or Failed), was created more than `LoginTimeout` ago, or is not a live login
this process started, it is deleted (with its Secret and NetworkPolicy) and
the create retried once. A pod already being deleted, or a live login of
this process, stays 409. The API's startup `Cleanup` also removes every
harness pod a previous process left, login pods included. Because a new login's
pod can take an old one's name, a login's handle owns its pod by uid: a pod
of another uid reads as its own gone, and it deletes only the pod of its uid
and the Secret and NetworkPolicy that pod owns. A Secret or NetworkPolicy an
older pod left (garbage collection is asynchronous) is replaced when the new
login creates its own.

## The claude-login launch

`runtime.Spec{LaunchKind: "claude-login", Login: {SubscriptionID, AuthClaim,
Action}}`, Kubernetes driver only (the local driver refuses it), in
`harness/runtime/kube/login.go`:

- **Image and command.** The Claude harness image, in its login mode
  (`HUDDLE_HARNESS_MODE=login`, `HUDDLE_LOGIN_ACTION=login|logout`). It runs
  the CLI bundled with the pinned Agent SDK, not a separate install.
- **Env.** `HUDDLE_HUB_ADDR`, `HUDDLE_LAUNCH_ID`, the mode and action,
  `CLAUDE_CONFIG_DIR=/login/config`, `HOME=/login/home` (both on a 64 MiB
  emptyDir), `CLAUDE_SECURESTORAGE_CONFIG_DIR=/huddle/auth/claude` (the
  volume) and `BROWSER=/bin/false`. The Secret holds only `HUDDLE_HUB_TOKEN`.
  A spec with any `Env` is refused. The CLI gets the harness's env less
  `HUDDLE_HUB_TOKEN`, `CLAUDE_CODE_OAUTH_TOKEN` and every `ANTHROPIC_*`.
- **Reserved.** `CLAUDE_SECURESTORAGE_CONFIG_DIR`, `HUDDLE_HARNESS_MODE` and
  `HUDDLE_LOGIN_ACTION` are reserved for every launch, so a project secret
  cannot point a session's credential store anywhere or turn a session into a
  sign-in.
- **Volumes.** Only the subscription's own claim: `AuthClaim` must be
  `claude-auth-<SubscriptionID>`. The claim is `longhorn`
  ReadWriteMany (IMM-2969). It was `local-path` (IMM-2956), whose PV pinned
  every pod mounting it to the login pod's node; a session also mounts its
  project's sessions volume, on another node, so it never scheduled. Longhorn
  binds Immediately and any node can mount an RWX volume, so no pod is pinned
  and the driver never waits for the claim.
- **Identity.** The login pod runs as the same fixed uid, gid and fsGroup
  as every session pod (`kube.UID`, 10001, with fsGroupChangePolicy
  OnRootMismatch), so the 0600 `.credentials.json` the CLI writes is
  readable and refreshable by the sessions on that subscription.
  `TestLoginPodRunsAsTheSessionUID` pins it. The `agents` admission policy admits a
  claim of that name only on a pod labelled with that subscription
  (`huddle-go/subscription`).
- **Labels.** `huddle-go/project` carries the subscription id (admission needs
  a uuid there); `huddle-go/subscription` the same.
- **Egress.** DNS, the hub and the internet (the token endpoints have no
  fixed addresses): the same egress as an internet-enabled session
  (`InternetRules()`), which is the only shape the admission policy allows.
  No provider, service or cluster egress. The default
  service account with no token.

## Why `CLAUDE_SECURESTORAGE_CONFIG_DIR`

It is undocumented: it moves the CLI's credential file
(`.credentials.json`) out of `CLAUDE_CONFIG_DIR`, so a volume can hold only
the credential, never settings or history (spike IMM-2962). Everything here
depends on it, so `harnesses/claude/src/loginDrift.test.ts` runs the pinned
CLI binary with an env built from nothing, a dead proxy and a fake credential,
and fails if `auth status` stops reading, or `auth logout` stops deleting, the
store it names. An SDK bump that drops the variable fails there, not in
production.

## The wire

`FromHarness.LoginUrl {url}`, `FromHarness.LoginResult {success, error,
account_email, organization_name}` and `ToHarness.LoginCode {code}`
(`docs/harness-contract.md`, *Login mode*). The API checks the URL again (an
https Claude host, an `/oauth/authorize` path) before it serves it.

## Wiring (IMM-2956)

Serve wires the login routes to the registry: `server.ClaudeSubscriptionAPI`
is the `SubscriptionLoginStore` (its `ErrNoSubscription` is the relay's
`ErrSubscriptionNotFound`, so another user's id is 404), and the relay's
volume name is `volumes.ClaudeAuthVolumeName`. Without Kubernetes volumes the
relay stays unwired (503). A failed sign-in is recorded with `MarkError`, which
has no reason column: the reason is shown only in the 422 of the code route. A
first sign-in that fails is `error`; a re-login that fails keeps an active
subscription `active`.

## Admission of the auth volume (IMM-2965)

The API creates and deletes `claude-auth-<uuid>` claims in the agents
namespace, and admission (`huddle-go-api-agents-claims`, in
`charts/huddle-platform/templates/agents-policy.yaml`) admits exactly the shape IMM-2956
makes: labelled `huddle-go/claude-subscription=<the same uuid>` (note: the
claim's label, not the `huddle-go/subscription` label a pod carries), class
`longhorn`, ReadWriteMany alone (a `local-path` or ReadWriteOnce claim is refused), at most 128Mi, and no volumeName, selector
or data source. The class literal is pinned in the policy; to use another
class (reclaim policy Delete), change `HUDDLE_CLAUDE_AUTH_STORAGE_CLASS` and
that literal together and re-apply the policy. The API's startup class check
needs `get` on `storageclasses`: `charts/huddle-platform/templates/api-storageclass-rbac.yaml`
(a ClusterRole holding only that). Both are admin applies, before the API with
IMM-2956 deploys. Tests:
`deploy_authclaim_cel_test.go`.

**Session pods mounting the claim (built by IMM-2958, see "Sessions on a subscription"):** the harness-pods rule
mounts `claude-auth-<uuid>` only when `variables.subscription` is a uuid taken
from the pod's `huddle-go/subscription` label, so a session pod on a
subscription must carry that label and mount that claim (nothing else of the
auth shape). The same rule's other checks (its `huddle-go/project` label,
claims of its own project, the security context) still apply.

## The registry (IMM-2956)

### Login-only: Huddle stores no credential

The database holds a registry, never a credential. The credential lives in a per-subscription volume, `claude-auth-<subscription id>`, written and refreshed only by Claude Code itself. `user_claude_subscriptions` (migration 000083) has no column that could hold one, and a test pins that.

| Column | Meaning |
|---|---|
| `id`, `owner_user_id` | The subscription and its owner (the OIDC subject; cascade on user delete). |
| `name` | Optional, 1-64 characters, unique per user ignoring case. |
| `is_default` | At most one per user, by a partial unique index. The first subscription is the default. |
| `status` | The state of the stored login: `pending_login`, `active`, `signed_out` or `error`. |
| `account_email`, `account_org` | What the login reported, for display only. |
| `login_started_at`, `login_error_at` | A sign-in attempt, recorded apart from the status so a re-login cannot take an active subscription out of service. |
| `created_at`, `last_used_at`, `last_login_at` | `last_used_at` is set by `OpenSubscription`. |

A user has at most 5 subscriptions (`MaxClaudeSubscriptions`); the sixth create is 409.

#### Status transitions

The login relay (IMM-2961) moves these through the `Mark*` methods. Any method may be called in any status; a sign-in attempt never takes an `active` subscription out of service.

| From | `MarkLoginStarted` | `MarkActive` | `MarkError` | `MarkSignedOut` |
|---|---|---|---|---|
| `pending_login`, `signed_out`, `error` | `pending_login`, attempt started | `active` | `error`, attempt failed | `signed_out` |
| `active` | stays `active`, attempt started | `active` (account refreshed) | stays `active`, attempt failed | `signed_out` |

`MarkLoginStarted` sets `login_started_at` and clears `login_error_at`; `MarkError` clears `login_started_at` and sets `login_error_at`; `MarkActive` and `MarkSignedOut` clear both. `MarkActive` records the account and `last_login_at`; `MarkSignedOut` forgets the account. `OpenSubscription` accepts only `active`.

### Volumes

`volumes/claudeauth.go` names and provisions the volume like the project sessions claim: `ClaudeAuthVolumeName(id)` is `claude-auth-<id>`, and `ProvisionClaudeAuth` and `RemoveClaudeAuth` on `*volumes.Kube` are idempotent. The claim is labelled `huddle-go/claude-subscription: <id>`, 64Mi, ReadWriteMany.

**The credential must die with the subscription, so the class must delete.** The default class is `HUDDLE_CLAUDE_AUTH_STORAGE_CLASS`, `longhorn`: its reclaim policy is Delete, so removing the claim removes `.credentials.json`. A Retain class (`nfs`, `replicated`) keeps the credential on disk after the claim is deleted (for `nfs`, under `/data/k8s-nfs/<ns>/claude-auth-<id>/`; see homelab `docs/nfs-storage.md`). At startup the API reads the class and refuses to start when its reclaim policy is not Delete (`volumes.ErrReclaimRetain`, naming `HUDDLE_CLAUDE_AUTH_STORAGE_CLASS`). If the class cannot be read (the API's ServiceAccount has no `get` on StorageClasses) or does not exist, it only logs a warning: the check is then unverified, so confirm the class by hand.

**Why Longhorn RWX (IMM-2969).** The volume was `local-path`, pinned to the node the login pod ran on, so a session pod whose project sessions volume sat on another node was Unschedulable. A Kubernetes Secret was rejected: the CLI rewrites `.credentials.json` on every refresh and the refresh token rotates, so a read-only mount or a per-pod copy breaks refresh and concurrent sessions. Longhorn RWX is served by a share-manager pod over NFSv4: any node mounts it, sessions in different projects share one credential file (the property the IMM-2962 spike relied on), and rename and mkdir are atomic on the server, which is what the CLI's `.credentials.json` rewrite and lock directory need. The class is `ext4` and binds Immediately (create does not wait for Bound). Measured below, RWX is suitable, so no RWO fallback is in use (it would have lost two sessions of one subscription on different nodes at once).

**Existing `local-path` volumes.** A subscription created before IMM-2969 keeps its `local-path` claim, so its sessions stay pinned to the login node and nothing in the UI hints at it. Nothing converts the claim in place (a copy would hold a rotated refresh token, so it is never copied), and `ProvisionClaudeAuth` refuses it as `ErrClaimMismatch`. Dev and prod data are disposable: delete each existing subscription, add it again, then sign in.

**Rollout order.** Merge, then wait for the chart version to publish. The policy is in the huddle-platform chart (`charts/huddle-platform/templates/agents-policy.yaml`), so a cluster admin applies a change by syncing `huddle-platform-dev` in ArgoCD; for prod, the admin syncs `huddle-platform-prod` at the prod deploy. Adding a subscription fails for the minutes in between (admission refuses the new class until the policy is applied); existing subscriptions and sessions are unaffected.

**File ownership and atomicity, measured 2026-12-03.** A probe made a fresh 64Mi `longhorn` ReadWriteMany claim and ran two pods on different nodes (required anti-affinity) as uid and gid 10001 with fsGroup 10001. From both pods: the volume root is `drwxrwxrwx 0 0`, because the Longhorn share-manager exports it world-writable (0777); write plus rename of `.credentials.json` worked; mkdir and rmdir of a lock directory worked; the claim was Bound at 64Mi. The kubelet's `fsGroup` does NOT apply to this volume (the driver's `fsGroupPolicy` is `ReadWriteOnceWithFSType`), and it is not needed: access comes from the 0777 export. The pods still run as one uid (`TestSubscriptionPodMountsItsAuthVolume`), which keeps the files readable if the class ever changes.

NFSv4 limits to know: attribute caching across nodes means a session can briefly see a stale view of a file another node just rewrote; a client that dies holding the CLI's lock directory leaves it stale; and the share-manager is a single pod per volume, with `rwx-volume-fast-failover` false, so failover when its node fails is slow (sessions on the subscription hang or fail meanwhile).

Create stores the row (under the user's lock, after the cap and name checks) and then provisions the volume in the same transaction, so a refused create provisions nothing and a volume that cannot be made leaves no row. Delete checks ownership, removes the volume, then the row, so a volume that cannot be removed leaves the row for a retry. Volumes need `HUDDLE_VOLUMES_ENABLED`; without it create and delete are 503 (delete keeps the row rather than orphaning a volume).

**Volumes are never copied or snapshotted.** Claude Code rotates the refresh token as it uses it. A restored copy holds a token that has since been replaced, and using it burns the refresh chain: the subscription then needs a new login. Exclude `claude-auth-*` claims from any volume backup or snapshot.

### API

All routes are `Authenticated` and keyed by the session subject only, as personal MCP servers are. A project token or any other token is refused (403). Another user's id, for an Organization Owner and the global Admin too, is the same 404 as a missing id.

| Route | Does |
|---|---|
| `GET /api/v1/me/subscriptions` | The caller's subscriptions, oldest first. |
| `POST /api/v1/me/subscriptions` | Creates the row and its volume, status `pending_login`. Body: optional `name`, optional `default`. 422 bad name, 409 duplicate name or the cap of 5, 503 volumes not enabled. |
| `PATCH /api/v1/me/subscriptions/{id}` | `name` (empty clears) and `is_default`. |
| `DELETE /api/v1/me/subscriptions/{id}` | Removes the volume and the row. Deleting the default leaves no default. 503 when volumes are not enabled. |

### For the planner and the relay

On `server.ClaudeSubscriptionAPI`, none a route:

- `OpenSubscription(ctx, ownerSubject, id) (volumeName, error)`: the volume name, only for the owner and only when the status is `active` (a re-login in progress or failed does not change that). It records `last_used_at`. `ErrNoSubscription` for another user's or a missing id, `ErrSubscriptionNotActive` for the owner's own subscription in any other status. The ownership check is inside it.
- `MarkLoginStarted`, `MarkActive(email, org)`, `MarkSignedOut`, `MarkError`, each `(ctx, ownerSubject, id, ...)`, each owner-scoped, `ErrNoSubscription` otherwise. The transitions are in the table above.

## The UI (IMM-2957)

Account > Subscriptions is `/account/subscriptions` (menu entry between Connections and Tokens;
`PersonalSubscriptions.svelte`, client `ui/src/lib/api/subscriptions.ts`). The list shows each subscription's name,
account email, status (text plus a shape, never colour alone) and default, with Sign in (again), Make default, Rename
(empty clears), Sign out and Delete (both confirm). It says "Private to you".

**Add Claude subscription** and **Sign in again** share `SubscriptionSignIn.svelte`, built on `ConfirmDialog`:

1. An optional name, then **Sign in with Claude**: creates the subscription (once; a retry reuses it), calls
   `POST .../login` and opens the answered address in a new tab. A phone browser may refuse a window opened after
   a request, so the dialog also shows an "Open the Claude sign-in page" link.
2. The field "Paste the code shown after you sign in" and a **Paste** button (`navigator.clipboard.readText`; a refusal or
   a missing API shows a hint to long-press and paste). Finish sends `code#state` to `POST .../login/code`.
3. Success shows the account email; 422 shows the relay's reason and offers Try again (a new sign-in on the same
   subscription: one code per sign-in); 409 offers Cancel the running sign-in (`DELETE .../login`) and Try again; 404
   and 504 have their own text.

All state lives in the component while it is mounted, so switching to the sign-in tab and back changes nothing.
**The code** lives only in the field and the request body: it is cleared the moment it is sent, the field has no
`name`, the form's submit is `preventDefault`ed (a GET would put it in the address), and it is in no storage, error
text or log. Closing the dialog while a sign-in runs (Cancel, Escape, the scrim) sends `DELETE .../login`, and a
sign-in that answers after the dialog closed is cancelled too.

Tests: `PersonalSubscriptions.test.ts`, `SubscriptionSignIn.test.ts` (inspects storage, the address and the page after a
paste), `subscriptions.test.ts`, and `ui/scripts/subscriptions-browser.mjs` (a Chromium probe at 1280 and 390 px against
`TestSubscriptionsProofServer`: the real router and the real login relay with the launcher stubbed at the hub seam; the
registry is an in-memory stand-in with the real wire types, because the real one needs Postgres and volumes).

## Sessions on a subscription (IMM-2958)

A session can run on its starter's own subscription. The credential is never
read by the API: the pod mounts the subscription's volume and Claude Code reads
and refreshes the login in it.

**Choosing it.** `POST .../conversations` takes `subscription_id` with a Claude
`model` (an alias such as `sonnet` or `opus`, or a name starting `claude-`, with
an optional `[1m]`), never with `provider_id` (422). Only the owner can choose
it: another user's id is 404, like an unknown one, and a subscription that is
not `active` is 409 ("sign in again"). The session row has `subscription_id`
(migration 000084, `ON DELETE SET NULL`), no `provider_id`, and the provider
name "Claude subscription". A conversation keeps its subscription and model:
changing the model, redirecting a message or sending a temperature is refused (a
session on a provider can be switched onto a subscription once, see IMM-2968 below).
Sub-agents run on the parent's subscription (a request that names a provider is
refused).

**Provider restrictions.** A project with no provider restriction allows a
subscription. A project that restricts its providers to a list with no
Anthropic (`anthropic_api_key`) provider in it, or to an empty list, refuses
one: 409 on a create and on a resume ("none of them is Anthropic"). Only the
project has such a restriction today; there is no organization-level one. The
model check stays the Claude aliases.

**Every launch re-reads it.** A create and every resume call `OpenSubscription`
for the owner, so a subscription signed out since refuses the launch (409 "not
signed in"). A subscription that was deleted leaves the session with neither a
subscription nor a provider (`ON DELETE SET NULL`), which reads as a deleted
provider: the resume is 409 "the conversation's provider has been deleted (or its Claude
subscription), so it cannot be resumed". There is no fallback to a provider or an API key.

**The env.** The plan sets `CLAUDE_SECURESTORAGE_CONFIG_DIR` (the mount),
`HUDDLE_PROVIDER=subscription` and `HUDDLE_MODEL`, and no API key, base URL or
OAuth variable. The names that may never reach a subscription launch are a
pattern, in Go (`runtime.SubscriptionEnvWithheld`) and in the harness
(`subscriptionWithheld`): `ANTHROPIC_*`, `CLAUDE_CODE_USE_*`,
`CLAUDE_CODE_SKIP_*_AUTH`, `CLAUDE_CODE_OAUTH_*` and
`AWS_BEARER_TOKEN_BEDROCK`; `CLAUDE_SECURESTORAGE_CONFIG_DIR` is not one. Both
read `harness/runtime/testdata/subscription-env.json` in their tests, so the two
cannot drift. At launch the whole merged env, project secrets included, is
stripped; the driver refuses such an env, drops it from the pod's Secret again,
and the harness's `sdkEnv` drops it a third time and refuses to start with no
credential store. A project secret cannot be named `ANTHROPIC_*` or `CLAUDE_*`
(`validateSecretName` reserves those prefixes), but `AWS_BEARER_TOKEN_BEDROCK`
is not reserved there, so that one is kept out only by this strip.
`.claude/settings.json` `apiKeyHelper` and `env` are not covered by the env
strip, and need not be: the harness runs the SDK with `settingSources: []`, so
no settings file (user, project or local) is read at all.

**The pod.** `runtime.Spec.SubscriptionID` makes the driver label the pod
`huddle-go/subscription=<id>`, mount `claude-auth-<id>` read-write at
`/huddle/auth/claude` and set the credential store variable itself (the name is
reserved for specs). That is exactly what the admission rule asks of a pod that
mounts the claim; `deploy_subscription_cel_test.go` evaluates the live rule (dev
and prod) on the driver's real pod and network policy.

**Egress.** A subscription launch gets what an API-key launch gets: its hosts'
resolved addresses as provider blocks on port 443, and nothing wider. The hosts
are `SubscriptionHosts`, read statically from the bundled CLI (0.3.322):
`api.anthropic.com` (inference, profile, roles) and `platform.claude.com` (the
OAuth token endpoint that refreshes the login). Each launch resolves them
through the same `LaunchEgress` as a provider's address, with the same limits
(at most 16 addresses per host, public addresses only), and passes them as
`ProviderEgress`. A host that resolves to more refuses the launch (422); it does
not fall back to the internet. The project's internet toggle keeps its own
meaning, and a live network update does not force it. As for a provider, the
answers are those of the API at launch, and a host whose DNS rotates beyond
them is dropped. Telemetry and the MCP proxy hosts are not allowed, and the CLI
copes with their calls failing. (The login pod's own egress is the internet
rule, and unchanged.)

**The credential is readable by the agent.** The login (the access and refresh
token) is a file in the mounted volume. The harness denies Read, Grep and Glob
that folder (`permissions.deny` through the SDK's flag settings), which stops the
model's file tools and nothing else: the agent can still read it with its Bash
tool. So the agent in the session, and with it any participant the owner shares
the session with and any prompt injection that reaches it, can reach the
credential. **Sharing is a trust decision**: share only with people you would
hand the login to. The share route's OpenAPI text says the same.

**The account metadata.** The CLI keeps the account (`oauthAccount`: email and
organization) in its global config, `$CLAUDE_CONFIG_DIR/.claude.json`, which is
the project's shared sessions volume. The login pod keeps its copy in a
throwaway directory. Whether a session pod's CLI writes one into the shared
file is **unverified**: the bundled CLI was only read, not run, and the code
found updates an existing `oauthAccount` and does not obviously create one.
So the harness removes the key (`scrubAccountMetadata`) at start, every 30
seconds and at exit, for subscription launches only. It takes the CLI's own
lock on the file (the CLI writes it under `lockfilePath: <file>.lock`, a
directory made with mkdir), and re-reads the file just before its rename and
gives up if it changed. The window that remains: a CLI version that writes
without that lock, or a write landing between the final comparison and the
rename, can have its write replaced; and the account can be on disk for up to 30
seconds after the CLI writes it. This narrows the exposure and does not close
it; the owner's live check (IMM-2960) should look at the file.

**Other participants.** Only the owner resumes. A message from anyone else is
403 unless the owner opted the session in with
`PUT .../conversations/{id}/subscription-share` (`DELETE` removes it; the
`session_subscription_shares` table mirrors `session_personal_mcp`). Both are
owner-only and 409 for a session on a provider. A share is for people: a
project token (`token:`) never messages a subscription conversation, shared or
not.

**Failures during a run.** A provider error that says the login no longer works
marks the subscription `signed_out` and raises `subscription_signed_out`. That
is the SDK's `authentication_*` error kind or one of the CLI's specific
messages ("OAuth token has expired", "OAuth token has been revoked", "Invalid
authentication credentials"); a bare 401 or "/login" in some text is not enough.
The mark is skipped when the subscription was signed in again after the run
began (`last_login_at`), and the notice is raised only once the mark has
succeeded, so a failed write is tried again by the next error. A plan limit
(`rate_limit`, 429, "usage limit", "5-hour limit", "weekly limit") raises
`subscription_limit` ("Subscription limit reached", with the reset time when
the error carries one); a context or output limit is the request's and is not
one. Each notice is raised once per run. The pod-quota wait is about Kubernetes,
not the plan, so it is not reused. The session itself is not retried
automatically.

## The picker and the personal default (IMM-2959)

**Choices.** `GET .../projects/{projectID}/providers` also lists, in
`subscriptions`, the caller's own subscriptions (`server/projectchoices.go`,
`subscriptionChoices`): each is `{id, name, models, default}`, where `name` is the
picker label ("My Claude subscription: work", or "My Claude subscription" with no
name; never the account email) and `models` is `SubscriptionModels`, the CLI's
aliases `sonnet`, `opus` and `haiku` (a test pins that each passes
`SubscriptionEnv`). Only `active` rows of the caller are listed (every query is
keyed by the owner, so another user's never appear). The list is empty, never
null, for a project token, a server with no registry, and a project whose allowed
providers exclude Anthropic: it reads the same `subscriptionAllowed` the launch
reads, so the picker never offers a launch that would be 409.

**The personal default.** The user setting `launch_on_subscription` (`/me/settings`,
migration 000085, off by default, `docs/user-settings.md`; the switch "Launch my
sessions on my subscription by default" sits under Account, Subscriptions). With it
on, and a default subscription (`is_default`) that is among the choices (so active
and allowed in this project), the subscription decides ahead of the project,
organization and install defaults: `default_source` is `subscription` ("your
subscription"), `default_subscription` is `{subscription_id, model}` with model
`sonnet`, and `default` still holds what the tiers give, the provider launch it
falls back to. A create that names no `provider_id`, `model` or `subscription_id`
does the same (`resolveChoice`), so what GET shows is what a create does. Any other
case falls through to the tiers: setting off, never saved, default signed out,
default not set, project restricted without Anthropic.

**Workflow steps (IMM-3175).** A step with no profile model resolves its provider
the same way, for the person who started the run: the engine runs on its own
context, which has no login session, so `subscriptionChoices` takes the user id
explicitly (`resolveChoice` passes the step's `StartedBy`) instead of reading it
from the context. The starter's default subscription therefore decides a step
when their setting is on, the subscription is active and the project allows
Anthropic; any other case falls through to the project, organization or install
provider default, as before. Every launch re-reads the subscription, so one that
has signed out since refuses the step with its reason and fails the run. A step
whose profile names a model keeps the profile's provider. HTTP callers are
unchanged (a project token still gets no subscription).

**Why a project default cannot be a subscription.** A subscription belongs to one
user, while a project's default applies to everyone who starts a session there,
so a project, organization or install default naming one would run other people's
sessions on someone's plan. The per-user setting above is the way.

**New Session.** `NewSession.svelte` lists the subscriptions in the provider select
after the providers (value `subscription:<id>`); choosing one narrows the model
select to its Claude models, hides nothing else, takes no temperature (as the
server), and the create sends `subscription_id` and no `provider_id`. A session on
one shows the subscription's name (never the email) in the context button's title
and the Context dialog; another user's or a signed-out one shows "Claude
subscription". Its model cannot be changed, so the change-model link is not offered.

**The probe.** `ui/scripts/subscription-picker-browser.mjs` drives Chromium at 390 px
against `TestSubscriptionPickerProofServer` (the real session API with the session
tests' in-memory store and a fake launcher; stand-ins for `/me`, the projects list
and `/me/settings`). It starts a session through the form and reads the planned pod
env server-side: the mount, `HUDDLE_PROVIDER=subscription`, no API key, base URL or
OAuth token, and the Anthropic egress. Not in CI (no browser there).

## Switching a running session onto a subscription (IMM-2968)

`PUT .../conversations/{conversationID}/model` (the route that changes a session's
provider and model) also takes `subscription_id` with a `model` of
`SubscriptionModels` (`sonnet`, `opus`, `haiku`), never with `provider_id` (422).
It is not a parallel mechanism: the same write (`ChangeSessionModel`, which now also
sets `sessions.subscription_id`, leaves `provider_id` NULL and only touches a row
with no subscription), the same audit row and `model_changed` notice, and the same
restart of a session whose harness is up (Stop, write, reopen). The pod is not
started by the request: the next message resumes through IMM-2958's plan (mount,
`huddle-go/subscription` label, narrow Anthropic egress, every key route stripped),
on the same SDK session, so the history comes with it.

Checks, in this order so that nothing leaks: only the session's owner (`created_by`;
a participant, another user or a project token is 403 or 404), then a conversation
already on a subscription (422, it keeps it), then no turn (409 for `running` and
`queued`; `idle`, `interrupted` and `stopped` switch, the statuses the SQL fence
admits), then the source (422 unless the session's current provider is an
`anthropic_api_key` one: "Only a session on an Anthropic provider can move to your
subscription"), then the choice as a create makes it (another user's subscription
404, one not signed in 409, a model outside `SubscriptionModels` 422, and
`subscriptionAllowed`: a project whose allowed providers have no Anthropic one 409).
The status is read again just before the restart stops a live harness. That narrows
the race and does not close it: a turn that starts between the re-read and the Stop
can still be stopped. The write is fenced in SQL, so no half-written row results.

**Why only an Anthropic provider.** The harness resumes the transcript unchanged and
Anthropic rejects thinking blocks it did not sign, so a history written through
Ollama, DeepSeek, an OpenAI-compatible endpoint or LiteLLM may fail its first reply
on the subscription, and the switch cannot be undone. The session's own history is
not guaranteed to continue even from an Anthropic provider: if the next reply fails,
start a new session on the subscription. `GET .../providers` serves `anthropic` (a
bool per provider, not the kind) for the UI.

From then on it is a subscription session in every respect, so participants fall
under the share gate. Switching back to a provider stays refused (422); that is an
owner decision to revisit only on request.

**Live check.** Not done in IMM-2968 (its tests use fakes). IMM-2960 carries it: the
owner switches an Anthropic-key session onto their subscription and gets a reply.

The UI lists the caller's subscriptions (the `subscriptions` of `GET .../providers`)
after the providers in the change-model menu of `ChangeModel.svelte`, for the owner
of a session on an Anthropic provider with no turn running only. It asks first and
says plainly that it cannot be undone and that, if the next reply fails, the way on
is a new session on the subscription.

## Known limits

Three follow-ups from the IMM-2956 review, left as they are:

- **A delete during a live sign-in leaves the login pod running** until its
  10 minute cap (`runtime.LoginTimeout`). The volume is removed once the login
  pod ends, because an in-use claim sits Terminating until then.
- **A delete does not revoke the refresh token at Anthropic.** Removing the
  volume deletes Huddle's only copy; the token is not revoked at Anthropic.
  Signing out first (`POST .../logout`, which tells Anthropic on a best-effort
  basis) is the way to revoke it.
- **A very fast failure no longer leaves a stale "started" marker (the race
  is closed).** `begin` records `MarkLoginStarted` before it launches the
  pod, so a watcher's `MarkError` for an instant failure always lands after
  the start and is kept. If the launch itself fails, `begin` overwrites the
  marker with `MarkError`, so a failed launch never looks like a sign-in in
  progress. A busy launch (`ErrLoginBusy`, which is also reported for a pod
  still terminating, with no login running) leaves the row unchanged: `begin`
  reads the status and attempt timestamps before the mark and writes them
  back, but only while `login_started_at` is still the value it wrote, so a
  login that really started meanwhile is kept. A new sign-in resets the marker rather than clearing it; it
  clears when that attempt ends, or at once on sign-out.
