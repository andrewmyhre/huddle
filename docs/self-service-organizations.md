# Self-service organizations with organization-owned providers

Design for Phase 6 of `docs/plan-high-level.md`, 2026-11-16. Status: proposed, nothing built. The decisions in *The model* and in section 6 are the owner's (2026-11-16, final); everything else is this design's proposal, checked against `main` at `0fcab48`. Code is cited by file and symbol. Where this page says "today" it describes that commit.

> IMM-2560 removed the harness lab. Every passage about the lab, its routes, `HarnessLab: Run` and `lab_runs` below is history. The `lab_runs` tables were dropped by migration 000019; the permission stays in the seeded policy.

## 1. The model

- **Two deployments, one model.** A homelab install (local models, invited users) and a cloud offering (anyone signs up and connects their own LLM subscriptions) run the same code, told apart only by configuration.
- **The first user to sign in becomes the global Admin.**
- **No organization is created at install.** Any signed-in user can create an organization and becomes its owner. Until a user creates one or is added to one they can do nothing, because everything rolls up to an organization.
- **Providers belong to an organization.** Each organization has its own set. There are no global providers and no sharing of providers between organizations. A project is in one organization and can use only that organization's providers.
- **Sign-up is a switch:** `open` (anyone with a Google account; cloud) or `invite-only` (only users someone added; homelab). The default is `invite-only`.
- **Existing installs (dev and prod) migrate:** every existing provider moves into the `default` organization, which already holds every project. `default` becomes an ordinary organization, renamable and deletable once empty. New installs never create it.
- **The global Admin operates but does not read.** It can list and delete organizations and users, for support and abuse. It cannot read sessions or use providers in an organization unless a member there grants it a role.

**Out of scope, for later.** A cloud user may want to run an agent on their own server that proxies their local models into Huddle. That fits this model as one more organization-owned provider kind, for example `relay`, whose credential is the relay's enrolment secret and whose base URL is a tunnel endpoint the server holds open, so nothing below would need to change for it beyond a kind and its egress rule.

### What today's code does instead

Three of the decisions differ from current behaviour in ways worth stating before the changes:

