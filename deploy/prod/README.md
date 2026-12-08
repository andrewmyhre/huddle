# Prod environment

> **Status (IMM-3126): this raw path is on its way out.** Dev deploys through
> ArgoCD now and its raw manifests are gone (the old dev README (`git show 6b9437c3:deploy/dev/README.md`)). Prod has
> not moved yet: until the owner runs the cutover in `docs/prod-cutover.md`,
> this directory, `scripts/render-deploy.sh` and the manual `deploy-prod` step
> remain the way prod is deployed. **`deploy-prod` now deploys a frozen build:**
> the digests record it reads (ConfigMap `huddle-go-image-digests` in
> `huddle-go-dev`) was last written by the old `deploy-dev` step, which no
> longer exists. Do not fire `deploy-prod` expecting the head of `main`; move
> prod through the cutover runbook instead.
>
> Where this page sends you to the dev README for a step, read the old one:
> `git show 6b9437c3:deploy/dev/README.md`.

The huddle-go API and UI in namespace `huddle-go-prod`, served at
`https://huddle.immutablesoftware.dev` (IMM-2226). Its manifests were a copy of
the dev ones, and `TestProdMirrorsDev` (`deploy_prod_test.go`) keeps prod's
charts rendering the same as dev's after the substitutions in the table
below, so a change made to one environment and not the other fails CI.
The old dev README (see above) says what each file does; this page covers what
differs and the one-time prod setup.

> **Never apply `agents-policy.yaml` or `files-broker-infra.yaml` unrendered.** `kubectl apply -f agents-policy.yaml` is accepted for most of its policies, with the literal text `${HUDDLE_REGISTRY}` as the allowed image registry, so every harness pod is then refused, and only `harness-netpols` fails loudly. Every command below therefore renders first; run them from this directory, with the `HUDDLE_*` variables of `docs/deploy-config.md` in the environment. The script writes nothing when a value is missing, so `kubectl` then applies nothing.

**Deploy-time values (IMM-2829).** The placeholders, the `huddle_go_*` secrets and the
hand-apply form (`sh scripts/render-deploy.sh deploy/prod/agents-policy.yaml | kubectl apply -f -`
wherever this README says `kubectl apply -f agents-policy.yaml`, and likewise
for `files-broker-infra.yaml`) are in `docs/deploy-config.md`. Prod and dev use the same
values. Examples below name `192.168.77.10:30500`, a documentation address.

