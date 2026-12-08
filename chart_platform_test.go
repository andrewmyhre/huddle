package huddle

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"testing"

	"go.yaml.in/yaml/v3"
)

// IMM-3117: charts/huddle-platform tests. IMM-3126 deleted the raw deploy/<env>
// manifests the chart was proven equal to; the content tests below pin what
// matters.

const platformChartDir = "charts/huddle-platform"

// platformVersionLabel is the drift guard's label (IMM-3120). It is the ONE
// difference allowed on an object: the chart adds it, the raw files never had it.
const platformVersionLabel = "huddle-go/platform-version"

// platformKeepAnnotation is the second allowed difference (IMM-3120 follow-up):
// every Namespace and the files PersistentVolume carry it so a prune-ticked
// Argo sync can never delete one. It must be on exactly those objects.
const platformKeepAnnotation = "argocd.argoproj.io/sync-options"
const platformKeepValue = "Prune=false,Delete=false"

// platformSyncWave is the Argo sync-wave annotation (IMM-3126). Every
// ValidatingAdmissionPolicy and Binding carries "-1"; RBAC carries none (wave
// 0), so a policy exists before the grant it bounds on a first install.
const platformSyncWave = "argocd.argoproj.io/sync-wave"

// platformNewObjects have no raw counterpart: IMM-3120's version ConfigMap and
// the Role and RoleBinding that let the api read it. Listed explicitly so any
// other chart-only object still fails the comparison.
var platformNewObjects = []string{"huddle-go-platform", "huddle-go-platform-version-reader"}

func platformSplit(t *testing.T, doc []byte) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	dec := yaml.NewDecoder(bytes.NewReader(doc))
	for {
		var o map[string]any
		if err := dec.Decode(&o); err != nil {
			if err.Error() == "EOF" {
				return out
			}
			t.Fatalf("parse: %v", err)
		}
		if o == nil {
			continue
		}
		md, _ := o["metadata"].(map[string]any)
		key := fmt.Sprintf("%v %v %v/%v", o["apiVersion"], o["kind"], md["namespace"], md["name"])
		if _, dup := out[key]; dup {
			t.Fatalf("duplicate object %s", key)
		}
		out[key] = o
	}
}

// platformDiff reports every difference between two parsed values as a path.
func platformDiff(path string, want, got any, out *[]string) {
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
		sorted := make([]string, 0, len(keys))
		for k := range keys {
			sorted = append(sorted, k)
		}
		sort.Strings(sorted)
		for _, k := range sorted {
			wv, wok := w[k]
			gv, gok := g[k]
			switch {
			case !gok:
				*out = append(*out, fmt.Sprintf("%s.%s: in the raw file, missing from the chart (%v)", path, k, wv))
			case !wok:
				*out = append(*out, fmt.Sprintf("%s.%s: in the chart, not in the raw file (%v)", path, k, gv))
			default:
				platformDiff(path+"."+k, wv, gv, out)
			}
		}
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			*out = append(*out, fmt.Sprintf("%s: want %d items %v, got %v", path, len(w), w, got))
			return
		}
		for i := range w {
			platformDiff(fmt.Sprintf("%s[%d]", path, i), w[i], g[i], out)
		}
	default:
		if fmt.Sprint(want) != fmt.Sprint(got) {
			*out = append(*out, fmt.Sprintf("%s: want %q, got %q", path, fmt.Sprint(want), fmt.Sprint(got)))
		}
	}
}

func platformChartVersion(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(platformChartDir, "Chart.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Version string `yaml:"version"`
	}
	if err := yaml.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	return c.Version
}

func platformHelmTemplate(t *testing.T, env string) []byte {
	t.Helper()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Fatalf("helm is not on PATH: this test fails rather than skips (CI installs it): %v", err)
	}
	out, err := exec.Command(helm, "template", "huddle-platform", platformChartDir, "-f", filepath.Join(platformChartDir, "values-"+env+".yaml")).CombinedOutput()
	if err != nil {
		t.Fatalf("helm template (%s): %v\n%s", env, err, out)
	}
	return out
}

func platformContains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// The chart's policies must compile under the API server's CEL environment,
// the check every deploy_*_cel_test.go makes against the raw files.
// IMM-3120: each app namespace gets ConfigMap huddle-go-platform whose version
// is the chart's own, and a Role and RoleBinding for the api to get only it.
func TestPlatformChartRendersVersionConfigMap(t *testing.T) {
	version := platformChartVersion(t)
	for env, ns := range map[string]string{"dev": "huddle-go-dev", "prod": "huddle-go-prod"} {
		objs := platformSplit(t, platformHelmTemplate(t, env))
		cm := objs["v1 ConfigMap "+ns+"/huddle-go-platform"]
		if cm == nil {
			t.Fatalf("%s: no ConfigMap huddle-go-platform in %s", env, ns)
		}
		if v := cm["data"].(map[string]any)["version"]; v != version {
			t.Errorf("%s: ConfigMap version = %v, want %s from Chart.yaml", env, v, version)
		}
		role := objs["rbac.authorization.k8s.io/v1 Role "+ns+"/huddle-go-platform-version-reader"]
		if role == nil {
			t.Fatalf("%s: no version-reader Role", env)
		}
		r := role["rules"].([]any)[0].(map[string]any)
		if fmt.Sprint(r["resourceNames"]) != "[huddle-go-platform]" || fmt.Sprint(r["verbs"]) != "[get]" {
			t.Errorf("%s: Role rule = %v, want get on huddle-go-platform only", env, r)
		}
	}
}

