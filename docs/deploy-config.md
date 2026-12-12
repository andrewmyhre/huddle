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

**Prod deploys through ArgoCD too** (IMM-3138: its version pins are in this repository, moved by a manual pipeline; see "Deploying prod"). There is no kubectl deploy path left:
no `deploy-dev` or `deploy-prod` step, no `scripts/render-deploy.sh`, no
deployer ServiceAccount or token, and no `huddle-go-image-digests` record. The
tests read what `helm template` renders from the charts (`chart_render_test.go`).

## Deploying prod (IMM-3138)

Prod is moved by a manual Woodpecker pipeline in this repository, not by a
homelab pull request. The prod version pins live here, on the `deploy` branch;
the Argo CD Applications stay in the homelab repo, so write access to this repo
can never widen what the restricted `huddle` and `huddle-platform` projects
allow (destinations, cluster scope, kinds).

**How it fits together**

- The homelab Applications `huddle-prod` and `huddle-platform-prod` take their
  source from this repo's `deploy` branch, paths `deploy/argocd/prod/huddle` and
  `deploy/argocd/prod/huddle-platform`. Each path is a wrapper chart (`Chart.yaml`
  plus `values-prod.yaml`) with one dependency: the published chart at one EXACT
  version from `oci://registry.registry.svc.cluster.local:5000/charts`. The
  dependency version is the prod pin. Argo CD v3.5.6 builds it with
  `helm dependency build --plain-http` because the registry's repository Secret
  sets `insecureOCIForceHttp`.
- `values-prod.yaml` in the pin path is `charts/<chart>/values-prod.yaml` of the
  commit that was deployed, nested under the chart name (a wrapper passes
  values to its dependency only under that key). The real addresses stay in the
  Applications' `helm.valuesObject` in the homelab repo, nested the same way.
- `huddle-platform-prod` and `huddle-prod` both auto-sync. The api refuses to
  serve until the platform ConfigMap reports a version at or above
  `platform.minVersion` and retries for about a minute, so the rollout converges
  whichever Application syncs first.
- `deploy` holds only those pin paths. A push to it triggers no pipeline: the
  workflow admits `push` on `main` and `manual` on `main` only.

**To deploy prod**

1. Merge to `main` and wait for the push pipeline to finish: its `publish-charts`
   step publishes the pair and records the commit in each packaged chart as the
   annotation `huddle-go/commit`.
2. In Woodpecker, open the repository, choose *Run pipeline*, branch `main`, and
   run it. Only the `bump-prod-pins` step runs. A person pressing that button is
   the prod gate.
3. The step resolves the newest published `huddle` and `huddle-platform`
   versions in this commit's `major.minor` series and requires their
   `huddle-go/commit` to equal the commit the pipeline runs on. It checks they
   exist in the registry, writes the pins and pushes one commit to `deploy`. If a
   version is missing or came from another commit it stops with a message and
   pushes nothing. If prod is already pinned to those versions it pushes nothing.
4. Argo CD rolls prod. Check the site and the API afterwards.

**Rollback**: run the manual pipeline with the variables `PIN_HUDDLE_VERSION` and
`PIN_PLATFORM_VERSION` set to previous exact versions (name both; each must
exist in the registry; ranges are refused). Migrations are
forward-only, so an older api against a newer schema is a risk a rollback does
not remove. The script's `values-prod.yaml` is still the one from the commit the
pipeline runs on, so for a rollback run it on the `main` commit of that version
(or edit `deploy` by hand in an emergency).

**One-time setup (the repository owner)**

1. Create the `deploy` branch with the pin paths: it must exist before the
   homelab Applications are changed. It is created from the output of
   `scripts/bump-prod-pins.sh` at the versions prod runs (it holds nothing else).
2. Generate a key with no passphrase and no use elsewhere:
   `ssh-keygen -t ed25519 -N '' -C huddle-go-prod-pins -f deploy_key`.
3. In the repository's *Settings, Deploy keys*, add `deploy_key.pub` with
   *Allow write access*. A deploy key is scoped to this one repository.
4. In Woodpecker, add the repo secret `huddle_go_deploy_key` with the contents of
   `deploy_key`, event `manual` only (never `push` or `pull_request`), then delete
   the local key files.
5. Optional: protect `deploy` against force pushes and deletion. Do not require
   pull requests on it: the pipeline pushes directly.

The deploy key can push to any branch of this repository, including `main` if
`main` is not protected by a branch ruleset. Keep main's protection on and
bypass-free for deploy keys; the step itself only ever pushes `HEAD:deploy`.

## Deploy-time values

Chart values replace the old `HUDDLE_*` variables: the registry, host, node
CIDRs, provider address, admin subject and attachment origins are the
Application's `helm.valuesObject` (`docs/install.md` lists them). The catalog
image list is `catalogImages` and the harness CLI image is `harnessCli.image` in
`charts/huddle/values.yaml`; `publish-charts` bakes in their digests.

## Woodpecker repo secrets

Create each with the events in the last column, never `pull_request` (a fork's pull
request must not see them; `TestNoWoodpeckerPullRequestTrigger` pins that no
step runs on a PR).

| secret | variable | read by | events |
|---|---|---|---|
| `huddle_go_registry` | `REGISTRY` (`HUDDLE_REGISTRY`) | `build-api`, `build-ui`, `build-harness-claude`, `build-harness-cli`, `build-files`, `publish-charts` | push |
| `huddle_go_deploy_key` | `DEPLOY_KEY` | `bump-prod-pins` | manual |

Every other secret the old deploy steps read is read by no step now and can be
deleted in Woodpecker: `huddle_go_host_ip`, `huddle_go_node_cidrs`,
`huddle_go_provider_ip`, `huddle_go_admin_sub`, `huddle_go_attachment_origins`,
and the dev and prod deployer and files-deployer tokens. Without the registry
secret a build step stops with `REGISTRY is empty or the placeholder unset`.

