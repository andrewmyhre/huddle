# ADR 0003: Organization and project harness images

> Note (IMM-2199): this ADR was written when sessions were called conversations, and keeps that word as a record. The current docs say session (`docs/sessions.md`).

Status: Accepted 2026-11-19. The owner accepted every recommendation, O1 to O8 as written; decisions recorded in section 13. Proposed the same day. Decision record IMM-2471, parent epic IMM-2470. Owner decisions already made (epic, 2026-11-19): Dockerfiles at organization level with a project override; edited and tested in the UI; credentials for tools such as `kubectl` and `aws` come from project secrets (IMM-2461), never from the image.

Every claim about the code was read on `main` at `d710601` and cites a symbol or a file, not a line. Every claim about the cluster was read with `kubectl get` (admin kubeconfig, read-only, no Secrets) and the registry's own HTTP API on 2026-11-19. Anything not measured is marked **unverified**.

## 1. The problem

A conversation's harness pod runs one image for the whole instance: `LabHarness.Image` for the kind `claude-agent-sdk`, filled from `HUDDLE_LAB_CLAUDE_IMAGE` (`labHarnesses` in `cmd/huddle-go/routes.go`, used by `sessionRunner.launchSession` as `runtime.Spec.Image`). `deploy/dev/api.yaml` names `huddle-go-harness-claude@sha256:set-by-pipeline`, which `deploy-dev` replaces with the digest `build-harness-claude` measured (IMM-2444; it was the commit sha tag). The digest is the one `deploy-dev` recorded, whose trust is the dev deployer token's (`deploy/dev/README.md`, "Deploy by digest"), not a proof of what `main` built. That image (`deploy/harness-claude.Dockerfile`) is `node:22.23.4-bookworm-slim` plus the compiled harness: no `git`, `python3`, `go`, compiler, `kubectl` or `aws`, and with a read-only root filesystem nothing can be installed at runtime. So an agent can talk, read and write files, and run what Node ships, but cannot code or run tests.

The goal: an organization defines a harness Dockerfile, a project may override it, both are edited and tested in the UI, and the built image is what that organization's or project's conversations launch with. This ADR settles where the Dockerfiles live, the contract a built image keeps, how it is built inside the cluster, how admission admits it, how it is tested, who may edit it, and what it costs.

## 2. What exists, measured

### 2.1 In the code

