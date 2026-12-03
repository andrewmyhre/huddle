# Users: names and emails for user ids

IMM-2202. Every person-shaped id the API returns (`created_by` on sessions, messages, projects, organizations and project tokens, `answered_by`, and the subject of a role binding) is an OIDC subject, a Google account id. The user directory maps a subject to the person's name, and to an admin in scope their email.

The server keeps the table, records sign-ins into it and answers the lookup route; the UI resolves the subjects it shows through `userDirectory` (below).

## The table

`users` (migration `000019_create_users.sql`): `subject` (primary key), `name`, `email`, `picture`, `first_seen`, `last_seen`. There are no passwords and no profile editing: the IdP is the source of truth.

- **Written only by sign-in** (`SignInGate.WithUsers`, core's `OnSignedIn` hook, `SignInGate.OnSignedIn` in `server/signin.go`), from the verified ID token, every time, and only for someone the sign-in gate let in. A name longer than 200 characters (`MaxNameLength`, counted in runes) is cut there. A later sign-in replaces name, email and picture, an empty claim included, so an email Google no longer says is verified is cleared rather than kept (`email` is set only when `email_verified` is true, in core's `Google.Exchange`). `first_seen` stays; `last_seen` moves.
- **A directory failure never blocks sign-in.** The write has 2 seconds (`recordTimeout`), so a stalled database delays the callback by at most that much. A failure is logged (`record user in the directory`) and the old row, or the raw subject, is shown until the next sign-in.
- **A subject with no row** (bound before a first login) shows as its raw subject.
- **A project token is never a user.** Its `created_by` is `token:<name>`, and the table's CHECK refuses a subject that is empty or starts with `token:`.
- `picture` is stored for a later avatar but not returned yet.

Queries: `UpsertUser` and `GetUsersBySubject` in `db/query/users.sql`.

## GET /api/v1/users

