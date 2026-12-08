# charts/huddle

The huddle-go app for one environment (IMM-3118): the API and UI Deployments
and Services, and the two Ingresses. Postgres, Redis and the files broker join
in IMM-3119. It renders no Role, RoleBinding or ServiceAccount (the `huddle`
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
