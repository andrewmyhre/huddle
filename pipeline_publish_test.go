package huddle

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
)

// TestPublishChartsStep pins IMM-3121's publish step: it runs on a push to
// main and never on the manual event (the pipeline has none; prod moves by bumping the pinned chart
// version in the homelab repo), it waits for every build that produces a
// digest it bakes in, it builds the same pinned helm as the test step, and
// no other step pushes a chart.
func TestPublishChartsStep(t *testing.T) {
	s := pipelineStepNamed(t, "publish-charts")

	if len(s.When) != 1 || s.When[0]["event"] != "push" || s.When[0]["branch"] != "main" {
		t.Errorf("publish-charts when = %v, want exactly one entry: push on main (never manual)", s.When)
	}
	for _, b := range []string{"build-api", "build-ui", "build-harness-claude", "build-harness-cli", "build-files"} {
		found := false
		for _, d := range s.DependsOn {
			found = found || d == b
		}
		if !found {
			t.Errorf("publish-charts does not depend on %s, whose digest it bakes into values.yaml", b)
		}
	}
	cmds := strings.Join(s.Commands, "\n")
	if !strings.Contains(cmds, "go install helm.sh/helm/v3/cmd/helm@v3.20.0") || !strings.Contains(cmds, "sh scripts/publish-charts.sh") {
		t.Errorf("publish-charts must install the pinned helm v3.20.0 and run scripts/publish-charts.sh, got:\n%s", cmds)
	}
	if s.Environment["REGISTRY"] == nil {
		t.Errorf("publish-charts has no REGISTRY (secret huddle_go_registry), which resolves the catalog image digests")
	}

	data, err := os.ReadFile(".woodpecker.yml")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "helm push"); n != 0 {
		t.Errorf(".woodpecker.yml has %d `helm push` lines; the push belongs in scripts/publish-charts.sh only", n)
	}
	// IMM-3126: ArgoCD deploys, so no step applies anything to the cluster.
	if strings.Contains(string(data), "kubectl") {
		t.Errorf(".woodpecker.yml mentions kubectl: no step may talk to the cluster")
	}
	for _, st := range allSteps(t) {
		if st.Name == "deploy-dev" || st.Name == "deploy-prod" {
			t.Errorf("step %s is back: ArgoCD deploys (IMM-3126)", st.Name)
		}
	}
}

// TestPublishChartsScriptPins pins the script's contract by its text: the
// version scheme, the registry and plain HTTP, the digest format check and
// the placeholder guard.
func TestPublishChartsScriptPins(t *testing.T) {
	b, err := os.ReadFile("scripts/publish-charts.sh")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	for _, want := range []string{
		`${CI_PIPELINE_NUMBER:?`,
		`registry.registry.svc.cluster.local:5000`,
		`helm push "$TGZ" "oci://$CHART_REGISTRY/charts" --plain-http`,
		`'^sha256:[0-9a-f]{64}$'`,
		`grep -q 'set-by-pipeline' "$WORK/packaged-values.yaml"`,
		`--version "$V" --app-version "$V"`,
		`for C in huddle-platform huddle; do`,
	} {
		if !strings.Contains(src, want) {
			t.Errorf("scripts/publish-charts.sh is missing %q", want)
		}
	}
}

