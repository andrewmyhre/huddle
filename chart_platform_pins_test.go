package huddle

import (
	"fmt"
	"sort"
	"strings"
	"testing"
)

// IMM-3126: content pins for charts/huddle-platform objects that no other test
// reads. Until IMM-3126 two equivalence tests compared the charts with the raw
// deploy/<env> files, which caught any change to any object. They went with the
// raw files, so every object they were the only guard on needs a test of its
// own. Each pin below says which mutation of the chart it kills; the PR
// description lists the survey that found them.

const platformSyncWaveAnnotation = "argocd.argoproj.io/sync-wave"

// platformRendered is the platform chart as helm renders it for env, with the
// chart's own labels and annotations kept, keyed apiVersion kind ns/name.
func platformRendered(t *testing.T, env string) map[string]map[string]any {
	t.Helper()
	return platformSplit(t, platformHelmTemplate(t, env))
}

func platformMeta(o map[string]any) map[string]any {
	md, _ := o["metadata"].(map[string]any)
	return md
}

func sortedKeys(m map[string]map[string]any) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// TestPlatformDefaultDenyIsDenyAll: the agents namespace's default-deny
// NetworkPolicy selects every pod, covers both directions and allows nothing.
// A mutant that adds an allow-all rule, drops a policy type or narrows the pod
// selector was caught only by the equivalence test.
func TestPlatformDefaultDenyIsDenyAll(t *testing.T) {
	for _, env := range []string{"dev", "prod"} {
		e := envFor(env)
		o := envObj(t, env, "NetworkPolicy", e.agentsNS, "default-deny")
		spec, _ := o["spec"].(map[string]any)
		sel, ok := spec["podSelector"].(map[string]any)
		if !ok || len(sel) != 0 {
			t.Errorf("%s: default-deny podSelector = %v, want {} (every pod)", env, spec["podSelector"])
		}
		if got := fmt.Sprint(spec["policyTypes"]); got != "[Ingress Egress]" {
			t.Errorf("%s: default-deny policyTypes = %s, want [Ingress Egress]", env, got)
		}
		for _, k := range []string{"ingress", "egress"} {
			if _, has := spec[k]; has {
				t.Errorf("%s: default-deny has %s rules (%v); it must allow nothing", env, k, spec[k])
			}
		}
		for k := range spec {
			if k != "podSelector" && k != "policyTypes" {
				t.Errorf("%s: default-deny carries spec.%s; it is exactly podSelector and policyTypes", env, k)
			}
		}
	}
}

// TestPlatformObjectsCarryTheVersionLabel: the drift guard (IMM-3120) reads
// huddle-go/platform-version, so every object the chart renders carries it,
// equal to Chart.yaml's version.
func TestPlatformObjectsCarryTheVersionLabel(t *testing.T) {
	version := platformChartVersion(t)
	for _, env := range []string{"dev", "prod"} {
		objs := platformRendered(t, env)
		if len(objs) < 40 {
			t.Fatalf("%s: only %d objects rendered; the check is vacuous", env, len(objs))
		}
		for _, k := range sortedKeys(objs) {
			labels, _ := platformMeta(objs[k])["labels"].(map[string]any)
			if labels[platformVersionLabel] != version {
				t.Errorf("%s: %s label %s = %v, want %q", env, k, platformVersionLabel, labels[platformVersionLabel], version)
			}
		}
	}
}

// TestPlatformKeepAnnotationOnlyOnNamespacesAndVolume: every Namespace and the
// files PersistentVolume carry Prune=false,Delete=false so a prune-ticked Argo
// sync can never delete one, and nothing else carries it.
func TestPlatformKeepAnnotationOnlyOnNamespacesAndVolume(t *testing.T) {
	for _, env := range []string{"dev", "prod"} {
		objs := platformRendered(t, env)
		keepers := 0
		for _, k := range sortedKeys(objs) {
			o := objs[k]
			anns, _ := platformMeta(o)["annotations"].(map[string]any)
			keep := o["kind"] == "Namespace" || o["kind"] == "PersistentVolume"
			if keep {
				keepers++
			}
			got, has := anns[platformKeepAnnotation]
			switch {
			case keep && got != platformKeepValue:
				t.Errorf("%s: %s annotation %s = %v, want %q", env, k, platformKeepAnnotation, got, platformKeepValue)
			case !keep && has:
				t.Errorf("%s: %s carries %s but is not a Namespace or PersistentVolume", env, k, platformKeepAnnotation)
			}
		}
		if keepers != 3 {
			t.Errorf("%s: %d Namespaces and PersistentVolumes, want 3 (app, agents, files volume)", env, keepers)
		}
	}
}