Prod deploys only when a human fires it. `deploy-prod` in `.woodpecker.yml`
runs on Woodpecker's **manual** event for `main` and on nothing else (never a
push, never a pull request; `TestDeployProdStep` pins the filter). A manual
run builds nothing and runs no other step. It **deploys the latest build that
reached dev** (IMM-2827), whatever commit the run was started on: the commit
and the digests of `huddle-go-api`, `huddle-go-ui` and
`huddle-go-harness-claude` that the last `main` push recorded in ConfigMap
`huddle-go-image-digests` in `huddle-go-dev` (the old `deploy-dev` wrote it once the
images rolled out and answered the smoke checks; IMM-2444). Woodpecker starts
a manual run on the head of `main`, whose own build may still be running or
may have gone red; that does not matter, because prod gets the record, not
the head. `scripts/prod-select-build.sh` refuses only when there is no record,
or when the recorded commit is not an ancestor of the run's commit (a
corrupted or foreign record). The log's first `build:` lines name the
recorded commit and its subject (which carries the PR number), how many
commits it is behind the run's commit, and up to ten of the newer commits that
did not go out. It never moves prod backwards on its own: the step writes
annotation `huddle-go/commit` on Deployment `huddle-go-api` after each deploy
passes (the deployer's `get` and `patch` on that Deployment cover it), and a
record that is older than that commit is refused unless the manual-run
variable `DEPLOY_COMMIT` names it (the record moves backwards when an old
`main` push pipeline is re-run, or an older `deploy-dev` finishes late). Set
`DEPLOY_COMMIT=<full sha>` in the "Run pipeline" dialog to state up front what
must go out; the run refuses if the record is anything else. No annotation
yet (the first deploy) means no backwards check. The step then checks the
recorded commit out, so the
manifests, the prod config and `files-broker.digest` all come from the same
commit as the images (the manual clone keeps full history for this; see
`clone:` in `.woodpecker.yml`). Migrations come from the image: `serve`
applies them at startup. It checks the registry holds each digest at
`192.168.77.10:30500`. A tag is never used, only digests. The
record is only as trustworthy as the dev deployer token that writes it (see
the old dev README (`git show 6b9437c3:deploy/dev/README.md`), "Deploy by digest"),
so this is not a proof that prod runs what `main` built. The normal path can
deploy only the latest recorded commit; an older one goes back by hand (see
"Rolling back"). Then it renders those digests into copies of
`api.yaml`, `ui.yaml` and `ingress.yaml`, applies them to `huddle-go-prod`
with the token of `huddle-go-prod/huddle-go-prod-deployer` (from a Woodpecker
secret only the manual event receives), waits for both rollouts, and fails
unless the API's `/health` and the UI's `/` answer 200. The images exist only
after `build-api`, `build-ui` and `build-harness-claude` ran, and those wait
for `test` and `lint`, so a prod image has passed the checks.

## Differences from dev

| | dev | prod |
|---|---|---|
| App namespace | `huddle-go-dev` | `huddle-go-prod` |
| Agents namespace | `huddle-go-agents` | `huddle-go-prod-agents` |
| Deployer ServiceAccount | `huddle-go-dev/huddle-go-deployer`, used by its token (Woodpecker secret `huddle_go_deployer_token`, push event) | `huddle-go-prod/huddle-go-prod-deployer`, used by its token (`huddle_go_prod_deployer_token`, manual event) |
| Postgres and Redis passwords Secret | `dev-services` | `prod-services` |
| Hostname (Ingress, redirect URI) | `huddle-dev.immutablesoftware.dev` | `huddle.immutablesoftware.dev` |
| Admission policy names (cluster-scoped) | `huddle-go-api-*` | `huddle-go-prod-api-*` |
| `HUDDLE_LOG_LEVEL` | `debug` | `info` |
| Files broker PV and NFS folder | `huddle-go-agents-files-root`, `/data/k8s-nfs/huddle-go-agents` | `huddle-go-prod-agents-files-root`, `/data/k8s-nfs/huddle-go-prod-agents` |
| Egress discovery ClusterRole and binding (cluster-scoped) | `huddle-go-api-egress-discovery` | `huddle-go-prod-api-egress-discovery` |
| StorageClass read ClusterRole and binding (cluster-scoped) | `huddle-go-api-storageclass-read` | `huddle-go-prod-api-storageclass-read` |
| Files guard policy | `huddle-go-agents-files-guard` | `huddle-go-prod-agents-files-guard` |
| Trigger | push to `main` (`deploy-dev`) | manual event on `main` (`deploy-prod`) |

Everything else is dev's: resource requests and limits, replicas (1), the
5Gi Postgres claim on class `fast`, Redis without persistence, the agents
quota of 20 harness pods, the llama-swap endpoint, the global Admin subject.
The table is `prodFromDev`, `prodValueOverrides`, `prodFileValueOverrides` (since the files cutover, only an identity entry keeping the netpol policy's hard floor, which names both environments' namespaces, the same in prod) and `prodFileSubstitutions`
in `deploy_prod_test.go`; a new difference goes in both. Two files have no dev
counterpart (`prodOnly`): `deployer-guard-policy.yaml` ("The deployer's
reach", below); and two dev files have none in prod (`devOnly`):
`dev-deployer-guard-policy.yaml` and `image-digests.yaml`, the record prod reads.

The `-sealed.yaml` files are the exception to the mirror: prod's are sealed
for `huddle-go-prod` with values of their own, never copies of dev's.

| File | State |
|---|---|
| `prod-services-sealed.yaml` | Fresh Postgres and Redis passwords (hex), sealed 2026-11-15 offline against the controller's certificate. Not applied yet |
| `credentials-key-sealed.yaml` | A fresh 32-byte AES-256-GCM key, sealed the same way. Not applied yet. Losing it makes every stored prod credential unreadable |
| `ses-invitations-sealed.yaml` | SES credential for invitation emails (`huddle-go-ses-invitations`, keys `access-key-id`, `secret-access-key`; IMM-2690), read by `api.yaml` with `optional: true` |
| `google-oauth-sealed.yaml` | Client id and secret of the Google OAuth Web client `huddle-go prod` (GCP project `huddle-513211`), sealed 2026-11-15. Not applied yet |

## One-time setup

Run from this directory with an admin kubeconfig, in this order. CI never
applies steps 1 to 7; step 8's app manifests are applied by every manual
deploy after that.

1. **The deployer guard, then the namespace, deployer and the API's
   identity.** The guard first, so the deployer account never exists
   without it:

   ```sh
   kubectl apply -f deployer-guard-policy.yaml
   kubectl apply -f namespace.yaml -f rbac.yaml
   kubectl apply -f api-rbac.yaml
   kubectl apply -f api-pvc-policy.yaml
   ```

   `deployer-guard-policy.yaml` holds two policies:
   `huddle-go-prod-deployer-guard` refuses any pod running as
   `huddle-go-prod-deployer` in `woodpecker` or `huddle-go-prod`, and
   `woodpecker-huddle-deployer-guard` refuses any pod in `woodpecker`
   running as `huddle-deployer` ("The deployer's reach", below). `rbac.yaml` makes ServiceAccount
   `huddle-go-prod/huddle-go-prod-deployer` (not in `woodpecker`, unlike
   dev's) and its Role and RoleBinding in `huddle-go-prod`.
   `api-pvc-policy.yaml` is cluster-scoped
   (`huddle-go-prod-api-project-claims`) and matches only `huddle-go-prod`.

2. **The deployer token, into Woodpecker.** Make the token, then copy it
   into a repo secret that only the manual event receives:

   ```sh
   kubectl apply -f deployer-token.yaml
   kubectl get secret huddle-go-prod-deployer-token -n huddle-go-prod \
     -o jsonpath='{.type}{"\n"}'   # kubernetes.io/service-account-token
   ```

   In the Woodpecker UI: repository `andrewmyhre/huddle`, Settings,
   Secrets, Add secret. Name `huddle_go_prod_deployer_token`; value the
   token, from

   ```sh
   kubectl get secret huddle-go-prod-deployer-token -n huddle-go-prod \
     -o jsonpath='{.data.token}' | base64 -d | xclip -selection clipboard
   ```

   Without a desktop session (no `xclip`), write it to a private file,
   paste it from there, then delete the file:

   ```sh
   (umask 077; kubectl get secret huddle-go-prod-deployer-token -n huddle-go-prod \
     -o jsonpath='{.data.token}' | base64 -d > ~/huddle-go-prod-deployer.token)
   # open ~/huddle-go-prod-deployer.token in an editor and copy the one line
   shred -u ~/huddle-go-prod-deployer.token; test -f ~/huddle-go-prod-deployer.token || echo gone
   ```

   Either way, never `cat` it to a shared terminal. **Events:
   Manual only**, every other event unticked; no image filter. Save, then
   check the secret's row lists `manual` and nothing else. A pull request
   or push pipeline then gets an empty variable, and `deploy-prod` would
   stop with `PROD_DEPLOYER_TOKEN is empty`.

   To rotate: `kubectl delete -f deployer-token.yaml && kubectl apply -f
   deployer-token.yaml` (the old token stops working at once), then update
   the Woodpecker secret's value the same way.

3. **The sealed passwords and credentials key.** Already sealed; apply and
   check that the controller unsealed them (this lists the Secrets, it does
   not print them):

   ```sh
   kubectl apply -f prod-services-sealed.yaml -f credentials-key-sealed.yaml
   kubectl get secret prod-services huddle-go-credentials-key -n huddle-go-prod
   ```

   Then replace the "NOT yet applied" line in each file's header with the
   date the controller unsealed it, and commit.

4. **The Google OAuth secret.** The prod client exists and is sealed
   (2026-11-15): Web client `huddle-go prod` in GCP project
   `huddle-513211`, redirect URI
   `https://huddle.immutablesoftware.dev/auth/google/callback` (equal to
   `HUDDLE_GOOGLE_REDIRECT_URI` in `api.yaml`) and JS origin
   `https://huddle.immutablesoftware.dev`. Apply it and check it unsealed:

   ```sh
   kubectl apply -f google-oauth-sealed.yaml
   kubectl get secret huddle-go-google-oauth -n huddle-go-prod
   ```

   `api.yaml` reads both keys from this Secret, so the API pod cannot start
   until it exists, and a deploy before it fails its rollout.

   To rotate or recreate it, make a new secret on that client (or a new
   client with the same URIs) and reseal, without the values touching disk
   or shell history:

   ```sh
   read -r CLIENT_ID; read -rs CLIENT_SECRET
   kubectl create secret generic huddle-go-google-oauth -n huddle-go-prod \
     --from-literal=client-id="$CLIENT_ID" \
     --from-literal=client-secret="$CLIENT_SECRET" \
     --dry-run=client -o yaml \
   | kubeseal --controller-namespace kube-system \
       --controller-name sealed-secrets-controller -o yaml \
   > google-oauth-sealed.yaml
   unset CLIENT_ID CLIENT_SECRET
   ```

   then restore the header comment and commit. `TestProdSealedSecrets`
   checks it holds `client-id` and `client-secret` for `huddle-go-prod`.

5. **The agents namespace and its policies.**

   Rollout order (IMM-2655, owner; the reverse of IMM-2651): deploy the api first, then apply `agents-namespace.yaml`. The api carries the 2Gi driver default (back from 4Gi, since sub-agents now run in pods of their own); the LimitRange default only fills in a pod that omits its limits, so it follows. The 21-pod quota from IMM-2651 stays.

   ```sh
   kubectl apply -f agents-namespace.yaml
   kubectl apply -f agents-rbac.yaml
   sh ../../scripts/render-deploy.sh agents-policy.yaml | kubectl apply -f -
   kubectl get validatingadmissionpolicy -l app.kubernetes.io/part-of=huddle-go   # dev's three, prod's three, both claim policies, the deployer guard
   ```

6. **The data stores.**

   ```sh
   kubectl apply -f postgres.yaml -f redis.yaml
   kubectl -n huddle-go-prod rollout status deployment/postgres --timeout=180s
   kubectl -n huddle-go-prod rollout status deployment/redis --timeout=180s
   ```

7. **Check the deployer and its guard.** `can-i` asks RBAC only, and the
   `yes` answers are wider than they look: patching `huddle-go-api` can set
   any image and pod spec, so whoever holds the token can run code with
   every Secret in `huddle-go-prod` mounted, as `huddle-go-api`. That is why
   the token is guarded rather than the account name, and why the guard
   exists.

   ```sh
   AS=system:serviceaccount:huddle-go-prod:huddle-go-prod-deployer
   kubectl auth can-i patch deployment/huddle-go-api -n huddle-go-prod --as=$AS   # yes (reaches every prod Secret, see above)
   kubectl auth can-i patch deployment/huddle-go-ui -n huddle-go-prod --as=$AS    # yes
   kubectl auth can-i patch ingress/huddle-go -n huddle-go-prod --as=$AS          # yes
   kubectl auth can-i create deployments -n huddle-go-prod --as=$AS               # yes (create cannot be limited by name)
   kubectl auth can-i create ingresses -n huddle-go-prod --as=$AS                 # yes (any hostname ingress-nginx serves)
   kubectl auth can-i watch deployments -n huddle-go-prod --as=$AS                # yes
   kubectl auth can-i get secrets -n huddle-go-prod --as=$AS                      # no
   kubectl auth can-i patch deployment/postgres -n huddle-go-prod --as=$AS        # no
   kubectl auth can-i delete deployments -n huddle-go-prod --as=$AS               # no
   kubectl auth can-i patch deployment/huddle-go-api -n huddle-go-dev --as=$AS    # no
   kubectl auth can-i create pods -n woodpecker --as=$AS                          # no
   kubectl auth can-i create deployments -n woodpecker --as=$AS                   # no
   kubectl auth can-i list secrets -n woodpecker --as=$AS                         # no
   ```

   The last three show the deployer cannot get round the guard by making
   workloads in `woodpecker`: it has no rights outside `huddle-go-prod`
   (`TestDeployerRole/prod` pins the Role and binding to that namespace).
   Then check the guard refuses, with a server dry run that creates
   nothing. It has to be in `huddle-go-prod`, where the account exists: in
   `woodpecker` the pod is already refused because the account is not
   there, which would not show the guard working.

   ```sh
   kubectl run guard-check -n huddle-go-prod --image=alpine:3.22 --restart=Never \
     --overrides='{"spec":{"serviceAccountName":"huddle-go-prod-deployer"}}' --dry-run=server
   # Error ... huddle-go-prod-deployer-guard ... no pod may run as ServiceAccount huddle-go-prod-deployer
   kubectl run guard-check -n woodpecker --image=alpine:3.22 --restart=Never \
     --overrides='{"spec":{"serviceAccountName":"huddle-deployer"}}' --dry-run=server
   # Error ... woodpecker-huddle-deployer-guard ... no pod in woodpecker may run as ServiceAccount huddle-deployer
   ```

   `huddle-deployer` exists in `woodpecker`, so that second refusal comes
   from the guard and not from a missing account.

   The API identity checks in the old dev README (`git show 6b9437c3:deploy/dev/README.md`) (step 4 and "Harness
   pods") apply with `huddle-go-prod` and `huddle-go-prod-agents` in place
   of `huddle-go-dev` and `huddle-go-agents`.

8. **Fire the first deploy** from the Woodpecker UI: repository
   `andrewmyhre/huddle`, **Run pipeline** (the manual trigger), branch
   `main`, no variables, Run. Only `deploy-prod` runs. Before firing, check
   that the latest `main` push pipeline finished green, or `deploy-prod`
   stops at the record check (`the last main build recorded commit ..., this run is ...`) or the registry check (`returned 404, want 200`). Its log
   shows `auth: kubectl is system:serviceaccount:huddle-go-prod:huddle-go-prod-deployer`
   before anything is applied.

   Then verify on the LAN, straight to ingress-nginx:

   ```sh
   curl -sS -H 'Host: huddle.immutablesoftware.dev' http://192.168.77.10:30080/health
   # {"status":"ok"}
   curl -sS -o /dev/null -w '%{http_code} %{content_type}\n' \
     -H 'Host: huddle.immutablesoftware.dev' http://192.168.77.10:30080/
   # 200 text/html
   ```

   and through Cloudflare in a browser (Access is a Bypass-everyone policy, IMM-2936).
   `HUDDLE_ADMIN_SUB` is bound as the global Admin at startup, and that bind
   writes the `instance_bootstrap` row (`db/bootstrap.go`), so no first sign-in can
   become Admin here. `HUDDLE_SIGNUP` is not set, so sign-in is `invite-only`
   as before. If a crash ever leaves a bootstrap row with no Admin binding (the
   window between the claim and the binding), set `HUDDLE_ADMIN_SUB` and restart: the startup bind
   restores the Admin.

Every later deploy is step 8 alone. A change to any file other than
`api.yaml`, `ui.yaml` and `ingress.yaml` reaches prod only when an admin
applies it by hand. Re-apply `api.yaml` or `ui.yaml` by hand only through the
render in the old dev README (`git show 6b9437c3:deploy/dev/README.md`) step 3 (with `huddle-go-prod`), never plain,
or the placeholder digest takes prod down.

## Project secrets: the harness pod Secret rule (IMM-2461, owner step)

Project secrets (`docs/harness-runtime-kubernetes.md`, "Project secrets") reach a harness only through its launch's own Secret, `harness-<launch hash>`, which the API already creates per launch. `agents-policy.yaml` now also makes `huddle-go-prod-api-harness-pods` refuse any harness pod that could read another Secret in `huddle-go-prod-agents`, such as the files broker's `huddle-files-token` (ADR 0002 D5): the pod must be named `harness-` plus its `huddle-go/launch` label, every container's `envFrom` must be exactly that one Secret (no ConfigMap, no prefix), and no env var may use `valueFrom` (so no `secretKeyRef` or `configMapKeyRef`). `deploy_agents_cel_test.go` admits the driver's own pods and refuses each mutant.

The policy is cluster-scoped, so `deploy-prod` cannot apply it. **An admin applies it once**, from this directory; the API's pods already satisfy the new rules, so it can go before or after the API that ships project secrets:

```sh
sh ../../scripts/render-deploy.sh agents-policy.yaml | kubectl apply -f -
kubectl get validatingadmissionpolicy huddle-go-prod-api-harness-pods -o yaml | grep -c 'huddle-go/launch'   # 2 or more: the new rule is in
```

Until it is applied, project secrets still work and stay in each launch's own Secret; what is missing is only the backstop against a compromised API starting a pod that loads someone else's Secret. Nothing else changes: no RBAC (the API keeps `create` and `delete` on secrets only), no new Secret, and the tables come from the API's own migration (`db/migrations/000009_project_secrets.sql`) on its next start. Values are sealed with the existing credentials key (`credentials-key-sealed.yaml`).

## Egress discovery (IMM-2462, owner step)

Egress discovery (`docs/harness-runtime-kubernetes.md`, "Egress discovery") lets the API list the cluster's namespaces and Services for a project's Network tab. It is off until you turn it on, and it grants nothing: no harness reaches a discovered Service until that project's allow-list names it (IMM-2464). Two changes, both cluster-scoped, so `deploy-prod` cannot apply them. **An admin applies them once**, from this directory:

| File | What |
|---|---|
| `api-egress-discovery-rbac.yaml` (new) | ClusterRole and ClusterRoleBinding `huddle-go-prod-api-egress-discovery`: `list, watch` on namespaces, services, endpointslices and nodes for `huddle-go-prod/huddle-go-api`, and nothing else (no `get`, no pods, no secrets, no write verb) |
| `api-kubebindings-rbac.yaml` (new) | ClusterRole and ClusterRoleBinding `huddle-go-prod-api-kube-bindings` for `huddle-go-prod/huddle-go-api` (IMM-2963): `list` on rolebindings and clusterrolebindings and nothing else, so a launch can name the roles a project's ServiceAccount holds in session.md. An admin applies it (`kubectl apply -f api-kubebindings-rbac.yaml`); until then launches work and session.md says the roles could not be read |
| `agents-policy.yaml` (changed) | `huddle-go-prod-api-harness-netpols` admits one more egress shape: pods by label selector in one named namespace outside the hard floor (`variables.floorNamespaces` and `variables.floorPrefixes`), on one numeric TCP port. The API builds these rules from a project's egress allow-list (IMM-2464) |

```sh
kubectl apply -f api-egress-discovery-rbac.yaml
kubectl auth can-i watch endpointslices.discovery.k8s.io --as=system:serviceaccount:huddle-go-prod:huddle-go-api   # yes
kubectl auth can-i get services --as=system:serviceaccount:huddle-go-prod:huddle-go-api                         # no
sh ../../scripts/render-deploy.sh agents-policy.yaml | kubectl apply -f -
kubectl get validatingadmissionpolicy huddle-go-prod-api-harness-netpols -o jsonpath='{.status.typeChecking}'   # no expressionWarnings
```

Then turn discovery on: set `HUDDLE_RUNTIME_KUBERNETES_EGRESS_DISCOVERY` to `"true"` in `api.yaml` (a change that rolls out with the next deploy). In that order: with the setting on and no ClusterRole, the API still starts, its informers log the refusal and retry, and `GET /api/v1/projects/{projectID}/egress/discovered` answers 503. To hide a namespace or a Service from the picker, label it `huddle-go/hidden=true` (`kubectl label namespace <ns> huddle-go/hidden=true`); that is a convenience, not a boundary, since the hard floor (`kube-system`, `kube-public`, `kube-node-lease`, `ingress-nginx`, `registry`, `woodpecker`, `argocd`, `longhorn-system`, `crossplane-system`, `cilium-secrets`, `common-secrets`, `pai`, and every namespace starting `huddle` or `proj-`) is what admission enforces. To undo: delete the ClusterRole and binding, and set the variable back.

**Status (2026-11-19):** the setting is `"true"` in `api.yaml`, so discovery is on from the first prod deploy after that change. Apply the ClusterRole before or soon after that deploy; until it exists, the Network tab's discovered list answers 503.

## Claude subscriptions (IMM-2965, owner step)

A user's Claude subscription gets its own volume, `claude-auth-<subscription uuid>`, in `huddle-go-prod-agents` (IMM-2956; the login pod of IMM-2961 mounts it). Two cluster-scoped changes make that work, so `deploy-prod` cannot apply them. **An admin applies them once, before the API with IMM-2956 deploys.** Until then `POST /api/v1/me/subscriptions` fails at provisioning (500, and the row rolls back), and the startup check of the volume's storage class can only warn.

| File | What |
|---|---|
| `agents-policy.yaml` (changed) | `huddle-go-prod-api-agents-claims` also admits the API creating and deleting `claude-auth-<uuid>` claims: labelled `huddle-go/claude-subscription=<the same uuid>`, storage class `longhorn`, access mode ReadWriteMany only (IMM-2969: was local-path ReadWriteOnce, which pinned sessions to the login node;), at most 128Mi (the API asks for 64Mi). Every other claim is still refused, and an auth claim may not name a volume, selector or data source |
| `api-storageclass-rbac.yaml` (new) | ClusterRole and ClusterRoleBinding `huddle-go-prod-api-storageclass-read`: `get` on `storageclasses` for `huddle-go-prod/huddle-go-api`, and nothing else. The startup check reads the class and refuses one whose reclaim policy is not Delete, since a Retain class would leave the credential on disk after the subscription is deleted |

The class is pinned in the policy. The API's `HUDDLE_CLAUDE_AUTH_STORAGE_CLASS` defaults to `longhorn`; to use another class, change that setting AND the `'longhorn'` literal in the claims policy, then re-apply the policy, or the API's claims are refused. Pick a class whose reclaim policy is Delete.

```sh
sh scripts/render-deploy.sh deploy/prod/agents-policy.yaml | kubectl apply -f -   # from the repo root, with the HUDDLE_ variables set
kubectl apply -f api-storageclass-rbac.yaml
kubectl get validatingadmissionpolicy huddle-go-prod-api-agents-claims -o jsonpath='{.status.typeChecking}'   # no expressionWarnings
kubectl auth can-i get storageclasses.storage.k8s.io --as=system:serviceaccount:huddle-go-prod:huddle-go-api     # yes
kubectl auth can-i list storageclasses.storage.k8s.io --as=system:serviceaccount:huddle-go-prod:huddle-go-api    # no
kubectl get storageclass longhorn -o jsonpath='{.reclaimPolicy}'                                    # Delete
```

Rollout order (IMM-2969): merge, wait for the dev deploy, then apply the dev policy; for prod, apply the policy at the prod deploy. Adding a subscription fails for the minutes in between; existing subscriptions and sessions are unaffected. The role goes with the policy. To undo: delete the ClusterRole and binding and re-apply the previous `agents-policy.yaml`.

## Project volumes (IMM-3027, owner step)

A project may have extra named volumes, `project-<uuid>-vol-<name>` in `huddle-go-prod-agents` (IMM-3026; `<name>` is a DNS label of 1 to 14 characters), mounted by its session pods at `/mnt/<name>`. **An admin applies the changed manifests once, before any API that provisions volumes deploys to prod** (a merge reaches dev only). Until then volume provisioning is refused by admission; nothing else changes.

(IMM-3041) A session of a project with linked repositories gets its own repository workspace claim, `session-<session uuid>-repos` (ReadWriteOnce, at most 1Ti, labelled `huddle-go/session`, `huddle-go/project` and `huddle-go/volume-kind=repos`), mounted at `/repos`. **An admin must re-apply `agents-policy.yaml` before an API that makes these claims deploys**; until then the claim is refused, sessions launch without `/repos` and each linked repository is reported as failed. The claim is deleted with its session. There is no storage quota yet: count the claims with `kubectl get pvc -n huddle-go-prod-agents -l huddle-go/volume-kind=repos`.

| File | What |
|---|---|
| `agents-policy.yaml` (changed) | `huddle-go-prod-api-agents-claims` admits `project-<uuid>-vol-<name>` labelled `huddle-go/project=<that uuid>` and `huddle-go/volume-kind=extra`; on create it refuses a storage class outside `allowedVolumeClasses` (a list variable in the policy, `['longhorn']`) and, as for every claim, `volumeName`, `selector`, `dataSource` and `dataSourceRef`. `huddle-go-prod-api-harness-pods` lets a pod mount only `project-<its own huddle-go/project uuid>-vol-<name>` claims, never another project's |
| `api-pvc-policy.yaml` (changed) | The same name shape and class check for `huddle-go-prod-api-project-claims` |
| `agents-rbac.yaml` (changed) | `list` added to `persistentvolumeclaims` in the agents namespace, so project delete can list a project's claims by `huddle-go/project` and delete each |

The class list is a literal in the policy rather than a `ValidatingAdmissionPolicy` parameter: no policy here uses a param resource, a param would need its own object and a `paramRef` binding, and a literal is reviewed with the policy and cannot be edited by the API. **To allow another class** (for example `efs-sc`): add it to `allowedVolumeClasses` in both `agents-policy.yaml` and `api-pvc-policy.yaml`, add it to the API's `HUDDLE_VOLUMES_EXTRA_STORAGE_CLASSES`, then re-apply both policies. Pick a class whose reclaim policy is Delete, or deleting a project leaves its data behind. The policy deliberately refuses a volume claim with no storage class: an empty class would mean the cluster default, which is not admitted, so the API must always send an explicit allowed class. There is no size cap in policy; the per-class largest size is enforced by the API (IMM-3029).

The API reads classes with the existing get-only ClusterRole (`api-storageclass-rbac.yaml`, unchanged: `list` stays refused).

```sh
sh scripts/render-deploy.sh deploy/prod/agents-policy.yaml | kubectl apply -f -   # from the repo root, with the HUDDLE_ variables set
kubectl apply -f deploy/prod/api-pvc-policy.yaml -f deploy/prod/agents-rbac.yaml
kubectl get validatingadmissionpolicy huddle-go-prod-api-agents-claims huddle-go-prod-api-harness-pods huddle-go-prod-api-project-claims -o jsonpath='{.items[*].status.typeChecking}'   # no expressionWarnings
kubectl auth can-i list persistentvolumeclaims -n huddle-go-prod-agents --as=system:serviceaccount:huddle-go-prod:huddle-go-api   # yes
kubectl auth can-i list storageclasses.storage.k8s.io --as=system:serviceaccount:huddle-go-prod:huddle-go-api                      # no
```

To undo: re-apply the previous `agents-policy.yaml`, `api-pvc-policy.yaml` and `agents-rbac.yaml`.

## Internet egress (IMM-2486, owner step)

Same as dev (the old dev README (`git show 6b9437c3:deploy/dev/README.md`), "Internet egress on dev"), after dev has passed it: `agents-policy.yaml` now admits the IPv4 internet rule in `huddle-go-prod-api-harness-netpols`, so an admin re-applies it (`kubectl apply -f agents-policy.yaml`, then check `.status.typeChecking`) before any prod project's toggle is turned on. Until then a prod project with the toggle on cannot launch.

## Kubernetes API access (IMM-2763, owner steps)

Same as dev (the old dev README (`git show 6b9437c3:deploy/dev/README.md`), "Kubernetes API access on dev"), after dev has passed it: an admin applies `agents-rbac.yaml` and `agents-policy.yaml` (`kubectl apply -f ...`, then check `.status.typeChecking` on `huddle-go-prod-api-harness-pods`, `huddle-go-prod-api-harness-netpols`, the new `huddle-go-prod-api-agents-serviceaccounts` and the new `huddle-go-prod-api-agents-secrets`) **before the new API image deploys to prod**. For this release the pods policy admits two shapes (the old default-account pod and the new `proj-<uuid>` pod with its token volume), so applying it first never leaves a gap, and a later release tightens it to the new shape alone (the follow-up note in the dev section). The accounts live in `huddle-go-prod-agents` (subject `system:serviceaccount:huddle-go-prod-agents:proj-<project id>`). Prod's `api.yaml` carries the same `HUDDLE_RUNTIME_KUBERNETES_APISERVER_EGRESS` (`192.168.77.10/32:6443`); the per-launch `ipBlock` does not reach the API server under Cilium, so an admin also applies `agents-apiserver-cnp.yaml` (IMM-2912; a `CiliumNetworkPolicy` `harness-apiserver-egress` allowing harness pods the `kube-apiserver` entity on TCP 6443, no `policy-cidr-match-mode` change needed). Apply and verify it as step 3 of the dev section (`kubectl apply -f agents-apiserver-cnp.yaml`, then in a prod session `curl -sk -m 10 https://kubernetes.default.svc/api` must return 401 or 200, with the Hubble check against `huddle-go-prod-agents`); undo, and turn API server access off, with `kubectl delete ciliumnetworkpolicy harness-apiserver-egress -n huddle-go-prod-agents` (emptying `HUDDLE_RUNTIME_KUBERNETES_APISERVER_EGRESS` is no longer the off switch: it only drops the per-launch rule). Verifying the deployed env, removing RoleBindings when a project is deleted and the rollback (API first, then the policies; delete the accounts with `-l huddle-go/project`, never a broader selector) are steps 2, 7 and 8 of the dev section (with the `huddle-go-prod*` names). Every session carries a token that can reach the sealed-secrets controller's service proxy through the cluster's own binding; see the dev section's opening paragraph before applying.

## Files broker (huddle-go-prod-agents)

Same as dev (the old dev README (`git show 6b9437c3:deploy/dev/README.md`), "Files broker"), run after dev has passed steps 1 to 9. Differences: the namespaces, the PV name and NFS folder, the digest (committed, below) and the Woodpecker secret (manual events only). `deploy-prod` is the manual step, so a broker change reaches prod only when a human fires it.

The files broker (`cmd/huddle-files`, `docs/files-broker.md`) is one pod, `huddle-files`, in `huddle-go-prod-agents`. It mounts the folder `/data/k8s-nfs/huddle-go-prod-agents` on node-a as `/data`; the `nfs` StorageClass puts every project's files claim in that folder (`project-<id>-files`), so the broker sees all projects and confines each request to one. The API's client for it is `files/brokerclient` (IMM-2425), used once the API's `HUDDLE_FILES_BROKER_URL` and `HUDDLE_FILES_TOKEN` are set, which `api.yaml` now does (IMM-2450), the token optionally until step 5; the files claims stay `fast` and ReadWriteOnce until the prod cutover below (dev was cut over in IMM-2437).

| File | Applied by | What |
|---|---|---|
| `files-broker.yaml` | CI (`deploy-prod`, patch only, as its own identity) and an admin once (create) | The Deployment: 1 replica, Recreate, non-root 10001, read-only root, capabilities dropped, seccomp RuntimeDefault, no token, 50m/64Mi requests and 500m/256Mi limits, probes on `/healthz`, `HUDDLE_FILES_TOKEN` from Secret `huddle-files-token`, claim `huddle-files-root` at `/data`. The image is `huddle-go-files@sha256:<digest>`, never a tag: the file holds the placeholder `sha256:set-by-pipeline` |
| `files-broker-infra.yaml` | admin | The static NFS PV `huddle-go-prod-agents-files-root` (server 192.168.77.10, path above, ReadWriteMany, Retain, `nfsvers=4.2`, `claimRef` pinned) and its claim `huddle-files-root` (`volumeName` pinned), the ClusterIP Service `huddle-files` (80 to 8081) and the NetworkPolicy `huddle-files-broker` (ingress only from the API's pods in `huddle-go-prod` on TCP 8081, no egress) |
| `files-broker-rbac.yaml` | admin | ServiceAccount `huddle-files-deployer` in `huddle-go-prod-agents`, its service-account token Secret `huddle-files-deployer-token`, and a Role and RoleBinding there: `get` and `patch` on Deployment `huddle-files` and nothing else (no create, list, watch, pods or Secrets). The deployer in `rbac.yaml` has no right in this namespace |
| `agents-policy.yaml` (changed) | admin | The fourth policy, `huddle-go-prod-agents-files-guard`, below |
| `agents-namespace.yaml` (changed) | admin | The quota is 21 pods and 20 harness pods' requests plus the broker's, with no limits totals (IMM-2651). Rollout order (IMM-2655, the reverse of IMM-2651): deploy the api first, then apply it; the LimitRange default memory goes back to 2Gi with the driver's |
| `agents-namespace.yaml` (changed, IMM-3041) | admin | The quota also caps storage: `requests.storage: 3Ti` and `persistentvolumeclaims: 400` for every claim in `huddle-go-prod-agents` (the header carries the arithmetic). Check `kubectl get pvc -n huddle-go-prod-agents` before applying; a claim past the cap is refused, existing ones stay. |
| `files-token-agents-sealed.yaml`, `files-token-api-sealed.yaml` | admin, then committed | Secret `huddle-files-token` (key `token`) sealed for `huddle-go-prod-agents` and for `huddle-go-prod`, the same value in both. The API copy is for IMM-2425's client, which `api.yaml` reads as `HUDDLE_FILES_TOKEN` with `optional: true` (IMM-2450), so the API starts before the Secret exists |

**Why a separate identity and digests.** A broker grant to an account a pipeline step can name, or an image taken from a mutable tag, would let a pipeline change what the broker runs, and the admission guard checks the shape of the pod, not what an image contains. So:

- The broker is patched only through the token of `huddle-go-prod-agents/huddle-files-deployer`, an account in a namespace no step can name, held in the Woodpecker secret `huddle_go_prod_files_deployer_token` (see step 7). `huddle-go-prod-deployer` has no right in the agents namespace (`TestOldDeployerHasNoRightInTheAgentsNamespace`).
- The image is always a digest. Dev's `build-files` records the digest it pushed in the workspace for its own pipeline; a manual prod run has no such workspace, and nothing else records the digest outside the registry, so prod renders the digest committed in `deploy/prod/files-broker.digest` (a reviewed pin, changed by pull request) after checking the registry has that digest. No digest line means the broker is left alone. The guard accepts only a digest of the pinned repository and refuses a tag.

**The guard (IMM-2424).** The three older policies match only the API's ServiceAccount, and the broker's pod is made by the Deployment controller, so they never see it. `huddle-go-prod-agents-files-guard` matches everyone else creating a pod in `huddle-go-prod-agents` that reaches storage, meaning it has any volume that is not an `emptyDir`, `configMap`, `secret`, `projected` or `downwardAPI` volume (a claim of any name, an inline `nfs`, `hostPath`, `csi` or `iscsi`, a generic ephemeral volume, and any volume type not yet invented). Such a pod must be exactly the broker: its two labels, one container from `192.168.77.10:30500/huddle-go-files` by digest, only the claim `huddle-files-root` (plus emptyDirs), no command, args, `envFrom`, lifecycle hook or exec probe, only the broker's environment variables (the token only from Secret `huddle-files-token`, the root only `/data`; `HUDDLE_FILES_ADDR` is not allowed, so the port stays 8081), the harness pod's hardening and limits, the default ServiceAccount and no token. Pods with only the five free volume kinds are not checked. A patch can still change the digest (to another image in that repository), the limits, the log level and the three tuning variables (`TestFilesGuardAllowsOnlyBenignPatches` lists exactly what passes), which is why only the main-only token can patch. The policy matches pod creation only: `pods/ephemeralcontainers` is a separate resource it does not see, and adding one needs RBAC that only admins hold. The cost is that an admin cannot `kubectl run` a pod with a claim or host path in this namespace without first removing the binding.

**What `deploy-prod` does.** After the API and UI smoke checks, if the Woodpecker secret `huddle_go_prod_files_deployer_token` is in the run and is not the placeholder `unset` (the exact value after trimming whitespace: the owner created the secret with it so that Woodpecker, which resolves every `from_secret` when it compiles a pipeline, can compile the pipeline before step 7; an empty value is the no-secret skip), it builds a kubeconfig from it, checks `kubectl auth whoami` is `huddle-files-deployer`, and runs `get deployment huddle-files`. Only a NotFound (the Deployment does not exist yet) or a Forbidden (this account's RBAC is not installed yet) skips, with exit 0 and a line saying which; any other error fails the step. On `unset` it prints `files broker: huddle_go_prod_files_deployer_token is still the placeholder unset, so the broker deployer is not installed yet; skipping` and exits 0 before it builds a kubeconfig or calls `kubectl`. Otherwise it patches the Deployment with the digest and polls `get` for up to 120 seconds; a rollout that does not finish fails the step, as does a failed `apply`. Until IMM-2425 that was only a `WARNING`; IMM-2425 has since merged the API's client (the files routes and project delete call the broker once `api.yaml` configures it), the Deployment is Recreate (a stuck rollout leaves no broker running), and every not-set-up-yet state (no secret, `unset`, no Deployment, no RBAC) already skips, so a failure only fires once the operator has set the broker up and it is broken.

### Operator runbook (dev), then prod

Run from this directory with an admin kubeconfig. Do nothing here before dev works. While the Woodpecker secret holds the placeholder `unset`, or no digest is pinned, `deploy-prod` skips the broker.

1. Pin the digest dev runs: take it from the `Pushed ... huddle-go-files@sha256:<digest>` line of the `build-files` log of the `main` push pipeline you trust, put it as the one `sha256:<64 hex>` line of `deploy/prod/files-broker.digest` in a pull request, merge it, and `DIGEST=sha256:<64 hex>`. A tag lookup is not a source: tags are mutable.
2. On node-a create the folder the volume mounts (it does not exist until a project claim has been made in this namespace): `sudo install -d -m 0755 /data/k8s-nfs/huddle-go-prod-agents`. Also confirm the `nfs` export `/data/k8s-nfs` covers the nodes (`exportfs -v` on node-a).

   **Then set the group ACL (required, IMM-2561).** csi-driver-nfs makes every project folder `root:root 0755` (it chmods only when the StorageClass sets `mountPermissions` and never chowns), so without this the broker (uid and gid 10001) gets EACCES on every write, which shows as 403 `permission denied`. The ACL is host state outside the repo, so it is an owner step, run on node-a with sudo (dry run first, then `--yes`):

   ```sh
   sudo scripts/owner/huddle-files-host-setup.sh --acl-ns huddle-go-prod-agents
   sudo scripts/owner/huddle-files-host-setup.sh --acl-ns huddle-go-prod-agents --yes
   ```

   It sets `g:huddle-files:rwx` on the folder and as the default ACL, so folders the provisioner creates later inherit it, and the group's rwx also covers deleting a project's folder. Keep the folder itself at 0755 plus the ACL. Check both:

   ```sh
   getfacl /data/k8s-nfs/huddle-go-prod-agents | grep default:group:huddle-files   # default:group:huddle-files:rwx
   getfacl /data/k8s-nfs/huddle-go-prod-agents/project-<project-id>-files | grep group:huddle-files   # group:huddle-files:rwx, mask::rwx
   ```

   A project folder made before the ACL keeps its old entries (the default only applies to new ones): the same script's recursive step fixes it, or delete and recreate the claim.
3. Quota, the broker's identity and RBAC, and the policy, in this order (the policy before the Deployment):

   ```sh
   kubectl apply -f agents-namespace.yaml -f files-broker-rbac.yaml -f agents-policy.yaml
   kubectl get validatingadmissionpolicy huddle-go-prod-agents-files-guard
   kubectl -n huddle-go-prod-agents get secret huddle-files-deployer-token   # the controller fills in its token
   ```

4. The volume, claim, Service and NetworkPolicy:

   ```sh
   sh ../../scripts/render-deploy.sh files-broker-infra.yaml | kubectl apply -f -
   kubectl get pv huddle-go-prod-agents-files-root              # Bound
   kubectl -n huddle-go-prod-agents get pvc huddle-files-root   # Bound
   ```

5. Seal the broker's token, one value for both namespaces. The value only ever exists in the shell variable and the pipes; commit the two files with a header comment (date, that the controller unsealed them) and apply them:

   ```sh
   TOKEN=$(openssl rand -hex 32)
   for pair in agents:huddle-go-prod-agents api:huddle-go-prod; do
     kubectl create secret generic huddle-files-token -n "${pair#*:}" \
       --from-literal=token="$TOKEN" --dry-run=client -o yaml \
     | kubeseal --controller-namespace kube-system \
         --controller-name sealed-secrets-controller -o yaml \
     > "files-token-${pair%%:*}-sealed.yaml"
   done
   unset TOKEN
   kubectl apply -f files-token-agents-sealed.yaml -f files-token-api-sealed.yaml
   kubectl -n huddle-go-prod-agents get secret huddle-files-token   # the controller unsealed it
   ```

   **The API wiring (IMM-2450).** `api.yaml` already sets `HUDDLE_FILES_BROKER_URL` (`http://huddle-files.huddle-go-prod-agents.svc.cluster.local`, the Service's port 80 to the broker's 8081) and reads `HUDDLE_FILES_TOKEN` from this Secret's `token` key in `huddle-go-prod` with `optional: true`. Until the Secret exists the API starts anyway, logs a warning, leaves the broker disabled, and every files route and `project_path` attachment answers 503. Environment variables from a Secret are read when a pod starts, so after the apply above the running API pod does not see it. Restart it: an admin runs `kubectl -n huddle-go-prod rollout restart deployment/huddle-go-api && kubectl -n huddle-go-prod rollout status deployment/huddle-go-api --timeout=120s`, or it happens on the next manual prod pipeline (`deploy-prod` applies a new image tag, which rolls the pods). (A restart drops open sessions' connections; warm harness pods are not affected.) Check the log line `project files broker is enabled` (and no `files broker stays disabled` warning), then open a project's Files tab.

6. Create the Deployment, rendered with the digest from step 1, and wait:

   ```sh
   sh ../../scripts/render-deploy.sh files-broker.yaml | sed "s#sha256:set-by-pipeline#$DIGEST#" | kubectl apply -f -
   kubectl -n huddle-go-prod-agents rollout status deployment/huddle-files --timeout=120s
   kubectl -n huddle-go-prod-agents get deployment huddle-files -o jsonpath='{.spec.template.spec.containers[0].image}'   # ...@sha256:...
   ```

7. Put the broker deployer's token into the Woodpecker secret `huddle_go_prod_files_deployer_token`, which already exists with the placeholder value `unset` (created by the owner on 2026-11-19, with its event set and no image filter). PATCH replaces only the value, so the event stays as created. The token goes from the cluster to Woodpecker through pipes only: it is never an argument, a variable or in shell history. `$WP_TOKEN` is your own Woodpecker API token (already in your environment, not typed here); repo 9 is `andrewmyhre/huddle`:

   ```sh
   kubectl -n huddle-go-prod-agents get secret huddle-files-deployer-token -o jsonpath='{.data.token}' \
   | base64 -d \
   | jq -Rs '{value: .}' \
   | curl -sS -X PATCH -H "Authorization: Bearer $WP_TOKEN" -H 'Content-Type: application/json' \
       -d @- http://192.168.77.10:30491/api/repos/9/secrets/huddle_go_prod_files_deployer_token
   ```

   The secret is limited to the `manual` event (a human fires the prod pipeline). It has no image filter: Woodpecker applies image filters only to plugin steps, and `deploy-prod` is a `commands` step, so a filter makes the pipeline fail to compile (`secret ... is only allowed to be used by plugins`). To rotate it later, run the same command again. To turn the broker step off again, PATCH the value back to `unset`. In the Woodpecker UI: Repository, Secrets, edit `huddle_go_prod_files_deployer_token` (event Manual only, no image; leave the event as it is) and paste the value from `kubectl ... | base64 -d` over `unset`. A manual event is only fired by a human, so unlike the dev secret this one cannot be read by a pipeline someone pushed.
8. Check the broker deployer's reach, and that the old deployer has none here:

   ```sh
   BD=system:serviceaccount:huddle-go-prod-agents:huddle-files-deployer
   kubectl auth can-i get deployment/huddle-files -n huddle-go-prod-agents --as=$BD      # yes
   kubectl auth can-i patch deployment/huddle-files -n huddle-go-prod-agents --as=$BD    # yes
   kubectl auth can-i create deployments -n huddle-go-prod-agents --as=$BD               # no
   kubectl auth can-i patch deployment/other -n huddle-go-prod-agents --as=$BD           # no
   kubectl auth can-i get pods -n huddle-go-prod-agents --as=$BD                         # no
   kubectl auth can-i get secrets -n huddle-go-prod-agents --as=$BD                      # no
   OLD=system:serviceaccount:huddle-go-prod:huddle-go-prod-deployer
   kubectl auth can-i get deployment/huddle-files -n huddle-go-prod-agents --as=$OLD     # no
   kubectl auth can-i patch deployment/huddle-files -n huddle-go-prod-agents --as=$OLD   # no
   ```

   Then the next manual `deploy-prod` runs the broker part: its log must show `files broker: huddle-files rolled out`.
9. Check the broker's isolation. A throwaway pod wearing the API's label (so the NetworkPolicy admits it); `/healthz` needs no token:

   ```sh
   kubectl -n huddle-go-prod run files-probe --rm -i --restart=Never \
     --labels=app.kubernetes.io/name=huddle-go-api --image=curlimages/curl -- \
     curl -s --max-time 5 http://huddle-files.huddle-go-prod-agents.svc.cluster.local/healthz   # ok
   ```

   A request to the same URL from any other pod (a harness pod, a pod in another namespace) must time out.
10. **Verify the file owner, after the cutover below.** Resolved 2026-11-21 (IMM-2561), observed on the prod host: the `nfs` class makes each project folder `root:root 0755`, and with the step 2 ACL in place a new folder (for example `project-37a2fa50...-files`) inherits `group:huddle-files:rwx` with `mask::rwx`, and a 580-file import then wrote through the broker without error. Dev has the same setup; run the check below once on it. Until the files claims move to `nfs` the harness writes to its own volume, not to this export, so this check has to wait for the cutover's first dev launch. The broker and the harness pods both run as uid and gid 10001 (`docs/files-broker.md`, "Durability, ownership and modes"), so on paper each owns what the other creates; the folder csi-driver-nfs creates is `root:root 0755` and only the ACL lets 10001 in. A write that answers 403 now leaves a broker log line, `files write refused: the project folder is not writable by the broker ...`, with `folder_uid`, `folder_gid`, `folder_mode` and `broker_uid`: it means the namespace folder is missing its default ACL. On the first dev run of an agent that writes a file, list it through the broker. The token never appears in the command: the pod reads it from the API namespace's copy of the Secret as an environment variable (substitute a real project id):

    ```sh
    kubectl -n huddle-go-prod run files-probe --rm -i --restart=Never \
      --labels=app.kubernetes.io/name=huddle-go-api --image=curlimages/curl \
      --overrides='{"spec":{"containers":[{"name":"files-probe","image":"curlimages/curl",
        "command":["sh","-c","curl -s --max-time 5 -H \"Authorization: Bearer $TOKEN\" \"http://huddle-files.huddle-go-prod-agents.svc.cluster.local/v1/projects/<project-id>/list?path=\""],
        "env":[{"name":"TOKEN","valueFrom":{"secretKeyRef":{"name":"huddle-files-token","key":"token"}}}]}]}}'
    ```

    The harness's file must be listed, and its `/content` must download. If the list is empty or 404, compare `ls -ln /data/k8s-nfs/huddle-go-prod-agents/project-<project-id>-files` on node-a with uid 10001 and report it on IMM-2423; do not widen modes by hand.

### The cutover (IMM-2437)

Prod's files claims moved to `nfs` and `ReadWriteMany` in the prod cutover PR, after its broker was Ready (2026-11-19). A project whose existing `fast` files claim mismatches fails to launch until that claim is deleted, so right after the manual prod deploy that carries the cutover, delete each old claim (safe: huddle-go data is disposable): `kubectl -n huddle-go-prod-agents delete pvc project-<id>-files`, or the owner's `delete-old-files-claims` script. Then run step 10 here on the first prod launch that writes a file.

## Cloudflare (done)

Already in place, applied 2026-11-15 with the owner's approval; nothing to do
for setup. For a rebuild, it is:

- **Tunnel rule:** `huddle.immutablesoftware.dev` to `http://127.0.0.1:30080`
  (the ingress-nginx NodePort, as for dev), on the remotely managed tunnel
  `6c51f837-c566-45d2-b0ab-669f416ffbc4`, placed before the catch-all rule.
  The tunnel had 48 rules after it was added.
- **DNS:** a proxied CNAME `huddle.immutablesoftware.dev` to
  `6c51f837-c566-45d2-b0ab-669f416ffbc4.cfargotunnel.com` in zone
  `immutablesoftware.dev`.
- **Access:** application "Huddle Go Prod"
  (`f04a326f-c746-48c1-a833-5fb62395ad33`), a copy of "Huddle Go Dev":
  self-hosted, 24h session. Its one policy is now Bypass for everyone
  (IMM-2936): Huddle's own Google sign-in is the only gate, and a Cloudflare
  rate limit covers `/auth/*` (20 requests per 10s per IP).

To recreate all three, use the same helper dev used, never a hand-rolled
tunnel configuration `PUT` (it replaces every route):

```sh
python3 ~/.claude-test/skills/cloudflare-zero-trust/scripts/cf_ops.py \
  add-service "Huddle Go Prod" huddle
```

Until the first deploy, the hostname answers 404 from ingress-nginx, because
no Ingress claims the host yet (Access no longer answers 403 first, IMM-2936).

## Rolling back

The quick path, as an admin, back to the previous ReplicaSet of each app:

```sh
kubectl -n huddle-go-prod rollout undo deployment/huddle-go-api
kubectl -n huddle-go-prod rollout undo deployment/huddle-go-ui
kubectl -n huddle-go-prod rollout status deployment/huddle-go-api --timeout=180s
curl -sS -H 'Host: huddle.immutablesoftware.dev' http://192.168.77.10:30080/health
```

Two things to know:

- **It does not stick.** The next manual deploy deploys the latest build that
  reached dev again. For a lasting rollback, revert the change on `main`, wait
  for its push pipeline to finish deploying to dev, and fire a manual deploy.
- **Migrations only go forward.** `serve` applies the goose migrations at
  startup, so code rolled back past a migration runs against the newer
  schema. Check `db/migrations` between the two commits before undoing a
  deploy that added one.

To put a specific earlier commit back through the pipeline (IMM-2827):
`deploy-prod` refuses a record older than the `huddle-go/commit` annotation on
Deployment `huddle-go-api` (what prod runs; the step writes it after each
deploy passes), unless the manual-run variable `DEPLOY_COMMIT` names that
record. So re-run the earlier commit's `main` push pipeline in the Woodpecker
UI and let its `deploy-dev` finish (this puts dev on that commit too and
records it), then fire `deploy-prod` with `DEPLOY_COMMIT=<its full sha>`. The
log says `rolling prod back N commit(s), from X to Y`. A `DEPLOY_COMMIT` that is
not the record is refused, so the run cannot ship something else.

By hand instead, take the commit's digests from its main push pipeline in the
Woodpecker UI: the `Pushed ... @sha256:<digest>` lines in the logs of
`build-api`, `build-ui` and `build-harness-claude`. Those logs are the record
of what that build pushed; do not take them from a tag. Check the digests are
still in the registry first, as `deploy-prod` does, then render that commit's
own manifests (`git show <sha>:deploy/prod/api.yaml`, not the working tree's)
and apply them, from the repository root:

```sh
SHA=<full sha>; API=sha256:<64 hex>; UI=sha256:<64 hex>; HARNESS=sha256:<64 hex>
for P in huddle-go-api@$API huddle-go-ui@$UI huddle-go-harness-claude@$HARNESS; do
  curl -sS -o /dev/null -I -w "$P %{http_code}\n" \
    -H 'Accept: application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.docker.distribution.manifest.v2+json' \
    "http://192.168.77.10:30500/v2/${P%@*}/manifests/${P#*@}"
done   # all three must say 200; stop otherwise
OUT=$(mktemp -d)
# scripts/render-deploy.sh from the current checkout (the commit $SHA may predate it)
git show "$SHA:deploy/prod/api.yaml" > "$OUT/api.in"; git show "$SHA:deploy/prod/ui.yaml" > "$OUT/ui.in"
sh scripts/render-deploy.sh "$OUT/api.in" | sed -e "s#huddle-go-api@sha256:set-by-pipeline#huddle-go-api@$API#" \
    -e "s#huddle-go-harness-claude@sha256:set-by-pipeline#huddle-go-harness-claude@$HARNESS#" > "$OUT/api.yaml"
sh scripts/render-deploy.sh "$OUT/ui.in" | sed "s#huddle-go-ui@sha256:set-by-pipeline#huddle-go-ui@$UI#" > "$OUT/ui.yaml"
git show "$SHA:deploy/prod/ingress.yaml" > "$OUT/ingress.yaml"
kubectl -n huddle-go-prod apply -f "$OUT/api.yaml" -f "$OUT/ui.yaml" -f "$OUT/ingress.yaml"
kubectl -n huddle-go-prod rollout status deployment/huddle-go-api --timeout=180s
kubectl -n huddle-go-prod rollout status deployment/huddle-go-ui --timeout=180s
kubectl -n huddle-go-prod annotate deployment huddle-go-api --overwrite "huddle-go/commit=$SHA"
```

The last line keeps the backwards check honest: without it the annotation
still names the newer commit. The next manual deploy deploys the latest build
that reached dev again, and refuses it if that is older than `$SHA`, unless
`DEPLOY_COMMIT` names it.

## The upload Ingress (IMM-2427)

`ingress-upload.yaml` is a second Ingress, `huddle-go-files-upload`, for two
paths: `/api/v1/projects/[^/]+/files/content` (the file upload routes) and
`/api/v1/projects/[^/]+/files/zip` (the zip download and its preflight, IMM-2428,
for the 450s read timeout alone; nginx's read timeout is the gap between two
reads from the API, so a flowing zip is not cut at 60s, but the walk before
the first byte can be). It
carries the limits a 25 MiB upload needs and the main Ingress must not have:
`proxy-body-size: 26m` (the ingress-nginx default is 1m), `proxy-request-buffering:
"off"` (the default buffers the whole body on the ingress before the API sees
a byte) and `proxy-read-timeout` / `proxy-send-timeout: 450` (the default is
60s; the files broker allows an upload 430s).

**Create it once, as an admin.** The deployer role can only `get` and `patch`
this object (`create` cannot be limited by name, and the role must not be able
to create Ingresses it was not given). Until it exists the deploy step skips
it with a message ("upload ingress: huddle-go-files-upload does not exist yet,
skipped") and passes; once it exists every deploy patches it from this file.
Any other error from the `get` (forbidden, API unreachable) fails the step.

```sh
kubectl --kubeconfig <admin kubeconfig> -n huddle-go-prod apply -f deploy/prod/ingress-upload.yaml
kubectl --kubeconfig <admin kubeconfig> -n huddle-go-prod get ingress huddle-go-files-upload
```

The deployer's RBAC (`rbac.yaml`) must be applied first so that the deployer
may patch it: `kubectl auth can-i patch ingress/huddle-go-files-upload -n huddle-go-prod --as=system:serviceaccount:huddle-go-prod:huddle-go-prod-deployer`
should say yes.

**`use-regex` is per host, not per Ingress.** ingress-nginx applies the
annotation to every path of the host across all Ingresses, so the main
Ingress `huddle-go` (`/api`, `/auth` Prefix, `/health` Exact, `/` Prefix) is
also matched as regular expressions once this one exists. None of those four
paths holds a regex metacharacter (`TestUploadIngress` pins that), so they
keep matching what they matched, with two differences to know about: a Prefix
path becomes a plain regex prefix, so `/api` also matches `/apiary` (segment
boundaries are no longer respected), and matching is case-insensitive, so
`/API/v1/me` reaches the API. Neither is reachable harm here (the UI has no
`/api*` routes and the API's own router is case-sensitive, so it 404s). This
is taken from the ingress-nginx documentation and not checked against the
running controller: after the first apply, check `/`, `/health` and
`/api/v1/me` still answer as before.

## The deployer's reach

The prod deployer must not be an account a pipeline step can name.

So prod differs from dev in three ways:

- **The account is out of reach.** `huddle-go-prod-deployer` lives in
  `huddle-go-prod`, and a step can only name an account in its own
  namespace. Its token Secret is there too, because in `woodpecker` the
  ClusterRole `woodpecker-manager` is bound for five agent accounts
  (ai-services, donk, huddle, legal-api, scribi) and lets them get, list and
  watch Secrets. That keeps it from those five.
- **The step uses a token.** `deploy-prod` names no ServiceAccount; it reads
  the token from repo secret `huddle_go_prod_deployer_token`, limited to the
  manual event, into a `0600` file a throwaway kubeconfig points at, with
  `set +x`, and checks `kubectl auth whoami` before acting.
- **No pod may run as it.** `deployer-guard-policy.yaml` refuses any pod
  whose `serviceAccountName` (or the deprecated `serviceAccount`) is the
  deployer, in `woodpecker` and `huddle-go-prod`, whoever creates it. It
  matches Pods only: every workload runs through Pods, each Pod is admitted
  on its own, and a pod's account cannot change after creation, so a
  Deployment or Job naming the account is created but none of its pods is.

Operational risk notes for this deployment are kept in the maintainers' private notes, not in this repository.

## Open decisions

None blocks the first deploy; each is dev's choice carried over.

- **Storage.** Postgres is on class `fast` (local-path, reclaim `Delete`,
  pinned to one node). Class `replicated` (Longhorn, `Retain`) would survive
  a node loss and a deleted claim.
- **Backups.** There is no Postgres backup.
- **Redis** has no persistence, so a Redis restart signs everyone out.
- Cloudflare's bot check may still challenge non-browser clients that use
  project tokens (`Authorization: Bearer hgo_...`); Access itself no longer
  does (IMM-2936).

### Provider egress admission tightened (IMM-2487, owner step)

`agents-policy.yaml` (changed): the provider-egress branch of `huddle-go-prod-api-harness-netpols` now refuses CGNAT (`100.64.0.0/10`), benchmarking (`198.18.0.0/15`), `192.0.0.0/24`, multicast and reserved blocks, and any IPv6 block outside `2000::/3` (so every spelling of an IPv4-mapped address). Not applied by the merge. Apply it, then check the type check is clean:

```sh
sh ../../scripts/render-deploy.sh agents-policy.yaml | kubectl apply -f -
kubectl get validatingadmissionpolicy huddle-go-prod-api-harness-netpols -o jsonpath='{.status.typeChecking}'   # no expressionWarnings
```

To undo: re-apply the previous `agents-policy.yaml`.

### Updating a session NetworkPolicy (prod, IMM-2770, owner step)

A live network-rule change (IMM-2767) reads a session's NetworkPolicy and replaces it, so the API needs `get` and `update` on networkpolicies and admission must judge the update. Two files change, both applied by an admin, **in this order**: with the RBAC first, an UPDATE would be unchecked.

| File | What |
|---|---|
| `agents-policy.yaml` (changed) | `huddle-go-prod-api-harness-netpols` also matches UPDATE and judges the new object exactly as a create; an update must also start from a harness-labelled policy |
| `agents-rbac.yaml` (changed) | `get` and `update` added on networkpolicies in `huddle-go-prod-agents` |

```sh
sh ../../scripts/render-deploy.sh agents-policy.yaml | kubectl apply -f -
kubectl get validatingadmissionpolicy huddle-go-prod-api-harness-netpols -o jsonpath='{.status.typeChecking}'   # no expressionWarnings
kubectl apply -f agents-rbac.yaml
kubectl auth can-i get networkpolicies -n huddle-go-prod-agents --as=system:serviceaccount:huddle-go-prod:huddle-go-api      # yes
kubectl auth can-i update networkpolicies -n huddle-go-prod-agents --as=system:serviceaccount:huddle-go-prod:huddle-go-api   # yes
```

The API asks RBAC for `get` and `update` on networkpolicies **once, at startup** (`Driver.CheckPolicyAccess`, IMM-2771), so applying the Role changes nothing until the API restarts. After `kubectl apply -f agents-rbac.yaml`, restart the API (or wait for the next deploy) and look for the log line `live egress changes are on`; `live egress changes are off: ...` names the verb that is still denied. A revocation later fails safe: the running API keeps trying, an update that is refused leaves the session's old policy (a narrowing that cannot be applied stops that session), and the next start finds the verb denied and turns live updates off, with the old restart-to-apply behaviour.

To undo: re-apply the previous `agents-rbac.yaml` first, then the previous `agents-policy.yaml`.

## Custom CIDR egress (IMM-2762, owner step)

Same as dev (the old dev README (`git show 6b9437c3:deploy/dev/README.md`), "Custom CIDR egress on dev"), after dev has passed it: `agents-policy.yaml` now admits the custom CIDR rule in `huddle-go-prod-api-harness-netpols`, so an admin re-applies it (`kubectl apply -f agents-policy.yaml`, then check `.status.typeChecking`) before any prod project adds a custom rule. Until then a prod project with a custom rule cannot launch. The API's `HUDDLE_RUNTIME_KUBERNETES_EGRESS_FLOOR_CIDRS` ships in `api.yaml`.

## Floor grants (IMM-2914, owner step)

Same as dev (the old dev README (`git show 6b9437c3:deploy/dev/README.md`), "Floor grants on dev"), after dev has passed it: `agents-policy.yaml` now admits a namespace-only or Service peer in any namespace outside the core (`huddle-go*`, `proj-*`, `ingress-nginx`, `cilium-secrets`, `common-secrets`) in `huddle-go-prod-api-harness-netpols`, so an admin re-applies it (`kubectl apply -f agents-policy.yaml`, then check `.status.typeChecking` and that `variables.corePrefixes` reads `['huddle-go', 'proj-']`) before any project is granted a floor namespace. Until then a launch of a project holding a grant fails (admission refuses the NetworkPolicy); every other project is unaffected. Only the global Admin grants, on `/api/v1/admin/projects/<project id>/egress-grants`; prod's Admin should grant a floor namespace only to a project it trusts with everything in that namespace, and prod's whole-cluster entry still leaves the whole floor out.

## Whole network egress (IMM-3114, owner step)

Same as dev (the old dev README (`git show 6b9437c3:deploy/dev/README.md`), "Whole network egress on dev"), alongside the prod deploy that ships it: `sh scripts/owner/apply-agents-policy.sh prod` right after the deploy. Until then a prod launch of a project holding the `cluster` row is refused; every other project is unaffected. Run the same SQL against the prod database first to see which projects widen.

## Invitation email: the SES Secret (IMM-2690, owner action)

`api.yaml` sets `HUDDLE_PUBLIC_URL` and `HUDDLE_SES_REGION` (`us-east-1`: change it if the SES account is elsewhere) and reads the credential from Secret `huddle-go-ses-invitations` in `huddle-go-prod`, keys `access-key-id` and `secret-access-key`, with `optional: true`. Until the Secret exists the API starts and invitations show "Email not configured". It is `ses-invitations-sealed.yaml` in this folder (IAM user `email-sender`, group `emailer`, `ses:SendEmail`; applied 2026-12-02, IMM-2690). To rotate, reseal both keys the same way and apply, then restart the API (`kubectl -n huddle-go-prod rollout restart deployment/huddle-go-api`), since environment variables are read at start. Check the log line `invitation emails are on`. See `docs/organizations.md`, "Invitation email".
