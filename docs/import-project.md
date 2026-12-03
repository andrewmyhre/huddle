# Importing an old Huddle project (huddle-import)

`cmd/huddle-import` (IMM-2457) copies one project of the old Huddle into huddle-go: it creates the project through the public API and streams the project folder's files into the project's files. It is a one-shot tool the owner runs by hand. Conversation history is not imported (owner decision, 2026-11-19).

It is its own command rather than a subcommand of `huddle-files-links` because that tool runs on the NFS host and touches symlinks and Samba, while this one needs only the old folder and an API URL. It calls the routes directly with `net/http`: `client/` is the session API and has no project-create or files-write methods (moving these into `client/` later is a small change).

## Where the old Huddle keeps project settings

The old Huddle has almost no per-project settings. A project is a folder under `PROJECTS_DIR` (default `~/projects`), found by `LocalProjectScanner` (`packages/api/src/project-scanner.ts`) and described by `ProjectInfo` (`packages/shared/src/types.ts`): `name` (the folder name), `path`, `hasClaudeMd`, `hasClaudeDir`, `hasGit`, `gitBranch`. Nothing else about a project is stored in a registry. The rest is scattered:

| old field | where | in huddle-go |
|---|---|---|
| `ProjectInfo.name` (folder name) | the folder | `name` (display name) and, as a DNS label, `slug`. Override with `-name`, `-slug`. |
| description, instructions, goals | the folder's `CLAUDE.md` (goals are a "Goals" section of it, see `shouldRecycleForClaudeMd` in `sdk-session-manager.ts`) | The project's agent instructions (IMM-2768, see *Project instructions* below) are set from the root `CLAUDE.md` / `AGENTS.md`. There is no description or goals field. The file is also copied as a file, so the agent still reads it from `/workspace`. |
| `.claude/` | the folder | hidden by neither list; copied unless it holds credential-like names (see below). Review it in the dry run. |
| `.huddleignore` | the folder (`files/huddleignore.ts`) | copied as a file, not applied: this tool uses the default list below plus `-ignore`. |
| `project_view_state` (`lead_session_id`, `autonomous_progression`, `last_viewed_at`, `last_update_at`) | old SQLite state cache, `packages/api/src/state-cache.ts` | dropped: no equivalent. |
| `project_grants` | same database | dropped: huddle-go uses organization and project role bindings; grant them again. |
| `agent_settings`, history, references | same database | dropped (not project settings, or history). |
| `allowed_providers`, `default` provider and model | no old equivalent | left at huddle-go's defaults (every provider, no default); set them in the UI. |

The tool never reads the old SQLite database.

## Usage

```sh
# 1. Dry run: offline, sends nothing, needs no credential.
huddle-import -dir ~/projects/media -dry-run

# 2. Real run.
huddle-import -dir ~/projects/media -api https://huddle.immutablesoftware.dev -org <org-slug> \
  -cookie-file ~/.config/huddle/cookie
```

Flags: `-dir` (required), `-slug`, `-name`, `-api`, `-org`, `-token-file` or `-cookie-file` (exactly one), `-host`, `-dry-run`, `-overwrite`, `-instructions missing|overwrite|skip`, `-ignore <glob>` (repeatable, matched on the whole relative path and on the name), `-v`.

The dry run lists every directory to create (`mkdir`), every file to copy with its size in bytes, and every path skipped with the reason, then a total. The real run prints the same skips, then counts: created, replaced, already there, bytes sent, skipped, refused by the server and failed. The exit status is 1 if any file failed, was refused, or was over the cap.

## Project instructions (IMM-2768)

The tool reads the folder's root `CLAUDE.md`, then `AGENTS.md`, into the project's agent instructions (`PUT /api/v1/projects/{slug}/instructions`):

- One file: its text. Both with the same text (often a symlink): one copy. Both different: both, each under a heading naming its file (`# CLAUDE.md`, `# AGENTS.md`). A blank file counts as absent. A symlink that leaves the folder is refused. A symlinked `CLAUDE.md` or `AGENTS.md` inside the folder is read into the instructions but not copied as a file (symlinks are never followed by the file copy).
- `-instructions missing` (the default) sets them only when the project has none, so a re-import never overwrites edits made in Huddle. `-instructions overwrite` replaces them on purpose. `-instructions skip` turns it off. The files are still copied as project files in every mode.
- The dry run prints the file names and byte size it would set (it cannot see whether the project already has instructions, as it sends nothing).
- Text over 32768 bytes (the server's limit) is refused with a message and not sent; the file import still runs, and the run exits 1. The server also caps the organization's instructions plus the project's at 40960 bytes together; a PUT over that is refused 422 and the tool passes the server's error through (the instructions are not set, the run exits 1).
- **Permission.** Setting instructions needs `Projects: Patch` in the project, held by the **Organization Manager** role and above. A project token, including **Project Files Writer**, never holds it, so a `-token-file` run cannot set instructions: the tool prints that error naming the role, finishes the file import, and exits 1. The role was deliberately not widened. Use `-cookie-file` as an organization manager, or pass `-instructions=skip` with a token and set the instructions in Project settings.

## Credentials and permissions

Give a path to a file holding the credential; the tool trims it and never prints it. Creating a project needs `Projects: Create` in the organization (an Organization Manager), and a project token is bound to one project and cannot do it, so the first run needs a signed-in person's session: `-cookie-file`, holding a `Cookie` header value, as for `huddle-files-links`. A later run, or a run into a project that already exists, can use `-token-file` with a project token of the **Project Files Writer** role (`docs/roles.md`: `ProjectFiles: Read`, `Create` and `Patch` and nothing else; mint it in the project's Tokens tab with an expiry about an hour ahead, and revoke it when the import is done). Neither `Agent Client` nor `Project Agent Client` holds any of these, so they get 403. With a token the tool skips the project lookup, create and rename (the role holds no `Projects` permission, and `Projects: Read` would also expose the project's secret names): the token is bound to one project, so `-slug` must name that project, by slug (looked up in the token's own organization) or by id, and any other project is refused 403 on every file call. `-org` is not needed with a token, and `-name` is ignored. The token or cookie is sent as `Authorization: Bearer` or `Cookie`; the cookie mode also sends `Huddle-Organization`.

