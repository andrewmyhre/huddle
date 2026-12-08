# CI and fork pull requests (IMM-2818, IMM-2945)

Owner decision (2026-12-02, "route 2"): once huddle-go is public, its **pull
request checks run on GitHub Actions hosted runners**. Woodpecker (server
3.21.0, repo 9) runs only pushes to `main` and the manual deploys. A fork PR
then runs on a throwaway VM with no secrets and a read-only token, and never on
the homelab.

Why not keep fork PRs on Woodpecker: a fork PR ships its own `.woodpecker.yml`,
so nothing in the file can restrict it, and Woodpecker 3.21 has no way to keep a
fork PR off the shared trusted agents (task labels can pin an agent to a repo,
but nothing makes the system agents refuse one repo's PRs, and
`require_org_agents` would stall every repo in org 1). Pipeline pods also run in
the `woodpecker` namespace, where a fork chooses its own volumes and
`serviceAccountName` (see IMM-2829's blocker comment: the Woodpecker server
database PVC, the deployer service accounts). The fallback, an admission guard
plus a dedicated agent, is written on the homelab branch
`ci/imm-2945-isolated-agent` (commit 126f6d2) and stays unapplied.

## The workflow

`.github/workflows/pr.yml` holds the 12 pull request checks, carried over from
the Woodpecker `pull_request` steps that IMM-2984 removed, with the same
commands, shards and tool versions (Go from `go.mod`, Node 22.23.4,
pnpm through corepack at each lockfile's `packageManager`). The job name equals
the Woodpecker step name, because branch protection requires checks by job name.

| Former Woodpecker step | Actions job | Notes |
|---|---|---|
| `test-db-1`, `test-db-2` | same names | `scripts/ci-go-shard.sh ./db N 2` |
| `test-server-1`, `test-server-2` | same names | `scripts/ci-go-shard.sh ./server N 2` |
| `test`, `test-race` | same names | |
| `lint`, `sqlc-drift` | same names | sqlc binary built into the runner temp dir |
| `ui-test-1`, `ui-test-2`, `ui-check` | same names | `ui` and `proto` copied to the runner temp dir first, as Woodpecker does |
| `harness-claude` | same name | `WIRE_TS_MODE=compare` |

The `cline-scripts` and `check-coding-image` checks left with the catalog images (IMM-3091): they run in [huddle-containers](https://github.com/andrewmyhre/huddle-containers) now. If branch protection is turned on, it must not require them here.

Differences from Woodpecker, all deliberate:

- No `ci-cache` volume and no `ci-cache-guard.sh`. `setup-go` caches the module
  and build caches; the pnpm store is not cached (each job installs fresh).
- Postgres 18.6-alpine and Redis 8.10-alpine are started by
  `scripts/ci-actions-services.sh` with `docker run`, not as `services:`,
  because service containers cannot take `max_connections=300` or
  `--requirepass`. `HUDDLE_TEST_*` point at them with a fixed throwaway
  password. They are plain `env:` values, not secrets: the runner VM is
  discarded.
- Every job has `if: github.event.repository.private == false ||
  github.event_name == 'workflow_dispatch'`, so the private repo spends no
  Actions minutes until publish, and a manual run still works.

Security properties, pinned by `TestPRWorkflowSecurity` in
`pr_workflow_test.go`: triggers are exactly `pull_request` and
`workflow_dispatch` (never `pull_request_target`, which runs fork code with a
write token); top-level `permissions: contents: read` and no per-job override; no
`secrets.` reference; every `uses:` pinned to a 40-hex commit SHA with a version
comment; the public-or-dispatch condition on every job; and superseded runs per
PR are cancelled. `TestPRWorkflowJobs` pins the 14 job names, so a check cannot
be dropped or renamed unnoticed, and `TestNoWoodpeckerPullRequestTrigger` pins
that `.woodpecker.yml` names no `pull_request` event.
Updating a pinned action means looking up the new tag's SHA
(`git ls-remote https://github.com/<owner>/<repo> refs/tags/<tag>`) and
changing both the SHA and the comment.

## Publish-time checklist (owner)

Do these before, or at the moment of, making the repo public. Items 1 to 4 are
settings that nothing in the repo can do; 5 to 8 are follow-ups and checks.
Item 5 is done (IMM-2984).

1. **Turn off pull request events for Woodpecker repo 9.** The 3.21 UI has no
   "Pipeline events" section; the owner found none on 2026-12-03. Use the API:
   `PATCH /api/repos/9` with `{"allow_pr": false}`, then read it back with
   `GET /api/repos/9`. `GET` returned `"allow_pr": true` on 2026-12-03, so the
   field exists under that name. Do this only once the GitHub Actions checks
   are green, because until then the Woodpecker PR pipelines are the only PR
   checks. Keep `require_approval` at `forks` or stricter; never `none`, which
   would run a fork's PR with the test secrets unapproved. This is the real
   gate: a fork controls its own
   `.woodpecker.yml`, so file-side `when:` filters protect nothing.
   Woodpecker has no variable telling a fork PR from a same-repo PR.
2. **GitHub, Settings, Actions, General, "Fork pull request workflows from
   outside collaborators":** "Require approval for all outside collaborators".
3. **Same page, "Workflow permissions":** "Read repository contents and
   packages permissions" (read-only default `GITHUB_TOKEN`), and leave "Allow
   GitHub Actions to create and approve pull requests" off.
4. **Branch protection on `main`:** require status checks, by job name: the 14
   jobs in the table above. Require branches up to date if wanted.
   `.github/CODEOWNERS` names `andrewmyhre` as owner of every path, so with
   "Require review from Code Owners" on, only that account's approval counts.
   That rule also blocks the `kit-pai-app` bot's own merges, so either leave
   reviews unrequired (CODEOWNERS then only requests the review) or add the
   app to the rule's bypass list.
5. **Follow-up PR (done, IMM-2984):** every `event: pull_request` entry is gone
   from `.woodpecker.yml` and `TestNoWoodpeckerPullRequestTrigger` guards it
   (replacing `TestPullRequestStepsExposure`), so a later re-enable of PR events
   cannot run any step. Woodpecker keeps push to `main` and manual only. The
   check steps remain as push-to-main checks.
6. **Keep the fallback:** homelab branch `ci/imm-2945-isolated-agent`, if PRs are
   ever to run on Woodpecker again.
7. **Land tooling:** the dispatcher's land tooling switches from Woodpecker PR
   pipelines to GitHub checks (outside this repo).
8. **Verify:** run the workflow by hand (`workflow_dispatch` on `main`) and
   confirm every job passes. The issue is done when that run is green.

## Until publish (history)

This section describes the period before IMM-2984, when the repo was private and
the Woodpecker `pull_request` steps were the PR checks. It no longer applies:
those steps are removed. Kept as the record of what they could reach
(`TestPullRequestStepsExposure`, since replaced by
`TestNoWoodpeckerPullRequestTrigger`).

- Steps on `pull_request`: the 14 listed above. No `build-*` or `deploy-*` step.
- Secrets read: `HUDDLE_TEST_DATABASE_URL`, `HUDDLE_TEST_REDIS_ADDR`,
  `HUDDLE_TEST_REDIS_PASSWORD` (throwaway test services,
  `deploy/test-services`). The deployer tokens are limited to `push` and
  `manual` secret events on the server.
- They mounted the shared `ci-cache` volume read-write; `build-*`, `publish-charts`
  and `deploy-prod` do not. (There is no `deploy-dev` step since IMM-3126; dev
  deploys through ArgoCD from the published charts.)
- Read on 2026-11-26 through the API: `require_approval: "forks"`,
  `trusted: {network: false, volumes: true, security: false}`. Keep approval on
  while any outside PR can arrive; an approver must read the PR's
  `.woodpecker.yml` diff, not only the code.
