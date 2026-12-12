# Install huddle in your own cluster

This page is for a homelab operator who has never seen huddle. It takes a
Kubernetes cluster with nothing on it to a running huddle, using two Helm
charts from this repository. ArgoCD is optional; plain `helm install` is the
supported path and the one this page follows first.

The two charts split on who may apply them:

| chart | what it holds | who installs it |
|---|---|---|
| `charts/huddle-platform` | everything cluster-scoped and everything that defines what an agent may do: the two Namespaces, the admission policies and their bindings, ClusterRoles and bindings, every Role, RoleBinding and ServiceAccount, the agents namespace's quota, limits and network policies, and the files PersistentVolume | a cluster admin |
| `charts/huddle` | the app: api, ui, files broker, postgres, redis and the Ingresses | anyone who may write the app namespace |

The split is deliberate. The platform chart is the agent sandbox. A sync or
install that can write it can widen what agents are allowed to do, so it is
installed by a person who has read the diff. The app chart cannot grant itself
anything: it renders no Role, RoleBinding or ServiceAccount.

## 1. Prerequisites

Each item below was read from the charts, not assumed.

| need | what the charts require |
|---|---|
| Kubernetes 1.30 or newer | The platform chart renders `ValidatingAdmissionPolicy` and `ValidatingAdmissionPolicyBinding` as `admissionregistration.k8s.io/v1`, which is GA from 1.30. The charts set no `kubeVersion`, so Helm will not stop an older cluster for you. |
| Helm 3 | The charts are `apiVersion: v2`. The checks on this page ran with Helm 3.20. |
| A CNI that enforces NetworkPolicy, and Cilium | The agents namespace is deny-all (`default-deny`) and every allowance is a `NetworkPolicy`, so a CNI that ignores NetworkPolicy leaves agents unfenced. The platform chart also renders one `CiliumNetworkPolicy` (`harness-apiserver-egress`, which lets harness pods reach the Kubernetes API server through the `kube-apiserver` entity). There is no switch to leave it out. Without the Cilium CRDs, `helm install huddle-platform` fails on that object with an unknown kind error and installs nothing. Cilium is therefore required today. Running on another CNI is **unverified** and would need that template removed. |
| An image registry the cluster can pull from | The charts build every image reference as `<registry>/<repository>@<digest>`. `registry` is `host:port`. The images are `huddle-go-api`, `huddle-go-ui`, `huddle-go-files`, `huddle-go-harness-claude`, `huddle-go-harness-cli` and one `huddle-go-harness-<type>` per catalog image (`browser`, `coding`, `media`, `ops`). Postgres and Redis come from the public images named in `postgres.image` and `redis.image`. |
| The harness image prefix | The api sets `HUDDLE_RUNTIME_KUBERNETES_IMAGE_PREFIX` to `<registry>/<api.harnessImagePrefix>`. The admission policy hardcodes `<registry>/huddle-go-harness-` for the same thing, and admits a catalog image only if it starts with that prefix, then one lowercase name, then `@sha256:<digest>` (never a tag). Leave `api.harnessImagePrefix` at its default, and push every catalog image as `<registry>/huddle-go-harness-<type>`. Changing the value in the app chart alone makes the policy refuse every catalog pod. |
| StorageClasses | Three names appear. `fast` is Postgres's volume (`postgres.persistence.storageClass`). `longhorn` is also the default class of each project's sessions claim (`api.volumes.sessionsStorageClass`, created ReadWriteMany so the sessions of one project can run on different nodes) and of each session's repository workspace (`api.volumes.repoWorkspaceClass`). `nfs` is the class of each project's files claim (`api.volumes.filesStorageClass`). Only `longhorn` is admitted for a Claude subscription's auth claim (hardcoded in the admission policy); a project's sessions claim, a session's repository workspace and extra project volumes are admitted for the classes in the platform value `admittedStorageClasses` (default `[longhorn, nfs]`, see "Admitting another volume class"); the files claim is admitted in any class. The sessions and repository workspace classes (`api.volumes.sessionsStorageClass`, `api.volumes.repoWorkspaceClass`) must name a class: the admission policy refuses a claim with no class, so the api refuses to start when either is empty while volumes are on. `nfs` has reclaim policy `Retain`, so choosing it for sessions or repos leaves the released PersistentVolume and its data behind after a claim is deleted, and an admin must clean it up. Either create classes with these names or change the values, and change the `longhorn` literal in the policy templates if you do not run Longhorn. The files claim must be ReadWriteMany. |
| An NFS server for the files volume | The platform chart renders one static PersistentVolume, `<agentsNamespace>-files-root`: 1Ti label (NFS enforces no quota), ReadWriteMany, reclaim policy `Retain`, mount options `nfsvers=4.2,hard,noatime`, server `hostIP`, path `<nfsRoot>/<agentsNamespace>`. It is pinned to the claim `huddle-files-root` in the agents namespace. That folder must exist and be writable on the NFS server before the files broker starts, and the broker runs as uid and gid 10001. |
| An ingress controller | Both Ingresses use `ingress.className` (default `nginx`) and nginx annotations (`use-regex`, body size and timeout limits). The platform's admission policy also treats the namespace `ingress-nginx` as one agents may never reach. The chart renders no `tls:` block, so terminate TLS in front of the controller (a tunnel or load balancer), or add TLS yourself. Google sign-in needs an https redirect URI. |
| A public hostname | `host`, for example `huddle.example.com`, resolving to the ingress controller. |
| Google OAuth | A Google Cloud OAuth client of type Web application. Its authorized redirect URI is `https://<host>/auth/google/callback` (`api.googleRedirectPath`). Its client id and secret go in a Secret (section 2). `adminSub`, the first Admin, is the Google account ID (the `sub` claim) of the person who signs in first. |
| Network facts | `hostIP` is the control host: the Kubernetes API server endpoint and the NFS server. `nodeCIDRs` is every node's address as a `/32`. `providerIP` is the private model provider (llama-swap on TCP 9100), or any address you accept never being reachable. |
| A model provider | huddle talks to model providers you configure in the UI after sign-in. The chart's `providerIP` only opens the private provider's egress rule. |

