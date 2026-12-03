# Skills

Skills (IMM-2875) are managed Huddle resources: the [agentskills.io](https://agentskills.io) format, a folder with a `SKILL.md` and its files. They sit at the install, organization and project tiers, like MCP servers. This page starts with the schema and the bundle rules (IMM-2876); the management routes and permissions are IMM-2877 (below); the launch delivery and the UI are later issues of the epic and will be added here.

Owner decisions of 2026-11-28 that shape the schema: **no personal tier**, **upload only** (no git sync), and **no versioning** (one current bundle per skill; a re-upload replaces it).

## Tiers (schema, IMM-2876)

Migration `000063_skills.sql`. A skill row sits at exactly one tier, as `project_mcp_servers` does (`docs/mcp-servers.md`, *Tiers*):

| tier | which column is set | who can use it |
|---|---|---|
| project | `project_id` | the project |
| organization | `organization_id` | every project of the organization |
| install | neither | every project |

The `skills_tier_check` CHECK refuses a row with both set. Deleting the project or organization deletes its skills and their bundles. Names are unique per tier (one partial unique index each), so one name may exist at all three tiers and in many organizations and projects; which one a session gets (the narrowest tier wins) is the resolver's job and is not in this schema. The override table is below (*Inheritance*).

## Storage

Two tables:

- `skills`: the metadata a list shows. `name` and `description` are copies of the `SKILL.md` frontmatter, `file_count`, `size_bytes` (total uncompressed bytes of the files) and `sha256` (of the canonical content, below), and `created_by`, `updated_by` and the timestamps.
- `skill_bundles`: one row per skill, `bundle bytea`, the stored zip. It is a separate table so listing skills never reads it, and `GetSkillBundleInRealm` is the only query that does.

The bytes are in Postgres because that is where the repo keeps uploaded bytes already (`conversation_attachments.data bytea`). Bundles are capped far below what makes that a problem. There is no object store or volume for it to follow.

The stored zip is not the upload. `skills.Parse` repacks it: the wrapping folder stripped, entries sorted, no timestamps, one file mode, deflate. The digest is not over the zip: `sha256` covers the files in canonical form (paths sorted; for each the path length, the path, the content length and the content, lengths as 8-byte big-endian), so it is the same for the same files whatever the order, compression or Go version, and `TestContentHashGolden` pins the format.

## Validating an upload

`skills.Parse(zip)` returns a `Bundle` or an error wrapping `skills.ErrInvalid` (a route answers 400 with the message; any other error is a 500).

- **Archive:** a zip, at most 8 MiB. Directory entries are ignored, and so are `__MACOSX/` and `.DS_Store`. A zip of a folder is accepted whether `SKILL.md` is at its root or the one top-level folder holds everything; the folder is stripped.
- **Paths:** no absolute path, no `.` or `..` or empty segment, no backslash or NUL, valid UTF-8, at most 255 bytes, no duplicate, no two paths that differ only in case (`A.txt` and `a.txt`), and no path that is a file and also the directory of another (`a` and `a/b`). Links and other non-regular entries are refused.
- **Caps:** at most 200 files, 2 MiB per file, 256 KiB for `SKILL.md`, 8 MiB total uncompressed. A file's header size is checked against its cap; a stream that inflates past its declared size is refused by `archive/zip` itself on read (pinned by `TestParseCapsWhatIsReadNotWhatIsDeclared`, so there is no second read-time cap in `Parse`).
- **`SKILL.md`:** must exist at the bundle root and open with a `---` YAML frontmatter block. `name` (a string) must be 1-64 characters of lowercase letters, digits and single hyphens, none at either end. `description` (a string) must be non-blank and at most 1024 characters. Other keys (`license`, `compatibility`, `metadata`, `allowed-tools`) are allowed and not checked. The name need not match the folder name.

The table repeats the cheap half as CHECK constraints (name format, description length, file count 1-200, size 1-8 MiB, a 32-byte digest, non-empty actors). The numbers live in `skills/bundle.go`; if one changes, add a migration that changes the matching CHECK.

## SKILL.md is the source of truth

A skill's name and description come only from its `SKILL.md`. There are no rename or describe routes: changing either means re-uploading the bundle. So a re-upload must be the same skill: `Replace` refuses a bundle whose name differs from the stored one unless the caller says so explicitly (`allowRename`), so a wrong file uploaded to a skill's page cannot silently rename it.

## Store

`skills.Store` (`skills/store.go`) over the sqlc queries in `db/query/skills.sql`. Every query takes a *realm* (`project_id` and `organization_id`, both null for install) matched with `IS NOT DISTINCT FROM`, so a skill of another tier or another project is never found, replaced, read or deleted through the wrong realm. A `Realm` with both set is refused.

| method | does |
|---|---|
| `Create` | inserts the skill and its bundle in one transaction; `ErrNameTaken` if the realm has the name |
| `Replace(..., allowRename)` | a re-upload: locks the skill, replaces its row and bundle. `ErrNameChanged` if the bundle's name differs from the stored name and `allowRename` is false; with it true the skill is renamed (`ErrNameTaken` if that name is taken; the old bundle is kept). `ErrNotFound` if the skill is not in the realm |
| `Get`, `List` | rows only, never a bundle |
| `Bundle` | the stored zip |
| `Delete` | the skill and, by cascade, its bundle |

Tests: `skills/bundle_test.go` (validation, no database) and `db/skills_test.go` (tiers, uniqueness, replace, cascades, CHECKs; Postgres, so they run in CI).

## API (IMM-2877)

The same six routes at each tier, as the MCP servers' registry has (`docs/mcp-servers.md`, *Tiers*):

| tier | base path | resource (Read, Create, Patch, Delete) | who |
|---|---|---|---|
| project | `/api/v1/projects/{projectID}/skills` | `ProjectSkills` | every member reads (a Contributor's `Read`); a Project Manager and every role above it uploads, replaces and deletes |
| organization | `/api/v1/orgs/{orgID}/skills` | `OrganizationSkills` | Organization Admin and Owner; the install organization's id is 404 here |
| install | `/api/v1/admin/skills` | `InstallSkills` | the global Admin |

| route | permission | does |
|---|---|---|
| `GET <base>` | Read | the tier's own skills by name: id, name, description, file count, size, bundle digest, who and when. Never the bundle |
| `POST <base>` | Create | uploads a new skill: 201 with the skill. 409 if the tier already has that name |
| `GET <base>/{skillID}` | Read | one skill's metadata |
| `GET <base>/{skillID}/bundle` | Read | the stored zip (`application/zip`, `Content-Disposition: attachment; filename="<name>.zip"`) |
| `PUT <base>/{skillID}/bundle` | Patch | a re-upload: replaces the bundle (there is no versioning) |
| `DELETE <base>/{skillID}` | Delete | removes the skill and its bundle: 204 |

A skill is found only through the tier it is in: the id of another project's, another organization's or another tier's skill is 404, whatever the caller may do in this one. One name may exist at all three tiers; which one a session gets is the resolver's job (a later issue).

### Uploading

The body is `multipart/form-data` with one zip in the `bundle` field. `skills.Parse` validates it (the rules above); any `skills.ErrInvalid` is a **400 with its message**. The size cap is enforced before the body is read: a `Content-Length` over 8 MiB plus 64 KiB of form framing is a **413** with the body untouched, a body with no or a false length is cut at that cap, and a zip over 8 MiB is a 413 too (`skillUploadLimit` in `server/skills.go`, then `parseUpload`).

**Uploads are refused for every API token** (project, organization and install), including a token whose role the guard lets onto the route: none of `ProjectSkills`, `OrganizationSkills` and `InstallSkills` is in any token allow-list, so the guard never lets one through, and the handlers refuse a token with 403 as well (`skillActor`). Deleting is refused to tokens the same way, and so is reading, by the guard.

### Rename is a re-upload

`SKILL.md` is the single source of truth for a skill's name and description, so there is **no rename or describe route**: to change either, edit `SKILL.md` and re-upload with `PUT .../bundle`. A replace whose `SKILL.md` names a different skill than the stored one is refused with **409** unless the request carries `rename=true` (a query parameter), which renames the skill; a name another skill of the tier already has is 409 either way. This keeps a re-upload of the wrong zip from silently renaming (or, with a name that matches another skill, from touching the wrong one).

### Audit

Every upload, replace and delete is audited in the same transaction as the change (`skills.Store.CreateAudited`, `ReplaceAudited`, `DeleteAudited`; a renaming replace is `ErrNameChanged`, 409 unless `rename=true`), as kind `skill` with the skill's name as subject (never its content): a project's in `project_audit_events` (`create`, `replace`, `delete`), an organization's in `organization_audit_events` (`create`, `set`, `delete`) and the install tier's in `instance_audit_events` (`create`, `patch`, `delete`). Migration `000064_skill_audit.sql` adds the kind to the three tables' CHECKs. A rename shows as a `replace` (`set`, `patch`) whose subject is `old -> new` when the name changed (the new name otherwise). Downloads carry `X-Content-Type-Options: nosniff`.

### Tests

`server/skills_test.go` (CRUD and audit at each tier, isolation between realms, a refusal per permission, oversize, token and bad-archive refusals; an in-memory store), `cmd/huddle-go/skills_test.go` (who may call which of the 18 routes, from the real role graph), the token-reach test (`cmd/huddle-go/tokenreach_test.go`: no kind of token reaches any skills route). The SQL is `skills/store_audit.go` over the queries of IMM-2876 and runs in CI against Postgres through `db/skills_test.go`.

## Inheritance and switch-off (IMM-2878)

A project's **effective skills** are its own, its organization's and the install's, one per name. On a name clash the narrowest tier wins: project, then organization, then install. `skills.Resolver` (`skills/resolve.go`) is the one implementation; the SQL is `ListEffectiveSkills` in `db/query/skills.sql` (a skill of another organization or another project is never in the set).

**Switching off.** Migration `000066_skill_overrides.sql` adds `skill_overrides (project_id, skill_id, created_by)`: a row means the project does not use that inherited skill. Only an organization or install skill that is the *winner* of its name can be switched off. A project cannot switch off its own skill (it deletes it instead), and a skill of another organization is not inherited at all; a trigger on the table refuses both, so a route bug cannot store them. Deleting the skill or the project deletes the row.

**The rule for a clash under a switch-off:** the winner is picked first and the switch-offs are applied to the winner afterwards. Switching off the organization's `pdf` leaves the project with no `pdf`; it does **not** uncover the install's `pdf`. A switch-off keeps the name, so a project that switched a skill off never silently gets a different skill under that name. To use the install's one, the project adds its own skill of the name, or the organization deletes theirs. A skill hidden by a nearer tier cannot be switched off (404), and a switch-off stored for a skill that later becomes hidden waits and applies again if the hiding skill goes (tested in `TestSkillsSwitchOff`).

### Routes

Under the `ProjectSkills` permission (a Contributor reads, a Project Manager switches). They live in `server/projecteffectiveskills.go`, apart from the upload routes of IMM-2877. No token holds it. A switch-off or switch-on that changes anything writes a project audit event of kind `skill` (action `disable` or `enable`, the skill's name as subject) in the same transaction.

| route | permission | does |
|---|---|---|
| `GET /api/v1/projects/{projectID}/effective-skills` | `ProjectSkills: Read` in the project | `{skills: [{id, name, description, tier, file_count, size_bytes, sha256, updated_at, switched_off}]}`, one per name, switched-off ones included and flagged. `sha256` is lower-case hex of the content digest, the one a launch lists. |
| `GET .../effective-skills/{skillID}/bundle` | `ProjectSkills: Read` in the project | the zip of a skill in the effective set, whatever its tier (a member cannot reach the organization's or the install's own download routes): `application/zip`, `Content-Disposition: attachment`, `X-Content-Type-Options: nosniff`. 404 for a skill that is switched off, hidden by a nearer tier, another organization's, or unknown |
| `PUT .../effective-skills/{skillID}/override` | `ProjectSkills: Patch` in the project | switch the inherited skill off; answers `{skill}`; idempotent; 404 if the skill is the project's own, another organization's, hidden by a nearer tier, or unknown |
| `DELETE .../effective-skills/{skillID}/override` | `ProjectSkills: Patch` in the project | switch it back on; same 404s; idempotent |

## Launch delivery (IMM-2878)

Every launch (create, resume and a dispatched child) resolves the project's set and writes it into the launch config as **`HUDDLE_SKILLS`**: a JSON array, by name, of `{"id": "<uuid>", "name": "pdf", "sha256": "<64 lower-case hex>"}`. No bytes, no paths. The variable is **unset** for an empty set. Like `HUDDLE_MCP_SERVERS`, a read that fails launches with none and logs: skills never block a launch.

- **Unattended sessions get none** (they are offered no tools of any kind).
- **A dispatched child inherits its parent's resolved set** as the parent launched with it (not a fresh resolution), so a child never has a skill its parent lacks. A child on the `coder` profile (IMM-2883) gets none: ``launchSkillsOf` (`server/skilllaunch.go`) is the one place that decides it (on resume the stored profile is put back on the plan first), for create, resume and a child alike.
- **A create and a resume resolve afresh**, a resumed child included (same project, so it reflects a later switch-off; a coder child still gets none, from its stored profile). With no versioning, a re-upload or a switch-off reaches the next launch or resume, not a running query.

### Fetching a bundle

The harness reaches the server for MCP proxying through its own hub stream, so a bundle is fetched the same way: `SkillFetch { request_id, skill_id }` (FromHarness) is answered by `SkillBundle { request_id, skill_id, bundle, sha256, error, error_kind }` (ToHarness); see `docs/harness-contract.md`. The stream identifies the session, so no credential is sent. The server answers only for an id in **that run's launch set** (fixed at launch, what `HUDDLE_SKILLS` listed); any other id, including a skill of another project, another tier or one added since, is `NOT_IN_SET` and nothing is read. The answer is the skill's *current* stored zip (the canonical form `skills.Parse` wrote: no wrapping folder, `SKILL.md` at the root) and the digest of its content; if a re-upload since the launch changed the digest, the harness sees it by comparing `sha256` with the launched one (pinned by `TestSkillFetchAfterReupload` and `TestSkillsFetchByID`). At most 4 reads run at once per session; one more is answered `INTERNAL` with a fixed text.

### The harness side (IMM-2879)

The Claude harness (`harnesses/claude/src/skills.ts`, documented in `harnesses/claude/README.md` and `docs/harness-contract.md`) parses `HUDDLE_SKILLS` at every start, fetches each bundle with `SkillFetch`, refuses it unless its files hash to the launched `sha256`, unpacks it with its own safe reader and places it read-only. The SDK finds no skill under `$CLAUDE_CONFIG_DIR/skills` while `settingSources` is `[]`, so the folder is a local plugin, `$CLAUDE_CONFIG_DIR/huddle-skills`, and the model sees `huddle:<name>`. A skill that fails (fetch, hash, bad zip) is skipped and listed in the harness's `SkillsLoaded` report, which the server logs. **A skill re-uploaded between the launch and the fetch is skipped for that session** (its content no longer hashes to the launched digest); it arrives with the next launch or resume.

Tests: `db/skills_resolve_test.go` (tiers, switch-off, the uncover rule, triggers; Postgres), `server/skilllaunch_test.go` (the env, create, resume, unattended, child, the fetch guards and the effective-skills routes).

## UI (IMM-2880)

A Skills tab at each tier, in the structure of the MCP servers tabs (`ui/src/lib/components/ProjectSkills.svelte`, one component over `ui/src/lib/api/skills.ts`):

| tier | where | who sees the controls |
|---|---|---|
| project | project edit page, Skills tab (every member sees the list) | Project Manager and above (`canManageSkills`, `ProjectSkills: Create`) |
| organization | `/orgs/{org}/skills` | Organization Admin and Owner |
| install | Settings > Skills (was the Admin page) | the global Admin |

The project list is its effective set (`GET .../effective-skills`): its own skills and inherited ones with a tier chip, and for a manager a "Use in this project" switch (PUT and DELETE `.../override`). Inherited skills are read-only apart from the switch and download. Upload sends the zip as `multipart/form-data` field `bundle`; Replace sends it without `rename`, and only when the server answers the name-changed 409 does the tab ask and resend with `rename=true`. A 400 shows the validator's message, a 413 says the 8 MiB limit. Tests: `ProjectSkills.test.ts`, `api/skills.test.ts` and each page's test.
