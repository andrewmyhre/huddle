# Deploy-time configuration (IMM-2829)

This repository names no real registry, node address, admin account or
project namespace. The files under `deploy/dev` and `deploy/prod` carry `${HUDDLE_...}`
placeholders.
`scripts/render-deploy.sh SRC [DST]` fills them from the environment, with plain
`sed` (no `envsubst`), and **fails, writing nothing, when**:

- a placeholder the file uses has no value, an empty value, or the value `unset`;
- a value holds a character outside `[A-Za-z0-9._:/,@=-]`;
- the file holds a `${HUDDLE_...}` the script does not know (a typo).

A variable the file does not use is not required, so deploy-dev needs no
namespace list. `deploy_render_test.go` runs the same script over every deploy
file with made-up fixture values, and every deploy test reads the manifests
through it.

## Variables

| variable | meaning | used by |
|---|---|---|
| `HUDDLE_REGISTRY` | image registry `host:port` | `api.yaml`, `ui.yaml`, `files-broker.yaml`, `agents-policy.yaml` |
| `HUDDLE_HOST_IP` | the control host: Kubernetes API server endpoint and NFS server | `api.yaml`, `agents-policy.yaml`, `files-broker-infra.yaml` |
| `HUDDLE_NODE_CIDRS` | comma list of every node address as `/32` | `api.yaml` (egress floor), `agents-policy.yaml` (as a CEL list, derived) |
| `HUDDLE_PROVIDER_IP` | the private model provider's address | `api.yaml`, `agents-policy.yaml` |
| `HUDDLE_ADMIN_SUB` | the first Admin's Google account ID | `api.yaml` |
| `HUDDLE_ATTACHMENT_ORIGINS` | comma list of attachment store origins | `api.yaml` |
| `HUDDLE_RUNTIME_KUBERNETES_TYPE_IMAGES` | the catalog images this deploy runs, `type=reference,type=reference` (IMM-3053); the manifests carry the placeholder `types-set-by-pipeline`, which `deploy-dev` fills by resolving each type's `huddle-go-harness-<type>:main` (pushed by huddle-containers, IMM-3091) to its digest in the registry, falling back per type to the recorded dev build when a tag does not resolve, and `deploy-prod` from the recorded dev build; empty (a record from before) names none | `api.yaml` |
| `HUDDLE_RUNTIME_KUBERNETES_HARNESS_CLI_IMAGE` | the harness CLI image injected at launch into every catalog image but the stock one (IMM-3087, IMM-3112): `<prefix><name>@sha256:<64 hex>` under `HUDDLE_RUNTIME_KUBERNETES_IMAGE_PREFIX`; the API refuses to start with a tag, a short digest or a path outside the prefix. Empty (the default) injects nothing, and then a catalog image cannot launch. deploy-dev renders it from the `build-harness-cli` step and records it for deploy-prod (IMM-3086); deploy-dev fails without a valid digest, since every catalog image needs it (IMM-3091, IMM-3112) | `api.yaml` |

## Woodpecker repo secrets

The pipeline reads the first six. Create each with the `push` and `manual`
events only, never `pull_request` (a fork's pull request must not see them;
`TestNoWoodpeckerPullRequestTrigger` pins that no step runs on a PR).

| secret | variable | read by | events |
|---|---|---|---|
| `huddle_go_registry` | `REGISTRY` (`HUDDLE_REGISTRY`) | `build-api`, `build-ui`, `build-harness-claude`, `build-harness-cli`, `build-files`, `deploy-dev`, `deploy-prod` | push, manual |
| `huddle_go_host_ip` | `HUDDLE_HOST_IP` | `deploy-dev`, `deploy-prod` | push, manual |
| `huddle_go_node_cidrs` | `HUDDLE_NODE_CIDRS` | `deploy-dev`, `deploy-prod` | push, manual |
| `huddle_go_provider_ip` | `HUDDLE_PROVIDER_IP` | `deploy-dev`, `deploy-prod` | push, manual |
| `huddle_go_admin_sub` | `HUDDLE_ADMIN_SUB` | `deploy-dev`, `deploy-prod` | push, manual |
| `huddle_go_attachment_origins` | `HUDDLE_ATTACHMENT_ORIGINS` | `deploy-dev`, `deploy-prod` | push, manual |

The build steps and `deploy-dev` run on a push to `main`; `deploy-prod` runs on
a manual event. The existing deployer token secrets are unchanged.

Without them the deploy fails, loudly: a build step stops with
`REGISTRY is empty or the placeholder unset`, and a deploy step stops in
`render-deploy.sh` naming the variable, before anything is applied.

## Harness CLI image (IMM-3086)

`build-harness-cli` (after `build-harness-claude`, main push only) builds
`deploy/harness-cli.Dockerfile` and pushes `huddle-go-harness-cli:<commit>` to the
same registry, with no new secret. Its digest goes to `.harness-cli-image-digest`;
`deploy-dev` renders `huddle-go-harness-cli@sha256:...` into
`HUDDLE_RUNTIME_KUBERNETES_HARNESS_CLI_IMAGE` in `deploy/dev/api.yaml` and records
it as the `cli` key of the `huddle-go-image-digests` ConfigMap, which `deploy-prod`
reads for `deploy/prod/api.yaml`. A ConfigMap record from before this step has no
`cli`, which `deploy-prod` treats as "skip": it does no digest or registry check
for the cli image and drops the `HUDDLE_RUNTIME_KUBERNETES_HARNESS_CLI_IMAGE` line
from the rendered `api.yaml` (the server reads an unset setting as empty). A
non-empty `cli` must be `sha256:<64 hex>` and be present in the registry. The
server does not read the setting yet (IMM-3087). See `docs/design/harness-cli.md`.

## One-time admin applies

The manifests the pipeline never applies (`agents-policy.yaml`,
`files-broker-infra.yaml` and the rest in the README tables) are rendered by hand
with the same script, with all variables in the environment:

```sh
export HUDDLE_REGISTRY=<host:port> HUDDLE_HOST_IP=<ip> HUDDLE_NODE_CIDRS=<ip/32,...> \
  HUDDLE_PROVIDER_IP=<ip>
sh scripts/render-deploy.sh deploy/dev/agents-policy.yaml | kubectl apply -f -
```

To re-apply `agents-policy.yaml` after a change, `sh scripts/owner/apply-agents-policy.sh dev` (or `prod`) needs no variables: it reads them from the cluster's live policies, dry-runs the render on the server, then applies it (`--dry-run` stops after the check).

The catalog images' `build.sh` and `buildkitd.toml` live in huddle-containers
(IMM-3091).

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
- **Prod never publishes.** The manual pipeline does not run the step; prod moves by
  changing the chart version a cluster's Argo CD Application pins.
- **List what is published:** `curl http://registry.registry.svc.cluster.local:5000/v2/charts/huddle/tags/list`
  (and `.../charts/huddle-platform/tags/list`) from inside the cluster.

The `chart-install` job in `.github/workflows/pr.yml` (`scripts/ci-kind-install.sh`)
installs both charts into an empty kind cluster with test values.

## Not covered

`settings.DefaultKubeImageRepo` is now `registry.example.com:30500/...`, a
neutral default; the manifests always set `HUDDLE_RUNTIME_KUBERNETES_IMAGE_REPO`.
`.copier-answers.yml` holds a neutral registry: nothing reads it at build or
deploy time (only `copier update`, which `scripts/copier-update.sh` runs with
`deploy/dev` and `deploy/prod` excluded).
