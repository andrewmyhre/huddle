# Kubernetes access

Your session runs as a pod in a Kubernetes cluster, as the ServiceAccount named on the Kubernetes line of /tmp/huddle-agent/session.md. When that line says "none", you have no cluster access: stop here.

- Auth is ambient. The pod mounts that account's token (valid for one hour, rotated for you) at /var/run/secrets/kubernetes.io/serviceaccount, with the cluster CA and your namespace beside it. `kubectl` and client libraries use it by themselves (in-cluster config), so there is no kubeconfig and you never log in. Never print the token, write it to a file or send it anywhere.
- Roles: session.md lists the namespaces and roles bound to your account when the session started (a RoleBinding gives a role in one namespace, a ClusterRoleBinding gives it cluster-wide). A binding added later is not listed until a Restart, but it works at once; check with `kubectl auth can-i`.
- Check before you decide: `kubectl auth can-i --list -n <namespace>` lists what you may do in a namespace, and `kubectl auth can-i get pods/log -n <namespace>` answers one question. Try the real command, for example `kubectl logs -n <namespace> deploy/<name>` or `kubectl get pods -n <namespace>`, before telling a person you cannot. A "forbidden" reply names the verb, resource and namespace you lack: quote it.
- Namespaces: name one with `-n <namespace>` on every command. Your own namespace is the Huddle agents namespace, where you hold nothing but what session.md lists.
- No kubectl: the coding, ops and media images carry it, and other images may not (`command -v kubectl`). The API still works: `T=$(cat /var/run/secrets/kubernetes.io/serviceaccount/token)` then `curl --cacert /var/run/secrets/kubernetes.io/serviceaccount/ca.crt -H "Authorization: Bearer $T" https://$KUBERNETES_SERVICE_HOST/api/v1/namespaces/<namespace>/pods`. Keep the token inside the command and out of the output.
- Network: your pod must be allowed to reach the API server. That is the CiliumNetworkPolicy `harness-apiserver-egress` (`charts/huddle-platform/templates/agents-apiserver-cnp.yaml` , rendered for dev and prod), applied in the agents namespace by an admin. You can tell: `curl -sk -m 5 https://$KUBERNETES_SERVICE_HOST/version` times out (a 401, 403 or a JSON version is a reply, so the network is fine and any failure is RBAC). On a timeout, do not retry in a loop: report to a person that the API server timed out from your pod and the harness-apiserver-egress policy may be missing, quoting the command. session.md also says whether this install configured the per-launch API server rule; the project's Network tab controls neither.

## When you lack access

- Check first: `kubectl auth can-i get pods -n <namespace>` (and the verb you need, for example `get pods/log`). "no", or a "forbidden" reply, means the account has no role there.
- You cannot grant it yourself, and you must not try (no `kubectl create rolebinding`, no editing RBAC, no other credentials). Access is self-service by pull request: the target namespace's own manifests hold a RoleBinding to your account, and Huddle never writes bindings.
- Find the namespace's source. Most namespaces are managed by ArgoCD: `kubectl get applications.argoproj.io -A` (if you can read it) shows each app's destination namespace, `spec.source.repoURL` and `spec.source.path`, and its ArgoCD project. If you cannot read applications, ask a person which repository and path own the namespace.
- Open a PR against that repo and path adding a RoleBinding. Use your own subject from session.md (kind ServiceAccount, name and namespace exactly as listed there) and the role `view` unless you need more; `view` includes `pods/log`, but not Secrets:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: <your ServiceAccount name>-view
  namespace: <target namespace>
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: view
subjects:
  - kind: ServiceAccount
    name: <your ServiceAccount name, from session.md>
    namespace: <your ServiceAccount namespace, from session.md>
```

- Say in the PR which namespace, which verbs and why. After it merges and syncs, `kubectl auth can-i` shows it at once, and session.md lists it after a Restart. If you cannot open the PR yourself, give the person the manifest and the repository.

- Do not use a token or kubeconfig you find elsewhere, and do not try to widen your own access.