Nothing in either chart creates a StorageClass, a registry, an ingress
controller or Cilium.

## 2. Secrets to create first

Secrets stay out of both charts. The charts only name them, and the pods read
them with `secretKeyRef`. You create them yourself (with `kubectl create
secret`, a SealedSecret, or Vault); never put real values in a values file.

The names below are the defaults in `values.yaml`. Rename any of them with the
matching `secrets.*.name` value. Create every Secret in the namespace shown,
which does not exist until the platform chart is installed (section 3), so
install the platform chart first.

| Secret (default name) | Namespace | Keys | What it holds | Needed |
|---|---|---|---|---|
| `dev-services` (`secrets.services.name`) | app namespace | `postgres-password`, `redis-password` | The Postgres password for the in-cluster database and the Redis password. The api, the postgres Deployment and the redis Deployment all read them. Set a different name (for example `huddle-services`), as the dev default is not a good name. | always |
| `huddle-go-google-oauth` | app namespace | `client-id`, `client-secret` | The Google OAuth client. | always |
| `huddle-go-credentials-key` | app namespace | `key` | The AES-256-GCM key that encrypts stored credentials (provider keys, project secrets), as the base64 of exactly 32 random bytes (`openssl rand -base64 32`). The api refuses to start with any other length (`secretbox: key must be 32 bytes`); a 32-character hex string is only 24 bytes once decoded. Generate it once and keep a copy: losing it makes every stored credential unreadable. | always |
| `huddle-files-token` | agents namespace **and** app namespace | `token` | A shared bearer token. The files broker (in the agents namespace) requires it; the api (in the app namespace) reads it with `optional: true`. Create it in both namespaces with the same value. | always, to use project files |
| `huddle-go-ses-invitations` | app namespace | `access-key-id`, `secret-access-key` | AWS SES credentials for invitation email. | optional |
| `huddle-go-github-app` | app namespace | `config`, `secrets` | GitHub App integration settings. | optional |

When `postgres.enabled` or `redis.enabled` is false, the same keys of the
`secrets.services` Secret still supply the password for the external server.

A placeholder-only example (no real values; run it after section 3 step 1):

```sh
kubectl -n huddle create secret generic huddle-services \
  --from-literal=postgres-password="$(openssl rand -hex 24)" \
  --from-literal=redis-password="$(openssl rand -hex 24)"
kubectl -n huddle create secret generic huddle-go-google-oauth \
  --from-literal=client-id='<google-client-id>' \
  --from-literal=client-secret='<google-client-secret>'
kubectl -n huddle create secret generic huddle-go-credentials-key \
  --from-literal=key="$(openssl rand -base64 32)"
TOKEN="$(openssl rand -hex 24)"
kubectl -n huddle create secret generic huddle-files-token --from-literal=token="$TOKEN"
kubectl -n huddle-agents create secret generic huddle-files-token --from-literal=token="$TOKEN"
```

## 3. Install

### Which chart version to use

