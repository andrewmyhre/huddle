package huddle

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// IMM-3126: no step of .woodpecker.yml applies anything to a cluster any more.
// Dev and prod deploy through ArgoCD from the charts publish-charts pushes.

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

// TestNoStepNamesAServiceAccount: Woodpecker lets any step of any repo name any
// ServiceAccount in `woodpecker`, so no step may name one.
func TestNoStepNamesAServiceAccount(t *testing.T) {
	for _, s := range allSteps(t) {
		if got := s.Backend.Kubernetes.ServiceAccountName; got != "" {
			t.Errorf("step %s names ServiceAccount %q", s.Name, got)
		}
	}
	if re := regexp.MustCompile(`(?m)^\s*serviceAccountName:`); re.MatchString(mustRead(t, ".woodpecker.yml")) {
		t.Error(".woodpecker.yml still sets serviceAccountName somewhere")
	}
}

// TestPipelineAppliesNothingToACluster: no step is a deploy step, none reads a
// deployer token, and no command runs kubectl or the removed render script.
func TestPipelineAppliesNothingToACluster(t *testing.T) {
	for _, s := range allSteps(t) {
		if strings.HasPrefix(s.Name, "deploy") {
			t.Errorf("step %s is back: deploys go through ArgoCD (IMM-3126)", s.Name)
		}
		for name, v := range s.Environment {
			if m, ok := v.(map[string]any); ok {
				if sec, _ := m["from_secret"].(string); strings.Contains(sec, "deployer_token") {
					t.Errorf("step %s reads deployer secret %s (env %s)", s.Name, sec, name)
				}
			}
		}
		cmds := strings.Join(s.Commands, "\n")
		for _, bad := range []string{"kubectl ", "render-deploy.sh", "huddle-go-image-digests", "tokenFile:"} {
			if strings.Contains(cmds, bad) {
				t.Errorf("step %s commands contain %q", s.Name, bad)
			}
		}
	}
	raw := mustRead(t, ".woodpecker.yml")
	if regexp.MustCompile(`(?m)^\s+secrets:`).MatchString(raw) {
		t.Error(".woodpecker.yml uses a legacy `secrets:` list")
	}
}

// TestBuildStepsRecordTheirDigests: build-api, build-ui, build-harness-claude
// and build-harness-cli each measure the digest buildkit pushed (from its own
// metadata, validated) and leave it in the workspace for publish-charts, which
// depends on all of them.
func TestBuildStepsRecordTheirDigests(t *testing.T) {
	deps := pipelineStepNamed(t, "publish-charts").DependsOn
	for step, file := range map[string]string{
		"build-api":            ".api-image-digest",
		"build-ui":             ".ui-image-digest",
		"build-harness-claude": ".harness-image-digest",
		"build-harness-cli":    ".harness-cli-image-digest",
	} {
		cmds := strings.Join(pipelineStepNamed(t, step).Commands, "\n")
		for _, w := range []string{"--metadata-file /tmp/image.json", `"containerimage.digest"`, `grep -Eq '^sha256:[0-9a-f]{64}$'`, "> " + file} {
			if !strings.Contains(cmds, w) {
				t.Errorf("%s commands are missing %q", step, w)
			}
		}
		if !slices.Contains(deps, step) {
			t.Errorf("publish-charts does not depend on %s", step)
		}
	}
}