**What the token can do.** It reads every file of the project and writes any path, and `Patch` is destructive: `overwrite=true` replaces a file (an empty body wipes it) or a move target. That includes `.git/hooks` and scripts an agent may later run, so treat it like a write key to the project's code: set `expires_at` (about an hour) when you create it and revoke it afterwards.

**Project check.** Under a token the tool first calls `GET /api/v1/projects`, which answers a token only its own project, and aborts before any write unless that project's slug or id equals `-slug`.

## Idempotence

- The project is looked up by slug first (`GET /api/v1/projects/{slug}`). Missing: created with `POST /api/v1/orgs/{org}/projects`. A 409 from that create (another run won the race) is treated as "exists". Existing: left alone; it is renamed only if `-name` is given and differs, so a rename done in the UI is not undone.
- Directories use `POST .../files/mkdir?parents=true`. The server answers success for an existing directory; its 409 means a file blocks the path, so a 409 is a failure.
- Files use `POST .../files/content?parents=true`, which never replaces. A 409 is checked against `GET .../files?path=<parent>`: only if a regular file is listed at that path is it "already there" and kept (the local copy is not sent again); a directory at the path, or a file where a parent should be, is a failure. `-overwrite` then retries with `PUT ...&overwrite=true`. So a second run creates nothing new and changes nothing unless `-overwrite` is given.
- A 503 (broker busy) is retried three times, waiting the `Retry-After` (at most 10s); the run reports the retry count.
- Redirects are never followed (the credential would go with them); a 3xx is a failure that names the `Location`, usually a wrong `-api` URL.

## Default ignore list

Never walked (directory name at any depth, case-insensitive): `.git`, `node_modules`, `.cache`, `.local`, `.config`, `.state`, `.kube`, `tmp`, `__pycache__`, `.venv`, `venv`, `.npm`, `.pnpm-store`, `.ssh`, `.gnupg`, `.aws`, `.docker`, `secrets`, `.secrets`.

Never sent (file name, case-insensitive): `config.env`, `.netrc`, `.npmrc`, `.pypirc`, `.pgpass`, `.htpasswd`, `.dockercfg`, `.git-credentials`, `admin.conf`, `settings.local.json` (so `.claude/settings.local.json`), `id_rsa`, `id_dsa`, `id_ecdsa`, `id_ed25519`; any name starting `.env` or `kubeconfig`; any ending `.env`, `.pem`, `.key`, `.p12`, `.pfx`, `.kdbx`, `.jks`, `.keystore`, `.gpg`, `.asc`, `.pyc`, `.tfvars`; any containing `secret`, `credential`, `password`, `passwd`, `apikey`, `api_key`, `api-key`, `private_key`, `private-key`, `token`, `cookie` or `.tfstate`. The prefix, suffix and word rules apply to directory names too, so `credentials/prod.yaml` is skipped with its directory. The word rules over-match on purpose (`tokenizer.py` is skipped): a skip is listed with its reason, a leaked credential cannot be taken back. Symlinks and special files are skipped, never followed.

**`.gitignore` is honoured**: the root folder's and every nested one (comments, `!` negation, a trailing `/` for directories, anchoring by a leading or inner `/`, `*`, `?`, `[...]`, `**`; no backslash escapes). The skip reason names the file and the line. `-ignore` globs are case-insensitive.

**Review list.** Files that are copied but that may hold more than their name says (today: `*.jsonl` journals such as `jellyfin-sync-journal.jsonl`) are listed under "review these" in the dry run and the real run. Add `-ignore` to drop one. A journal whose name has a credential word is skipped instead.

Use the dry run to check the lists before a real run. Names in the report are quoted (`%q`). A credential file readable by group or others draws a warning.

A file over 25 MiB (26214400 bytes, the upload cap) is not sent. It is listed as `skip ... (over the 25 MiB upload cap)`, counted, and makes the run exit 1 after everything else has been copied. Move such files over SMB instead (`docs/files.md`, IMM-2463).

## Checking it worked

After the run, open the project's Files tab, or start a session and ask the agent to list `/workspace`.