Every image is a digest. In the source tree the digest values are the
placeholder `sha256:set-by-pipeline`, which is not a real image. Only a chart
version published by this repository's CI has the real digests as its default
values (IMM-3121, versioned `<major>.<minor>.<pipeline>` in an OCI registry),
so a version with no overrides runs exactly the images that were built with it.
Install a published version. If you install from a git checkout instead, set
every digest yourself: `api.image.digest`, `ui.image.digest`,
`filesBroker.image.digest`, `harnessClaude.image.digest`,
`harnessCli.image.digest` and each entry of `catalogImages`.

Replace `<chart>` below with `charts/huddle-platform` or a published
reference, such as `oci://<your-registry>/charts/huddle-platform --version
<version>`.

### Step 1: the platform chart (a cluster admin)

Create a values file, `platform.yaml`. Every value here is required in
practice, but **the platform chart has no `required` checks** (only an empty
`nodeCIDRs` fails the render). Leaving `registry`, `hostIP`, `providerIP` or
`policyPrefix` empty renders silently wrong policies, and leaving
`appNamespace`, `agentsNamespace` or `filesGuardName`
empty renders objects with empty names. `helm template` and `helm lint` will not
warn you, so check the values by eye before installing.

The Kubernetes API server port is fixed at 6443: the api's egress setting
(`HUDDLE_RUNTIME_KUBERNETES_APISERVER_EGRESS`, `<hostIP>/32:6443`), the
`CiliumNetworkPolicy` port and the admission policy's check on `hostIP` all
assume it. If your API server listens elsewhere, harness pods cannot reach it
and admission refuses the egress rule the api builds. There is no value to
change it; the templates would need editing.

```yaml
registry: registry.example.com:5000
hostIP: 192.168.77.10          # API server endpoint and NFS server
providerIP: 192.168.77.11      # private model provider
nodeCIDRs:                     # every node, as /32
  - 192.168.77.10/32
  - 192.168.77.21/32
appNamespace: huddle
agentsNamespace: huddle-agents
policyPrefix: huddle-api       # prefix of every cluster-scoped policy and role name
filesGuardName: huddle-agents-files-guard
```

```sh
helm install huddle-platform <chart> -f platform.yaml \
  -n huddle-platform --create-namespace
```

The release namespace (`huddle-platform` above) only holds Helm's release
record. The chart renders the app and agents Namespaces itself.

Then create the Secrets from section 2, and the NFS folder
(`<nfsRoot>/<agentsNamespace>`, default `/data/k8s-nfs/huddle-agents`).

### Step 2: the app chart

Create `app.yaml`. These are the seven deploy-time facts that are empty by
default (the render fails and names the missing one: `registry`, `hostIP`,
`providerIP`, `nodeCIDRs`, `adminSub`, `attachmentOrigins`, `host`), plus the
names that must agree with the platform chart:

```yaml
registry: registry.example.com:5000
hostIP: 192.168.77.10
providerIP: 192.168.77.11
nodeCIDRs:
  - 192.168.77.10/32
  - 192.168.77.21/32
adminSub: "100000000000000000001"      # first Admin's Google account ID
attachmentOrigins:                     # origins the attachment store is served from
  - https://files.example.com
host: huddle.example.com
agentsNamespace: huddle-agents         # must equal the platform chart's
secrets:
  services: { name: huddle-services }
```

```sh
helm install huddle <chart> -f app.yaml -n huddle
```

The release namespace is the app namespace and must equal the platform chart's
`appNamespace`. Use the same `registry`, `hostIP`, `providerIP`, `nodeCIDRs`
and `agentsNamespace` in both files: the platform's admission policies and the
app's api settings each check the other.

`attachmentOrigins` is a required, non-empty list. If you have no separate
attachment store, set it to your own public origin (`https://<host>`).

### Postgres, Redis and the files broker: in cluster or external

Each of the three has an `enabled` switch, default true, that renders it in
the chart. Set it false to use one you already run. When a switch is false the
chart renders none of that component and the api uses the `external` block,
not the `api.*` override:

| component | `enabled: true` (default) | `enabled: false` |
|---|---|---|
| Postgres | The api connects to `postgres.<app namespace>.svc.cluster.local:5432` unless `api.database.host` is set. The user and database name come from `api.database.user` and `api.database.name` (keep them equal to `postgres.user` and `postgres.database`). `sslmode` is `disable`. | The api uses `postgres.external.{host,port,database,user,sslmode}` and **ignores `api.database.*`**. `postgres.external.host` is required. The password is the `postgres-password` key of the `secrets.services` Secret. |
| Redis | The api uses `redis.<app namespace>.svc.cluster.local:6379` unless `api.redis.addr` is set. | The api uses `redis.external.addr` (`host:port`, required) and **ignores `api.redis.addr`**. The password is the `redis-password` key of the `secrets.services` Secret. |
| Files broker | The api uses `http://huddle-files.<agentsNamespace>.svc.cluster.local` unless `api.filesBrokerURL` is set. | The api uses `filesBroker.external.url` (required) and **ignores `api.filesBrokerURL`**. The broker's bearer token is still the `token` key of the `secrets.filesToken` Secret. |

