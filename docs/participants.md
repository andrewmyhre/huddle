# Participants, invitations and mentions (IMM-2606)

The server side of collaborative sessions (epic IMM-2604, design and owner decisions in IMM-2605). A session is the shared chat between people and an agent; this adds who is in it, how they get in, and what each may do. The Participants tab (IMM-2607), the Invitations group of My sessions (IMM-2609), the @mention suggestions (IMM-2608) and the "My sessions" filter (IMM-2603) are built on it. Migration `000028_conversation_participants.sql`, handlers in `server/sessionparticipants.go`, queries in `db/query/participants.sql`.

Owner decisions (IMM-2605, 2026-11-22): only members of the session's project can be invited; both the Participants tab and an @mention invite; an invitation must be accepted (Join or Dismiss); participants can message, answer prompts and questions, stop a turn and invite others; only the starter or a Project Manager can turn on Auto, rename, remove participants or delete. Not decided and not built: notifications outside the app, presence.

## The model

`session_participants`: one row per person and session (`user_id` is the OIDC subject, as `session_reads` has it).

| column | meaning |
|---|---|
| `role` | `owner` (who started it) or `participant` (anyone invited) |
| `state` | `invited` (offered, not answered), `joined`, `left` (a participant who left), `dismissed` (an invitee who declined) |
| `invited_by` | who invited them; `''` on an owner row |
| `invited_at`, `joined_at`, `left_at` | when |
| `invite_message_n` | the message whose @mention invited them, if one did |

Rules the table enforces: only people (a `token:` subject or a blank one is refused), an owner is always joined, one row per person. A row goes with its session.

- **The owner row.** A trigger (`sessions_add_owner`) inserts it in the same statement as the session, so no insert path can forget it. A session a project token starts has none: **only people are participants**. Migration `000028` backfilled every existing session's creator as owner, joined.
- **left and dismissed rows are kept** so an invitation reuses the row (and clears `joined_at` and `left_at`). Removing a participant, or cancelling an invitation, **deletes** the row.
- **No new roles.** Casbin still decides who may use the session routes in a project (`docs/roles.md`). Participation narrows that to the people in the session, and the "Project Manager" the rules below mention is a caller who holds `AgentConversations: Delete` (a Project Manager and every role above it; no project token role). Nothing about it is a new permission.

## What a caller may do

For a session a **person** started:

| action | who |
|---|---|
| read it (get, events, stream, participants) | anyone with `AgentConversations: Read` / `AgentMessages: Read` in the project, as before |
| send a message, answer a permission prompt or question, always allow, cancel a turn, send now, move a queued message up, redirect, compact, stop, resume, go back to Ask, invite | the starter, a joined participant, or a Project Manager |
| turn Auto or Auto-accept edits on | the starter or a Project Manager (a participant may switch back to Ask) |
| remove a participant | the starter or a Project Manager. A participant may also cancel an invitation they made themselves |
| delete | a Project Manager (`AgentConversations: Delete`, as before) |
| rename | the starter or a Project Manager: IMM-2610 builds it on `requireStarter` |
| join, dismiss | the invitee, for their own invitation |
| leave | a joined participant (not the starter) |

An invited person who has not joined is **not** a participant: they cannot send, answer or invite until they join. A Project Manager who is not in the session may act in it, but it is not in their My sessions until they join.

**Outside the model.** A **project token** is never a participant, and a session a token started (or one with no recorded starter) has no participants, so for both the routes' role checks apply alone, as before. A person with the roles may still act in a token's session without joining it. Inviting into a token's session needs a Project Manager, since it has no participant to invite. This is why the checks are `requireParticipant` and `requireStarter` in `server/sessionparticipants.go` and why they return early for a token session: it keeps every integration that drives a session with a token working.

**Reconciled with the current checks.** The roles are unchanged. What changed: a Contributor who is neither the starter nor a joined participant no longer reaches another person's session's write routes (403 "you are not a participant of this session"), and turning Auto on needs the starter or a Project Manager on top of `PermissionRules: Create` (docs/roles.md, IMM-2581). The owner's 2026-11-22 decision that a Contributor may turn Auto on stands for the Contributor who started the session. The audit and the reads are as before.

