# Email

An organization's email backend (IMM-2753, epic IMM-2752): where mail sent by its agents leaves from. The Huddle Mail tool that sends through it is IMM-2754 (see the end of this page); the rest of this page covers the backend, its settings and the test send.

## What it is

One backend per organization, either:

- **AWS SES** (SESv2 API): region, access key id, secret access key. The call is signed by the AWS SDK for Go v2 (`sesv2`) and goes only to AWS's own regional endpoint. One attempt per send, never retried, because SendEmail is not idempotent and a retry after an ambiguous failure could deliver twice.
- **SMTP**: host, port, TLS mode (`starttls` or `implicit`; there is no plaintext mode, and a server that does not offer STARTTLS is refused before the password or the message is sent) and an optional username and password (PLAIN, only over TLS).

Plus the **sender address** (the From address), an optional **sender domain** the organization controls, and an **address template** (the local part, using `{project}` and `{org}`, default `{project}.{org}`) so a project's mail can come from `roadmap.acme@mail.acme.example`. A name pair too long for the 64 byte local-part limit falls back to the sender address. `enabled` switches the backend off without losing it.

## Secrets

The secret access key and the SMTP password are **write-only**. They are sealed with secretbox (the credentials key), bound to the organization and the column, and opened only to build a sender. No answer, audit row, log line or error text carries one: an answer says `has_secret` or `has_password`, and a backend's error text has any secret removed before it is shown.

A PUT that leaves a secret out keeps the stored one, but only while what it is sent to is unchanged: the SES access key id, or the SMTP host, port and username. A new destination needs the secret typed again, so an administrator cannot point a stored password at a server of their own.

## SMTP host rule

The API dials an SMTP host itself, so the host must be public, the rule an MCP server's url follows (`docs/mcp-servers.md`): not loopback, private, link-local, shared, multicast or reserved, no cluster or local name, and every address it resolves to public. It is checked when the backend is saved and again, on the address actually dialled, at every send.

## API

| Route | Permission | Body |
|---|---|---|
| `GET /api/v1/orgs/{orgID}/email` | OrganizationIntegrations: Read | `{configured, kind, enabled, sender_address, sender_domain, address_template, ses{region, access_key_id, has_secret}, smtp{host, port, tls, username, has_password}, updated_by, updated_at}` |
| `PUT /api/v1/orgs/{orgID}/email` | OrganizationIntegrations: Patch | replace; 422 names the rule broken |
| `POST /api/v1/orgs/{orgID}/email/test` | OrganizationIntegrations: Patch | `{sent_to, message_id}`; 409 with no backend, 422 with no verified caller address, 429 over the rate limit, 502 when the server cannot be reached (fixed text) or with its refusal |