## Session and project volume storage class (IMM-3134)

Two settings choose the class of the volumes that hold session data. **From IMM-3151 they are seed only:** the first start copies them into the Volumes integration's `builtin` settings (Settings, Integrations, Volumes), which then win; edit them there, no deploy needed. A change applies to claims made after it.

- Project sessions claim: `api.volumes.sessionsStorageClass` (env `HUDDLE_VOLUMES_SESSIONS_STORAGE_CLASS`), default `longhorn`. Its access mode is `api.volumes.sessionsAccessMode` (env `HUDDLE_VOLUMES_SESSIONS_ACCESS_MODE`), default `ReadWriteMany` (Longhorn serves it through a share-manager pod over NFS, as it does the Claude auth volume), so a project's driver, coder and reviewer sessions can run on different nodes. `ReadWriteOnce` is allowed but attaches the volume to one node at a time.
- Session repository workspace (`session-<uuid>-repos`): `api.volumes.repoWorkspaceClass` and `repoWorkspaceSize` (env `HUDDLE_REPO_WORKSPACE_CLASS`, `HUDDLE_REPO_WORKSPACE_SIZE`), defaults `longhorn` and `10Gi`. The GitHub integration's global config values `repo_workspace_class` and `repo_workspace_size` win when set.
- Extra project volumes (`project-<uuid>-vol-<name>`): the classes a project may pick are the cluster's StorageClasses that the platform admits (`admittedStorageClasses`) and the global Volumes `classes` lists. `HUDDLE_VOLUMES_EXTRA_STORAGE_CLASSES` is retired and ignored with a startup warning.

Agent pod labels (IMM-3203): every agent pod carries `huddle-go/type=agent` and, when the chart value `environment` is set (env `HUDDLE_RUNTIME_KUBERNETES_ENV`), `huddle-go/env=<environment>`, so `kubectl get pods -A -l huddle-go/type=agent,huddle-go/env=prod` finds an install's agents across namespaces. `charts/huddle/values-dev.yaml` and `values-prod.yaml` set `dev` and `prod` (the prod wrapper chart on the `deploy` branch is generated from the latter at the next release); unset leaves `huddle-go/env` off. It must be a valid label value (63 characters or fewer, alphanumerics, `-`, `_`, `.`); the API refuses to start otherwise. Only pods carry the labels, not the claims. A claude-login pod (a subscription sign-in, not an agent) carries `huddle-go/type=login` instead, plus `huddle-go/env`; its Secret and NetworkPolicy carry no `huddle-go/type`, so `-l huddle-go/type=agent` never matches a sign-in.

Agent placement and memory (IMM-3205): agents grow to several GB, so on a mixed cluster they should sit on the large nodes. `api.agentPreferredNodes` (env `HUDDLE_RUNTIME_KUBERNETES_PREFERRED_NODES`) is a list of `key Operator v1,v2` terms separated by `;`, each a PREFERRED node affinity term of weight 100 on every agent and login pod (never required: with the large nodes down, agents still schedule on the rest). Dev and prod set `node.immutablesoftware.dev/class NotIn laptop`. `api.agentMemoryRequest` (env `HUDDLE_RUNTIME_KUBERNETES_MEMORY_REQUEST`) sets the memory request of every agent container (dev and prod: `3Gi`, limit unchanged at `2Gi` driver default or the image's own) and is a floor under a per-image request (the image's `memory_request` resource override, IMM-2619): an image asking for less gets the floor, one asking for more keeps it, and the request never exceeds the limit. The login pod takes the affinity but keeps the driver's 512Mi request. Both are checked at API startup. A per-image override stored as data (for example a prod image with `memory_request` 1Gi) is therefore lifted to the floor without editing it.

Class notes: `fast` is node-local (local-path) and pins every pod that mounts the volume to one node. `nfs` is a network class with reclaim policy Retain. `longhorn` is a network class with reclaim policy Delete, not node-pinned (RWX through its share-manager); it must exist in the cluster (it is also the class the agents admission policy allows). Existing volumes keep their class and access mode (both are immutable on a claim); only new claims (new projects, new sessions) get the new default. The admission policies do not constrain the class or access mode of a sessions claim, so no platform chart change is needed for `ReadWriteMany` on `longhorn`.

### Replacing existing node-pinned claims

A project that was created before this change still has a `project-<uuid>-sessions` claim (and its sessions a `session-<uuid>-repos` claim) on the node-local class, so every session of it stays pinned to one node. Dev and prod data are disposable, so the claims are replaced, not migrated. With an admin kubeconfig:

```sh
KUBECONFIG=~/admin.conf scripts/owner/replace-node-pinned-sessions-claims.sh huddle-go-prod-agents
```

The script lists the `project-*-sessions` and `session-*-repos` claims whose StorageClass uses the `rancher.io/local-path` provisioner (read from the StorageClass, no name is hardcoded), skips any claim a pod mounts, shows the rest and asks before deleting. `-y` skips the question; with no terminal and no `-y` it prints the rerun command and exits nonzero. It touches no other claim. The next launch of each project or session recreates the claim on the configured class.

A session whose claim is replaced loses its SDK transcript (the conversation messages in the database are kept) and resumes fresh. Stop running sessions first: a mounted claim is skipped, and the script can be run again.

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
- **Prod never publishes.** Prod moves by the manual `bump-prod-pins` pipeline,
  which changes the pinned chart versions on the `deploy` branch (see "Deploying
  prod"). Each packaged chart carries the annotation `huddle-go/commit`, the
  commit it was built from, which that step checks.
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
