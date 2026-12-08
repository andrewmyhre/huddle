package huddle

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"go.yaml.in/yaml/v3"
)

// IMM-3125: every deploy test reads what `helm template` renders from
// charts/huddle-platform and charts/huddle, not the raw deploy/<env> files.
// IMM-3126 deleted the dev raw files and the two equivalence tests that
// compared the charts with them; the prod raw files stay until the prod
// cutover (docs/prod-cutover.md).
//
// The tests were written against files, so the loader keeps their vocabulary:
// chartManifest("dev/agents-policy.yaml") is the objects that raw file held,
// as the charts render them for that environment with the deploy-time fixture
// values (deployFixture) and every image digest set to the placeholder
// sha256:set-by-pipeline, as the raw files carried it.
//
// The chart adds the platform-version label, the Argo keep annotation and the
// admission policies' sync-wave annotation (IMM-3126) to
// what it renders; the loader strips all three, so a test sees the object as the
// raw file wrote it. chart_platform_pins_test.go pins that they are
// on the objects they belong on.

// chartObjs is one environment's rendered objects in render order.
type chartObjs []map[string]any

var (
	chartMu    sync.Mutex
	chartCache = map[string]chartObjs{}
)

// deployFixtureValues is deployFixture as a Helm values document.
func deployFixtureValues() string {
	var b strings.Builder
	fmt.Fprintf(&b, "registry: %s\nhostIP: %s\nproviderIP: %s\nadminSub: %q\n",
		deployFixture["HUDDLE_REGISTRY"], deployFixture["HUDDLE_HOST_IP"], deployFixture["HUDDLE_PROVIDER_IP"], deployFixture["HUDDLE_ADMIN_SUB"])
	b.WriteString("nodeCIDRs:\n")
	for _, c := range strings.Split(deployFixture["HUDDLE_NODE_CIDRS"], ",") {
		fmt.Fprintf(&b, "  - %s\n", c)
	}
	b.WriteString("attachmentOrigins:\n")
	for _, c := range strings.Split(deployFixture["HUDDLE_ATTACHMENT_ORIGINS"], ",") {
		fmt.Fprintf(&b, "  - %s\n", c)
	}
	// Every image digest is pinned to the placeholder the raw files carried, so
	// the tests do not move when CI starts filling real digests into
	// values.yaml (IMM-3121).
	const ph = "sha256:set-by-pipeline"
	fmt.Fprintf(&b, "api: { image: { digest: %s } }\nui: { image: { digest: %s } }\nfilesBroker: { image: { digest: %s } }\n", ph, ph, ph)
	fmt.Fprintf(&b, "harnessClaude: { image: { digest: %s } }\nharnessCli: { image: { digest: %s } }\n", ph, ph)
	return b.String()
}

// chartHelm runs helm template for one chart with the env values file, then
// the fixture on stdin, and parses every object.
func chartHelm(chart, env, namespace string) (chartObjs, error) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		return nil, fmt.Errorf("helm is not on PATH: these tests fail rather than skip (CI installs it): %v", err)
	}
	args := []string{"template", "huddle", "charts/" + chart, "-f", "charts/" + chart + "/values-" + env + ".yaml", "-f", "-"}
	if namespace != "" {
		args = append(args, "-n", namespace)
	}
	cmd := exec.Command(helm, args...)
	cmd.Stdin = strings.NewReader(deployFixtureValues())
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("helm %s: %v: %s", strings.Join(args, " "), err, stderr.String())
	}
	var objs chartObjs
	dec := yaml.NewDecoder(bytes.NewReader(out))
	for {
		var o map[string]any
		if err := dec.Decode(&o); err != nil {
			if err.Error() == "EOF" {
				return objs, nil
			}
			return nil, fmt.Errorf("parse %s: %v", chart, err)
		}
		if len(o) == 0 {
			continue
		}
		stripChartMetadata(o)
		objs = append(objs, o)
	}
}

// stripChartMetadata removes what the chart adds and the raw files never had.
func stripChartMetadata(o map[string]any) {
	md, _ := o["metadata"].(map[string]any)
	if md == nil {
		return
	}
	if l, _ := md["labels"].(map[string]any); l != nil {
		delete(l, platformVersionLabel)
		if len(l) == 0 {
			delete(md, "labels")
		}
	}
	if a, _ := md["annotations"].(map[string]any); a != nil {
		delete(a, platformKeepAnnotation)
		delete(a, platformSyncWaveAnnotation)
		if len(a) == 0 {
			delete(md, "annotations")
		}
	}
}

