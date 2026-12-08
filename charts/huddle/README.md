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

`deploy-time-values.yaml` supplies what `scripts/render-deploy.sh` takes from
the environment today: `registry`, `hostIP`, `nodeCIDRs`, `providerIP`,
`adminSub`, `attachmentOrigins`. They are required and empty by default, so a
render without them fails naming the value. Image digests default to the
placeholder `sha256:set-by-pipeline`; CI fills them in each published chart
version (IMM-3121).

`chart_huddle_test.go` (repository root) proves the chart renders the same
objects as `deploy/<env>/{api,ui,ingress,ingress-upload}.yaml` for dev and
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
`filesBroker.image`, a digest like the other images (it replaces
`deploy/prod/files-broker.digest`).
