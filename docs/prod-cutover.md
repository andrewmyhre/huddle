# Prod cutover to ArgoCD (IMM-3123, IMM-3126)

Runbook for the human who moves prod (`https://huddle.immutablesoftware.dev`,
namespaces `huddle-go-prod` and `huddle-go-prod-agents`) from the raw
`deploy/prod` path to the two Helm charts, through ArgoCD. Dev already runs this
way (`deploy/dev/README.md`). **Nothing here is done by an agent: it restarts
pods and ends running sessions, so you pick the time.**

Until you run it, prod is still deployed by the manual `deploy-prod` Woodpecker
step and the files under `deploy/prod`. Know that this path is frozen: the digests
record `deploy-prod` reads (ConfigMap `huddle-go-image-digests` in `huddle-go-dev`)
was last written by the old `deploy-dev` step, which no longer exists. Do not fire
`deploy-prod` to get a newer build; do the steps below.

## Before you start

1. No session is running. A cutover rolls the API, so check with the Admin's
   session list or the API log, and wait or warn people.
2. Pick the chart pair. Woodpecker publishes `huddle` `0.1.N` and `huddle-platform`
   `0.2.N` from the same pipeline number N on every push to `main`. From inside the
   cluster:

   ```sh
   curl -s http://registry.registry.svc.cluster.local:5000/v2/charts/huddle/tags/list
   curl -s http://registry.registry.svc.cluster.local:5000/v2/charts/huddle-platform/tags/list
   ```

   Take the highest N that appears in both lists and that has been running on dev
   (`huddle-dev` follows `0.*`, so dev is already on the newest). Prod will run the
   images baked into that pair, which is every change merged since the frozen
   record. Migrations are forward-only, so read the commits between the two and be
   sure an older API is not needed for a rollback.
3. Take a Postgres backup of `huddle-go-prod` the way you normally do. The charts
   adopt the existing Postgres Deployment and PVC (same names); a refused sync is
   the failure mode, never a recreate. If Argo reports a sync error on the Postgres
   Deployment selector or the PVC, stop: do not clear it by deleting either.

## Steps

The homelab branch is `feat/imm-3123-huddle-prod-argo` (Applications
`huddle-platform-prod` and `huddle-prod`, and the two AppProjects). Both
Applications carry the placeholder version `0.0.0-set-at-cutover`, which is not a
published version.

1. **Pin the versions.** In that branch set `targetRevision` of
   `huddle-platform-prod` to `0.2.N` and of `huddle-prod` to `0.1.N`, exactly,
   never a range. Check the branch still holds the real addresses in each
   Application's `helm.valuesObject` (the huddle repo is public and its scrub test
   forbids them, so `values-prod.yaml` carries documentation placeholders).
2. **Merge it, platform first.** `huddle-prod` has automated sync, and the API
   refuses to start while the platform ConfigMap is missing or older than the app
   chart needs (IMM-3120). Merging both Applications at once is survivable (the new
   API pods fail to start and the old ones keep serving, because the rollout is
   rolling) but leaves prod half-rolled while you work. To avoid that, merge in two
   steps: first the AppProjects and `huddle-platform-prod.yaml`, then
   `huddle-prod.yaml` after step 4.
3. **Sync `huddle-platform-prod` by hand** in the Argo UI, after reading the diff.
   It has no automated sync on purpose. Argo applies the admission policies and
   bindings before the RBAC (sync wave -1, `docs/install.md` "Ordering"). The sync
   adopts the existing objects: expect the diff to be the `huddle-go/platform-version`
   label, the sync-wave and keep annotations, the new `huddle-go-platform` ConfigMap
   and its version-reader Role and RoleBinding, and nothing else. A diff in a Role,
   a policy expression or a NetworkPolicy is not expected: stop and compare it with
   `deploy/prod` at the commit prod runs.
4. **Verify the platform.** `kubectl get validatingadmissionpolicy -l
   app.kubernetes.io/part-of=huddle-go` lists the same policies as before, each
   without a type-checking warning in `.status.typeChecking`, and
   `kubectl -n huddle-go-prod get configmap huddle-go-platform -o jsonpath='{.data.version}'`
   prints `0.2.N`.
5. **Merge `huddle-prod.yaml`** (or the rest of the branch). Argo adopts the app
   objects and rolls the API and UI to the digests of the pinned chart.
6. **Watch `huddle-prod` adopt.** In Argo it goes OutOfSync, then Syncing, then
   Healthy. Watch `kubectl -n huddle-go-prod rollout status deployment/huddle-go-api`
   and `.../huddle-go-ui`. The Postgres, Redis and files broker Deployments should
   not restart unless their image or spec changed. The PVCs stay Bound.
7. **Verify the site, website and API.** Both must answer with no 5xx:

   ```sh
   curl -sS -o /dev/null -w '%{http_code}\n' https://huddle.immutablesoftware.dev/
   curl -sS -o /dev/null -w '%{http_code}\n' https://huddle.immutablesoftware.dev/health
   ```

   Then open the site, sign in, start a session, dispatch a sub-agent and check a
   file syncs, the same acceptance as dev. A 502 or 503 on either URL means roll
   back now, not after investigating.
