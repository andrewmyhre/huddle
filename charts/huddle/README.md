# charts/huddle

The huddle-go app for one environment (IMM-3118, IMM-3119): the API and UI
Deployments and Services, the two Ingresses, Postgres, Redis and the files
broker. It renders no Role, RoleBinding or ServiceAccount (the `huddle`
Argo AppProject blacklists them): those live in `charts/huddle-platform`, and
the API Deployment names its ServiceAccount through `api.serviceAccountName`.
Secrets are only named (`secrets.*`), never rendered.

```sh
helm template huddle charts/huddle -n huddle-go-dev \
  -f charts/huddle/values-dev.yaml -f deploy-time-values.yaml
```

`deploy-time-values.yaml` supplies what the removed `scripts/render-deploy.sh` took from
the environment: `registry`, `hostIP`, `nodeCIDRs`, `providerIP`,
`adminSub`, `attachmentOrigins`. They are required and empty by default, so a
render without them fails naming the value. Image digests default to the
placeholder `sha256:set-by-pipeline`; CI fills them in each published chart
version (IMM-3121).

`chart_huddle_test.go` (repository root) proves the chart renders the same
objects as `charts/huddle/templates/{api,ui,ingress,ingress-upload}.yaml` for dev and
prod, and needs `helm` on PATH.

## Postgres, Redis and the files broker

Each of `postgres`, `redis` and `filesBroker` has `enabled: true` by default.
Set it false to use something that already runs, and fill the matching
`external` block, which the API then reads (a missing value fails the render
naming it):

| component | external values | secret |
|---|---|---|
| postgres | `postgres.external.host`, `port`, `database`, `user`, `sslmode` | `secrets.services`, key `postgres-password` |
| redis | `redis.external.addr` (`host:port`) | `secrets.services`, key `redis-password` |
| files broker | `filesBroker.external.url` | `secrets.filesToken`, key `token` |

The files broker renders into `agentsNamespace`, so this chart writes to two
namespaces. Its claim binds the PersistentVolume that `charts/huddle-platform`
renders (`filesBroker.volumeName`, default `<agentsNamespace>-files-root`).
The claim names `postgres-data` and `huddle-files-root`, and Postgres's
selector `app: postgres`, are fixed so Argo adopts the existing volumes at
cutover; the test pins them literally. The broker image is
`filesBroker.image`, a digest like the other images (it is set per published chart version: `scripts/publish-charts.sh` writes the digest from `.files-image-digest` into `filesBroker.image.digest` in the published values, so there is no digest file in `deploy/`).

## Platform version gate (IMM-3120)

The app must not run ahead of the `huddle-platform` it needs (prod's api once
started pods with an init container the live admission policy still forbade).

- `platform.minVersion` (default `0.2.0`) is the oldest platform allowed. It is
  passed to the api as `HUDDLE_PLATFORM_MIN_VERSION`. Versions are plain
  `MAJOR.MINOR.PATCH` (CI publishes `<major>.<minor>.<pipeline>`): no `v`
  prefix, pre-release or build metadata.
- `huddle-platform` renders ConfigMap `huddle-go-platform` (`data.version` is
  the chart version) in each app namespace, and a Role
  `huddle-go-platform-version-reader` that lets the api ServiceAccount `get`
  only that ConfigMap. The homelab AppProject must allow namespaced `ConfigMap`.
- At `helm install` or `upgrade`, `templates/platform-gate.yaml` looks the
  ConfigMap up and fails the render when its version is lower, naming both
  versions and the fix (`helm upgrade huddle-platform ...` or sync the
  `huddle-platform` Application in Argo). Under `helm template` and Argo,
  `lookup` returns nothing and this check passes silently.
- At startup the api reads the ConfigMap and exits non-zero when it is lower,
  missing, forbidden or malformed, with the same message, so a rolling update
  keeps the old pods serving and Argo shows the app Degraded. A transient API
  error is retried for up to about 60 seconds; NotFound, Forbidden and
  Unauthorized fail at once. With `HUDDLE_PLATFORM_MIN_VERSION` unset (local
  dev, tests, docker compose) the check is skipped.
- Raise `platform.minVersion` in any change that needs a newer platform (an
  admission policy, RBAC, a namespace object). The install-time lookup is
  unverified on a real cluster.