// envObjects renders both charts for an environment (cached).
func envObjects(env string) (chartObjs, error) {
	chartMu.Lock()
	defer chartMu.Unlock()
	if objs, ok := chartCache[env]; ok {
		return objs, nil
	}
	e := devEnv
	if env == "prod" {
		e = prodEnv
	}
	plat, err := chartHelm("huddle-platform", env, "")
	if err != nil {
		return nil, err
	}
	app, err := chartHelm("huddle", env, e.ns)
	if err != nil {
		return nil, err
	}
	objs := append(plat, app...)
	chartCache[env] = objs
	return objs, nil
}

// chartItem names one object a raw file held. name and ns may use {ns} (the
// app namespace), {agents} and {p} (the cluster-scoped name prefix:
// huddle-go- in dev, huddle-go-prod- in prod).
type chartItem struct{ kind, name, ns string }

// chartFiles is, per raw file name, the objects it held in file order. A file
// the chart does not carry (sealed secrets, deployer-token.yaml, the digest
// ConfigMap) is absent on purpose.
var chartFiles = map[string][]chartItem{
	"namespace.yaml": {{"Namespace", "{ns}", ""}},
	"agents-namespace.yaml": {
		{"Namespace", "{agents}", ""}, {"NetworkPolicy", "default-deny", "{agents}"},
		{"ResourceQuota", "harness", "{agents}"}, {"LimitRange", "harness", "{agents}"},
	},
	"agents-policy.yaml": {
		{"ValidatingAdmissionPolicy", "{p}api-harness-pods", ""}, {"ValidatingAdmissionPolicyBinding", "{p}api-harness-pods", ""},
		{"ValidatingAdmissionPolicy", "{p}api-agents-claims", ""}, {"ValidatingAdmissionPolicyBinding", "{p}api-agents-claims", ""},
		{"ValidatingAdmissionPolicy", "{p}api-agents-serviceaccounts", ""}, {"ValidatingAdmissionPolicyBinding", "{p}api-agents-serviceaccounts", ""},
		{"ValidatingAdmissionPolicy", "{p}api-agents-secrets", ""}, {"ValidatingAdmissionPolicyBinding", "{p}api-agents-secrets", ""},
		{"ValidatingAdmissionPolicy", "{p}api-harness-netpols", ""}, {"ValidatingAdmissionPolicyBinding", "{p}api-harness-netpols", ""},
		{"ValidatingAdmissionPolicy", "{p}agents-files-guard", ""}, {"ValidatingAdmissionPolicyBinding", "{p}agents-files-guard", ""},
	},
	"api-pvc-policy.yaml": {
		{"ValidatingAdmissionPolicy", "{p}api-project-claims", ""}, {"ValidatingAdmissionPolicyBinding", "{p}api-project-claims", ""},
	},
	"agents-apiserver-cnp.yaml": {{"CiliumNetworkPolicy", "harness-apiserver-egress", "{agents}"}},
	"api-egress-discovery-rbac.yaml": {
		{"ClusterRole", "{p}api-egress-discovery", ""}, {"ClusterRoleBinding", "{p}api-egress-discovery", ""},
	},
	"api-kubebindings-rbac.yaml": {
		{"ClusterRole", "{p}api-kube-bindings", ""}, {"ClusterRoleBinding", "{p}api-kube-bindings", ""},
	},
	"api-storageclass-rbac.yaml": {
		{"ClusterRole", "{p}api-storageclass-read", ""}, {"ClusterRoleBinding", "{p}api-storageclass-read", ""},
	},
	"rbac.yaml": {
		{"ServiceAccount", "{p}deployer", "{ns}"}, {"Role", "{p}deployer", "{ns}"}, {"RoleBinding", "{p}deployer", "{ns}"},
	},
	"api-rbac.yaml": {
		{"ServiceAccount", "huddle-go-api", "{ns}"}, {"Role", "huddle-go-api", "{ns}"}, {"RoleBinding", "huddle-go-api", "{ns}"},
	},
	"agents-rbac.yaml": {{"Role", "huddle-go-api", "{agents}"}, {"RoleBinding", "huddle-go-api", "{agents}"}},
	"files-broker-rbac.yaml": {
		{"ServiceAccount", "huddle-files-deployer", "{agents}"}, {"Role", "huddle-files-deployer", "{agents}"},
		{"RoleBinding", "huddle-files-deployer", "{agents}"},
	},
	"files-broker-infra.yaml": {
		{"PersistentVolume", "{p}agents-files-root", ""}, {"PersistentVolumeClaim", "huddle-files-root", "{agents}"},
		{"Service", "huddle-files", "{agents}"}, {"NetworkPolicy", "huddle-files-broker", "{agents}"},
	},
	"files-broker.yaml": {{"Deployment", "huddle-files", "{agents}"}},
	"api.yaml":          {{"Deployment", "huddle-go-api", "{ns}"}, {"Service", "huddle-go-api", "{ns}"}},
	"ui.yaml":           {{"Deployment", "huddle-go-ui", "{ns}"}, {"Service", "huddle-go-ui", "{ns}"}},
	"postgres.yaml": {
		{"PersistentVolumeClaim", "postgres-data", "{ns}"}, {"Deployment", "postgres", "{ns}"}, {"Service", "postgres", "{ns}"},
	},
	"redis.yaml":          {{"Deployment", "redis", "{ns}"}, {"Service", "redis", "{ns}"}},
	"ingress.yaml":        {{"Ingress", "huddle-go", "{ns}"}},
	"ingress-upload.yaml": {{"Ingress", "huddle-go-files-upload", "{ns}"}},
}

