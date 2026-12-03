# Granular permissions on project tokens (IMM-2468)

> **Status (IMM-2844).** This page records the 2026-11-19 decisions for a
> project token's custom permissions (IMM-2468). Epic IMM-2836 later added
> organization and install tokens with their own allow-lists and ceilings
> (decisions 1-7 of that epic: install tokens are operator reads only, a token
> keeps its set when its creator loses rights, only Custom tokens may create
> projects, install tokens expire within 365 days, org tokens are managed with
> `Organizations: Patch`, every kind is audited by name and role, and rotation
> has a 24 hour grace). Where this page says "a project token", the others
> follow the same shape; the single account of all three is
> `docs/project-tokens.md`. Two rows below changed: token create, revoke and
> rotate now write `project_audit_events` rows (kind `token`, name and role,
> never the set), and "anything organization-scoped" is out of a project
> token's allow-list only (an organization token may hold `Projects: Read`
> and `Projects: Create`).

Owner request, 2026-11-19: choose a project token's permissions per resource
and verb when minting it (for example `AgentConversations` Read and Create,
`ProjectFiles` Read, Create and Patch) instead of picking one of the fixed
roles. The behaviour is in `docs/project-tokens.md`; this page records the
design questions the issue asked to settle first and the answers taken.

The owner may override any of these. They were chosen as defaults, in the PR
body's "Decisions taken", so the build could go ahead.

## Decisions

| question | answer |
|---|---|
| Custom rules or any project-scope role? | Custom: a token holds a chosen set of (resource, verb) pairs, scoped to its one project. The three fixed roles stay as presets that fill the grid. |
| What can a token never hold? | Secrets, ProjectEgress, RoleBindings, the Projects resource (a project's tokens are managed under `Projects: Patch`, so granting it would let a token mint tokens) and everything organization-scoped. Implemented as an **allow-list** (`db.GrantableTokenPermissions`), not a deny-list: a resource added to the role graph later is not grantable until someone adds it. Today it is `AgentConversations`, `AgentMessages`, `Requests` and `ProjectFiles`, each with the verbs a route declares plus the Own variants. |
| Ceiling | Checked at mint: every permission in the set must be one the creator holds in that project (`ceilingMissing`, through `Authorizer.Authorize` in the project's scope), and an Own verb counts as held when the creator holds the full verb, since no user role grants an Own verb. A creator who does not hold one gets 403 naming it. |
| Later loss of the creator's rights | The token keeps its set. Documented, not enforced. Narrowing or revoking on loss is a follow-up. (A **blocked** creator already stops their tokens, IMM-2256, and that still applies.) |
| Storage | A `project_tokens.permissions text[]` column plus the role value `Custom`, not casbin `p` rules per token subject (below). |
| Audit | The set is recorded at mint on the token's row, which is never updated and is kept when the token is revoked, and in the `project token created` log line. The set is still never in an audit row (that table's `subject` is capped at 200 characters and a full grid is longer); since IMM-2839 create, revoke and rotate each write a `project_audit_events` row, kind `token`, carrying the name and role only. |
| UI | The Tokens tab shows a checkbox grid, one group per resource and a tick per verb with 44px targets, and the fixed roles as one-tap presets that fill it. A set that equals a preset is sent as that role, any other as `permissions`. Theme tokens only. |

## Why a column, not casbin rules

`db.AuthorizeRole` answers "does this role definition grant X": it reads the
global `p` rules of a role name, and a token has no `g` binding (the row is
the binding). A per-token set needs one of two things:

- **casbin `p` rules per token subject.** The token's own rules would have to
  be written at mint and removed at revoke and expiry (expiry has no event,
  so a sweeper), `AuthorizeRole` would have to accept a token subject as a
  "role" (it refuses anything that is not a role name, on purpose), and every
  write is a policy write that IMM-2194 now propagates to every API pod with a
  NOTIFY and a reload. A mint would then cost a policy reload per pod.
- **a column on the row.** The set travels with the token the middleware
  already loads (`GetProjectTokenBySecret`), so the guard decides from the
  row: no second lookup, no cleanup, nothing to reload, and revoking or
  expiring the row ends it by itself. `Token.Allows` is the one place that
  chooses between the role's rules (`db.AuthorizeRole`) and the stored set.

The column is the smaller change and has no failure mode that outlives the
token. The cost is that a token's set is not visible to casbin tooling: it is
visible in the token list instead.

The table's CHECK ties the two columns together: `role = 'Custom'` exactly
when `permissions` is non-empty. A Custom row with no set, or a fixed-role row
with a stray one, cannot exist, so `Token.Allows` never has to guess which one
wins.

## The risk, stated plainly

A Custom token can hold what no fixed role can: `AgentConversations: Delete`
(delete any session of the project, with its history), and a
project-wide `Patch` on sessions (rename any), messages and requests
(edit or answer anyone's), plus `ProjectFiles: Delete`. The fixed roles hold
none of these. A leaked Custom token with them can destroy a project's
session history, so mint such a token short-lived (`expires_at`) and
give it only what the client calls. Only someone who holds `Projects: Patch`
and each permission themselves can mint it.

## What the ceiling does today

Every permission on the allow-list is held by every role that holds
`Projects: Patch` (an Organization Manager inherits Project Manager, which
inherits Contributor, and the global Admin holds none of them in a project it
is not bound in), so with today's roles the ceiling refuses nothing a caller
who can reach the route could ask for. It is there for the day a role is added
that can manage tokens but holds less, and it is exercised with an
authorizer that holds less (`TestProjectTokensCustomRefused`) and over a real
memory enforcer (`TestCeilingMissing`). Whether the check is worth keeping
before such a role exists is the owner's call; it is a few lines.

## Follow-ups, not built

- Narrow or revoke a token when its creator loses a right it was minted with.
- Add more resources to the grid (workflows, permission prompts) when a route
  a token needs declares them. Each is one line in `db/project_tokens.go` and
  one in the grid, and the OpenAPI enum and the UI's types follow.