`?subject=a,b,...`, comma separated, at most 200 (the Activity page's largest listing; more is 422), each at most 255 characters as a binding's subject is (`MaxSubjectLength`, counted in runes as Huma's `maxLength` on a binding counts them, so any subject a binding accepts can be looked up; longer is 422). The answer is `{"users": [{"subject", "name", "email"?}]}`, one per subject that has signed in, in the order asked, duplicates once. A `token:<name>` is never looked up, and a subject with no row is left out, so the caller shows the raw subject.

Any signed-in user may call it (`Authenticated`). A project token is refused (403) by the guard, as on every Authenticated route: people are meant to use OAuth, and a token's own `created_by` needs no lookup. So the Go client, which is used with tokens, gets no lookup call.

### Who sees an email

Owner decision, 2026-11-15: admins and organization admins see the emails of everyone in their scope; everyone else sees names only.

| caller | sees the email of |
|---|---|
| global Admin (`Users: Read` in the global domain) | everyone |
| Organization Admin or Organization Owner of X (`RoleBindings: Read` in X) | anyone bound in X or in one of X's projects: the people whose bindings it already manages |
| a role other than Admin bound globally | nobody else: a stored global binding of any other role is ignored (IMM-2254) |
| global Admin, on `GET /api/v1/admin/users` and its block routes | everyone (the Admin routes of IMM-2256 return it too) |
| anyone | themselves (`GET /api/v1/me` shows it too) |
| everyone else (Organization Manager, Provider Manager, Contributor, ...) | nobody else |

An Organization Admin can bind any person into its organization, even with the least role, and so read that person's email. This is accepted by design (owner's call, 2026-11-15): binding someone already makes them part of the organization the admin manages.

The check is per subject (`emailScope` in `server/users.go`): the subject's bindings (`db.RoleBindingsOf`), each project binding mapped to its organization through the projects list, then the caller's permission there. Every failure hides the email: unreadable bindings, an unreadable projects list, a failed permission check. A binding in a project that no longer exists puts its holder in no organization.

### Why a lookup route and not a user object in every response

The issue left the choice open. An email is personal data, and this route is now the only one besides `/me` that can return one. Every other response keeps carrying the bare subject, so the visibility rule lives in one handler, and `TestOnlyMeAndUsersCarryAnEmail` (`cmd/huddle-go/users_test.go`) checks, from the OpenAPI spec, that no other operation's response schema has an email property at all. A new response with an email field fails that test until its access rule has been thought about. Embedding would have put an email-bearing object in a dozen responses, each needing the same rule and the same test.

The cost is one more request when a page meets subjects it has not resolved yet. The UI caches the answer per subject for the life of the page, so a page that polls (Activity) does not ask again on every poll.

What the spec test cannot see: a free-form value typed `any`, such as a session event's payload, has no properties to check. Those come from the harness, not from the user directory.

## In the UI

`ui/src/lib/userDirectory.svelte.ts` holds one `UserDirectory` for the page (`userDirectory`). A component calls `want(subjects)` for the ids it shows and `label(subject, meID)` to show one.

- **Batching.** Every `want` in one tick is gathered into one `GET /api/v1/users` (`listUsers` in `ui/src/lib/api/index.ts`), split into batches of 200. A subject is asked about once: its answer, a name or "not found", is kept until the page is reloaded, and a subject already on the way is not asked again. A `token:<name>` and an empty id are never asked about.
- **Failure.** A failed lookup leaves the raw subject showing. Nothing is retried on a timer: the next `want` at least 30 seconds (`RETRY_MS`) after the failure asks again. A page that polls (Activity) calls `want` on every poll, so it retries soon after the 30 seconds; a page that does not poll (the organization page) retries only when the subjects it shows change, or on a reload. A polling page therefore does not hammer a failing route.
- **Too long.** A subject over 255 characters (`MAX_SUBJECT_LENGTH`, counted in code points as the server counts runes) is never asked about, since the route would refuse the whole batch with a 422; it shows raw.
- **Sign-out** clears the directory (`userDirectory.clear()` in the Sessions dashboard's `onSignOut` (`ui/src/routes/+page.svelte`)), so the names and emails the signed-out user could see do not outlive the session in the tab.
- **Labels.** `label` gives "you" for the signed-in user, the name once known (a blank name counts as none), and otherwise the subject as is, so a token and a never-signed-in subject read as before. `author` is the chat label on a user message (IMM-1995): the signed-in user's own name with "(you)" after it (plain "You" until the name is known), a token as is, the name, else the email's local part, else "Someone". Every user message carries it, solo sessions included. `title` gives the email (only where the API returned one) and the subject, for a tooltip, when a name is shown.

Where names show:

| surface | shows | tooltip |
|---|---|---|
| Activity panel and full view (`ActivityPanel.svelte`) | "started by" in the meta line | the same |
| Organization page role bindings (`orgs/[org]/+page.svelte`) | the name, with the subject beside it in mono | the email and subject; the Remove button is named after the person |
| Permission prompts and questions (`PermissionPrompt.svelte`, `QuestionCarousel.svelte`) | "Denied by", "Answered by" the answerer, "you" for the signed-in user | none |

No UI shows a message's `created_by`, or a project's member list, today; the organization page is the only membership list. The `created_by` of projects, organizations and tokens is not displayed either. When one of those is added it should go through `userDirectory.label`.

## Not done

- An invitation link, and sending the invitation by email: the inviter tells the person (design decision Q3, option (c) is possible later). The UI for invitations is on the organization page (IMM-2250, below).
- Hiding an invitation's address from a caller who can see the organization's bindings: they see both.

## Invitations by email (IMM-2248)

Binding someone before their first sign-in needs their subject, which nobody can learn before they sign in. So an Owner or Organization Admin invites an **email** instead (design: `docs/self-service-organizations.md` 2.3 and decision Q3), and the invitation becomes an ordinary binding at the person's sign-in.

- **Table** `organization_invitations` (migration `000032_organization_invitations.sql`): organization, optional project, `email`, `role`, `invited_by`, `created_at`, `expires_at` (14 days, `InvitationTTL`). The email is stored normalized (`NormalizeEmail`): trimmed and lower-cased, a bare address only (no display name, at most 254 characters); the table's CHECK refuses anything else. Dots and plus-tags are not touched: the address Google verifies is the one it reports. One pending row per place, email and role (409 on a duplicate; an expired one does not count). Deleting the organization or the project deletes its invitations (a composite foreign key also keeps the project inside the organization).
- **Routes** (`server/invitations.go`): `POST /api/v1/orgs/{orgID}/invitations` (`{email, role, project?}`, 201) needs `RoleBindings: Create` in the organization and `CanGrant` on the role in the place, exactly as a binding does; `GET` needs `RoleBindings: Read` and lists the unexpired invitations of the organization and its projects; `DELETE .../invitations/{invitationID}` needs `RoleBindings: Delete` and `CanGrant` on the invitation's role, like removing a binding (404 for an id of another organization). The invitee is emailed (`docs/organizations.md`, "Invitation email"); `POST .../invitations/{invitationID}/resend` sends it again. These responses are the only ones besides `/me` and `/users` with an `email` property, shown to whoever can see the organization's bindings (`TestOnlyMeAndUsersCarryAnEmail` lists them).
- **Conversion** happens at sign-in only, in both signup modes, never mid-session (`SignInGate.SignIn` step 3, `Invitations.ConvertInvitations`): after the bootstrap step and before the open / invite-only decision. It runs for every subject with a **verified** email: an unverified email is never put into the identity (core's `Google.Exchange`), and the gate asks the converter for nothing without one, so an unverified address matches nothing and consumes nothing. Matching is on the normalized email, so case does not matter. A subject who already holds a binding is converted too (an invitation to a second organization); a failure then is logged and never refuses them. For an unbound subject a failure to read or write is 503, fail closed in invite-only mode; in **open** mode it is logged and the subject is admitted as if they had no invitation (it would let them in anyway), and the invitation converts at their next sign-in.
- **The inviter is checked again.** Each invitation is bound as its inviter through `db.Bind`, which asks `CanGrant` now. If the inviter was removed, demoted or blocked, the invitation is **void**: it is deleted, logged (`invitation void`, with the invitation id, place, role, inviter and invitee subject, never the email) and grants nothing, and the user is not let in through it in invite-only mode. Only a fault writing the policy leaves the invitation pending, to be retried at the next sign-in.
- **The lock is not on the common path.** `ConvertInvitations` first reads the pending invitations for the email without the binding lock, bounded by a 3 second timeout, and returns if there are none; only with one does it take the lock and read again (the row may be gone). A sign-in with no invitation never takes the binding lock.
- **One use only.** A converted invitation is deleted in the same run. The list, each bind and each delete run under the binding lock, so two simultaneous sign-ins for one invitation convert it once; a second replica can at worst write the same binding row twice, which is the same row.
- Expired invitations are not listed and grant nothing, but their rows stay until the same email is invited to the same role in the same place again (or the organization or project goes). Nothing sweeps them.

## Blocking users (IMM-2256)

The Admin's "delete user" (design decision Q4) is a block: the person is refused and loses their bindings, and the `users` row stays so they can be unblocked. Routes (`server/adminusers.go`), all global Admin only:

| route | permission | answer |
|---|---|---|
| `GET /api/v1/admin/users?limit=&after=` | `Users: Read` | One page (default 50, at most 200) in subject order: `subject`, `name`, `email`, `first_seen`, `last_seen`, `admin`, `organizations` (the slugs of every organization the user holds a binding in, directly or through a project, sorted), `blocked`, `blocked_at`, `blocked_by`; `next_after` for the next page. The Admin sees every email, as `GET /api/v1/users` already gives it. |
| `POST /api/v1/admin/users/{subject}/block` | `Users: Delete` | The user, blocked. 409 for yourself, for the global Admin, and for the last Organization Owner of any organization (the answer names them by slug). 404 for a subject with no `users` row (never signed in) or one that cannot be a user. Blocking a blocked user changes nothing and keeps the first blocker. |
| `DELETE /api/v1/admin/users/{subject}/block` | `Users: Delete` | The user, unblocked. They may sign in again; the bindings the block removed are not restored. 404 for no row; unblocking an unblocked user changes nothing. |

What a block does, in this order inside the binding lock (`Enforcer.Atomically`, so a bind or an unbind cannot interleave):

1. Refuses (409) the caller, a global Admin, and a sole Owner. "Sole" counts other Owners that are not themselves blocked; a binding in an organization that no longer exists holds nothing back.
2. Marks the row (`users.blocked_at`, `blocked_by`, migration `000033`) and adds the subject to the guard's set. From here the user is refused everywhere.
3. Removes every binding the user holds, in every domain (`db.RemoveBindingsOf`), and deletes the invitations they made (`DeleteInvitationsByInviter`). If either fails the answer is 500, the user is already refused, and blocking again finishes the job.

**Sign-in.** Step 1 of the gate (`SignInGate.SignIn`, `WithBlocked`): a blocked subject gets 403 in both modes before the bindings, the bootstrap and the invitations are read, so an invitation waiting for their email is neither used nor consumed. It reads the database (`IsSubjectBlocked`), not the cached set, so a block holds on the next sign-in on any replica. A failed read is 503.

**Live sessions** are Redis values with no index by user, so the block deletes nothing. The guard (`guard.check`) refuses a session whose user is in `BlockedUsers`, 403 "this account is blocked", on every route that is not Public, Authenticated ones included. The set is in memory, updated at once by a block or unblock made in this process and re-read every `BlockedRefresh` (15 seconds) so another replica's block reaches it; startup fails if the first read fails, and a failed later read keeps the old set. A block or unblock made while a refresh is reading is re-applied after its swap, so it is not lost until the next timer (`BlockedUsers.Refresh`).

**Project tokens.** A project token made by a blocked user is refused, 403, on every route (`guard.checkToken`, by the token's `created_by`, using the same set and refresh). Unblocking the creator restores it. Tokens made by others are untouched.

**Running sessions.** A block does not stop sessions the user already started: the harness hub is per launch, so they keep running until they end. New launches are refused, because the user's session and tokens are.

**Invitations.** A blocked inviter's invitations are deleted at block time, and the conversion check (`CanGrant` for the inviter) would void them anyway because the block removed the inviter's bindings. An invitation for a blocked person's email stays pending until it expires and converts after an unblock.

**Not done.** A blocked person can still be bound again by an Owner through the bindings route; they stay refused, and they do not count as an Owner for the last-Owner rule above.

## Tests

UI: `ui/src/lib/userDirectory.test.ts` (labels, the email only where given, one batch per tick, no token, empty id or over-long subject asked (multibyte and astral cases), nothing asked twice, batches of 200, the retry wait), `listUsers` in `ui/src/lib/api/index.test.ts` (one comma-separated `subject`), a test per surface in `routes/sessions/page.test.ts`, `ActivityPanel.test.ts` and `routes/orgs/[org]/page.test.ts` (the project page's `ProjectConversations.test.ts` went with the page, IMM-2554) (including "you" for the user's own answer, threaded from `routes/[...path]/page.test.ts`), and the sign-out clear in `routes/page.test.ts`.

Server:

- `server/invitations_test.go` (real Postgres and enforcer) and `server/signin_gate_test.go` (fakes): the routes' authorization caller by caller, the create rules, conversion in both modes and for a project role, case-insensitive matching, an unverified email matching nothing, a void invitation (inviter removed, inviter demoted) with a valid one still honoured, expired and revoked, one use only, the 12-way race, a failed policy write leaving the invitation, cascade on organization and project delete, and the gate order on fakes; `db/invitations_migration_test.go` for the table's constraints and the down.
- `server/users_test.go`: the visibility table above caller by caller over the real role definitions and guard; the negative test (for each non-admin, the raw answer about everyone holds no address but the caller's own, searched as text so a leak under any field name is caught); `token:<name>` never resolved and a project token refused; duplicates, order, blanks, the 200 limit; the 255-rune subject limit, in ASCII and multibyte; failing closed on each read; a binding in a deleted project; sign-in recording, replacing, clearing an unverified email, keeping `first_seen`, not recording a refused sign-in, the 200-rune name cut, the 2 second write deadline, and not blocking sign-in when the directory fails or stalls.
- Blocking (IMM-2256): `server/adminusers_test.go` (Admin-only caller by caller, the list and its paging, the live session refused with its record still in the store, each 409 and 404, the last-Owner rules, half-finished blocks, unblock, the set), `server/signin_blocked_test.go` (the gate on fakes: both modes, before bindings, bootstrap and invitations, 503 on a failed read), `server/adminusers_db_test.go` and `server/signin_blocked_integration_test.go` (real Postgres and Redis: store, bindings reloaded by a fresh enforcer, invitations, sign-in through an invitation, session end), `db/user_blocks_test.go`, `db/user_blocks_sql_test.go` (migration and queries).
- `db/users_test.go`: the migration and both queries against Postgres, each SET term on its own, `first_seen` kept, `last_seen` moved, the CHECK.
- `cmd/huddle-go/users_test.go`: the route is Authenticated, and only `get-me` and `list-users` can carry an email.

## Invitations in the UI (IMM-2250)

The organization page (`ui/src/routes/orgs/[org]/+page.svelte`) has an Invitations section for whoever holds `RoleBindings: Read, Create, Delete` there (the same `canManageBindings` gate as the bindings): a list of pending invitations (email, role, scope, inviter, expiry) with Revoke, and an invite form (email, where, role). The role list is the binding form's: project roles, plus the organization roles the caller may grant (`grantableOrganizationRoles`) when the invitation is for the whole organization. The email gets only a shape check (something@something) before the request; the server decides. After inviting, the page says nothing was sent and the person must sign in with Google using exactly that address, and sees the organization after their next sign-in. A 409 (already pending), 403 and 422 appear in the form and take focus; a refused revoke appears above the list. There is no invitation link yet (design decision Q3, option (c)).
