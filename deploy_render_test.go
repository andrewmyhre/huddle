package huddle

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// The charts take deploy-time values (IMM-2829): the repository names no real
// registry, address, admin subject or namespace. Every test that parses a
// rendered object reads it through chartManifest, which runs helm template
// with the fixture values below. So the fixture is the one place the tests
// name an address.
//
// The values are made up: 192.168.77.x is the documentation range this
// repository's READMEs use and the subject is not an account.
var deployFixture = map[string]string{
	"HUDDLE_REGISTRY":           "registry.example.com:30500",
	"HUDDLE_HOST_IP":            "192.168.77.10",
	"HUDDLE_NODE_CIDRS":         "192.168.77.10/32,192.168.77.67/32,192.168.77.68/32,192.168.77.69/32",
	"HUDDLE_PROVIDER_IP":        "192.168.77.11",
	"HUDDLE_ADMIN_SUB":          "100000000000000000001",
	"HUDDLE_ATTACHMENT_ORIGINS": "http://minio.attachments.svc.cluster.local:9000",
}

// testDigest is a made-up image digest the tests substitute for the chart's
// placeholder.
const testDigest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// wantDeploySecret fails unless the step's env var is exactly one from_secret.
func wantDeploySecret(t *testing.T, name string, step pipelineStep, env, secret string) {
	t.Helper()
	m, _ := step.Environment[env].(map[string]any)
	if len(m) != 1 || m["from_secret"] != secret {
		t.Errorf("%s %s = %v, want from_secret %s (no value in the file)", name, env, step.Environment[env], secret)
	}
}

// allSteps is every step of .woodpecker.yml, with its environment kept raw so
// a from_secret mapping is visible.
func allSteps(t *testing.T) []pipelineStep {
	t.Helper()
	var doc struct {
		Steps []pipelineStep `yaml:"steps"`
	}
	if err := yaml.Unmarshal([]byte(mustRead(t, ".woodpecker.yml")), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Steps) == 0 {
		t.Fatal("no steps parsed")
	}
	return doc.Steps
}

// TestNoStepNamesAServiceAccount: Woodpecker lets any step of any repo name
// any ServiceAccount in `woodpecker`, so a step that names one runs with that
// account's rights for whoever can add such a step. No step may name one.
func TestNoStepNamesAServiceAccount(t *testing.T) {
	for _, s := range allSteps(t) {
		if got := s.Backend.Kubernetes.ServiceAccountName; got != "" {
			t.Errorf("step %s names ServiceAccount %q", s.Name, got)
		}
	}
	// The raw text too: the key may sit where the struct does not look.
	if re := regexp.MustCompile(`(?m)^\s*serviceAccountName:`); re.MatchString(mustRead(t, ".woodpecker.yml")) {
		t.Error(".woodpecker.yml still sets serviceAccountName somewhere")
	}
}

// TestBuildStepsRecordTheirDigests: build-api, build-ui, build-harness-claude
// and build-harness-cli each measure the digest buildkit pushed (from its own
// metadata, validated) and leave it in the workspace for publish-charts,
// which depends on all of them.
func TestBuildStepsRecordTheirDigests(t *testing.T) {
	deps := pipelineStepNamed(t, "publish-charts").DependsOn
	for step, file := range map[string]string{
		"build-api":            ".api-image-digest",
		"build-ui":             ".ui-image-digest",
		"build-harness-claude": ".harness-image-digest",
		"build-harness-cli":    ".harness-cli-image-digest",
	} {
		s := pipelineStepNamed(t, step)
		cmds := strings.Join(s.Commands, "\n")
		for _, w := range []string{
			"--metadata-file /tmp/image.json",
			`"containerimage.digest"`,
			`grep -Eq '^sha256:[0-9a-f]{64}$'`,
			"> " + file,
		} {
			if !strings.Contains(cmds, w) {
				t.Errorf("%s commands are missing %q", step, w)
			}
		}
		if !slices.Contains(deps, step) {
			t.Errorf("publish-charts does not depend on %s", step)
		}
	}
}
