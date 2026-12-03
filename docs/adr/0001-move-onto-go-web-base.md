# ADR 0001: Moving huddle-go onto go-web-base core

> Note (IMM-2199): this ADR was written when sessions were called conversations, and keeps that word as a record. The current docs say session (`docs/sessions.md`).

Status: Accepted 2026-11-17. The owner confirmed prod holds no real data and answered D1 to D4 (section 7). Decision record IMM-2279, first step of IMM-2080 (parent IMM-2082).

Status note 2026-11-17: IMM-2286 and IMM-2287 landed as one change (#186), as 6.2 expected; `server/specpatch.go` is a workaround for core v0.5.0 lacking `DefaultStatus` and parameters on `Operation`, to delete when core has them.

This ADR settles the move before any code moves. It re-baselines IMM-2280 to IMM-2293 against `main` at `5756861` (after Phase 6, IMM-2237, which is in prod). Those issues were written before Phase 6, so several of their premises are stale; section 8 lists each. Every figure below was measured on that commit, in lines (`wc -l`) unless it says otherwise. Anything not run is marked **unverified**.

## 1. Verdict

**Proceed, but with a different shape from the one the issues assume.** Three findings change the plan (the third is about where prod deploys from):

1. **The authorization guard stays in huddle-go.** Core's guard decides on one domain (`db.Global`) with no route parameters, no tokens and no Own fallback. huddle-go's decides over a project, organization and global chain, from path parameters, headers, bearer tokens and blocked-user state. Making core express that is a rewrite of core's guard, not a hook. The smallest honest hook lets the app supply its own guard (section 3). So the move gives huddle-go core's sign-in, sessions, config, logging, migrations, router and OpenAPI plumbing, and no shared authorization code.
2. **No data moves.** The owner confirmed (2026-11-17) that neither dev nor prod holds data worth keeping. Both databases are dropped and recreated at cutover, migrated through core from empty, so there is no ledger reconciliation, no copy step and no restore. Everyone signs in again and every project token is reissued, including the acme-app client's (IMM-2148), which is an explicit cutover step (section 6.3). The 33 existing migrations need not survive either, so they are squashed into one baseline (D2, decided).
3. **The authorization guard stays in huddle-go** (finding 1) and the premise of IMM-2292 that no prod manifests live in this repo is false (section 6.1).

No evidence says the move should wait. Core was at `core/v0.4.0` (`d94fb5d`, 2026-11-12) when this was written; it is now **`core/v0.5.0`** (`e251f57`), which adds the hooks in section 3. v0.4.0 has what the move needs for sign-in, sessions, Redis, migrations, `Options.Run` and features. What it lacks is the hook set in section 3, which is IMM-2280 and is small (six additive changes). The cost to be honest about: roughly 2,000 lines of huddle-go server and db code are replaced by core (section 2), and about 4,100 (guard, organizations, tokens, users, invitations, blocking, bindings) stay as app code with no sharing gain.

## 2. The gap table

What huddle-go has that core lacks, and where it goes. "Core hook" means IMM-2280. "Agent module" means IMM-2081 (the `features/agent` module, boundary set by IMM-2294). "App" stays in huddle-go. Core's figures are `core/` at `core/v0.4.0` (`d94fb5d`).

| Capability | huddle-go (lines) | Core today | Goes to |
|---|---|---|---|
| Organization domains (`org:<uuid>`), `db.Scope`, the project, organization, global domain chain, global grants only through an Admin binding | `db/rbac.go` 866 (of which `Scope`, `AuthorizeIn`, `authorizeGlobal`, `GrantDomain`), `server/authz.go` 678 | `db.Authorize(e, sub, project, object, action)`: one domain, then Global (`core/db/rbac.go`, 488) | App. The guard is supplied through the **Guard hook**; `Scope` stays in `db/` |
| Route scope from the path: `{projectID}`, `{orgID}` as id or slug, `Huddle-Organization` header, implicit organization, hidden project, canonical id rewrite | in `server/authz.go` and `server/context.go` (196) | `guard.check(ctx, p)`: no route parameters (`core/server/authz.go`, 139) | App, behind the Guard hook, which hands it the route parameters |
| Project bearer tokens (`hgo_` prefix, hashed, last-used touch, role Agent Client or Project Agent Client, never draws on an organization) | `server/token.go` 207, `server/projecttokens.go` 277, `db/project_tokens.go` 161, migration 000012 | none | Middleware hook plus Guard hook; later the agent module (IMM-2296) |
| Own verb fallbacks (`ReadOwn`, `CreateOwn`, handler limits to `created_by`) | `server/permission.go` 279 (`ownVariants`), `server/authz.go`, `server/sessions.go` | none | App, inside the Guard; verbs are registered through `Options.Resources` |
| Users directory (written at every sign-in), user settings | `server/users.go` 280, `server/usersettings.go` 176, `db/` queries, migrations 000013, 000019, `docs/users.md` | none (core keys on the Google `sub` and stores no user row) | App; written from the **OnSignedIn hook** |
| Blocking: sign-in refusal, live-session refusal, 15s refresh, Admin routes | `server/blocked.go` 169, `server/adminusers.go` 391, `db/user_blocks.go` 83, migration 000033 | none | App; sign-in half in the **SignIn hook**, session half in the Guard |
| Invitations (email, converted at sign-in) | `server/invitations.go` 357, migration 000032 | none | App; converted inside the SignIn hook |
| Instance bootstrap (first sign-in Admin when no Admin exists) | `db/bootstrap.go` 81, migration 000029 | `<PREFIX>_ADMIN_SUB` bound at startup only (`db.NewEnforcer`) | App, inside the SignIn hook |
| Open sign-up (admit a subject with no binding, who then creates an organization) | `server/auth.go` 449 (`gate`, 5 steps), `config` `Signup` | refuses any subject with no binding, or binds one role through `OnFirstSignIn`/`DefaultRole` (`core/server/auth.go` `gate`, `firstSignIn`) | **SignIn hook** (core cannot admit an unbound subject today) |
| `CanGrant`, `Bind`, `Unbind`, last-Owner rule, organization delete cascade, default organization | `db/rbac_bindings.go` 305, `db/organizations.go` 107, `server/organizations.go` 769, `server/globalbindings.go` 24 | `db.BindRole` only (global domain) | App, on core's enforcer; needs the **policy lock export** |
| Enforcer wrapper (`Atomically`, SyncedEnforcer) and Casbin adapter | `db/casbin.go` 349, `db/rbac.go` | `core/db/casbin.go` 326 (51 differing lines, among them one behavioural difference: huddle-go bounds every adapter write with `PolicyWriteTimeout`, 5s, via `writeContext` in `db/casbin.go`, so a hung database cannot stall requests while the enforcer holds its lock; core writes with `context.Background()`), plain `casbin.Enforcer` plus an internal lock | Core's adapter replaces it once core gains a write-timeout option (hook 3.5); `Atomically` becomes an app mutex |
| Casbin model and role reconcile | same model string, same "remove stray p rules" reconcile | same | Core |
| Role graph (11 roles with a scope tag) | `db/rbac.go`, `docs/plan-high-level.md` | `app.Options.Roles` (`db.RoleDef`, no scope tag) | App `roles.go`; the scope tag (project, organization, global) stays app code keyed by role name |
| Wire paths under `/api/v1` (`/api/v1/me`, `/api/v1/auth/logout`, `/api/v1/openapi.json`) | `server/router.go` `APIPrefix` | `/me`, `/auth/logout`, `/openapi.json` at the root (`core/server/router.go`, `core/app/app.go`) | **APIPrefix hook**. Not in any child issue. acme-app's client and the UI depend on these paths |
| `/me` with `multiple_organizations` | `server/me.go` 87 | `server.NewMe(roles, log)` | App; core's built-in `/me` is skipped (**SkipBuiltins**) |
| Config (34 `Key*` constants in `config/config.go`; 27 `HUDDLE_*` env vars per manifest) | `config/config.go` 455 | `core/config` 161, plus feature settings (`Installer.String` and friends) | Core for the shared keys; the rest through the **Settings hook** (names must stay `HUDDLE_*`) |
| `logger`, `logging`, `redis` | 42, 200, 171 | copies of these (10, 14, 2 differing lines) | Core, delete |
| Google sign-in, sessions, session middleware | `server/google.go` 161, `session.go` 145, `middleware.go` 122, `auth.go` start and callback | same code with names from `Options` | Core, delete |
| Serve wiring, `connect`, migrations call | `cmd/huddle-go/main.go` 1406, `db/db.go` 94, `server/server.go` 78 | `app.Main` | Core; routes move to `Options.Routes` |
| Harness hub, runtime drivers, state | `harness/` 4,393 (non-test, excluding generated code), `cmd/huddle-go/runtime.go` 115 | none | `Options.Run` for now (IMM-2288); agent module decided by IMM-2294 |
| Conversations, lab, activity, providers, projects, attachments, idempotency, structured output | `server/sessions.go` 1540, `sessionrun.go` 2242, `labrun.go` 1306, `providers.go` 1245, `projects.go` 1135, `activity.go` 644, `sessionattachments.go` 858, `structuredoutput.go` 720, `sessionidempotency.go` 542 and others | none | App now. Conversations and tokens are the agent module's (IMM-2081) |
| Go client | `client/` | none | Stays; its tests are the contract check |

Lines core replaces, summed from the rows above (estimate, about 2,000): `logger` 42, `logging` 200, `redis` 171, `google.go` 161, `session.go` 145, `middleware.go` 122, `server.go` 78, `db/db.go` 94, `db/casbin.go` 349, plus the sign-in start, callback and logout parts of `auth.go` and the router plumbing (about 600 between them, counted by eye, so **unverified**). Lines that stay as app code in the areas the issues name (estimate, about 4,100): `authz.go` 678, `rbac_bindings.go` 305, `organizations.go` 769 and 107, `token.go` 207, `projecttokens.go` 277, `project_tokens.go` 161, `users.go` 280, `usersettings.go` 176, `blocked.go` 169, `adminusers.go` 391, `invitations.go` 357, `bootstrap.go` 81, `user_blocks.go` 83, `me.go` 87. The guard row is the finding that matters: it stays.

## 3. The smallest core hook set (IMM-2280)

Six additive changes (the enforcer one carries two small items: the export and the write timeout) to `app.Options` and `server`, released as one core version, **v0.5.0** (a minor bump, additive, as `v0.3.0` and `v0.4.0` were). An app that sets none of them gets byte-identical behaviour, which is how acme-app is unaffected: acme-app sets none, and core's tests assert it (below).

### 3.1 Guard (replaces the per-route check)

```go
// Options
Guard func(d Deps) server.Guard

// server
type Guard interface {
    Check(ctx context.Context, req GuardRequest) GuardResult
}
type GuardRequest struct {
    Permission server.Permission
    Param      func(name string) string // path parameter, "" when absent
    Method     string
    Path       string // the matched route pattern, e.g. /api/v1/projects/{projectID}
    Header     func(name string) string
    Query      func(name string) string
    // core's unexported sessionLookupFailed(ctx), which
    // turns a session-store failure into 503 instead of 401
    // (the app guard must answer 503 when it is true)
    SessionLookupFailed bool
}
type GuardResult struct {
    Ctx    context.Context   // may carry app notes (resolved project, auth scope, OwnOnly)
    Status int               // 0 lets the request through
    Detail string
    Params map[string]string // path parameters to rewrite before the handler (a slug becomes the canonical id)
}
```

Called from the one place core runs `guard.check` today: `withPermission` (Huma operations) and `setPermission` (plain chi routes) in `core/server/context.go`. When `Guard` is nil, core's own `guard.check` runs, unchanged. When set, it replaces that check for every route, built-ins and feature routes included, so the app's guard must handle Public, Authenticated and global permissions as core's does (huddle-go's already does). `Permission` gains a scope kind (`ScopeGlobal` by default, `ScopeProject`, `ScopeOrganization`) that core's default guard ignores; `Build` refuses a scoped permission when no Guard is set, so a scoped route can never silently fall back to a global check.

