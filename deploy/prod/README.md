# deploy/prod: what stays, and why

Prod (`https://huddle.immutablesoftware.dev`, namespaces `huddle-go-prod` and
`huddle-go-prod-agents`) deploys through ArgoCD (IMM-3126, epic IMM-3116). The
Applications live in the homelab repo: `huddle-prod` follows the published
`huddle` chart and `huddle-platform-prod` follows `huddle-platform`, both at an
exact version. Nothing here is applied by a pipeline: there is no `deploy-prod`
step, no `scripts/render-deploy.sh`, and no deployer account.

How prod moves, and how to roll back, is in `docs/deploy-config.md` ("Moving
prod"). How to install the charts is in `docs/install.md`.

Everything this directory used to hold that a chart renders is gone. Read it from
the charts (values: `values-prod.yaml`): `charts/huddle-platform` for the
cluster-scoped objects and `charts/huddle` for the app. The old manifests and the
old runbook are in git history (`git show 6b9437c3:deploy/prod/README.md`, the
commit before they were removed).

## What stays

| File | Why it stays |
|---|---|
| `credentials-key-sealed.yaml`, `prod-services-sealed.yaml`, `files-token-agents-sealed.yaml`, `files-token-api-sealed.yaml`, `google-oauth-sealed.yaml`, `ses-invitations-sealed.yaml` | SealedSecrets are in neither chart. The charts name each Secret and never hold one. They are sealed to this cluster's controller, so they are safe in the repo, and the cluster already has the Secrets they unseal into. `TestProdSealedSecrets` and `TestFilesTokenSealedSecrets` check them. They stay until homelab owns them. |

## Left in the cluster for a human to delete

Removing the deploy path leaves these behind, and nothing in this repo uses them:

- ConfigMap `huddle-go-image-digests` in `huddle-go-dev`, and its writer and reader
  Roles (the `huddle-platform` 0.3.0 sync prunes the Roles).
- The deployer token Secrets and ServiceAccounts: `huddle-go-deployer`,
  `huddle-go-prod-deployer`, `huddle-files-deployer` (dev and prod).
- The Woodpecker repo secrets `huddle_go_host_ip`, `huddle_go_node_cidrs`,
  `huddle_go_provider_ip`, `huddle_go_admin_sub`, `huddle_go_attachment_origins`
  and the dev and prod deployer and files-deployer tokens.
