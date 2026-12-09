package huddle

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// IMM-3146: the storage classes admitted for project volume claims are the
// platform value projectVolumeClasses. It feeds both claim policies and the
// huddle-go-platform ConfigMap the API reads, so the three cannot disagree.

func platformHelmWith(t *testing.T, env string, set ...string) ([]byte, error) {
	t.Helper()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Fatalf("helm is not on PATH: this test fails rather than skips (CI installs it): %v", err)
	}
	args := []string{"template", "huddle-platform", platformChartDir, "-f", filepath.Join(platformChartDir, "values-"+env+".yaml")}
	for _, s := range set {
		args = append(args, "--set", s)
	}
	return exec.Command(helm, args...).CombinedOutput()
}

// volumeClassVars returns the allowedVolumeClasses expression of each claim
// policy and the ConfigMap's projectVolumeClasses.
func volumeClassVars(t *testing.T, objs map[string]map[string]any) (agents, apins, published string) {
	t.Helper()
	expr := func(kind, name string) string {
		for key, o := range objs {
			if !strings.Contains(key, kind) || !strings.HasSuffix(key, "/"+name) {
				continue
			}
			vars, _ := nested(o, "spec", "variables").([]any)
			for _, v := range vars {
				m, _ := v.(map[string]any)
				if m["name"] == "allowedVolumeClasses" {
					s, _ := m["expression"].(string)
					return s
				}
			}
		}
		t.Fatalf("no allowedVolumeClasses variable in %s %s", kind, name)
		return ""
	}
	e := envFor("dev")
	agents = expr("ValidatingAdmissionPolicy", e.policy+"agents-claims")
	apins = expr("ValidatingAdmissionPolicy", e.policy+"project-claims")
	for key, o := range objs {
		if strings.Contains(key, "ConfigMap") && strings.HasSuffix(key, "/huddle-go-platform") {
			published, _ = nested(o, "data", "projectVolumeClasses").(string)
		}
	}
	return
}

func TestProjectVolumeClassesDefaultIsLonghornEverywhere(t *testing.T) {
	out, err := platformHelmWith(t, "dev")
	if err != nil {
		t.Fatalf("helm: %v\n%s", err, out)
	}
	a, b, p := volumeClassVars(t, platformSplit(t, out))
	if a != "['longhorn']" || b != "['longhorn']" || p != "longhorn" {
		t.Errorf("defaults: agents policy %q, api policy %q, ConfigMap %q; want ['longhorn'] twice and longhorn", a, b, p)
	}
}

func TestProjectVolumeClassesFeedBothPoliciesAndTheConfigMap(t *testing.T) {
	out, err := platformHelmWith(t, "dev", "projectVolumeClasses={longhorn,nfs}")
	if err != nil {
		t.Fatalf("helm: %v\n%s", err, out)
	}
	a, b, p := volumeClassVars(t, platformSplit(t, out))
	if a != "['longhorn', 'nfs']" || b != "['longhorn', 'nfs']" || p != "longhorn,nfs" {
		t.Errorf("agents policy %q, api policy %q, ConfigMap %q; want ['longhorn', 'nfs'] twice and longhorn,nfs", a, b, p)
	}
}

func TestProjectVolumeClassesRefuseABadNameAndAnEmptyList(t *testing.T) {
	for _, set := range []string{"projectVolumeClasses={a'b}", "projectVolumeClasses={Bad}", "projectVolumeClasses={}"} {
		if out, err := platformHelmWith(t, "dev", set); err == nil {
			t.Errorf("--set %s rendered; want a refusal:\n%.300s", set, out)
		}
	}
}
