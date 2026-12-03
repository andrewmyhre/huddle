package huddle

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// runRender runs scripts/render-deploy.sh on src with env (and nothing else
// from the parent's environment but PATH), writing to dst when it is set.
func runRender(t *testing.T, env map[string]string, src string, dst ...string) (out string, code int) {
	t.Helper()
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	args := []string{filepath.Join(root, "scripts/render-deploy.sh"), src}
	args = append(args, dst...)
	cmd := exec.Command("sh", args...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	b, err := cmd.CombinedOutput()
	if ee, ok := err.(*exec.ExitError); ok {
		return string(b), ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return string(b), 0
}

func fixtureWith(mut func(map[string]string)) map[string]string {
	m := map[string]string{}
	for k, v := range deployFixture {
		m[k] = v
	}
	if mut != nil {
		mut(m)
	}
	return m
}

// TestEveryDeployFileRendersWithTheFixture: each file under deploy/ and the
// buildkitd config renders with only the documented variables, and no
// placeholder is left. A new ${HUDDLE_X} the script does not know fails
// here, in the script's own refusal.
func TestEveryDeployFileRendersWithTheFixture(t *testing.T) {
	files, err := filepath.Glob("deploy/*/*.yaml")
	if err != nil || len(files) < 30 {
		t.Fatalf("found %d deploy manifests (%v), expected many", len(files), err)
	}
	files = append(files, "docker/buildkitd.toml")
	placeholders := 0
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		placeholders += strings.Count(string(raw), "${HUDDLE_")
		out, code := runRender(t, deployFixture, f)
		if code != 0 {
			t.Errorf("%s: render exit %d: %s", f, code, out)
		}
		if strings.Contains(out, "${HUDDLE_") {
			t.Errorf("%s: a placeholder survived the render", f)
		}
	}
	// The control: the glob does reach files that carry placeholders, so a
	// clean pass above is not "nothing to render".
	if placeholders < 30 {
		t.Errorf("only %d placeholders across the deploy files, expected many", placeholders)
	}
}

// TestRenderFailsLoudlyOnMissingConfig: a placeholder the file uses with no
// value, an empty value, the placeholder `unset` or an unsafe value stops the
// render with a message naming the variable and writes nothing.
func TestRenderFailsLoudlyOnMissingConfig(t *testing.T) {
	for _, tc := range []struct {
		name string
		file string
		mut  func(map[string]string)
		want string
	}{
		{"registry absent", "deploy/dev/ui.yaml", func(m map[string]string) { delete(m, "HUDDLE_REGISTRY") }, "HUDDLE_REGISTRY is empty or unset"},
		{"registry empty", "deploy/dev/ui.yaml", func(m map[string]string) { m["HUDDLE_REGISTRY"] = "" }, "HUDDLE_REGISTRY is empty or unset"},
		{"registry is the secret placeholder", "deploy/dev/ui.yaml", func(m map[string]string) { m["HUDDLE_REGISTRY"] = "unset" }, "HUDDLE_REGISTRY is empty or unset"},
		{"admin subject empty", "deploy/prod/api.yaml", func(m map[string]string) { m["HUDDLE_ADMIN_SUB"] = "" }, "HUDDLE_ADMIN_SUB is empty or unset"},
		{"node list absent", "deploy/dev/api.yaml", func(m map[string]string) { delete(m, "HUDDLE_NODE_CIDRS") }, "HUDDLE_NODE_CIDRS is empty or unset"},
		{"namespaces absent, policy", "deploy/dev/agents-policy.yaml", func(m map[string]string) { delete(m, "HUDDLE_PROJECT_NAMESPACES") }, "HUDDLE_PROJECT_NAMESPACES is empty or unset"},
		{"node list absent, policy", "deploy/dev/agents-policy.yaml", func(m map[string]string) { delete(m, "HUDDLE_NODE_CIDRS") }, "HUDDLE_NODE_CIDRS is empty or unset"},
		{"host ip absent, nfs", "deploy/prod/files-broker-infra.yaml", func(m map[string]string) { delete(m, "HUDDLE_HOST_IP") }, "HUDDLE_HOST_IP is empty or unset"},
		{"a quote in a value", "deploy/dev/ui.yaml", func(m map[string]string) { m["HUDDLE_REGISTRY"] = `a"b` }, "outside"},
		{"a sed delimiter in a value", "deploy/dev/ui.yaml", func(m map[string]string) { m["HUDDLE_REGISTRY"] = "a#b" }, "outside"},
		{"a leading comma in the node list", "deploy/dev/api.yaml", func(m map[string]string) { m["HUDDLE_NODE_CIDRS"] = ",10.0.0.1/32" }, "empty list element"},
		{"a doubled comma in the node list", "deploy/dev/api.yaml", func(m map[string]string) { m["HUDDLE_NODE_CIDRS"] = "10.0.0.1/32,,10.0.0.2/32" }, "empty list element"},
		{"a trailing comma in the namespace list", "deploy/dev/agents-policy.yaml", func(m map[string]string) { m["HUDDLE_PROJECT_NAMESPACES"] = "proj-a," }, "empty list element"},
		{"a newline in a value", "deploy/dev/ui.yaml", func(m map[string]string) { m["HUDDLE_REGISTRY"] = "a\nb" }, "outside"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dst := filepath.Join(t.TempDir(), "out.yaml")
			out, code := runRender(t, fixtureWith(tc.mut), tc.file, dst)
			if code == 0 || !strings.Contains(out, tc.want) {
				t.Errorf("exit %d, output %q; want a failure containing %q", code, out, tc.want)
			}
			if _, err := os.Stat(dst); err == nil {
				t.Errorf("the render wrote %s although it failed", dst)
			}
		})
	}
}