// TestPlatformAdmissionPoliciesApplyBeforeRBAC (IMM-3126): Argo applies a lower
// sync wave first, so every ValidatingAdmissionPolicy and Binding is in wave -1
// (before the default wave 0 that holds the Roles and bindings) and no other
// object has a wave. Without it Argo's default kind order applies the RBAC
// before the policy that constrains it (docs/install.md, "Ordering inside the
// platform chart").
func TestPlatformAdmissionPoliciesApplyBeforeRBAC(t *testing.T) {
	for _, env := range []string{"dev", "prod"} {
		objs := platformRendered(t, env)
		policies, rbac := 0, 0
		for _, k := range sortedKeys(objs) {
			o := objs[k]
			anns, _ := platformMeta(o)["annotations"].(map[string]any)
			wave, has := anns[platformSyncWaveAnnotation]
			kind, _ := o["kind"].(string)
			switch {
			case kind == "ValidatingAdmissionPolicy" || kind == "ValidatingAdmissionPolicyBinding":
				policies++
				if wave != "-1" {
					t.Errorf("%s: %s sync-wave = %v, want \"-1\" (before the RBAC)", env, k, wave)
				}
			case has:
				t.Errorf("%s: %s carries sync-wave %v; only the admission policies and bindings are ordered", env, k, wave)
			}
			if strings.Contains(kind, "Role") {
				rbac++
			}
		}
		if policies < 14 || rbac < 10 {
			t.Errorf("%s: %d policies and bindings, %d RBAC objects rendered; the check is vacuous", env, policies, rbac)
		}
	}
}

// envObj finds one object in what both charts render for env, as the loader
// sees it (the chart's own metadata stripped).
func envObj(t *testing.T, env, kind, ns, name string) map[string]any {
	t.Helper()
	objs, err := envObjects(env)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range objs {
		md := platformMeta(o)
		objNS, _ := md["namespace"].(string)
		if o["kind"] == kind && md["name"] == name && objNS == ns {
			return o
		}
	}
	t.Fatalf("%s: no %s %s/%s", env, kind, ns, name)
	return nil
}

func envFor(env string) deployEnv {
	if env == "prod" {
		return prodEnv
	}
	return devEnv
}

func nested(o map[string]any, path ...string) any {
	var cur any = o
	for _, p := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[p]
	}
	return cur
}

// TestFilesRootVolumeAndClaimArePinned: the files volume is a static NFS
// volume, Retain, one terabyte, ReadWriteMany, with the mount options the
// broker needs, bound to exactly one claim in the agents namespace, and the
// claim asks for the same size and names the volume with no storage class.
// Mutants that shrank the volume or claim, dropped `hard` or `noatime`, or put a
// storage class on the volume were caught only by the equivalence test.
func TestFilesRootVolumeAndClaimArePinned(t *testing.T) {
	for _, env := range []string{"dev", "prod"} {
		e := envFor(env)
		pv := envObj(t, env, "PersistentVolume", "", strings.TrimSuffix(e.policy, "api-")+"agents-files-root")
		if got := fmt.Sprint(nested(pv, "spec", "capacity", "storage")); got != "1Ti" {
			t.Errorf("%s: PV capacity = %s, want 1Ti", env, got)
		}
		if got := fmt.Sprint(nested(pv, "spec", "accessModes")); got != "[ReadWriteMany]" {
			t.Errorf("%s: PV accessModes = %s", env, got)
		}
		if got := nested(pv, "spec", "persistentVolumeReclaimPolicy"); got != "Retain" {
			t.Errorf("%s: PV reclaim policy = %v, want Retain (deleting the claim must not delete the files)", env, got)
		}
		if sc, has := nested(pv, "spec").(map[string]any)["storageClassName"]; !has || sc != "" {
			t.Errorf("%s: PV storageClassName = %v (present %v), want the explicit empty string (static volume)", env, sc, has)
		}
		if got := fmt.Sprint(nested(pv, "spec", "mountOptions")); got != "[nfsvers=4.2 hard noatime]" {
			t.Errorf("%s: PV mountOptions = %s, want [nfsvers=4.2 hard noatime]", env, got)
		}
		if got := fmt.Sprint(nested(pv, "spec", "claimRef")); got != "map[name:huddle-files-root namespace:"+e.agentsNS+"]" {
			t.Errorf("%s: PV claimRef = %s", env, got)
		}
		if p, _ := nested(pv, "spec", "nfs", "path").(string); !strings.HasSuffix(p, "/"+e.agentsNS) {
			t.Errorf("%s: PV nfs path = %q, want a folder named for the agents namespace", env, p)
		}

		pvc := envObj(t, env, "PersistentVolumeClaim", e.agentsNS, "huddle-files-root")
		if got := fmt.Sprint(nested(pvc, "spec", "resources", "requests", "storage")); got != "1Ti" {
			t.Errorf("%s: claim storage request = %s, want 1Ti (the volume's size)", env, got)
		}
		if got := nested(pvc, "spec", "volumeName"); got != pv["metadata"].(map[string]any)["name"] {
			t.Errorf("%s: claim volumeName = %v, want the files volume", env, got)
		}
		if sc, has := nested(pvc, "spec").(map[string]any)["storageClassName"]; !has || sc != "" {
			t.Errorf("%s: claim storageClassName = %v (present %v), want the explicit empty string", env, sc, has)
		}
		if got := fmt.Sprint(nested(pvc, "spec", "accessModes")); got != "[ReadWriteMany]" {
			t.Errorf("%s: claim accessModes = %s", env, got)
		}
	}
}