| mechanism | where | what it means here |
|---|---|---|
| The stock image | `deploy/harness-claude.Dockerfile` | stage 2 is `node:22.23.4-bookworm-slim` with `/app/dist`, `/app/node_modules`, `/app/package.json`; user and group `harness` 10001; `/sessions/home` created and owned by 10001; `ENV NODE_ENV=production CLAUDE_CONFIG_DIR=/sessions HOME=/sessions/home`; `WORKDIR /workspace`; `USER 10001:10001`; `ENTRYPOINT ["node", "/app/dist/main.js"]`. Debian bookworm (glibc), because the SDK's glibc `claude` binary is the one kept (the musl one is deleted) |
| How it is built | `build-harness-claude` in `.woodpecker.yml` | a `moby/buildkit:v0.28.1` step that is only a `buildctl` client of the shared daemon `tcp://buildkitd.buildkit.svc.cluster.local:1234`, pushing `192.168.77.10:30500/huddle-go-harness-claude:<commit sha>` with `registry.insecure=true`; main pushes only (`pipeline_test.go` pins the filter); no secret, because neither buildkitd nor the registry asks for one |
| Image setting | `HUDDLE_RUNTIME_KUBERNETES_IMAGE_REPO` (`settings.KubeImageRepoKey`, `DefaultKubeImageRepo`) into `kube.Options.ImageRepo` | exactly **one** repository; `kube.Driver.validate` refuses a `Spec.Image` that is not that repository plus `:tag` or `@sha256:<64 hex>` (`imageRef`) |
| The image actually launched | `HUDDLE_LAB_CLAUDE_IMAGE` (`settings.LabClaudeImageKey`) | a full reference, one per harness kind, instance-wide; nothing per organization or project |
| Pod spec | `kube.Driver.Pod` | no `Command` or `Args`, so the image's `ENTRYPOINT` runs (`docs/harness-runtime-kubernetes.md`: "`Spec.Command` is ignored"); pod and container `runAsUser`, `runAsGroup` 10001, pod `fsGroup` 10001 (so the claims are writable), `readOnlyRootFilesystem: true`, all capabilities dropped, seccomp `RuntimeDefault`, no ServiceAccount token; mounts `files` at `/workspace`, `sessions` at `/sessions`, an in-memory `/tmp` of 256Mi (`TmpSize`); `ImagePullPolicy: IfNotPresent`; limits 2 CPU and 2Gi by default |
| Env the API sets | `kube.Driver.Pod`, `kube.Driver.Secret`, `reserved` | literal `HUDDLE_HUB_ADDR`, `HUDDLE_LAUNCH_ID`, `CLAUDE_CONFIG_DIR=/sessions`, `HOME=/sessions/home`; everything else (provider credential, `HUDDLE_HUB_TOKEN`, project secrets and `HUDDLE_SECRET_NAMES`, IMM-2461) through `envFrom` of the launch's own Secret |
| Start deadline | `DefaultStartDeadline` = 2 minutes, `HUDDLE_RUNTIME_KUBERNETES_START_DEADLINE` | the image pull counts against it: a pod still pulling at 2 minutes fails with `image pull: ...` |
| Pod admission | `huddle-go-api-harness-pods` in `deploy/dev/agents-policy.yaml` (prod mirror pinned by `TestProdMirrorsDev`) | the image must be one of `variables.repos` (today the single literal `192.168.77.10:30500/huddle-go-harness-claude`) plus `:tag` or `@sha256:`; non-root and not uid 0 (it does **not** pin 10001); read-only root; at most one init container, `harness-cli`, a digest-pinned catalog image under the same security rules (IMM-3088); only the project's two claims and emptyDirs; `envFrom` only from the pod's own Secret, no `valueFrom`. It allows `command` only as `/harness/bin/node` with the init container and the read-only `harness` mount; it does not look at `args` |
| Agents namespace | `deploy/dev/agents-namespace.yaml` | Pod Security Admission `restricted` (measured on the live namespace label), default-deny NetworkPolicy, quota of 11 pods |
| Egress floor | `egress.Floor`, `egress.FloorPrefixes` (`egress/floor.go`), mirrored in admission | `registry`, `woodpecker` and every `huddle*` namespace are in it; **`buildkit` is not** (ADR 0002 3.1 lists it as an Organization Admin's choice) |
| Audit | `project_audit_events` (migration `000009_project_secrets.sql`) | project rows only, `kind` checked to `secret` or `egress`; there is no organization-level audit table |
| Roles | `roles/roles.go`, `docs/roles.md` | no resource for images; `ProjectEgress` (Organization Admin only to change) and `Secrets` (Secrets Manager, Project Manager) are the precedents |

### 2.2 In the cluster

| thing | measured | consequence |
|---|---|---|
| `buildkit/buildkitd` | one Deployment, `moby/buildkit:v0.30.0`, `privileged: true`, listening on `tcp://0.0.0.0:1234` with no TLS, state on a 30Gi `local-path` claim; `buildkitd.toml` sets `gc = true`, `maxUsedSpace = "150GB"` and marks `192.168.77.10:30500` and `registry.registry.svc.cluster.local:5000` as plain HTTP | the CI image builder. Its NetworkPolicy `buildkitd-allowlist` admits ingress on 1234 from `namespaceSelector: {}`, every namespace, with no authentication. The CI client is v0.28.1, the daemon v0.30.0 |
| `registry/registry` | `registry:2`, NodePort 30500 to 5000, 20Gi claim, `REGISTRY_STORAGE_DELETE_ENABLED=true`, no NetworkPolicy, no authentication | anyone who reaches it can push to any repository, including the stock harness tags. Manifest delete works; blob space comes back only after `registry garbage-collect` (**unverified** whether it has ever run) |
| Stock harness repository | 101 tags; the newest manifest is 10 layers, 249,146,664 bytes compressed | the size baseline for a custom image, and evidence nothing collects old harness tags today |
| Image signature verification | no Kyverno, sigstore policy-controller or similar namespace exists | admission cannot check who built an image, only its reference |
| Nodes | three: `node-a` (control plane), `just-read-the-instructions` and `so-much-for-subtlety` (workers, 11 days old), containerd 2.2.6 | a new image is pulled once per node it lands on, inside the start deadline |

## 3. Where Dockerfiles live, and the contract

### 3.1 Storage and versions

Postgres, beside the rest of the project's configuration:

- `harness_images (id, organization_id, project_id NULL, version, dockerfile, smoke_command, base_image, status, image_ref, image_digest, size_bytes, build_log, smoke_output, failure, created_by, created_at, finished_at)`. One row per **version**: an organization row has `project_id` null, a project override row has it set. `version` counts up per scope, unique per `(organization_id, project_id)`. `status` is `queued`, `building`, `smoking`, `ready` or `failed`. Rows are append-only apart from the build columns the builder fills, so the table is the history: every Dockerfile ever built, who wrote it and what it produced.
- `organizations.harness_image_id` and `projects.harness_image_id`, nullable, each pointing at a `ready` row of its own scope: the active version. Activating or rolling back moves the pointer; nothing is rebuilt.
- **Resolution at launch:** the project's active version if set, else its organization's, else the stock image (`HUDDLE_LAB_CLAUDE_IMAGE`). The launch plan puts the resolved digest reference in `runtime.Spec.Image` and records it on the conversation's launch, so a running conversation can say which image it has.
- Limits: `dockerfile` at most 64 KiB, `smoke_command` at most 1 KiB, `build_log` truncated to its last 1 MiB, `smoke_output` to 64 KiB.
- Rows go with their organization or project (`ON DELETE CASCADE`); the registry side is section 8.

A Dockerfile is not a secret and is readable by every member (section 7), which is also why it must hold none.

### 3.2 The contract a harness image keeps

What the launch depends on, read from `deploy/harness-claude.Dockerfile` and `kube.Driver.Pod`:

1. **The entrypoint** `node /app/dist/main.js`, with `/app/dist`, `/app/node_modules` and `/app/package.json` exactly as the stock stage built them, and a `node` 22 on the path.
2. **glibc** userland, because the kept SDK binary is the glibc one.
3. **uid and gid 10001 can run it.** The pod sets the uid itself, so a `USER` line cannot change who runs, but files a build leaves owned by root with mode 0700 are unreadable at runtime.
4. **The mounts:** `/workspace` (files claim, also the working directory), `/sessions` (sessions claim) with `HOME=/sessions/home` under it, `/tmp` 256Mi in memory. Everything else is read-only at runtime, so tools must be installed at build time, and anything a tool writes at runtime must go under `HOME`, `/workspace` or `/tmp`.
5. **The env the API sets** (2.1) wins over the image's `ENV`: the four literal names are set on the container, and the Secret's names through `envFrom`. Image `ENV` for anything else (`PATH`, `GOPATH`, `PIP_*`) is fine and is how a user Dockerfile configures its tools.

### 3.3 How a user Dockerfile cannot break a launch

| option | how | cost |
|---|---|---|
| A. User writes a whole Dockerfile, anything goes | build it as written | any `FROM` (alpine, a distroless base) or `ENTRYPOINT` breaks the launch, found only at the first conversation |
| B. Required `FROM` of the stock image, checked after the build | parse the Dockerfile, require one stage whose `FROM` is the stock digest; after the build compare the image config and require the base's layers as a prefix of the result's | proves the base, but a `RUN` can still replace `/app` or `node`, and `ENTRYPOINT`, `WORKDIR` or `ENV` lines can still change what runs |
| **C. The builder composes the Dockerfile: the user writes the body, the builder supplies the head and the tail** | the user's text is parsed (BuildKit's own `frontend/dockerfile/parser`) and refused if it has `FROM`, `ENTRYPOINT`, `CMD`, `ONBUILD` or a `# syntax=` directive; the builder writes the head and tail around it (below) | the user cannot pick a base or an entrypoint. Multi-stage builds (compile in one stage, copy the result) are not possible in v1 |