So the precedence, high to low, is: the `external` block when the component is
disabled; otherwise the `api.*` override when set; otherwise the in-cluster
default.

### Upgrade order and the version gate

Always upgrade the platform chart first, then the app chart. The platform chart
(0.4.0) stamps its version on every object it installs (the label
`huddle-go/platform-version`) and records it in ConfigMap `huddle-go-platform`,
key `version`, in the app namespace. The app chart's `platform.minVersion`
(default `0.4.0`) names the oldest platform it accepts. Versions are plain
`MAJOR.MINOR.PATCH`: no `v` prefix, pre-release or build metadata.

The gate works in two places:

- **At `helm install` or `helm upgrade` of the app chart**, a Helm `lookup`
  reads the ConfigMap and fails the render if the platform is older than
  `platform.minVersion`. `lookup` answers only against a real cluster, so under
  `helm template` and under Argo it is skipped and the api's check is the guard.
- **At api start**, the api reads the same ConfigMap and exits if it is missing,
  unreadable, malformed or too old. It retries the read for about a minute on
  transient API errors, but fails at once on NotFound, Forbidden, Unauthorized,
  a malformed version or a version that is too old. The too-old message reads:

  ```
  the app needs huddle-platform <min> or newer but the cluster has <found>: apply the newer platform: helm upgrade huddle-platform <chart> -n <app namespace>, or sync the huddle-platform Application in Argo
  ```

  A missing ConfigMap gives the same message with "could not be read" and the
  error in place of "the cluster has".

If the api will not start after an upgrade, read its log for that message and
run the platform upgrade it names:

```sh
helm upgrade huddle-platform <chart> -f platform.yaml -n huddle-platform
helm upgrade huddle <chart> -f app.yaml -n huddle
```

### Ordering inside the platform chart (IMM-3126)

The chart's own comments say an admission policy must exist before the RBAC it
guards, so there is never a moment when an account has rights its policy does not
yet constrain. How that holds depends on the installer:

- **ArgoCD.** The `ValidatingAdmissionPolicy` and `ValidatingAdmissionPolicyBinding`
  objects carry `argocd.argoproj.io/sync-wave: "-1"`. Argo applies a lower wave
  first and waits for it to be healthy, so the policies and their bindings land
  before the Roles, RoleBindings and ClusterRoles (wave 0). Argo's default kind
  order alone would not do this: it puts unknown kinds such as the admission
  policies after the RBAC kinds.
- **Plain `helm install` or `helm upgrade`.** Helm applies the kinds in its own
  fixed order, which also puts the admission policies after the RBAC, and it
  ignores `sync-wave`. On a **first install** there is therefore a short window,
  inside the one install, in which the Roles exist and their policies do not yet.
  It is harmless when you follow the order on this page: the app chart is not
  installed yet, so no pod runs as the API's ServiceAccount and nothing can use
  the rights. Do not install the app chart until the platform install has
  finished. On an **upgrade** that adds rights, the same window applies to the
  changed objects: the new right is live for the moment before the changed policy
  is. If that matters to you, apply the changed policies first with
  `helm template huddle-platform <chart> -f platform.yaml` and `kubectl apply`
  of just the admission policy and binding objects, then run the upgrade.

The platform chart also marks both Namespaces and the files PersistentVolume
with `argocd.argoproj.io/sync-options: Prune=false,Delete=false`, so an Argo
prune or delete of the platform Application never removes them or the files
volume. The
chart's own notes on the gate are in [charts/huddle/README.md](../charts/huddle/README.md).

### What this page does not prove

Every command and values example here was checked with `helm lint` and `helm
template` against the charts. A real install on a fresh cluster is not part of
this page; it is covered by the kind job that IMM-3121 adds to CI.

## 4. Optional: ArgoCD

Argo is how the maintainers run huddle, not a requirement. The setup is two
AppProjects and two Applications per environment.

| AppProject | Allows | Sync |
|---|---|---|
| `huddle` | Namespaced kinds only, and none of Role, RoleBinding or ServiceAccount. No cluster-scoped kind. Destinations limited to the huddle namespaces. | Automatic |
| `huddle-platform` | Admin-owned. Exactly the cluster kinds the platform chart renders (Namespace, PersistentVolume, ClusterRole, ClusterRoleBinding, ValidatingAdmissionPolicy, ValidatingAdmissionPolicyBinding) and the namespaced kinds it renders (Role, RoleBinding, ServiceAccount, ConfigMap, ResourceQuota, LimitRange, NetworkPolicy, CiliumNetworkPolicy). | Manual |

