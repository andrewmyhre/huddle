# deploy/dev: what stays, and why

Dev (`https://huddle-dev.immutablesoftware.dev`, namespaces `huddle-go-dev` and
`huddle-go-agents`) deploys through ArgoCD (IMM-3126, epic IMM-3116). The
Applications live in the homelab repo: `huddle-dev` follows the published
`huddle` chart (`0.*`, auto-sync) and `huddle-platform-dev` follows
`huddle-platform` (synced by hand: it holds the RBAC, the admission policies and
the namespaces, so a human decides when it moves). Woodpecker's `publish-charts`
step publishes a new pair on every push to `main`. There is no `deploy-dev` step
and nothing here is applied by the pipeline any more.

Everything this directory used to hold that a chart renders is gone (namespaces,
the app Deployments and Services, Postgres, Redis, the Ingresses, every Role,
RoleBinding and ServiceAccount, the admission policies, the agents namespace
objects, the files broker). Read it from the charts:

- `charts/huddle-platform` (values: `values-dev.yaml`): cluster-scoped and
  admin-applied objects.
- `charts/huddle` (values: `values-dev.yaml`): the app.

The old files and their runbook are in git history (`git show 6b9437c3:deploy/dev/README.md`,
the commit before they were removed). How to install the charts is in
`docs/install.md`; how the values and publishing work is in `docs/deploy-config.md`.

## What stays

| File | Why it stays |
|---|---|
| `credentials-key-sealed.yaml`, `dev-services-sealed.yaml`, `files-token-agents-sealed.yaml`, `files-token-api-sealed.yaml`, `google-oauth-sealed.yaml`, `ses-invitations-sealed.yaml` | SealedSecrets are in neither chart. The charts name each Secret and never hold one. They are sealed to this cluster's controller, so they are safe in the repo, and the cluster already has the Secrets they unseal into. `TestFilesTokenSealedSecrets` checks the two files-token ones. They stay until homelab owns them. |
| `image-digests.yaml` | ConfigMap `huddle-go-image-digests` is pipeline data in neither chart, and prod's `deploy-prod` step still reads it (commit and digests of the last build dev ran). The file also holds the writer and reader Roles, which `charts/huddle-platform` renders too; the ConfigMap is the part only this file creates. Nothing writes the record now that `deploy-dev` is gone, so it is frozen at the last build the old dev deploy recorded. It goes in the prod follow-up (`docs/prod-cutover.md`), and Argo must never be told to manage or prune it. |

No `deployer-token.yaml` remains for dev: the dev deployer is not used by any
step. The dev `huddle-go-deployer` ServiceAccount, its Role and its admission
guard are still rendered by `charts/huddle-platform` because prod uses the same
templates; they are removed with the prod follow-up.

## Not in this directory

- Re-applying the agents admission policy by hand (`scripts/owner/apply-agents-policy.sh`)
  is a prod-only tool now; on dev, sync `huddle-platform-dev`.
- A change to an object a chart owns is a pull request against the chart, then a
  sync of the Application, not a `kubectl apply`.
