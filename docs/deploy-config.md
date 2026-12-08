# Deploy-time configuration (IMM-2829)

This repository names no real registry, node address, admin account or
project namespace.

**Dev deploys through ArgoCD (IMM-3126).** Woodpecker publishes both Helm charts
on every push to `main` (see "Chart publishing" below). The homelab repo's Argo
Applications install them: `huddle-dev` follows `huddle` `0.*` with auto-sync,
`huddle-platform-dev` follows `huddle-platform` and is synced by hand. The
environment's real addresses are not in this repository: they are the Application's
`helm.valuesObject`, layered over the documentation-range values in
`charts/<chart>/values-dev.yaml` and `values-prod.yaml`. `docs/install.md` lists
which values an installer must set. There is no `deploy-dev` step.

**Prod deploys through ArgoCD too.** There is no kubectl deploy path left:
no `deploy-dev` or `deploy-prod` step, no `scripts/render-deploy.sh`, no
deployer ServiceAccount or token, and no `huddle-go-image-digests` record. The
tests read what `helm template` renders from the charts (`chart_render_test.go`).

## Moving prod (ongoing flow)

Prod follows exact chart versions, set in the homelab repo:

1. Pick the published `huddle` and `huddle-platform` versions (see "Chart
   publishing"; a push to `main` publishes a pair).
2. Open a homelab pull request that bumps the exact versions in
   `huddle-prod.yaml` and `huddle-platform-prod.yaml`.
3. Merge it. **Platform before app**: a human Syncs `huddle-platform-prod` first
   (it holds the RBAC, admission policies and namespaces, so it is never
   auto-synced), then `huddle-prod` adopts the new app chart. The app chart
   refuses to install on a platform older than its `platform.minVersion`.
4. Check the site and the API after the sync.

**Rollback** is a homelab pull request that sets the previous exact versions,
then the same Syncs, platform first if the platform chart moved.

A platform sync prunes objects the new chart no longer renders. When a platform
chart version removes objects (0.3.0 removed the deployer objects), the sync
shows them as pruned.

## Deploy-time values

Chart values replace the old `HUDDLE_*` variables: the registry, host, node
CIDRs, provider address, admin subject and attachment origins are the
Application's `helm.valuesObject` (`docs/install.md` lists them). The catalog
image list is `catalogImages` and the harness CLI image is `harnessCli.image` in
`charts/huddle/values.yaml`; `publish-charts` bakes in their digests.

## Woodpecker repo secrets

Create each with the `push` event only, never `pull_request` (a fork's pull
request must not see them; `TestNoWoodpeckerPullRequestTrigger` pins that no
step runs on a PR).

| secret | variable | read by | events |
|---|---|---|---|
| `huddle_go_registry` | `REGISTRY` (`HUDDLE_REGISTRY`) | `build-api`, `build-ui`, `build-harness-claude`, `build-harness-cli`, `build-files`, `publish-charts` | push |

Every other secret the old deploy steps read is read by no step now and can be
deleted in Woodpecker: `huddle_go_host_ip`, `huddle_go_node_cidrs`,
`huddle_go_provider_ip`, `huddle_go_admin_sub`, `huddle_go_attachment_origins`,
and the dev and prod deployer and files-deployer tokens. Without the registry
secret a build step stops with `REGISTRY is empty or the placeholder unset`.

## Session and project volume storage class (IMM-3134)

Two settings choose the class of the volumes that hold session data:

- Project sessions claim: `api.volumes.sessionsStorageClass` (env `HUDDLE_VOLUMES_SESSIONS_STORAGE_CLASS`), default `longhorn`.
- Session repository workspace (`session-<uuid>-repos`): `api.volumes.repoWorkspaceClass` and `repoWorkspaceSize` (env `HUDDLE_REPO_WORKSPACE_CLASS`, `HUDDLE_REPO_WORKSPACE_SIZE`), defaults `longhorn` and `10Gi`. The GitHub integration's global config values `repo_workspace_class` and `repo_workspace_size` win when set.

Class notes: `fast` is node-local (local-path) and pins every pod that mounts the volume to one node. `nfs` is a network class with reclaim policy Retain. `longhorn` is a network class with reclaim policy Delete, ReadWriteOnce, not node-pinned; it must exist in the cluster (it is also the class the agents admission policy allows). Existing volumes keep their class; only new claims (new projects, new sessions) get the new default.

## Harness CLI image (IMM-3086)

`build-harness-cli` (after `build-harness-claude`, main push only) builds
`deploy/harness-cli.Dockerfile` and pushes `huddle-go-harness-cli:<commit>` to the
same registry, with no new secret. Its digest goes to `.harness-cli-image-digest`;
`publish-charts` bakes `huddle-go-harness-cli@sha256:...` into the chart's
`harnessCli.image.digest` default, which sets
`HUDDLE_RUNTIME_KUBERNETES_HARNESS_CLI_IMAGE`. The server does not read the setting yet (IMM-3087). See `docs/design/harness-cli.md`.

## Platform objects

The objects an admin used to apply by hand are the `huddle-platform` chart,
synced from Argo (`huddle-platform-dev`, `huddle-platform-prod`).

The catalog images' `build.sh` and `buildkitd.toml` live in huddle-containers
(IMM-3091).

## API settings left at their default

Not every setting is a placeholder: a setting the manifests do not set takes its default from `settings/settings.go`, and `settings/settings_test.go` counts the keys. These are worth knowing when tuning an install:

| variable | default | meaning |
|---|---|---|
| `HUDDLE_SESSIONS_CHILD_RETENTION` | `1h` | how long an ended (stopped or failed) sub-agent session is kept before the child sweep deletes it with its messages and events (IMM-3115, `docs/sessions.md`); a Go duration, `0` keeps them for good, negative is refused at start. Top-level sessions are never deleted by it. |

## Chart publishing (IMM-3121)

Every push to `main` publishes both Helm charts, `huddle-platform` and `huddle`,
to the in-cluster OCI registry at `oci://registry.registry.svc.cluster.local:5000/charts`
(plain HTTP). The `publish-charts` Woodpecker step runs `scripts/publish-charts.sh`.

- **Versions** are `<major>.<minor>.<pipeline number>`, with major and minor read
  from each chart's own `Chart.yaml`. The pipeline number only grows, so the version
  needs no stored state, and a `platform.minVersion` comparison keeps working.
- **Digests are defaults.** The script writes each image digest the same pipeline
  built (api, ui, both harness images, the files broker, and the catalog images
  resolved from the registry's `:main` tags) into the packaged copy of
  `charts/huddle/values.yaml`. Installing a published `huddle` version with no
  overrides runs exactly the images built with it. The checkout is never edited, and
  the step fails if a digest is not `sha256:` plus 64 hex or any `set-by-pipeline`
  placeholder is left.
- **Published versions are immutable.** A re-run that finds its version already
  in the registry leaves it alone.
- **Dev follows it.** `huddle-dev` tracks `huddle` `0.*` with auto-sync, so a
  merge to `main` reaches dev when the pipeline publishes. `huddle-platform-dev`
  is synced by a human.
- **Prod never publishes.** Prod moves by changing the chart version a cluster's
  Argo CD Application pins (see "Moving prod").
- **List what is published:** `curl http://registry.registry.svc.cluster.local:5000/v2/charts/huddle/tags/list`
  (and `.../charts/huddle-platform/tags/list`) from inside the cluster.

The `chart-install` job in `.github/workflows/pr.yml` (`scripts/ci-kind-install.sh`)
installs both charts into an empty kind cluster with test values.

## Session repository workspaces (IMM-3136)

A session's repository workspace (`/repos`, the claim `session-<uuid>-repos`, `10Gi` by default) counts against the `harness` ResourceQuota (`requests.storage`) of the agents namespace. It used to live until the session row was deleted, so stopped, failed and abandoned sessions filled the quota and new sessions launched without `/repos`. A sweep now releases workspaces nothing uses:

| variable | default | meaning |
|---|---|---|
| `HUDDLE_SESSIONS_REPOS_RETENTION` | `24h` | how long a session may go unused (its `updated_at`) before the sweep, every 5 minutes, deletes its workspace claim; a Go duration, `0` turns the sweep off (claims then live until the session is deleted), negative is refused at start |

- A stopped or failed session's workspace goes after 10 minutes, not the retention: it ended for good. Idle, interrupted, queued, running and waiting sessions are held to the retention alone.
- A claim is never deleted while a pod in the agents namespace mounts it, while the session has a run or a live harness, while a resume is starting, or once it is terminating.
- The session row stays. It is marked released (`session_repos_released`), the session view says so, and a resume makes a new claim and clones afresh. **Work in the workspace that was not pushed is lost**: lower the retention only with that in mind, and tell people to push.
- When the quota is already full at launch, the session stores a `repo_workspace_quota` notice naming the quota (`harness`, `requests.storage`) and the retention, and the launch goes ahead without `/repos`.

## Not covered

`settings.DefaultKubeImageRepo` is now `registry.example.com:30500/...`, a
neutral default; the manifests always set `HUDDLE_RUNTIME_KUBERNETES_IMAGE_REPO`.
`.copier-answers.yml` holds a neutral registry: nothing reads it at build or
deploy time (only `copier update`, which `scripts/copier-update.sh` runs with
`deploy/dev` and `deploy/prod` excluded).
