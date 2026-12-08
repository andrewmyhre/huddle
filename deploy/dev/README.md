# Dev environment

The huddle-go API and UI in namespace `huddle-go-dev`, served at
`https://huddle-dev.immutablesoftware.dev`. After setup, every push to `main`
builds `192.168.77.10:30500/huddle-go-api` (`build-api`),
`huddle-go-ui` (`build-ui`) and `huddle-go-harness-claude`
(`build-harness-claude`), each of which measures the digest buildkit pushed,
then `deploy-dev` in `.woodpecker.yml` renders those **digests** (never the
tags) into copies of `api.yaml`, `ui.yaml` and `ingress.yaml` and applies them,
so env, spec and routing changes in those three files reach dev on merge. It
fails unless both rollouts finish, the API's `/health` answers 200 and the
UI's `/` answers 200, and then records the commit and the three digests in
ConfigMap `huddle-go-image-digests`, which `deploy-prod` reads ("Deploy by
digest", below). It authenticates with the token of
`huddle-go-dev/huddle-go-deployer`, held in the Woodpecker secret
`huddle_go_deployer_token` (push event only), and names no ServiceAccount.

> **Never apply `agents-policy.yaml` or `files-broker-infra.yaml` unrendered.** `kubectl apply -f agents-policy.yaml` is accepted for most of its policies, with the literal text `${HUDDLE_REGISTRY}` as the allowed image registry, so every harness pod is then refused, and only `harness-netpols` fails loudly. Every command below therefore renders first; run them from this directory, with the `HUDDLE_*` variables of `docs/deploy-config.md` in the environment. The script writes nothing when a value is missing, so `kubectl` then applies nothing.

**Deploy-time values (IMM-2829).** `api.yaml`, `ui.yaml`, `files-broker.yaml`,
`agents-policy.yaml` and `files-broker-infra.yaml` carry `${HUDDLE_...}`
placeholders for the registry, node and provider addresses, admin subject,
attachment origin and project namespaces, and the pipeline fills them from the
`huddle_go_*` Woodpecker secrets (`docs/deploy-config.md`). A hand apply of one
of those files renders it first with the same script, with the variables in the
environment: `sh scripts/render-deploy.sh deploy/dev/agents-policy.yaml | kubectl apply -f -`
wherever this README says `kubectl apply -f agents-policy.yaml` (and likewise
for `files-broker-infra.yaml`). Examples below name `192.168.77.10:30500`, a
documentation address, in the registry's place.

CI applies those three files, plus the files broker's Deployment in the agents namespace (`files-broker.yaml`, patch only, skipped until it is set up; see "Files broker"). `namespace.yaml`, `rbac.yaml`,
`api-rbac.yaml`, `api-pvc-policy.yaml`, `api-egress-discovery-rbac.yaml`, `api-storageclass-rbac.yaml`, the `agents-*.yaml` files, `postgres.yaml`, `redis.yaml` and the sealed secrets are one-time admin
applies (below), and a change to any of them reaches the cluster only when an
admin applies it by hand.

| File | What |
|---|---|
| `namespace.yaml` | Namespace `huddle-go-dev` |
| `rbac.yaml` | ServiceAccount `huddle-go-dev/huddle-go-deployer` (in the app namespace, where no step can name it; IMM-2444), and a Role plus RoleBinding in `huddle-go-dev` that let it read and create Deployments, Services and Ingresses, patch only `huddle-go-api`, `huddle-go-ui` and Ingresses `huddle-go` and `huddle-go-files-upload`, and read ReplicaSets and Pods |
| `deployer-token.yaml` | The service-account token Secret for the deployer, which an admin copies into the Woodpecker secret `huddle_go_deployer_token` ("Deploy by digest") |
| `dev-deployer-guard-policy.yaml` | A ValidatingAdmissionPolicy and binding (Deny), cluster-scoped: no pod in `woodpecker` or `huddle-go-dev` may run as `huddle-go-deployer`, so the old account stays unusable even if it is never deleted |
| `image-digests.yaml` | The empty ConfigMap `huddle-go-image-digests` that `deploy-dev` fills and `deploy-prod` reads, a Role letting the dev deployer `get` and `patch` only it, and a Role letting the prod deployer `get` only it |
| `api-rbac.yaml` | ServiceAccount `huddle-go-api` (the API's own identity, named in `api.yaml`), and a Role plus RoleBinding in `huddle-go-dev` allowing create, get, list and delete on PersistentVolumeClaims and nothing else, for each project's volumes |
| `api-pvc-policy.yaml` | A ValidatingAdmissionPolicy and its binding (Deny) that let `huddle-go-api` create or delete a claim only if it is a project claim: named `project-<uuid>-files`, `project-<uuid>-sessions` or `project-<uuid>-vol-<name>` (IMM-3027) and labelled `huddle-go/project=<uuid>`. Cluster-scoped; it matches only `huddle-go-dev` |
| `agents-namespace.yaml` | Namespace `huddle-go-agents` (Pod Security `restricted` enforced), where every harness pod and every project's claims live; a default-deny NetworkPolicy; a ResourceQuota (21 pods, and exactly 20 times the driver's per-pod cpu and memory requests plus the broker's, with no limits totals, IMM-2651) and a LimitRange holding each container to the driver's limits (default memory 2Gi); the same quota caps storage at `requests.storage` 3Ti and 400 claims (IMM-3041; counted by class, so it covers every claim in the namespace, and an admin checks `kubectl get pvc -n huddle-go-agents` before applying; re-apply `agents-namespace.yaml` to change it) (`docs/harness-runtime-kubernetes.md`) |
| `agents-rbac.yaml` | A Role plus RoleBinding in `huddle-go-agents` for `huddle-go-api`: pods create, get, list, delete; secrets create, delete; networkpolicies create, get, update, delete; claims create, get, list, delete; serviceaccounts create, delete (a project's Kubernetes API access, IMM-2763) |
| `agents-policy.yaml` | Four ValidatingAdmissionPolicies and bindings (Deny; the fourth, IMM-2763, lets the API make or delete only `proj-<uuid>` ServiceAccounts), cluster-scoped, matching only `huddle-go-api` in `huddle-go-agents`: pods must be hardened harness pods with cpu and memory limits, from an allowed harness repository (today `192.168.77.10:30500/huddle-go-harness-claude`), mounting only their own project's claims (including its `-vol-<name>` volumes) and their own session's repository workspace `session-<session uuid>-repos` (IMM-3041, uuid from the pod's `huddle-go/session` label), reading only their own launch's Secret (IMM-2461) and choosing no node, priority, runtime class or scheduler; claims must be project claims (`-files`, `-sessions` or `-vol-<name>` in an allowed class, IMM-3027), or a session's repository workspace (`session-<uuid>-repos`, labelled `huddle-go/session=<uuid>`, `huddle-go/project=<uuid>` and `huddle-go/volume-kind=repos`, ReadWriteOnce, at most 1Ti, IMM-3041; **an admin must re-apply `agents-policy.yaml` before an API that makes these deploys**: until then the claim is refused, sessions of projects with linked repositories launch without `/repos` and report each repository as failed; no storage quota yet, count them with `kubectl get pvc -n huddle-go-agents -l huddle-go/volume-kind=repos`), or (IMM-2965) a subscription's `claude-auth-<uuid>` claim, and name no volume, selector or data source; NetworkPolicies must select one launch pod, allow no ingress and only the driver's egress shapes, and only harness policies may be updated or deleted |
| `agents-apiserver-cnp.yaml` | CiliumNetworkPolicy `harness-apiserver-egress` (IMM-2912): every harness pod may reach Cilium's `kube-apiserver` entity on TCP 6443. A Kubernetes `ipBlock` cannot select that identity, so the per-launch API server rule needs this allow beside it. Admin-applied |
| `api-egress-discovery-rbac.yaml` | A ClusterRole and ClusterRoleBinding for `huddle-go-api`: `list, watch` on namespaces, services, endpointslices and nodes, for egress discovery (IMM-2462), and nothing else. Cluster-scoped; see "Egress discovery" |
| `api-storageclass-rbac.yaml` | A ClusterRole and ClusterRoleBinding for `huddle-go-api`: `get` on storageclasses and nothing else (IMM-2965), so the startup check of the Claude auth class runs. Cluster-scoped; see "Claude subscriptions" |
| `api-kubebindings-rbac.yaml` | A ClusterRole and ClusterRoleBinding `huddle-go-api-kube-bindings` for `huddle-go-api` (IMM-2963): `list` on rolebindings and clusterrolebindings and nothing else, so a launch can name the roles a project's ServiceAccount holds in session.md. Cluster-scoped: an admin applies it (`kubectl apply -f api-kubebindings-rbac.yaml`). Until it is applied launches work and session.md says the roles could not be read |
| `postgres.yaml` | Postgres 18 on a 5Gi PVC (storage class `fast`), so data survives restarts. ClusterIP |
| `redis.yaml` | Redis 8 with no persistence: a restart logs everyone out of dev. ClusterIP |
| `api.yaml` | The API Deployment and Service (port 80 to 8080). Non-root, read-only root filesystem, probes on `/health`. Runs as ServiceAccount `huddle-go-api` with its token mounted, and turns on project volumes |
| `ui.yaml` | The UI Deployment and Service (port 80 to 8080): nginx-unprivileged serving the static build, non-root (uid 101), read-only root filesystem with an in-memory `/tmp`, probes on `/` |
| `ingress.yaml` | Host `huddle-dev.immutablesoftware.dev`: `/api` and `/auth` (Prefix) and `/health` (Exact) to the API, everything else to the UI. No `tls:` block, because TLS ends at Cloudflare |
| `ingress-upload.yaml` | A second Ingress, `huddle-go-files-upload`, for the file upload path only, with the body, buffering and timeout limits uploads need (IMM-2427). Created once by an admin; the deploy step only patches it ("The upload Ingress") |
| `dev-services-sealed.yaml` | Postgres and Redis passwords, sealed at setup (below) |
| `google-oauth-sealed.yaml` | Google OAuth client id and secret (`huddle-go-google-oauth`) |
| `credentials-key-sealed.yaml` | The AES-256-GCM key provider credentials are encrypted with (`huddle-go-credentials-key`, key `key`: 32 random bytes, base64). Losing it makes every stored credential unreadable |
| `ses-invitations-sealed.yaml` | SES credential for invitation emails (`huddle-go-ses-invitations`, keys `access-key-id`, `secret-access-key`; IMM-2690), read by `api.yaml` with `optional: true` |
| `github-app-sealed.yaml` | The GitHub App for the GitHub integration (`huddle-go-github-app`, keys `config` and `secrets`, each a JSON object; `docs/integrations.md`, GitHub), read by `api.yaml` with `optional: true`. Admin-sealed and applied, then committed |

## One-time setup

Run from this directory with an admin kubeconfig. Steps 1 and 2 are never
applied by CI; step 3's app manifests are, on every push to `main`, after this
first apply.

1. Create the namespace, the deployer identity and the API's identity:

   ```sh
   kubectl apply -f namespace.yaml -f rbac.yaml
   kubectl apply -f api-rbac.yaml
   kubectl apply -f api-pvc-policy.yaml
   ```

   In that order: the API's ServiceAccount and Role, then the admission
   policy that narrows that Role to project claims. `api.yaml` names
   ServiceAccount `huddle-go-api`, so both must be applied before any rollout
   of it. Without the ServiceAccount the
   ReplicaSet cannot create the new pod, the old one keeps serving, and
   `deploy-dev` fails on its rollout timeout.

2. Generate the Postgres and Redis passwords and seal them. Hex, so the
   password needs no escaping inside the DSN in `api.yaml`. The plaintext only
   ever exists in the pipe:

   ```sh
   kubectl create secret generic dev-services -n huddle-go-dev \
     --from-literal=postgres-password="$(openssl rand -hex 24)" \
     --from-literal=redis-password="$(openssl rand -hex 24)" \
     --dry-run=client -o yaml \
   | kubeseal --controller-namespace kube-system \
       --controller-name sealed-secrets-controller -o yaml \
   > dev-services-sealed.yaml
   kubectl apply -f dev-services-sealed.yaml
   kubectl get secret dev-services -n huddle-go-dev   # the controller unsealed it
   ```

   Add a header comment to `dev-services-sealed.yaml` recording the date and
   that the controller unsealed it, then commit it.

3. Start the data stores, then the app manifests rendered the way
   `deploy-dev` renders them, so the placeholder digest `sha256:set-by-pipeline`
   is never applied (take the digests from the `Pushed ... @sha256:<digest>`
   lines of the `build-api`, `build-ui` and `build-harness-claude` logs of the
   `main` pipeline you trust):

   ```sh
   kubectl apply -f postgres.yaml -f redis.yaml
   API=sha256:<64 hex>; UI=sha256:<64 hex>; HARNESS=sha256:<64 hex>
   OUT=$(mktemp -d)
   sh ../../scripts/render-deploy.sh api.yaml | sed -e "s#huddle-go-api@sha256:set-by-pipeline#huddle-go-api@$API#" \
       -e "s#huddle-go-harness-claude@sha256:set-by-pipeline#huddle-go-harness-claude@$HARNESS#" > "$OUT/api.yaml"
   sh ../../scripts/render-deploy.sh ui.yaml | sed "s#huddle-go-ui@sha256:set-by-pipeline#huddle-go-ui@$UI#" > "$OUT/ui.yaml"
   cp ingress.yaml "$OUT/ingress.yaml"
   kubectl -n huddle-go-dev apply -f "$OUT/api.yaml" -f "$OUT/ui.yaml" -f "$OUT/ingress.yaml"
   kubectl -n huddle-go-dev rollout status deployment/huddle-go-api --timeout=180s
   kubectl -n huddle-go-dev rollout status deployment/huddle-go-ui --timeout=180s
   ```

   Both images exist only if `build-api` and `build-ui` ran for that commit.
   Until a `main` build of the UI exists, skip `ui.yaml` and `ingress.yaml`
   and let the first merge apply them.

4. Check the deployer can do what `deploy-dev` does, and no more:

   ```sh
   AS=system:serviceaccount:huddle-go-dev:huddle-go-deployer
   kubectl auth can-i patch deployment/huddle-go-api -n huddle-go-dev --as=$AS   # yes
   kubectl auth can-i patch deployment/huddle-go-ui -n huddle-go-dev --as=$AS    # yes
   kubectl auth can-i patch ingress/huddle-go -n huddle-go-dev --as=$AS          # yes
   kubectl auth can-i watch deployments -n huddle-go-dev --as=$AS                # yes
   kubectl auth can-i get secrets -n huddle-go-dev --as=$AS                      # no
   kubectl auth can-i patch deployment/postgres -n huddle-go-dev --as=$AS        # no
   kubectl auth can-i create rolebindings -n huddle-go-dev --as=$AS              # no
   kubectl auth can-i delete deployments -n huddle-go-dev --as=$AS               # no
   ```

   The deployer has no claim rights of its own, but it can still reach
   claims indirectly, through a Deployment that runs as `huddle-go-api` (see
   "The ServiceAccount tradeoff").

   And the API's identity can manage claims and nothing else. `can-i` asks
   RBAC only, so its `yes` is wider than the truth: `api-pvc-policy.yaml`
   then refuses any claim that is not a project claim.

   ```sh
   API=system:serviceaccount:huddle-go-dev:huddle-go-api
   kubectl auth can-i create persistentvolumeclaims -n huddle-go-dev --as=$API   # yes (project claims only, by the policy)
   kubectl auth can-i delete persistentvolumeclaims -n huddle-go-dev --as=$API   # yes (project claims only, by the policy)
   kubectl auth can-i patch persistentvolumeclaims -n huddle-go-dev --as=$API    # no
   kubectl auth can-i get secrets -n huddle-go-dev --as=$API                     # no
   kubectl auth can-i create persistentvolumeclaims -n default --as=$API         # no
   ```

5. Route the hostname through the Cloudflare tunnel (route, proxied DNS record
   and Access application (now a Bypass-everyone policy, IMM-2936), the same command acme-app used; see
   `acme-app/docs/deployment.md`, "External exposure"):

   ```sh
   python3 ~/.claude-test/skills/cloudflare-zero-trust/scripts/cf_ops.py \
     add-service "Huddle Go Dev" huddle-dev
   ```

   Never hand-roll the tunnel configuration `PUT`: it replaces every route.

6. Verify, first inside the LAN (straight to ingress-nginx) and then through
   Cloudflare:

   ```sh
   curl -sS -H 'Host: huddle-dev.immutablesoftware.dev' http://192.168.77.10:30080/health
   # {"status":"ok"}
   curl -sS -o /dev/null -w '%{http_code} %{content_type}\n' \
     -H 'Host: huddle-dev.immutablesoftware.dev' http://192.168.77.10:30080/
   # 200 text/html
   ```

   Through Cloudflare the hostname is public (Access is a Bypass-everyone
   policy, IMM-2936), so check it in any browser; sign-in is Huddle's own Google
   sign-in.

## Project volumes

With `HUDDLE_VOLUMES_ENABLED=true` (set in `api.yaml`), creating a project
also creates two PersistentVolumeClaims in `huddle-go-dev`:
`project-<id>-files` (`HUDDLE_VOLUMES_FILES_SIZE`, 5Gi) and
`project-<id>-sessions` (`HUDDLE_VOLUMES_SESSIONS_SIZE`, 1Gi), labelled
`app.kubernetes.io/part-of: huddle-go` and `huddle-go/project: <id>`.
Deleting the project deletes them. In `api.yaml` the files claim is on class
`nfs` with `HUDDLE_VOLUMES_FILES_ACCESS_MODE=ReadWriteMany` (IMM-2437), so a
claim made before that change mismatches and its project's launch fails until
the claim is deleted (see "The cutover" below). The sessions claim is
ReadWriteOnce on `HUDDLE_VOLUMES_SESSIONS_STORAGE_CLASS`, where empty means the
cluster's default class.

Switching the files claim to RWX (IMM-2423 and IMM-2437 did this for dev;
prod follows in its own cutover), in order:

1. Apply the broker's infrastructure.
2. Set `HUDDLE_VOLUMES_FILES_STORAGE_CLASS=nfs` and `HUDDLE_VOLUMES_FILES_ACCESS_MODE=ReadWriteMany` in `api.yaml`, and update `pipeline_deploy_test.go` to match.
3. Delete each existing `project-<id>-files` claim once, by hand, in `huddle-go-dev` (`kubectl delete pvc project-<id>-files -n huddle-go-dev`). This is safe because huddle-go data is disposable and nothing is migrated; the next create or launch makes the claim again. Until a project's claim is deleted, its launch fails with the mismatch error.

Class `fast` is `WaitForFirstConsumer`, so the claims stay `Pending` until an
agent pod mounts them (Phase 4). That is expected, not a fault:

```sh
kubectl get pvc -n huddle-go-dev -l huddle-go/project
```

If the cluster refuses a claim, project create answers 503 and leaves no row
and no claim; if it refuses a delete, project delete answers 503 and keeps
the project, so a retry finishes the job. A claim still mounted by a pod is
accepted for deletion and stays `Terminating` until the pod lets go. If the
cleanup after a failed create also fails, the API logs the claims' label
selector at error level; delete them with
`kubectl delete pvc -n huddle-go-dev -l huddle-go/project=<id>`.

## Project volumes (IMM-3027, owner step)

A project may have extra named volumes, `project-<uuid>-vol-<name>` in `huddle-go-agents` (IMM-3026; `<name>` is a DNS label of 1 to 14 characters), mounted by its session pods at `/mnt/<name>`. `deploy-dev` does not apply these files, so **an admin applies them once after merging, before an API that provisions volumes is in use on dev**. Until then volume provisioning is refused by admission; nothing else changes.

| File | What |
|---|---|
| `agents-policy.yaml` (changed) | `huddle-go-api-agents-claims` admits `project-<uuid>-vol-<name>` labelled `huddle-go/project=<that uuid>` and `huddle-go/volume-kind=extra`; on create it refuses a class outside `allowedVolumeClasses` (a list variable in the policy, `['longhorn']`) and `volumeName`, `selector`, `dataSource` and `dataSourceRef`. `huddle-go-api-harness-pods` lets a pod mount only `project-<its own huddle-go/project uuid>-vol-<name>` |
| `api-pvc-policy.yaml` (changed) | The same name shape and class check for `huddle-go-api-project-claims` |
| `agents-rbac.yaml` (changed) | `list` added to `persistentvolumeclaims` in the agents namespace, so project delete can list a project's claims by `huddle-go/project` and delete each |

The policy deliberately refuses a volume claim with no storage class: an empty class would mean the cluster default, which is not admitted, so the API must always send an explicit allowed class. There is no size cap in policy; the per-class largest size is enforced by the API (IMM-3029).

The class list is a literal in the policy rather than a `ValidatingAdmissionPolicy` parameter (no policy here uses a param resource, and a literal cannot be edited by the API). **To allow another class**: add it to `allowedVolumeClasses` in both `agents-policy.yaml` and `api-pvc-policy.yaml`, add it to the API's `HUDDLE_VOLUMES_EXTRA_STORAGE_CLASSES`, then re-apply both policies. Pick a class whose reclaim policy is Delete. The API reads classes with the existing get-only ClusterRole (`api-storageclass-rbac.yaml`, unchanged).

```sh
sh scripts/render-deploy.sh deploy/dev/agents-policy.yaml | kubectl apply -f -   # from the repo root, with the HUDDLE_ variables set
kubectl apply -f deploy/dev/api-pvc-policy.yaml -f deploy/dev/agents-rbac.yaml
kubectl get validatingadmissionpolicy huddle-go-api-agents-claims huddle-go-api-harness-pods huddle-go-api-project-claims -o jsonpath='{.items[*].status.typeChecking}'   # no expressionWarnings
kubectl auth can-i list persistentvolumeclaims -n huddle-go-agents --as=system:serviceaccount:huddle-go-dev:huddle-go-api   # yes
kubectl auth can-i list storageclasses.storage.k8s.io --as=system:serviceaccount:huddle-go-dev:huddle-go-api               # no
```

To undo: re-apply the previous `agents-policy.yaml`, `api-pvc-policy.yaml` and `agents-rbac.yaml`.

## Harness pods (huddle-go-agents)

The Kubernetes runtime driver (`HUDDLE_RUNTIME_DRIVER=kubernetes`,
`docs/harness-runtime-kubernetes.md`) runs one pod per launch in
`huddle-go-agents`. `api.yaml` does not switch it on yet. One-time admin
setup, in this order, after step 1 above:

```sh
kubectl apply -f agents-namespace.yaml
kubectl apply -f agents-rbac.yaml
sh ../../scripts/render-deploy.sh agents-policy.yaml | kubectl apply -f -
```

Check the API's identity can do what the driver does there, and no more
(`can-i` asks RBAC only; the policies narrow the `yes` answers further):

```sh
API=system:serviceaccount:huddle-go-dev:huddle-go-api
kubectl auth can-i create pods -n huddle-go-agents --as=$API                    # yes (hardened harness pods only, by the policy)
kubectl auth can-i delete pods -n huddle-go-agents --as=$API                    # yes
kubectl auth can-i create secrets -n huddle-go-agents --as=$API                 # yes
kubectl auth can-i get secrets -n huddle-go-agents --as=$API                    # no
kubectl auth can-i create networkpolicies -n huddle-go-agents --as=$API         # yes
kubectl auth can-i create persistentvolumeclaims -n huddle-go-agents --as=$API  # yes (project claims only, by the policy)
kubectl auth can-i patch pods -n huddle-go-agents --as=$API                     # no
kubectl auth can-i create pods -n huddle-go-dev --as=$API                       # no
kubectl auth can-i list secrets -n huddle-go-agents --as=$API                   # no
kubectl auth can-i update networkpolicies -n huddle-go-agents --as=$API         # yes once IMM-2770 is applied (policy first, then RBAC); no before
kubectl auth can-i get networkpolicies -n huddle-go-agents --as=$API            # yes once IMM-2770 is applied; no before
kubectl auth can-i create resourcequotas -n huddle-go-agents --as=$API          # no
kubectl auth can-i delete limitranges -n huddle-go-agents --as=$API             # no
kubectl get resourcequota,limitrange,networkpolicy -n huddle-go-agents          # harness, harness, default-deny
kubectl get validatingadmissionpolicy -l app.kubernetes.io/part-of=huddle-go    # includes the three huddle-go-api-harness-*/agents-claims
```

**Decided (owner):** all harness pods and all project claims live in this
one namespace, `huddle-go-agents` (`HUDDLE_AGENTS_NAMESPACE`); per-project
namespaces were rejected. There is no claim migration: once
`HUDDLE_AGENTS_NAMESPACE=huddle-go-agents` and the `HUDDLE_RUNTIME_*`
settings are set in `api.yaml` (a later step), claims already in
`huddle-go-dev` are left there, and each existing dev project gets fresh,
empty claims in `huddle-go-agents` on its next launch.

## Project secrets: the harness pod Secret rule (IMM-2461, owner step)

Project secrets (`docs/harness-runtime-kubernetes.md`, "Project secrets") reach a harness only through its launch's own Secret, `harness-<launch hash>`, which the API already creates per launch. `agents-policy.yaml` now also makes `huddle-go-api-harness-pods` refuse any harness pod that could read another Secret in `huddle-go-agents`, such as the files broker's `huddle-files-token` (ADR 0002 D5): the pod must be named `harness-` plus its `huddle-go/launch` label, every container's `envFrom` must be exactly that one Secret (no ConfigMap, no prefix), and no env var may use `valueFrom` (so no `secretKeyRef` or `configMapKeyRef`). `deploy_agents_cel_test.go` admits the driver's own pods and refuses each mutant.

The policy is cluster-scoped, so `deploy-dev` cannot apply it. **An admin applies it once**, from this directory; the API's pods already satisfy the new rules, so it can go before or after the API that ships project secrets:

```sh
sh ../../scripts/render-deploy.sh agents-policy.yaml | kubectl apply -f -
kubectl get validatingadmissionpolicy huddle-go-api-harness-pods -o yaml | grep -c 'huddle-go/launch'   # 2 or more: the new rule is in
```

Until it is applied, project secrets still work and stay in each launch's own Secret; what is missing is only the backstop against a compromised API starting a pod that loads someone else's Secret. Nothing else changes: no RBAC (the API keeps `create` and `delete` on secrets only), no new Secret, and the tables come from the API's own migration (`db/migrations/000009_project_secrets.sql`) on its next start. Values are sealed with the existing credentials key (`credentials-key-sealed.yaml`).

## Egress discovery (IMM-2462, owner step)

Egress discovery (`docs/harness-runtime-kubernetes.md`, "Egress discovery") lets the API list the cluster's namespaces and Services for a project's Network tab. It is off until you turn it on, and it grants nothing: no harness reaches a discovered Service until that project's allow-list names it (IMM-2464). Two changes, both cluster-scoped, so `deploy-dev` cannot apply them. **An admin applies them once**, from this directory:

| File | What |
|---|---|
| `api-egress-discovery-rbac.yaml` (new) | ClusterRole and ClusterRoleBinding `huddle-go-api-egress-discovery`: `list, watch` on namespaces, services, endpointslices and nodes for `huddle-go-dev/huddle-go-api`, and nothing else (no `get`, no pods, no secrets, no write verb) |
| `agents-policy.yaml` (changed) | `huddle-go-api-harness-netpols` admits one more egress shape: pods by label selector in one named namespace outside the hard floor (`variables.floorNamespaces` and `variables.floorPrefixes`), on one numeric TCP port. The API builds these rules from a project's egress allow-list (IMM-2464) |

```sh
kubectl apply -f api-egress-discovery-rbac.yaml
kubectl auth can-i watch endpointslices.discovery.k8s.io --as=system:serviceaccount:huddle-go-dev:huddle-go-api   # yes
kubectl auth can-i get services --as=system:serviceaccount:huddle-go-dev:huddle-go-api                         # no
sh ../../scripts/render-deploy.sh agents-policy.yaml | kubectl apply -f -
kubectl get validatingadmissionpolicy huddle-go-api-harness-netpols -o jsonpath='{.status.typeChecking}'   # no expressionWarnings
```

Then turn discovery on: set `HUDDLE_RUNTIME_KUBERNETES_EGRESS_DISCOVERY` to `"true"` in `api.yaml` (a change that rolls out with the next deploy). In that order: with the setting on and no ClusterRole, the API still starts, its informers log the refusal and retry, and `GET /api/v1/projects/{projectID}/egress/discovered` answers 503. To hide a namespace or a Service from the picker, label it `huddle-go/hidden=true` (`kubectl label namespace <ns> huddle-go/hidden=true`); that is a convenience, not a boundary, since the hard floor (`kube-system`, `kube-public`, `kube-node-lease`, `ingress-nginx`, `registry`, `woodpecker`, `argocd`, `longhorn-system`, `crossplane-system`, `cilium-secrets`, `common-secrets`, `pai`, and every namespace starting `huddle` or `proj-`) is what admission enforces. To undo: delete the ClusterRole and binding, and set the variable back.

### Verifying a project's allow-list on dev (IMM-2464, owner step)

The allow-list is built and tested against fakes and cel-go only; CI reaches no cluster. Its done-when, a media project's agent reaching Tv on dev and not an unselected Service, needs discovery on, which is the owner's step above. Once it is:

1. Confirm discovery reads the cluster: as an Organization Admin, `GET /api/v1/projects/<media project>/egress/discovered` answers 200 and lists `media` with `tv`, `movies`, `lidarr` and `seerr` selectable and `jellyfin` not (`host_network`).
2. Allow Tv only: `POST /api/v1/projects/<media project>/egress` with `{"kind":"service","namespace":"media","service":"tv"}` (201). The Network tab (IMM-2465) will do this from the UI; until then, curl with a session cookie. `GET .../audit-events?kind=egress` shows the `enable` row.
3. Start a session in the project and ask the agent to run `curl -s -o /dev/null -w '%{http_code}' http://tv.media.svc:8989/` (any answer, 200 or 401, means it connected) and the same against `http://movies.media.svc:7878/` (it must time out: Movies is not on the list). The session's events hold no `notice`.
4. Read the launch's policy, read-only: `kubectl -n huddle-go-agents get networkpolicy -l huddle-go/project=<project uuid> -o yaml` shows one rule with `kubernetes.io/metadata.name: media`, `app.kubernetes.io/name: tv` and TCP 8989, and nothing for Movies.
5. Optionally, allow `{"kind":"namespace","namespace":"media"}` and, from a running session, try Movies: it answers for a new connection at once (a running session's NetworkPolicy is updated in place, IMM-2771; this needs IMM-2770 applied, else the session is told to restart). Jellyfin is left out with no notice, because a namespace entry skips an unselectable port quietly; an entry `{"kind":"service","namespace":"media","service":"jellyfin"}` is refused when added (422, `host_network`).

Remove the entries with `DELETE .../egress/<entry id>` when done; a running session loses that access at once, including connections already open (measured on dev, IMM-2771).

### Claude subscriptions (IMM-2965, owner step)

A user's Claude subscription gets its own volume, `claude-auth-<subscription uuid>`, in `huddle-go-agents` (IMM-2956; the login pod of IMM-2961 mounts it). Two cluster-scoped changes make that work, so `deploy-dev` cannot apply them. **An admin applies them once, before the API with IMM-2956 deploys.** Until then `POST /api/v1/me/subscriptions` fails at provisioning (500, and the row rolls back), and the startup check of the volume's storage class can only warn.

| File | What |
|---|---|
| `agents-policy.yaml` (changed) | `huddle-go-api-agents-claims` also admits the API creating and deleting `claude-auth-<uuid>` claims: labelled `huddle-go/claude-subscription=<the same uuid>`, storage class `longhorn`, access mode ReadWriteMany only (IMM-2969: was local-path ReadWriteOnce, which pinned sessions to the login node;), at most 128Mi (the API asks for 64Mi). Every other claim is still refused, and an auth claim may not name a volume, selector or data source |
| `api-storageclass-rbac.yaml` (new) | ClusterRole and ClusterRoleBinding `huddle-go-api-storageclass-read`: `get` on `storageclasses` for `huddle-go-dev/huddle-go-api`, and nothing else. The startup check reads the class and refuses one whose reclaim policy is not Delete, since a Retain class would leave the credential on disk after the subscription is deleted |

The class is pinned in the policy. The API's `HUDDLE_CLAUDE_AUTH_STORAGE_CLASS` defaults to `longhorn`; to use another class, change that setting AND the `'longhorn'` literal in the claims policy, then re-apply the policy, or the API's claims are refused. Pick a class whose reclaim policy is Delete.

```sh
sh scripts/render-deploy.sh deploy/dev/agents-policy.yaml | kubectl apply -f -   # from the repo root, with the HUDDLE_ variables set
kubectl apply -f api-storageclass-rbac.yaml
kubectl get validatingadmissionpolicy huddle-go-api-agents-claims -o jsonpath='{.status.typeChecking}'   # no expressionWarnings
kubectl auth can-i get storageclasses.storage.k8s.io --as=system:serviceaccount:huddle-go-dev:huddle-go-api     # yes
kubectl auth can-i list storageclasses.storage.k8s.io --as=system:serviceaccount:huddle-go-dev:huddle-go-api    # no
kubectl get storageclass longhorn -o jsonpath='{.reclaimPolicy}'                                    # Delete
```

Rollout order (IMM-2969): merge, wait for the dev deploy, then apply the dev policy; for prod, apply the policy at the prod deploy. Adding a subscription fails for the minutes in between; existing subscriptions and sessions are unaffected. The role goes with the policy. To undo: delete the ClusterRole and binding and re-apply the previous `agents-policy.yaml`.

### Internet egress on dev (IMM-2486, owner step)

A project's "Allow internet access" toggle (Network tab; `docs/harness-runtime-kubernetes.md`, "Internet egress") gives its launches one more NetworkPolicy rule: `0.0.0.0/0` less a fixed except list (private, loopback, link-local, CGNAT, multicast, reserved, the cluster's ranges), on TCP 80 and 443. No IPv6. It never reaches the LAN or the cluster's internal addresses; a cluster app published publicly (Cloudflare) is reachable at its public URL like any public site. The API side ships with the merge and is off for every project. Admission must admit the new rules first, and `agents-policy.yaml` is cluster-scoped, so `deploy-dev` cannot apply it. **Until an admin re-applies it, turning the toggle on makes that project's launches fail** (admission refuses the NetworkPolicy); every other project is unaffected.

1. Re-apply the policy, from this directory, with an admin kubeconfig:

   ```sh
   sh ../../scripts/render-deploy.sh agents-policy.yaml | kubectl apply -f -
   kubectl get validatingadmissionpolicy huddle-go-api-harness-netpols -o jsonpath='{.status.typeChecking}'   # no expressionWarnings
   ```

2. As an Organization Admin, tick "Allow internet access" on a test project's Network tab (or `POST /api/v1/projects/<project>/egress/internet`). `GET .../audit-events?kind=egress` shows the `enable` row.
3. Start a session in it and ask the agent to run, in order:
   - `curl -sI https://pypi.org` answers `HTTP/2 200`;
   - `cd /tmp && pip download --no-deps -d /tmp/pkgs requests` (or `uv pip install --target /tmp/pkgs requests`) fetches a wheel (the root filesystem is read-only; `/tmp` is writable);
   - `curl -m 10 -sI http://192.168.77.10:30500/v2/` times out (the LAN host, inside the `192.168.0.0/16` except);
   - `curl -m 10 -s http://movies.media.svc:7878/` times out, or any Service not on the project's allow-list;
   - `curl -m 10 -sI http://<home WAN IP>/` and `curl -m 10 -skI https://<home WAN IP>/` time out or are refused, and show nothing from inside the LAN. The WAN IP is public, so the rule allows it; this catches the router hairpinning it back into the LAN. Look the IP up yourself (for example `curl -s https://am.i.mullvad.net/ip` from a LAN machine).
4. Read the launch's policy, read-only: `kubectl -n huddle-go-agents get networkpolicy -l huddle-go/project=<project uuid> -o yaml` ends with the one `0.0.0.0/0` ipBlock rule, ports 80 and 443, and no `::/0` rule.
5. Untick the toggle: in a running session a new `curl -m 10 -sI https://pypi.org` times out (the policy is updated in place, and a connection already open is cut too, IMM-2771).

Two things only this check can settle, both inferred rather than verified (ADR 0002 section 10): that Cilium subtracts the except blocks exactly, which step 3's LAN probe tests, and that the WAN address does not hairpin into the LAN, which the WAN probe tests. If either reaches the LAN, untick the toggle everywhere and say so on IMM-2486. To undo the whole change: untick the toggle on every project; the policy branch admits nothing the API does not send.

### Kubernetes API access on dev (IMM-2763, owner steps)

Every session pod now runs as the ServiceAccount `proj-<project id>` in `huddle-go-agents` with a one-hour token (`docs/harness-runtime-kubernetes.md`, "Kubernetes API access"; ADR 0002 section 12), and every launch gets one NetworkPolicy rule to the API server. There is no switch and no database change. **Huddle grants the account no permission**; you bind roles to it. A project with no binding can ask who it is and what it may do, read the trust bundles and fetch the API discovery URLs (checked read-only with `kubectl auth can-i --list --as=system:serviceaccount:huddle-go-agents:proj-<uuid> --as-group=system:serviceaccounts --as-group=system:authenticated`), **and call the sealed-secrets controller's HTTP API through the apiserver service proxy**: the cluster's own RoleBinding `kube-system/sealed-secrets-controller-service-proxier` gives `system:authenticated` `get` on `services/sealed-secrets-controller` and `create`, `get` on its `services/proxy`. It is not in the `can-i --list` above because that lists one namespace; find such grants with `kubectl get rolebinding,clusterrolebinding -A -o json | grep -B3 -A3 'system:authenticated\|system:serviceaccounts'`. This change does not touch that binding. Decide whether to narrow it before every session carries a token. Three cluster-scoped files change and `deploy-dev` cannot apply them, so an admin applies them in this order, from this directory, with an admin kubeconfig. **Order: apply step 1 (the RBAC and the policies), then merge and deploy the API.** For this release the pods policy admits two shapes, so either order of the API and the policy never leaves a gap: the old shape (default account, no token volume), which the running API still makes, and the new shape (`proj-<uuid>` account and the exact token volume). Mixed shapes are refused. **Follow-up for the next release:** once every launch comes from the new API, tighten the pods policy to the new shape alone (require the account and the volume for every pod; drop the default-account branch) and its CEL tests.

1. `agents-rbac.yaml` (the API's Role gains `serviceaccounts` `create, delete`), then `agents-policy.yaml` (the pods policy requires the project account and its one-hour token volume, a new `huddle-go-api-agents-serviceaccounts` policy and binding, a new `huddle-go-api-agents-secrets` policy and binding that refuses a service-account-token Secret from the API, and the netpol policy admits the apiserver rule):

   ```sh
   kubectl apply -f agents-rbac.yaml
   sh ../../scripts/render-deploy.sh agents-policy.yaml | kubectl apply -f -
   kubectl get validatingadmissionpolicy huddle-go-api-harness-pods huddle-go-api-harness-netpols huddle-go-api-agents-serviceaccounts huddle-go-api-agents-secrets -o jsonpath='{range .items[*]}{.metadata.name}{" "}{.status.typeChecking}{"\n"}{end}'   # no expressionWarnings
   ```

2. `api.yaml` (the setting `HUDDLE_RUNTIME_KUBERNETES_APISERVER_EGRESS` is `192.168.77.10/32:6443`, the `kubernetes` Service's one endpoint) rolls out with the next deploy. **Verify the deployed env, not the file**: `kubectl -n huddle-go-dev get deploy huddle-go-api -o jsonpath='{.spec.template.spec.containers[0].env[?(@.name=="HUDDLE_RUNTIME_KUBERNETES_APISERVER_EGRESS")].value}'` must print `192.168.77.10/32:6443` (the admission literal), and `kubectl get endpoints kubernetes` must show that address and port. If it is empty the Network tab warns and sessions launch without the per-launch rule (they still run as their account, and the step 3 CiliumNetworkPolicy still lets them reach the API server).
3. **Cilium: apply the `CiliumNetworkPolicy` (IMM-2912).** The per-launch `ipBlock` rule alone does not work on this cluster: Cilium gives the API server's address the reserved `kube-apiserver` identity, which a Kubernetes NetworkPolicy `ipBlock` cannot select, **even with `policy-cidr-match-mode: nodes`** (that setting was tried and the calls were still `POLICY_DENIED`). `agents-apiserver-cnp.yaml` adds the allow Cilium needs: every harness pod (`app.kubernetes.io/component: harness`) may reach the `kube-apiserver` entity on TCP 6443, and nothing else. It grants nothing new (the per-launch rule already names that destination and port) and Cilium unions allow rules across NetworkPolicy and CiliumNetworkPolicy, so the per-launch rule stays as it is. No change to `policy-cidr-match-mode` is needed; if it was set to `nodes` for this, reverting it is optional.

   ```sh
   kubectl apply -f agents-apiserver-cnp.yaml
   kubectl -n huddle-go-agents get ciliumnetworkpolicy harness-apiserver-egress -o jsonpath='{.status.conditions[?(@.type=="Valid")].status}'   # True
   ```

   **Verify.** In a session (start a new one; the policy applies to running pods too), run `curl -sk -m 10 https://kubernetes.default.svc/api`. It must return `401` or `200` (JSON), not a timeout (`curl` exit 28, HTTP 000). Then check Hubble: the drop counter for the agents namespace towards `reserved:kube-apiserver` must stop rising and the forwarded count must rise, for example `hubble_drop_total{reason="POLICY_DENIED"}` and `hubble_flows_processed_total{verdict="FORWARDED"}` filtered on the `huddle-go-agents` source namespace and the `reserved:kube-apiserver` destination (the label names depend on the cluster's Hubble `labelsContext`), or live with `hubble observe --namespace huddle-go-agents --to-identity kube-apiserver --verdict DROPPED` (no rows after the apply). To undo, and to turn sessions' API server access off: `kubectl delete ciliumnetworkpolicy harness-apiserver-egress -n huddle-go-agents`. **Emptying `HUDDLE_RUNTIME_KUBERNETES_APISERVER_EGRESS` is no longer the off switch**: it only drops the per-launch rule, and the CiliumNetworkPolicy still allows the API server (the Network tab's `api_server_configured` then reads false while pods can still reach it). Do both to turn access off.
4. Start a session in any project: `kubectl get serviceaccount -n huddle-go-agents` lists `proj-<project id>`, and `ls /var/run/secrets/kubernetes.io/serviceaccount` in the session shows `token`, `ca.crt` and `namespace`.
5. Bind a role to the subject the project's Network tab shows (`system:serviceaccount:huddle-go-agents:proj-<project id>`), for example for the homelab project:

   ```sh
   kubectl create rolebinding proj-<project id> -n media --clusterrole=view --serviceaccount=huddle-go-agents:proj-<project id>
   ```

6. In a session of that project, ask the agent to run `kubectl get pods -n media` (the image needs `kubectl`; without it, `curl -s --cacert /var/run/secrets/kubernetes.io/serviceaccount/ca.crt -H "Authorization: Bearer $(cat /var/run/secrets/kubernetes.io/serviceaccount/token)" https://192.168.77.10:6443/api/v1/namespaces/media/pods` does the same). It lists the pods with no kubeconfig. A project with no binding gets `Forbidden` for the same call.
7. **Clean up RoleBindings yourself.** Huddle never creates them and cannot delete them. Deleting a project deletes its account and leaves the RoleBinding or ClusterRoleBinding naming `system:serviceaccount:huddle-go-agents:proj-<project id>` behind. It grants nothing while the account is gone and a project id is never reused, so a stale binding is only clutter; remove it with `kubectl delete rolebinding proj-<project id> -n <ns>` when you delete a project, and list what is left with `kubectl get rolebinding,clusterrolebinding -A -o json | grep proj-`. To take access away from a live project, delete its binding (the account stays).
8. **Rollback.** Re-apply the previous `agents-policy.yaml` and `agents-rbac.yaml` from git (`git checkout <previous sha> -- deploy/dev/agents-policy.yaml deploy/dev/agents-rbac.yaml; kubectl apply -f ...`), delete the two new policy bindings (`kubectl delete validatingadmissionpolicybinding huddle-go-api-agents-serviceaccounts huddle-go-api-agents-secrets`) and roll the API back to the previous image. **Roll the API back first**, while the dual-shape policy is still applied (it admits the old API's pods); only then re-apply the previous policy, because the previous pods policy refuses a pod that names a project account. The accounts that were made are harmless; `kubectl delete serviceaccount -n huddle-go-agents -l huddle-go/project` removes exactly the project accounts if you want them gone (the label is the one the driver sets; `huddle-files-deployer` and `default` do not carry it, so check with `kubectl get serviceaccount -n huddle-go-agents -l huddle-go/project` first).

### Custom CIDR egress on dev (IMM-2762, owner step)

A project's "Add custom rule" form (Network tab; `docs/harness-runtime-kubernetes.md`, "Custom CIDR egress") puts a CIDR, with an optional protocol and ports, on its allow-list, for hosts outside the cluster such as Home Assistant at `192.168.77.29:8123`. `agents-policy.yaml` is cluster-scoped, so `deploy-dev` cannot apply it. **Until an admin re-applies it, a launch of a project with a custom rule fails** (admission refuses the NetworkPolicy); every other project is unaffected. The API also needs `HUDDLE_RUNTIME_KUBERNETES_EGRESS_FLOOR_CIDRS` (set in `api.yaml`, so the merge's deploy sets it): the cluster's own ranges, which no custom rule may open. A new node's address must be added there and to `variables.floorCIDRs` in `agents-policy.yaml`.

1. Re-apply the policy, from this directory, with an admin kubeconfig:

   ```sh
   sh ../../scripts/render-deploy.sh agents-policy.yaml | kubectl apply -f -
   kubectl get validatingadmissionpolicy huddle-go-api-harness-netpols -o jsonpath='{.status.typeChecking}'   # no expressionWarnings
   ```

   The new branch loops the egress rules and the floor list; if the server rejects the apply for CEL cost, say so on IMM-2762 (cel-go's own cost for it is far under the limit, but the server's estimator is not cel-go's).
2. As an Organization Admin, add `192.168.77.29` TCP 8123 on a test project's Network tab. `GET .../audit-events?kind=egress` shows `cidr 192.168.77.29/32 tcp 8123`.
3. Start a session in it and ask the agent to run, in order:
   - `curl -m 10 -sI http://192.168.77.29:8123/` answers (Home Assistant);
   - `curl -m 10 -sI http://192.168.77.29:22/` and `http://192.168.77.1/` time out (another port, and a LAN host that is not on the list);
   - with a `0.0.0.0/0` rule added on all ports, `curl -m 10 http://172.17.0.1:30500/v2/` (the host's docker0, registry NodePort) must fail; this probes the `172.16.0.0/12` floor entry, and the workers' interfaces are unverified, so also run `ip -br addr` on each node and check every non-loopback address lies in the floor;
   - `curl -m 10 -sI http://192.168.77.10:30500/v2/` times out even after adding `192.168.77.0/24` on all ports (the node, registry, is in the floor and excepted).
4. Read the launch's policy, read-only: `kubectl -n huddle-go-agents get networkpolicy -l huddle-go/project=<project uuid> -o yaml` ends with an `ipBlock` rule for `192.168.77.29/32` on TCP 8123, and for `192.168.77.0/24` an `except` of the three node addresses. Step 3's last probe is what settles that Cilium subtracts the except exactly.

### Floor grants on dev (IMM-2914, owner step)

The global Admin can grant one project one namespace or Service of the protected floor, such as `kube-system` or the old `huddle` namespace; a core (`huddle-go*`, `proj-*`, `ingress-nginx`, `cilium-secrets`, `common-secrets`) is never grantable (`docs/harness-runtime-kubernetes.md`, "Floor grants"). `agents-policy.yaml` is cluster-scoped, so `deploy-dev` cannot apply it. **Until an admin re-applies it, a launch of a project holding a grant fails** (admission refuses the NetworkPolicy, which the old policy bounds to namespaces outside the whole floor); every other project is unaffected. The change replaces the floor test on the namespace-only and Service peers with a test on the core (`variables.coreNamespaces`, `variables.corePrefixes`); the whole-cluster peer is unchanged.

1. Re-apply the policy, from this directory, with an admin kubeconfig:

   ```sh
   sh ../../scripts/render-deploy.sh agents-policy.yaml | kubectl apply -f -
   kubectl get validatingadmissionpolicy huddle-go-api-harness-netpols -o jsonpath='{.status.typeChecking}'   # no expressionWarnings
   kubectl get validatingadmissionpolicy huddle-go-api-harness-netpols -o jsonpath='{.spec.variables[?(@.name=="corePrefixes")].expression}'   # ['huddle-go', 'proj-']
   ```

   If the server rejects the apply for CEL cost, say so on IMM-2914: the new test is shorter than the one it replaces, so none is expected.
2. As the global Admin, list what can be granted and grant a test project a namespace. `<host>` is the API's address and `<project id>` a test project's id, with the Admin's signed-in session (add its cookie or your usual client's credentials to each call):

   ```sh
   curl -sS https://<host>/api/v1/admin/egress/floor          # the core marked core, the rest grantable with a warning
   curl -sS -X POST https://<host>/api/v1/admin/projects/<project id>/egress-grants \
     -H 'Content-Type: application/json' -d '{"namespace":"kube-system"}'
   curl -sS -X POST https://<host>/api/v1/admin/projects/<project id>/egress-grants \
     -H 'Content-Type: application/json' -d '{"namespace":"huddle-go-dev"}'   # 422, message core
   ```

   An Organization Admin's own call to the same route is 403, and its `POST .../egress` for `kube-system` is 422 with code `floor`. `GET .../audit-events?kind=egress` shows `floor namespace kube-system`, and the instance's audit holds a `egress_grant` row.
3. Start a session in the test project and read its policy, read-only: `kubectl -n huddle-go-agents get networkpolicy -l huddle-go/project=<project uuid> -o yaml` ends with a rule whose `namespaceSelector` is `kubernetes.io/metadata.name: kube-system` and no `podSelector`.
4. Remove the grant (`DELETE .../egress-grants/<entry id>`) and check that a running session's policy loses the rule at once.

### Whole network egress on dev (IMM-3114, owner step)

The Network tab's `cluster` entry is now "Whole network (no restrictions)": one egress rule with no `to` and no `ports`, every destination on every port, Huddle Go's own namespaces, other projects', the nodes, the kube-apiserver, the LAN and the internet included (ADR 0002 3.1, amendment 2026-12-08). Existing rows widen on deploy. Find them first:

```sql
SELECT p.id, p.slug, p.name, e.created_by, e.created_at
FROM project_egress e JOIN projects p ON p.id = e.project_id
WHERE e.kind = 'cluster' ORDER BY e.created_at;
```

`agents-policy.yaml` is cluster-scoped, so `deploy-dev` cannot apply it. **Between the API deploy and the policy apply, launches (and live policy updates) of projects holding the row are refused by admission**; every other project is unaffected. Apply it right after the dev deploy that ships IMM-3114:

1. From the repository root at that commit, with an admin kubeconfig: `sh scripts/owner/apply-agents-policy.sh dev` (it no longer reads or needs `HUDDLE_PROJECT_NAMESPACES`). Then `kubectl get validatingadmissionpolicy huddle-go-api-harness-netpols -o jsonpath='{.status.typeChecking}'` shows no `expressionWarnings`, and `kubectl get validatingadmissionpolicy huddle-go-api-harness-netpols -o jsonpath='{.spec.variables[*].name}'` no longer lists `floorKnownPrefixed`.
2. Probe what Cilium does with the rule (the ADR's unverified item), from a session of a test project holding the row, each with `curl -m 5 -sS -o /dev/null -w '%{http_code}\n'` (any answer, even an error status, means reachable; a timeout means blocked): the API in `huddle-go-dev` (`http://huddle-go-api.huddle-go-dev.svc.cluster.local/`, port 80, not the hub port every session already reaches), a node address and NodePort (`http://<node ip>:30500/v2/`), the kube-apiserver (`https://<host ip>:6443/version`, with `-k`), a LAN host, and a public host on a port other than 80 and 443. All five should answer. Say on IMM-3114 which did not.

## Files broker (huddle-go-agents)

The files broker (`cmd/huddle-files`, `docs/files-broker.md`) is one pod, `huddle-files`, in `huddle-go-agents`. It mounts the folder `/data/k8s-nfs/huddle-go-agents` on node-a as `/data`; the `nfs` StorageClass puts every project's files claim in that folder (`project-<id>-files`), so the broker sees all projects and confines each request to one. The API's client for it is `files/brokerclient` (IMM-2425), used once the API's `HUDDLE_FILES_BROKER_URL` and `HUDDLE_FILES_TOKEN` are set, which `api.yaml` now does (IMM-2450), the token optionally until step 5; the files claims moved to `nfs` and ReadWriteMany in IMM-2437 (cutover below).

| File | Applied by | What |
|---|---|---|
| `files-broker.yaml` | CI (`deploy-dev`, patch only, as its own identity) and an admin once (create) | The Deployment: 1 replica, Recreate, non-root 10001, read-only root, capabilities dropped, seccomp RuntimeDefault, no token, 50m/64Mi requests and 500m/256Mi limits, probes on `/healthz`, `HUDDLE_FILES_TOKEN` from Secret `huddle-files-token`, claim `huddle-files-root` at `/data`. The image is `huddle-go-files@sha256:<digest>`, never a tag: the file holds the placeholder `sha256:set-by-pipeline` |
| `files-broker-infra.yaml` | admin | The static NFS PV `huddle-go-agents-files-root` (server 192.168.77.10, path above, ReadWriteMany, Retain, `nfsvers=4.2`, `claimRef` pinned) and its claim `huddle-files-root` (`volumeName` pinned), the ClusterIP Service `huddle-files` (80 to 8081) and the NetworkPolicy `huddle-files-broker` (ingress only from the API's pods in `huddle-go-dev` on TCP 8081, no egress) |
| `files-broker-rbac.yaml` | admin | ServiceAccount `huddle-files-deployer` in `huddle-go-agents`, its service-account token Secret `huddle-files-deployer-token`, and a Role and RoleBinding there: `get` and `patch` on Deployment `huddle-files` and nothing else (no create, list, watch, pods or Secrets). The deployer in `rbac.yaml` has no right in this namespace |
| `agents-policy.yaml` (changed) | admin | The fourth policy, `huddle-go-agents-files-guard`, below |
| `agents-namespace.yaml` (changed) | admin | The quota is 21 pods and 20 harness pods' requests plus the broker's, with no limits totals (IMM-2651). Rollout order (IMM-2655, the reverse of IMM-2651): deploy the api first, then apply it; the LimitRange default memory goes back to 2Gi with the driver's |
| `files-token-agents-sealed.yaml`, `files-token-api-sealed.yaml` | admin, then committed | Secret `huddle-files-token` (key `token`) sealed for `huddle-go-agents` and for `huddle-go-dev`, the same value in both. The API copy is for IMM-2425's client, which `api.yaml` reads as `HUDDLE_FILES_TOKEN` with `optional: true` (IMM-2450), so the API starts before the Secret exists |

**Why a separate identity and digests.** A broker grant to an account a pipeline step can name, or an image taken from a mutable tag, would let a pipeline change what the broker runs, and the admission guard checks the shape of the pod, not what an image contains. So:

- The broker is patched only through the token of `huddle-go-agents/huddle-files-deployer`, an account in a namespace no step can name, held in the Woodpecker secret `huddle_go_files_deployer_token` (see step 7). `huddle-go-deployer` has no right in the agents namespace (`TestOldDeployerHasNoRightInTheAgentsNamespace`).
- The image is always a digest. `build-files` (main push only) reads the digest buildkit pushed from its own metadata and leaves it in the workspace (`.files-image-digest`); `deploy-dev` depends on that step and renders `huddle-go-files@sha256:<digest>`. Prod renders the digest committed in `deploy/prod/files-broker.digest`. The guard accepts only a digest of the pinned repository and refuses a tag.

**The guard (IMM-2424).** The three older policies match only the API's ServiceAccount, and the broker's pod is made by the Deployment controller, so they never see it. `huddle-go-agents-files-guard` matches everyone else creating a pod in `huddle-go-agents` that reaches storage, meaning it has any volume that is not an `emptyDir`, `configMap`, `secret`, `projected` or `downwardAPI` volume (a claim of any name, an inline `nfs`, `hostPath`, `csi` or `iscsi`, a generic ephemeral volume, and any volume type not yet invented). Such a pod must be exactly the broker: its two labels, one container from `192.168.77.10:30500/huddle-go-files` by digest, only the claim `huddle-files-root` (plus emptyDirs), no command, args, `envFrom`, lifecycle hook or exec probe, only the broker's environment variables (the token only from Secret `huddle-files-token`, the root only `/data`; `HUDDLE_FILES_ADDR` is not allowed, so the port stays 8081), the harness pod's hardening and limits, the default ServiceAccount and no token. Pods with only the five free volume kinds are not checked. A patch can still change the digest (to another image in that repository), the limits, the log level and the three tuning variables (`TestFilesGuardAllowsOnlyBenignPatches` lists exactly what passes), which is why only the main-only token can patch. The policy matches pod creation only: `pods/ephemeralcontainers` is a separate resource it does not see, and adding one needs RBAC that only admins hold. The cost is that an admin cannot `kubectl run` a pod with a claim or host path in this namespace without first removing the binding.

**What `deploy-dev` does.** After the API and UI smoke checks, if the Woodpecker secret `huddle_go_files_deployer_token` is in the run and is not the placeholder `unset` (the exact value after trimming whitespace: the owner created the secret with it so that Woodpecker, which resolves every `from_secret` when it compiles a pipeline, can compile the pipeline before step 7; an empty value is the no-secret skip), it builds a kubeconfig from it, checks `kubectl auth whoami` is `huddle-files-deployer`, and runs `get deployment huddle-files`. Only a NotFound (the Deployment does not exist yet) or a Forbidden (this account's RBAC is not installed yet) skips, with exit 0 and a line saying which; any other error fails the step. On `unset` it prints `files broker: huddle_go_files_deployer_token is still the placeholder unset, so the broker deployer is not installed yet; skipping` and exits 0 before it builds a kubeconfig or calls `kubectl`. Otherwise it patches the Deployment with the digest and polls `get` for up to 120 seconds; a rollout that does not finish fails the step, as does a failed `apply`. Until IMM-2425 that was only a `WARNING`; IMM-2425 has since merged the API's client (the files routes and project delete call the broker once `api.yaml` configures it), the Deployment is Recreate (a stuck rollout leaves no broker running), and every not-set-up-yet state (no secret, `unset`, no Deployment, no RBAC) already skips, so a failure only fires once the operator has set the broker up and it is broken.

### Operator runbook (dev), then prod

Run from this directory with an admin kubeconfig. Merging the PR is safe first: while the Woodpecker secret holds the placeholder `unset`, `deploy-dev` skips the broker.

1. Wait for the `main` pipeline of the merge commit (`build-files` pushes the image and prints `Pushed ... huddle-go-files@sha256:<digest>`). Take the digest from that line of the `build-files` log: `DIGEST=sha256:<64 hex>`. A tag lookup is not a source: tags are mutable.
2. On node-a create the folder the volume mounts (it does not exist until a project claim has been made in this namespace): `sudo install -d -m 0755 /data/k8s-nfs/huddle-go-agents`. Also confirm the `nfs` export `/data/k8s-nfs` covers the nodes (`exportfs -v` on node-a).

   **Then set the group ACL (required, IMM-2561).** csi-driver-nfs makes every project folder `root:root 0755` (it chmods only when the StorageClass sets `mountPermissions` and never chowns), so without this the broker (uid and gid 10001) gets EACCES on every write, which shows as 403 `permission denied`. The ACL is host state outside the repo, so it is an owner step, run on node-a with sudo (dry run first, then `--yes`):

   ```sh
   sudo scripts/owner/huddle-files-host-setup.sh --acl-ns huddle-go-agents
   sudo scripts/owner/huddle-files-host-setup.sh --acl-ns huddle-go-agents --yes
   ```

   It sets `g:huddle-files:rwx` on the folder and as the default ACL, so folders the provisioner creates later inherit it, and the group's rwx also covers deleting a project's folder. Keep the folder itself at 0755 plus the ACL. Check both:

   ```sh
   getfacl /data/k8s-nfs/huddle-go-agents | grep default:group:huddle-files   # default:group:huddle-files:rwx
   getfacl /data/k8s-nfs/huddle-go-agents/project-<project-id>-files | grep group:huddle-files   # group:huddle-files:rwx, mask::rwx
   ```

   A project folder made before the ACL keeps its old entries (the default only applies to new ones): the same script's recursive step fixes it, or delete and recreate the claim.
3. Quota, the broker's identity and RBAC, and the policy, in this order (the policy before the Deployment):

   ```sh
   kubectl apply -f agents-namespace.yaml -f files-broker-rbac.yaml -f agents-policy.yaml
   kubectl get validatingadmissionpolicy huddle-go-agents-files-guard
   kubectl -n huddle-go-agents get secret huddle-files-deployer-token   # the controller fills in its token
   ```

4. The volume, claim, Service and NetworkPolicy:

   ```sh
   sh ../../scripts/render-deploy.sh files-broker-infra.yaml | kubectl apply -f -
   kubectl get pv huddle-go-agents-files-root              # Bound
   kubectl -n huddle-go-agents get pvc huddle-files-root   # Bound
   ```

5. Seal the broker's token, one value for both namespaces. The value only ever exists in the shell variable and the pipes; commit the two files with a header comment (date, that the controller unsealed them) and apply them:

   ```sh
   TOKEN=$(openssl rand -hex 32)
   for pair in agents:huddle-go-agents api:huddle-go-dev; do
     kubectl create secret generic huddle-files-token -n "${pair#*:}" \
       --from-literal=token="$TOKEN" --dry-run=client -o yaml \
     | kubeseal --controller-namespace kube-system \
         --controller-name sealed-secrets-controller -o yaml \
     > "files-token-${pair%%:*}-sealed.yaml"
   done
   unset TOKEN
   kubectl apply -f files-token-agents-sealed.yaml -f files-token-api-sealed.yaml
   kubectl -n huddle-go-agents get secret huddle-files-token   # the controller unsealed it
   ```

   **The API wiring (IMM-2450).** `api.yaml` already sets `HUDDLE_FILES_BROKER_URL` (`http://huddle-files.huddle-go-agents.svc.cluster.local`, the Service's port 80 to the broker's 8081) and reads `HUDDLE_FILES_TOKEN` from this Secret's `token` key in `huddle-go-dev` with `optional: true`. Until the Secret exists the API starts anyway, logs a warning, leaves the broker disabled, and every files route and `project_path` attachment answers 503. Environment variables from a Secret are read when a pod starts, so after the apply above the running API pod does not see it. Restart it: an admin runs `kubectl -n huddle-go-dev rollout restart deployment/huddle-go-api && kubectl -n huddle-go-dev rollout status deployment/huddle-go-api --timeout=120s`, or it happens on the next push to `main` (`deploy-dev` applies a new image tag, which rolls the pods). (A restart drops open sessions' connections; warm harness pods are not affected.) Check the log line `project files broker is enabled` (and no `files broker stays disabled` warning), then open a project's Files tab.

6. Create the Deployment, rendered with the digest from step 1, and wait:

   ```sh
   sh ../../scripts/render-deploy.sh files-broker.yaml | sed "s#sha256:set-by-pipeline#$DIGEST#" | kubectl apply -f -
   kubectl -n huddle-go-agents rollout status deployment/huddle-files --timeout=120s
   kubectl -n huddle-go-agents get deployment huddle-files -o jsonpath='{.spec.template.spec.containers[0].image}'   # ...@sha256:...
   ```

7. Put the broker deployer's token into the Woodpecker secret `huddle_go_files_deployer_token`, which already exists with the placeholder value `unset` (created by the owner on 2026-11-19, with its event set and no image filter). PATCH replaces only the value, so the event stays as created. The token goes from the cluster to Woodpecker through pipes only: it is never an argument, a variable or in shell history. `$WP_TOKEN` is your own Woodpecker API token (already in your environment, not typed here); repo 9 is `andrewmyhre/huddle`:

   ```sh
   kubectl -n huddle-go-agents get secret huddle-files-deployer-token -o jsonpath='{.data.token}' \
   | base64 -d \
   | jq -Rs '{value: .}' \
   | curl -sS -X PATCH -H "Authorization: Bearer $WP_TOKEN" -H 'Content-Type: application/json' \
       -d @- http://192.168.77.10:30491/api/repos/9/secrets/huddle_go_files_deployer_token
   ```

   The secret is limited to the `push` event. It has no image filter: Woodpecker applies image filters only to plugin steps, and `deploy-dev` is a `commands` step, so a filter makes the pipeline fail to compile (`secret ... is only allowed to be used by plugins`, pipeline 992). To rotate it later, run the same command again. To turn the broker step off again, PATCH the value back to `unset`. In the Woodpecker UI: Repository, Secrets, edit `huddle_go_files_deployer_token` (event Push only, no image; leave the event as it is) and paste the value from `kubectl ... | base64 -d` over `unset`. Residual: a push-event pipeline reads its config from the pushed commit, so anyone who can push a branch to this repository could write a pipeline that asks for this secret; Woodpecker's event filter cannot say "main only". The prod secret does not have the problem (manual events only).
8. Check the broker deployer's reach, and that the old deployer has none here:

   ```sh
   BD=system:serviceaccount:huddle-go-agents:huddle-files-deployer
   kubectl auth can-i get deployment/huddle-files -n huddle-go-agents --as=$BD      # yes
   kubectl auth can-i patch deployment/huddle-files -n huddle-go-agents --as=$BD    # yes
   kubectl auth can-i create deployments -n huddle-go-agents --as=$BD               # no
   kubectl auth can-i patch deployment/other -n huddle-go-agents --as=$BD           # no
   kubectl auth can-i get pods -n huddle-go-agents --as=$BD                         # no
   kubectl auth can-i get secrets -n huddle-go-agents --as=$BD                      # no
   OLD=system:serviceaccount:huddle-go-dev:huddle-go-deployer
   kubectl auth can-i get deployment/huddle-files -n huddle-go-agents --as=$OLD     # no
   kubectl auth can-i patch deployment/huddle-files -n huddle-go-agents --as=$OLD   # no
   ```

   Then the next push to `main` runs the broker part of `deploy-dev`: its log must show `files broker: huddle-files rolled out`.
9. Check the broker's isolation. A throwaway pod wearing the API's label (so the NetworkPolicy admits it); `/healthz` needs no token:

   ```sh
   kubectl -n huddle-go-dev run files-probe --rm -i --restart=Never \
     --labels=app.kubernetes.io/name=huddle-go-api --image=curlimages/curl -- \
     curl -s --max-time 5 http://huddle-files.huddle-go-agents.svc.cluster.local/healthz   # ok
   ```

   A request to the same URL from any other pod (a harness pod, a pod in another namespace) must time out.
10. **Verify the file owner, after the cutover below.** Resolved 2026-11-21 (IMM-2561), observed on the prod host: the `nfs` class makes each project folder `root:root 0755`, and with the step 2 ACL in place a new folder (for example `project-37a2fa50...-files`) inherits `group:huddle-files:rwx` with `mask::rwx`, and a 580-file import then wrote through the broker without error. Dev has the same setup; run the check below once on it. Until the files claims move to `nfs` the harness writes to its own volume, not to this export, so this check has to wait for the cutover's first dev launch. The broker and the harness pods both run as uid and gid 10001 (`docs/files-broker.md`, "Durability, ownership and modes"), so on paper each owns what the other creates; the folder csi-driver-nfs creates is `root:root 0755` and only the ACL lets 10001 in. A write that answers 403 now leaves a broker log line, `files write refused: the project folder is not writable by the broker ...`, with `folder_uid`, `folder_gid`, `folder_mode` and `broker_uid`: it means the namespace folder is missing its default ACL. On the first dev run of an agent that writes a file, list it through the broker. The token never appears in the command: the pod reads it from the API namespace's copy of the Secret as an environment variable (substitute a real project id):

    ```sh
    kubectl -n huddle-go-dev run files-probe --rm -i --restart=Never \
      --labels=app.kubernetes.io/name=huddle-go-api --image=curlimages/curl \
      --overrides='{"spec":{"containers":[{"name":"files-probe","image":"curlimages/curl",
        "command":["sh","-c","curl -s --max-time 5 -H \"Authorization: Bearer $TOKEN\" \"http://huddle-files.huddle-go-agents.svc.cluster.local/v1/projects/<project-id>/list?path=\""],
        "env":[{"name":"TOKEN","valueFrom":{"secretKeyRef":{"name":"huddle-files-token","key":"token"}}}]}]}}'
    ```

    The harness's file must be listed, and its `/content` must download. If the list is empty or 404, compare `ls -ln /data/k8s-nfs/huddle-go-agents/project-<project-id>-files` on node-a with uid 10001 and report it on IMM-2423; do not widen modes by hand.

### The cutover (dev done in IMM-2437)

Dev cutover (IMM-2437): `api.yaml` now sets `HUDDLE_VOLUMES_FILES_STORAGE_CLASS=nfs` and `HUDDLE_VOLUMES_FILES_ACCESS_MODE=ReadWriteMany`, and `pipeline_deploy_test.go` pins them. Merging deploys dev at once, and a project whose existing `fast` claim mismatches fails to launch until its claim is deleted. So after the deploy, the owner deletes each old files claim: list them with `kubectl -n huddle-go-agents get pvc -l huddle-go/project -o name | grep -- '-files$'` (the claims carry the label `huddle-go/project=<id>`), then `kubectl -n huddle-go-agents delete pvc project-<id>-files` for each (safe: huddle-go data is disposable). Then run step 10 on the first dev launch that writes a file. Prod is deliberately left on `fast` and ReadWriteOnce until its broker runs (the "Differences from dev" table in `deploy/prod/README.md`); its cutover and deletes are in that file.

## Deploy by digest (IMM-2444, owner steps)

**What this closes.** Deploys name images by digest, not by tag, and the dev deployer is an account no pipeline step names. Before, the dev deployer was `woodpecker/huddle-go-deployer`, and prod deployed the mutable tag `:<commit sha>`. Now:

- **Digests, not tags.** `build-api`, `build-ui` and `build-harness-claude`
  (main push only) read the digest buildkit pushed from its own metadata and
  leave it in the workspace (`.api-image-digest`, `.ui-image-digest`,
  `.harness-image-digest`). `deploy-dev` renders
  `huddle-go-api@sha256:<digest>`, `huddle-go-ui@sha256:<digest>` and the API's
  `HUDDLE_LAB_CLAUDE_IMAGE` (`huddle-go-harness-claude@sha256:<digest>`) and,
  from the registry (each `huddle-go-harness-<type>:main` that
  huddle-containers pushed, resolved to its digest, one `type=reference` pair
  per type, IMM-3053 and IMM-3091), `HUDDLE_RUNTIME_KUBERNETES_TYPE_IMAGES`; the
  ConfigMap records it as `types` for `deploy-prod`. For this release only the
  API reads it, once, to carry each typed catalog entry's deploy digest into
  its stored reference (IMM-3109, `docs/harness-images.md`). huddle-containers
  pushes each type as the floating `huddle-go-harness-<type>:main`:
  a catalog entry is named for the tag and an Admin moves its digest with
  Update to latest. The
  Deployments name digests, so a re-pushed tag changes nothing. (The runtime
  driver's `HUDDLE_RUNTIME_KUBERNETES_IMAGE_REPO` is only an allow-list of
  repositories and is not an image to pull.)
- **A deployer no step can name.** `huddle-go-deployer` now lives in
  `huddle-go-dev`; a step can only name accounts in `woodpecker`. `deploy-dev`
  runs as the namespace default and authenticates with the deployer's token
  from the Woodpecker secret `huddle_go_deployer_token`, which must be limited
  to the **push** event, so a pull request's pipeline is never given it.
  `kubectl auth whoami` must say `huddle-go-deployer` or the step fails. No step
  in the pipeline names a ServiceAccount (`TestNoStepNamesAServiceAccount`),
  and only `deploy-dev` reads the token (`TestDeployerTokensNeverReachAPullRequest`).
- **Prod deploys the digests dev recorded.** After the rollout and smoke
  checks pass, `deploy-dev` patches ConfigMap `huddle-go-image-digests` with
  the commit and the three digests. `deploy-prod` deploys that record, the
  latest build that reached dev (IMM-2827), whatever commit the manual run was
  started on: it refuses only a missing record or one whose commit is not an
  ancestor of the run's commit, checks that commit out for the manifests,
  checks the registry holds each digest and renders by digest. A newer commit
  whose build or dev rollout failed, or is still running, is skipped, not
  deployed. **How far to trust the record.** It is only as
  trustworthy as the dev deployer token, the one credential that can write it
  (the writer Role binds only the dev deployer). That token can be read by the
  agent ServiceAccounts with cluster-wide Secret access, and it is given to any
  push-event pipeline, which includes a branch push whose `.woodpecker.yml`
  asks for it. Anyone who gets it can write a record naming an image they
  pushed to the registry; a person firing a manual prod run
  would then deploy it. So this closes the pull-request path and the
  mutable-tag path; it does **not** prove prod runs what `main` built.
  The stronger options are in the PR #377 "Owner decision needed" section.
- **The normal path deploys only the latest recorded commit.** The record
  holds one commit, and `deploy-prod` deploys that one, so a manual run
  started on any later commit of `main` deploys the last build that reached
  dev (`scripts/prod-select-build.sh` logs how far behind it is). It refuses
  a record older than what prod runs (annotation `huddle-go/commit` on the
  prod `huddle-go-api` Deployment) unless the manual variable `DEPLOY_COMMIT`
  names it, so re-running an old `main` push pipeline here cannot quietly
  roll prod back. An older commit goes back by re-recording it and firing
  `deploy-prod` with `DEPLOY_COMMIT`, or by the hand runbook in
  `deploy/prod/README.md` ("Rolling back").

**Order matters, and the merge must wait for steps 1 to 4.** Woodpecker
resolves every `from_secret` when it compiles a pipeline, so if this change
merges before `huddle_go_deployer_token` exists, the whole `main` pipeline
fails to compile (as happened to pipeline 926 for the broker's secret, #229).
With the secret present but empty or `unset`, `deploy-dev` fails on purpose
(it is the only way the app reaches dev). Applying step 2 also moves the
RoleBinding off the old account, so a `main` push between step 2 and the merge
cannot deploy to dev: do steps 1 to 4 together, then merge.

1. Apply the guard first, so the account never exists without it:

   ```sh
   kubectl apply -f deploy/dev/dev-deployer-guard-policy.yaml
   ```

2. Create the new deployer, its token Secret and the digest record:

   ```sh
   kubectl apply -f deploy/dev/rbac.yaml            # ServiceAccount, Role and RoleBinding in huddle-go-dev
   kubectl apply -f deploy/dev/deployer-token.yaml  # the controller fills in the token
   kubectl apply -f deploy/dev/image-digests.yaml   # the empty record, and who may write and read it
   ```

3. Create the Woodpecker secret `huddle_go_deployer_token`, **events: push
   only**, no image filter (a filter fails to compile for a `commands` step).
   The token goes from the cluster to Woodpecker through pipes only; never an
   argument, a variable or shell history. `$WP_TOKEN` is your own Woodpecker
   API token; repo 9 is `andrewmyhre/huddle`:

   ```sh
   kubectl -n huddle-go-dev get secret huddle-go-deployer-token -o jsonpath='{.data.token}' \
   | base64 -d \
   | jq -Rs '{name: "huddle_go_deployer_token", events: ["push"], value: .}' \
   | curl -sS -X POST -H "Authorization: Bearer $WP_TOKEN" -H 'Content-Type: application/json' \
       -d @- http://192.168.77.10:30491/api/repos/9/secrets
   ```

   To rotate it: `kubectl delete -f deploy/dev/deployer-token.yaml && kubectl apply -f deploy/dev/deployer-token.yaml`
   (the old token stops working at once), then PATCH the secret's value the
   same way as the broker's (step 7 of "Files broker"). Residual, as for the
   broker's dev secret: a push-event pipeline reads its config from the pushed
   commit, so anyone who can push a branch to this repository could write a
   pipeline that asks for this secret; Woodpecker's event filter cannot say
   "main only". A pull request's pipeline cannot.

4. Verify before merging:

   ```sh
   AS=system:serviceaccount:huddle-go-dev:huddle-go-deployer
   kubectl auth can-i patch deployment/huddle-go-api -n huddle-go-dev --as=$AS                       # yes
   kubectl auth can-i patch configmap/huddle-go-image-digests -n huddle-go-dev --as=$AS              # yes
   kubectl auth can-i create configmaps -n huddle-go-dev --as=$AS                                    # no
   kubectl auth can-i get secrets -n huddle-go-dev --as=$AS                                          # no
   kubectl auth can-i get configmap/huddle-go-image-digests -n huddle-go-dev \
     --as=system:serviceaccount:huddle-go-prod:huddle-go-prod-deployer                               # yes
   kubectl auth can-i patch configmap/huddle-go-image-digests -n huddle-go-dev \
     --as=system:serviceaccount:huddle-go-prod:huddle-go-prod-deployer                               # no
   kubectl -n huddle-go-dev run guardtest --image=alpine --restart=Never --dry-run=server \
     --overrides='{"spec":{"serviceAccountName":"huddle-go-deployer"}}'
   # Error ... huddle-go-dev-deployer-guard ... no pod may run as ServiceAccount huddle-go-deployer
   ```

   Then merge. Its `main` pipeline's `deploy-dev` log must show
   `auth: kubectl is system:serviceaccount:huddle-go-dev:huddle-go-deployer`,
   the smoke checks, and `digests: recorded <sha> in configmap huddle-go-image-digests`:

   ```sh
   kubectl -n huddle-go-dev get configmap huddle-go-image-digests -o jsonpath='{.data}'   # commit, api, ui, harness
   kubectl -n huddle-go-dev get deploy huddle-go-api huddle-go-ui -o jsonpath='{range .items[*]}{.spec.template.spec.containers[0].image}{"\n"}{end}'   # both @sha256:
   ```

5. After that run is green, delete the old nameable account (its rights
   already ended in step 2, when the RoleBinding moved; the guard refuses its
   pods regardless):

   ```sh
   kubectl -n woodpecker delete serviceaccount huddle-go-deployer
   ```

6. Prod needs no new secret: its `huddle_go_prod_deployer_token` is unchanged,
   and `image-digests.yaml` (step 2) is what lets it read the record. Re-run
   `deploy/prod/README.md`'s step 7 checks if you like. The first manual
   `deploy-prod` after this refuses until a `main` push has deployed to dev and
   recorded its commit; that is expected.

**Rolling this change back** (revert the PR, and put the cluster back first,
because the reverted `deploy-dev` names ServiceAccount
`woodpecker/huddle-go-deployer` and reads no token). In this order:

```sh
# 1. The guard refuses any pod running as huddle-go-deployer in huddle-go-dev
#    and woodpecker, so the reverted step's pods would be refused. Delete it.
kubectl delete validatingadmissionpolicybinding huddle-go-dev-deployer-guard
kubectl delete validatingadmissionpolicy huddle-go-dev-deployer-guard
# 2. Recreate the old account and point the RoleBinding back at it.
git show <merge>^:deploy/dev/rbac.yaml | kubectl apply -f -   # SA in woodpecker, Role, RoleBinding with the woodpecker subject
kubectl -n huddle-go-dev get rolebinding huddle-go-deployer -o jsonpath='{.subjects}'   # must name woodpecker/huddle-go-deployer
# 3. Optional: remove the new account, token and record.
kubectl -n huddle-go-dev delete secret huddle-go-deployer-token --ignore-not-found
kubectl -n huddle-go-dev delete configmap huddle-go-image-digests --ignore-not-found
kubectl -n huddle-go-dev delete serviceaccount huddle-go-deployer --ignore-not-found   # the NEW one, in huddle-go-dev
```

then merge the revert, which restores the tag placeholders
(`huddle-go-api:set-by-pipeline`, `huddle-go-ui:set-by-pipeline`, the harness
image) in `api.yaml` and `ui.yaml` and the tag render in `deploy-dev` and
`deploy-prod`. Step 2 applies the old file from before the merge and leaves the new
`huddle-go-dev/huddle-go-deployer` in place until step 3 deletes it. If the RoleBinding still names the new
account, `deploy-dev` of the reverted pipeline cannot deploy. Or fix forward.

**Residuals and what is not covered.** Kept in the maintainers' private notes, not in this repository. The harness images the runtime driver starts for project and organization catalog entries are already by digest
(`agents-policy.yaml`). The files broker's prod digest is still the committed
pin in `deploy/prod/files-broker.digest`.

## Re-applying a manifest

`api.yaml` and `ui.yaml` carry the placeholder digest, so a plain
`kubectl apply -f api.yaml` takes the API down. Re-apply them only through the
render in step 3, or let the next merge to `main` do it.

## What `serve` needs

`serve` connects to Redis (sign-in attempts and sessions) and to Postgres,
applying the goose migrations at startup before it builds the Casbin
enforcer. Either being down stops the pod starting, so `deploy-dev`'s
`/health` check fails rather than serving a half-working API. Google sign-in
reads `client-id` and `client-secret` from `huddle-go-google-oauth`. With a
database configured, `serve` also refuses to start unless
`HUDDLE_CREDENTIALS_KEY` (from `huddle-go-credentials-key`) is 32 bytes of
base64. With `HUDDLE_VOLUMES_ENABLED=true` it also needs the in-cluster
ServiceAccount token (it refuses to start outside a cluster) and valid sizes.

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
kubectl --kubeconfig <admin kubeconfig> -n huddle-go-dev apply -f deploy/dev/ingress-upload.yaml
kubectl --kubeconfig <admin kubeconfig> -n huddle-go-dev get ingress huddle-go-files-upload
```

The deployer's RBAC (`rbac.yaml`) must be applied first so that the deployer
may patch it: `kubectl auth can-i patch ingress/huddle-go-files-upload -n huddle-go-dev --as=system:serviceaccount:huddle-go-dev:huddle-go-deployer`
should say yes.

**`use-regex` is per host, not per Ingress.** ingress-nginx applies the
annotation to every path of the host across all Ingresses, so the main
Ingress `huddle-go` (`/api`, `/auth` Prefix, `/health` Exact, `/` Prefix) is
also matched as regular expressions once this one exists. None of those four
paths holds a regex metacharacter (`TestUploadIngress` pins that), so they
keep matching what they matched, with two differences to know about: a Prefix
path becomes a plain regex prefix, so `/api` also matches `/apiary` (segment
boundaries are no longer respected), and matching is case-insensitive, so
`/API/v1/me` reaches the API.
`/files/` (IMM-2447, the link form of a project file) is the one Prefix path
there that ends in a slash, so that as a regex prefix it matches `/files/...`
only and never `/filesystem...`; the bare `/files` goes to the UI, which has no
such route (`files` is a reserved slug). The deployer already patches Ingress
`huddle-go`, so this needs no admin step. Neither is reachable harm here (the UI has no
`/api*` routes and the API's own router is case-sensitive, so it 404s). This
is taken from the ingress-nginx documentation and not checked against the
running controller: after the first apply, check `/`, `/health` and
`/api/v1/me` still answer as before.

## The ServiceAccount tradeoff

Since IMM-2444 the deployer is not nameable by a step: it lives in
`huddle-go-dev`, and `deploy-dev` uses its token. The note below is the
history of why that was needed, and the reach the token still carries.

On Woodpecker v3.14.1 any step in any repo on this server can set
`backend_options.kubernetes.serviceAccountName`, and nothing restricts the
name by repo or event (`pipeline/backend/kubernetes/pod.go` copies it into the
pod spec unconditionally). So a pull-request pipeline could deliberately run
as the old `woodpecker/huddle-go-deployer`. What it would get is the Role above,
in a dev namespace: patch the two app Deployments, their Services and the
Ingress, and create any Deployment, Service or Ingress (`create` cannot be
limited by `resourceNames`). The widest of those is creating an Ingress, which
could claim paths on any hostname this ingress-nginx serves, not only
`huddle-dev`. Patching the pod template does let such a step run any image
with the `dev-services` passwords in its environment, so treat those as
dev-only credentials. The token is what to protect now: it must reach only
the push-event `deploy-dev` step.

The API's own identity extends this chain. A pipeline running as
`huddle-go-deployer` can create (or patch `huddle-go-api` into) a Deployment
whose pods run as ServiceAccount `huddle-go-api`, and so act with its
PersistentVolumeClaim rights. RBAC cannot narrow those rights to project
claims, because the names are per project. `api-pvc-policy.yaml` does:
`huddle-go-api` may create or delete only claims named
`project-<uuid>-files` or `project-<uuid>-sessions` that carry the matching
`huddle-go/project` label, checked against the stored claim on delete. So
the chain reaches project claims, not Postgres's `postgres-data`. That is no
new exposure on its own: the deployer could already create a Deployment
that mounts `postgres-data` and wipes it, which is the accepted existing
exposure above.

### Provider egress admission tightened (IMM-2487, owner step)

`agents-policy.yaml` (changed): the provider-egress branch of `huddle-go-api-harness-netpols` now refuses CGNAT (`100.64.0.0/10`), benchmarking (`198.18.0.0/15`), `192.0.0.0/24`, multicast and reserved blocks, and any IPv6 block outside `2000::/3` (so every spelling of an IPv4-mapped address). Not applied by the merge. Apply it, then check the type check is clean:

```sh
sh ../../scripts/render-deploy.sh agents-policy.yaml | kubectl apply -f -
kubectl get validatingadmissionpolicy huddle-go-api-harness-netpols -o jsonpath='{.status.typeChecking}'   # no expressionWarnings
```

To undo: re-apply the previous `agents-policy.yaml`.

### Updating a session NetworkPolicy (dev, IMM-2770, owner step)

A live network-rule change (IMM-2767) reads a session's NetworkPolicy and replaces it, so the API needs `get` and `update` on networkpolicies and admission must judge the update. Two files change, both applied by an admin, **in this order**: with the RBAC first, an UPDATE would be unchecked.

| File | What |
|---|---|
| `agents-policy.yaml` (changed) | `huddle-go-api-harness-netpols` also matches UPDATE and judges the new object exactly as a create; an update must also start from a harness-labelled policy |
| `agents-rbac.yaml` (changed) | `get` and `update` added on networkpolicies in `huddle-go-agents` |

```sh
sh ../../scripts/render-deploy.sh agents-policy.yaml | kubectl apply -f -
kubectl get validatingadmissionpolicy huddle-go-api-harness-netpols -o jsonpath='{.status.typeChecking}'   # no expressionWarnings
kubectl apply -f agents-rbac.yaml
kubectl auth can-i get networkpolicies -n huddle-go-agents --as=system:serviceaccount:huddle-go-dev:huddle-go-api      # yes
kubectl auth can-i update networkpolicies -n huddle-go-agents --as=system:serviceaccount:huddle-go-dev:huddle-go-api   # yes
```

The API asks RBAC for `get` and `update` on networkpolicies **once, at startup** (`Driver.CheckPolicyAccess`, IMM-2771), so applying the Role changes nothing until the API restarts. After `kubectl apply -f agents-rbac.yaml`, restart the API (or wait for the next deploy) and look for the log line `live egress changes are on`; `live egress changes are off: ...` names the verb that is still denied. A revocation later fails safe: the running API keeps trying, an update that is refused leaves the session's old policy (a narrowing that cannot be applied stops that session), and the next start finds the verb denied and turns live updates off, with the old restart-to-apply behaviour.

To undo: re-apply the previous `agents-rbac.yaml` first, then the previous `agents-policy.yaml`.

## Invitation email: the SES Secret (IMM-2690, owner action)

`api.yaml` sets `HUDDLE_PUBLIC_URL` and `HUDDLE_SES_REGION` (`us-east-1`: change it if the SES account is elsewhere) and reads the credential from Secret `huddle-go-ses-invitations` in `huddle-go-dev`, keys `access-key-id` and `secret-access-key`, with `optional: true`. Until the Secret exists the API starts and invitations show "Email not configured". It is `ses-invitations-sealed.yaml` in this folder (IAM user `email-sender`, group `emailer`, `ses:SendEmail`; applied 2026-12-02, IMM-2690). To rotate, reseal both keys the same way and apply, then restart the API (`kubectl -n huddle-go-dev rollout restart deployment/huddle-go-api`), since environment variables are read at start. Check the log line `invitation emails are on`. See `docs/organizations.md`, "Invitation email".
