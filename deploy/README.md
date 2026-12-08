# deploy/

Argo CD deploys huddle (IMM-3126). The raw per-environment manifests that lived
under `deploy/dev` and `deploy/prod`, the `kubectl apply` pipeline steps and
the deployer accounts are gone. What runs is rendered from two Helm charts, and
Argo (in the homelab repo) syncs both environments from the published OCI
charts:

- `charts/huddle-platform`: cluster-scoped objects, namespaces, RBAC, admission
  policies. Synced by hand.
- `charts/huddle`: the app (api, ui, Postgres, Redis, files broker, Ingresses).

Prod moves by bumping the pinned chart version in the homelab repo. The
`publish-charts` step of `.woodpecker.yml` only publishes. See
`docs/deploy-config.md` and `docs/install.md`.

## What stays here

| path | why it stays |
|---|---|
| `deploy/dev/*-sealed.yaml`, `deploy/prod/*-sealed.yaml` | SealedSecrets are in neither chart (a Secret is never rendered by a chart). Each is sealed for one cluster's controller key, so it cannot be regenerated from this repository. `TestProdSealedSecrets` and `TestFilesTokenSealedSecrets` pin their names, namespaces and keys. Apply or sync them from wherever the cluster's secrets are managed; moving them to the homelab repo is a separate step. |
| `deploy/test-services/` | The throwaway Postgres and Redis CI tests use (`deploy/test-services/README.md`). Not part of either environment. |
| `deploy/grafana/` | The logs dashboard and its test. |
| `deploy/*.Dockerfile`, `deploy/ui-*.conf` | Image build inputs for the build steps. |

Sealed secrets per environment:

| file | Secret | namespace |
|---|---|---|
| `credentials-key-sealed.yaml` | `huddle-go-credentials-key` | app |
| `google-oauth-sealed.yaml` | `huddle-go-google-oauth` | app |
| `ses-invitations-sealed.yaml` | the invitation mail credentials | app |
| `dev-services-sealed.yaml` / `prod-services-sealed.yaml` | `dev-services` / `prod-services` (Postgres and Redis passwords) | app |
| `files-token-api-sealed.yaml` | `huddle-files-token` | app |
| `files-token-agents-sealed.yaml` | `huddle-files-token` | agents |

Removed with IMM-3126: the `huddle-go-deployer` and `huddle-go-prod-deployer`
accounts and their tokens, the `deployerGuard` policies, the
`huddle-go-image-digests` ConfigMap and its Roles, `scripts/render-deploy.sh`,
`scripts/owner/apply-agents-policy.sh` and `scripts/prod-select-build.sh`. If
the live cluster still holds any of those objects, delete them by hand: Argo
does not prune what it never owned.