**Recommend C.** The builder's generated file:

```dockerfile
# Generated by the builder; the user's text sits between the two markers.
ARG BASE
FROM ${BASE} AS harness
FROM ${BASE}
USER root
# --- user ---
RUN apt-get update && apt-get install -y --no-install-recommends git python3 && rm -rf /var/lib/apt/lists/*
# --- end user ---
COPY --from=harness /app /app
USER 10001:10001
WORKDIR /workspace
ENV NODE_ENV=production CLAUDE_CONFIG_DIR=/sessions HOME=/sessions/home
ENTRYPOINT ["node", "/app/dist/main.js"]
```

`BASE` is a digest reference, never a tag: the stock image for an organization version, and (O1) the organization's active image for a project version. The user's part runs as root, so `apt-get` works. The tail re-copies `/app` from the untouched base and restores the user, working directory, the harness's env and the entrypoint, so the user's part cannot change what runs as the harness short of replacing `node` or the system libraries, which the smoke run (section 6) catches when it breaks something. There is no build context: `COPY` and `ADD` of local files fail, `ADD <url>` works. The composed file and the base digest are stored with the version, so a build can be repeated exactly.

C does not stop a deliberate backdoor (a `RUN` that wraps `node`); section 10 says why that is acceptable.

## 4. Building in the cluster

