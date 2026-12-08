# ADR 0002: Per-project egress and secrets

> Note (IMM-2199): this ADR was written when sessions were called conversations, and keeps that word as a record. The current docs say session (`docs/sessions.md`).

Status: Accepted 2026-11-19. The owner accepted every recommendation except D1 and D6's egress half. D1 was revised twice and extended the same day: in-cluster targets are discovered by the API, reachable only through a per-project allow-list an Organization Admin sets, hideable by a label, and bounded by a hard floor (section 3.1 is the final design). Decisions recorded in section 10. Decision record IMM-2460, parent epic IMM-2458.

Every claim about the code was read on `main` at `45cbacd` and cites a symbol, not a line. Anything not measured is marked **unverified**.

## 1. The problem

A project's harness pod reaches cluster DNS, the hub, the model providers and nothing else, and it holds no secret but the provider's credential and its hub token. The motivating case is the owner's old `media` project (IMM-2457): its agent calls Tv, Movies, Lidarr, Seerr and Jellyfin in the `media` namespace with their API keys. That cannot work today, for two reasons:

- **Egress.** `kube.Driver.NetworkPolicy` builds only four rule kinds: kube-dns on 53, the hub peer, the operator's provider blocks (`Options.Providers`, `Options.PrivateProviders`) and the launch's own provider addresses (`runtime.Spec.ProviderEgress`, resolved by `server.LaunchEgress.Endpoints`). The namespace's `default-deny` policy (`deploy/dev/agents-namespace.yaml`) drops everything else.
- **Secrets.** `runtime.Spec.Env` is the only way a value reaches the pod (`kube.Driver.Secret` copies it into the per-launch Secret, the pod reads it by `envFrom`). The server fills it from the provider (`labPlan.env`) and the conversation (`sessionRunner.launchSession`). There is no project secret store and no route.

This ADR settles both designs and what each implementation issue does.

## 2. What exists, measured