// TestPublishChartsDryRun runs the real script in a scratch workspace with
// fake digests (PUBLISH_DRY_RUN=1: package, never push) and reads the
// packaged charts back: both versions are <major>.<minor>.<pipeline>, and
// every image digest landed on its own key of the packaged values.yaml.
func TestPublishChartsDryRun(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Fatalf("helm is not on PATH: %v", err)
	}
	hex := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }
	files := map[string]string{
		".api-image-digest":         hex("1"),
		".ui-image-digest":          hex("2"),
		".harness-image-digest":     hex("3"),
		".harness-cli-image-digest": hex("4"),
		".files-image-digest":       hex("5"),
	}
	types := map[string]string{"browser": hex("a"), "coding": hex("b"), "media": hex("c"), "ops": hex("d")}

	run := func(t *testing.T, mutate func(env map[string]string, ws string)) (string, string, error) {
		t.Helper()
		ws, out := t.TempDir(), t.TempDir()
		for n, v := range files {
			if err := os.WriteFile(filepath.Join(ws, n), []byte(v+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if o, err := exec.Command("cp", "-R", "charts", ws).CombinedOutput(); err != nil {
			t.Fatalf("copy charts: %v\n%s", err, o)
		}
		script, _ := filepath.Abs("scripts/publish-charts.sh")
		env := map[string]string{"CI_PIPELINE_NUMBER": "777", "PUBLISH_DRY_RUN": "1", "PUBLISH_OUT": out}
		for n, d := range types {
			env["TYPE_DIGEST_"+n] = d
		}
		if mutate != nil {
			mutate(env, ws)
		}
		cmd := exec.Command("sh", script)
		cmd.Dir = ws
		cmd.Env = append(os.Environ(), "HOME="+ws)
		for k, v := range env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		o, err := cmd.CombinedOutput()
		return string(o), out, err
	}

	t.Run("packages both charts with digests baked in", func(t *testing.T) {
		o, out, err := run(t, nil)
		if err != nil {
			t.Fatalf("publish-charts dry run failed: %v\n%s", err, o)
		}
		for _, n := range []string{"huddle-platform-" + chartMajorMinor(t, "huddle-platform") + ".777.tgz", "huddle-" + chartMajorMinor(t, "huddle") + ".777.tgz"} {
			if _, err := os.Stat(filepath.Join(out, n)); err != nil {
				t.Errorf("expected package %s: %v\n%s", n, err, o)
			}
		}
		x, err := exec.Command("tar", "-xzOf", filepath.Join(out, "huddle-"+chartMajorMinor(t, "huddle")+".777.tgz"), "huddle/values.yaml").Output()
		if err != nil {
			t.Fatal(err)
		}
		vals := string(x)
		if strings.Contains(vals, "set-by-pipeline") {
			t.Errorf("packaged values.yaml still has a placeholder")
		}
		// Each digest on the line of its own key, not just somewhere.
		for key, d := range map[string]string{"api": files[".api-image-digest"], "ui": files[".ui-image-digest"], "harnessClaude": files[".harness-image-digest"], "harnessCli": files[".harness-cli-image-digest"], "filesBroker": files[".files-image-digest"]} {
			re := regexp.MustCompile(`(?m)^` + key + `:\n(?:  .*\n)*?    digest: ` + d + `$`)
			if !re.MatchString(vals) {
				t.Errorf("packaged values.yaml has no %s.image.digest = %s", key, d)
			}
		}
		for n, d := range types {
			if !strings.Contains(vals, "{ name: "+n+", digest: "+d+" }") {
				t.Errorf("packaged values.yaml has no catalog row %s = %s", n, d)
			}
		}
	})

	t.Run("a malformed digest fails the step", func(t *testing.T) {
		o, _, err := run(t, func(env map[string]string, ws string) {
			_ = os.WriteFile(filepath.Join(ws, ".ui-image-digest"), []byte("sha256:short\n"), 0o644)
		})
		if err == nil || !strings.Contains(o, ".ui-image-digest is not a sha256 digest") {
			t.Errorf("want a failure naming .ui-image-digest, got err=%v\n%s", err, o)
		}
	})

	t.Run("an unresolved catalog image fails the step", func(t *testing.T) {
		o, _, err := run(t, func(env map[string]string, ws string) { delete(env, "TYPE_DIGEST_ops") })
		if err == nil || !strings.Contains(o, "catalog image ops") {
			t.Errorf("want a failure naming catalog image ops, got err=%v\n%s", err, o)
		}
	})

	t.Run("a placeholder that no digest fills fails the step", func(t *testing.T) {
		o, _, err := run(t, func(env map[string]string, ws string) {
			p := filepath.Join(ws, "charts/huddle/values.yaml")
			b, _ := os.ReadFile(p)
			_ = os.WriteFile(p, append(b, []byte("\nextra:\n  image:\n    digest: sha256:set-by-pipeline\n")...), 0o644)
		})
		if err == nil || !strings.Contains(o, "set-by-pipeline placeholder survived") {
			t.Errorf("want the placeholder guard to fail, got err=%v\n%s", err, o)
		}
	})
}

// TestChartInstallJob pins the kind install check in pr.yml: it installs the
// platform chart before the app chart on a pinned kind action and a
// Kubernetes version where ValidatingAdmissionPolicy is GA.
func TestChartInstallJob(t *testing.T) {
	_, raw := loadPRWorkflow(t)
	for _, want := range []string{"chart-install:", "helm/kind-action@", "node_image: kindest/node:v1.33", "sh scripts/ci-kind-install.sh"} {
		if !strings.Contains(raw, want) {
			t.Errorf("pr.yml is missing %q", want)
		}
	}
	b, err := os.ReadFile("scripts/ci-kind-install.sh")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	p, a := strings.Index(src, "helm install huddle-platform"), strings.Index(src, "helm install huddle ")
	if p < 0 || a < 0 || p > a {
		t.Errorf("ci-kind-install.sh must install huddle-platform before huddle (platform at %d, app at %d)", p, a)
	}
}

// chartMajorMinor reads major.minor from charts/<name>/Chart.yaml, so a chart
// version bump does not break the test.
func chartMajorMinor(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("charts", name, "Chart.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^version:\s*"?(\d+\.\d+)\.\d+"?\s*$`).FindStringSubmatch(string(b))
	if m == nil {
		t.Fatalf("no version in charts/%s/Chart.yaml", name)
	}
	return m[1]
}

// chartRegistryStub serves the three registry reads the script makes (catalog
// :main digests, a chart manifest by version, a chart's tag list) from a set
// of published "chart:version" keys.
type chartRegistryStub struct {
	mu        sync.Mutex
	published map[string]bool
}

func (f *chartRegistryStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case len(parts) == 3 && parts[0] == "_publish":
		f.published[parts[1]+":"+parts[2]] = true
	case len(parts) == 5 && parts[1] == "charts" && parts[3] == "manifests":
		if f.published[parts[2]+":"+parts[4]] {
			w.WriteHeader(200)
			return
		}
		w.WriteHeader(404)
	case len(parts) == 5 && parts[1] == "charts" && parts[3] == "tags":
		var tags []string
		for k := range f.published {
			if c, v, _ := strings.Cut(k, ":"); c == parts[2] {
				tags = append(tags, `"`+v+`"`)
			}
		}
		fmt.Fprintf(w, `{"name":"charts/%s","tags":[%s]}`, parts[2], strings.Join(tags, ","))
	case len(parts) == 4 && strings.HasPrefix(parts[1], "huddle-go-harness-") && parts[3] == "main":
		w.Header().Set("Docker-Content-Digest", "sha256:"+strings.Repeat("e", 64))
		w.WriteHeader(200)
	default:
		w.WriteHeader(500)
	}
}

// TestPublishChartsPush runs the real script against a fake registry with a
// fake `helm push` (package is the real helm), so the push path is
// exercised: a push that leaves no tag fails the step, and a version that is
// already published is neither pushed nor overwritten.
func TestPublishChartsPush(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Fatalf("helm is not on PATH: %v", err)
	}
	realHelm, _ := exec.LookPath("helm")
	script, _ := filepath.Abs("scripts/publish-charts.sh")
	charts, _ := filepath.Abs("charts")

	run := func(t *testing.T, reg *chartRegistryStub, noTagFor string) (string, error, string) {
		t.Helper()
		srv := httptest.NewServer(reg)
		defer srv.Close()
		host := strings.TrimPrefix(srv.URL, "http://")
		ws, bin := t.TempDir(), t.TempDir()
		pushLog := filepath.Join(ws, "pushes.log")
		// The fake helm: package is real; push records itself and, unless
		// told otherwise, publishes by touching a marker the test reads.
		fake := "#!/bin/sh\n" +
			"if [ \"$1\" = push ]; then\n" +
			"  f=$(basename \"$2\" .tgz)\n" +
			"  echo \"$f\" >> " + pushLog + "\n" +
			"  c=${f%-*}; v=${f##*-}\n" +
			"  [ \"$c\" = \"$NO_TAG_FOR\" ] || curl -sf -X POST \"http://$CHART_REGISTRY/_publish/$c/$v\" >/dev/null\n" +
			"  exit 0\n" +
			"fi\n" +
			"exec " + realHelm + " \"$@\"\n"
		if err := os.WriteFile(filepath.Join(bin, "helm"), []byte(fake), 0o755); err != nil {
			t.Fatal(err)
		}
		if o, err := exec.Command("cp", "-R", charts, ws).CombinedOutput(); err != nil {
			t.Fatalf("copy charts: %v\n%s", err, o)
		}
		for _, n := range []string{".api-image-digest", ".ui-image-digest", ".harness-image-digest", ".harness-cli-image-digest", ".files-image-digest"} {
			_ = os.WriteFile(filepath.Join(ws, n), []byte("sha256:"+strings.Repeat("9", 64)+"\n"), 0o644)
		}
		cmd := exec.Command("sh", script)
		cmd.Dir = ws
		cmd.Env = append(os.Environ(), "HOME="+ws, "PATH="+bin+":"+os.Getenv("PATH"), "CI_PIPELINE_NUMBER=777", "REGISTRY="+host, "CHART_REGISTRY="+host, "NO_TAG_FOR="+noTagFor)
		o, err := cmd.CombinedOutput()
		pushes, _ := os.ReadFile(pushLog)
		return string(o), err, string(pushes)
	}

	t.Run("pushes both charts and reads the tags back", func(t *testing.T) {
		reg := &chartRegistryStub{published: map[string]bool{}}
		o, err, pushes := run(t, reg, "")
		if err != nil || strings.Count(pushes, "\n") != 2 {
			t.Errorf("want two pushes and success, got err=%v pushes=%q\n%s", err, pushes, o)
		}
	})

	t.Run("a push that leaves no tag fails the step", func(t *testing.T) {
		reg := &chartRegistryStub{published: map[string]bool{}}
		o, err, _ := run(t, reg, "huddle-platform")
		if err == nil || !strings.Contains(o, "is not in the registry tag list after the push") {
			t.Errorf("want a tag-list failure, got err=%v\n%s", err, o)
		}
	})

	t.Run("an already published version is skipped, not overwritten", func(t *testing.T) {
		reg := &chartRegistryStub{published: map[string]bool{
			"huddle-platform:" + chartMajorMinor(t, "huddle-platform") + ".777": true,
		}}
		o, err, pushes := run(t, reg, "")
		if err != nil || !strings.Contains(o, "huddle-platform "+chartMajorMinor(t, "huddle-platform")+".777 is already published") {
			t.Fatalf("want a skip message and success, got err=%v\n%s", err, o)
		}
		if strings.Contains(pushes, "huddle-platform-") || !strings.Contains(pushes, "huddle-"+chartMajorMinor(t, "huddle")+".777") {
			t.Errorf("pushes = %q, want only the huddle chart", pushes)
		}
	})
}
