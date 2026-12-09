package huddle

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// IMM-3146: the storage classes admitted for project volume claims are the
// platform value admittedStorageClasses (IMM-3152, formerly projectVolumeClasses). It feeds both claim policies and the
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
func volumeClassVars(t *testing.T, env string, objs map[string]map[string]any) (agents, apins, published string) {
	t.Helper()
	expr := func(kind, name string) string {
		for key, o := range objs {
			if !strings.Contains(key, " "+kind+" ") || !strings.HasSuffix(key, "/"+name) {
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
	e := envFor(env)
	agents = expr("ValidatingAdmissionPolicy", e.policy+"agents-claims")
	apins = expr("ValidatingAdmissionPolicy", e.policy+"project-claims")
	for key, o := range objs {
		if strings.Contains(key, "ConfigMap") && strings.HasSuffix(key, "/huddle-go-platform") {
			published, _ = nested(o, "data", "admittedStorageClasses").(string)
			// The IMM-3146 key is kept for one release with the same content.
			if old, _ := nested(o, "data", "projectVolumeClasses").(string); old != published {
				t.Errorf("ConfigMap projectVolumeClasses %q differs from admittedStorageClasses %q", old, published)
			}
		}
	}
	return
}

func TestAdmittedStorageClassesDefaultIsLonghornAndNfsEverywhere(t *testing.T) {
	for _, env := range []string{"dev", "prod"} {
		out, err := platformHelmWith(t, env)
		if err != nil {
			t.Fatalf("helm: %v\n%s", err, out)
		}
		a, b, p := volumeClassVars(t, env, platformSplit(t, out))
		if a != "['longhorn', 'nfs']" || b != "['longhorn', 'nfs']" || p != "longhorn,nfs" {
			t.Errorf("%s defaults: agents policy %q, api policy %q, ConfigMap %q; want ['longhorn', 'nfs'] twice and longhorn,nfs", env, a, b, p)
		}
	}
}

func TestAdmittedStorageClassesFeedBothPoliciesAndTheConfigMap(t *testing.T) {
	out, err := platformHelmWith(t, "dev", "admittedStorageClasses={longhorn,nfs,fast}")
	if err != nil {
		t.Fatalf("helm: %v\n%s", err, out)
	}
	a, b, p := volumeClassVars(t, "dev", platformSplit(t, out))
	if a != "['longhorn', 'nfs', 'fast']" || b != a || p != "longhorn,nfs,fast" {
		t.Errorf("agents policy %q, api policy %q, ConfigMap %q; want ['longhorn', 'nfs', 'fast'] twice and longhorn,nfs,fast", a, b, p)
	}
}

func TestAdmittedStorageClassesRefuseABadNameAndAnEmptyList(t *testing.T) {
	for _, set := range []string{"admittedStorageClasses={a'b}", "admittedStorageClasses={Bad}", "admittedStorageClasses={}"} {
		if out, err := platformHelmWith(t, "dev", set); err == nil {
			t.Errorf("--set %s rendered; want a refusal:\n%.300s", set, out)
		}
	}
}

// IMM-3152: the cap is checked on CREATE only. Neither claim policy matches an
// UPDATE, so a live claim in a class outside the cap (the old `fast` sessions
// claims) keeps working: it is reused, never re-admitted.
func TestClaimPoliciesAreCreateAndDeleteOnly(t *testing.T) {
	for _, env := range []string{"dev", "prod"} {
		out, err := platformHelmWith(t, env)
		if err != nil {
			t.Fatalf("helm: %v\n%s", err, out)
		}
		e := envFor(env)
		objs := platformSplit(t, out)
		for _, name := range []string{e.policy + "agents-claims", e.policy + "project-claims"} {
			found := false
			for key, o := range objs {
				if !strings.Contains(key, " ValidatingAdmissionPolicy ") || !strings.HasSuffix(key, "/"+name) {
					continue
				}
				found = true
				rules, _ := nested(o, "spec", "matchConstraints", "resourceRules").([]any)
				for _, r := range rules {
					ops, _ := r.(map[string]any)["operations"].([]any)
					if len(ops) != 2 || ops[0] != "CREATE" || ops[1] != "DELETE" {
						t.Errorf("%s %s: operations %v, want [CREATE DELETE]", env, name, ops)
					}
				}
				if len(rules) == 0 {
					t.Errorf("%s %s: no resourceRules", env, name)
				}
			}
			if !found {
				t.Errorf("%s: policy %s not rendered", env, name)
			}
		}
	}
}
