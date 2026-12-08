package huddle

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// IMM-3117: charts/huddle-platform must render, for each environment's values
// file, exactly the objects the raw deploy/<env> files render to today
// (scripts/render-deploy.sh with the same values). The comparison is of parsed
// YAML, object by object, keyed on apiVersion, kind, namespace and name.

const platformChartDir = "charts/huddle-platform"

// platformVersionLabel is the drift guard's label (IMM-3120). It is the ONE
// difference allowed on an object: the chart adds it, the raw files never had it.
const platformVersionLabel = "huddle-go/platform-version"

// platformKeepAnnotation is the second allowed difference (IMM-3120 follow-up):
// every Namespace and the files PersistentVolume carry it so a prune-ticked
// Argo sync can never delete one. It must be on exactly those objects.
const platformKeepAnnotation = "argocd.argoproj.io/sync-options"
const platformKeepValue = "Prune=false,Delete=false"

// platformNewObjects have no raw counterpart: IMM-3120's version ConfigMap and
// the Role and RoleBinding that let the api read it. Listed explicitly so any
// other chart-only object still fails the comparison.
var platformNewObjects = []string{"huddle-go-platform", "huddle-go-platform-version-reader"}

// platformSources lists, per environment, the raw files the chart replaces,
// and for each the kinds taken from it ("" means every object in the file).
// Objects left out on purpose:
//   - the ConfigMap huddle-go-image-digests in dev's image-digests.yaml:
//     pipeline data, in neither chart (IMM-3123); its Roles are in the chart.
//   - deployer-token.yaml and the huddle-files-deployer-token Secret in
//     files-broker-rbac.yaml: Secrets stay out of both charts (IMM-3116).
//   - files-broker-infra.yaml except its PersistentVolume: the claim, Service
//     and NetworkPolicy are namespaced app objects for the huddle chart.
type platformSource struct {
	file  string
	kinds []string
	skip  []string // kinds left out
}

func platformSources(env string) []platformSource {
	guard := "deployer-guard-policy.yaml"
	if env == "dev" {
		guard = "dev-deployer-guard-policy.yaml"
	}
	d := "deploy/" + env + "/"
	extra := []platformSource{}
	if env == "dev" {
		// Prod has no image-digests.yaml (deploy_prod_test.go: devOnly). Its
		// ConfigMap is pipeline data, in neither chart (IMM-3123).
		extra = append(extra, platformSource{file: d + "image-digests.yaml", skip: []string{"ConfigMap"}})
	}
	return append(extra, []platformSource{
		{file: d + "namespace.yaml"},
		{file: d + "agents-namespace.yaml"},
		{file: d + "agents-policy.yaml"},
		{file: d + "api-pvc-policy.yaml"},
		{file: d + guard},
		{file: d + "agents-apiserver-cnp.yaml"},
		{file: d + "api-egress-discovery-rbac.yaml"},
		{file: d + "api-kubebindings-rbac.yaml"},
		{file: d + "api-storageclass-rbac.yaml"},
		{file: d + "rbac.yaml"},
		{file: d + "api-rbac.yaml"},
		{file: d + "agents-rbac.yaml"},
		{file: d + "files-broker-rbac.yaml", skip: []string{"Secret"}},
		{file: d + "files-broker-infra.yaml", kinds: []string{"PersistentVolume"}},
	}...)
}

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

// platformRawEnv derives the render-deploy.sh variables from the values file,
// so one file states each value and the raw render uses the same ones.
func platformRawEnv(t *testing.T, env string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(platformChartDir, "values-"+env+".yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Registry   string   `yaml:"registry"`
		HostIP     string   `yaml:"hostIP"`
		ProviderIP string   `yaml:"providerIP"`
		NodeCIDRs  []string `yaml:"nodeCIDRs"`
	}
	if err := yaml.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return []string{
		"HUDDLE_REGISTRY=" + v.Registry,
		"HUDDLE_HOST_IP=" + v.HostIP,
		"HUDDLE_PROVIDER_IP=" + v.ProviderIP,
		"HUDDLE_NODE_CIDRS=" + strings.Join(v.NodeCIDRs, ","),
	}
}

func platformRawObjects(t *testing.T, env string) map[string]map[string]any {
	t.Helper()
	all := map[string]map[string]any{}
	for _, s := range platformSources(env) {
		cmd := exec.Command("sh", "scripts/render-deploy.sh", s.file)
		cmd.Env = append(os.Environ(), platformRawEnv(t, env)...)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("render %s: %v", s.file, err)
		}
		for key, o := range platformSplit(t, out) {
			kind, _ := o["kind"].(string)
			if len(s.kinds) > 0 && !platformContains(s.kinds, kind) {
				continue
			}
			if platformContains(s.skip, kind) {
				continue
			}
			if _, dup := all[key]; dup {
				t.Fatalf("%s: %s is in two raw files", s.file, key)
			}
			all[key] = o
		}
	}
	return all
}

func platformContains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func TestPlatformChartMatchesRawManifests(t *testing.T) {
	version := platformChartVersion(t)
	for _, env := range []string{"dev", "prod"} {
		t.Run(env, func(t *testing.T) {
			want := platformRawObjects(t, env)
			got := platformSplit(t, platformHelmTemplate(t, env))
			var problems []string
			for key, o := range got {
				md, _ := o["metadata"].(map[string]any)
				labels, _ := md["labels"].(map[string]any)
				if labels[platformVersionLabel] != version {
					problems = append(problems, fmt.Sprintf("%s: label %s = %v, want %q", key, platformVersionLabel, labels[platformVersionLabel], version))
				}
				// New objects (no raw counterpart) are checked then set aside.
				if name, _ := md["name"].(string); platformContains(platformNewObjects, name) {
					delete(got, key)
					continue
				}
				// Allowed differences: drop the added label, and the keep annotation
				// (required on every Namespace and PersistentVolume, absent elsewhere).
				delete(labels, platformVersionLabel)
				anns, _ := md["annotations"].(map[string]any)
				keep := o["kind"] == "Namespace" || o["kind"] == "PersistentVolume"
				if keep && anns[platformKeepAnnotation] != platformKeepValue {
					problems = append(problems, fmt.Sprintf("%s: annotation %s = %v, want %q", key, platformKeepAnnotation, anns[platformKeepAnnotation], platformKeepValue))
				}
				if !keep && anns[platformKeepAnnotation] != nil {
					problems = append(problems, fmt.Sprintf("%s: carries %s but is not a Namespace or PersistentVolume", key, platformKeepAnnotation))
				}
				delete(anns, platformKeepAnnotation)
				if len(anns) == 0 {
					delete(md, "annotations")
				}
				if len(labels) == 0 {
					delete(md, "labels")
				}
			}
			for key, w := range want {
				g, ok := got[key]
				if !ok {
					problems = append(problems, key+": in the raw files, missing from the chart")
					continue
				}
				platformDiff(key, w, g, &problems)
			}
			for key := range got {
				if _, ok := want[key]; !ok {
					problems = append(problems, key+": in the chart, not in the raw files")
				}
			}
			sort.Strings(problems)
			if len(problems) > 0 {
				t.Fatalf("chart and raw files differ (%d):\n%s", len(problems), strings.Join(problems, "\n"))
			}
			t.Logf("%s: %d objects compared", env, len(want))
		})
	}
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