func TestPlatformChartPoliciesCompileAgainstAPIServer(t *testing.T) {
	for _, env := range []string{"dev", "prod"} {
		n := 0
		dec := yaml.NewDecoder(bytes.NewReader(platformHelmTemplate(t, env)))
		for {
			var p celPolicy
			if err := dec.Decode(&p); err != nil {
				break
			}
			if p.Kind != "ValidatingAdmissionPolicy" {
				continue
			}
			n++
			if err := checkAgainstAPIServer(p); err != nil {
				t.Errorf("%s: policy %s: %v", env, p.Metadata.Name, err)
			}
		}
		if n == 0 {
			t.Errorf("%s: the chart rendered no ValidatingAdmissionPolicy", env)
		}
	}
}

func TestPlatformChartLints(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Fatalf("helm is not on PATH: %v", err)
	}
	for _, env := range []string{"dev", "prod"} {
		out, err := exec.Command(helm, "lint", platformChartDir, "-f", filepath.Join(platformChartDir, "values-"+env+".yaml")).CombinedOutput()
		if err != nil {
			t.Errorf("helm lint %s: %v\n%s", env, err, out)
		}
	}
}

// IMM-3126: the agents namespace's default-deny NetworkPolicy, pinned by
// content in the rendered chart. Every harness pod starts with no traffic at
// all; only its own per-launch policy opens egress. A widened default-deny
// (an ingress or egress rule, a narrower selector) would silently open the
// namespace, so the shape is exact.
func TestPlatformChartAgentsDefaultDeny(t *testing.T) {
	for env, ns := range map[string]string{"dev": "huddle-go-agents", "prod": "huddle-go-prod-agents"} {
		objs := platformSplit(t, platformHelmTemplate(t, env))
		np := objs["networking.k8s.io/v1 NetworkPolicy "+ns+"/default-deny"]
		if np == nil {
			t.Fatalf("%s: no NetworkPolicy default-deny in %s", env, ns)
		}
		spec, _ := np["spec"].(map[string]any)
		if sel, ok := spec["podSelector"].(map[string]any); !ok || len(sel) != 0 {
			t.Errorf("%s: podSelector = %v, want {}", env, spec["podSelector"])
		}
		if got := fmt.Sprint(spec["policyTypes"]); got != "[Ingress Egress]" {
			t.Errorf("%s: policyTypes = %v, want [Ingress Egress]", env, got)
		}
		for k := range spec {
			if k != "podSelector" && k != "policyTypes" {
				t.Errorf("%s: spec has %q: default-deny must have no ingress or egress rules", env, k)
			}
		}
	}
}

// IMM-3126: on a first install the policies must exist before the RBAC they
// bound (agents-policy before agents-rbac and api-rbac, api-pvc-policy before
// api-rbac). Helm and Argo both apply a ValidatingAdmissionPolicy after a
// Role by kind order, so every policy and binding sync in wave -1 and no RBAC
// object sets an earlier or equal wave.
func TestPlatformChartSyncsPoliciesBeforeRBAC(t *testing.T) {
	for _, env := range []string{"dev", "prod"} {
		policies, rbac := 0, 0
		for key, o := range platformSplit(t, platformHelmTemplate(t, env)) {
			md, _ := o["metadata"].(map[string]any)
			anns, _ := md["annotations"].(map[string]any)
			wave, has := anns[platformSyncWave]
			switch o["kind"] {
			case "ValidatingAdmissionPolicy", "ValidatingAdmissionPolicyBinding":
				policies++
				if wave != "-1" {
					t.Errorf("%s: %s: sync-wave = %v, want \"-1\"", env, key, wave)
				}
			case "Role", "RoleBinding", "ClusterRole", "ClusterRoleBinding":
				rbac++
				if has && wave != "0" {
					t.Errorf("%s: %s: sync-wave = %v; RBAC must sync after the policies (wave -1)", env, key, wave)
				}
			default:
				if has {
					t.Errorf("%s: %s carries %s, which only policies and bindings set", env, key, platformSyncWave)
				}
			}
		}
		if policies < 14 || rbac == 0 {
			t.Errorf("%s: saw %d policy objects and %d RBAC objects; the check is vacuous", env, policies, rbac)
		}
	}
}