`Params` is applied by core after `Check` returns 0 and before the handler: for a Huma operation in `withPermission` (replacing the parameter on the request with `humachi.Unwrap(ctx)` and chi's route context), and for a plain chi route in `setPermission` (the same rewrite on `r`). That is where huddle-go's `setProjectParam` runs today (`server/context.go`). `GuardRequest.SessionLookupFailed` carries what `sessionLookupFailed(ctx)` reports in core; the app guard must answer 503 when it is set, as core's does (`core/server/authz.go`), or an outage reads as signed out.

This one hook carries the org domains, `db.Scope`, the route-scope rules, Own fallbacks, token decisions and the blocked-session check. They are expressible because the app owns the decision and core only supplies the request facts. IMM-2285 then keeps `server/authz.go`'s guard (it loses its session and token plumbing) rather than deleting it.

### 3.2 Middleware (bearer tokens)

```go
Middleware []func(http.Handler) http.Handler // after access log, recovery and the session middleware
```

huddle-go's `bearerMiddleware` (`server/token.go`) goes here. Today it runs before the session middleware and the session middleware skips the cookie when a bearer is present. Order does not matter once the guard is the app's: the guard prefers the token whenever one is on the context and answers 401 for a refused bearer even when a valid cookie is also present. A bearer client sends no cookie, so the only cost is a skipped Redis read that no longer skips. IMM-2287's client tests, including `token_test.go`, are the proof; they must pass unchanged.

### 3.3 SignIn and OnSignedIn (the sign-in gate)

The gate is five steps in huddle-go (`server/auth.go` `gate`): blocked subject refused, then bound subject admitted (converting any pending invitations best effort), then the instance bootstrap claim, then invitation conversion for an unbound subject, then open sign-up admits an unbound subject. Core's gate is one rule: a binding must exist, else `OnFirstSignIn` or `DefaultRole` binds one role, else 403. These do not fit core's sign-in. The two differences that cannot be expressed through `OnFirstSignIn`: the blocked check runs before the binding read for bound subjects too, and open sign-up admits a subject **with no binding at all**, which core refuses by construction.

```go
// Options
SignIn      func(ctx context.Context, id server.Identity) error // nil admits; server.ErrSignInRefused is 403; anything else is 503
OnSignedIn  func(ctx context.Context, id server.Identity)       // after the gate passes, before the session is minted; no error return
```

`SignIn`, when set, **replaces** core's gate (binding check, `OnFirstSignIn`, `DefaultRole`); when nil, core's gate is unchanged. Replacing is smaller than extending: a hook that added steps would still need a way to say "admit without a binding". Core keeps the part that is not policy: the state cookie, PKCE, nonce, ending the previous session, the rbac log line (taken from the hook's result) and the session. `OnSignedIn` has no error return (final in `v0.5.0`), so a failure inside it cannot refuse the sign-in, and core does not log one: the app logs its own failures. It exists so the users directory (`recordUser`) is written only for subjects who got in; writing it inside `SignIn` would store a row for every refused stranger. Both hooks run before the session exists, as `OnFirstSignIn` does.

### 3.4 APIPrefix and SkipBuiltins (the wire contract)

```go
APIPrefix    string   // "/api/v1": prepended to /me, /auth/logout and /openapi.json; /auth/google, its callback and /health stay at the root
SkipBuiltins []string // "me": core does not register its /me, the app registers its own
```

huddle-go serves `/api/v1/me`, `/api/v1/auth/logout` and `/api/v1/openapi.json`, and the browser redirects and `/health` at the root (`server/router.go`). Core serves all of its own at the root. The UI, the Go client and acme-app depend on the huddle-go paths, so they must not move. The `me` body also differs (`multiple_organizations`), so core's handler is skipped and `server/me.go` stays.

### 3.5 Enforcer access (`Deps.Enforcer`, `db.LockOf`)

```go
// app.Deps and app.RunDeps gain
Enforcer *casbin.Enforcer
// db exports the lock core already uses internally
func LockOf(e *casbin.Enforcer) *sync.RWMutex
```

App code that writes bindings (`Bind`, `Unbind`, `CanGrant`'s reads, `RemoveOrganizationBindings`, the bootstrap claim) must hold the same lock core's reads take, or Casbin dies with "concurrent map writes" (the reason huddle-go wraps `SyncedEnforcer` today). `Atomically` (compound changes) becomes an app-level mutex plus `LockOf`.

Also in this change: an adapter write-timeout option, `Options.PolicyWriteTimeout time.Duration` (zero keeps core's current `context.Background()`, so the default is unchanged), applied by core's `CasbinAdapter.writeContext`. huddle-go sets 5s. Without it the move drops a protection the code has today.

### 3.6 Settings

```go
Settings func(i *app.Installer) error // declares app settings with no feature prefix
```

Core has no way to declare an app's own settings except through a feature, whose keys are prefixed with the feature's name. huddle-go has 34 configuration keys, and sets 27 `HUDDLE_*` env vars in each of `deploy/dev/api.yaml` and `deploy/prod/api.yaml` (counted with `grep -c 'name: HUDDLE_'`). A hook that keeps the names unprefixed keeps both manifests unchanged. The alternative, an internal feature per group (`runtime`, `volumes`, `lab`), reproduces some names by accident (`HUDDLE_RUNTIME_DRIVER`) and breaks the others; see D4.

### 3.7 What core's tests must show (IMM-2280 done condition)

1. A test app that sets none of the six behaves byte-identically: the OpenAPI document, the rbac log lines, every status and body of the built-in routes (golden files taken from `v0.4.0` before the change).
2. A test app that sets all of them reproduces huddle-go's decisions: a project route decided in the project, organization and global chain; a token refused on an organization route; a blocked session refused on an Authenticated route; open sign-up admitting an unbound subject; a scoped permission with no Guard failing `Build`.
3. acme-app's own test suite (`go-web-base` consumers are checked by bumping acme-app in a scratch branch) passes unchanged on `v0.5.0`. **Unverified:** nothing here has run; this is the plan.

Mutate each new condition once and report each kill's shape (assertion, timeout or throw), as the repo's verification rules require.

## 4. Migrations ledger: dev and prod

**State today.** huddle-go's ledger is `public.goose_db_version` (versions 1 to 33, `db/migrations`). Core owns that table name for its own migrations (`db.CoreTable`) and runs the app's in `goose_app_version` (`Options.Migrations`). Core's one migration, `000001_create_casbin_rule.sql`, is byte-identical to huddle-go's `000001` (checked with `diff`).

**The decision.** Both databases are dropped and recreated at cutover (owner, 2026-11-17), so there is no old ledger to reconcile. On a fresh database core creates `goose_db_version` and `casbin_rule`, then the app's migrations create everything else in `goose_app_version`. No one-off step, no hook. Dev does this at the IMM-2281 merge (its deploy recreates the database; see 6.2), prod at the cutover.

**Squash the 33 migrations into one baseline? Decided: yes (D2).** With no database carrying the old history, 33 files exist only to rebuild one schema. A single `000001_baseline.sql` in the app's filesystem (app ledger, so it does not collide with core's version 1) is the schema as of 000033 minus `casbin_rule`. Cost: the down migrations and per-change history leave the tree (git keeps them), and the baseline must be proven equal to today's schema. The proof is the one IMM-2281 already has as its done condition: dump the schema of a database migrated by the old 33 files and of one migrated by the baseline and diff them, expecting empty. **Unverified:** nothing has run. Keeping the 33 is the alternative: no proof needed, `000002` to `000033` as is. Either way new migrations number on from there.

**Casbin rows.** A fresh database has the role definitions written at first start from the app's `Options.Roles`; the same permission strings must result as today's, which IMM-2284 and IMM-2285 prove by comparing the permission set of every one of the 11 roles before and after.

## 5. Sessions, live work and tokens at the cutover

**Sessions.** Everyone signs in again. With `CookiePrefix: "huddle"` the cookie names and Redis keys match today's, so a stale session could still resolve to a user whose bindings no longer exist. So the cutover recreates Redis (dev and prod run it without persistence, so deleting its pod does it) rather than relying on a new prefix. The first sign-in on an empty database is the instance bootstrap (first sign-in becomes Admin) or `HUDDLE_ADMIN_SUB`.

**Live conversations.** Dropped with the database. A deploy already restarts the API pod, which holds the run goroutines and harness hub; with the database gone nothing is left to interrupt. Pick a moment with nothing running anyway, because harness pods in the agents namespaces are not in the database (D3 asks when).

**Project tokens.** All reissued. The `project_tokens` table is recreated empty, so every token stops working at cutover, including acme-app's model-call client (IMM-2148). Reissue it as a cutover step and deliver the new token to acme-app before the smoke check (6.3). Until it is delivered, acme-app's model calls fail with 401.

## 6. Order of work, cutover and rollback

### 6.1 Where huddle-go-prod is deployed from

From this repository, not from homelab. `deploy/prod/` holds the manifests and `.woodpecker.yml` has the `deploy-prod` step: it runs only on a **manual** event for `main`, takes the run's commit SHA, refuses to start unless `huddle-go-api`, `huddle-go-ui` and `huddle-go-harness-claude` with that SHA are already in the registry (`192.168.77.10:30500`), applies `api.yaml`, `ui.yaml` and `ingress.yaml` to namespace `huddle-go-prod` as `huddle-go-prod-deployer` (token in the repo secret `huddle_go_prod_deployer_token`, manual event only), waits for both rollouts and checks `/health` and `/` for 200. `deploy/prod/README.md` is the runbook; the one-time admin applies are outside CI. A search of `/path/to/homelab` for `huddle-go-prod` finds only an unrelated mention of the repository in `docs/ci-caching.md`. **IMM-2292's premise ("No prod manifests live in the huddle-go repo") is false.** Nothing here touched the cluster; this was read from the repository only.

### 6.2 The order

**Revised 2026-11-17 (IMM-2080).** The first version of this section put sign-in (2283) and the enforcer (2285) before the entrypoint (2286), with config (2282) first of all. Building IMM-2282's config half showed that order cannot work, and reading core `v0.5.0` shows the opposite order, adopt `app.NewRootCmd` first, does not work either. What the source says (`core/app/app.go` at `core/v0.5.0`, `e251f57`):

- `Options.Settings` runs only in `newInstallation`, which is reached only from `NewRootCmd` and `OpenAPISpec`. Its values are read back through the `Installer`. huddle-go imports no `core/app` today; its own root, `serve` and `config.Load` in `cmd/huddle-go/main.go` do not see the hook, and 24 files import the typed 34-field `config.Config`. So the config remainder cannot land before the root is adopted.
- `NewRootCmd` requires `Name`, `EnvPrefix`, `CookiePrefix` and `Roles`, and its `serve` builds everything itself: core's migrations and ledger (`db.Migrate`), core's `*casbin.Enforcer` through `db.NewEnforcer` (which reconciles the `p` rules to `Options.Roles` and deletes any other), core's Redis stores, `server.NewAuth` with the `SignIn` and `OnSignedIn` hooks applied, and core's `server.Router`, handed to `Options.Routes`.
- So adopting the root first cannot be done "with the hooks wired to the existing code, then replaced piece by piece". Core's `serve` replaces the enforcer (huddle-go's `db.Enforcer` embeds `*casbin.SyncedEnforcer`, a different type, and its `CasbinAuthorizer` takes a `db.Scope` where core's `Authorize` takes strings), the Auth and the router all at once, and `Routes` receives core's `*server.Router` while every `register*` function in `cmd/huddle-go/main.go` takes huddle-go's own. Two enforcers reconciling one `casbin_rule` table to two role graphs is not an option either. The root adoption would be one change touching config, sessions, sign-in, enforcer, migrations and every route.
- But the pieces are public. `db.Migrate` with `db.CoreMigration()` and an app `db.Migration`, `db.NewEnforcer` with `db.LockOf` and `db.WithPolicyWriteTimeout`, `server.NewRouter(...).WithGuard(...).WithMiddleware(...).WithOpenAPIPath(...)`, `server.NewAuth(...).WithSignIn(...)` and `redis.NewStore` are all exported and are exactly what core's `connect` and `newRouter` call. The hook fields on `app.Options` are thin wiring over them. huddle-go can therefore move onto them one at a time, inside its own entrypoint, and adopt `NewRootCmd` last, when only config, the lifecycle and `Options` wiring are left.

acme-app put its entrypoint first (IMM-2114 rendered the template and retired the old entrypoint, ADR 0010) because it was a rewrite with no data and no old behaviour to keep. huddle-go has a 1410-line `main.go`, a 678-line guard and a 34-key config that the live dev deployment runs, and `main` deploys to dev on every merge, so the shape differs.

The order:

1. **IMM-2279** this ADR. **IMM-2280** core hooks, tag `core/v0.5.0`: both done. Core is now `v0.5.0`; huddle-go's `go.mod` is still at `v0.4.0` and the first issue below that needs a `v0.5.0` symbol bumps it.
2. **IMM-2282** (logger, logging, redis from core, PR #181) is done and closed. Its config half moves to IMM-2288.
3. **IMM-2281** migrations (in flight) and **IMM-2284** roles (done, PR #182), independent of each other. 2281: huddle-go's own `connect` calls `db.Migrate(ctx, dsn, db.CoreMigration(), appMigration)`, with the squashed baseline (D2) as the app migration in `goose_app_version`. Core's table is `goose_db_version`, the name huddle-go's ledger uses today, so dev's database is dropped and recreated when it merges (decided, nothing to keep). 2284: the role graph and resources in the `Options.Roles` and `Options.Resources` shape (`db.RoleDef`), still loaded by huddle-go's own enforcer until 2285. 2281 fits as scoped.
4. **IMM-2285** the enforcer on core, in huddle-go's own entrypoint: `db.NewEnforcer` with 2284's roles and a 5s `WithPolicyWriteTimeout` replaces `db/casbin.go` and the enforcer in `db/rbac.go`; **every** app policy read and write holds `db.LockOf`: reads take the `RLock`, writes the `Lock`. Core's enforcer is a plain `*casbin.Enforcer`, which is not safe for a read alongside a write, and a `SyncedEnforcer` wrapper would not help because its mutex is separate from `LockOf`'s. That covers the roughly 20 direct enforcer calls across `db/rbac.go`, `db/rbac_bindings.go` and `db/user_blocks.go` and the 14 `Atomically` sites, not only the binding writes. It no longer waits for sign-in. It now owns the instance bootstrap claim that `db.NewEnforcer` records today when `HUDDLE_ADMIN_SUB` is set (core's does not), and the claim refuses while any global Admin binding exists (section 10). Needs 2284.
5. **IMM-2286** the core router and the management routes, still under huddle-go's own `serve`: `server.NewRouter` with `WithGuard` (the app guard, section 3.1), `WithMiddleware` (bearer tokens), `WithOpenAPIPath` (`/api/v1`) replaces `server/router.go`; huddle-go's existing auth handlers are registered on it unchanged for now, and `/me` stays app code. huddle-go's `server` package is a fork of core's, so this retypes every `Register` and `Permission` call, and 2286 and 2287 are **likely one change**. Core's session middleware has no bearer skip and runs before `Middleware`, so the app Guard must prefer the bearer principal over a session cookie. Needs 2285. Then **IMM-2287** the conversation, lab and activity routes. 2287 and 2283 are independent of each other. Splitting the groups across 2286 and 2287 needs a bridge (a handler mounted with `server.RegisterHandler`) that **has not been tried**, and it has costs: bridged operations are missing from core's generated spec, both routers would serve `/api/v1/openapi.json`, and the legacy router's access log, recovery and session middleware would run a second time. So "`ui/openapi.json` unchanged" holds only if 2286 and 2287 land together.
6. **IMM-2283** sign-in, sessions, `/me`, logout: huddle-go's `server/auth.go`, `google.go` and `session.go` are replaced by `server.NewAuth` with `WithSignIn(gate, recordUser)` in huddle-go's own `connect`. Needs 2286 (core's logout is a Huma operation registered on core's router) and 2280. Cookie names and Redis prefixes do not change.
7. **IMM-2288** (retitled) adopt `app.NewRootCmd`: huddle-go's `main.go`, `serve`, `connect` and `config.Load` become `app.Main(Options{...})` with `Name`, `EnvPrefix` `HUDDLE`, `CookiePrefix` `huddle`, the roles, `Settings` declaring the 34 keys unprefixed (D4), `SignIn`, `OnSignedIn`, `Guard`, `Middleware`, `APIPrefix`, `SkipBuiltins` for `/me`, and `Run` for the harness hub, lab, conversations and the blocked-users refresh. By then each of those is already a function of the shape the hook wants, so this change moves wiring and deletes `cmd/huddle-go/main.go` and `config/`. This is where the config remainder of 2282 lands. Whether the hub must listen before `Routes` runs is settled here (section 10). Needs 2287, 2283 and 2281.
8. **IMM-2291** dev rehearsal (needs 2287 and 2288, the whole server), then **IMM-2292** prod cutover. **IMM-2289, 2290** UI package and pipeline and **IMM-2293** Copier answers file come after the cutover (D3), each blocked by 2292.

Linear blocks edges, after the change: 2279 blocks 2281, 2284; 2280 blocks 2283, 2285, 2296; 2284 blocks 2285; 2285 blocks 2286; 2286 blocks 2287, 2283 and 2289; 2287, 2283 and 2281 block 2288; 2287 and 2288 block 2291; 2291 blocks 2292; 2292 blocks 2289, 2290 and 2293. Removed: 2282 blocks 2283 and 2286; 2281 blocks 2283; 2283 blocks 2285; 2286 blocks 2288; 2290 blocks 2291. Added: 2286 blocks 2283; 2287, 2283 and 2281 block 2288; 2287 and 2288 block 2291; 2292 blocks 2289 and 2290.

Each step is meant to leave `main` deployable because each runs under huddle-go's own entrypoint with every `HUDDLE_*` name unchanged. That is a goal, not a measurement: 2286 and 2287 are likely one large change, and the `ui/openapi.json` claim depends on them landing together (above); only step 3 (2281) needs the dev database dropped and recreated, which is already decided. Each merge to `main` deploys **dev** (`deploy-dev`, push-triggered); prod is not touched until a human fires `deploy-prod`, so the staging is real on dev and the prod cutover is one deploy of the final commit. Rules while this runs: new migrations go into the app migrations directory as the next number; nobody renumbers.

### 6.3 Cutover

1. Dev has run the final commit for the soak in D3 with IMM-2291's client run passed. Dev's database was recreated when IMM-2281 merged, so dev has exercised a from-empty migrate on every deploy since.
2. Record the previous commit SHA (the rollback target) in the IMM-2292 issue.
3. Choose a moment with no turn in flight (check Activity).
4. Drop and recreate the prod database and recreate Redis. (Owner or an admin session does this; agents never run kubectl against prod.)
5. Fire `deploy-prod` at the final `main` commit. The image migrates from empty through core and the app.

   > **Note (2026-11-26, IMM-2827):** `deploy-prod` now deploys the latest build that reached dev, not the commit a run is started on. Fire it with `DEPLOY_COMMIT=<final sha>` once that commit's `main` push pipeline has finished deploying to dev, so the run refuses unless that is what goes out (`docs/cutover.md`, Part 4 step 5). The step above is kept as written.
6. Sign in as the owner (the instance bootstrap or `HUDDLE_ADMIN_SUB` makes the first Admin), recreate the organization and project the client uses, and **issue a new project token for acme-app's client (IMM-2148)**. Give it to acme-app (its secret), and restart or reload acme-app so it uses it.
7. Smoke: `/health` and `/` (done by the step), then the Go client with the new token (create conversation, send, `WaitForReply`, `Watch`), then acme-app's model call.

### 6.4 Rollback

Re-fire `deploy-prod` at the recorded previous SHA (its images are in the registry and the step checks), against a fresh database with Redis recreated again. No restore is needed because nothing is kept. A rollback signs everyone out again and invalidates tokens issued by the new build, so reissue acme-app's token a second time, from the old build. Rolling forward after a failed first attempt is the same procedure.

> **Note (2026-11-26, IMM-2827):** `deploy-prod` no longer deploys the commit a run is started on. It deploys the latest build that reached dev (the commit in ConfigMap `huddle-go-image-digests`) and refuses one older than what prod runs unless the manual variable `DEPLOY_COMMIT` names it. So "re-fire at the previous SHA" now means: re-run that SHA's `main` push pipeline so dev records it, then fire `deploy-prod` with `DEPLOY_COMMIT=<previous sha>`; or use the hand path in `deploy/prod/README.md`, "Rolling back". The text above is kept as written.

## 7. Decisions (record)

Decided by Andrew, 2026-11-17 ("go with your recommendations"). There is no data-migration decision: prod holds nothing to keep.

**D1. Authorization guard: `hook`.** The app supplies its guard through the Guard hook (section 3.1). About 700 lines of guard stay in huddle-go; core's own guard is untouched, so acme-app cannot regress. Rejected: `generalise` (rewrite core's guard; revisit when a second app needs organizations).

**D2. Migrations: `squash`.** One baseline migration for a fresh database, proven equal to today's schema by a schema-dump diff (IMM-2281's done condition). Down migrations and per-change history leave the tree (git keeps them). Rejected: `keep` 000002 to 000033.

**D3. Sequence and soak: `split`.** Server first, then a 3-day soak on dev (with at least one real day of use) before the prod cutover. IMM-2289 (UI), IMM-2290 (pipeline) and IMM-2293 (Copier) wait until after the prod cutover, so the cutover diff is server-only and rollback is clean. Rejected: `all`.

**D4. Settings names: `hook`.** The Settings hook (section 3.6), so every `HUDDLE_*` name in the dev and prod manifests stays. Rejected: `rename`.

## 8. Re-baselined issues

Each child issue gets a comment on Linear with the correction in a few lines. Summary of what was wrong:

| Issue | What changed since it was written |
|---|---|
| 2280 | The hook shape ("Options.Scope resolver and Options.TokenAuth") is replaced by sections 3.1 and 3.2. Adds SignIn and OnSignedIn, APIPrefix and SkipBuiltins, Deps.Enforcer and `db.LockOf`, and Settings. `server/authz.go` is 678 lines, not "662 vs 139" |
| 2281 | Migrations run to 000033, not 000019. 000001 is byte-identical to core's. Databases are dropped and recreated, so there is no ledger step; decide squash or keep (D2, decided); the done condition's schema-dump diff proves a baseline |
| 2282 | `config/config.go` is 455 lines with settings core has no home for (Settings hook). `logger`, `logging`, `redis` are near copies of core's. Logger, logging and redis landed in PR #181. The config remainder cannot land before the root is adopted (`Options.Settings` runs only inside `app.NewRootCmd`), so it moves to 2288 and 2282 closes |
| 2283 | The gate is five steps (blocked, bound plus invitations, bootstrap, invitations, open sign-up), not 'no-binding refusal and default role', and needs SignIn and OnSignedIn. Also depends on 2280. `/api/v1` paths need APIPrefix. Everyone signs in again (database and Redis recreated). Re-sequenced: after the core router (2286), not before the enforcer; the hooks are applied by `server.NewAuth(...).WithSignIn`. |
| 2284 | No Manager role any more. The graph is 11 roles: Contributor, Secrets Manager, Project Manager, Workflow Manager, Organization Manager, Organization Admin, Provider Manager, Organization Owner, Admin (narrowed, inherits nothing), Agent Client, Project Agent Client. Scope tags stay app code. There is no `docs/roles.md`; it is created from `docs/plan-high-level.md` |
| 2285 | 'Last-admin' is now the last-Owner rule. Add the bootstrap claim, blocking and the global-grants-only-through-Admin rule. Needs Deps.Enforcer and `db.LockOf`. The guard stays in huddle-go (D1). The claim should refuse while any global Admin binding exists. Re-sequenced: no longer needs sign-in; runs on core's `db.NewEnforcer` in huddle-go's own entrypoint and owns the bootstrap claim. |
| 2286 | `main.go` is 1410 lines, not 1251. New route groups: admin, admin users, invitations, organization providers, organization lab. Re-sequenced: becomes the core router and management routes under huddle-go's own `serve`; the entrypoint swap moved to 2288. |
| 2287 | Routes grew: attachments (858 lines), idempotency (542), structured output (720), unattended, temperature. Contract still the Go client's tests |
| 2288 | Add the blocked-users 15s refresh goroutine. The hub must listen before the HTTP listener; `Options.Run` already runs before it. Re-sequenced: now adopts `app.NewRootCmd` (entrypoint, config via Settings, hub under `Options.Run`), last of the server steps. |
| 2289 | Phase 6 added organization, admin users and invitation screens: extend "screens unchanged" to them |
| 2290 | `deploy/prod` and `deploy-prod` exist (IMM-2226), with `deploy_prod_test.go` (prod mirrors dev). Keep both |
| 2291 | Dev is recreated empty, so it rehearses the from-empty migrate. Include a restart-mid-client-run check, a reissued token, and the consumer list (acme-app IMM-2148 and every token holder) |
| 2292 | Prod manifests are in this repo (6.1). Prod is dropped and recreated; everyone signs in again; every token is reissued, acme-app's as an explicit step. Rollback is `deploy-prod` at the previous SHA on a fresh database |
| 2293 | acme-app's `scripts/copier-update.sh` passes `-x deploy/dev -x pipeline_deploy_test.go`, not recorded in the answers file. huddle-go has its own `deploy/dev`, `deploy/prod` and their tests, so exclude those too |
| 2294, 2296 | 2296's migrations reference `projects` and `providers` by foreign key (000010 references projects and providers; 000012 references only projects), and features migrate before the app. Moving conversations and tokens into an agent ledger needs a migration order that puts projects first. Settle in IMM-2294 |

> **Note (2026-11-26, IMM-2827):** row 2292's "Rollback is `deploy-prod` at the previous SHA" now means firing `deploy-prod` with `DEPLOY_COMMIT=<previous sha>` after that SHA's `main` push pipeline has recorded it on dev, or the hand path in `deploy/prod/README.md`, "Rolling back" (see the note under 6.4). The row is kept as written.

## 9. Alternatives rejected

- **Do not move.** Cheapest now, but the owner decided on 2026-11-11 (IMM-2082) that both apps run on one stack and take fixes as version bumps. Sign-in, sessions and Redis are the highest-value shared code, and huddle-go carries copies of all three. Not rejected on evidence; it is the owner's decision.
- **Fork core into huddle-go.** Loses the version-bump channel, the point of the move.
- **Generalise core's guard** (D1). Valid when a second app needs organizations.
- **Copy the old ledger into the app ledger and keep the data.** Possible (goose ignores applied versions absent from the filesystem, read from `internal/gooseutil/resolve.go`), but unneeded once the owner said nothing is worth keeping.
- **Treat the move as acme-app's was** (ADR 0010: no data kept, no rollback). acme-app's data was disposable. huddle-go's is too (owner, 2026-11-17), so the same drop-and-recreate applies, with a rollback acme-app's ADR lacked: redeploy the previous SHA against a fresh database.

## 10. Open questions

- The first-sign-in bootstrap must stay closed before any sign-in. Today `db.NewEnforcer` records `instance_bootstrap` when `HUDDLE_ADMIN_SUB` is set. Core's enforcer bootstrap does not know that table and `Options.Run` starts in its own goroutine. IMM-2285 makes the claim refuse while any global Admin binding exists and tests it (app code).
- Whether the harness hub's listener must open before `Routes` runs: settled by IMM-2288. It need not. `Options.Run` starts in its own goroutine before the HTTP listener but is not awaited, so the hub may open after the first request. Until it does, `LabAPI` and `ConversationAPI` (now `SessionAPI`) answer 503 to any route that would launch a harness (they refuse runs before `Start`), which is what a server with no live hub gives anyway; nothing else reads the hub. A hub that cannot start (a busy `HUDDLE_HUB_LISTEN_ADDR`, a failed sweep) is returned by `Run`, which core treats as fatal: it stops the listener and exits non-zero. `Routes` and `Guard` do no I/O of their own beyond reads before the listener starts (the first read of the blocked users), so nothing needed the hub there. So `/health` answers 200 before the hub is up (launches 503 until it is), and the startup sweeps run alongside serving, not before it.
- How acme-app receives its reissued token (secret rotation and reload) is outside this repository; the cutover step names it so it is not forgotten.