Why two projects. A namespaced automatic sync that can write its own Role or
RoleBinding can grant itself anything in its namespaces, so the `huddle` project
blacklists those kinds. Everything that widens the agent sandbox is in the
platform chart, under a project whose Applications have no `automated` block,
so a person reads the diff and clicks Sync. A new kind in the platform chart
fails the sync with "not permitted in project" until someone adds it to the
project on purpose.

Trimmed example manifests (replace the placeholders; keep the project and
Application namespaces as `argocd`):

```yaml
apiVersion: argoproj.io/v1alpha1
kind: AppProject
metadata:
  name: huddle
  namespace: argocd
spec:
  description: "huddle app chart: api, ui, files broker, postgres, redis, ingress"
  sourceRepos:
    - <your-registry>/charts
  destinations:
    - { server: https://kubernetes.default.svc, namespace: huddle }
    - { server: https://kubernetes.default.svc, namespace: huddle-agents }
  clusterResourceWhitelist: []
  namespaceResourceBlacklist:
    - { group: rbac.authorization.k8s.io, kind: Role }
    - { group: rbac.authorization.k8s.io, kind: RoleBinding }
    - { group: "", kind: ServiceAccount }
---
apiVersion: argoproj.io/v1alpha1
kind: AppProject
metadata:
  name: huddle-platform
  namespace: argocd
spec:
  description: "huddle platform chart: admin-owned, manual sync"
  sourceRepos:
    - <your-registry>/charts
  destinations:
    - { server: https://kubernetes.default.svc, namespace: huddle }
    - { server: https://kubernetes.default.svc, namespace: huddle-agents }
  clusterResourceWhitelist:
    - { group: "", kind: Namespace }
    - { group: "", kind: PersistentVolume }
    - { group: rbac.authorization.k8s.io, kind: ClusterRole }
    - { group: rbac.authorization.k8s.io, kind: ClusterRoleBinding }
    - { group: admissionregistration.k8s.io, kind: ValidatingAdmissionPolicy }
    - { group: admissionregistration.k8s.io, kind: ValidatingAdmissionPolicyBinding }
  namespaceResourceWhitelist:
    - { group: rbac.authorization.k8s.io, kind: Role }
    - { group: rbac.authorization.k8s.io, kind: RoleBinding }
    - { group: "", kind: ServiceAccount }
    - { group: "", kind: ConfigMap }
    - { group: "", kind: ResourceQuota }
    - { group: "", kind: LimitRange }
    - { group: networking.k8s.io, kind: NetworkPolicy }
    - { group: cilium.io, kind: CiliumNetworkPolicy }
```

```yaml
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: huddle-platform
  namespace: argocd
spec:
  project: huddle-platform
  source:
    repoURL: <your-registry>/charts
    chart: huddle-platform
    targetRevision: "<exact chart version>"   # one exact version, never a range
    helm:
      releaseName: huddle-platform
      valuesObject:
        registry: <registry host:port>
        hostIP: <control host address>
        providerIP: <provider address>
        nodeCIDRs: [<node address>/32]
        appNamespace: huddle
        agentsNamespace: huddle-agents
        policyPrefix: huddle-api
        filesGuardName: huddle-agents-files-guard
  destination:
    server: https://kubernetes.default.svc
    namespace: huddle
  syncPolicy:
    syncOptions: [CreateNamespace=false, ServerSideApply=true]   # no automated block
---
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: huddle
  namespace: argocd
spec:
  project: huddle
  source:
    repoURL: <your-registry>/charts
    chart: huddle
    targetRevision: "<exact chart version>"
    helm:
      releaseName: huddle
      valuesObject:      # no image digests: the chart version carries them
        registry: <registry host:port>
        hostIP: <control host address>
        providerIP: <provider address>
        nodeCIDRs: [<node address>/32]
        adminSub: "<google account id>"
        attachmentOrigins: [https://<attachment origin>]
        host: <public hostname>
        agentsNamespace: huddle-agents
        secrets:
          services: { name: huddle-services }
  destination:
    server: https://kubernetes.default.svc
    namespace: huddle
  syncPolicy:
    automated: { prune: true, selfHeal: true }
    syncOptions: [CreateNamespace=false, ApplyOutOfSyncOnly=true, ServerSideApply=true]
```

