# Issue-flow scripts in the coding image

IMM-2856 (owner decisions, 2026-11-28), renamed IMM-2884. A session on the coding harness image can run the `issue-flow` and `flow-*` scripts, which hand a Linear issue to a local model (through the Cline CLI) and take it through a draft PR, review, fixes, CI and a ready PR. The scripts used to live only in one host's `~/.agents/scripts`; they are now version controlled here and installed in the image.

IMM-2884 renamed them from `cline-*` to `issue-flow` and `flow-*`, and the `CLINE_*` settings to `FLOW_*` (`CLINE_BASE_URL` is now `FLOW_MODEL_URL`). For one release the old command names are symlinks to the new ones, `/opt/huddle-cline` links to `/opt/huddle-flow`, and each old `CLINE_*` setting is read when its `FLOW_*` name is unset, with a one-line deprecation notice on stderr. `CLINE_DIR` keeps its name because the cline CLI reads it. The `cline` binary itself keeps its name.

## What is in the image

- `docker/coding/flow/`: `issue-flow` (the default: split, work, PR, review, fix, CI, ready), the single steps `flow-issue`, `flow-review`, `flow-fix`, `flow-ci`, `flow-merge`, `flow-split`, and their helpers (`flow-progress`, `flow-autocheck`, `flow-excerpt`, `flow-stream`, `flow-status-hook`, `flow-watchdog`). Each is on `PATH` (symlinks into `/opt/huddle-flow`) and finds its siblings by its own location.
- `gh-app-token`: mints a GitHub App installation token with node's own crypto (the host's version needed bun and `jose`). Run `issue-flow` with no arguments for its options.
- `flow-config`: writes the Cline provider config from env, at run time (below). `flow-env` is the shared shim that maps the old `CLINE_*` names.
- The `cline` CLI with its whole dependency tree locked: `docker/coding/cline-tools/package.json` (exact version) and `package-lock.json`, installed with `npm ci`, so a rebuild pulls the same code. To raise it, edit the version, run `npm install --package-lock-only` there, and commit both.
- The scripts sit in the Dockerfile's first stage, `cline-tools`, so CI can build just that stage; the coding image is `FROM` it. Build the image as before (`docker/build.sh coding`, `docker/README.md`) and add the new digest to the catalog.

The host's copies are untouched. Host-only paths are env-configurable, with the host's values as the defaults where the repo may name them (`scrub_test.go` keeps home addresses out of the exportable repo, so the two addresses below have no default):

| env | default | meaning |
|---|---|---|
| `FLOW_SCRIPTS` | the script's own directory | where the siblings are |
| `FLOW_HOME` | `~/.cline` | worktrees, data dirs, `data/settings/providers.json`, `review-rules/` |
| `FLOW_MODEL_URL` | none, required | the llama-swap server, `http://<host>:9100/v1` (a host keeps working by exporting this once) |
| `FLOW_MODEL`, `FLOW_CONTEXT_WINDOW` | `qwen38-27b-general`, `64000` | read by `flow-config` |
| `FLOW_GIT_NAME`, `FLOW_GIT_EMAIL` | the `kit-pai-app[bot]` identity | the commit author of the scripts' commits |
| `WOODPECKER_URL`, `WOODPECKER_TOKEN`, `WOODPECKER_TOKEN_FILE` | none, none, `~/.claude/secrets/woodpecker-api-token` | only for the saved failing-step log of `flow-ci` |

`flow-config --ensure` writes `$FLOW_HOME/data/settings/providers.json` (version, the model, `FLOW_MODEL_URL`, the context window; no key, because llama-swap takes none) unless the file already holds a context window, and never overwrites a file it did not write. Each `cline-*` script calls it before building its per-run Cline data dir, so `HOME=/sessions/home` is enough and nothing is baked in.

**Defects found in a real run (IMM-2888).** (1) The coder child once committed inside the parent's checkout. The harness makes a child's worktree only when its working directory is the git root (`harnesses/claude/src/worktree.ts`); otherwise the child shares the parent's directory. That is the likely cause, but it is unverified (no live child was run), so the skill now briefs the coder to stay in its own `huddle/` worktree and never touch the project checkout, and tells the parent to check the checkout's branch before `flow-take`. (2) `--branch` was the child's branch all along; `--own` is the new way to name the PR branch. (4) The skill tells the parent not to run the checks itself. (5) `flow-check`'s default, `flow-autocheck`, knew only `packages/`; it now runs CI's ui steps (`check:client`, `check`, the whole `test`) for changes under `ui/`, and prints the node version (CI pins 22.23.4). Why the full ui suite showed 10 failures in the session pod is **unverified**: the likely causes are a node version other than CI's or happy-dom fetch/abort differences in the pod, and it needs a rerun in a real session with the printed node version. (6) The image sets no `CLINE_*` variable; the deprecation warning comes from the project's secrets or env. **Owner action:** rename `CLINE_BASE_URL` to `FLOW_MODEL_URL` (and any other `CLINE_*` setting, `flow-env` lists them) in the project secrets.

