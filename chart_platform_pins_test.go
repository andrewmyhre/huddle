package huddle

import (
	"fmt"
	"sort"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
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
		if len(objs) < 25 {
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
		if policies < 14 || rbac < 6 {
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
		if n < 5 {
			t.Errorf("%s: only %d bindings rendered; the check is vacuous", env, n)
		}
	}
}

// podLabelsAndPorts returns the labels and the container ports (name or number
// as a string) of a Deployment's pod template, and its selector labels.
func podLabelsAndPorts(d map[string]any) (labels, selector map[string]any, ports map[string]bool) {
	labels, _ = nested(d, "spec", "template", "metadata", "labels").(map[string]any)
	selector, _ = nested(d, "spec", "selector", "matchLabels").(map[string]any)
	ports = map[string]bool{}
	cs, _ := nested(d, "spec", "template", "spec", "containers").([]any)
	for _, c := range cs {
		ps, _ := c.(map[string]any)["ports"].([]any)
		for _, p := range ps {
			pm, _ := p.(map[string]any)
			if n, ok := pm["name"].(string); ok {
				ports[n] = true
			}
			ports[fmt.Sprint(pm["containerPort"])] = true
		}
	}
	return
}

// TestAppServicesReachTheirPods (IMM-3126): each app Service selects the pods
// of the Deployment of the same name, on the ports that Deployment exposes, and
// that Deployment's own selector is non-empty and matches its pod labels. A
// mutant that dropped or renamed a selector key, a port or a targetPort left
// the Service routing to nothing and was caught only by the equivalence test.
func TestAppServicesReachTheirPods(t *testing.T) {
	type svc struct {
		name, ns string
		ports    string // "name:port->targetPort,..." in order
	}
	for _, env := range []string{"dev", "prod"} {
		e := envFor(env)
		for _, s := range []svc{
			{"huddle-go-api", e.ns, "http:80->http,hub:9090->hub"},
			{"huddle-go-ui", e.ns, "http:80->http"},
			{"postgres", e.ns, ":5432->5432"},
			{"redis", e.ns, ":6379->6379"},
			{"huddle-files", e.agentsNS, "http:80->http"},
		} {
			sv := envObj(t, env, "Service", s.ns, s.name)
			dep := envObj(t, env, "Deployment", s.ns, s.name)
			labels, selector, ports := podLabelsAndPorts(dep)
			if len(selector) == 0 {
				t.Errorf("%s: Deployment %s has no selector", env, s.name)
			}
			for k, v := range selector {
				if labels[k] != v {
					t.Errorf("%s: Deployment %s selector %s=%v is not in its pod labels %v", env, s.name, k, v, labels)
				}
			}
			sel, _ := nested(sv, "spec", "selector").(map[string]any)
			if len(sel) == 0 {
				t.Errorf("%s: Service %s has no selector", env, s.name)
			}
			for k, v := range sel {
				if labels[k] != v {
					t.Errorf("%s: Service %s selects %s=%v, which the pods of Deployment %s (labels %v) do not carry", env, s.name, k, v, s.name, labels)
				}
			}
			var got []string
			ps, _ := nested(sv, "spec", "ports").([]any)
			for _, p := range ps {
				pm, _ := p.(map[string]any)
				name, _ := pm["name"].(string)
				got = append(got, fmt.Sprintf("%s:%v->%v", name, pm["port"], pm["targetPort"]))
				if !ports[fmt.Sprint(pm["targetPort"])] {
					t.Errorf("%s: Service %s targets %v, which Deployment %s does not expose (%v)", env, s.name, pm["targetPort"], s.name, ports)
				}
			}
			if strings.Join(got, ",") != s.ports {
				t.Errorf("%s: Service %s ports = %v, want %s", env, s.name, got, s.ports)
			}
		}
	}
}

// TestPostgresClaimAndHarnessCNPArePinned: the Postgres data claim (adopted by
// name at the cutover; an immutable spec) is 5Gi ReadWriteOnce on the fast
// class, and the API-server egress policy selects exactly the harness pods and
// opens TCP 6443 to the kube-apiserver entity alone.
func TestPostgresClaimAndHarnessCNPArePinned(t *testing.T) {
	for _, env := range []string{"dev", "prod"} {
		e := envFor(env)
		pvc := envObj(t, env, "PersistentVolumeClaim", e.ns, "postgres-data")
		if got := fmt.Sprint(nested(pvc, "spec")); got != "map[accessModes:[ReadWriteOnce] resources:map[requests:map[storage:5Gi]] storageClassName:fast]" {
			t.Errorf("%s: postgres-data spec = %s", env, got)
		}
		cnp := envObj(t, env, "CiliumNetworkPolicy", e.agentsNS, "harness-apiserver-egress")
		if got := fmt.Sprint(nested(cnp, "spec")); got != "map[egress:[map[toEntities:[kube-apiserver] toPorts:[map[ports:[map[port:6443 protocol:TCP]]]]]] endpointSelector:map[matchLabels:map[app.kubernetes.io/component:harness]]]" {
			t.Errorf("%s: harness-apiserver-egress spec = %s", env, got)
		}
		np := envObj(t, env, "NetworkPolicy", e.agentsNS, "huddle-files-broker")
		dep := envObj(t, env, "Deployment", e.agentsNS, "huddle-files")
		labels, _, _ := podLabelsAndPorts(dep)
		if got := fmt.Sprint(labels); got != "map[app.kubernetes.io/component:files-broker app.kubernetes.io/name:huddle-files app.kubernetes.io/part-of:huddle-go]" {
			t.Errorf("%s: broker pod labels = %s", env, got)
		}
		sel, _ := nested(np, "spec", "podSelector", "matchLabels").(map[string]any)
		if len(sel) == 0 {
			t.Errorf("%s: the broker NetworkPolicy selects no labels (so every pod in the namespace)", env)
		}
		for k, v := range sel {
			if labels[k] != v {
				t.Errorf("%s: broker NetworkPolicy selects %s=%v, which the broker pod (%v) does not carry", env, k, v, labels)
			}
		}
	}
}

// The expected pod specs of the three app Deployments no other test reads in
// full (the API's is pinned field by field in deploy_api_test.go, the broker's
// in deploy_files_broker_test.go). They are written out here, with REG for the
// registry and SVC for the environment's services Secret, because the
// equivalence test was the only thing that noticed a dropped probe, a lost
// securityContext or a changed update strategy.
const uiDeploymentSpec = `
replicas: 1
selector: { matchLabels: { app.kubernetes.io/name: huddle-go-ui } }
template:
  metadata:
    labels: { app.kubernetes.io/name: huddle-go-ui, app.kubernetes.io/part-of: huddle-go }
  spec:
    automountServiceAccountToken: false
    securityContext:
      runAsNonRoot: true
      runAsUser: 101
      runAsGroup: 101
      seccompProfile: { type: RuntimeDefault }
    containers:
      - name: ui
        image: REG/huddle-go-ui@sha256:set-by-pipeline
        ports: [{ name: http, containerPort: 8080 }]
        readinessProbe:
          httpGet: { path: /, port: http }
          periodSeconds: 5
        livenessProbe:
          httpGet: { path: /, port: http }
          initialDelaySeconds: 5
          periodSeconds: 10
          failureThreshold: 3
        resources:
          limits: { cpu: 200m, memory: 64Mi }
          requests: { cpu: 10m, memory: 16Mi }
        securityContext:
          allowPrivilegeEscalation: false
          readOnlyRootFilesystem: true
          capabilities: { drop: [ALL] }
        volumeMounts: [{ name: tmp, mountPath: /tmp }]
    volumes:
      - name: tmp
        emptyDir: { medium: Memory, sizeLimit: 16Mi }
`

const postgresDeploymentSpec = `
replicas: 1
strategy: { type: Recreate }
selector: { matchLabels: { app: postgres } }
template:
  metadata: { labels: { app: postgres } }
  spec:
    containers:
      - name: postgres
        image: postgres:18.6-alpine
        env:
          - { name: POSTGRES_USER, value: huddle }
          - { name: POSTGRES_DB, value: huddle }
          - name: POSTGRES_PASSWORD
            valueFrom: { secretKeyRef: { name: SVC, key: postgres-password } }
          - { name: PGDATA, value: /var/lib/postgresql/data/pgdata }
        ports: [{ containerPort: 5432 }]
        readinessProbe:
          exec: { command: ["pg_isready", "-U", "huddle", "-d", "huddle"] }
          periodSeconds: 5
        resources:
          limits: { cpu: "1", memory: 1Gi }
          requests: { cpu: 100m, memory: 256Mi }
        volumeMounts: [{ name: data, mountPath: /var/lib/postgresql/data }]
    volumes:
      - name: data
        persistentVolumeClaim: { claimName: postgres-data }
`

const redisDeploymentSpec = `
replicas: 1
strategy: { type: Recreate }
selector: { matchLabels: { app: redis } }
template:
  metadata: { labels: { app: redis } }
  spec:
    containers:
      - name: redis
        image: redis:8.10-alpine
        args: ["--requirepass", "$(REDIS_PASSWORD)", "--save", "", "--appendonly", "no"]
        env:
          - name: REDIS_PASSWORD
            valueFrom: { secretKeyRef: { name: SVC, key: redis-password } }
        ports: [{ containerPort: 6379 }]
        readinessProbe:
          exec: { command: ["sh", "-c", "redis-cli -a \"$REDIS_PASSWORD\" --no-auth-warning ping | grep -q PONG"] }
          periodSeconds: 5
        resources:
          limits: { cpu: 500m, memory: 256Mi }
          requests: { cpu: 50m, memory: 64Mi }
`

// TestUIPostgresRedisDeploymentsArePinned compares each Deployment's spec, as
// the chart renders it, with the pinned one, field by field.
func TestUIPostgresRedisDeploymentsArePinned(t *testing.T) {
	for _, env := range []string{"dev", "prod"} {
		e := envFor(env)
		svc := map[string]string{"dev": "dev-services", "prod": "prod-services"}[env]
		for name, want := range map[string]string{"huddle-go-ui": uiDeploymentSpec, "postgres": postgresDeploymentSpec, "redis": redisDeploymentSpec} {
			want = strings.NewReplacer("REG", deployFixture["HUDDLE_REGISTRY"], "SVC", svc).Replace(want)
			var w map[string]any
			if err := yaml.Unmarshal([]byte(want), &w); err != nil {
				t.Fatal(err)
			}
			got := envObj(t, env, "Deployment", e.ns, name)["spec"]
			var diffs []string
			pinDiff(name, w, got, &diffs)
			if len(diffs) > 0 {
				t.Errorf("%s: Deployment %s differs from the pinned spec:\n%s", env, name, strings.Join(diffs, "\n"))
			}
		}
		// The broker's container name: the rollout step and the broker tests
		// find the container by it.
		b := envObj(t, env, "Deployment", e.agentsNS, "huddle-files")
		cs, _ := nested(b, "spec", "template", "spec", "containers").([]any)
		if len(cs) != 1 || cs[0].(map[string]any)["name"] != "files" {
			t.Errorf("%s: broker containers = %v, want one named files", env, cs)
		}
	}
}

// pinDiff reports every difference between two parsed values as a path.
func pinDiff(path string, want, got any, out *[]string) {
	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			*out = append(*out, fmt.Sprintf("%s: want a map, got %v", path, got))
			return
		}
		keys := map[string]bool{}
		for k := range w {
			keys[k] = true
		}
		for k := range g {
			keys[k] = true
		}
		var sorted []string
		for k := range keys {
			sorted = append(sorted, k)
		}
		sort.Strings(sorted)
		for _, k := range sorted {
			wv, wok := w[k]
			gv, gok := g[k]
			switch {
			case !gok:
				*out = append(*out, fmt.Sprintf("%s.%s: pinned (%v), missing from the chart", path, k, wv))
			case !wok:
				*out = append(*out, fmt.Sprintf("%s.%s: in the chart (%v), not pinned", path, k, gv))
			default:
				pinDiff(path+"."+k, wv, gv, out)
			}
		}
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			*out = append(*out, fmt.Sprintf("%s: pinned %d items %v, chart has %v", path, len(w), w, got))
			return
		}
		for i := range w {
			pinDiff(fmt.Sprintf("%s[%d]", path, i), w[i], g[i], out)
		}
	default:
		if fmt.Sprint(want) != fmt.Sprint(got) {
			*out = append(*out, fmt.Sprintf("%s: pinned %q, chart has %q", path, fmt.Sprint(want), fmt.Sprint(got)))
		}
	}
}

// TestPlatformRendersNoDeployer (IMM-3126): the pipeline's kubectl deployers
// went with the deploy steps, so the platform chart renders no deployer
// ServiceAccount, Role or RoleBinding, no deployer-guard admission policy, and
// none of the digests-record Roles.
func TestPlatformRendersNoDeployer(t *testing.T) {
	for _, env := range []string{"dev", "prod"} {
		objs := platformRendered(t, env)
		if len(objs) < 25 {
			t.Fatalf("%s: only %d objects rendered; the check is vacuous", env, len(objs))
		}
		for _, k := range sortedKeys(objs) {
			if strings.Contains(k, "deployer") || strings.Contains(k, "image-digests") {
				t.Errorf("%s: the chart renders %s, which should have gone with the deploy steps", env, k)
			}
		}
	}
}