Pin one exact chart version in each Application, so moving an environment is
one reviewed change. Sync the platform Application first and the app after it.
Do not use `Replace=true`: it would delete and recreate objects, and for the
Postgres volume that is data loss. Leave no finalizer on the Applications, so
deleting one does not cascade-delete the live volumes.

## 5. Values reference

Every key of each chart's `values.yaml` is listed. A Go test
(`install_docs_test.go`) fails if a key is added to a `values.yaml` and not to
these tables. `*.resources` keys are one entry each (`requests` and `limits`
maps of `cpu` and `memory`). The `<env>` values files
(`values-dev.yaml`, `values-prod.yaml`) hold only the maintainers' environment
differences and are not needed for an install.

### Values reference: huddle-platform

| value | default | meaning |
|---|---|---|
| `registry` | empty | Image registry `host:port`. The admission policies admit only images under it (harness pods and the files broker). |
| `hostIP` | empty | The control host: Kubernetes API server endpoint and NFS server of the files volume. |
| `providerIP` | empty | The private model provider, TCP 9100. The one private egress a harness pod may have. |
| `nodeCIDRs` | `[]` | Every node's address as a `/32`. Part of the egress hard floor. Required, non-empty. |
| `nfsRoot` | `/data/k8s-nfs` | NFS export root on `hostIP`. The files volume mounts `<nfsRoot>/<agentsNamespace>`. |
| `appNamespace` | empty | Namespace of the api, ui and database. Rendered by this chart. |
| `agentsNamespace` | empty | Namespace of harness pods and the files broker. Rendered by this chart. |
| `policyPrefix` | empty | Prefix of every cluster-scoped policy and role name. |
| `filesGuardName` | empty | Name of the files guard policy. |
| `providerEndpointLabel` | `llama-swap` | How the netpols policy's message names the provider. |
| `admittedStorageClasses` | `[longhorn, nfs]` | The platform cap: the StorageClasses a project's sessions claim (`project-<uuid>-sessions`), a session's repository workspace (`session-<uuid>-repos`) and an extra project volume (`project-<uuid>-vol-<name>`) may use, checked on CREATE only. The files claim (any class) and the Claude auth claim (`longhorn`) keep their own rules. Both claim admission policies allow exactly these, and the list is published in the `huddle-go-platform` ConfigMap (also under the old key `projectVolumeClasses` for one release) so the API can mark a class admitted and refuse a volumes config that names any other. Replaces `projectVolumeClasses` (default `[longhorn]`). `nfs` is admitted by default but retains volumes: a sessions or repos claim on `nfs` leaves its released PV and data behind when the claim is deleted. |

#### Admitting another volume class

To let projects use a StorageClass outside the default `[longhorn, nfs]` for sessions, repository workspaces and extra volumes (the Volumes integration):