// TestFilesBrokerNetworkPolicyAllowsOnlyTheAPI: the broker accepts TCP 8081
// from the API pods in the app namespace and nothing else, and may open no
// connection of its own (egress listed as a policy type with no rules).
func TestFilesBrokerNetworkPolicyAllowsOnlyTheAPI(t *testing.T) {
	for _, env := range []string{"dev", "prod"} {
		e := envFor(env)
		np := envObj(t, env, "NetworkPolicy", e.agentsNS, "huddle-files-broker")
		if got := fmt.Sprint(nested(np, "spec", "podSelector")); got != "map[matchLabels:map[app.kubernetes.io/name:huddle-files]]" {
			t.Errorf("%s: broker policy podSelector = %s", env, got)
		}
		if got := fmt.Sprint(nested(np, "spec", "policyTypes")); got != "[Ingress Egress]" {
			t.Errorf("%s: broker policyTypes = %s, want [Ingress Egress]", env, got)
		}
		if eg, ok := nested(np, "spec", "egress").([]any); has(np, "egress") && (!ok || len(eg) != 0) {
			t.Errorf("%s: broker policy allows egress %v; it may open no connection", env, nested(np, "spec", "egress"))
		}
		ing, _ := nested(np, "spec", "ingress").([]any)
		if len(ing) != 1 {
			t.Fatalf("%s: broker policy has %d ingress rules, want 1", env, len(ing))
		}
		want := "map[from:[map[namespaceSelector:map[matchLabels:map[kubernetes.io/metadata.name:" + e.ns + "]] podSelector:map[matchLabels:map[app.kubernetes.io/name:huddle-go-api]]]] ports:[map[port:8081 protocol:TCP]]]"
		if got := fmt.Sprint(ing[0]); got != want {
			t.Errorf("%s: broker ingress rule = %s, want %s", env, got, want)
		}
	}
}

func has(o map[string]any, key string) bool {
	_, ok := nested(o, "spec").(map[string]any)[key]
	return ok
}

// TestFilesDeployerServiceAccountMountsNoToken: the broker deployer is reached
// only by its token Secret from outside the cluster, so its ServiceAccount
// never mounts a token into a pod.
func TestFilesDeployerServiceAccountMountsNoToken(t *testing.T) {
	for _, env := range []string{"dev", "prod"} {
		sa := envObj(t, env, "ServiceAccount", envFor(env).agentsNS, "huddle-files-deployer")
		if got, has := sa["automountServiceAccountToken"]; !has || got != false {
			t.Errorf("%s: huddle-files-deployer automountServiceAccountToken = %v (present %v), want false", env, got, has)
		}
	}
}

// TestPlatformBindingsNameRealRoles: every RoleBinding and ClusterRoleBinding
// the chart renders refers to the RBAC API group, to a Role or ClusterRole of
// the kind it says that the chart also renders, and has at least one subject.
// Deleting the apiGroup (the API server refuses the object) or renaming a
// Role without its binding was caught only by the equivalence test.
func TestPlatformBindingsNameRealRoles(t *testing.T) {
	for _, env := range []string{"dev", "prod"} {
		objs, err := envObjects(env)
		if err != nil {
			t.Fatal(err)
		}
		roles := map[string]bool{}
		for _, o := range objs {
			if o["kind"] == "Role" || o["kind"] == "ClusterRole" {
				md := platformMeta(o)
				roles[fmt.Sprintf("%v %v/%v", o["kind"], md["namespace"], md["name"])] = true
			}
		}
		n := 0
		for _, o := range objs {
			if o["kind"] != "RoleBinding" && o["kind"] != "ClusterRoleBinding" {
				continue
			}
			md := platformMeta(o)
			id := fmt.Sprintf("%v %v/%v", o["kind"], md["namespace"], md["name"])
			n++
			ref, _ := o["roleRef"].(map[string]any)
			if ref["apiGroup"] != "rbac.authorization.k8s.io" {
				t.Errorf("%s: %s roleRef.apiGroup = %v", env, id, ref["apiGroup"])
			}
			key := fmt.Sprintf("%v %v/%v", ref["kind"], md["namespace"], ref["name"])
			if ref["kind"] == "ClusterRole" {
				key = fmt.Sprintf("ClusterRole <nil>/%v", ref["name"])
			}
			if !roles[key] {
				t.Errorf("%s: %s refers to %v %v, which the charts do not render", env, id, ref["kind"], ref["name"])
			}
			if subs, _ := o["subjects"].([]any); len(subs) == 0 {
				t.Errorf("%s: %s has no subjects", env, id)
			}
		}
		if n < 8 {
			t.Errorf("%s: only %d bindings rendered; the check is vacuous", env, n)
		}
	}
}