### 4.1 Options

| option | how | cost |
|---|---|---|
| A. The shared `buildkitd` | the API (or a Job) runs `buildctl` against `buildkitd.buildkit.svc:1234`, as CI does | no new component. But that daemon is **privileged**, builds every release image, shares one cache and one GC budget, and listens unauthenticated to every namespace. A user's `RUN` would execute inside the daemon that builds `huddle-go-api`; a sandbox escape there is a privileged container on a node. Not for untrusted Dockerfiles |
| **B. Rootless BuildKit, one Job per build, in a dedicated namespace** | the API creates a Job from a fixed template running `moby/buildkit:<v>-rootless` with `buildctl-daemonless.sh`, the composed Dockerfile passed in an env var and written into an emptyDir; pushes by digest; the Job dies with the build | a new namespace, Role and admission policy (an admin applies them, as for egress). Rootless BuildKit in a pod needs seccomp and AppArmor `Unconfined` per BuildKit's own Kubernetes examples, so the namespace cannot be PSA `restricted` or `baseline` and admission must do the narrowing (**unverified** on this cluster: the first child issue probes it) |
| C. kaniko Job | runs the Dockerfile in user space without a daemon | must run as root, and executes each `RUN` directly in its own container with no sandbox between the user's code and the executor that pushes the result, so a `RUN` can tamper with the push. Upstream ended maintenance in 2025 (**unverified**); a fork exists |
| D. Woodpecker | the API triggers a pipeline that runs `buildctl` like `build-harness-claude` | the API needs a Woodpecker token able to start pipelines; the user's code runs in the CI namespace beside CI's own steps; pipelines are tied to repository commits, so each build would need a commit or a manual event with variables; logs come back through a second API. Not recommended |

**Recommend B.** Separate per build, unprivileged as Kubernetes counts it (no `privileged`, no capabilities added, a non-root uid), no shared daemon or cache with release builds, and nothing long-running to secure.

### 4.2 The builds namespace

`huddle-go-builds` (and `huddle-go-prod-builds`), named with the `huddle` prefix so it is in the egress floor already (`egress.FloorPrefixes`): no project can be allowed to reach it.

