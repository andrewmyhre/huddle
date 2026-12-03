// Package egress is what the API knows about in-cluster egress targets
// (ADR 0002, section 3.1): the hard floor no project may ever reach, the
// label that hides a namespace or a Service, and discovery, which lists
// every namespace and Service outside the floor and says which Service
// ports a pod selector rule could reach.
//
// Discovery says what exists; it grants nothing. Which targets a project
// may reach is its allow-list (IMM-2464), which an Organization Admin sets.
package egress

import (
	"slices"
	"strings"
)

// The hard floor: namespaces that are never listed, never selectable and
// refused by admission whatever the API sends. A namespace is in it if its
// name is exactly one of floor, or starts with one of floorPrefixes. The
// same in dev and prod. deploy/dev and deploy/prod's agents-policy.yaml
// write them as the netpol policy's variables.floorNamespaces and
// variables.floorPrefixes literals, and deploy_agents_cel_test.go pins both
// to these.
//
// ingress-nginx is in it because the ingress controller forwards by Host
// header to every Ingress in the cluster, so a rule to its pods would reach
// Services in namespaces nobody allowed, the Huddle API's own included. The
// rest were added by the owner on 2026-11-19: the registry, CI and GitOps
// (woodpecker, argocd), storage and infrastructure controllers, the secret
// namespaces, and pai.
var floor = []string{
	"kube-system", "kube-public", "kube-node-lease",
	"ingress-nginx",
	"registry", "woodpecker", "argocd", "longhorn-system", "crossplane-system",
	"cilium-secrets", "common-secrets", "pai",
}

// floorPrefixes are name prefixes in the floor (owner, 2026-11-19):
// "huddle" covers the old Huddle (huddle, huddle-1812, huddle-test) and
// every huddle-go namespace (huddle-go-dev, -prod, -agents, -prod-agents,
// -test); "proj-" covers the old Huddle's per-project namespaces.
var floorPrefixes = []string{"huddle", "proj-"}

// The core is the part of the floor no project may ever be granted (owner
// decision, 2026-11-30, ADR 0002 D1 and 3.2 amended; IMM-2913): Huddle Go
// itself (every namespace starting "huddle-go": the API, Postgres, Redis),
// every other project's sessions (every namespace starting "proj-") and the
// two secret namespaces and ingress-nginx (the ingress controller forwards by
// Host header to every Ingress in the cluster, the Huddle Go API's own
// included, so a grant of it would reach the core by another door). The rest of the floor (kube-system, the old
// "huddle" namespaces, the registry, CI and so on) is GRANTABLE: left out of
// a whole-cluster entry and of discovery, but reachable by a project the
// global Admin grants it to. The same in dev and prod: deploy/*/
// agents-policy.yaml writes them as variables.coreNamespaces and
// variables.corePrefixes, pinned to these by deploy_agents_cel_test.go.
var (
	core         = []string{"ingress-nginx", "cilium-secrets", "common-secrets"}
	corePrefixes = []string{"huddle-go", "proj-"}
)

// Core is the core's exact names, in a fresh slice.
func Core() []string { return slices.Clone(core) }

// CorePrefixes is the core's name prefixes, in a fresh slice.
func CorePrefixes() []string { return slices.Clone(corePrefixes) }

// InCore reports whether namespace is in the core, which is never grantable:
// exactly one of its names, or starting with one of its prefixes. The core is
// part of the floor.
func InCore(namespace string) bool {
	return slices.Contains(core, namespace) ||
		slices.ContainsFunc(corePrefixes, func(p string) bool { return strings.HasPrefix(namespace, p) })
}

// Grantable reports whether the global Admin may grant a project namespace:
// it is in the floor and not in the core.
func Grantable(namespace string) bool { return InFloor(namespace) && !InCore(namespace) }

// Floor is the floor's exact names, in a fresh slice.
func Floor() []string { return slices.Clone(floor) }

// FloorPrefixes is the floor's name prefixes, in a fresh slice.
func FloorPrefixes() []string { return slices.Clone(floorPrefixes) }

// InFloor reports whether namespace is in the hard floor: exactly one of
// its names, or starting with one of its prefixes.
func InFloor(namespace string) bool {
	return slices.Contains(floor, namespace) ||
		slices.ContainsFunc(floorPrefixes, func(p string) bool { return strings.HasPrefix(namespace, p) })
}

// HiddenLabel on a Namespace or a Service, with the value HiddenValue,
// hides it from discovery: not listed, not selectable. Any other value, or
// no label, means visible. It is a convenience enforced only by the API; the
// floor is the security boundary. Only whoever administers a namespace can
// set it, since no Huddle role grants patch on Namespaces or Services.
const (
	HiddenLabel = "huddle-go/hidden"
	HiddenValue = "true"
)

// hidden reports whether labels hide their object.
func hidden(labels map[string]string) bool { return labels[HiddenLabel] == HiddenValue }
