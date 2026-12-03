/**
 * The RoleBinding a namespace's owner adds to its manifests so a Huddle
 * project's agents can use the Kubernetes API there (IMM-2964). Huddle writes
 * no binding itself: this text is copied by a person, or by the agent that opens
 * the pull request. It is the same manifest agentdocs/pages/llms/kubernetes.md
 * gives agents (ProjectKubernetes.test.ts compares the two), so a change to one
 * is a change to both.
 */

export const KUBE_ROLES = ['view', 'edit', 'admin'] as const;
export type KubeRole = (typeof KUBE_ROLES)[number];

/** A namespace name: a DNS-1123 label (at most 63 lowercase letters, digits and hyphens, not starting or ending with a hyphen). */
export function validNamespace(ns: string): boolean {
	return ns.length <= 63 && /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/.test(ns);
}

export interface RoleBindingInput {
	/** The namespace the binding is added to. */
	namespace: string;
	role: KubeRole;
	/** The project's ServiceAccount: its name and namespace, exactly as the API gives them. */
	serviceAccount: string;
	serviceAccountNamespace: string;
}

/** The manifest, ending in a newline. */
export function renderRoleBinding(i: RoleBindingInput): string {
	return `apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: ${i.serviceAccount}-${i.role}
  namespace: ${i.namespace}
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: ${i.role}
subjects:
  - kind: ServiceAccount
    name: ${i.serviceAccount}
    namespace: ${i.serviceAccountNamespace}
`;
}