## How a project opts in

Nothing is shared and nothing is on by default. A project that wants the scripts sets, as **project secrets** (they reach the session as env, `docs/harness-runtime-kubernetes.md`, "Project secrets"; names may not start with `HUDDLE_`, `ANTHROPIC_` or `CLAUDE_`):

1. The coding image allowed and chosen for its sessions (`docs/harness-images.md`).
2. `FLOW_MODEL_URL`, the llama-swap server.
3. `LINEAR_API_KEY`: the project's own Linear key.
4. GitHub, one of: `GITHUB_APP_CLIENT_ID` (or `GITHUB_APP_ID`), `GITHUB_APP_INSTALLATION_ID` and `GITHUB_APP_PRIVATE_KEY` (PEM text, or `\n` escapes on one line) for the project's own GitHub App; or `GH_TOKEN_STATIC`, a token the project holds already.
5. Optional: `WOODPECKER_URL` and `WOODPECKER_TOKEN` (see the limit below), `FLOW_GIT_NAME` and `FLOW_GIT_EMAIL`.
6. Network (the project's Network tab, `docs/harness-runtime-kubernetes.md`): the **internet** switch on, for `api.github.com`, `github.com` and `api.linear.app` (ports 80 and 443); and a route to llama-swap, below.

Then, in a session on a clone of the repo: `issue-flow IMM-123`.

A pod has no host git credential, so clone a private repo with the App token: `GH_TOKEN=$(gh-app-token) gh repo clone owner/repo dir` (`gh-app-token` is on PATH in the image). The scripts authenticate their own `git fetch`, `ls-remote` and `push` the same way, through `flow_git` in `flow-git-auth`: a fresh token per call, passed to that one git process as `GIT_CONFIG_*` env for `https://github.com/` only, never written to disk, a remote URL or a log. A fetch is left unauthenticated when git already has a credential (a `credential.helper` or `GIT_ASKPASS`, as on the host) or when no App identity is configured; a push always authenticates. `cline-check.sh` fails CI when a script runs git over the network without `flow_git`.

The pod root is read-only, so the image keeps its prepared pnpm versions in `/opt/corepack-seed` (the one `ui/package.json` pins, `PNPM_REPO_VERSION`, plus the default) and sets `COREPACK_HOME` to a writable `/sessions/home/.cache/corepack`; `flow-issue` calls `flow_corepack_home` before its `pnpm install`, which falls back to `$HOME/.cache/corepack` and copies the seed in, so corepack never writes under `/opt` (an `EROFS` there stopped a live run). A repo that pins another pnpm downloads it into the writable home, which needs the internet switch.

A run that stops before committing (a failed install, say) leaves a locked worktree and an empty branch; `flow-issue` clears both on the next run (unlock, remove, delete the branch) when the branch has no commits beyond `origin/main`, the worktree has no edits, the branch is not checked out elsewhere and not on GitHub. Anything else stops with the commands to inspect it.

## The skill path (IMM-2885)

The same flow as a Huddle **skill** (epic IMM-2881): the orchestrating agent follows `docker/coding/skills/issue-flow/SKILL.md` and every model step is a visible child session (`dispatch_agent`), not a Cline run. The skill is loaded as a plugin skill named `huddle:issue-flow` (IMM-2879) and its description makes the agent use it for "work issue IMM-n". It reads the issue, its comments and its parent's comments, dispatches a `coder` child (`profile: "coder"`) to edit files in its own worktree, then drives the gates below, with a reviewer child (`profile: "reviewer"`) and fix children (`profile: "coder"`) between them. The skill never names a model or an image: the profile chooses the model, tools and prompt (`docs/profiles.md`, *Dispatch*). To pin a model, edit the `coder` or `reviewer` profile at the project, organization or install tier; a profile with no model runs on the dispatching session's own provider and model. The `FLOW_CODER_MODEL` and `FLOW_CODER_PROVIDER` project secrets are no longer read and can be deleted. The reviewer used to run on the default profile and now runs on the seeded read-only `reviewer` profile (Read, Grep, Glob, Bash); the review brief is unchanged. The old `issue-flow` script and the Cline path are unchanged.

**Where a child's work is.** A dispatched child runs in its own git worktree of the project's repository, `/workspace/.huddle/worktrees/<id>` on branch `huddle/<id>` (IMM-2656: `server/sessiondispatch.go` `worktreeRoot`, `docs/design/subagent-pods.md` 5b). `/workspace` is the project's one claim, mounted by every pod of the project, so the parent and any later child see the same object store and the child's commits are visible at once, with no fetch. The worktree is removed only if clean and unmoved; one with commits is kept, and the dispatch result then carries `branch` and `head` (a child that left only uncommitted edits gets neither, and a killed child gets only a note). This is true only for a repository under `/workspace`; a child that worked in its own `/repos` volume (IMM-3041) pushes its branch to `origin`, and `flow-take` fetches it when the head is not local (IMM-3099), refusing with a "ask the child to push" message if it is on neither side. So the skill hands off by **branch**: the coder child commits, `flow-take` makes the issue's own worktree (`fix/imm-n`) at the child's tip, and a fix child resets to that worktree's HEAD, commits on top, and is fast-forwarded in, so `flow-pr`'s non-force push is a fast-forward. A child with no branch and head is a failed step. Paths in the child's worktree are never used by the gates, and nothing here has been run against a live child (no model calls).

**The gates** are deterministic scripts in `docker/coding/flow/`, so the order is enforced by code and not by the model following prose. Each refuses with exit 3 and a message naming the step to run first. They share one state file per issue, `$FLOW_HOME/state/IMM-n.json`, written by `flow-state` through a temp file and a rename (a reader never sees half a file):

| script | refuses unless | records |
|---|---|---|
| `flow-take IMM-n --branch b --head sha [--own name]` | the child reported a branch and head, the branch exists here at that head, adds a commit, and (a fix) sits on top of the issue's branch | `take.worktree`, `take.head`, `take.branch`; `--branch` is always the child's branch; `--own` names the PR branch on the first take (default `fix/imm-n`; `flow-pr` pushes it; a later different `--own` is refused, IMM-2888); creates or fast-forwards the issue's worktree. The issue moves to In Progress when it is Blocked, Todo or Backlog (IMM-2925); a Blocked one also gets a comment saying work resumed. In Review, In Progress, Done and Canceled are left alone, and a Linear failure only warns |
| `flow-check IMM-n --repo <worktree> [--check cmd]` | the worktree differs from `origin/main` | on a pass: `check.head`, `check.tree` (the staged tree hash); a new run clears the old record first |
| `flow-pr IMM-n --title t [--repo wt] [--branch b] [--part-of]` | `flow-check` passed on the tree being committed (re-staged and hashed: an edit after the check is refused) | commits as the bot, pushes without force (default branch `fix/imm-n`), opens a draft PR with body `Fixes IMM-n.`; records `pr.number`, `pr.head`; clears `review`, `ci`, `ready`. With a PR already open it only pushes to that PR's branch |
| `flow-findings IMM-n --head sha --blocking n` | a PR is recorded and `--head` is its recorded head | `review.head`, `review.blocking` |
| `flow-ci IMM-n` (the PR-number form is unchanged) | a PR is recorded | `ci.result`, `ci.head`; waits for the recorded head, and a moved head is "no answer" (exit 2) |
| `flow-ready IMM-n` | CI passed and a review exists, both for the recorded head, with 0 blocking findings, and GitHub still shows that head | `ready.head`; marks the PR ready and reads the draft flag back. Never merges |

**The state file is writable by the model.** It is a plain file in `$FLOW_HOME`, and the orchestrating model has Bash, so it can edit it. The gates guard against drift and skipped steps (a forgotten check, an edit after the check, a stale review), not against a model that means to cheat. `flow-ready`'s read-back of the PR head from GitHub, and CI itself, are the checks that do not trust the file. Concurrent writers are safe: `flow-state` holds an `flock` across read, change and rename. `flow-ci IMM-n` uses the `pr.nwo` that `flow-pr` recorded and refuses a `--repo` that is another repository.

`flow-gate` (sourced) holds the shared parts and `flow-state get|set|unset|show` is the only reader and writer of the file. Exit codes: 0 done, 1 the check or CI failed, 2 could not run, 3 refused. A fix child's push goes through `flow-check` and `flow-pr` again, which clears the review and CI records, so a new head always needs a new review and CI before `flow-ready`. `FLOW_PUSH_URL` replaces the github.com push URL and exists for the model-free checks. A gate checks that the steps ran on the same head; it does not check that the reviewer child did a good job, so a ready PR is still not a verified one.

### Uploading the skill

The bundle is the folder `docker/coding/skills/issue-flow/` (`SKILL.md` only). Zip it and upload it at the tier you want, through the skills API (`docs/skills.md`, *API*; the upload is a multipart `bundle` field, refused for API tokens, so use a session):

```sh
cd docker/coding/skills && zip -r /tmp/issue-flow.zip issue-flow
curl -b <session cookie> -F bundle=@/tmp/issue-flow.zip https://<host>/api/v1/orgs/<orgID>/skills       # organization tier
curl -b <session cookie> -F bundle=@/tmp/issue-flow.zip https://<host>/api/v1/projects/<projectID>/skills  # project tier
```

An organization upload needs Organization Admin, a project one Project Manager; the install tier is `/api/v1/admin/skills`. To change the skill, edit `SKILL.md` and `PUT .../skills/<skillID>/bundle` (a re-upload replaces it). The project also needs the coding image with the scripts (above), install-tier or project `coder` and `reviewer` profiles (seeded at the install tier), and the secrets listed under *How a project opts in*, except `FLOW_MODEL_URL` which only the Cline path needs.

## Reaching llama-swap

The model server is a LAN host, not a cluster Service, so a rule for it is a **custom CIDR rule** (IMM-2762): the host's address as `/32`, TCP, port 9100.

- A session whose own model provider is that llama-swap already reaches it, through the launch's provider egress (read from `runtime.Spec.ProviderEgress`; not tried end to end here). The scripts need nothing more.
- Any other project adds the custom rule on its Network tab. That works only while the CIDR floor covers every node address: the API builds none of a project's custom rules when a node address lies outside `HUDDLE_RUNTIME_KUBERNETES_EGRESS_FLOOR_CIDRS` (`docs/harness-runtime-kubernetes.md`, "Custom CIDR egress"). Prod logs `custom CIDR egress skipped: node addresses outside the floor` because the cluster has a fourth node, `mistake-not-ci`, whose address (read-only `kubectl get nodes`, 2026-11-28) is not in the floor, which lists three. **The floor needs that node's `/32` added in both places** (`deploy/*/api.yaml` `HUDDLE_RUNTIME_KUBERNETES_EGRESS_FLOOR_CIDRS` and `deploy/*/agents-policy.yaml` `variables.floorCIDRs`, with the pins in `deploy_api_test.go`, `deploy_cidr_cel_test.go` and `deploy_internet_cel_test.go`). That is an owner-applied admission change, so it is not made here; it is filed as its own issue.

Where state lands: `FLOW_HOME` is `~/.cline`, which is `/sessions/home/.cline`, on the per-project **sessions** volume (`/sessions`, persistent, not browsable from the Files tab or Samba). The repo checkout the agent works in is under `/workspace` (the Files volume); the scripts' worktrees, logs and `.watchdog` files are not, so they do not show up in a project's files.

Not reachable from a pod, by design: Woodpecker. Its NodePort is on a node address (the floor) and its namespace is in the namespace floor. `flow-ci` takes its verdict from GitHub's check statuses, which work; only the saved failing-step log needs Woodpecker (and `WOODPECKER_URL`, which has no default: a host must export it too, or `flow-ci` loses its failure logs), and without it the log is missing and the flow's fix step sees only the failing check names.

## Risks

- **Auto-approve.** The cline model's commands are auto-approved, so it can run anything the session's user can, including reading what the pod's env holds. The scripts unset `LINEAR_API_KEY`, `ANTHROPIC_API_KEY`, `CLAUDE_CODE_MESSAGING_TOKEN`, `GH_TOKEN`, `GITHUB_TOKEN`, `GH_TOKEN_STATIC`, `GITHUB_APP_PRIVATE_KEY`, `GITHUB_APP_PRIVATE_KEY_PATH` and `WOODPECKER_TOKEN` from the model's own environment, together with `GIT_CONFIG_COUNT`, `GIT_CONFIG_KEY_0` and `GIT_CONFIG_VALUE_0` (the names git reads a token header from; the scripts set them only on a single git process and never export them) (the list is `docker/coding/scrub-names`, and `cline-check.sh` requires every model run to scrub every name and this paragraph to name each), but that is a courtesy, not a boundary: a parent process's environment is readable by the same user through `/proc`, and the key may sit in a file. Project secrets keep the blast radius to the project's own Linear key, GitHub App and (optionally) Woodpecker token; no host credential is mounted and no key is shared across projects. Give the App the narrowest installation (the one repository) and a key you can revoke.
- **A ready PR is not a verified one.** The local reviewer misses things.
- **One GPU.** llama-swap serves one model on one GPU. Run **one flow at a time across the host and every opted-in pod**: `issue-flow` on the host (`pgrep -f '[c]line-flow'` there) and a flow in a pod do not see each other. Agree it out of band, or take the issue in Linear first; a second flow queues behind the first and both time out.
- The scripts commit and push as the identity above and open PRs; use a repository the project may push to.

## Tests

`docker/coding/cline-check.sh` runs with no model and no network (CI step `cline-scripts`), including every refusal and the happy path of the gates above against a real repo, a local bare origin and a fake `gh`, and the skill's frontmatter: `bash -n`, `py_compile` and `node --check` on every script, no host path, address or token in any of them (with a planted control), every model run scrubbing the project credentials, `--help`-style no-argument runs, the config generator and its guards, `gh-app-token`'s refusals, and the Dockerfile's pins. CI step `check-coding-image` builds the `cline-tools` stage on a stand-in base. Nothing here calls a model or cline itself.