An Organization Admin and Owner hold both permissions (`docs/roles.md`). Until IMM-3005 these routes were checked as `OrganizationEmail: Read` and `Patch`; that resource is folded into the integration resources (ADR 0004 section 7.1) and the same two roles hold the new ones. The backend also shows in `GET /api/v1/orgs/{orgID}/integrations` as the `email` kind (`docs/integrations.md` "Email"), enabled as the backend is; it is still edited only here (the generic integration `PUT` and `DELETE` refuse it with 409, because they would skip this route's checks). The test goes to the caller's own address only, through the saved backend, enabled or not, and only when the signed-in session has an email address: the sign-in keeps one only when the provider says it is verified (`TestUnverifiedEmailIsNotShown`), so an unverified address is refused with 422. A failure to reach the SMTP server (dial, greeting, TLS) is one fixed 502 with no address, banner or certificate detail, since a test makes the API connect to an administrator's host; the cause is in the log, with secrets removed. A login or recipient refusal from a server that did answer is shown. Tests are limited to 5 every 10 minutes per organization (429). Each save writes an `organization_audit_events` row (kind `email`, action `set`, subject the backend kind). The Email tab of the organization page (`/orgs/{org}/email`) is the UI.

## Code

- `mail/`: `Sender`, `Message` (validated: no header injection, bare addresses, size limits), SES and SMTP senders, `Identity` (sender address and template), `Fake` for tests. No test sends a real message or calls AWS: SMTP is tested against an in-process server, SES against a fake HTTP endpoint that recomputes the SigV4 signature.
- `server/organizationemail.go`: the routes, and `SenderFor`, which Huddle Mail calls to get an organization's sender and identity.
- Storage: the organization's `organization_integrations` row of kind `email` (migration 000104, IMM-3006; it was the table `organization_email_backends`, migration 000040). `config` holds the public settings (`kind`, `sender_address`, `sender_domain`, `address_template`, `ses_region`, `ses_access_key_id`, `smtp_host`, `smtp_port`, `smtp_tls`, `smtp_username`), and the one sealed `secrets_ciphertext` box holds `ses_secret_access_key` or `smtp_password`, bound to the row id by `integrationAAD` like every integration's secrets.

## Moving to organization integrations (IMM-3006)

Migration 000104 drops `organization_email_backends`. **No email data is carried across**: the old table sealed each secret as its own box under the organization id, an integration row seals all secrets as one box under its own id, and only the running API holds the credentials key that could convert one into the other. The owner chose to have each organization enter its email settings once (decision of 2026-12-04, IMM-3006). After the upgrade `GET .../email` answers `configured: false` until an administrator saves the backend again on the Email tab (same routes, same fields; the secret must be typed again). Until then Huddle Mail answers as it does for an organization with no backend, and a project's opt-in shows `backend: none`.

The migration also reserves the built-in MCP server names in the database (`huddle`, `huddle_mail`, `huddle_goal`, `huddle_github`, `huddle_slack`, `huddle_google`). It refuses to run, with an error naming each project (or organization, or the install tier) and the server, when any MCP server already uses one of them. It renames nothing: a rename would change the tool names that permission rules and tool selections refer to. Rename or remove those servers, then migrate again. The create routes refuse the same names with 422 (`validateMCPName`).

**Rollback.** Down recreates the empty `organization_email_backends` and restores the old name check (only `huddle` reserved). It does not move anything back: settings entered after the upgrade stay in `organization_integrations` (the older code never reads them) and have to be entered again on the older code. Re-running Up is safe: every step is `IF EXISTS`, and the clash check passes once no server uses a reserved name.

## Huddle Mail: the send_email tool (IMM-2754)

Huddle Mail is a built-in MCP server the API's MCP proxy serves itself ([mcp-servers.md](mcp-servers.md)). It has no URL, no credential and no pod. Its name is `huddle_mail`, so the agent sees `mcp__huddle_mail__send_email`. The name is reserved: no project server can take it. It is the only tool. There is no tool that lists or searches users.

**Opt-in.** A project has the server only when it has a row in `project_huddle_mail` (`IsProjectHuddleMailEnabled`). A Project Manager switches it on the project's MCP servers tab (IMM-2755): a Huddle Mail row with a switch, off by default, saying that only Huddle users can receive mail, that every send needs approval and that mail goes out through the organization's email backend. `GET` and `PUT /api/v1/projects/{projectID}/mcp-servers/huddle-mail` read and write it with `ProjectMCPServers: Read` and `Patch`; the answer is `{enabled, backend, organization_id, organization_slug}`, `backend` being `ready`, `none` or `off`. Switching on is 422 unless the backend is `ready` (the tab shows why, and links to the organization's Email tab to a caller who may manage the organization); switching off always works, drops the always-allow rules for the tool and writes an audit event (kind `mcp_server`, subject `huddle_mail`). A session launched afterwards gets the tools (new session or Restart, as for any server). Without the row a launch does not list it, and a session launched while it was on is refused on its next list or call. Every list and call reads the row again.

**Approval.** Every call waits for a person, in every permission mode (an MCP tool is never allowed by a mode, see [mcp-servers.md](mcp-servers.md#permissions)). The prompt shows the whole tool input, but it cuts that input at 16 KiB, so a call whose raw arguments are over 12 KiB is refused whole and the text is capped at 8 KiB: nothing the call carries (`cc`, `attachments`) can sit past the cut. No always-allow rule is ever stored for the tool: `validateMCPToolRule` refuses `mcp__huddle_mail__*` with its own message and the prompt does not offer one, so every send asks. The refusals below run after that approval, because the harness asks before the API is told of the call; a refused call is a tool error and nothing is sent.

**What `send_email` takes.** `to` (1 to 10 addresses), optional `cc` (10 recipients in `to` and `cc` together), `subject` (one line, at most 200 bytes), `text` (at most 8 KiB, plain text only: there is no `html`, and an `html` argument is refused) and optional `attachments` (at most 5 project file paths, 10 MiB together).

**Refusals** (each a tool error with a fixed text, and nothing is sent):

| Guard | Rule |
|---|---|
| Recipient | Each address must belong to a user row with a non-empty email (the sign-in keeps an address only when the provider verified it) who is not blocked, matched without regard to case (`GetHuddleMailRecipient`). The message goes to the address as the users table stores it. An unverified user, a blocked user and a stranger get the same words, "is not a Huddle user". Accepted risk: the answer tells the agent whether an address is a Huddle user. |
| Attachment path | A plain path relative to the project folder: no empty, `.` or `..` segment, no leading or trailing slash, no backslash or control character. The files broker confines it to the project's folder again. |
| Rate limit | A session may make 10 attempts an hour and an organization 50. A failed attempt counts, a refused one does not. Counted from `huddle_mail_sends`, in this process under a lock. Two API replicas can together overshoot by the calls in flight. |
| Organization backend | The organization must have an enabled backend (above). No backend and a backend switched off are different texts. |
| Opt-in | The project must have opted in. |

**The message.** From is `<Project> (<Organization>)` at the organization's sender address (or the template address at its sender domain). Reply-To is the person who started the session, when they have a verified address. The text ends with "Sent by a Huddle agent in <Project> (<Organization>)". A backend's failure reaches the agent only as one of four fixed texts (rejected by the backend, throttled, not authorised, unreachable), because SES errors can carry ARNs and account ids; the detail goes to the log with secrets removed. A call cut off by a cancelled or expired context is recorded `unknown`, not `failed`, and the agent is told it is not known whether the message went.

**Audit and notice.** Each attempt writes a `huddle_mail_sends` row (project, organization, session, who started the session, recipients, subject, status `pending`, then `sent`, `failed` or `unknown`, and the backend's message id). Rows outlive a deleted project (`project_id` becomes NULL and `project_name` keeps its name) and a deleted session. A send raises the session notice `mail_sent`, "Email sent to ...".

**Not covered.** Bounces and replies are not read. Bcc does not exist. Two replicas can briefly exceed a rate limit, as above. No test sends real mail: the sender is `mail.Fake`.