## Routes

All under `/api/v1/projects/{projectID}/sessions/{sessionID}` unless noted. Every change is audited: a `project_audit_events` row of kind `participant` (`GET .../audit-events?kind=participant`), action `invite`, `join`, `dismiss`, `leave` or `remove`, subject `session <id>: <user id>`, written in the same SQL statement as the change. A change that changes nothing (a repeat) writes none.

| route | answer |
|---|---|
| `GET .../participants` | the owner first, then the joined, then the invited; `you` says the caller's state and whether they may invite (`can_invite`) and manage (`can_manage`: remove, Auto). Needs `AgentConversations: Read`. Names come from `GET /api/v1/users`; no email is returned |
| `POST .../participants` `{user_id}` | invite a project member. 201 with the row, **also when the person already has a live row** (owner, joined or invited), which is left alone. A person who left or dismissed is invited again. 403 for a token or a caller outside the session; 422 for an id that is not a person or not a member of the project (the person can read the project's sessions). Needs `AgentMessages: Create` |
| `POST .../participants/join` | the caller accepts their invitation. A repeat answers 200 with the same row; 409 when they have no open invitation |
| `POST .../participants/dismiss` | the caller declines. A repeat answers 200; 409 when they have no open invitation or already joined |
| `POST .../participants/leave` | a joined participant leaves. A repeat answers 200; 409 for the starter and for someone who is not a joined participant |
| `DELETE .../participants/{userID}` | 204. Remove a participant or cancel an invitation (see the table above). 409 for the starter, 404 for someone with no row |
| `GET /api/v1/session-invitations` | the caller's open invitations, newest first, at most 100: session id, organization, project, title, status, `invited_by`, `invited_at` and `message` (the mentioning message, cut to 500 characters). `Authenticated`; a token is refused. An invitation to a project the caller can no longer read sessions in is left out (the Activity listing's readable set) |

Join, dismiss and leave answer the caller's own row, so there is no "invitation id".

## The "mine" scope (IMM-2603)

`?mine=true` on `GET /api/v1/activity` (every query behind it: `ListActivity`, `ListRunningActivity`, `ListOpenActivity`) and on `GET .../sessions` lists only the sessions the caller **started or joined**: a `session_participants` row in state `joined`, which an owner row is. Never an invitation not yet joined, a dismissed or left one, someone else's or a token's. The test is inside the SQL (in `ListOpenActivity` inside the idle part's LATERAL, so its cap of 200 idle sessions is of the viewer's own), so a page is a page of them. The project's history (all sessions of a project, no `mine`) and the admin Activity page keep listing every session the caller may read. A token asking for `mine` on the project list gets 422: it is never a participant. IMM-2603 switched the UI's Sessions list to it: the panel's open-set poll, the failed and interrupted read, the hidden-tab title read and the History pages all send `mine=true` (`ui/src/lib/sessionsController.svelte.ts`), so the list, the tab title marker and the "needs you" count come from the same scope. The one read that does not is `find` (a session named by a `?session=` link), so a link to a session that is not the caller's still opens it. The project page's sessions list and the Activity page do not send it.

## Mentions

`POST .../messages` takes `mentions`: an array of people's ids, at most 20.

- **Checked before anything is sent:** every id must be a person who is a member of the project (422 naming `body.mentions` otherwise), the sender must be a participant or a Project Manager (403), and a project token may not mention (422). The sender's own id and repeats are dropped.
- **On accept**, every mentioned person who has no row in the session is invited (a person who left or dismissed is **only recorded**, so a later mention does not ask them again; an explicit invite from the Participants tab does), with `invite_message_n` set to this message, so the invitation shows it. A participant, or someone already invited, is only recorded. All are recorded in `session_message_mentions` (session, message `n`, person) for the notification later; a repeat of a keyed message (`idempotency_key`) records and invites nothing again.
- The message answers with `mentions` (the checked ids), and `GET .../sessions/{id}` carries each message's `mentions`, so a client renders chips from them.
- A failure after the message is accepted (the invite or the record) is logged and not returned: the message cannot be taken back, and recording is idempotent.

