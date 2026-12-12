package huddle

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// The huddle app chart (IMM-3118) must render what the pipeline applies from
// deploy/<env>/ today. This test runs `helm template` on charts/huddle with
// each environment's values file and compares the objects, parsed rather than
// as text and keyed on apiVersion/kind/namespace/name, with what
// scripts/render-deploy.sh renders from the raw files plus the digest
// substitution deploy-dev and deploy-prod do with sed. Both sides get the
// same deploy-time values (deployFixture) and the same digests.
//
// helm must be on PATH: a missing helm FAILS the test, in CI too, because a
// skipped equivalence test proves nothing (.github/workflows/pr.yml installs
// it; .woodpecker.yml's test step installs it).

const (
	appDigestAPI    = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	appDigestUI     = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
	appDigestClaude = "sha256:3333333333333333333333333333333333333333333333333333333333333333"
	appDigestCLI    = "sha256:4444444444444444444444444444444444444444444444444444444444444444"
	appDigestFiles  = "sha256:5555555555555555555555555555555555555555555555555555555555555555"
)

var appCatalog = []struct{ name, digest string }{
	{"browser", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
	{"coding", "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
	{"media", "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"},
	{"ops", "sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"},
}

type appEnv struct{ name, namespace, agents string }

var appEnvs = []appEnv{
	{"dev", "huddle-go-dev", "huddle-go-agents"},
	{"prod", "huddle-go-prod", "huddle-go-prod-agents"},
}

func appKey(o map[string]any) string {
	md, _ := o["metadata"].(map[string]any)
	return fmt.Sprintf("%v %v %v/%v", o["apiVersion"], o["kind"], md["namespace"], md["name"])
}

func appParse(t *testing.T, label string, b []byte) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	for {
		var o map[string]any
		err := dec.Decode(&o)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("%s: parse: %v", label, err)
		}
		if len(o) == 0 {
			continue
		}
		k := appKey(o)
		if _, dup := out[k]; dup {
			t.Fatalf("%s: %s appears twice", label, k)
		}
		out[k] = o
	}
	return out
}

func appRequireHelm(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Fatalf("helm is not on PATH: install it (CI does; see .github/workflows/pr.yml and .woodpecker.yml) - this test fails rather than skips: %v", err)
	}
}

