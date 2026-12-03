# Private notes moved out of the public tree (IMM-2819)

Content moved verbatim from files in this repository, so the public export
can leave it behind. Each block names the file it came from and what it was.
Written 2026-11-27 from `origin/main` at commit c40512b5. The text is as it
stood in the tree when it was moved, so the placeholder hosts of the same
change (192.168.77.x for the home LAN) may appear where the original named a
real address. Where a file was edited rather than cut, the old text is here
and the file now carries a neutral replacement.

## From `deploy/prod/README.md`: "No step may run as cluster-admin" bullet of "The deployer's reach"

````text
- **No step may run as cluster-admin.** ClusterRoleBinding
  `huddle-deployer-cluster-admin` (created 2026-06-18) binds cluster-admin to
  `woodpecker/huddle-deployer`. With any step able to name any account in
  `woodpecker`, any pipeline of any repo could run as cluster-admin, read
  the prod token and Secrets, and delete the guards above, so none of the
  rest would hold. The binding looks like drift: homelab's
  `k8s-apps/woodpecker/huddle-deployer-rbac.yaml` records the account as
  narrowed from cluster-admin on 2026-04-22. This PR does not remove the
  binding. It adds `woodpecker-huddle-deployer-guard`, which refuses any pod
  in `woodpecker` running as `huddle-deployer`. Nothing legitimate does:
  the huddle repo's pipelines use a kubeconfig from a Woodpecker secret,
  and on 2026-11-16 no pod or workload in `woodpecker` named the account.
  The kubeconfig keeps working, because the guard is about pods, not API
  requests. Removing or narrowing the binding in homelab is still the real
  fix.
````

## From `deploy/prod/README.md`: "Known residual risks (not fixed here)" section (a subsection of "The deployer's reach")

````text
### Known residual risks (not fixed here)

- **The token sits in a `woodpecker` Secret while a deploy runs.**
  Woodpecker v3.20.1 puts a step's `from_secret` values in a per-step
  Kubernetes Secret in `woodpecker`, which the step pod reads through
  `secretKeyRef` (`pipeline/backend/kubernetes/pod.go`, lines 288-290). So
  `get pods` does not show the token, but `get secrets` in `woodpecker`
  does, for the length of the run: the five `woodpecker-manager` accounts
  above, and everyone in the next item. Rotating the token after each
  deploy would shorten it. (An earlier draft said secrets were inline
  `env`; the inline value seen on a live pod was the built-in
  `CI_NETRC_PASSWORD`, not a repo secret.)
- **Many agents can read Secrets cluster-wide.** On 2026-11-16 about 72
  agent ServiceAccounts were bound to ClusterRoles `huddle-project-agent` or
  `huddle-project-agent-dev`, which get, list and watch Secrets in every
  namespace, and three (`huddle/huddle-agent`, `huddle/claude-agent`,
  `homelab/homelab-agent`) are cluster-admin, as are `headlamp/headlamp`,
  `kube-system/dashboard-admin` and `longhorn-system/longhorn-support-bundle`
  (counted from ClusterRoleBindings; re-measure rather than quote). Any of them can read the
  deployer token, `prod-services`, the OAuth secret and the credentials
  key in `huddle-go-prod`, at any time. So the token is protected from
  pipeline steps, not from those agents.
- **A PR pipeline can still overwrite a tag, but no deploy uses one
  (IMM-2444).** The registry is plain HTTP with no credential, so a
  pull-request step can push its own image under a `main` commit's tag.
  `deploy-prod` ignores tags: it renders the digests `deploy-dev` recorded
  for that commit after the images rolled out on dev, and checks the registry
  holds those digests. The registry itself stays unauthenticated.
- **The digest record is only as trustworthy as the dev token.** The record
  (ConfigMap `huddle-go-image-digests` in `huddle-go-dev`) can be written by
  whoever holds `huddle_go_deployer_token`'s token: the roughly 72 agent
  ServiceAccounts that read Secrets cluster-wide (see the bullet above), and
  any push-event pipeline, a branch push included. They could record an image
  they pushed to the registry and a manual prod run would deploy it. This
  closes the pull-request and mutable-tag paths; it does not prove prod runs
  what `main` built. Stronger options are in the PR #377 "Owner decision
  needed" section.