8. **Check the old path is dormant.** The `deploy-prod` step still exists. Do not
   run it again: with Argo owning the objects it would fight the sync. The follow-up
   below deletes it.

## Rollback

- **The app** (`huddle-prod`, automated): change `targetRevision` back to the
  previous exact version by a homelab PR and merge it. Do not `argocd app set`; the
  root app's self-heal reverts it. The first cutover has no previous chart version,
  so for that one use the last resort below. A rollback does not undo a migration.
- **The platform** (`huddle-platform-prod`, manual): set the previous exact version,
  merge, sync by hand. If the sync was refused halfway, nothing was recreated.
- **Last resort, back to the raw path.** Delete both Applications (they carry no
  finalizer, so no live object is deleted), then run `deploy-prod` with
  `DEPLOY_COMMIT` set to the commit it should deploy. That commit must be the
  frozen record's, because the step refuses any other and the record is not
  refreshed: it puts prod back on the build the old dev deploy last recorded. The
  raw files stay in the repo until the follow-up PR below lands, so this works only
  before then.

## Follow-up PR: delete the prod raw path

Open it after prod has been healthy on Argo for as long as you want a rollback
window, and after you have no use for the last-resort rollback. It deletes exactly:

- **`.woodpecker.yml`:** the `deploy-prod` step and the header comments about it, so
  the manual event runs nothing (remove the `manual` entries and the second clone,
  and update `pipeline_test.go` and `TestWorkflowWhen` / `TestOnlyDeployProdRunsOnManual`
  to match).
- **`deploy/prod/`:** `agents-apiserver-cnp.yaml`, `agents-namespace.yaml`,
  `agents-policy.yaml`, `agents-rbac.yaml`, `api-egress-discovery-rbac.yaml`,
  `api-kubebindings-rbac.yaml`, `api-pvc-policy.yaml`, `api-rbac.yaml`,
  `api-storageclass-rbac.yaml`, `api.yaml`, `deployer-guard-policy.yaml`,
  `deployer-token.yaml`, `files-broker.digest`, `files-broker-infra.yaml`,
  `files-broker-rbac.yaml`, `files-broker.yaml`, `ingress-upload.yaml`,
  `ingress.yaml`, `namespace.yaml`, `postgres.yaml`, `rbac.yaml`, `redis.yaml`,
  `ui.yaml`. Keep the six SealedSecrets (`credentials-key-sealed.yaml`,
  `files-token-agents-sealed.yaml`, `files-token-api-sealed.yaml`,
  `google-oauth-sealed.yaml`, `prod-services-sealed.yaml`,
  `ses-invitations-sealed.yaml`) and rewrite `deploy/prod/README.md` the way
  `deploy/dev/README.md` was.
- **`deploy/dev/image-digests.yaml`:** the digests record. Delete the ConfigMap in
  the cluster afterwards (`kubectl -n huddle-go-dev delete configmap huddle-go-image-digests`).
- **Scripts:** `scripts/render-deploy.sh`, `scripts/prod-select-build.sh`,
  `scripts/owner/apply-agents-policy.sh`.
- **Tests:** `render_deploy_test.go`, `deploy_digests_test.go`, the prod step tests
  in `deploy_raw_test.go` (keep `TestFilesTokenSealedSecrets` and `TestProdSealedSecrets`, moved to a
  file of their own), the prod raw-path parts of `deploy_prod_test.go`, and the
  allowlist entries in `chart_render_test.go`.
- **`charts/huddle-platform`:** the deployer ServiceAccount, Role and RoleBinding
  (`templates/rbac.yaml`), both deployer guard policies
  (`templates/deployer-guard-policy.yaml`), `templates/image-digests-rbac.yaml`,
  `templates/files-broker-rbac.yaml`'s files-deployer ServiceAccount, Role and
  RoleBinding, and the `deployerGuard.*` values, then bump the chart's minor
  version. Sync `huddle-platform-dev` and `huddle-platform-prod` afterwards.
- **Docs:** the prod parts of `docs/deploy-config.md`, `docs/ci-fork-prs.md` and
  `llms.txt`.
- **Woodpecker repo secrets (by hand, not in the PR):** `huddle_go_host_ip`,
  `huddle_go_node_cidrs`, `huddle_go_provider_ip`, `huddle_go_admin_sub`,
  `huddle_go_attachment_origins`, `huddle_go_prod_deployer_token`,
  `huddle_go_prod_files_deployer_token`, `huddle_go_deployer_token`,
  `huddle_go_files_deployer_token`.
- **Cluster objects (by hand, not in the PR):** the leftover deployer token Secrets
  in `huddle-go-dev`, `huddle-go-prod` and the agents namespaces, and the
  ConfigMap named above.
