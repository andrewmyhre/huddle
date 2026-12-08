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
	"sort"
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
)

var appCatalog = []struct{ name, digest string }{
	{"browser", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
	{"coding", "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
	{"media", "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"},
	{"ops", "sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"},
}

// appAllowedDiffs lists the labels and annotations the chart may differ on,
// as "<kind>/<name>:<path prefix>". Empty: the chart adds nothing Helm-side
// (no helm.sh/chart or managed-by labels) and the pipeline's own
// huddle-go/commit annotation is stamped after deploy, so it is off by default.
var appAllowedDiffs = []string{}

// appOwnedByPlatform are the raw files this chart does NOT render: every
// Role, RoleBinding and ServiceAccount lives in charts/huddle-platform (the
// huddle AppProject blacklists them), and deployer-token.yaml is in neither
// chart. The test checks they exist, so a rename here is noticed, and that
// the chart renders none of those kinds.
var appOwnedByPlatform = []string{"rbac.yaml", "api-rbac.yaml", "agents-rbac.yaml"}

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

// appRawRender is what deploy-dev / deploy-prod apply: render-deploy.sh, then
// the same sed substitutions of the digests.
func appRawRender(t *testing.T, e appEnv) []byte {
	t.Helper()
	var types []string
	for _, c := range appCatalog {
		types = append(types, fmt.Sprintf("%s=%s/huddle-go-harness-%s@%s", c.name, deployFixture["HUDDLE_REGISTRY"], c.name, c.digest))
	}
	repl := strings.NewReplacer(
		"huddle-go-api@sha256:set-by-pipeline", "huddle-go-api@"+appDigestAPI,
		"huddle-go-ui@sha256:set-by-pipeline", "huddle-go-ui@"+appDigestUI,
		"huddle-go-harness-claude@sha256:set-by-pipeline", "huddle-go-harness-claude@"+appDigestClaude,
		"huddle-go-harness-cli@sha256:set-by-pipeline", "huddle-go-harness-cli@"+appDigestCLI,
		"types-set-by-pipeline", strings.Join(types, ","),
	)
	var all []byte
	for _, f := range []string{"api", "ui", "ingress", "ingress-upload"} {
		all = append(all, "\n---\n"...)
		all = append(all, repl.Replace(mustReadManifest(t, "deploy/"+e.name+"/"+f+".yaml"))...)
	}
	if strings.Contains(string(all), "set-by-pipeline") {
		t.Fatal("raw render: a set-by-pipeline placeholder survived")
	}
	return all
}

func appDiff(prefix string, got, want any, out *[]string) {
	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			*out = append(*out, fmt.Sprintf("%s: chart has %v, raw has a map", prefix, got))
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
			appDiff(prefix+"."+k, g[k], w[k], out)
		}
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			*out = append(*out, fmt.Sprintf("%s: chart has %v, raw has %v", prefix, got, want))
			return
		}
		for i := range w {
			appDiff(fmt.Sprintf("%s[%d]", prefix, i), g[i], w[i], out)
		}
	default:
		if !reflect.DeepEqual(got, want) {
			*out = append(*out, fmt.Sprintf("%s: chart has %#v, raw has %#v", prefix, got, want))
		}
	}
}

func appAllowed(kind, name, path string) bool {
	for _, a := range appAllowedDiffs {
		if strings.HasPrefix(kind+"/"+name+":"+path, a) {
			return true
		}
	}
	return false
}

func TestHuddleChartMatchesRawDeploy(t *testing.T) {
	appRequireHelm(t)
	for _, e := range appEnvs {
		t.Run(e.name, func(t *testing.T) {
			chart := appParse(t, "chart "+e.name, appTemplate(t, e))
			raw := appParse(t, "raw "+e.name, appRawRender(t, e))
			if len(raw) != 6 {
				t.Fatalf("raw %s: %d objects, want 6 (2 Deployments, 2 Services, 2 Ingresses)", e.name, len(raw))
			}
			var problems []string
			for k, w := range raw {
				g, ok := chart[k]
				if !ok {
					problems = append(problems, "chart is missing "+k)
					continue
				}
				var d []string
				appDiff("", g, w, &d)
				md := w["metadata"].(map[string]any)
				for _, line := range d {
					path := strings.SplitN(line, ":", 2)[0]
					if appAllowed(fmt.Sprint(w["kind"]), fmt.Sprint(md["name"]), path) {
						continue
					}
					problems = append(problems, k+" "+line)
				}
			}
			for k := range chart {
				if _, ok := raw[k]; !ok {
					problems = append(problems, "chart renders "+k+", which the raw files do not")
				}
			}
			sort.Strings(problems)
			for _, p := range problems {
				t.Error(p)
			}
			t.Logf("%s: %d objects compared", e.name, len(raw))

			// Owned by huddle-platform: the chart renders none of these kinds.
			for k := range chart {
				for _, bad := range []string{" Role ", " RoleBinding ", " ServiceAccount ", " ClusterRole"} {
					if strings.Contains(k, bad) {
						t.Errorf("chart renders %s: RBAC and ServiceAccounts belong to charts/huddle-platform", k)
					}
				}
			}
			for _, f := range appOwnedByPlatform {
				if _, err := os.Stat("deploy/" + e.name + "/" + f); err != nil {
					t.Errorf("deploy/%s/%s is listed as owned by huddle-platform but is gone: %v", e.name, f, err)
				}
			}
		})
	}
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