## What the agent sees

Unchanged (IMM-2023, `docs/sessions.md`): each message is prefixed `[From <name>]` on the wire. Mentions are not sent to the agent as such: the text is what the person typed.

## Gaps for the siblings

- **The project's members list was a gap, and IMM-2607 filled it** (see "The members route" and "The Participants tab" below). IMM-2608's @mention suggestions use the same route (see "@mention suggestions" below).
- **Rename** (IMM-2610) should call `requireStarter`.
- **Invitations arrive by polling** `GET /api/v1/session-invitations`; nothing is pushed. IMM-2609 shows them at the top of the Sessions accordion, as a badge on the menu's Sessions entry, in the tab title and as a toast.
- **A mention's notification** is recorded and not sent.
- The Go client (`client/`) does not send `mentions` or manage participants yet.

## The members route (IMM-2607)

`GET /api/v1/projects/{projectID}/members` answers `{members: [{user_id}]}`: the people the invite route would accept, by id, sorted, at most 200 (what one `GET /api/v1/users` takes, so a client names them all in one call). No name and no email, so `TestOnlyMeAndUsersCarryAnEmail` holds; resolve ids with `GET /api/v1/users`. Needs `AgentConversations: Read` and a signed-in person (a project token gets 403: it is never invited).

How it is computed: `db.SubjectsIn` lists every subject bound in the project's domain, its organization's or global (`CasbinAuthorizer.SubjectsIn`, the `SubjectLister` interface); each is then tested with the same check the invite route applies (`isProjectMember`: can read the project's sessions), and a `token:` or blank subject is dropped. So a global Admin is listed (they can be invited) and a person bound only in another project is not. If the authorizer cannot list subjects the route answers 500. This is a new route the issue needed: the picker cannot offer "the project's members who are not participants" without it.

## The Participants tab (IMM-2607)

A third tab beside Chat and Files in the session view (`/?session=<id>&tab=participants`, `ParticipantsPanel`, state in `ParticipantsController`). The tab carries the number of people in the session: the owner and those who joined, not the invitations. Rows read owner first, then joined, then invited ("Not joined yet", "Invited by ..."). What a person sees follows `you` from `GET .../participants`; the server still enforces every action.

| control | shown when | notes |
|---|---|---|
| Invite | `you.can_invite` | opens a picker of the project's members who are not in the session or invited, with a filter by name; each row has an Invite button. Someone who left or dismissed can be offered again |
| Remove | `you.can_manage`, for a joined participant who is not the owner or the caller | asks again before it removes |
| Cancel invitation | `you.can_manage`, or the caller made the invitation | one press |
| Leave | the caller is a joined participant and not the owner | asks again before it leaves |

Failures show the server's message in an alert (a 403 or 409 means the list moved, so it is read again). The people are read when the session opens and each time the tab is opened; nothing pushes changes. Joining or dismissing an invitation is not on this tab: the invitee does that from the Invitations group of the Sessions accordion (IMM-2609, `docs/sessions-dashboard.md`, *Invitations*). Phone: three tabs sit in the top bar, so the icons are dropped and each tab takes the room its words need, which fits 390px without the bar scrolling; at 320px the bar scrolls inside itself, never the page.

## @mention suggestions (IMM-2608)

Typing `@` in the follow-up box of an open session suggests people to mention. The text is free (the server reads the `mentions` array, not the text), so the composer writes `@Name ` where the person picked a suggestion, remembers the id, and sends the ids whose `@Name` is still in the text when the message goes. Delete or edit the name and that person is not mentioned. At most 20 go (the server's cap). Code: `ui/src/lib/mentions.ts` (trigger, filter, insert, which picks are live, the stream chip), the combobox in `Composer.svelte`, the candidates in `ParticipantsController.mentionCandidates`, the send in `SessionController.sendFollowUp`.

- **Who is offered:** the session's joined people (and the owner), then the invited, then the project's other members from `GET .../members` (read the first time an `@` is typed), each by the name `GET /api/v1/users` gives (a person with no name there is not offered). The caller is left out. Matching is a case-insensitive part of the name; the list shows at most 8. A joined or invited person is marked "In this session" or "Invited" and is notified; anyone else is marked "Will be invited" and is invited by the server when the message is accepted.
- **When it opens:** an `@` at the start of the text or after whitespace (an email address does not open it), with the text after it on one line and at most 30 characters. Spaces are allowed because names have them. It closes when nothing matches.
- **Left or dismissed people:** the members route and the participant list do not say who left or dismissed an invitation, so such a person is marked "Will be invited" although the server only records their mention and does not ask again (see Mentions above). The client cannot tell.
- **Keyboard and screen reader:** the field (the WYSIWYG editor, `docs/message-editor.md`; a `role="textbox"` with `aria-multiline`) stays a multiline textbox that announces a popup (`aria-autocomplete="list"`, `aria-haspopup="listbox"`, `aria-expanded`, `aria-controls` while open, `aria-activedescendant`) and the list is a `listbox` of `option`s. Up and Down move the highlight (wrapping), Enter or Tab pick it, Escape closes it for that `@` (and does not close a dialog around it). The focus never leaves the field. A polite status line says how many people there are and, after a pick, "Mentioned X. They will be invited / notified when you send." Enter while an IME composes is the IME's.
- **Phone:** the list sits in the flow just above the field, inside the follow-up box (which scrolls on a phone, so no ancestor clips it), scrolls within 40% of the viewport height, and each row is at least 44px. A tap picks without taking focus from the field (the `mousedown` is held), so the on-screen keyboard stays up. Enter does not send on a phone (a newline there), and with the list open it picks.
- **In the stream:** a message that carries `mentions` shows each `@Name` of a mentioned person as a chip (`.mention`, added after the markdown is sanitised, never inside a link or code). The name must match the text as sent; a message that types an `@name` without carrying that person's id shows plain text.
- **The members read:** the members route answers at most 200 people, so in a larger project the rest are not offered (the session's own people always are). A failed read shows "Couldn't load project members" as a polite status line in place of the list and is retried on the next `@`.
- **Which mentions stay:** a picked name counts while it stands whole after an `@` that starts a word. The longest name the box offers wins at that `@`, so `@Ann Lee` is Ann Lee's and not Ann's; a `.`, `-` or `'` run into more name (`@Ann.Lee`) is part of that name, while `@Ann.` ends it.
- **A refused mention is a failed send:** a 422 on `body.mentions` says "<Name> can't be mentioned here" (the error's `value` is the index of the id sent), or "A mention couldn't be sent; remove it and try again" if it cannot tell; a 403 says "You can't mention people in this session." The text and the picks stay.
- **After a send that mentioned someone** the session's people are read again, so the Participants tab shows who was invited.
- **Not built:** the new-session form (no session yet, so no people), a draft restored after a reload (the picks are not saved, so the typed `@Name` is plain text unless picked again), and a notification outside the app.

## Personal projects (IMM-2739)

A personal organization (`docs/personal-organization.md`) is its owner's alone, but its projects take project-level members, and therefore session participants, by the rule above (a participant must be a member of the session's project; `mayHold` is unchanged, and letting a non-member join one session alone is not planned).

- **Members.** An invitation or binding with a project in a personal organization is allowed; one without is 409 (IMM-2734). The invitation converts at sign-in into a binding in the project's domain, like any other. The member lists the organization (`personal: true`, no `created_by`) and the projects they are bound in, and nothing of its settings, providers, bindings, invitations or instructions; they cannot create a project there. `server/personalmembers_db_test.go` pins this over the real database.
- **The invite-only gate.** A personal binding never counts at sign-in (IMM-2735), so a person invited only to a personal project is refused when the installation is invite-only, and let in when it is open or when they hold another invitation or binding. The same test file runs the real invitation, conversion and gate.
- **The Participants tab.** When the session's project is in a personal organization, the Invite picker adds a form for someone who is not yet a member: their user id (the User id shown with a Copy button on their `/account` page, as on the Access tab) and a box, unticked by default, "Also add to the project as Contributor. They become a project member at once, can see the project, and can leave the project at any time." The Invite button stays disabled until it is ticked, with the reason beside it, because a non-member cannot be invited alone. Ticking it makes the two existing calls in order: `POST /api/v1/orgs/{org}/bindings` with the project, then `POST .../participants`. If the first is refused nothing is invited and the server's reason is shown; if the second fails the person stays a Contributor and the message says so. The server decides who may do either (`RoleBindings: Create` and `CanGrant` for the first), so the form is shown only to someone who may bind in the organization (`organizationAccess(me).canManageBindings`, its Admin or Owner). A member can leave the project on their own (see *Leaving a project*). Code: `ParticipantsController.addAndInvite`, `ParticipantsPanel`, and `SessionView` (which sets `addToProjectIn` from `orgSelection`).
- **Warnings.** The Access and Invitations tabs of a personal organization offer projects only (no "Whole organization", no organization roles) and show `PersonalMembersNote`: a member's sessions can spend the providers the owner added to the organization, and in invite-only mode a project alone does not let anyone sign in. The wording is generic because the invite call cannot know the address's other bindings.

## Leaving a project (IMM-2764)

A member removes their own project binding with `DELETE /api/v1/projects/{projectID}/bindings/me` (the id or the slug). It matters most in a personal organization, where the owner can bind anyone to a project with no consent.

- **What it removes.** Every binding the caller holds in the project's own domain, and nothing else: never their organization-level or global binding, another person's, or the sessions they started (those stay). `db.LeaveProject` reads and removes under the binding lock. Works the same in a personal and a team organization.
- **Who.** Needs a session and `Projects: Read` in the project (so a person bound only to Secrets Manager cannot call it); a project token is 403. 404 when the caller holds no binding in the project itself, for example an Organization Manager who reaches it through the organization.
- **Managers may leave.** There is no last-manager rule: Organization Manager, Admin and Owner inherit Project Manager, and an organization always keeps an Owner, so the project is never orphaned.
- **The UI.** A "Leave project" button on a row of the Projects page, shown only when `/me` lists a role in that project's own domain (`projectAccess(me).canLeave`), with a confirmation.
- **Tests.** `server/projectleave_test.go` over the real database and enforcer, `ui/src/routes/projects/page.test.ts`.

## Tests

`ui/src/lib/mentions.test.ts`, `Composer.mentions.test.ts`, `followMentions.test.ts` and `SessionStream.mentions.test.ts` (the @mention suggestions). `server/sessionparticipants_test.go` (handlers over the in-memory store in `server/participants_fake_test.go`: the owner row, the whole lifecycle with its audit, who may invite and remove, a table of every action against starter, participant, non-participant and manager, a token's session, mine, invitations, mentions), `db/participants_test.go` (Postgres, run in CI: the trigger and backfill, every constraint, every state change and its no-rows answer, the mine filter in each query including the idle cap, the invitations list, mentions).

## Shared sessions in the lists (IMM-2713)

A session is shared when more than one person is in it. `GET /api/v1/activity` rows and `GET /api/v1/session-invitations` rows carry `participant_count`: the session's participants in state invited or joined, the starter included. A session a project token started has no owner row, so the token counts as its starter (1): a Project Manager can invite people into it (`mayInvite`), and one invitee there makes it shared (2). The field is absent only when the count is 0, which a session with no participants and an owner row cannot reach. A pending invitation counts, so a session already shared with someone who has not joined reads as shared; one who left or dismissed does not. The count is a correlated subquery in the list statement, so a page costs no further query. The UI marks a row with the participants glyph (the Participants tab's icon) when the count is above 1, in the Sessions accordion, its invitations, and the Activity dashboard and project session lists; the glyph has the tooltip and hidden text "Shared with N people".