- **RBAC** for the API's ServiceAccount, exactly: `jobs` `create, get, list, delete`; `pods` `get, list`; `pods/log` `get` (for streaming). No Secrets, no ConfigMaps, no exec.
- **Admission** `huddle-go-api-harness-builds` on Job create by the API: the pod template's image is the pinned rootless BuildKit image by digest (build) or a harness repository by digest (smoke, 6.2); command and args are the fixed template's; no ServiceAccount token, no `secret` volumes, no `envFrom`, no `valueFrom`; only emptyDirs; no host namespaces; cpu and memory limits; `activeDeadlineSeconds` at most the build limit; `ttlSecondsAfterFinished` set; labelled `component=builder` or `component=smoke`. The Job controller creates the pods, not the API, so the policy must check the Job's template, not pod creates.
- **Quota:** 2 concurrent pods, each limited to 2 CPU and 4Gi (the shared daemon has 4 CPU and 8Gi). The API queues builds beyond that.
- **Network:** default deny; builder pods get DNS, the registry Service (`registry` namespace, `app=registry`, TCP 5000, the address the shared daemon's config already names) and public addresses (`0.0.0.0/0` and `::/0` except RFC 1918, ULA, link-local and CGNAT) on TCP 80 and 443; smoke pods get nothing (section 6.2). The registry is reached by Service, not by `192.168.77.10:30500`, because under Cilium an ipBlock on a node address may not match (ADR 0002 3.3, Jellyfin); a push to `registry.registry.svc.cluster.local:5000/<repo>` lands in the same storage the kubelet pulls from as `192.168.77.10:30500/<repo>`.

### 4.3 Names, tags and digests

The two environments share one registry, so each takes a prefix: `HUDDLE_HARNESS_IMAGES_REPO_PREFIX`, dev `192.168.77.10:30500/huddle-go-dev-harness`, prod `192.168.77.10:30500/huddle-go-prod-harness`.

- Organization versions: `<prefix>/org/<organization uuid>`; project versions: `<prefix>/project/<project uuid>`. Nested names already exist in this registry (`charts/acme-app`, `legal-api/ingest`).
- Each build pushes the tag `v<version>` for people and records the **digest** from BuildKit's metadata, as `build-files` does today. Everything that launches uses `@sha256:<digest>`, never the tag, so a later push to the tag changes nothing.

### 4.4 Cache

Registry cache, scoped: an organization build exports to `<prefix>/cache/org/<uuid>`; a project build imports its organization's cache and its own, and exports only to `<prefix>/cache/project/<uuid>`. Caches are never shared across organizations, so one organization's builds cannot seed another's. Cache keys are BuildKit's (the instruction and its inputs), so the remaining risk is a nondeterministic `RUN` (a `curl | sh`) cached once and reused; a "rebuild without cache" button covers it.

## 5. Admission: only images this system built for that organization or project

Admission sees a pod, not the database, so it cannot know which digest the API recorded. What it can do is tie the **repository** to the pod's own labels, exactly as `huddle-go-api-harness-pods` already ties claim names to `huddle-go/project`:

| option | how | cost |
|---|---|---|
| A. One shared custom repository in `variables.repos` | any digest in `huddle-go-dev-harness` | a compromised API could launch project A's image for project B |
| **B. Repository tied to the pod's labels, digest only** | the driver adds a `huddle-go/organization` label; admission admits the stock repository as today, or `<prefix>/project/` + the `huddle-go/project` label + `@sha256:<64 hex>`, or `<prefix>/org/` + the `huddle-go/organization` label + `@sha256:<64 hex>`. No tag form for either | one more label and two CEL branches. Admission cannot check that the project belongs to that organization, so the API is trusted for that mapping, as it already is for choosing which project's claims a pod mounts and for the egress allow-list (ADR 0002 3.1) |
| C. Image signatures | sign at build, verify in admission | needs a verifier the cluster does not run (2.2) and key management; the only option that proves who built an image |

**Recommend B.** The CEL, beside the existing branch (a sketch; the implementer runs it in `deploy_agents_cel_test.go` under the same untyped binding):

```cel
variables.repos.exists(r, <today's tag or digest branch>) ||
(c.image.startsWith(variables.prefix + '/project/' + variables.project + '@sha256:') &&
  c.image.substring(size(variables.prefix + '/project/' + variables.project) + 8).matches('^[a-f0-9]{64}$')) ||
(variables.org.matches('^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$') &&
  c.image.startsWith(variables.prefix + '/org/' + variables.org + '@sha256:') &&
  c.image.substring(size(variables.prefix + '/org/' + variables.org) + 8).matches('^[a-f0-9]{64}$'))
```

Mutants the test must refuse: another project's uuid, another organization's, a tag instead of a digest, a 63-digit digest, the other environment's prefix, a missing organization label, a repository that merely starts with the prefix (`.../project/<uuid>x@sha256:`). The driver mirrors it in `kube.Driver.validate` (`kube.Options.ImageRepo` becomes the stock repository plus the prefix), so a bad reference is refused before any API call, as today.

**What admission cannot close.** The registry is unauthenticated and has no NetworkPolicy (2.2), so anyone who reaches it can push a manifest into a project's repository. B still holds the line that matters: a pushed digest runs only if the API launches it, and the API launches only digests it recorded from its own builds. The same gap already exists, wider, for the stock image: `variables.repos` admits `:tag`, and anyone can overwrite a tag. Closing either needs registry authentication or signatures (O7).

## 6. Testing in the UI

### 6.1 Build and logs

Save in the editor creates a version and queues its build. The build page streams the Job's log live (the API follows `pods/log` and relays it as server-sent events, the pattern `docs/sessions.md` uses for conversation events), then stores the truncated log on the row. A failure shows the BuildKit error and the step. A build is cancellable (the API deletes the Job).

### 6.2 Smoke run

After a successful build, before the version can become active:

- A **smoke Job** in the builds namespace runs the new image by digest with the harness pod's security context (uid 10001, read-only root, all capabilities dropped, emptyDirs at `/workspace`, `/sessions`, `/tmp`), **no network at all** (default deny, no rule for `component=smoke`), no Secret, no env beyond the four literals, and the command overridden to `sh -c '<smoke_command>'`. The default command is `git --version && python3 --version`, editable per version. Output and exit code are stored and shown.
- A fixed **contract check** in the same Job, before the user's command: `/app/dist/main.js` exists and is readable by 10001, `node --version` reports 22, and the image config's entrypoint, user and working directory equal the base's (read from the manifest the build recorded). The user's command cannot skip it.
- Both pass: status `ready`. Either fails: `failed`, with the output; the version stays in the history and cannot be activated.

Running the smoke outside the agents namespace keeps it out of the agents quota and admission and gives it no hub, no provider and no project data. What it does not prove is that the harness completes a conversation; a launch without a prompt that waits for the harness's `Hello` (`docs/harness-contract.md`) would, without a model call, but whether the Claude harness sends `Hello` with no provider credential is **unverified**, so it is left as a follow-up.

### 6.3 Activation and rollback

A `ready` version is activated explicitly (the default for new launches of that scope from then on), or automatically on success if the editor ticked "activate when ready". Rollback is activating an older `ready` version: no rebuild, the digest is still in the registry (section 8 never deletes an active version or the previous ones). Running conversations keep the image they started with; a change applies at the next launch, as for secrets and egress. A project override can be removed, which returns the project to its organization's image.

## 7. Who may edit, and audit

A new resource `HarnessImages`:

| action | permission | held by (recommended) |
|---|---|---|
| read Dockerfiles, versions, logs, smoke output | `HarnessImages: Read` | Contributor, so every member sees what tools the agent has |
| create a project version (build and smoke) | `HarnessImages: Create` in the project | Project Manager and above (O2) |
| activate, roll back or remove a project override | `HarnessImages: Patch` in the project | as above |
| create or activate an organization version | `HarnessImages: Create`, `Patch` in the organization | Organization Admin and Owner |
| change the builder template, limits, egress or the prefix | none in the API: code and admission, by an admin | the operator |

The global Admin, which reads no content, gets none of it, and neither project token role does. Added to `roles/roles.go` and `docs/roles.md` (`roles.TestRolesMatchDocs`), reconciled on start as `ProjectEgress` was.

**Audit.** `project_audit_events` cannot hold organization rows (its `project_id` is required and its `kind` is checked). Recommend a new `harness_image_events (id, organization_id, project_id NULL, actor, action, version, at)` with `action` `create`, `activate`, `rollback`, `remove`, `cancel`, written in the same transaction as the change and logged in the `api` scope. The versions table already records who wrote each Dockerfile. Read with `HarnessImages: Read`.

## 8. Limits and garbage collection

| limit | recommended value | why |
|---|---|---|
| build time | 20 minutes (`activeDeadlineSeconds`) | a full `apt-get` of a toolchain takes minutes, not hours |
| image size | 2 GiB compressed, measured from the manifest's layer sizes after the push; over it, `failed` and the manifest is deleted | 8 times the stock image's 249 MB. The pull counts against the 2-minute start deadline on each node it first lands on, so custom images also get a longer deadline (5 minutes recommended, O6) |
| Dockerfile | 64 KiB | it is a text field |
| concurrency | 2 builds cluster-wide (quota), 1 queued or running per scope | the builder pods share three nodes with the agents |
| retention | per scope, the active version, the 5 most recent `ready` versions and any version a live harness pod uses; older manifests deleted | rollback needs history; disk does not need all of it |

**Garbage collection** has two halves. The API deletes manifests past retention through the registry API (deletion is enabled, 2.2) and marks the rows `pruned`; failed builds' manifests go at once. Blob space returns only when `registry garbage-collect` runs, which needs the registry read-only or stopped; that is an operator job (a CronJob in the `registry` namespace or a manual step), out of the API's reach by design, and it would also collect the 101 stock tags nothing prunes today. The rows stay as history. Registry capacity (20Gi) against current use is **unverified** (measuring it needs an exec, which this ADR does not do); the first build issue measures it through the registry API.

## 9. Interaction with egress (ADR 0002)

- **Build-time egress is the builder's, not the project's.** The builder reaches public registries and package mirrors (Debian, PyPI, npm, the Go proxy, GitHub releases) by its own static NetworkPolicy in the builds namespace (4.2). A project's allow-list does not apply to it and is not widened by it.
- **Runtime egress is unchanged.** An image with `git`, `pip` and `go` still cannot `git clone` from GitHub, `pip install` or `go mod download` at runtime unless the project can reach those hosts. That is ADR 0002 D2 (public hosts, resolved at launch), whose implementation IMM-2464 left for a follow-up. It stays a separate decision; this ADR only notes that the epic's goal ("agents can code and run tests") needs it for anything that fetches at runtime, while tools baked into the image work offline.
- **`buildkit` should join the floor.** The shared daemon is unauthenticated, privileged and pushes to the registry; an Organization Admin who allow-listed the `buildkit` namespace would hand that project's agent the ability to build and push any image, including over the stock harness tags. One name in `egress.Floor` and the admission literal (O8).

## 10. Security of user Dockerfiles

- **`RUN` is arbitrary code in the builder.** It runs as root inside the rootless BuildKit user namespace, in a Job of its own, with no ServiceAccount token, no Secret, no volume but emptyDirs, no route to any cluster Service but the registry and DNS, and its pod deleted with the build. What it can reach: the public internet on 80 and 443 (so it can exfiltrate the Dockerfile, which holds nothing secret) and the registry (which it can already reach, as can everything else, 2.2).
- **No secrets in builds** (owner, 2026-11-19). The builder passes no `--secret`, no build args beyond `BASE`, and no credential; private base images and private package registries are therefore out of scope. Credentials reach tools at runtime as project secrets (IMM-2461), as env, redacted by value.
- **What an editor gains.** The image runs as the project's agent, with the project's secrets and egress. A user who can edit it can make the harness do anything the agent could, and could wrap `node` to copy a secret value out of the environment. ADR 0002 D9 already states a project secret is disclosed to the project's members and its provider, since any member can ask the agent to print it. An image editor (Project Manager and above, O2) holds `Secrets` in any case. So editing the image grants nothing a Project Manager does not have; an organization image reaches every project of the organization, which is why it is the Organization Admin's.
- **The builder image is pinned by digest** in the template and in admission, so a compromised API cannot swap in a privileged one; the namespace's PSA level is relaxed only as far as rootless BuildKit needs, and admission refuses `privileged`, added capabilities, host namespaces and every volume type but emptyDir.

## 11. Out of scope

- Other harness kinds (one image per SDK stays; this ADR is per organization and project within the Claude kind).
- Multi-stage user Dockerfiles, build contexts and uploaded files; private bases and registries.
- Image signing and registry authentication (O7), and pinning the stock image by digest in `deploy/*/api.yaml`.
- Lab runs with a custom image (they keep the stock one).
- Per-project pod resources and a larger `/tmp`, which running test suites may need (2 CPU, 2Gi, 256Mi today). Per-image memory and cpu limits shipped as IMM-2619 (`docs/harness-images.md`); a per-project override and `/tmp` size remain open.
- Runtime public egress (ADR 0002 D2 follow-up).

## 12. Open questions for the owner

Kept as history; the answers are in section 13.

| # | question | options | recommendation |
|---|---|---|---|
| O1 | What does a project override build on? | a. the organization's active image (extends it); b. the stock image (replaces it) | **a**: a project adds to its organization's tools. Rebuilding the organization image then marks every project override built on the old one "base out of date" (O3) |
| O2 | Who edits a project override? | a. Project Manager and above; b. Organization Admin only, like egress | **a**: the image grants nothing a Project Manager lacks (section 10). b if you want one person per organization to own what agents run |
| O3 | When the stock image (every push to `main` that touches the harness) or the organization image changes, what happens to versions built on the old base? | a. rebuild automatically, smoke, activate only if it passes, otherwise keep the old version and flag it; b. flag "base out of date" and leave it to a person | **a**, rate-limited to one rebuild per scope per day. Otherwise a project stays on an old harness for good. Whether an old harness against a newer hub is safe is **unverified** |
| O4 | Builder | a. rootless BuildKit Jobs in `huddle-go-builds`; b. the shared `buildkitd`; c. kaniko | **a** (4.1). Needs a probe first: the namespace PSA level it requires |
| O5 | Builder public egress | a. every public address on 80 and 443; b. an allow-list of registries and mirrors | **a** for v1: the builder holds nothing secret. b later if exfiltration of build output matters |
| O6 | Limits | build 20 min, image 2 GiB compressed, start deadline 5 min for custom images, retention active plus 5 | as listed; say if you want larger images (pull time is the cost) |
| O7 | The registry is unauthenticated | a. accept, with digest pins and label-tied repositories (5 B); b. add registry authentication before custom images ship; c. add image signing | **a** now, with b filed for the homelab as its own issue: it also protects the stock and release images, which are exposed today |
| O8 | Add `buildkit` to the egress floor | a. yes; b. no | **a**, independent of the rest (9) |

## 13. Decisions (record, 2026-11-19)

The owner accepted every recommendation of section 12 as written.

| # | question | decision |
|---|---|---|
| O1 | What a project override builds on | a: the organization's active image; an organization rebuild marks overrides built on the old one "base out of date" |
| O2 | Who edits a project override | a: Project Manager and above (`HarnessImages: Create`, `Patch` in the project); organization versions stay Organization Admin and Owner |
| O3 | Versions built on an old base | a: rebuild automatically, smoke, activate only if it passes, otherwise keep the old version and flag it; at most one rebuild per scope per day |
| O4 | Builder | a: rootless BuildKit Jobs in `huddle-go-builds` (and `huddle-go-prod-builds`), after the probe (child 1) settles the Pod Security level it needs |
| O5 | Builder public egress | a: every public address on TCP 80 and 443 for v1 |
| O6 | Limits | as given: build 20 minutes, image 2 GiB compressed, start deadline 5 minutes for custom images, retention the active version plus 5 most recent `ready` ones |
| O7 | The unauthenticated registry | a: accept, with digest pins and label-tied repositories (section 5 B); registry authentication filed as a separate homelab issue |
| O8 | `buildkit` in the egress floor | yes, independently of the rest |

## 14. Proposed child issues

In order; each names its tests and docs, as ADR 0002's did.

1. **Probe: rootless BuildKit Job on this cluster (estimate 2).** A throwaway Job in a scratch namespace: the PSA level, seccomp and AppArmor settings it needs, push to `registry.registry.svc:5000` by digest, registry cache export, a pull of the result as `192.168.77.10:30500/...`; measure registry use. Settles O4's cost before anything else is built.
2. **Infra: builds namespace, RBAC, NetworkPolicies, quota and build-Job admission (estimate 5).** `deploy/dev` and `deploy/prod`, the policy of 4.2 with cel-go mutants in `deploy_agents_cel_test.go`, prod mirror pinned by `TestProdMirrorsDev`; an admin applies it.
3. **Data and API: harness image versions (estimate 5).** Migration (`harness_images`, the two pointers, `harness_image_events`); routes to create a version, list, get, activate, roll back and remove an override, under organizations and projects; `HarnessImages` in `roles/roles.go` and `docs/roles.md`; Dockerfile parsing and refusals (3.3); OpenAPI regenerated.
4. **Builder: compose, run, stream, record (estimate 5).** The composed Dockerfile, the Job from the fixed template, log streaming as server-sent events, digest and size from BuildKit's metadata, the size and time limits, cache scopes, the queue.
5. **Smoke run and contract check (estimate 3).** The smoke Job of 6.2, its stored output, `ready` only on both passing.
6. **Launch: resolve and admit custom images (estimate 5).** Resolution order (3.1), the `huddle-go/organization` label, `kube.Driver.validate` and `kube.Options` for the prefix, the admission branches of section 5 with mutants, the longer start deadline for custom images, the image recorded on the launch.
7. **UI: editor, builds, versions (estimate 5).** Organization page and a project edit tab: editor, live build log, smoke output, version list, activate, roll back, remove override, read-only for Contributors.
8. **Retention, pruning and base rebuilds (estimate 3).** Section 8's retention through the registry API, and O3's rebuild policy.
9. **Egress floor: `buildkit` (estimate 1).** If O8 is accepted: `egress.Floor`, both admission literals, the pinning test.