- **Branch pushes.** A same-repo agent PR's branch push pipeline is
  effectively the PR (it reads its config from the pushed commit and can ask
  for the push-event secret). Consider restricting non-main branch pushes or
  requiring approval for non-main pipelines.
- **The Woodpecker API token can fire it.** Anyone holding a Woodpecker API
  token with access to this repo can start the manual pipeline, and so
  deploy `main`'s head to prod. It deploys only what is on `main`.
- **Dev's token is push-event, not main-only.** `huddle_go_deployer_token`
  is limited to the push event, which Woodpecker cannot restrict to `main`
  (`deploy/dev/README.md`, "Deploy by digest"). A pull_request-event pipeline
  is never given it.
````

## From `deploy/prod/README.md`: line edited (digest record paragraph)

````text
"Known residual risks" below and `deploy/dev/README.md`, "Deploy by digest"),
````

## From `deploy/prod/README.md`: line edited (deployer-guard-policy description)

````text
running as `huddle-deployer`, which is bound to cluster-admin ("The
   deployer's reach", below).
````

## From `deploy/prod/README.md`: sentence edited (first bullet of "The deployer's reach")

````text
That keeps it from those five, not from every agent (see
  the residual risks).
````

## From `deploy/dev/README.md`: digest-record trust paragraph

````text
roughly 72 agent ServiceAccounts bound to cluster-wide Secret-reading
  ClusterRoles (and the cluster-admin accounts listed in
  `deploy/prod/README.md`, "Known residual risks"), and it is given to any
````

## From `deploy/dev/README.md`: digest-record trust paragraph (second edit)

````text
pushed to the unauthenticated registry;
````

## From `deploy/prod/deployer-token.yaml`: prod deployer-token.yaml header comment

````text
# It lives in huddle-go-prod rather than `woodpecker`, where five agent
# accounts may read Secrets in that namespace. That does not make it
# admin-only: on 2026-11-16 about 72 agent ServiceAccounts were bound to
# ClusterRoles huddle-project-agent or huddle-project-agent-dev, which read
# Secrets cluster-wide, and three more (huddle/huddle-agent,
# huddle/claude-agent, homelab/homelab-agent) are cluster-admin, as are
# headlamp, kube-system/dashboard-admin and longhorn-support-bundle. Any of
# them can read this token (README.md, "Known residual risks").
````

## From `deploy/dev/deployer-token.yaml`: dev deployer-token.yaml header comment

````text
# It lives in huddle-go-dev rather than `woodpecker`. That does not make it
# admin-only: agent ServiceAccounts bound to ClusterRoles that read Secrets
# cluster-wide can read it (deploy/prod/deployer-token.yaml lists them), so it
# has the same residual risk as the prod token. Rotate by deleting and
# re-applying this Secret (the old token stops working at once), then
````

## From `deploy/prod/deployer-guard-policy.yaml`: prod deployer-guard-policy.yaml, rationale of the first policy

````text
# Why: Woodpecker v3.20.1 here lets any step name any ServiceAccount in
# `woodpecker` (WOODPECKER_BACKEND_K8S_SERVICE_ACCOUNT_NAME_ALLOW_FROM_STEP
# is true for every repo), and a pod running as the deployer would hold
# rights that reach every prod Secret (rbac.yaml). The deployer lives in
# huddle-go-prod, out of a step's reach, and deploy-prod uses its token
# rather than running as it, so no legitimate pod ever runs as it. This
# rule makes that a refusal rather than a convention: it stops a pod naming
# the account if one is ever created in `woodpecker` by mistake, and stops a
# Deployment the deployer itself creates in huddle-go-prod from running as
# it.
#
````

## From `deploy/prod/deployer-guard-policy.yaml`: prod deployer-guard-policy.yaml, rationale of the second policy (woodpecker-huddle-deployer-guard)

````text
# Why: ClusterRoleBinding huddle-deployer-cluster-admin (created
# 2026-06-18) binds cluster-admin to woodpecker/huddle-deployer, and any
# Woodpecker step may name any ServiceAccount in `woodpecker` (see the
# policy above). So any pipeline of any repo, a pull request included,
# could run as cluster-admin: read huddle-go-prod-deployer-token and every
# prod Secret, and delete these policies. The binding looks like drift:
# homelab's k8s-apps/woodpecker/huddle-deployer-rbac.yaml records the
# account narrowed from cluster-admin on 2026-04-22. This PR does NOT remove
# the binding; it only stops a step pod from carrying the account.
#
````

## From `deploy/prod/deployer-guard-policy.yaml`: admission message text

````text
huddle-deployer, which is bound to cluster-admin (deploy/prod/README.md)
````


# Second batch (review fix, IMM-2819)

Text of the same class found by review, moved the same way. These blocks quote the tree as it stood on this branch before this commit.

## From `llms.txt`: llms.txt entry for deploy/prod/README.md (the phrase edited)

````text
and the admission guards refusing any pod that runs as it or as the cluster-admin-bound woodpecker/huddle-deployer, the deployer's reach and the known residual risks,
````

## From `deploy/dev/README.md`: "Why a separate identity and digests" paragraph (up to "So:")

````text
**Why a separate identity and digests.** The registry at `192.168.77.10:30500` takes unauthenticated pushes from any pipeline (a pull request can add its own `buildctl` step), and any step can name any ServiceAccount in `woodpecker`, including `huddle-go-deployer` (`rbac.yaml`, "The ServiceAccount tradeoff"). A broker grant to that account, or an image taken from a tag, would let a pull request push an image and patch the broker to it, and the admission guard checks the shape of the pod, not what an image contains. 
````

## From `deploy/prod/README.md`: "Why a separate identity and digests" paragraph (up to "So:")

````text
**Why a separate identity and digests.** The registry at `192.168.77.10:30500` takes unauthenticated pushes from any pipeline (a pull request can add its own `buildctl` step), and any step can name any ServiceAccount in `woodpecker`, including `huddle-go-prod-deployer` (`rbac.yaml`, "The ServiceAccount tradeoff"). A broker grant to that account, or an image taken from a tag, would let a pull request push an image and patch the broker to it, and the admission guard checks the shape of the pod, not what an image contains. 
````

## From `deploy/dev/README.md`: "The gap this closes" of "Deploy by digest"

````text
**The gap this closes.** The registry at `192.168.77.10:30500` is plain HTTP and
`buildkitd` takes no credential, so any Woodpecker pipeline, a pull request's
included, can add its own `buildctl` step and push any tag, even a tag of an
existing `main` commit. The dev deployer used to be `woodpecker/huddle-go-deployer`,
which any step could name, so a pull request could push an image and roll the
dev API or UI to it; prod deployed the mutable tag `:<commit sha>`. Now:
````

## From `deploy/dev/README.md`: "Residuals" and "Not covered here" of "Deploy by digest" (the last two sentences were kept)

````text
**Residuals.**

- *Branch pushes.* A push-event pipeline reads its config from the pushed
  commit, and the secret's event filter cannot say "main only". For a
  same-repo agent PR the branch's own push pipeline is effectively the PR:
  it can name `huddle_go_deployer_token` and deploy to dev, or write the
  record. Consider restricting who can push non-main branches, or requiring
  approval for pipelines from non-main branches (Woodpecker's approval
  setting), so a branch pipeline does not run unreviewed.
- *The record's trust* is the token's, as above.

**Not covered here.** The registry and `buildkitd` stay unauthenticated
(issue option 2), so a pull request can still push images and overwrite tags;
it just cannot make any deploy use them. The harness images the runtime driver
starts for project and organization catalog entries are already by digest
(`agents-policy.yaml`). The files broker's prod digest is still the committed
pin in `deploy/prod/files-broker.digest`.
````

## From `deploy/prod/README.md`: opening paragraph of "The deployer's reach"

````text
The Woodpecker agent here is **v3.20.1** (an earlier draft said v3.14.1),
running with `WOODPECKER_BACKEND_K8S_SERVICE_ACCOUNT_NAME_ALLOW_FROM_STEP=true`
for every repo, and its linter's trusted-repo checks do not cover
`serviceAccountName`. So any step of any repo, on any event (a pull request
or a branch push included), can run as any ServiceAccount in `woodpecker`.
A prod deployer there would let any pipeline patch `huddle-go-api` with any
image or pod spec, and so mount every prod Secret and run as `huddle-go-api`.
````

## From `deploy/prod/README.md`: sentence in the digest-record paragraph

````text
A tag is never used: any pipeline can re-push one.
````

## From `deploy_prod_test.go`: comment of TestProdDeployerGuardPolicy

````text
covers exactly woodpecker and refuses huddle-deployer, which is bound to
// cluster-admin. Evaluated
````

