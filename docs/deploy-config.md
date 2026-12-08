# Deploy-time configuration (IMM-2829, IMM-3126)

This repository names no real registry, node address, admin account or
project namespace. Since IMM-3126 Argo CD deploys both environments from the
published `huddle` and `huddle-platform` Helm charts, and the real values live in
the homelab repo's Application values. The charts require them and fail the
render naming the value when one is empty (`charts/huddle/README.md`,
`docs/install.md`). The chart tests render with made-up fixture values
(`deploy_render_test.go`), the one place the tests name an address.

## Variables

The chart values that replaced the old `HUDDLE_*` placeholders:

| value | meaning | chart |
|---|---|---|
| `registry` | image registry `host:port` | both |
| `hostIP` | the control host: Kubernetes API server endpoint and NFS server | both |
| `nodeCIDRs` | every node address as `/32` (the egress floor) | both |
| `providerIP` | the private model provider's address | both |
| `adminSub` | the first Admin's Google account ID | `huddle` |
| `attachmentOrigins` | attachment store origins | `huddle` |
| catalog images | `catalogImages`, resolved by `publish-charts` from the registry's `huddle-go-harness-<type>:main` tags (IMM-3091) and baked into the published `values.yaml` | `huddle` |
| harness CLI image | `harnessCli.image.digest`, from the `build-harness-cli` step (IMM-3086), baked in the same way | `huddle` |

## Woodpecker repo secret

The pipeline builds and publishes only; nothing applies to the cluster. The one
secret it reads is `huddle_go_registry` (`REGISTRY`), by `build-api`, `build-ui`,
`build-harness-claude`, `build-harness-cli`, `build-files` and `publish-charts`.
Create it for the `push` event only, never `pull_request` (a fork's pull request
must not see it; `TestNoWoodpeckerPullRequestTrigger` pins that no step runs on a
PR). The old `huddle_go_host_ip`, `_node_cidrs`, `_provider_ip`, `_admin_sub`,
`_attachment_origins`, `*_deployer_token` and `huddle_go_files_deployer_token`
secrets are no longer read: delete them. Without the registry secret a build step
stops with `REGISTRY is empty or the placeholder unset`.

## Harness CLI image (IMM-3086)

`build-harness-cli` (after `build-harness-claude`, main push only) builds
`deploy/harness-cli.Dockerfile` and pushes `huddle-go-harness-cli:<commit>` to the
same registry, with no new secret. Its digest goes to `.harness-cli-image-digest`;
`publish-charts` bakes `huddle-go-harness-cli@sha256:...` into the published
`huddle` chart's `values.yaml`, which the chart renders into
`HUDDLE_RUNTIME_KUBERNETES_HARNESS_CLI_IMAGE`. The digest must be `sha256:<64 hex>`
or the publish fails. See `docs/design/harness-cli.md`.

## Platform changes

`charts/huddle-platform` is synced by hand: Sync the `huddle-platform` Argo
Application, or `helm upgrade huddle-platform` (a cluster admin). Every
admission policy and binding syncs in wave -1, before the RBAC in wave 0
(`TestPlatformChartSyncsPoliciesBeforeRBAC`). There is no render script and no
`apply-agents-policy.sh`: the chart is the source, and the policy values
(registry, addresses) are the Application's values.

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
- **Prod never publishes.** There is no manual pipeline; prod moves by
  changing the chart version the homelab repo's Argo CD Application pins.
- **List what is published:** `curl http://registry.registry.svc.cluster.local:5000/v2/charts/huddle/tags/list`
  (and `.../charts/huddle-platform/tags/list`) from inside the cluster.

The `chart-install` job in `.github/workflows/pr.yml` (`scripts/ci-kind-install.sh`)
installs both charts into an empty kind cluster with test values.

## Not covered

`settings.DefaultKubeImageRepo` is now `registry.example.com:30500/...`, a
neutral default; the manifests always set `HUDDLE_RUNTIME_KUBERNETES_IMAGE_REPO`.
`.copier-answers.yml` holds a neutral registry: nothing reads it at build or
deploy time (only `copier update`, which `scripts/copier-update.sh` runs).