// chartEnvFiles holds the files only one environment has (devOnly, prodOnly
// in deploy_prod_test.go).
var chartEnvFiles = map[string]map[string][]chartItem{
	"dev": {
		"dev-deployer-guard-policy.yaml": {
			{"ValidatingAdmissionPolicy", "{ns}-deployer-guard", ""}, {"ValidatingAdmissionPolicyBinding", "{ns}-deployer-guard", ""},
		},
		// The ConfigMap huddle-go-image-digests is pipeline data in neither chart.
		"image-digests.yaml": {
			{"Role", "huddle-go-image-digests-writer", "{ns}"}, {"RoleBinding", "huddle-go-image-digests-writer", "{ns}"},
			{"Role", "huddle-go-image-digests-reader", "{ns}"}, {"RoleBinding", "huddle-go-image-digests-reader", "{ns}"},
		},
	},
	"prod": {
		"deployer-guard-policy.yaml": {
			{"ValidatingAdmissionPolicy", "{ns}-deployer-guard", ""}, {"ValidatingAdmissionPolicyBinding", "{ns}-deployer-guard", ""},
			{"ValidatingAdmissionPolicy", "woodpecker-huddle-deployer-guard", ""}, {"ValidatingAdmissionPolicyBinding", "woodpecker-huddle-deployer-guard", ""},
		},
	},
}

// chartFileNames lists the logical files an environment has, sorted.
func chartFileNames(env string) []string {
	var out []string
	for f := range chartFiles {
		out = append(out, f)
	}
	for f := range chartEnvFiles[env] {
		out = append(out, f)
	}
	sort.Strings(out)
	return out
}

// chartSelect returns the objects of one logical file, in file order.
func chartSelect(env, file string) ([]map[string]any, error) {
	items, ok := chartFiles[file]
	if !ok {
		items, ok = chartEnvFiles[env][file]
	}
	if !ok {
		return nil, fmt.Errorf("%s/%s: the charts render no such file's objects (sealed secrets and the deployer token are in neither chart)", env, file)
	}
	e := devEnv
	prefix := "huddle-go-"
	if env == "prod" {
		e, prefix = prodEnv, "huddle-go-prod-"
	}
	fill := strings.NewReplacer("{ns}", e.ns, "{agents}", e.agentsNS, "{p}", prefix)
	objs, err := envObjects(env)
	if err != nil {
		return nil, err
	}
	var out []map[string]any
	for _, it := range items {
		name, ns := fill.Replace(it.name), fill.Replace(it.ns)
		var found map[string]any
		for _, o := range objs {
			md, _ := o["metadata"].(map[string]any)
			objNS, _ := md["namespace"].(string)
			if o["kind"] == it.kind && md["name"] == name && objNS == ns {
				found = o
				break
			}
		}
		if found == nil {
			return nil, fmt.Errorf("%s/%s: the charts render no %s %s/%s", env, file, it.kind, ns, name)
		}
		out = append(out, found)
	}
	return out, nil
}

// chartManifest returns "<env>/<file>.yaml"'s objects as multi-document YAML.
// It replaces readManifest for every test that is about an object rather than
// about how the raw file was written.
func chartManifest(path string) ([]byte, error) {
	env, file, ok := strings.Cut(path, "/")
	if !ok {
		return nil, fmt.Errorf("chartManifest(%q): want <env>/<file>.yaml", path)
	}
	objs, err := chartSelect(env, file)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	for _, o := range objs {
		b, err := yaml.Marshal(o)
		if err != nil {
			return nil, err
		}
		buf.WriteString("---\n")
		buf.Write(b)
	}
	return buf.Bytes(), nil
}