- **There is no first-sign-in Admin today.** The global Admin is whoever `HUDDLE_ADMIN_SUB` names: `db.NewEnforcer` calls `bindAdmin` at startup, and the sign-in gate (`SignInGate.SignIn` in `server/signin.go`, core's `SignIn` hook; before IMM-2283 `Auth.gate` in `server/auth.go`) lets in only a subject that already has a binding (`db.HasRoleBinding`). Dev and prod both set `HUDDLE_ADMIN_SUB` in `charts/huddle/templates/api.yaml`. So "the first user becomes Admin" is new behaviour, not a kept one. See decision Q1.
- **A global binding grants everything everywhere.** `db.AuthorizeIn` checks the project's domain, its organization's, then `global`, and any one granting is enough. Admin inherits Manager, Organization Admin, Secrets Manager and Workflow Manager (`roles` in `db/rbac.go`), so a global Admin reads every session in every organization.
- **Every install has a `default` organization.** Migration `000015_create_organizations.sql` inserts it unconditionally, fresh installs included, and `OrganizationAPI.Delete` refuses to delete it (409, always).

## 2. What changes, by area

### 2.1 Schema and migrations

Today `providers` (migration 000002, columns added by 000004, 000005, 000024 and 000026) has no owner, and its `name` is `UNIQUE` across the instance. Four tables reference it:

| reference | today | after |
|---|---|---|
| `project_providers.provider_id` | `REFERENCES providers (id) ON DELETE CASCADE` | composite: the provider must be in the project's organization |
| `projects.default_provider_id` | `REFERENCES providers (id) ON DELETE SET NULL` (000014) | composite, same rule |
| `sessions.provider_id` | `ON DELETE SET NULL`, `provider_name` kept (000010) | unchanged: historical, and the project already fixes the organization |
| `lab_runs.provider_id` | `ON DELETE SET NULL`, `provider_name` kept (000007) | unchanged, but `lab_runs` gains an `organization_id` (below) |

**Migration 000028, organization-owned providers** (one goose file, one transaction):

0. **Precondition.** Step 1 puts every provider in `default`, which is right only when every project that references a provider is in `default` too. So the migration first refuses, with `RAISE EXCEPTION` naming the fix as 000003 does, when any project outside `default` references a provider: a `project_providers` row whose project's `organization_id` is not `00000000-0000-4000-8000-000000000001`, or a project outside `default` with `default_provider_id` set. The composite keys in steps 4 and 5 would refuse those rows anyway, half way through; refusing first says why. The fix is the operator's: clear those projects' `allowed_providers` and `default` (or delete the projects), then migrate. It also `RAISE NOTICE`s, without refusing, each project outside `default` with `restrict_providers = false`: today it may use every provider, and after the migration its organization has none, so it can use none until a provider is added there. Before deploying, run the same two queries against dev and prod (read-only) so the outcome is known in advance.
1. `providers.organization_id uuid NOT NULL REFERENCES organizations (id) ON DELETE CASCADE`, filled with the default organization's id for every existing row before `SET NOT NULL`. CASCADE, not RESTRICT: an organization's providers go with it (see *Organization delete* in 2.4), and projects, which keep RESTRICT, are what make an organization "not empty".
2. Uniqueness becomes per organization: drop `providers_name_key`, add `UNIQUE (organization_id, name)`. Two organizations can each have a provider called `anthropic`, as they can each have a project called `web`.
3. Add `UNIQUE (id, organization_id)` on `providers` and on `projects`, the targets for the composite keys below. Both are implied by the primary key, so they cannot fail on existing data.
4. `project_providers.organization_id uuid NOT NULL`, filled from `projects`. Replace its two foreign keys with `(project_id, organization_id) REFERENCES projects (id, organization_id) ON DELETE CASCADE` and `(provider_id, organization_id) REFERENCES providers (id, organization_id) ON DELETE CASCADE`. Postgres then refuses a row pairing a project with another organization's provider, whatever the handler does.
5. Replace `projects.default_provider_id`'s key with `(default_provider_id, organization_id) REFERENCES providers (id, organization_id) ON DELETE SET NULL (default_provider_id)`. The column list keeps `organization_id` from being nulled; Postgres 15 and later support it, and dev and prod run `postgres:18.6-alpine` (`charts/huddle/templates/postgres.yaml`). `projects_default_model_with_provider` still holds after a SET NULL.
6. `lab_runs.organization_id uuid NOT NULL REFERENCES organizations (id) ON DELETE CASCADE`, filled with the default organization, plus an index on it.
7. **Constraint names are chosen, not left to Postgres**, because `providerForeignKeys` in `server/projects.go` maps a 23503 to "provider deleted under the write" (422) by constraint name, today `project_providers_provider_id_fkey` and `projects_default_provider_id_fkey`. The new keys are named `project_providers_provider_org_fkey` and `projects_default_provider_org_fkey`, and the map changes in the same PR as the migration; otherwise the 422 silently becomes a 500. `project_providers_project_org_fkey` is not in the map: its violation is a project deleted under the write, which is internal as now. Migration 000037 (IMM-2725) later moved both keys onto `provider_organization_id`, for install providers, and kept these names, so the map did not change (`docs/organizations.md`, *The install organization*).

Past the precondition, every step is data-preserving on an install where every provider-referencing project is in `default`, so behaviour does not change: every project and every provider share one organization, so "only that organization's providers" is "every provider", exactly as now.

**Migration 000030 (numbered 000029 when this was written; 000029 went to IMM-2246), Owner bindings for existing Admins** (ships with the Organization Owner role, 2.2): bind every existing global Admin as Organization Owner of **every existing organization**, not only `default`, by inserting into `casbin_rule`: `INSERT ... SELECT 'g', r.v0, 'Organization Owner', 'org:' || o.id FROM casbin_rule r CROSS JOIN organizations o WHERE r.ptype = 'g' AND r.v1 = 'Admin' AND r.v2 = 'global' ON CONFLICT DO NOTHING` (the unique index is `casbin_rule_unique_idx`). Today a global Admin reads every organization, so this keeps exactly that reach once the Admin is narrowed (2.2): nothing an Admin can read today is silently lost. An Admin who should not stay in some organization is removed from it afterwards, deliberately, through the bindings routes. The role's `p` rules come from code: `loadRoleDefinitions` reconciles them at startup, after migrations run. Its down deletes the Owner bindings of global Admins in every organization (it cannot tell those it wrote from identical ones made later); an Owner binding made through the API later is left, and the older code, which removes the role's `p` rules at startup, makes it grant nothing (though `HasRoleBinding` still counts it at sign-in).

**A later migration, no default organization on new installs** (phase E, 2.4; shipped as migration 000031 by IMM-2258, which took the number 000031 rather than the 000033 the issue named (IMM-2248 follows it as 000032), and the same PR removed `POST /api/v1/projects`): delete the default organization when it holds no project, provider or lab run, together with the bindings in its `org:` domain (`DELETE FROM casbin_rule WHERE v2 = 'org:00000000-...'`). On a fresh install that is always the case, so a new install ends with no organization at all, which is what the decision asks for, without editing the already-applied 000015. On dev and prod `default` holds projects and is kept. Once this lands, `db.DefaultOrganizationID` stops being special to the server (2.4) and stays only as the id the migrations name.

Queries (`db/query/providers.sql`, `db/query/projects.sql`), each gaining an `organization_id` argument:

| query | today | after |
|---|---|---|
| `ListProviders` | every provider | one organization's |
| `ListProviderChoices` | every provider | the project's organization's |
| `GetProviderIDByName` | by name, instance-wide | by `(organization_id, name)` |
| `GetProvider`, `GetProviderForUpdate`, `DeleteProvider`, `UpdateProvider` | by id | by `(id, organization_id)`, so a provider id from another organization is "no such provider" |
| `CreateProvider` | no owner | takes `organization_id` |
| `AddProjectProvider` | `(project_id, provider_id, models)` | also takes `organization_id`, the project's, which the composite keys check |
| `GetProvidersForShare` | by ids | by ids and organization |

**Internal readers stay by id, explicitly.** Three readers take a provider id that something has already authorized and have no organization to hand: `ProviderAPI.Credential` (the session and lab runners, after `plan`), the `limitOf` reader `NewProviderAPI` gives `providerSlots`, and `loadProvider` behind `ListedModels` and `fetchListedModels` (the cached upstream listing). They keep one unscoped query, renamed `GetProviderByIDInternal` so a reader of a handler can see it is not a scoped read, and no route handler reads a field or the credential through it. A fourth caller, `ProjectAPI.missingProviderEntry`, uses it only to tell a provider of another organization from one that does not exist, and returns existence alone.

**Credentials.** `ProviderAPI.sealCredential` seals with `secretbox` using the provider's id as additional data, and `ProviderAPI.Credential` opens with the same, so a ciphertext copied to another row does not open. Nothing about that changes: a provider id is minted, never chosen, and a provider never moves between organizations (no route will change `organization_id`), so binding the id is binding the organization. Existing ciphertexts need no re-seal, which matters because the key is in the application, not the database, so a SQL migration could not re-seal anyway. Per-organization keys are a later concern (section 4).

### 2.2 RBAC

**Two new roles**, both of organization scope (bindable in an organization, never in a project or globally):

| role | inherits | own permissions |
|---|---|---|
| Provider Manager | nothing | `Providers: Read`, `Providers: Create`, `Providers: Patch`, `Providers: Delete`, `HarnessLab: Run` |
| Organization Owner | Organization Admin, Provider Manager | `Organizations: Delete` |

- **Provider Manager** (decision Q2) manages the organization's providers and nothing else: it holds no `Projects: Read`, so it cannot see projects or sessions, and no `RoleBindings`, so it grants nothing. It can be bound to someone who is not an Owner, for example whoever holds the team's API keys.
- **What the lab has to do with it.** Testing a provider means sending it a prompt, and the lab is the only place that does so outside a project. So Provider Manager carries `HarnessLab: Run` in its organization: it can start, prompt, stop, read and delete the organization's lab runs, which use only that organization's providers (2.6). A lab run is scratch (`runtime.Spec{Scratch: true}`), so this reaches no project's files or sessions. It does let a Provider Manager read lab runs another member of the organization started, since the lab routes have no per-run owner check today. That is accepted: lab runs are tests of the organization's providers.
- `GET .../providers/{providerID}/models` (the upstream listing) needs `Providers: Read`, which Provider Manager holds.
- **Organization Owner** holds Provider Manager implicitly by inheritance. Every creator of an organization is bound Owner there.
- **Organization Admin does not** inherit Provider Manager. An Organization Admin who should manage providers is bound Provider Manager as well, and its permissions are then the union, as for any two bindings.

**Moved permissions:**

| permission | today | after |
|---|---|---|
| `Providers: Read` | Admin only, global | Provider Manager, and Organization Manager (so whoever creates projects can choose their providers), and so Organization Admin and Owner |
| `Providers: Create/Patch/Delete` | Admin only, global | Provider Manager, and so Organization Owner (Q2) |
| `HarnessLab: Run` | Admin only, global | Provider Manager, and so Organization Owner |
| `Organizations: Create` | Admin only, global | no permission: any signed-in user (2.4) |
| `Organizations: Delete` | Admin, global | Organization Owner in its organization; Admin keeps it globally |

**Who can grant what.** `db.CanGrant` needs no change for this; its four rules already give the right answer:

| granter in organization X | may bind Provider Manager in X | may bind Organization Owner in X |
|---|---|---|
| Organization Owner | yes | yes |
| Organization Admin alone | no: it lacks `Providers: Create/Patch/Delete` and `HarnessLab: Run` | no |
| Organization Admin also bound Provider Manager | yes: it holds `RoleBindings: Create` and every permission of the role | no: it lacks `Organizations: Delete` |
| Provider Manager alone | no: it holds no `RoleBindings: Create` | no |
| global Admin, not a member | no: it holds no `RoleBindings: Create` (below) | no |

Neither role can be bound in a project of X (`ErrScopeTooNarrow`, since both are organization roles) or globally (decision Q7). An Organization Owner holds every permission of every organization role, so it can bind any of them.

**`GET /api/v1/orgs` for a Provider Manager.** `OrganizationAPI.List` shows an organization only to a caller holding `Projects: Read` in it or one of its projects (`OrganizationAPI.visible`), which a Provider Manager does not. `visible` therefore also accepts `Providers: Read` in the organization, so a Provider Manager finds the organization whose providers it manages. Nothing else of the organization becomes readable.

**Removing a binding.** Before IMM-2241, `db.Unbind` checked only `RoleBindings: Delete` where the binding is, and its last-admin guard counted only Organization Admin bindings (`ErrLastOrganizationAdmin`, `db/rbac_bindings.go`), with a global Admin exempt. With creators bound as Owner that is wrong both ways: an Owner could not remove the organization's only Organization Admin binding, and an Organization Admin could remove an Owner or a Provider Manager it could never have granted. So, in the binding-removal issue:

- **Removal needs `CanGrant` on the role being removed**, in the place it is bound, as well as `RoleBindings: Delete` there. Nobody removes a role they could not grant: an Organization Admin cannot remove an Owner or a Provider Manager (unless it is also a Provider Manager, for that role), and an Owner can remove anything.
- **The last Owner stays.** Removing an organization's last Organization Owner binding is 409, for everyone, the global Admin included (it holds no `RoleBindings: Delete` in the organization once narrowed anyway). The old last-Organization-Admin guard goes: with an Owner always present, an organization without an Organization Admin is fine.
- A user leaves an organization by removing their own binding; the last Owner must first bind another Owner or delete the organization.

**Narrowing the global Admin ("operates but does not read").** In Casbin terms the only lever that matters is the Admin role's permission set, because the authorizer always consults `global` last (`Scope.domains`), and a global binding grants exactly what its role's flattened permissions hold (`flatten`). So:

- Admin stops inheriting Manager, Organization Admin, Secrets Manager and Workflow Manager.
- Admin keeps, globally: `Organizations: Read` and `Organizations: Delete` (list and delete any organization), `RoleBindings: Read` (see who is in an organization, for support), `Users: Read` and `Users: Delete` (2.3), `AccessReviews: Create`, and the new `ActivityCounts: Read` (2.7).
- Admin loses: `Projects: *`, `AgentConversations: *`, `AgentMessages: *`, `PermissionPrompts: Answer`, `ProjectFiles: *`, `Requests: *`, `Secrets: *`, `Providers: *`, `HarnessLab: Run`, `RoleBindings: Create/Delete`, `Organizations: Create/Patch`, `Workflows`, `WorkflowSteps`, `WorkflowLink`, `UserInvitation`, and `Users: Create/Patch`.
- A member who wants the Admin's help binds the Admin's subject in their organization, with whatever role, through the existing bindings routes. That binding sits in the organization's domain and is checked before `global`, so it works with no special case.

**Stored global bindings of other roles are ignored, not only refused.** `CanGrant` refusing a new global Contributor stops writes, but `AuthorizeIn` would still honour one already in `casbin_rule`, because it checks `global` for whatever role the subject holds there. So the global step of `AuthorizeIn` changes: it grants only through a global **Admin** binding (`HasGroupingPolicy(sub, Admin, global)` and then the Admin role's own `p` rules, as `AuthorizeRole` reads them), and any other global binding is skipped. Same issue as the narrowing.

**Other global roles.** No route writes a global binding (`OrganizationAPI.Bind` refuses a scope with no organization, `db.ErrNoOrganization`); the server's only global write is the Admin binding. A global Manager, or a project role bound globally, can only exist by hand-editing `casbin_rule`, and would read every organization. So: remove the Manager role, re-scope Workflow Manager to organization scope (no workflow routes exist yet, so nothing uses it), and refuse any role but Admin in the global domain (`CanGrant` already refuses a global role elsewhere; this is the converse). At startup, log each stored global binding of another role, as `WarnReservedSlugs` logs reserved slugs, rather than deleting it.

**The UI's role lists are literals, not derived.** `ui/src/lib/api/index.ts` hard-codes role names in `PROJECT_WRITE_ROLES`, `ORGANIZATION_ADMIN_ROLES`, `ORGANIZATION_ROLES`, `ACTIVITY_READ_ROLES`, `SESSION_STOP_ROLES` and `PROVIDER_READ_ROLES`, and `organizationAccess` treats a global Admin as able to create and delete organizations. Only `ACTIVITY_READ_ROLES` and `SESSION_STOP_ROLES` are checked against `role-permissions.json` (`ui/src/lib/api/index.test.ts`). So the roles issue adds Organization Owner and Provider Manager to each list where they grant the permission, and the narrowing issue removes Admin and Manager where they no longer do; both edit `index.ts`, not only the fixture.

**Sign-in gate.** `db.HasRoleBinding` stays as the invite-only gate (2.3). `TestRolesMatchPlan` (`db/rbac_test.go`) parses the Roles section of `docs/plan-high-level.md`, so the role PR edits that section and the inheritance diagram in the same commit, and `go test ./db -run TestUIRoleFixture -update-ui-roles` regenerates `ui/src/lib/api/role-permissions.json`.

### 2.3 Sign-in and sign-up

**The switch.** A new setting, `--signup` / `HUDDLE_SIGNUP`, `invite-only` (default) or `open`, declared in `settings/` (core's `Options.Settings`), like `HUDDLE_ADMIN_SUB`. Anything else fails startup. `GET /api/v1/me` gains nothing for it; the UI does not need to know.

**What the gate does** (`Auth.gate`), in this order:

1. **Blocked:** a blocked subject (below) is refused, 403, in both modes.
2. **Bootstrap:** if the instance has never had a global Admin, the subject completing sign-in is bound Admin globally and let in. "Never" is a recorded fact, not the current state: a one-row table, `instance_bootstrap (admin_claimed_at, admin_subject)`, is written once, by this step, by the startup `HUDDLE_ADMIN_SUB` bind, or by its own migration on any install that already has a global Admin binding (dev and prod), and is never cleared. So losing every Admin binding later (a hand edit, a bug) never turns the next sign-in into an Admin; the recovery is `HUDDLE_ADMIN_SUB`, which binds at startup as now. The check and both writes run under the binding lock (`Enforcer.Atomically`), so two first sign-ins cannot both win.
3. **Invitations:** every pending invitation for the subject's verified email is converted into a binding, in both modes, and removed (2.3, *Invitations*).
4. **`open`:** everyone else is let in, binding or not.
5. **`invite-only`:** let in only a subject that now holds a binding somewhere (`db.HasRoleBinding`, as today, after step 3). Others get the existing 403.

**Invitations** (decision Q3). An Owner or Organization Admin invites an email, with a role and optionally a project of the organization, under the same `CanGrant` check as a binding. Conversion happens **at sign-in only**, in both modes: a user who is already signed in sees the new organization after their next sign-in, not mid-session, because the session's email is the one Google verified when it was made and is not re-read per request. At conversion `CanGrant` is checked again for the inviter in the invitation's place; if the inviter can no longer grant that role there (removed, demoted, blocked), the invitation is void, dropped and logged, and grants nothing. An invitation expires after 14 days by default.

**What "invite-only" means concretely.** A user is "added" when someone with `RoleBindings: Create` in an organization (its Owner or Organization Admin) binds them there or in one of its projects, through `POST /api/v1/orgs/{orgID}/bindings`. That is the only way in: the global Admin cannot add anyone to an organization (it lost `RoleBindings: Create`), and there is no instance-wide allow-list. Today a binding names a Google subject, which a person cannot learn without signing in, and they cannot sign in until bound; `docs/users.md` (*Not done*) already records binding by email as missing. That is why invite-only needs invitations to be usable, and why decision Q3 adds them.

**A signed-in user with no binding** (open mode, or someone whose last binding was removed while their session lived) passes `Authenticated` routes only: `/me`, `/me/settings`, `GET /api/v1/orgs` (an empty list), `GET /api/v1/users`, and, **in `open` mode only**, `POST /api/v1/orgs`. In `invite-only` mode creating an organization needs at least one binding (`db.HasRoleBinding`), so someone whose last binding was removed cannot sign back in through a live session and make themselves an Owner; the first Admin has its global binding and can. Every other route is 403 as it is now, because every other route needs a permission in some domain.

**Blocking a user** (the Admin's "delete user", Q4): `users.blocked_at timestamptz` and `users.blocked_by text`. A blocked subject is refused at sign-in, and the guard refuses their live session on every route, `Authenticated` ones included. Sessions are Redis values with a 7-day TTL (`SessionTTL`, core's, re-exported in `server/signin.go`) and no index by user, so the guard has to check rather than the block deleting sessions. The check reads a small in-memory set, refreshed on write and on a short timer, so it adds no query per request. Blocking also removes every binding the subject holds, and has two refusals:

- **The global Admin cannot be blocked** (409). An Admin who must lose access is first replaced (a new `HUDDLE_ADMIN_SUB` and a restart) and its binding removed by hand.
- **The last Owner of an organization cannot be blocked** (409), with the answer naming those organizations. A personal organization (IMM-2738) is skipped: its owner is its only Owner, and blocking them is allowed. Otherwise blocking would leave an organization nobody can manage, since the Admin holds no `RoleBindings: Create` there. The Admin first deletes those organizations (`?cascade=true`, decision Q5), or the user adds another Owner.

### 2.4 Organizations

- **Create** (`POST /api/v1/orgs`) becomes `Authenticated`, and in `invite-only` mode also requires a binding somewhere (2.3). The handler creates the organization and binds the caller Organization Owner in its domain in one transaction (a new `db.OrganizationStore.CreateOrganizationWithOwner`, the mirror of `DeleteOrganizationWithBindings`), then adds the binding to the enforcer under the binding lock. It bypasses `CanGrant` on purpose: the creator holds nothing yet, and that is the point. Project tokens stay refused (`Authenticated` refuses them).
- **Rename** is unchanged (`PATCH`, `Organizations: Patch`). The default organization's slug stays `default`: slugs are fixed at creation, and renaming changes the name only.
- **Delete** by an Owner: allowed once the organization has no projects, as today (`ON DELETE RESTRICT`, 409). Its providers, their credentials and its lab runs go with it (CASCADE), together with its bindings as now. The `default` organization loses its 409 (`OrganizationAPI.Delete`'s `db.DefaultOrganization()` check goes), and the UI's `isDefault` special case on `/orgs` goes with it.
- **Delete by the Admin** of an organization that still has projects, for abuse: `DELETE /api/v1/orgs/{orgID}?cascade=true`, Admin only, deletes each project through the project delete path (`ProjectAPI`'s delete, so volume claims and project bindings go as they do now), then the organization. Without `cascade` it is the 409 above (Q5).
- **`POST /api/v1/projects`** (flat, `Projects: Create` globally, `ProjectAPI.createOrganization` falling back to the default organization) is removed. Nobody holds `Projects: Create` globally once Admin is narrowed, and with no default organization there is nothing to fall back to. `POST /api/v1/orgs/{orgID}/projects` is the one create. The UI's `createProject` (`ui/src/lib/api/index.ts`) moves to `createOrganizationProject`.
- **Default-organization fallbacks in the guard.** `guard.tokenOrganization` and `guard.implicitOrganization` (`server/authz.go`) return `db.DefaultOrganizationID` when the guard has no organization store, a test-only path once every deployment has one. They stay for tests but are no longer reachable in `serve`.
- **Abuse limits** (organizations per user, providers per organization) are deferred (section 4).

### 2.5 The API

Provider routes move under their organization, because the guard already checks an `{orgID}` route in that organization's domain (`server.InOrganization`), and `Register` refuses a `{orgID}` route that does not declare one. A flat route with an organization check in the handler would need a second authorization path the guard does not have.

| route | today | after |
|---|---|---|
| `GET /api/v1/providers` | `Providers: Read`, global | **removed**; `GET /api/v1/orgs/{orgID}/providers`, `Providers: Read` in the organization |
| `POST /api/v1/providers` | `Providers: Create`, global | **removed**; `POST /api/v1/orgs/{orgID}/providers`, `Providers: Create` there |
| `PATCH /api/v1/providers/{id}` | `Providers: Patch`, global | **removed**; `PATCH /api/v1/orgs/{orgID}/providers/{providerID}`; a provider of another organization is 404. Changing `base_url` clears the stored credential unless the same PATCH sends a new one (below) |
| `DELETE /api/v1/providers/{id}` | `Providers: Delete`, global | **removed**; `DELETE /api/v1/orgs/{orgID}/providers/{providerID}` |
| `GET /api/v1/providers/{id}/models` | `Providers: Read`, global | **removed**; `GET /api/v1/orgs/{orgID}/providers/{providerID}/models` |
| `GET /api/v1/projects/{projectID}/providers` | `AgentConversations: Create` in the project | unchanged path; lists the project's organization's providers only |
| `POST /api/v1/projects/{projectID}/sessions` | provider by id or name, instance-wide | name resolved in the project's organization; another organization's provider is the same 422 `no such provider` |
| `PATCH /api/v1/projects/{projectID}` with `allowed_providers` or `default` | needs `Providers: Read` globally (`ProjectAPI.checkProvidersRead`) | needs `Providers: Read` in the project's organization; ids from another organization are 422 |
| `GET /api/v1/orgs` | signed in; organizations where the caller holds `Projects: Read` | also those where it holds `Providers: Read` (2.2) |
| `POST /api/v1/orgs` | `Organizations: Create`, global | `Authenticated`; the creator becomes Owner |
| `DELETE /api/v1/orgs/{orgID}` | `Organizations: Delete`; 409 for `default` | no 409 for `default`; `?cascade=true` for the Admin |
| `POST /api/v1/projects` | `Projects: Create`, global | **removed** (2.4) |
| `GET /api/v1/activity` | `AgentConversations: Read`, global | `Authenticated`, rows filtered to where the caller reads sessions (2.7) |
| `GET /api/v1/activity/counts` | none | **new**, `ActivityCounts: Read` globally (Admin only): per-organization counts, no content (2.7) |
| `/api/v1/lab/...` (nine routes) | `HarnessLab: Run`, global | **moved** under `/api/v1/orgs/{orgID}/lab/...` (2.6) |
| `GET /api/v1/admin/organizations` | none | **new**, `Organizations: Read` globally: every organization with its project, provider and member counts and `created_by` |
| `GET /api/v1/admin/users` | none | **new**, `Users: Read` globally: the user directory, paged, with each user's organization count and blocked state |
| `POST /api/v1/admin/users/{subject}/block`, `DELETE .../block` | none | **new**, `Users: Delete` globally (2.3) |

**A new base URL clears the credential.** Today `ProviderAPI.Patch` keeps the stored ciphertext when `base_url` changes and no credential is sent. Once someone other than the person who pasted the key can edit a provider, that lets a Provider Manager repoint the URL at a host it controls and have `ProviderAPI.Models` send the stored key there. So a PATCH that changes `base_url` sets `credential_ciphertext` to null unless it also sends a credential, and the answer's `credential_set` shows it. Same issue as the provider routes.

`GET /api/v1/orgs` keeps listing the organizations the caller can reach (`OrganizationAPI.List`, `Projects: Read` in it or one of its projects), so for the narrowed Admin it lists only organizations it is a member of; the admin listing is the operator view. `admin` joins `reservedSlugs` in `server/reserved_slugs.go`, which `TestReservedSlugsCoverTheTopLevelPaths` will demand anyway once `/admin` is a UI route. Provider names within an organization stay unique, so a project token's "provider by name" keeps working unchanged inside its project.

Every removed route goes in one PR with its UI caller, so `main` never serves a UI that calls a missing route: the API issue adds the organization routes beside the flat ones, and the UI issue moves every caller and removes the flat routes. For providers the callers are the providers page, the project settings picker, and the session composer (`ProjectConversations.svelte` (removed in IMM-2554), 2.8). For the lab, the lab page. The OpenAPI document (`ui/openapi.json`) and the UI's generated types change with them.

### 2.6 The lab and the harness runtime

The lab is global today: nine routes under `/api/v1/lab` (the `Register` calls in `registerLab`), `HarnessLab: Run` held only by Admin, and `LabAPI.plan` reads any provider by id (`GetProvider`). A lab run launches with `runtime.Spec{Scratch: true, ProjectID: <run id>}` (`docs/harness-lab.md`), so it has no project and today no owner.

- Lab runs belong to an organization (`lab_runs.organization_id`, migration 000028). Existing runs go to `default`.
- **`LabAPI.plan` is shared with sessions** (`SessionAPI.plan` calls it from `checkChoice`), so it gains an organization argument and reads the provider by `(id, organization_id)`. Sessions pass the `organization_id` of the project row they already hold; the lab passes the organization of its route, from the guard's scope (`AuthScopeFromContext`). The signature change and the session caller are in the query-scoping issue, where the lab caller passes `default` (all lab runs are there) until the lab issue gives it the route's organization.
- Routes move to `/api/v1/orgs/{orgID}/lab/...`, `HarnessLab: Run` in the organization, which Provider Manager and Organization Owner hold. `LabAPI.plan` reads the provider by `(id, organization_id)`, so a run can use only its organization's providers. Reading, stopping, prompting or deleting a run of another organization is 404.
- `GET .../lab/harnesses` describes the server, not the organization, but moves with the rest so the lab has one permission.
- Provider slots (`server/providerslots.go`) are keyed by provider id, which is already unique per organization, so concurrency limits need no change.

**The harness runtime** needs no organization awareness: it launches what the API gives it. Two things about providers do change, and both matter only once people other than the operator add providers:

- **Egress.** A harness pod reaches only the endpoints in `HUDDLE_RUNTIME_KUBERNETES_PROVIDER_EGRESS` and `..._PRIVATE_PROVIDER_EGRESS` (`docs/harness-runtime-kubernetes.md`), set by the operator for the whole instance. On homelab that list already covers the providers, so nothing changes. On cloud, a user's provider at an address nobody listed would fail at launch. The cloud phase adds per-launch egress for the provider's own resolved address (public only, refused by the same rule as `kube.New`'s provider block check), and leaves the private list empty. Implemented (IMM-2260) behind `HUDDLE_RUNTIME_KUBERNETES_LAUNCH_EGRESS`, off by default: every A and AAAA answer at launch, at most 16, no fallback, additive to the operator lists, admission unchanged (`docs/harness-runtime-kubernetes.md`).
- **Server-side fetches.** `ProviderAPI.Models` and `ProviderAPI.ListedModels` fetch `<base_url>/v1/models` from the API pod with the provider's credential. `checkBaseURL` checks only the scheme, a host and no user info. Once any Provider Manager can set a base URL, that is a server-side request to an address of their choosing (section 4). The fix reuses the attachment rule in `server/sessionattachments.go`: the provider client's dialer gets a `Control` hook that checks the address actually being connected to (`AttachmentPolicy.allowedAddr`'s rule), so the check runs at connect time, after DNS, on every connection and every redirect hop, and a name that resolves to a public address when checked and a private one when dialled cannot slip through. Resolving first and connecting later is not enough. Private ranges are refused unless listed in a new `HUDDLE_PROVIDER_PRIVATE_CIDRS` (homelab lists llama-swap's `/32`). Since IMM-2732 that list covers install providers only; organization providers use `HUDDLE_ORG_PROVIDER_PRIVATE_CIDRS`, empty by default.

### 2.7 The Activity dashboard

`GET /api/v1/activity` (`SessionAPI.Activity`, `server/activity.go`) checks `AgentConversations: Read` in the global domain only, and its rows carry content: `detail` is the waiting command or question text, or a failure message (`docs/activity.md`). Under "operates but does not read" the Admin cannot keep it.

- The route becomes `Authenticated` and lists sessions only in projects where the caller holds `AgentConversations: Read`, decided **by permission, not membership**: a project counts when `AuthorizeIn` grants that permission in it, so a binding whose role lacks it (Provider Manager, which holds no `Projects` or session permission) adds no rows. The handler starts from the caller's bindings (`db.RoleBindingsOf`), keeps the organizations and projects where the bound role grants the permission, and passes organization and project ids to `ListActivity` as arrays, so the filter is in SQL and pages stay full. Project tokens stay refused.
- The `organization_id` filter stays and intersects with that set.
- The UI's `ACTIVITY_READ_ROLES` (`ui/src/lib/api/index.ts`) stops being "global readers" and becomes "anyone in an organization"; the menu item shows for every member, and for the Admin always. The Stop button's rule (`canStopSession`) already checks the project's organization, but `SESSION_STOP_ROLES` is a literal list in `index.ts` checked against the fixture, so Organization Owner is added to it and Admin and Manager are removed by the narrowing (2.2).
- **The Admin where it is a member.** A global Admin bound in an organization (as Owner, Organization Admin, Contributor or any role granting `AgentConversations: Read`), or in one of its projects, gets that organization's or project's rows from this route like any member, with nothing special about it. Its global binding adds nothing here.

**Counts for everywhere else (decision Q6).** The Admin sees every other organization as counts only:

- **Route:** `GET /api/v1/activity/counts`, a separate operation rather than a parameter on `/activity`, so its response schema has no field that could carry content, and `TestOnlyMeAndUsersCarryAnEmail`-style spec checks can pin that. It needs a new permission, `ActivityCounts: Read`, checked globally and held only by Admin. Project tokens are refused, as on every global route.
- **Which organizations:** every organization in which the caller cannot read sessions everywhere, that is, the complement of the set the `/activity` filter uses. An organization where the Admin can read only some projects (a project binding) appears in both: its readable projects' rows on `/activity`, and its other projects folded into its count. Parameters: `organization_id` (narrow to one), `updated_since` (RFC 3339; default 24 hours ago).
- **What a count contains**, per organization: `id`, `slug` and `name` (metadata the Admin already reads), then `counts`: `running`, `idle`, `waiting`, `attention`, `lost`, `stopping`, `failed`, `interrupted` and `stopped`. `running` and `idle` count live sessions now (stored status); `waiting`, `attention`, `lost` and `stopping` are derived from the live view exactly as `/activity` derives them, and are subsets of `running` and `idle`; `failed`, `interrupted` and `stopped` count sessions that reached that status at or after `updated_since`. Also `as_of`, once at the top of the response, the time the counts were taken. Nothing else: no project, title, `detail`, headline, model, provider, sub-agent or `created_by`, and no per-session row or id, so there is nothing to join a count back to a session with.
- **Query:** a new `CountActivityByOrganization` in `db/query/sessions.sql`, grouping by organization and status with the caller's readable projects excluded in SQL. The live-derived counts read the hub's views for the running sessions it found, on the serving pod only, as `/activity` already does (IMM-2194); their ids are used inside the handler and never returned.
- An organization with every count zero is still listed, so the Admin sees that it exists and is quiet.
- `client.ListActivity` keeps its signature; its doc comment drops "admin".

### 2.8 The UI

- **First-run empty state.** A signed-in user with no reachable organization lands on the home page (`ui/src/routes/+page.svelte`) with one message and one action: "You are not in an organization yet. Create one, or ask an organization owner to add you", the create form (name, then a slug derived from it and editable), and their own email so they can tell an owner who to invite. The global Admin with no organization sees the same, plus a link to the admin page.
- **Organization creation** moves from Admin-only on `/orgs` to everyone, from the home page and from `/orgs`. Delete shows for an Owner once the organization has no projects, `default` included.
> IMM-2938: `AppMenu.svelte`, named below, is gone; the side menu is now the app shell's left pane (`docs/app-shell.md`).

- **Providers per organization.** `/providers` becomes `/orgs/{org}/providers` (the `providers` slug stays reserved, and `/providers` redirects to the only organization's page or offers a choice). The side menu (`AppMenu.svelte`) shows Providers and Lab inside an organization context, for those who hold the permission there (superseded: IMM-2601 took Providers out of the menu, it is the organization's tab). `PROVIDER_READ_ROLES` (`ui/src/lib/api/index.ts`, today `['Admin']`, global) becomes a per-organization check like `canStopSession`. The project settings provider picker (`ui/src/routes/projects/+page.svelte`, `canReadProviders`) lists the project's organization's providers. **The session composer** (`ui/src/lib/components/ProjectConversations.svelte`, removed in IMM-2554) also calls the flat `listProviders` and `listProviderModels` for its provider picker; it moves to `listProjectProviders` (`GET /api/v1/projects/{projectID}/providers`), which already returns exactly the providers and models a session in the project may use, in the same PR that removes the flat routes. Without that, every member's composer would lose its providers.
- **Lab** moves to `/orgs/{org}/lab`; `/lab` redirects the same way. It shows for a Provider Manager or Owner of the organization.
- **Activity for the Admin.** The Activity page (`ui/src/routes/sessions/+page.svelte`) keeps its rows, now only for the organizations the caller reads. For a caller holding `ActivityCounts: Read`, it adds a section after the rows, "Other organizations", from `GET /api/v1/activity/counts`, polled with the listing's poller (`createPoller`). One line per organization: its name, then the counts as labelled chips (Running, Waiting, Not responding for `lost` with its diamond, Failed, Interrupted, Stopped, the last three suffixed "since" the Updated filter), with zero chips dimmed rather than hidden so the columns line up. A line is not a button: there is no panel, no full view and no Stop, because there is nothing behind it to open. The status chips filter the rows as now; the Organization filter applies to both sections. An Admin with no memberships sees only this section, with a note that full activity needs a role in the organization. The section is not shown to anyone else.
- **Admin page** at `/admin`: organizations (name, slug, created by, project, provider and member counts, a link to that organization's line on the Activity page, delete with a typed confirmation and the cascade warning) and users (name, email, last seen, organizations, block and unblock).
- **Bindings.** The organization page's role picker (`ui/src/routes/orgs/[org]/+page.svelte`) offers Provider Manager and Organization Owner where the caller may grant them (the `CanGrant` table in 2.2).
- **Path rule.** `multiple_organizations` on `/me` counts every organization on the instance (`NewMe`, `server/me.go`), so a cloud install is always in `/{org}/{project}/` form. That is the right form there, and the one bit it reveals (the instance has more than one organization) is not worth hiding, so it stays. **Since IMM-2736 the count excludes personal organizations (`docs/organizations.md`).**

### 2.9 The Go client

The client has no provider CRUD, no organization calls and no lab calls (`client/client.go`), so nothing in it breaks at the type or signature level:

| client surface | change |
|---|---|
| `ListProjectProviders` | none in signature; returns only the project's organization's providers (it always returned only what the project may use) |
| `SendMessageRequest.Provider` by name (`Provider.Name` or a name in `ID`) | none in signature; resolved within the project's organization, so a name another organization uses is no longer reachable, which for a token was always the case in effect |
| `ListActivity` | none in signature; a caller who relied on a global Admin seeing everything now sees only its organizations' sessions. Behavioural, so it gets a line in `client/docs/breaking-changes.md` |
| `WithOrganization` | none |

### 2.10 Docs

Each implementing PR updates the docs it changes: `docs/organizations.md` (roles table, the default organization, create, delete, the API table), `docs/users.md` (blocking, invitations, the gate), `docs/harness-lab.md` (routes and permission), `docs/activity.md` (who may call it), `docs/sessions.md` (provider resolution), `docs/project-tokens.md` (provider names per organization), `docs/plan-high-level.md` Roles (with the role change, because `TestRolesMatchPlan` reads it), `README.md` (`HUDDLE_SIGNUP`, the first-sign-in Admin, providers per organization), `deploy/prod/README.md` (first sign-in step), `client/docs/sending-messages.md` and `client/docs/breaking-changes.md`, and `llms.txt` for each.

### 2.11 The request queue (IMM-1996)

The request queue epic is not built yet; it must respect this model when it is. A queued request runs on a provider of its project's organization only, chosen through the same scoped reads. A Provider Manager holds no `Requests: Read`, so it sees no queued requests (Contributor and the roles above it hold `Requests: Read/Patch` in their projects, `db/rbac.go`). Any view of queues across organizations for the global Admin follows Activity's rule: counts only, no request content.

## 3. Migration for dev and prod

Dev and prod run the same steps; prod reaches each when a homelab pull request bumps the chart versions. Each step is its own PR and leaves `main` deployable.

1. **Read-only pre-check** on each database: the two precondition queries of 000028 (2.1). If either returns rows, fix those projects first.
2. **Migration 000028** and the queries scoped by organization, with the flat provider routes still served and writing into `default`. After it, every provider is in `default` and every project there can use exactly what it could before. No visible change.
3. **Roles and migration 000029.** Organization Owner and Provider Manager exist, and every global Admin is Owner of every existing organization. Admin still inherits everything at this step, so nothing is lost yet. Binding removal moves to `CanGrant` and the last-Owner rule.
4. **Provider and lab routes move under the organization**: the API PRs add the new routes beside the flat ones, then the UI PRs move every caller and remove the flat routes. Andrew uses them through his Owner bindings.
5. **Self-service create, the sign-up switch with the one-time bootstrap, invitations.** Dev and prod stay `invite-only` (the default), so nobody new can sign in until invited, and the bootstrap migration records that both already have an Admin.
6. **Activity by permission, then counts.** Ships before the narrowing, so `GET /api/v1/activity` never 403s for Andrew: while the Admin is still global it simply sees what it sees today.
7. **Narrow the Admin.** Only after step 3's Owner bindings exist on the target database: the PR's deploy check is that `casbin_rule` holds an Owner binding in every organization for every global Admin before the role change ships.
8. **The drop-empty-default migration** deletes `default` only if empty, which on dev and prod it is not, so on both it is a no-op that only matters for new installs.

**Rolling back means the down migration and the previous image together.** After 000028, the previous image's provider create and `allowed_providers` writes fail, because they insert no `organization_id` into columns that are `NOT NULL` with no default. So an image-only rollback is not one: run the down, then deploy the previous image.

**Down migration of 000028**, in reverse:

- First refuse, with `RAISE EXCEPTION` naming the fix as 000003 does, when a provider name repeats across organizations: the restored `UNIQUE (name)` would fail half way otherwise. Nothing else blocks the down, because every `project_providers` and default row already pairs a project with a provider of its own organization, which is still a valid pairing once ownership is gone.
- Recreate `default` if it is missing (`INSERT ... ON CONFLICT DO NOTHING`, same id, slug and `created_by` as 000015).
- Restore the single-column foreign keys on `project_providers` and `projects.default_provider_id`, drop `project_providers.organization_id`, the two `UNIQUE (id, organization_id)` constraints, `UNIQUE (organization_id, name)`, `providers.organization_id` and `lab_runs.organization_id`; restore `providers_name_key`.

What the down cannot restore: provider ownership. After a down, every project can use every provider on the instance again, as before 000028, which on an install with several organizations is a widening. That is acceptable for a rollback on a single-owner homelab and is the reason the down refuses rather than guesses on name clashes.

**Down of the drop-empty-default migration** recreates `default` empty (same insert). It cannot know which install had it deleted, so a fresh install that rolls back gains an empty `default`, which is harmless.

## 4. Security notes

- **Per-organization credential isolation** rests on three things, each enforced below the handler: provider reads take `(id, organization_id)`; the composite foreign keys refuse a project using another organization's provider; and each credential is sealed to its provider's id, which never changes organization. A handler bug that forgot the organization would still meet the database refusing the pairing. One encryption key (`HUDDLE_CREDENTIALS_KEY`) still seals every organization's credentials; per-organization keys (an envelope key per organization, wrapped by the instance key) would limit what one leaked data key opens, and are a later concern.
- **A project token's reach** does not grow. A token is bound to one project and authorized by its row (`db.AuthorizeRole`), never an organization binding (`docs/project-tokens.md`). Its provider choices are its project's organization's, filtered by the project's `allowed_providers`, and a provider of another organization answers as one that does not exist.
- **The Admin no longer reads.** After the narrowing, a global Admin binding passes no session, message, file, project, provider or lab check anywhere, because those permissions are not in its set and the global domain grants only what the role holds. It keeps metadata (organizations, membership, users and emails, which `docs/users.md` already gives it), per-organization Activity counts with no content (2.7), and destructive operations (delete organization, block user). A compromised Admin account can therefore destroy but not read; that trade is the decision. Becoming a member of an organization requires a member with `RoleBindings: Create` there to bind the Admin, and that binding is visible in the organization's bindings list.
- **Server-side requests to provider URLs.** Today only the Admin sets a base URL. Once any Provider Manager can, `ProviderAPI.Models` and `ListedModels` would fetch from the API pod to an address of their choosing, with a response time and status they can observe. The address check in 2.6 must ship before sign-up is `open` anywhere. On homelab, invite-only, the risk is the invited users only.
- **Private model endpoints on homelab.** `HUDDLE_RUNTIME_KUBERNETES_PRIVATE_PROVIDER_EGRESS` lets every harness pod reach llama-swap. Any organization's provider can then point at it, so every invited user shares the GPU. That is intended on homelab and must stay empty on cloud.
- **First-sign-in Admin race.** On a fresh install without `HUDDLE_ADMIN_SUB`, whoever completes sign-in first becomes Admin. With `open` sign-up on a public URL that could be a stranger. Cloud installs set `HUDDLE_ADMIN_SUB` (Q1).
- **Cloudflare Access is removed from prod** (a Bypass-everyone policy, IMM-2936; `deploy/prod/README.md`), so Huddle's own sign-in is the only gate. A cloud offering needs the address check, blocking and the abuse limits below in place first.
- **Abuse limits, later:** organizations per user, providers and projects per organization, harness pods per organization (today one quota of 20 harness pods plus the broker for the whole agents namespace), sign-ups per hour. The model accommodates them as checks in the create handlers and a per-organization quota in the runtime; none is designed here.

## 5. Phases

Each phase is a set of PRs, each leaving `main` deployable to dev and prod.

| phase | delivers | user-visible |
|---|---|---|
| A. Ownership in the schema | migration 000028, organization-scoped queries, the Organization Owner and Provider Manager roles and migration 000029's Owner binding for existing Admins | nothing |
| B. Organization-owned providers and lab | provider and lab routes under `/orgs/{orgID}`, project provider checks in the organization, UI moved | Providers and Lab live inside an organization |
| C. Self-service | anyone creates an organization, `default` ordinary, sign-up switch, first-sign-in Admin, invitations, empty state | new users can start on their own (cloud) or be invited (homelab) |
| D. Operator, not reader | Activity by permission and counts (before the narrowing), Admin narrowed, admin routes and page, blocking | the Admin sees full activity only where it is a member, and counts elsewhere |
| E. No default on new installs | the drop-empty-default migration, flat project create removed | fresh installs start empty |
| F. Cloud readiness | provider address check, per-launch provider egress | can open sign-up safely |

The provider address check (F) is small and could move earlier; it must land before any install sets `HUDDLE_SIGNUP=open`. D must follow A's Owner bindings on every database it deploys to, and within D, Activity scoping ships before the narrowing.

## 6. Decisions (2026-11-16)

The owner answered every open question on 2026-11-16. Each entry gives the question, the options that were on the table, and the decision; the sections above already follow them.

**Q1. First-sign-in Admin versus `HUDDLE_ADMIN_SUB`.** The model says the first user "still" becomes Admin, but today the Admin comes only from `HUDDLE_ADMIN_SUB`. Options: (a) first sign-in only, dropping `HUDDLE_ADMIN_SUB`; (b) first sign-in when no Admin exists, keeping `HUDDLE_ADMIN_SUB` as an optional pre-bind; (c) `HUDDLE_ADMIN_SUB` only. **Decision: (b).** Homelab needs no setting, and cloud sets `HUDDLE_ADMIN_SUB` to close the race on a public URL. Dev and prod already have an Admin, so first sign-in never fires there. Review narrowed "when no Admin exists" to "when the instance has never had one" (section 7, item 1). (2.3)

**Q2. Who manages an organization's providers?** Options: (a) Owner only; (b) Organization Admin too; (c) a dedicated role. **Decision: (c), a Provider Manager role** with `Providers: Read/Create/Patch/Delete` and `HarnessLab: Run` in the organization, bindable to people who are not Owners. The Owner holds it by inheritance; Organization Admin does not unless also bound to it. It is granted by an Owner, or by an Organization Admin who is also a Provider Manager (`db.CanGrant`). (2.2)

**Q3. How is someone added before their first sign-in?** Options: (a) bind by Google subject, as today; (b) email invitations matched at sign-in against the verified email and turned into a binding; (c) invite links with a one-time token, as `docs/plan-high-level.md` phase 10 (multi-user, phase 6 until 2026-11-16) sketches. **Decision: (b), with (c) possible later.** (2.3)

**Q4. What does "delete a user" do?** Options: (a) delete row and bindings, which in `open` mode achieves nothing since they can sign in again; (b) block: refuse sign-in and every live session, remove bindings, keep the row; (c) both. **Decision: (b)**, named "Block" in the UI, with unblock. A hard delete of personal data on request is a separate, later need. (2.3)

**Q5. May the Admin delete an organization that still has projects?** Options: (a) only an empty one; (b) yes, with `cascade=true`, deleting its projects first. **Decision: (b)**, Admin only, behind a typed confirmation in the UI. (2.4)

**Q6. Does the Admin get any Activity view?** Options: (a) none; (b) counts only, everywhere; (c) full Activity where the Admin holds a role, counts elsewhere. **Decision: (c).** In an organization where the Admin holds any role it sees full Activity like any member; everywhere else `GET /api/v1/activity/counts` gives per-organization counts by state with no detail, headline, title or who. (2.7, 2.8)

**Q7. Global roles other than Admin.** Options: (a) keep Manager and globally bound project roles, which would read every organization; (b) remove Manager, re-scope Workflow Manager to organizations, and allow only Admin globally. **Decision: (b).** No route has ever written such a binding, so nothing in use is lost. (2.2)

## 7. Decisions made in review, for Andrew to confirm

The review of this design (2026-11-16) found gaps the owner's decisions did not cover. These are the rules the design now uses; each is a recommendation until Andrew confirms it.

1. **First sign-in is a one-time bootstrap.** It fires only if the instance has never had a global Admin, recorded in `instance_bootstrap`, never because no Admin binding exists at the moment (2.3).
2. **The global Admin cannot be blocked** (409) (2.3).
3. **The last Owner of an organization cannot be blocked**: 409 naming those organizations; the Admin deletes them first (cascade, Q5) or the user adds another Owner (2.3).
4. **Removing a binding needs `CanGrant` on that role**, and the last Organization Owner of an organization cannot be removed by anyone; the last-Organization-Admin guard goes (2.2).
5. **Invitations convert at sign-in only, in both modes**, with `CanGrant` re-checked for the inviter at conversion (2.3).
6. **In `invite-only` mode a user with no binding cannot create an organization** (2.3, 2.4).
7. **Changing a provider's `base_url` clears its stored credential** unless a new one is sent (2.5).
8. **Stored global bindings of roles other than Admin are ignored** by `AuthorizeIn`, not only refused by `CanGrant` (2.2).
9. **Migration 000028 refuses when a project outside `default` references a provider**, and 000029 makes every global Admin Owner of every existing organization (2.1).