// appValuesFile writes the deploy-time fixture, digests and catalog as a values file.
func appValuesFile(t *testing.T) string {
	t.Helper()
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
	fmt.Fprintf(&b, "api: { image: { digest: %s } }\nui: { image: { digest: %s } }\n", appDigestAPI, appDigestUI)
	fmt.Fprintf(&b, "filesBroker: { image: { digest: %s } }\n", appDigestFiles)
	fmt.Fprintf(&b, "harnessClaude: { image: { digest: %s } }\nharnessCli: { image: { digest: %s } }\ncatalogImages:\n", appDigestClaude, appDigestCLI)
	for _, c := range appCatalog {
		fmt.Fprintf(&b, "  - { name: %s, digest: %s }\n", c.name, c.digest)
	}
	p := filepath.Join(t.TempDir(), "fixture.yaml")
	if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func appHelm(t *testing.T, args ...string) ([]byte, error) {
	t.Helper()
	cmd := exec.Command("helm", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("helm %s: %v: %s", strings.Join(args, " "), err, stderr.String())
	}
	return out, nil
}

func appTemplate(t *testing.T, e appEnv, extra ...string) []byte {
	t.Helper()
	args := append([]string{"template", "huddle", "charts/huddle", "-n", e.namespace,
		"-f", "charts/huddle/values-" + e.name + ".yaml", "-f", appValuesFile(t)}, extra...)
	out, err := appHelm(t, args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// With no CLI digest the harness CLI setting is dropped, as deploy-prod does
// when no digest was recorded, and a missing deploy-time value fails loudly.
func TestHuddleChartOptionsAndRequired(t *testing.T) {
	appRequireHelm(t)
	e := appEnvs[1]
	out := appTemplate(t, e, "--set", "harnessCli.image.digest=")
	if strings.Contains(string(out), "HARNESS_CLI_IMAGE") {
		t.Error("an empty harnessCli.image.digest must drop HUDDLE_RUNTIME_KUBERNETES_HARNESS_CLI_IMAGE")
	}
	out = appTemplate(t, e, "--set", "api.commit=abc123")
	if !strings.Contains(string(out), "huddle-go/commit: \"abc123\"") {
		t.Error("api.commit must stamp the huddle-go/commit annotation")
	}
	for _, v := range []string{"registry", "hostIP", "providerIP", "adminSub", "host"} {
		_, err := appHelm(t, "template", "huddle", "charts/huddle", "-n", e.namespace, "-f", "charts/huddle/values-prod.yaml", "-f", appValuesFile(t), "--set", v+"=")
		if err == nil || !strings.Contains(err.Error(), v) {
			t.Errorf("an empty %s must fail naming it, got %v", v, err)
		}
	}
}

func TestHuddleChartLints(t *testing.T) {
	appRequireHelm(t)
	for _, e := range appEnvs {
		if out, err := appHelm(t, "lint", "charts/huddle", "-f", "charts/huddle/values-"+e.name+".yaml", "-f", appValuesFile(t)); err != nil {
			t.Errorf("helm lint %s: %v\n%s", e.name, err, out)
		}
	}
}

// Pinned literally, not through the constants the templates use: Argo adopts
// the existing volumes at cutover (IMM-3123), so a renamed claim would create
// a new empty volume, and the Postgres selector is an immutable field, so a
// changed one would fail Argo's sync.
func TestHuddleChartPinsAdoptedNames(t *testing.T) {
	appRequireHelm(t)
	want := map[string][]string{
		"dev": {
			"v1 PersistentVolumeClaim huddle-go-dev/postgres-data",
			"v1 PersistentVolumeClaim huddle-go-agents/huddle-files-root",
		},
		"prod": {
			"v1 PersistentVolumeClaim huddle-go-prod/postgres-data",
			"v1 PersistentVolumeClaim huddle-go-prod-agents/huddle-files-root",
		},
	}
	for _, e := range appEnvs {
		objs := appParse(t, e.name, appTemplate(t, e))
		for _, k := range want[e.name] {
			if _, ok := objs[k]; !ok {
				t.Errorf("%s: chart does not render %q", e.name, k)
			}
		}
		pgNS := e.namespace
		dep := objs["apps/v1 Deployment "+pgNS+"/postgres"]
		if dep == nil {
			t.Fatalf("%s: no postgres Deployment", e.name)
		}
		sel, _ := dep["spec"].(map[string]any)["selector"].(map[string]any)
		if !reflect.DeepEqual(sel, map[string]any{"matchLabels": map[string]any{"app": "postgres"}}) {
			t.Errorf("%s: postgres selector is %v, want matchLabels app=postgres (immutable)", e.name, sel)
		}
		vols, _ := dep["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["volumes"].([]any)
		if len(vols) != 1 || !strings.Contains(fmt.Sprint(vols[0]), "claimName:postgres-data") {
			t.Errorf("%s: postgres must mount claim postgres-data, got %v", e.name, vols)
		}
		if got := fmt.Sprint(objs["v1 PersistentVolumeClaim "+e.agents+"/huddle-files-root"]["spec"].(map[string]any)["volumeName"]); got != e.agents+"-files-root" {
			t.Errorf("%s: files claim volumeName %q, want %q", e.name, got, e.agents+"-files-root")
		}
	}
}

// Each component switches off, and the api then reads the external connection.
func TestHuddleChartExternalAlternatives(t *testing.T) {
	appRequireHelm(t)
	e := appEnvs[1]
	out := string(appTemplate(t, e, "--set", "postgres.enabled=false", "--set", "postgres.external.host=pg.example.com",
		"--set", "postgres.external.port=6432", "--set", "postgres.external.database=hd", "--set", "postgres.external.user=hu", "--set", "postgres.external.sslmode=require"))
	if !strings.Contains(out, "postgres://hu:$(POSTGRES_PASSWORD)@pg.example.com:6432/hd?sslmode=require") {
		t.Error("external postgres: the api DSN must use postgres.external.*")
	}
	if strings.Contains(out, "image: postgres:") || strings.Contains(out, "claimName: postgres-data") {
		t.Error("external postgres: nothing of the in-cluster postgres may render")
	}
	if _, err := appHelm(t, "template", "huddle", "charts/huddle", "-n", e.namespace, "-f", "charts/huddle/values-prod.yaml",
		"-f", appValuesFile(t), "--set", "postgres.enabled=false"); err == nil || !strings.Contains(err.Error(), "postgres.external.host") {
		t.Errorf("postgres disabled with no host must fail naming postgres.external.host, got %v", err)
	}

	out = string(appTemplate(t, e, "--set", "redis.enabled=false", "--set", "redis.external.addr=redis.example.com:6380"))
	if !strings.Contains(out, "redis.example.com:6380") || strings.Contains(out, "image: redis:") {
		t.Error("external redis: the api must use redis.external.addr and no redis Deployment may render")
	}
	if _, err := appHelm(t, "template", "huddle", "charts/huddle", "-n", e.namespace, "-f", "charts/huddle/values-prod.yaml",
		"-f", appValuesFile(t), "--set", "redis.enabled=false"); err == nil || !strings.Contains(err.Error(), "redis.external.addr") {
		t.Errorf("redis disabled with no addr must fail naming redis.external.addr, got %v", err)
	}

	out = string(appTemplate(t, e, "--set", "filesBroker.enabled=false", "--set", "filesBroker.external.url=http://files.example.com"))
	if !strings.Contains(out, "http://files.example.com") || strings.Contains(out, "huddle-go-files@") {
		t.Error("external files broker: the api must use filesBroker.external.url and no broker may render")
	}
	if _, err := appHelm(t, "template", "huddle", "charts/huddle", "-n", e.namespace, "-f", "charts/huddle/values-prod.yaml",
		"-f", appValuesFile(t), "--set", "filesBroker.enabled=false"); err == nil || !strings.Contains(err.Error(), "filesBroker.external.url") {
		t.Errorf("files broker disabled with no url must fail naming filesBroker.external.url, got %v", err)
	}
}

// appStripPlatformGate removes the api's HUDDLE_PLATFORM_MIN_VERSION entry
// (IMM-3120, the one env var the raw files never had) from a chart object after
// asserting it is no newer than the platform chart's version (so a platform bump does not force an app bump), so the equivalence
// comparison stays exact on everything else.
func appStripPlatformGate(t *testing.T, o map[string]any) {
	t.Helper()
	if o["kind"] != "Deployment" || o["metadata"].(map[string]any)["name"] != "huddle-go-api" {
		return
	}
	c := o["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)
	var kept []any
	found := 0
	for _, e := range c["env"].([]any) {
		em := e.(map[string]any)
		if em["name"] == "HUDDLE_PLATFORM_MIN_VERSION" {
			found++
			if got, have := fmt.Sprint(em["value"]), platformChartVersion(t); !appVersionAtMost(got, have) {
				t.Errorf("HUDDLE_PLATFORM_MIN_VERSION = %s, want a MAJOR.MINOR.PATCH no newer than the platform chart's %s in %s/Chart.yaml", got, have, platformChartDir)
			}
			continue
		}
		kept = append(kept, e)
	}
	if found != 1 {
		t.Errorf("the api env carries HUDDLE_PLATFORM_MIN_VERSION %d times, want 1", found)
	}
	c["env"] = kept
}

// appVersionAtMost reports whether MAJOR.MINOR.PATCH a is <= b. Anything that
// is not three numbers is false.
func appVersionAtMost(a, b string) bool {
	parse := func(v string) ([3]int, bool) {
		var out [3]int
		parts := strings.Split(v, ".")
		if len(parts) != 3 {
			return out, false
		}
		for i, p := range parts {
			n, err := strconv.Atoi(p)
			if err != nil || n < 0 {
				return out, false
			}
			out[i] = n
		}
		return out, true
	}
	x, ok1 := parse(a)
	y, ok2 := parse(b)
	if !ok1 || !ok2 {
		return false
	}
	for i := range x {
		if x[i] != y[i] {
			return x[i] < y[i]
		}
	}
	return true
}

// IMM-3120: the install-time gate cannot run under `helm template` (lookup
// answers nothing), so this pins its text: the file exists, fails on a
// semverCompare against platform.minVersion, and names the fix. Whether lookup
// answers on a real cluster is unverified.
func TestHuddleChartPlatformGateTemplate(t *testing.T) {
	b, err := os.ReadFile("charts/huddle/templates/platform-gate.yaml")
	if err != nil {
		t.Fatalf("the install-time platform gate is gone: %v", err)
	}
	src := string(b)
	for _, want := range []string{`lookup "v1" "ConfigMap"`, "huddle-go-platform", "semverCompare", ".Values.platform.minVersion", "fail", "helm upgrade huddle-platform", "Argo"} {
		if !strings.Contains(src, want) {
			t.Errorf("platform-gate.yaml lacks %q", want)
		}
	}
	// With no cluster, lookup is empty and the render must pass.
	appTemplate(t, appEnvs[0])
}

// IMM-3280: the classes a project may pick for an extra volume reach the API
// from api.volumes.extraStorageClasses (default longhorn,nfs); an empty value
// renders an empty list, which offers none.
func TestHuddleChartExtraStorageClasses(t *testing.T) {
	appRequireHelm(t)
	for _, e := range appEnvs {
		out := string(appTemplate(t, e))
		if !strings.Contains(out, `name: HUDDLE_VOLUMES_EXTRA_STORAGE_CLASSES, value: "longhorn,nfs"`) {
			t.Errorf("%s: the api must get HUDDLE_VOLUMES_EXTRA_STORAGE_CLASSES=longhorn,nfs by default", e.namespace)
		}
	}
	out := string(appTemplate(t, appEnvs[0], "--set", "api.volumes.extraStorageClasses="))
	if !strings.Contains(out, `name: HUDDLE_VOLUMES_EXTRA_STORAGE_CLASSES, value: ""`) {
		t.Error("an empty api.volumes.extraStorageClasses must render an empty list")
	}
}