| mechanism | where | what it means here |
|---|---|---|
| Per-launch NetworkPolicy, owner-referenced to the pod | `kube.Driver.NetworkPolicy`, `kube.Driver.Start` | the place a new egress rule goes; a running session's policy is updated in place (`Driver.UpdatePolicy`, IMM-2771) |
| ipBlock rules only for providers | `kube.Endpoint` doc comment | "an ipBlock does not match pods under Cilium, so an in-cluster provider would need a pod/namespace selector rule, which the driver does not build" |
| Per-launch provider egress, resolved at launch | `server.LaunchEgress`, `LaunchEgressMax` = 16, wired in `wiring.buildStores` when `cfg.KubeLaunchEgress` | the existing pattern for "hostname to /32 at launch", with its stated limit: the pod resolves the name itself, nothing re-resolves |
| Operator private hosts | `kube.PrivateHostCIDR`, `HUDDLE_RUNTIME_KUBERNETES_PRIVATE_PROVIDER_EGRESS`, `validateLaunchEgress` | a private address passes only if the operator's list names the same address and port |
| NetworkPolicy admission | `huddle-go-api-harness-netpols` in `deploy/dev/agents-policy.yaml` (prod mirror pinned by `TestProdMirrorsDev`) | every egress rule must be one of a closed set of shapes, each with exactly one peer (four when this was measured on 2026-11-19; IMM-2462, IMM-2486, IMM-2761 and IMM-2762 added the in-cluster Service, internet, whole-namespace, whole-cluster and custom CIDR shapes, nine now); the two selector shapes are pinned to the literal kube-dns and hub labels, and, until IMM-2762 widened it (section 3.2 amendment), the only private ipBlock admitted was the literal `192.168.77.11/32` on 9100. **Any in-cluster peer other than DNS and the hub is refused today**, so egress needs an admission change an admin applies |
| Pod admission | `huddle-go-api-harness-pods` | constrains image, volumes (no `secret` volumes), security context, scheduling. It does **not** constrain a harness container's `env` or `envFrom` (the only `envFrom` check is the files broker's, in `huddle-go-agents-files-guard`) |
| Agents RBAC | `deploy/dev/agents-rbac.yaml` | secrets `create, delete` only, no `get`, `list`, `update` or `patch`, so the API cannot read a Secret back or change one in place |
| Credential encryption at rest | `secretbox.Box` (AES-256-GCM, fresh nonce, the owning row's id as additional data), key `HUDDLE_CREDENTIALS_KEY` from SealedSecret `huddle-go-credentials-key`, checked in `checkStartup` | providers' `credential_ciphertext` is sealed with it (`ProviderAPI.sealCredential`) and opened only to use it |
| Write-only credentials | `ProviderAPI`: `credential` is `writeOnly`, responses carry `credential_set` only | the shape to copy for secrets |
| Secrets in the role graph | `roles.SecretsManager` ("Secrets: Create, Patch, Delete"), `server.Secrets` resource, inherited by Project Manager; `docs/roles.md`: "No role can read secret values - this is intentional" | the permission design already exists; no route uses it yet |
| Redaction in the harness | `secretValues` in `harnesses/claude/src/env.ts` | redacts the hub token and every env value whose **name** matches `SECRET_NAME` (prefix `ANTHROPIC_`, `GITHUB_`, `GH_`, `AWS_`; suffix `_TOKEN`, `_KEY`, `_SECRET`, `_PASSWORD`, `_PASSWD`, `_CREDENTIAL(S)`) and is at least 8 characters |
| Redaction in the server | `newLabScrubber(p.secret)` on `conversationRun.scrub` (now `sessionRun.scrub`) | scrubs the provider credential only |
| Audit | none | no audit table; the `rbac` log scope (`docs/logging.md`) records each allow and deny, not what changed |

The media services, read from `/path/to/homelab/k8s-apps` (manifests, not the live cluster):

| service | Service port | how it runs | consequence |
|---|---|---|---|
| Tv | 8989 | bjw-s app-template, ClusterIP | selectable: the rule copies the Service's own selector, so nobody has to read pod labels |
| Movies | 7878 | app-template, ClusterIP | as Tv |
| Lidarr | 8686 | app-template, ClusterIP | as Tv |
| Seerr | 5055, `targetPort: http` = containerPort 5055 | plain Deployment, pods `app.kubernetes.io/name=seerr` | pod selector rule |
| Jellyfin | 8096 | `hostNetwork: true` (`jellyfin-values.yaml`) | discovered but not selectable, see 3.3 |

No NetworkPolicy appears in the `media` manifests, so the receiving side should accept the traffic; **unverified** against the live namespace.

## 3. Egress rule shape

A Kubernetes NetworkPolicy names pods (by namespace and labels) or IP blocks, and ports. It cannot name a Service or a hostname. Two facts follow:

- **Ports are the pod's port**, not the Service's. Under Cilium the policy is applied after the Service address is translated to a backend, so the rule must carry the container port (`targetPort`), and an ipBlock on a ClusterIP (the addresses the media CLAUDE.md lists) matches nothing. **Unverified** on this cluster by probe; consistent with the `kube.Endpoint` comment.
- **Every new peer needs admission.** `huddle-go-api-harness-netpols` refuses any selector peer that is not kube-dns or the hub. Whatever the API may build, admission must also admit, and admission is cluster-scoped and applied by an admin. Section 3.1 widens it once, to any namespace outside a small hard floor, so later targets need no admin change.

### 3.1 In-cluster service (D1, revised twice by the owner: discovered, allow-listed per project)

The options considered were: A, a project types namespace, labels and port freely; B, the API discovers Services and copies their selectors; C, an operator catalog admitted as literals. The draft recommended C. The owner chose discovery (B), first bounded by a namespace denylist and then, in his second revision the same day, by a **per-project allow-list**: discovery lists every namespace and Service outside a small hard floor, and **nothing is reachable from a project until an Organization Admin selects it** for that project. Selecting a namespace allows every selectable Service in it, resolved at each launch; selecting a Service allows just that one. Discovery says what exists; it grants nothing.

**What the API reads.** A new ClusterRole `huddle-go-api-egress-discovery` (file `deploy/dev/api-egress-discovery-rbac.yaml`, a ClusterRoleBinding to `huddle-go-dev/huddle-go-api`; prod's mirror binds `huddle-go-prod/huddle-go-api`), applied once by an admin:

| apiGroup | resource | verbs | why |
|---|---|---|---|
| `""` | `services` | `list, watch` | namespace, name, `spec.selector`, `spec.ports`, `spec.type` |
| `discovery.k8s.io` | `endpointslices` | `list, watch` | the numeric target port behind a named `targetPort`, and each backend's address and `nodeName` |
| `""` | `namespaces` | `list, watch` | every namespace, including ones with no Service, and each namespace's labels for the hidden label below |
| `""` | `nodes` | `list, watch` | node addresses, to tell a hostNetwork backend (its address is its node's) from a pod |

No `get` (the informer does not need it), no `pods` (a pod's spec carries its env, which can hold secrets), no `secrets` or `configmaps`, and no write verb. One shared informer per resource in the API, started only when `HUDDLE_RUNTIME_KUBERNETES_EGRESS_DISCOVERY=true` (off by default, so a cloud install opts in).

**What is offered.** The Network tab lists every namespace outside the floor with its Services, one row per Service port as `namespace / service / port`, and a text field that filters the list by namespace or Service name. A namespace row and each Service row can be selected. A row is **selectable** only if all of these hold, otherwise it shows with its reason:

| condition | reason shown when it fails |
|---|---|
| `spec.selector` is non-empty | "has no selector, so no pod rule can name its backends" (manual Endpoints, ExternalName) |
| the port is TCP | "only TCP is supported" |
| the EndpointSlices give one numeric target port for this Service port | "its target port is not resolved (no ready backend) or differs between backends" |
| no backend address equals a node address | "runs on the host network; a pod selector cannot reach it (see 3.3)" |

**What is stored.** `project_egress` rows of kind `namespace` (a namespace name) or `service` (`namespace`, `service`, `service_port` by number), never a selector. **What is built.** At each launch the API turns the project's allow-list into rules from its discovery cache: a `service` row gives one rule, a `namespace` row gives one rule per Service port that is selectable in that namespace at that moment, so a Service added to an allowed namespace is reachable from the next launch. Each rule is `namespaceSelector` `{kubernetes.io/metadata.name: <namespace>}`, `podSelector` the Service's current `spec.selector`, one TCP port, the resolved target port; the ClusterIP never appears (it matches nothing under Cilium). Duplicate rules are merged. At most 64 Service rules per launch; past that, rules are taken in namespace and Service name order and the conversation is warned. A row whose target has vanished, become unselectable or fallen into the floor is left out of that launch and reported once on the conversation; the launch goes ahead. **Recommendation** (open points): the 64 cap, and skip and warn rather than refuse, because one removed Service should not stop every conversation of the project.

A namespace row selects per Service rather than with one namespace-wide rule (a `namespaceSelector` and no `podSelector`), because a namespace-wide rule would also reach pods no Service fronts and every port they listen on, which is more than "every Service in it".

**The hard floor.** A fixed list that is never listed, never selectable, refused by the API at store and at build, and refused by admission whatever the API sends:

- `kube-system`, `kube-public`, `kube-node-lease`;
- every namespace whose name starts `huddle` (owner, 2026-11-19): the old Huddle (`huddle`, `huddle-1812`, `huddle-test`) and the five `huddle-go` namespaces (`huddle-go-dev`, `huddle-go-prod`, `huddle-go-agents`, `huddle-go-prod-agents`, `huddle-go-test`);
- every namespace whose name starts `proj-` (owner, 2026-11-19): the old Huddle's per-project namespaces;
- `registry`, `woodpecker`, `argocd`, `longhorn-system`, `crossplane-system`, `cilium-secrets`, `common-secrets` and `pai` (owner, 2026-11-19), by exact name;
- **`ingress-nginx` (measured by the owner) belongs in the floor.** The ingress controller forwards by Host header to every Ingress in the cluster, so a rule to its pods would reach Services in namespaces nobody allowed, including the Huddle API's own ingress. Allowing it would turn a one-Service allow-list into an every-Ingress allow-list. A project that needs an ingress-only service selects that Service's own namespace instead.

The floor is compiled into the API (`egress.Floor`, exact names, and `egress.FloorPrefixes`, name prefixes; the same in dev and prod) and written as the `variables.floorNamespaces` and `variables.floorPrefixes` literals in admission, which tests a prefix with `startsWith`; a deploy test pins each to the API's and prod to dev. Exact names match exactly, so `pai-media` is not in the floor. Everything else (`buildkit`, `monitoring`, `media` and so on) is listed and is the owner's choice per project. The setting `HUDDLE_RUNTIME_KUBERNETES_EGRESS_DISCOVERY` stays (off by default), so an install opts in to the ClusterRole.

**Hiding a namespace or a Service (owner addition, 2026-11-19).** The label `huddle-go/hidden: "true"`, the same key on a Namespace and on a Service, hides it from discovery. Proposed key, following the `huddle-go/` prefix the driver already uses for `huddle-go/project` and `huddle-go/launch`; any other value, or no label, means visible.

- **Hidden means not listed and not selectable.** A hidden namespace hides every Service in it; a hidden Service hides only itself.
- **An existing allow-list entry pointing at something later hidden is skipped at launch with a warning**, exactly as a vanished target is. A namespace entry expands only to its Services that are not hidden. The entry stays stored, so removing the label restores it at the next launch.
- **Enforced by the API**, in discovery (the listing) and at launch (building rules), from the namespace and Service informers. Admission does not see it.
- **The hard floor applies regardless of labels.** A floor namespace stays unlisted and unselectable whether it carries the label or not, and a `"false"` label does not bring it back.
- **Only the operator can hide.** Labelling a Namespace or a Service needs `patch` or `update` on it, which the API's roles do not grant and no Huddle role confers, so hiding is a cluster action by whoever administers the namespace.

**Hiding is a convenience; the floor is the security boundary.** A label keeps clutter and sensitive names out of the picker, and stops a hidden target being used by mistake, but it is enforced only by the API and anyone who controls a namespace's labels can remove it. Anything that must never be reachable belongs in the floor, which admission also enforces. **It hides Services, not pods**: a rule selects pods by the allowed Service's selector, so a visible Service whose selector is a subset of a hidden Service's selects the hidden Service's pods too, and the agent reaches them on the visible Service's target port.

**Admission.** In `huddle-go-api-harness-netpols` the kube-dns and hub branches stay as they are (both namespaces are in the floor, so they keep their literal branches), and a new branch replaces "only kube-dns and the hub" for every other selector peer:

```cel
(!has(r.to[0].ipBlock) &&
  has(r.to[0].namespaceSelector) && has(r.to[0].namespaceSelector.matchLabels) &&
  !has(r.to[0].namespaceSelector.matchExpressions) &&
  size(r.to[0].namespaceSelector.matchLabels) == 1 &&
  'kubernetes.io/metadata.name' in r.to[0].namespaceSelector.matchLabels &&
  !(r.to[0].namespaceSelector.matchLabels['kubernetes.io/metadata.name'] in variables.floorNamespaces) &&
  has(r.to[0].podSelector) && has(r.to[0].podSelector.matchLabels) &&
  !has(r.to[0].podSelector.matchExpressions) &&
  size(r.to[0].podSelector.matchLabels) >= 1 &&
  size(r.ports) == 1 && r.ports[0].protocol == 'TCP' &&
  type(r.ports[0].port) == int && !has(r.ports[0].endPort))
```

It requires a namespace named exactly, a non-empty pod selector, and one numeric TCP port. Whether `type(...) == int` behaves the same under the untyped binding `deploy_agents_cel_test.go` uses and the server's typed one is **unverified**; the implementer checks both and picks a form that returns false, not an evaluation error, for a named port. Mutants the test must refuse: each floor namespace, two namespace labels, a `matchExpressions`, an empty pod selector, two ports, UDP, a named port, an `endPort`.

**Where the allow-list is enforced.** Admission sees one NetworkPolicy and no project row, so it cannot know a project's allow-list. It enforces the floor and the rule's shape; **the API is the only enforcement point for the allow-list**. That is acceptable, because the API is already trusted for exactly this kind of decision: it creates the pods, chooses which project's claims a pod mounts, and builds each launch's provider egress (`server.LaunchEgress`) the same way, with admission checking only the shape (`docs/harness-runtime-kubernetes.md`: "The isolation comes from the API building each launch's own rule, not from admission"). A compromised API could already start harness pods for any project; after this change it could also point one at any non-floor Service. Admission's job is to keep that compromise out of the cluster's control plane, Huddle's own namespaces and the ingress, and the floor does that. Closing the gap fully would need the allow-list in an object admission can read (a per-project ConfigMap the API cannot write), which costs a second store and an admin step per change, for a single-operator install. Not recommended.

**Amendment, 2026-11-24 (IMM-2761, owner decision).** A namespace row no longer builds one rule per selectable Service port; it builds **one rule**: a `namespaceSelector` on `kubernetes.io/metadata.name`, no `podSelector` and no ports. Reason: the homelab project's permissive allow-list resolved to 75 Service ports, over the 64-rule cap, so 11 were silently unreachable. The cost the owner accepts: a namespace allow reaches every pod in the namespace on every port, including pods no Service fronts, and the Network tab says so in one line. A `service` row is unchanged (one rule per port). A new kind, **`cluster`** ("Whole cluster (except Huddle's own and system namespaces)"), builds one rule: a `namespaceSelector` with `kubernetes.io/metadata.name NotIn [...]` whose list is every exact floor name plus every live namespace that matches a floor prefix (`huddle*`, `proj-*`) or carries the hidden label, read from discovery's cache at each launch (a label selector cannot match a prefix, so the prefixes are expanded per launch). A floor-prefixed namespace created after a launch is therefore reachable from that launch until the next one. The hard floor still applies, and only an Organization Admin can set it, as for any row. Admission admits both shapes: a namespace-only peer outside the floor, and a peer of exactly two expressions on `kubernetes.io/metadata.name`, a `NotIn` whose list holds every exact floor name and every floor-prefixed namespace that exists when the policy is applied (`variables.floorKnownPrefixed`, a literal a deploy test pins to the manifests; **a new `huddle*` or `proj-*` namespace must be added to it**, or a compromised API could omit it), and an `Exists`. **The `Exists` expression is load-bearing**: Cilium adds its "has a namespace" requirement only to an empty selector, so a bare `NotIn` would likely also match identities with no namespace label (the host, remote nodes, the kube-apiserver) and give all-port access to node IPs, the kubelet and the apiserver (unverified on this cluster; the guard costs nothing). The namespace-only peer is safe without it: an exact `matchLabels` match on `kubernetes.io/metadata.name` cannot match an unlabelled identity. Admission cannot check the expansion of live prefix matches beyond that literal; a prefixed namespace made later is the API's alone. The `huddle-go/hidden` label on a **Service** is not honoured under a namespace or cluster row, because those rules select pods, not Services; the label on a **Namespace** still is (that namespace is skipped, and put in the cluster rule's NotIn list). Migration 000045 widens `project_egress`'s kind check. The text above describes the per-port namespace rule the owner replaced.

**Amendment, 2026-11-30 (IMM-2913, IMM-2914, owner decision): the floor is grantable by the global Admin per project; a core is never grantable.** The owner asked that the whole-cluster allow be the whole cluster, or else a way to reach the namespaces it leaves out, such as `kube-system` and the old `huddle`, and chose the second. The floor above stays what discovery lists, what the whole-cluster entry leaves out (its `NotIn` list still names the whole floor, granted or not) and what an Organization Admin's allow-list can name. What changes is that the **global Admin alone** can **grant one project one namespace or Service of the floor**, shown with a warning. A **core** is never grantable, by anyone, and is refused in the API, in the driver and in admission:

- every namespace starting `huddle-go` (Huddle Go itself: its API, Postgres and Redis, and its agents namespaces);
- every namespace starting `proj-` (other projects' sessions);
- `ingress-nginx`: the ingress controller forwards by Host header to every Ingress in the cluster, the Huddle Go API's own included (section 3.1, floor), so a grant of it would reach the core by another door. A read-only sweep on 2026-11-30 found no other floor namespace that proxies into `huddle-go*`: no ExternalName Service exists, and the Ingresses in `argocd`, `longhorn-system` and `woodpecker` route only to their own Services;
- `cilium-secrets` and `common-secrets`.

The old Huddle's namespaces (`huddle`, `huddle-1812`, `huddle-test`, matched by the `huddle` prefix less `huddle-go`) and every other floor name (`kube-system`, `kube-public`, `kube-node-lease`, `registry`, `woodpecker`, `argocd`, `longhorn-system`, `crossplane-system`, `pai`) are the **grantable floor**. The core is `egress.Core` and `egress.CorePrefixes`, with `egress.InCore` and `egress.Grantable`; admission writes it as `variables.coreNamespaces` and `variables.corePrefixes`, pinned to the API's by a deploy test, and prod to dev.

**What is stored and built.** A grant is a `project_egress` row of kind `namespace` or `service` with `floor_grant` true (migration 000069). It is built into each launch as an **ordinary** whole-namespace or Service rule, so the whole-cluster rule is unchanged and a grant is its own extra rule (it is never dropped as covered by the cluster rule, since its namespace is in that rule's `NotIn` list). **Who sets it:** only the global Admin, with a new permission `InstallEgressGrants` held by no one else and by no token, on `/api/v1/admin/egress/floor` (the floor's live namespaces, the core marked and not grantable) and `/api/v1/admin/projects/{targetProjectID}/egress-grants` (list, grant, remove). The project's own egress routes refuse the floor (code `floor`) and refuse to remove a grant (403), so an Organization Admin or a Project Manager cannot grant, change or remove one. **Audited** in the instance's audit (kind `egress_grant`) and the project's (kind `egress`, a `floor ` subject), in one transaction. `session.md` lists a granted Service like any other (IMM-2911).

**Admission.** The namespace-only and Service peer branches of `huddle-go-api-harness-netpols` now refuse a namespace in the **core** instead of the whole floor, so they admit a grant of the grantable floor. **The cost, stated:** admission cannot see a grant, so a compromised API could now send a rule to `kube-system`, `registry`, `woodpecker`, `argocd` or the old `huddle` namespaces, which admission used to refuse. Admission still keeps it out of the core, which holds Huddle Go's own data and every other project's sessions; the rest of the floor is held only by the API and by the Admin's choice, as an Organization Admin's allow-list is. The whole-cluster `NotIn` peer is unchanged: it must still name every exact floor name and every known prefixed namespace. The cluster-scoped policy change is the owner's to apply (`deploy/dev/README.md` and `deploy/prod/README.md`, "Floor grants").

**Amendment, 2026-12-08 (IMM-3114, owner decision, option a): the `cluster` kind is the whole network, with no restrictions.** The owner chose to make the Network tab's whole-cluster entry a true allow-all. The kind keeps its stored name `cluster` (no migration), and the Network tab names it "Whole network (no restrictions)" with a one-line warning that agents can then reach everything, Huddle's own services and the control plane included. **Every existing row widens on the API's next deploy:** each launch (and each running session, on its next policy push, IMM-2771) of a project holding the row gets the allow-all rule. The two 2026-11 amendments above that describe the cluster rule's `NotIn` list, the `Exists` guard, `variables.floorKnownPrefixed` and a grant beside the cluster rule are superseded for this kind; the floor, the core and floor grants are unchanged for every other kind.

- **Who.** Unchanged: `ProjectEgress: Create`, held by the Organization Admin and the Organization Owner only (`roles/roles.go`); a Contributor, a Project Manager, an Organization Manager and every token are refused (403), and `TestProjectEgressOverRealRoles` now adds a `cluster` row for each role. No role needed tightening.
- **The rule.** One `NetworkPolicyEgressRule` with no `to` and no `ports`. Kubernetes defines a missing `to` as every destination and a missing `ports` as every port, so it is the simplest rule that is allow-all by definition, and it is the only one of the candidates that does not depend on how Cilium maps a peer: a `namespaceSelector: {}` peer is pods only (Cilium adds its "has a namespace" requirement to an empty selector, the reason for the old `Exists` guard), and an `ipBlock` of `0.0.0.0/0` and `::/0` would not match the nodes or the kube-apiserver while `policy-cidr-match-mode` is unset (section 12). **Cilium, read from its NetworkPolicy translation and not probed on this cluster:** a rule with no peers is translated to a wildcard L3 selector with no namespace requirement, which matches every security identity: pods in every namespace (`huddle-go*`, `proj-*`, `kube-system` and the rest of the floor included), and the reserved identities `host`, `remote-node`, `kube-apiserver` and `world` (the LAN beyond the nodes and the internet). That it really reaches node addresses, the apiserver and the world on this cluster is **unverified** until the probe in `deploy/dev/README.md` ("Whole network egress on dev") is run. Policies are additive, so the static CiliumNetworkPolicy and the other per-launch rules cannot narrow it; a cluster-wide Cilium deny policy would, and none is known to exist (unverified).
- **What the API builds.** `egress.Resolve` gives one rule `{Cluster: true}` with no except list and drops every other namespace and Service rule as covered, floor grants included. Custom CIDR rules and the internet rule are still built beside it (harmless, they allow less). `session.md` says "the whole network (no restrictions)" and still lists discovery's Services only. The driver (`validateClusterEgress`) refuses a cluster rule carrying anything but its flag.
- **Admission.** `huddle-go-api-harness-netpols` (dev and prod) admits exactly one more spelling: an egress rule with neither `to` nor `ports`. An explicitly empty `to: []` or `ports: []` (the same meaning to Kubernetes), a rule with ports but no peers, an empty peer, an empty namespace selector and the world as an `ipBlock` are refused (`deploy_agents_cel_test.go`). The cluster `NotIn` branch is removed, since nothing emits it, and with it `variables.floorNamespaces`, `variables.floorPrefixes` and `variables.floorKnownPrefixed`, so a new `huddle*` or `proj-*` namespace no longer needs adding to the policy and `HUDDLE_PROJECT_NAMESPACES` is gone from `scripts/render-deploy.sh` and `scripts/owner/apply-agents-policy.sh`. `variables.coreNamespaces` and `variables.corePrefixes` stay for the namespace and Service peers.
- **The cost, stated.** Admission cannot see a project's allow-list, so **a compromised API can now send the allow-all rule for any launch**: the per-shape egress checks remain a guard against the API's mistakes, not against a compromised API. Before, admission kept even a compromised API out of the core (Huddle Go's own namespaces, other projects' sessions, the secret namespaces), the nodes and the apiserver. A project holding the row can reach Huddle Go's API, Postgres and Redis, every other project's sessions, the registry, Woodpecker, ArgoCD, the kubelet and the kube-apiserver on every port, with only those services' own authentication in the way.
- **Finding the projects that hold it:** `SELECT p.id, p.slug, p.name, e.created_by, e.created_at FROM project_egress e JOIN projects p ON p.id = e.project_id WHERE e.kind = 'cluster' ORDER BY e.created_at;`
- **Rollout order.** The policy is cluster-scoped and owner-applied. If the API emits the new rule before the new policy is applied, admission refuses the NetworkPolicy and launches (and live updates) of projects holding the row fail; every other project is unaffected. If the policy is applied first, the old API's `NotIn` rule is refused instead. Either way the window affects only projects with the row; apply the policy right after the deploy that ships it.

### 3.2 CIDR with port

| option | cost |
|---|---|
| A. Any block the operator rule accepts (`externalCIDR`: public, /16 or narrower) | a project editor could open 65,536 public addresses; the operator rule exists because operators are trusted more than project editors |
| **B. Public single hosts only (/32, /128), at most 16 per project, same check as `validateLaunchEgress`** | an IP that rotates must be re-entered |
| C. Private hosts from the operator's list only | already the rule for providers; a project may pick from it, not add to it |

**Recommend B for public addresses and C for private ones.** A private address a project types is refused unless the operator lists it, exactly as `validateLaunchEgress` does today. Admission needs no change for B (it already admits a public /32) and needs one literal per private host for C.

**Amendment, 2026-11-25 (IMM-2762, owner request).** Option B (public single hosts, 16 per project) and C (the operator's private list) are replaced by a custom CIDR entry (kind `cidr`) an Organization Admin sets, because the homelab project's session could not reach Home Assistant at `192.168.77.29:8123` or the router: the LAN was unreachable by design. An entry is a CIDR (IPv4 or IPv6, or one address), a protocol (`tcp`, `udp` or any) and up to 16 ports (none for every port), one `ipBlock` rule each, counted against the 64-rule cap, needing no discovery. **The floor** is what keeps this from being a way around the namespace floor: the special-use blocks plus the cluster's own ranges (pod pool, Service range, `172.16.0.0/12`, every node address, including non-InternalIP interfaces such as docker bridges), the install's setting `HUDDLE_RUNTIME_KUBERNETES_EGRESS_FLOOR_CIDRS`. A CIDR inside a floor block is refused; a CIDR containing floor blocks is **built with them as `except`**, not refused (the issue's recommendation), so `192.168.77.0/24` and `0.0.0.0/0` work. Through a node address a session would reach every NodePort (the registry `:30500`, Woodpecker `:30491`) and the kube API, which is why the nodes are in the floor. The floor is enforced by the API at store and at each launch, by the driver building the rule again, and by admission (`variables.floorCIDRs`, containment as integer arithmetic since CEL here has no CIDR functions); a deploy test pins the admission literal to the API's floor. The floor is configuration, so it also **fails closed on a node being added**: at each launch the API reads discovery's Node InternalIP and ExternalIP addresses and, if any lies outside the floor, builds none of the project's custom rules, logs an error and puts an `egress_skipped` notice on the session; the same when the addresses cannot be read or discovery is off. **The cost, stated:** admission used to admit one private host (llama-swap), so a compromised API could not reach the LAN; it now admits any CIDR outside the floor, so the LAN beyond the nodes is in its reach, and an admin can open it per project. Ranges read read-only from the cluster on 2026-11-25: nodes `192.168.77.10`, `.67`, `.68`; `172.16.0.0/12` added on review because node-a has a `docker0` bridge at `172.17.0.1/16` (a session reaching it reaches the host's NodePorts, the kubelet and hostNetwork pods) and docker user networks default to `172.18` to `172.31`, the workers' interfaces being unverified; Service range `10.96.0.0/12`; pod pool `10.0.0.0/8` (CiliumNode pod CIDRs `10.0.N.0/24`; the pool is the 2026-11-19 reading). A LAN inside `10.0.0.0/8` cannot be opened. Cilium's treatment of `ipBlock` against nodes, and the except subtraction, are still the unverified items of section 10. Details: `docs/harness-runtime-kubernetes.md`, "Custom CIDR egress".

**Amendment, 2026-11-30 (IMM-2914, owner decision): the floor is grantable by the global Admin per project; a core is never grantable.** The CIDR floor above (the cluster's own address ranges and every node address) is a different floor and is **not** grantable: a floor grant is for a namespace or Service by name (3.1), never an address, and no one can open a node address or a cluster range through a custom CIDR or a grant. A granted Service is reached by its Service address as any Service is; reaching a node through a granted `kube-system` pod does not need the node's address, and is the grant's accepted cost.

### 3.3 Hostnames, and Jellyfin

A NetworkPolicy cannot enforce a hostname.

| option | cost |
|---|---|
| **A. Resolve at launch, as `LaunchEgress` does for providers** | reuses existing code; inherits its stated limit (a CDN that rotates answers drops connections; a long session keeps its launch-time answers) |
| B. Cilium `toFQDNs` in a `CiliumNetworkPolicy` | real hostname enforcement through Cilium's DNS proxy, but a new resource for the API's Role, a new admission policy for a CRD, and harness DNS must go through the proxy; a second policy engine beside the one every test models |
| C. Egress through an allowlisting HTTP proxy | strongest for HTTP, and the only one that can inject credentials (section 7); a new component to run |

**Recommend A now**, with a public answer required (a hostname resolving to a private address is refused unless the operator lists it), and B or C left for a later decision. **Superseded for public egress (owner, 2026-11-19, IMM-2486):** A breaks on CDNs, so D2 became a per-project internet toggle (section 10).

**Jellyfin is a special case.** Discovery shows it, not selectable, with the host-network reason (3.1). It runs with `hostNetwork: true`, so its traffic comes from the node, which no pod selector matches, and Cilium by default does not let an ipBlock rule match a cluster node's address (**unverified** on this cluster; `cilium-values.yaml` sets no `policy-cidr-match-mode`). Options: J1, set Cilium's `policy-cidr-match-mode: nodes` so the node's address can be a private operator host on 8096 (a datapath setting, cluster-wide); J2, a `CiliumNetworkPolicy` with `toEntities: host` on 8096 (the CRD cost of 3.3 B); J3, reach Jellyfin by a public URL if one exists; J4, ship the other four first and decide Jellyfin after a probe. **Recommend J4.**

## 4. Where secret values live

| option | how | cost |
|---|---|---|
| **A. Postgres, sealed with `secretbox` under `HUDDLE_CREDENTIALS_KEY`** | table `project_secrets (id, project_id, name, value_ciphertext, created_by, updated_by, created_at, updated_at)`, ciphertext sealed to the row id; opened only when a launch is planned | reuses the provider path and the key that already exists; no RBAC change; lost with the database (acceptable, prod data is disposable). A database dump plus the key reveals every value, as it does for provider credentials today |
| B. Kubernetes Secrets the API manages in the agents namespace | one Secret per project, pods `envFrom` it | the API's Role needs `patch` or `update` on secrets; values sit in etcd (encryption at rest **unverified**); and pod admission does not pin `envFrom` today, so a compromised API could start a pod reading any project's Secret, or `huddle-files-token`, which already lives in `huddle-go-agents`. Would need a new admission rule first |

**Recommend A.** Separately from this design, pod admission should pin a harness container's `envFrom` to its own `harness-<hash>` Secret and forbid `valueFrom.secretKeyRef`: today nothing stops an API-created harness pod from reading `huddle-files-token`. That is an existing gap, filed as part of the secrets issue because both touch `huddle-go-api-harness-pods`.

### 4.1 Write-only, and how values reach the pod

- **Write-only.** `PUT /api/v1/projects/{projectID}/secrets/{name}` sets a value (`writeOnly`, at most 8 KiB); `DELETE` removes it; `GET .../secrets` lists names, `value_set`, who and when, never a value. No route, log line, error or event ever carries a value, matching `ProviderAPI`.
- **Names.** `^[A-Z_][A-Z0-9_]{0,63}$`, at most 50 per project. Refused: the driver's `reserved` names and the prefixes `HUDDLE_`, `ANTHROPIC_`, `CLAUDE_`, so a project secret cannot replace the provider credential, the hub token or a harness switch. Server-set values win on any collision regardless.
- **Delivery.** Env vars, through the existing path: the launch plan opens each value and adds it to `runtime.Spec.Env`; `kube.Driver.Secret` writes it into the per-launch, immutable Secret that is deleted with the pod. No new Kubernetes object, no RBAC change. A file mount was considered and rejected: admission forbids `secret` volumes, and env is what the media scripts read.
- **Redaction.** Today the harness redacts by name, so `TV_URL` would not be redacted but `TV_API_KEY` would, and the server scrubs only the provider credential. The design: the server adds every project secret value to the run's scrubber, and passes `HUDDLE_SECRET_NAMES` (a comma list of names, no values) so `secretValues` redacts those values whatever their names.
- **Scope.** Conversation launches only.
- **Timing.** A change applies at the next launch. A running pod keeps the values it started with; deleting a secret does not reach into a running pod.

## 5. Who may edit each

| action | permission | held by |
|---|---|---|
| set or replace a secret | `Secrets: Create` (new name), `Secrets: Patch` (existing name) | Secrets Manager, Project Manager and above (exists) |
| delete a secret | `Secrets: Delete` | as above (exists) |
| list secret names | `Projects: Read` | every project member, so a Contributor can tell the agent which variables exist |
| add or remove a namespace, Service or host on a project's egress allow-list | new resource `ProjectEgress`: `Create`, `Delete` | Organization Admin and Organization Owner only |
| list a project's allow-list | `ProjectEgress: Read` | Contributor, Project Manager and above |
| browse discovered namespaces and Services (the picker) | `ProjectEgress: Create` | Organization Admin and Owner, so the cluster's Service list is shown only to those who can act on it |
| change the floor or turn discovery on | none in the API: code plus admission, by an admin | the operator |

**D6 as revised by the owner: the allow-list is Organization Admin only.** The owner's words were "only namespaces or services I've selected", so editing it is not delegated to a Project Manager. `ProjectEgress: Create` and `Delete` are granted to Organization Admin (and so to Organization Owner by inheritance), not to Project Manager or Organization Manager; `ProjectEgress: Read` is granted to Contributor, so Project Manager and every role above inherit it. Because `ProjectEgress` is not in Project Manager, an Organization Manager (who inherits Project Manager) does not get it either; it is listed under Organization Admin. A Project Manager who needs a target asks an Organization Admin. A narrow "Network Manager" role was considered and not recommended. The global Admin, which reads no content, gets none of it. Secrets reuse the existing role unchanged. Both are added to `roles/roles.go` and `docs/roles.md` (`roles.TestRolesMatchDocs`), reconciled on start without a migration, as `AgentConversations: Delete` was.

## 6. Audit

There is no audit table today. Options: log lines only (cheap, but retention is Loki's and nobody in the UI sees them); a table only; both.

**Recommend both**, in one small table: `project_audit_events (id, project_id, actor, kind, action, subject, at)`, with `kind` `secret` or `egress`, `action` `set`, `delete`, `enable`, `disable`, `subject` the secret name or target, never a value. Written in the same transaction as the change; readable by `ProjectEgress: Read` holders (secret rows also by `Projects: Read` holders) on the project's Network and Secrets tabs; also logged in the `api` scope. Rows go with the project (`ON DELETE CASCADE`). Kept forever for now (the volume is tiny).

## 7. What an agent can do with a key, and the mitigation

Once a key is in the pod's environment the agent holds it in full. Concretely, for the media case:

1. **Use it fully at the target.** An *arr or Seerr API key is an administrator key: the agent can delete a library or change settings. None of these services issues a narrower key.
2. **Send it to the model provider.** Any tool output that contains the key goes into the conversation the provider sees. Redaction catches the literal value, not an encoded one (`base64`, split strings).
3. **Write it to project files.** Files are readable by every Contributor (`ProjectFiles: Read`), who cannot read the secret through the API. The key is then disclosed to the project's members.
4. **Send it anywhere the project's egress reaches**, including a public host the project enabled.
5. **Make the target send it elsewhere.** With an admin key the agent can configure a Tv or Movies "Connect" webhook to any URL; the service's own egress is not ours to police.

Mitigations, in order of what they buy:

- **State the rule plainly: a secret given to a project's agent is disclosed to that project's members and to its model provider.** Grant keys only to projects whose members may hold them. This goes in the UI next to the Secrets tab.
- **Redact by value** (4.1), so ordinary output, logs and tool events never show it.
- **Keep egress narrow** (3.2: single public hosts, 16 per project; 3.1: nothing reachable until an Organization Admin allows it, one Service port per rule, never the floor), so item 4 is small.
- **Credential injection** (an egress proxy that adds `X-Api-Key` so the agent never sees the key) is the only mitigation for items 1 to 5 together. It is the 3.3 C component and is out of scope here; recommended as a later decision if a project ever needs a key its members must not see.

## 8. What a project token can do

A project token (`docs/project-tokens.md`) holds Agent Client or Project Agent Client: no `Secrets`, no `ProjectEgress`, no `Projects: Read`. So a token can neither set, delete nor list secrets or egress. **But a conversation a token starts is a launch, and it receives the project's secrets and egress** like any other; the token holder can then ask the agent to print a key, which redaction catches only in its literal form.

| option | cost |
|---|---|
| **A. Token conversations get secrets and egress like any other** | a token is as trusted as a member for this purpose; simplest; matches today, where a token's conversation gets the provider credential |
| B. Per-secret flag "available to token conversations", off by default | one column and a checkbox; protects a key from a token's client |
| C. Token conversations get no project secrets | a token client cannot use the media tools at all |

**Recommend A**, with B as a cheap follow-up if a token is ever given to a less trusted client.

## 9. Out of scope

- Organization or global secrets (`docs/plan-high-level.md` mentions global ones). Project only.
- Secrets or egress for lab runs.
- Key rotation for `HUDDLE_CREDENTIALS_KEY` (shared with providers; unchanged).
- Hostname enforcement by Cilium `toFQDNs`, an egress proxy, and credential injection (3.3 B and C, 7).
- Jellyfin until its path is decided (3.3 J4).
- Ingress to harness pods; re-resolving hostnames during a session.
- Migrating the old `media` project's own `pai-media-secrets` into Huddle: the owner pastes the keys through the UI; no agent reads that Secret.

## 10. Decisions (record, 2026-11-19)

The owner accepted every recommendation except D1, which he revised twice on 2026-11-19, and D6's egress half, which he changed with the second revision. He then added the `huddle-go/hidden` label to D1, and on 2026-11-19, reviewing IMM-2462, widened the floor: eight more names and the prefixes `huddle` and `proj-` (3.1).

| # | question | decision |
|---|---|---|
| D1 | In-cluster egress shape | **Revised twice by the owner.** Discovery (read-only ClusterRole, 3.1) lists every namespace and Service outside a hard floor, with a text filter. Access is a per-project allow-list of namespaces (every selectable Service in it, resolved at launch) and single Services; nothing is reachable by default. Rules select the Service's pods by namespace and selector on the target port. A Namespace or Service labelled `huddle-go/hidden: "true"` is neither listed nor selectable (API-enforced; a stored entry for it is skipped with a warning). The floor (`kube-system`, `kube-public`, `kube-node-lease`, `ingress-nginx`, and from 2026-11-19 also `registry`, `woodpecker`, `argocd`, `longhorn-system`, `crossplane-system`, `cilium-secrets`, `common-secrets`, `pai` and every namespace starting `huddle` or `proj-`, which covers the five `huddle-go` namespaces) is refused in the API and in admission whatever the labels; admission enforces the floor and the rule shape, the API enforces the allow-list. The first revision's denylist is withdrawn. **Amended 2026-11-30, owner: the floor is grantable by the global Admin per project; a core is never grantable** (every `huddle-go*` and `proj-*` namespace, `cilium-secrets` and `common-secrets`): the global Admin alone can let one project reach one floor namespace or Service, built as an ordinary rule and audited, and admission refuses only the core for a namespace-only or Service peer (3.1, IMM-2913) |
| D2 | Public egress a project may add | **Replaced by the owner on 2026-11-19 (IMM-2486)**: a per-project "Allow internet access" toggle, off by default, instead of single hosts and hostnames resolved at launch, which break on the CDNs package registries and AWS sit behind (3.3 A's stated limit). See "D2 as replaced" below. Private hosts stay only from the operator's list |
| D3 | Jellyfin (hostNetwork) | J4: discovered but not selectable; decide J1 or J2 after a probe |
| D4 | Where values live | Postgres sealed with `secretbox` under `HUDDLE_CREDENTIALS_KEY`, write-only, delivered as env |
| D5 | The `envFrom` admission gap | closed in the secrets issue |
| D6 | Who edits | secrets: existing Secrets Manager / Project Manager, names visible with `Projects: Read`; egress allow-list: **changed by the owner**, `ProjectEgress` Create/Delete for Organization Admin (and Owner) only, Read for Contributor and Project Manager (section 5) |
| D7 | Audit | `project_audit_events` table plus a log line, no values, kept forever |
| D8 | Project tokens | token conversations receive secrets and egress; tokens cannot manage either |
| D9 | Disclosure | a secret is disclosed to the project's members and provider; said in the UI; redact by value; credential injection later if needed |

**D2 as replaced (IMM-2486).** The toggle is stored per project (`project_internet_egress`, migration 000014), read by every member (`ProjectEgress: Read`) and changed only by an Organization Admin or Owner (`ProjectEgress: Create` turns it on, `Delete` off), with an audit row (kind `egress`, action `enable` or `disable`) per change. When it is on, each launch's NetworkPolicy, at every create and resume, gets one more rule: an ipBlock of `0.0.0.0/0` with an except list, on TCP 80 and 443 only (`kube.InternetRules`). The except list is fixed in `egress/internet.go`: `0.0.0.0/8`, `10.0.0.0/8`, `10.96.0.0/12`, `100.64.0.0/10`, `127.0.0.0/8`, `169.254.0.0/16`, `172.16.0.0/12`, `192.0.0.0/24`, `192.168.0.0/16`, `198.18.0.0/15`, `224.0.0.0/4`, `240.0.0.0/4`. Admission admits exactly that shape (the list in order, the two ports in order, TCP) and nothing wider. It never reaches the LAN or the cluster's internal addresses; a cluster app published publicly (through Cloudflare, say) is reachable at its public URL like any public site. Findings, from read-only reads of the cluster on 2026-11-19:

- **The cluster's ranges are inside the excepts.** Pods come from Cilium's cluster-pool IPAM, `cluster-pool-ipv4-cidr: 10.0.0.0/8` in the `cilium-config` ConfigMap (namespace `default`, not `kube-system`); the nodes' `.spec.podCIDR` is empty under that IPAM, and the CiliumNodes hold `10.0.0.0/24`, `10.0.1.0/24` and `10.0.2.0/24`. The kube-apiserver's `--service-cluster-ip-range` is `10.96.0.0/12`, listed on its own as well. The nodes' InternalIPs are `192.168.77.10`, `.67` and `.68` and their CiliumInternalIPs are in `10.0.0.0/8`. IPv6 is off (`enable-ipv6: false`).
- **Cilium semantics, verified from its documentation, not by probe.** `policy-cidr-match-mode` is unset, the default. Cilium's Kubernetes NetworkPolicy page: "By default, ipBlock rules in NetworkPolicy do not match intra-cluster IPs (such as Pod or Node IPs)." Its layer 3 page: allowing to the `world` entity "is identical to allowing to CIDR 0.0.0.0/0". So the rule cannot reach a pod, the host or a remote node by their cluster identities even before the excepts. The same page says CIDR rules do apply to "the host network namespace where the pod is running" and to an address "within the cluster prefix but the IP's networking is not provided by Cilium"; the excepts (`10.0.0.0/8`, `192.168.0.0/16`) are what keep those out, and the LAN host `192.168.77.10` and llama-swap `192.168.77.11` with them (llama-swap keeps its own literal rule on 9100). **Inferred, not verified:** that Cilium subtracts the except blocks exactly (its `toCIDRSet` except semantics), and that the home WAN address does not hairpin back into the LAN. The owner's dev check (deploy/dev/README.md) settles both.
- **IPv6 internet egress is deliberately not offered** (review of PR #273). Admission refuses any `::/0` rule, whatever its except list. Cilium maps `::/0` to `reserved:world-ipv6` here, but an older Cilium mapped a zero-length prefix to plain `world`, which with an IPv6-only except list would open the LAN and the ClusterIPs; and on a dual-stack cluster a short except list would leave the LAN's global IPv6 prefix, NAT64 (`64:ff9b::/96`) and 6to4 (`2002::/16`) open. If the cluster goes dual-stack, IPv6 needs its own except list, decided then. `deploy_internet_cel_test.go` repeats the API server's strict-subset check on every except entry.
- **DNS needs nothing new.** The harness already reaches kube-dns on 53, and CoreDNS forwards everything outside `cluster.local` to `1.1.1.1`, `1.0.0.1`, `8.8.8.8` and `9.9.9.9` itself (the `coredns` ConfigMap), so public names resolve through it. The harness cannot reach those resolvers on 53 directly: UDP is not in the rule.
- **What it opens.** Any public address on 80 and 443, which is the point: package registries, git hosts, APIs. It is not a hostname allow-list, so a project with it on can send its files to any public HTTP or HTTPS endpoint. The narrower D2 (hosts) and 3.3 B and C (hostnames, a proxy) stay open for later.

Open points this ADR recommends on and the implementer may settle without the owner unless they prove wrong: skip-and-warn for a vanished target and the 64-rule cap (3.1), `ingress-nginx` in the floor (3.1), discovery off by default (3.1).

## 11. Implementation issues

Both land on the project edit page's tabs (IMM-2459). Secrets first, since it adds the audit table egress also writes.

### 11.1 Feature:Projects: Project secrets (estimate 5)

- Migration: `project_secrets` and `project_audit_events` (section 6).
- `server`: `ProjectSecretAPI` with `GET`, `PUT`, `DELETE` under `/api/v1/projects/{projectID}/secrets`; sealing with the existing `secretbox.Box`, row id as additional data; name rules and limits (4.1); write-only answers with `value_set`; audit row and log line in the same transaction; OpenAPI and `ui/openapi.json` regenerated.
- Launch: the conversation launch plan opens the project's secrets and adds them to `runtime.Spec.Env`; values added to `conversationRun.scrub` (now `sessionRun.scrub`); `HUDDLE_SECRET_NAMES` set; server values win.
- Harness: `secretValues` also redacts the values `HUDDLE_SECRET_NAMES` names, whatever their names.
- Admission: `huddle-go-api-harness-pods` pins a harness container's `envFrom` to `harness-<launch hash>` and refuses `valueFrom.secretKeyRef`; cel-go mutants in `deploy_agents_cel_test.go`; prod mirror.
- UI: Secrets tab (names, set/replace/delete with confirmation, the disclosure note, the audit list).
- Docs: `docs/roles.md` (names readable with `Projects: Read`), a secrets section in `docs/harness-runtime-kubernetes.md`, `llms.txt`.
- Tests: write-only (no value in any answer, error or log), name refusals, AAD (a ciphertext copied to another row does not open), launch env contains the value and server names win, scrubber, each new admission term mutated.

### 11.2 Project egress, three issues (13 in all; unchanged by the second D1 revision)

The allow-list replaces the denylist rather than adding to it: discovery gets simpler (one fixed floor, no setting to pin), the rules issue gains namespace expansion, the tab gains a filter. The estimates hold. In order:

**Feature:Projects: Egress discovery (estimate 5).** Delivered by IMM-2462, which also took two items listed under the rules issue below because its route needs them: `ProjectEgress` in `roles/roles.go` and `docs/roles.md`, and the floor branch in admission (`variables.floorNamespaces`, pinned to `egress.Floor`). The rules issue builds on both. The listing leaves floor and hidden targets out; `egress.Discovery.Lookup` reports them as `floor` or `hidden` for the launch path.
- `deploy/dev/api-egress-discovery-rbac.yaml` and its prod mirror: the ClusterRole and binding in 3.1, exactly `list, watch` on namespaces, services, endpointslices and nodes; pinned by a deploy test (no other verb or resource); an admin applies it.
- Setting `HUDDLE_RUNTIME_KUBERNETES_EGRESS_DISCOVERY` (default off); the floor as one constant.
- A discovery package: shared informers, the selectable rules and reasons of 3.1 (no selector, not TCP, unresolved or inconsistent target port, host network) and the `huddle-go/hidden` label on a Namespace or Service, tested with client-go's fake clientset.
- `GET /api/v1/projects/{projectID}/egress/discovered` (`ProjectEgress: Create`): every namespace and Service outside the floor, with selectable flags and reasons.

**Feature:Projects: Project egress rules (estimate 5).**
Delivered by IMM-2464 for namespaces and Services (`docs/harness-runtime-kubernetes.md`, "Egress allow-list"), with three settlements of the open points: skip and warn, as a conversation event of kind `notice`; the 64-rule cap; and a discovery outage launching with none of the project's rules plus a notice rather than refusing. **Hosts (D2) are not in it**: they need their own write-time check (public single hosts, the operator's private list), launch-time resolution through the `LaunchEgress` resolver, and a share of the 16 per-launch addresses the provider already uses, which is not trivial, so they are left for a follow-up. The migration has no `host` kind or column yet; that follow-up adds them. As built, a Service entry may also name one Service port, or none for every selectable port.
- Migration `project_egress (project_id, kind namespace|service|host, namespace, service, port, host, created_by, created_at)`; `GET`, `POST`, `DELETE` under `/api/v1/projects/{projectID}/egress`; `ProjectEgress` in `roles/roles.go` and `docs/roles.md` (Create/Delete under Organization Admin, Read under Contributor); audit rows (the table from 11.1).
- Launch: namespace rows expanded to their selectable, unhidden Services, Service rows resolved to selector and target port, both from the discovery cache (skip and warn when vanished, unselectable or hidden; 64-rule cap); hosts resolved with the `LaunchEgress` resolver and its refusals; `runtime.Spec.ProjectEgress`; the driver builds the selector and ipBlock rules and `validate` refuses a floor namespace, an empty selector or more than 16 hosts.
- Admission: the floor branch of 3.1 in `huddle-go-api-harness-netpols` and the prod mirror, `variables.floorNamespaces` pinned to the API's constant; cel-go admits the driver's objects and refuses each listed mutant; an admin applies it.
- Verification: the owner allows `media` (or its four Services) on the media project and runs one conversation against Tv, since CI reaches no cluster.

**Feature:Projects: Network tab (estimate 3).**
- On the tabbed edit page (IMM-2459): the project's allow-list (namespaces, Services, hosts) with delete, read-only for Contributors and Project Managers; for an Organization Admin, a picker of discovered namespaces and `namespace / service / port` rows with a text filter over namespace and Service names, unselectable rows shown with their reason; add a public host; the audit list.
- Docs: `docs/harness-runtime-kubernetes.md` (discovery, the allow-list, the rule shape, the floor branch), `llms.txt`.

## 12. Amendment, 2026-11-25: every session runs as its project's ServiceAccount (IMM-2763)

**Owner decision, 2026-11-24, revised 2026-11-25:** a project's agents get the Kubernetes API through a per-project ServiceAccount with a short-lived projected token, not through a kubeconfig stored as a project secret. A kubeconfig is a long-lived credential Huddle would hold sealed and an agent could read and copy; a projected token is bound to the pod, expires, and dies with the pod or the account. The first draft put an opt-in switch in front of it. **The owner dropped the switch:** every session of every project runs as `proj-<project id>`, so turning access on is only a RoleBinding the owner writes. Huddle never grants permissions.

**What exists, measured on the cluster read-only on 2026-11-25.**

| fact | value | why it matters |
|---|---|---|
| `kubernetes` Service endpoints | `192.168.77.10:6443` (one endpoint, the control-plane node) | the address a pod reaches after the Service is translated, and what the egress rule names |
| kube-apiserver `--service-account-issuer` | `https://kubernetes.default.svc.cluster.local` | the token's issuer |
| kube-apiserver `--api-audiences` | **not set**, so the audience defaults to the issuer | the issue text asked for audience `https://kubernetes.default.svc`; a token with that audience would be refused (401), so the driver sets **no audience** and takes the default |
| kube-apiserver `--service-account-extend-token-expiration` | default (true) | an admission-injected token lasts about a year; see the pod below |
| Cilium `policy-cidr-match-mode` (`cilium-config`, namespace `default`) | empty (the default) | see the egress rule below |
| `kube-proxy-replacement` | `false` | a pod's `10.96.0.1:443` is translated to `192.168.77.10:6443` before policy |
| `kubectl auth can-i --list` as a nonexistent `proj-<uuid>` account (groups `system:serviceaccounts`, `system:serviceaccounts:huddle-go-agents`, `system:authenticated`) | create on `selfsubjectreviews`, `selfsubjectaccessreviews` and `selfsubjectrulesreviews`; get, list, watch on `clustertrustbundles`; get on the non-resource URLs `/api`, `/api/*`, `/apis`, `/apis/*`, `/version`, `/healthz`, `/livez`, `/readyz`, `/openapi`, `/openid/v1/jwks`, `/.well-known/openid-configuration` | what a project with **no** RoleBinding can do from the cluster-wide rows: ask who it is and what it may do, read the cluster's trust bundles, and discover the API surface and the signing keys |
| the one namespaced binding that names a default group (`kubectl get rolebinding,clusterrolebinding -A -o json`, subjects `system:authenticated`, `system:serviceaccounts` and `system:serviceaccounts:huddle*`, read 2026-11-25): `kube-system/sealed-secrets-controller-service-proxier` | in `kube-system`: get on `services/sealed-secrets-controller`, and create and get on `services/proxy` for the names `sealed-secrets-controller`, `http:sealed-secrets-controller:` and `http:sealed-secrets-controller:http` | **an unbound account, so every session, can call the sealed-secrets controller's HTTP API through the apiserver service proxy** (not probed here, and its endpoints are not enumerated). The earlier draft of this row said "no object in any namespace" because `can-i --list` without `-n kube-system` does not show it. That binding is the cluster's, not Huddle's, and **this change does not touch it**: narrowing or removing it is the owner's call |

**There is no switch and no table.** No migration, no route that changes anything, no audit kind. `GET /api/v1/projects/{projectID}/kube-access` (`ProjectEgress: Read`, every member; a project token is refused) is read-only and names the account (`proj-<project id>`), its namespace and the RBAC subject `system:serviceaccount:<agents namespace>:proj-<project id>`, and says whether the operator configured the API server endpoint. The Network tab shows it as a note with a `kubectl create rolebinding` example.

**The ServiceAccount.** `proj-<project id>` in the agents namespace (`huddle-go-agents` on dev, `huddle-go-prod-agents` on prod), labelled `app.kubernetes.io/part-of=huddle-go` and `huddle-go/project=<project id>`, with no secrets and no image pull secrets. `kube.Driver.EnsureServiceAccount` makes it before every launch (create only, AlreadyExists is success), so a project that predates this change, and one whose account was deleted, both work. It is deleted when the project is deleted, after its sessions have stopped and before its row (a failure answers 503 and keeps the project, so a retry converges). Deleting it invalidates the tokens already issued. A RoleBinding naming it is the owner's to remove.

**The pod.** Every launch sets `serviceAccountName: proj-<project id>`, `automountServiceAccountToken: false` and carries one projected volume the driver writes itself, `kube-api-access`, mounted read-only at `/var/run/secrets/kubernetes.io/serviceaccount`: a service account token with **`expirationSeconds: 3600`** and the default audience (rotated by the kubelet, bound to the pod), the `kube-root-ca.crt` ConfigMap's `ca.crt` and the namespace. **Why not automount true:** with `--service-account-extend-token-expiration` at its default (true) the apiserver extends an admission-injected token to about a year. The extension applies to tokens the admission plugin injects, not to a volume a pod spells out, so the explicit volume really lasts one hour. The cost: the volume's shape is the driver's and admission's to keep in step, and `deploy_kubeaccess_cel_test.go` pins them together.

**The egress rule.** One ipBlock peer, the configured API server endpoint (`HUDDLE_RUNTIME_KUBERNETES_APISERVER_EGRESS`, `192.168.77.10/32:6443`, one private host, validated like a private provider), on that one TCP port, added to **every** launch's NetworkPolicy. It is its own shape and is separate from the IMM-2761 cluster rule, which deliberately excludes non-namespaced identities (the `Exists` guard keeps the node and the apiserver out of it). **With the setting empty the launch goes ahead without the rule** (the account is still made); since IMM-2912 that no longer cuts access, because the static CiliumNetworkPolicy still allows the API server and must be deleted too, and the Network tab's warning only means no per-launch rule. The endpoint is an operator setting, not read from discovery, so admission can pin one literal as it does for llama-swap (`variables.apiserverCIDR` and `variables.apiserverPort`; a deploy test builds the rule from `api.yaml` and requires admission to admit it).

**Cilium finding (not verified by probe).** With `policy-cidr-match-mode` empty, Cilium's documented default, an `ipBlock` does not match intra-cluster addresses, and the control-plane node's address is one. So the rule above is admitted and applied but **may not let a pod through** (confirmed by probe, and not fixed by option A: see the outcome below). The owner has three options, and this issue builds the first because the issue text allows "the kubernetes Service endpoints":

| option | cost |
|---|---|
| **A. Set `policy-cidr-match-mode: nodes` in the Cilium values** (`/path/to/homelab/infra/cilium/values-node-a.yaml`) | a cluster-wide datapath setting; it also lets any ipBlock that names a node address match that node, which none of Huddle's other rules do (the internet rule excepts `192.168.0.0/16`) |
| B. A `CiliumNetworkPolicy` with `toEntities: [kube-apiserver]` per launch | exact, and needs no datapath change, but is a new resource for the API's Role, a new admission policy and a second policy engine beside the one every test models |
| C. Do nothing | tokens are issued and RBAC works from a workstation, but a session cannot reach the API server |

**Recommendation: A**, then run the verification below. If it fails, B is the next step and is a follow-up issue.

**Outcome (IMM-2912, 2026-12-01): A was applied and was not enough; B's entity form is the fix.** With `policy-cidr-match-mode: nodes` set and rolled out, calls still timed out: Hubble showed `huddle-go-prod-agents -> reserved:kube-apiserver POLICY_DENIED`. Cilium gives the API server's address the reserved `kube-apiserver` identity, and a Kubernetes NetworkPolicy `ipBlock` cannot select an identity, whatever the CIDR match mode. The fix is not per launch (B as first written) but one static CiliumNetworkPolicy per environment, `deploy/*/agents-apiserver-cnp.yaml`, selecting `app.kubernetes.io/component: harness` and allowing `toEntities: [kube-apiserver]` on TCP 6443. It needs no API Role, admission or driver change, and grants nothing beyond the per-launch rule (same destination, same port, same pods); Cilium unions allow rules, so the per-launch ipBlock stays. The `policy-cidr-match-mode` change is unnecessary and may be reverted.

**Admission** (`deploy/*/agents-policy.yaml`, applied by an admin):
- `huddle-go-api-harness-pods`, **dual-shape for one release** so a rollout works in either order: automount is always false, and the pod is either the old shape (the default account, unset or `default`, and no token volume) or the new one, running as exactly `proj-<the pod's own huddle-go/project label>` (the deprecated `serviceAccount` field equal to it). It carries a volume named `kube-api-access` if and only if it runs as the project account, so the volume under the default account, and the project account without the volume, are refused, as are an admin account and another project's account. A later release tightens this to the new shape alone (follow-up). The only projected volume admitted is that one, with exactly three sources: a token with **no audience, `expirationSeconds` exactly 3600** and path `token`, the `kube-root-ca.crt` ConfigMap, and a downward API of `metadata.namespace` alone. So no projected secret, no token for another audience, no longer lifetime, and not the admission plugin's injected `kube-api-access-*` volume.
- `huddle-go-api-agents-serviceaccounts` (new): the API may create or delete only a ServiceAccount named `proj-<uuid>`, labelled for that project, with no secrets and no image pull secrets.
- `huddle-go-api-agents-secrets` (new): the API may not create a Secret of type `kubernetes.io/service-account-token`. The token controller fills one with a non-expiring token for the account its annotation names, so without this the API's create on Secrets plus its create on ServiceAccounts could mint a permanent token and bypass the one-hour one.
- `huddle-go-api-harness-netpols`: the one apiserver ipBlock shape, with no except list, no selector and exactly one TCP port.
- As for claims, **the API decides which project a pod belongs to**: admission pins the pairing of a pod to its own label, not to a database row. A compromised API could run a pod of project B as B's account, which it could already do to B's claims.

**The API's RBAC** (`agents-rbac.yaml`): `serviceaccounts` `create, delete` in the agents namespace and nothing more. No `get`, `update` or `patch`, and no `bind`, `escalate` or `serviceaccounts/token`, so Huddle cannot grant a permission through RBAC or ask the apiserver for a token. It can still run a pod as a project's account (above), a pod can read its own token, and with `create` on Secrets it could have made a legacy token Secret, which `huddle-go-api-agents-secrets` refuses. Huddle holds no right to create RoleBindings, so the owner's bindings are the only source of permission, e.g. `kubectl create rolebinding proj-media -n media --clusterrole=view --serviceaccount=huddle-go-agents:proj-<project id>`.

**What an agent can do with the token.** With no binding, only the discovery, self-review and trust-bundle rows above and the sealed-secrets controller's service proxy (the last row of the table). With a binding, whatever the owner bound the account to, and no more. The token is readable by anything running in the pod, including whatever the model's commands do, and by anyone who can read the session, so bind the narrowest Role that does the job and prefer a Role in one namespace over a ClusterRole. It stops working at expiry or when the pod or the account is deleted.

**Unverified.** What the sealed-secrets controller's HTTP API answers to an unbound account through the proxy (the binding says it may call it; nothing was called); whether the rule lets a pod reach the API server under the cluster's Cilium (the finding above); that the apiserver leaves an explicit one-hour token volume unextended (the documented behaviour is that only injected tokens are extended); and the homelab acceptance, `kubectl get pods -n media` from a session with only a RoleBinding.