func mustChartManifest(t *testing.T, path string) string {
	t.Helper()
	b, err := chartManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestChartFileMapCoversEveryRenderedObject keeps chartFiles honest: every
// object either chart renders for an environment belongs to a logical file
// (so a test reads it), except the objects with no raw counterpart
// (platformNewObjects). Without this, an object added to a chart would be
// pinned by no test at all, and a name changed in a chart would make the
// loader fail rather than silently skip.
func TestChartFileMapCoversEveryRenderedObject(t *testing.T) {
	for _, env := range []string{"dev", "prod"} {
		objs, err := envObjects(env)
		if err != nil {
			t.Fatal(err)
		}
		claimed := map[string]bool{}
		for _, f := range chartFileNames(env) {
			sel, err := chartSelect(env, f)
			if err != nil {
				t.Fatal(err)
			}
			for _, o := range sel {
				k := appKey(o)
				if claimed[k] {
					t.Errorf("%s: %s is claimed by two files", env, k)
				}
				claimed[k] = true
			}
		}
		for _, o := range objs {
			md, _ := o["metadata"].(map[string]any)
			if name, _ := md["name"].(string); platformContains(platformNewObjects, name) {
				continue
			}
			if !claimed[appKey(o)] {
				t.Errorf("%s: the charts render %s, which no chartFiles entry selects, so no test reads it", env, appKey(o))
			}
		}
		if len(claimed) < 50 {
			t.Errorf("%s: chartFiles selects only %d objects; the map is vacuous", env, len(claimed))
		}
	}
}

// rawPathAllowlist is every test source that may still name a raw manifest
// path (a file under the deploy/<env> directories), and why. Everything else reads the charts.
var rawPathAllowlist = map[string]string{
	"deploy_raw_test.go":     "tests of the prod raw path (deploy-prod step scripts, prod deployer token) and the sealed secrets, which stay; the prod tests go with the prod follow-up (docs/prod-cutover.md)",
	"render_deploy_test.go":  "tests scripts/render-deploy.sh itself; deleted with it in the prod follow-up",
	"deploy_digests_test.go": "runs the deploy-prod step script against copies of the prod raw manifests; deleted with that step in the prod follow-up",
	"docs_public_test.go":    "walks whatever is under deploy/ for private data, whatever it holds",
	"chart_render_test.go":   "", // this file: it builds the needles from pieces, so it never names a raw path (checked below)
}

// TestOnlyRawPathTestsOpenTheRawManifests (IMM-3125): no test source outside
// the allowlist names a raw manifest path, so no other test can read a raw
// manifest. Each allowlisted file must still name one (a stale entry
// would silently widen the allowlist), and the scan must see the allowlisted
// files, which is its control.
func TestOnlyRawPathTestsOpenTheRawManifests(t *testing.T) {
	needles := []string{
		"deploy" + "/dev", "deploy" + "/prod", `"deploy` + `/"`,
		`"deploy", ` + `"dev"`, `"deploy", ` + `"prod"`, // filepath.Join spelling
		`("deploy` + `"`, // a walk or glob of the whole directory
	}
	hits := map[string][]string{}
	scanned := 0
	err := filepath.WalkDir(".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "node_modules", ".git", "private", "tmp":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		scanned++
		for _, n := range needles {
			if strings.Contains(string(b), n) {
				hits[p] = append(hits[p], n)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if scanned < 50 {
		t.Fatalf("scanned only %d test files; the walk is broken", scanned)
	}
	for f, ns := range hits {
		if _, ok := rawPathAllowlist[f]; !ok {
			t.Errorf("%s names %v, a raw manifest path: read the charts through chartManifest instead, or add the file to rawPathAllowlist with a reason if it guards only the raw path", f, ns)
		}
	}
	for f, why := range rawPathAllowlist {
		if f == "chart_render_test.go" {
			if len(hits[f]) != 0 {
				t.Errorf("%s names a raw path %v; it must not", f, hits[f])
			}
			continue
		}
		if why == "" {
			t.Errorf("allowlist entry %s has no reason", f)
		}
		if len(hits[f]) == 0 {
			t.Errorf("allowlist entry %s names no raw path any more: remove it", f)
		}
	}
}