1. Add the class to `admittedStorageClasses` in the platform values, for example `[longhorn, nfs, fast]`, and sync the platform (`helm upgrade huddle-platform`, or the `huddle-platform` Argo Application). A prod deploy carries it.
2. Add the class to the app chart value `api.volumes.extraStorageClasses` (default `longhorn,nfs`, the API's `HUDDLE_VOLUMES_EXTRA_STORAGE_CLASSES`) so the API offers it.
3. List it in the Volumes integration's global config (`classes`).

The admin's class list (`GET /api/v1/admin/integrations/volumes/storage-classes`) shows every class the cluster has and whether the platform admits it. A volumes config that names a class the platform does not admit is refused with a 422 that names the class. Against a platform older than this value, the API cannot read the list and takes only `longhorn` as admitted, and says so in the reason. The API's ServiceAccount also needs `list` on `storageclasses` for the full list (granted by the platform chart); without it the list shows only the classes named in `HUDDLE_VOLUMES_EXTRA_STORAGE_CLASSES`.

### Values reference: huddle

| value | default | meaning |
|---|---|---|
| `registry` | empty | Image registry `host:port`. Required. |
| `hostIP` | empty | The control host, the API server endpoint. Required. |
| `nodeCIDRs` | `[]` | Every node as a `/32`. Required, non-empty. Becomes the egress floor with `api.egressFloorCIDRs`. |
| `providerIP` | empty | The private model provider. Required. |
| `adminSub` | empty | The first Admin's Google account ID. Required. |
| `attachmentOrigins` | `[]` | Origins of the attachment store. Required, non-empty. |
| `host` | empty | The public hostname. Required. |
| `platform.minVersion` | `0.4.0` | Oldest `huddle-platform` chart version this app accepts, plain `MAJOR.MINOR.PATCH`. Passed to the api as `HUDDLE_PLATFORM_MIN_VERSION` and checked by a Helm `lookup`. |
| `agentsNamespace` | `huddle-go-agents` | Namespace of harness pods and the files broker. Must equal the platform chart's. |
| `environment` | empty | Names the install (`dev`, `prod`): becomes the `huddle-go/env` label on every agent pod, next to the always-set `huddle-go/type=agent`. A label value; empty leaves `huddle-go/env` off. |
| `api.image.repository` | `huddle-go-api` | Image path under `registry`. |
| `api.image.digest` | `sha256:set-by-pipeline` | Image digest. A placeholder in the source tree; real in a published chart version. |
| `api.commit` | empty | If set, stamped as the Deployment annotation `huddle-go/commit`. |
| `api.replicas` | `1` | Api replica count. |
| `api.serviceAccountName` | `huddle-go-api` | The api's ServiceAccount, rendered by the platform chart. |
| `api.logLevel` | `info` | Api log level. |
| `api.database.host` | empty | Overrides the in-cluster Postgres host. Ignored when `postgres.enabled` is false. |
| `api.database.user` | `huddle` | Database user. Ignored when `postgres.enabled` is false. |
| `api.database.name` | `huddle` | Database name. Ignored when `postgres.enabled` is false. |
| `api.redis.addr` | empty | Overrides the in-cluster Redis `host:port`. Ignored when `redis.enabled` is false. |
| `api.hubPort` | `9090` | Port harness pods use to reach the api. |
| `api.googleRedirectPath` | `/auth/google/callback` | Path of the Google redirect URI, on `host`. |
| `api.mcpOAuthCallbackPath` | `/api/v1/mcp/oauth/callback` | Path of the MCP OAuth callback. |
| `api.filesBrokerURL` | empty | Overrides the in-cluster broker URL. Ignored when `filesBroker.enabled` is false. |
| `api.volumes.enabled` | `"true"` | Whether project volumes are provisioned. |
| `api.volumes.filesStorageClass` | `nfs` | StorageClass of project files claims. |
| `api.volumes.filesAccessMode` | `ReadWriteMany` | Access mode of those claims. |
| `api.volumes.filesSize` | `5Gi` | Size of each project's files claim. |
| `api.volumes.sessionsStorageClass` | `longhorn` | StorageClass of each project's sessions claim. |
| `api.volumes.sessionsAccessMode` | `ReadWriteMany` | Access mode of those claims (`ReadWriteOnce` is allowed). Immutable on a claim: see "Session and project volume storage class" in `docs/deploy-config.md` to replace existing ones. |
| `api.volumes.repoWorkspaceClass` | `longhorn` | Default StorageClass of each session's repository workspace. |
| `api.volumes.repoWorkspaceSize` | `10Gi` | Default size of each session's repository workspace. |
| `api.volumes.extraStorageClasses` | `longhorn,nfs` | Storage classes a project may pick for an extra volume (`HUDDLE_VOLUMES_EXTRA_STORAGE_CLASSES`); empty offers none. A class must also be admitted by the platform and listed in the global Volumes `classes`. Stopgap until IMM-3281. |
| `api.volumes.sessionsSize` | `1Gi` | Size of each session's volume. |
| `api.harnessImagePrefix` | `huddle-go-harness-` | Prefix of the harness image repositories. Keep the default: the platform policy hardcodes it. |
| `api.imageRegistryScheme` | `http` | `http` or `https`, how the api talks to the registry to resolve digests. |
| `api.providerEgress` | `160.79.104.0/23:443` | The external provider egress a harness pod may have, `cidr:port`. |
| `api.privateProviderPort` | `9100` | Port of the private provider at `providerIP`. |
| `api.agentMemoryRequest` | empty | Memory request of every agent container, a quantity such as `3Gi`; also a floor under an image's own request (never above its limit). Empty keeps the driver default (`512Mi`). Env `HUDDLE_RUNTIME_KUBERNETES_MEMORY_REQUEST` (IMM-3205). |
| `api.agentPreferredNodes` | empty | Preferred (never required) node affinity for agent and login pods: `key Operator v1,v2` terms separated by `;` (operators `In`, `NotIn`, `Exists`, `DoesNotExist`), for example `node.immutablesoftware.dev/class NotIn laptop`. A bad term refuses API startup. Empty sets no affinity. Env `HUDDLE_RUNTIME_KUBERNETES_PREFERRED_NODES` (IMM-3205). |
| `api.egressDiscovery` | `"true"` | Whether the api lists namespaces and Services for per-project egress rules. |
| `api.egressFloorCIDRs` | `10.0.0.0/8,10.96.0.0/12,172.16.0.0/12` | The base of the egress floor; `nodeCIDRs` are appended. |
| `api.attachmentPrivateCIDRs` | `10.96.0.0/12` | Private ranges attachment URLs may resolve to. |
| `api.personalOrgBackfill` | `"false"` | Whether to backfill a personal organization for existing users at start. |
| `api.sesRegion` | `us-east-1` | AWS SES region for invitation email. |
| `api.memoryLimitGo` | `200MiB` | Go runtime soft memory limit; keep below the container limit. |
| `api.resources` | requests 50m, 64Mi; limits 500m, 256Mi | Api container resources. |
| `postgres.enabled` | `true` | Render Postgres. False uses `postgres.external`. |
| `postgres.image` | `postgres:18.6-alpine` | Postgres image. |
| `postgres.user` | `huddle` | Database user created at first start. |
| `postgres.database` | `huddle` | Database created at first start. |
| `postgres.persistence.storageClass` | `fast` | StorageClass of the claim `postgres-data`. |
| `postgres.persistence.size` | `5Gi` | Size of that claim. |
| `postgres.resources` | requests 100m, 256Mi; limits 1, 1Gi | Postgres container resources. |
| `postgres.external.host` | empty | External Postgres host. Required when disabled. |
| `postgres.external.port` | `5432` | External port. |
| `postgres.external.database` | `huddle` | External database name. |
| `postgres.external.user` | `huddle` | External user. |
| `postgres.external.sslmode` | `disable` | `sslmode` in the connection string. |
| `redis.enabled` | `true` | Render Redis. False uses `redis.external`. |
| `redis.image` | `redis:8.10-alpine` | Redis image. |
| `redis.resources` | requests 50m, 64Mi; limits 500m, 256Mi | Redis container resources. |
| `redis.external.addr` | empty | External Redis `host:port`. Required when disabled. |
| `filesBroker.enabled` | `true` | Render the files broker in the agents namespace. False uses `filesBroker.external`. |
| `filesBroker.image.repository` | `huddle-go-files` | Broker image path under `registry`. |
| `filesBroker.image.digest` | `sha256:set-by-pipeline` | Broker image digest. |
| `filesBroker.logLevel` | `info` | Broker log level. |
| `filesBroker.storage` | `1Ti` | Claim size label; NFS enforces no quota. |
| `filesBroker.volumeName` | empty | PersistentVolume the claim names. Empty means `<agentsNamespace>-files-root`, the one the platform chart renders. |
| `filesBroker.resources` | requests 50m, 64Mi; limits 500m, 256Mi | Broker container resources. |
| `filesBroker.external.url` | empty | URL of an existing broker. Required when disabled. |
| `ui.image.repository` | `huddle-go-ui` | UI image path under `registry`. |
| `ui.image.digest` | `sha256:set-by-pipeline` | UI image digest. |
| `ui.replicas` | `1` | UI replica count. |
| `ui.resources` | requests 10m, 16Mi; limits 200m, 64Mi | UI container resources. |
| `harnessClaude.image.repository` | `huddle-go-harness-claude` | The Claude harness image path under `registry`. |
| `harnessClaude.image.digest` | `sha256:set-by-pipeline` | Its digest. |
| `harnessCli.image.repository` | `huddle-go-harness-cli` | The harness CLI image copied into catalog image pods. |
| `harnessCli.image.digest` | `sha256:set-by-pipeline` | Its digest. An empty digest drops the setting, and then a catalog image cannot launch. |
| `catalogImages` | four entries: browser, coding, media, ops, each with the placeholder digest | The catalog images, each `{ name, digest }`, rendered as `name=<registry>/<harnessImagePrefix><name>@<digest>`. An empty list leaves none. |
| `secrets.services.name` | `dev-services` | Secret with `postgres-password` and `redis-password`. |
| `secrets.googleOAuth.name` | `huddle-go-google-oauth` | Secret with `client-id` and `client-secret`. |
| `secrets.credentialsKey.name` | `huddle-go-credentials-key` | Secret with `key`. |
| `secrets.ses.name` | `huddle-go-ses-invitations` | Optional Secret with `access-key-id` and `secret-access-key`. |
| `secrets.filesToken.name` | `huddle-files-token` | Secret with `token`, in the app and agents namespaces. |
| `secrets.githubApp.name` | `huddle-go-github-app` | Optional Secret with `config` and `secrets`. |
| `ingress.className` | `nginx` | IngressClass of both Ingresses. |
| `ingress.upload.enabled` | `true` | Render the second Ingress with larger limits for file upload and zip download paths. |
| `ingress.upload.maxBodySize` | `26m` | Body size limit on those paths. |
| `ingress.upload.timeoutSeconds` | `450` | Read and send timeout on those paths. |
