package huddle

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"go.yaml.in/yaml/v3"
)

// IMM-3117: charts/huddle-platform tests. The raw-file equivalence test that
// proved the chart renders what the old deploy/<env> files did was deleted
// with those files (IMM-3126); the content tests that replaced it pin what it
// alone guarded (chart_platform_pins_test.go).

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