// TestRenderOnlyNeedsWhatTheFileUses: the app manifests deploy-dev renders
// need no namespace list, so a missing HUDDLE_PROJECT_NAMESPACES (a value only
// the admin's agents-policy apply uses) does not stop them.
func TestRenderOnlyNeedsWhatTheFileUses(t *testing.T) {
	env := fixtureWith(func(m map[string]string) { delete(m, "HUDDLE_PROJECT_NAMESPACES") })
	for _, f := range []string{"deploy/dev/api.yaml", "deploy/prod/api.yaml", "deploy/dev/ui.yaml", "deploy/dev/files-broker.yaml", "deploy/prod/files-broker.yaml"} {
		if out, code := runRender(t, env, f); code != 0 {
			t.Errorf("%s: exit %d: %s", f, code, out)
		}
	}
}

// TestRenderRefusesAnUnknownPlaceholder: a typo in a manifest must not pass
// as literal text into the cluster.
func TestRenderRefusesAnUnknownPlaceholder(t *testing.T) {
	src := filepath.Join(t.TempDir(), "x.yaml")
	if err := os.WriteFile(src, []byte("image: ${HUDDLE_REGISTRY}/a\nsub: ${HUDDLE_ADMIN_SUBJECT}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, code := runRender(t, deployFixture, src)
	if code == 0 || !strings.Contains(out, "${HUDDLE_ADMIN_SUBJECT}, which is not a known placeholder") {
		t.Errorf("exit %d, output %q", code, out)
	}
}

// TestRenderFillsEachValueWhereItBelongs reads the rendered manifests for
// the exact values, so a placeholder in the wrong place, or a derived list
// built wrongly, fails here and not on a cluster.
func TestRenderFillsEachValueWhereItBelongs(t *testing.T) {
	for _, env := range []string{"dev", "prod"} {
		api := mustReadManifest(t, "deploy/"+env+"/api.yaml")
		for _, w := range []string{
			`name: HUDDLE_ADMIN_SUB, value: "` + deployFixture["HUDDLE_ADMIN_SUB"] + `"`,
			`name: HUDDLE_ATTACHMENT_ORIGINS, value: "` + deployFixture["HUDDLE_ATTACHMENT_ORIGINS"] + `"`,
			`name: HUDDLE_RUNTIME_KUBERNETES_APISERVER_EGRESS, value: "192.168.77.10/32:6443"`,
			`name: HUDDLE_RUNTIME_KUBERNETES_PRIVATE_PROVIDER_EGRESS, value: "192.168.77.11/32:9100"`,
			`172.16.0.0/12,` + deployFixture["HUDDLE_NODE_CIDRS"] + `"`,
		} {
			if !strings.Contains(api, w) {
				t.Errorf("%s api.yaml lacks %s", env, w)
			}
		}
		pol := mustReadManifest(t, "deploy/"+env+"/agents-policy.yaml")
		for _, w := range []string{
			`'172.16.0.0/12', '192.168.77.10/32', '192.168.77.67/32', '192.168.77.68/32', '192.168.77.69/32']`,
			`'huddle-go-test', 'proj-example-a', 'proj-example-b']`,
			`expression: "'192.168.77.10/32'"`,
		} {
			if !strings.Contains(pol, w) {
				t.Errorf("%s agents-policy.yaml lacks %s", env, w)
			}
		}
		infra := mustReadManifest(t, "deploy/"+env+"/files-broker-infra.yaml")
		if !strings.Contains(infra, "server: 192.168.77.10\n") {
			t.Errorf("%s files-broker-infra.yaml does not mount the NFS host", env)
		}
	}
}

// TestDeployFilesCarryNoRealValue: the manifests, the pipeline, the build
// script and the Go default hold none of the values IMM-2829 moved to deploy
// time. scrub_test.go's rules cover the same values repository-wide; this is
// the focused pin, with its control below. The values are built from parts so
// this file does not itself trip the scrub test.
func TestDeployFilesCarryNoRealValue(t *testing.T) {
	re := regexp.MustCompile(`192\.168\.0\.[1-9]|` + "1157878" + `\d+|role` + "-up|sleeper" + "-service")
	files, _ := filepath.Glob("deploy/*/*.yaml")
	files = append(files, ".woodpecker.yml", ".copier-answers.yml", "docker/build.sh", "docker/buildkitd.toml", "settings/settings.go")
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if m := re.Find(b); m != nil {
			t.Errorf("%s holds %q", f, m)
		}
	}
	if !re.MatchString("registry: 192.168.0."+"10:30500") || !re.MatchString("node sleeper"+"-service") || !re.MatchString("sub 1157878"+"13394515032") {
		t.Error("the pattern is dead")
	}
}
