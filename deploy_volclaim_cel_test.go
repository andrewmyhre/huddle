// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package huddle

import (
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/harness/runtime"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// celVolClaim is a project volume claim as IMM-3026 makes it:
// project-<uuid>-vol-<name>, labelled with the project and volume-kind=extra,
// in an allowed class.
func celVolClaim(project, name string) *corev1.PersistentVolumeClaim {
	class := "longhorn"
	return &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name: "project-" + project + "-vol-" + name,
			Labels: map[string]string{
				"huddle-go/project":     project,
				"huddle-go/volume-kind": "extra",
			},
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			StorageClassName: &class,
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")},
			},
		},
	}
}

// TestVolumeClaimsAdmission (IMM-3027): in dev and prod, both the agents
// claims policy and the API-namespace claims policy admit a project volume
// claim and refuse every near miss.
func TestVolumeClaimsAdmission(t *testing.T) {
	for _, e := range []deployEnv{devEnv, prodEnv} {
		t.Run(e.name, func(t *testing.T) {
			agents := loadPolicies(t, e.dir+"/agents-policy.yaml")[e.policy+"agents-claims"]
			apins := loadPolicies(t, e.dir+"/api-pvc-policy.yaml")[e.policy+"project-claims"]
			if agents == nil || apins == nil {
				t.Fatal("claims policies missing")
			}
			for polName, pol := range map[string]*compiled{"agents": agents, "api-ns": apins} {
				t.Run(polName, func(t *testing.T) {
					base := celVolClaim(celProject, "data")
					mustAllow(t, "create", pol.eval(t, "CREATE", e.apiUser(), base, nil))
					nfs := base.DeepCopy()
					nfsClass := "nfs"
					nfs.Spec.StorageClassName = &nfsClass
					mustAllow(t, "create on nfs, the other admitted class", pol.eval(t, "CREATE", e.apiUser(), nfs, nil))
					mustAllow(t, "create 14-char name", pol.eval(t, "CREATE", e.apiUser(), celVolClaim(celProject, "abcdefghijklmn"), nil))
					mustAllow(t, "create 1-char name", pol.eval(t, "CREATE", e.apiUser(), celVolClaim(celProject, "a"), nil))
					mustAllow(t, "create hyphenated name", pol.eval(t, "CREATE", e.apiUser(), celVolClaim(celProject, "a-b-1"), nil))
					bound := base.DeepCopy()
					bound.Spec.VolumeName = "pvc-123"
					bound.Status.Phase = corev1.ClaimBound
					// A delete is checked on the stored claim (oldObject), and
					// the stored claim's class is not rechecked.
					bound.Spec.StorageClassName = nil
					mustAllow(t, "delete bound claim from oldObject", pol.eval(t, "DELETE", e.apiUser(), nil, bound))

					for name, mut := range map[string]func(*corev1.PersistentVolumeClaim){
						"another project's uuid in the name": func(c *corev1.PersistentVolumeClaim) {
							c.Name = "project-" + celOther + "-vol-data"
						},
						"label of another project": func(c *corev1.PersistentVolumeClaim) { c.Labels["huddle-go/project"] = celOther },
						"label missing":            func(c *corev1.PersistentVolumeClaim) { delete(c.Labels, "huddle-go/project") },
						"no labels":                func(c *corev1.PersistentVolumeClaim) { c.Labels = nil },
						"15-char name": func(c *corev1.PersistentVolumeClaim) {
							c.Name = "project-" + celProject + "-vol-abcdefghijklmno"
						},
						"extra segment after uuid": func(c *corev1.PersistentVolumeClaim) {
							c.Name = "project-" + celProject + "-evil-vol-data"
						},
						"non-hex uuid": func(c *corev1.PersistentVolumeClaim) {
							c.Name = "project-zzzzzzzz-6c8f-4a52-9a43-3f1d2e7c9b10-vol-data"
							c.Labels["huddle-go/project"] = "zzzzzzzz-6c8f-4a52-9a43-3f1d2e7c9b10"
						},
						"empty name":      func(c *corev1.PersistentVolumeClaim) { c.Name = "project-" + celProject + "-vol-" },
						"uppercase name":  func(c *corev1.PersistentVolumeClaim) { c.Name = "project-" + celProject + "-vol-Data" },
						"leading hyphen":  func(c *corev1.PersistentVolumeClaim) { c.Name = "project-" + celProject + "-vol--data" },
						"trailing hyphen": func(c *corev1.PersistentVolumeClaim) { c.Name = "project-" + celProject + "-vol-data-" },
						"underscore name": func(c *corev1.PersistentVolumeClaim) { c.Name = "project-" + celProject + "-vol-da_ta" },
						"dotted name":     func(c *corev1.PersistentVolumeClaim) { c.Name = "project-" + celProject + "-vol-da.ta" },
						"class outside the list": func(c *corev1.PersistentVolumeClaim) {
							other := "fast"
							c.Spec.StorageClassName = &other
						},
						"no class": func(c *corev1.PersistentVolumeClaim) { c.Spec.StorageClassName = nil },
					} {
						t.Run(name, func(t *testing.T) {
							c := base.DeepCopy()
							mut(c)
							mustRefuse(t, name, pol.eval(t, "CREATE", e.apiUser(), c, nil))
						})
					}
					other := base.DeepCopy()
					other.Labels["huddle-go/project"] = celOther
					mustRefuse(t, "delete with another project's label", pol.eval(t, "DELETE", e.apiUser(), nil, other))
					other = base.DeepCopy()
					other.Name = strings.Replace(other.Name, "-vol-", "-vox-", 1)
					mustRefuse(t, "delete a misnamed claim", pol.eval(t, "DELETE", e.apiUser(), nil, other))
				})
			}
			// Only the agents policy pins volume-kind and the create-only
			// source fields beyond the project label.
			noKind := celVolClaim(celProject, "data")
			delete(noKind.Labels, "huddle-go/volume-kind")
			mustRefuse(t, "no volume-kind label", agents.eval(t, "CREATE", e.apiUser(), noKind, nil))
			wrongKind := celVolClaim(celProject, "data")
			wrongKind.Labels["huddle-go/volume-kind"] = "files"
			mustRefuse(t, "wrong volume-kind label", agents.eval(t, "CREATE", e.apiUser(), wrongKind, nil))
			vn := celVolClaim(celProject, "data")
			vn.Spec.VolumeName = "pvc-postgres"
			mustRefuse(t, "volumeName", agents.eval(t, "CREATE", e.apiUser(), vn, nil))
			sel := celVolClaim(celProject, "data")
			sel.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{"a": "b"}}
			mustRefuse(t, "selector", agents.eval(t, "CREATE", e.apiUser(), sel, nil))
			ds := celVolClaim(celProject, "data")
			ds.Spec.DataSource = &corev1.TypedLocalObjectReference{Kind: "PersistentVolumeClaim", Name: "postgres-data"}
			mustRefuse(t, "dataSource", agents.eval(t, "CREATE", e.apiUser(), ds, nil))
			dsr := celVolClaim(celProject, "data")
			ns := "other"
			dsr.Spec.DataSourceRef = &corev1.TypedObjectReference{Kind: "PersistentVolumeClaim", Name: "postgres-data", Namespace: &ns}
			mustRefuse(t, "dataSourceRef", agents.eval(t, "CREATE", e.apiUser(), dsr, nil))
		})
	}
}

// TestPodMountsOnlyItsOwnProjectVolumes (IMM-3027): a harness pod may mount
// project-<its uuid>-vol-<name> and no other project's volume claim.
func TestPodMountsOnlyItsOwnProjectVolumes(t *testing.T) {
	for _, e := range []deployEnv{devEnv, prodEnv} {
		t.Run(e.name, func(t *testing.T) {
			pods := loadPolicies(t, e.dir+"/agents-policy.yaml")[e.policy+"harness-pods"]
			d := celDriverFor(t, e)
			mk := func(claim string) *corev1.Pod {
				p := defaulted(d.Pod(celLaunch, celSpec(), runtime.DialInfo{Addr: "hub:8080", Token: "t"}))
				p.Spec.Volumes = append(p.Spec.Volumes, corev1.Volume{Name: "vol-x", VolumeSource: corev1.VolumeSource{
					PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim}}})
				return p
			}
			own := "project-" + celProject + "-vol-"
			mustAllow(t, "own volume", pods.eval(t, "CREATE", e.apiUser(), mk(own+"data"), nil))
			mustAllow(t, "own 14-char volume", pods.eval(t, "CREATE", e.apiUser(), mk(own+"abcdefghijklmn"), nil))
			for name, claim := range map[string]string{
				"another project's volume": "project-" + celOther + "-vol-data",
				"15-char name":             own + "abcdefghijklmno",
				"empty name":               own,
				"uppercase":                own + "Data",
				"leading hyphen":           own + "-data",
				"prefix only":              strings.TrimSuffix(own, "-vol-") + "-vol",
				"other suffix":             "project-" + celProject + "-volx-data",
				"postgres":                 "postgres-data",
			} {
				t.Run(name, func(t *testing.T) {
					mustRefuse(t, name, pods.eval(t, "CREATE", e.apiUser(), mk(claim), nil))
				})
			}
		})
	}
}

// TestPlatformCapAppliesToSessionsAndNotToFiles (IMM-3152, MVP): the cap
// (admittedStorageClasses) governs the sessions claim, the repository
// workspace and extra volumes; the files claim keeps its own rule (any class)
// until the files broker rework. Every claim volumes.Kube really makes today
// is admitted in dev and prod. (TestClaimPoliciesAreCreateAndDeleteOnly shows
// the policies never see an UPDATE.)
func TestPlatformCapAppliesToSessionsAndNotToFiles(t *testing.T) {
	for _, e := range []deployEnv{devEnv, prodEnv} {
		t.Run(e.name, func(t *testing.T) {
			agents := loadPolicies(t, e.dir+"/agents-policy.yaml")[e.policy+"agents-claims"]
			apins := loadPolicies(t, e.dir+"/api-pvc-policy.yaml")[e.policy+"project-claims"]
			with := func(c corev1.PersistentVolumeClaim, class string) *corev1.PersistentVolumeClaim {
				c = *c.DeepCopy()
				if class == "" {
					c.Spec.StorageClassName = nil
				} else {
					c.Spec.StorageClassName = &class
				}
				return &c
			}
			for _, c := range celClaims(t) {
				isFiles := strings.HasSuffix(c.Name, "-files")
				for polName, pol := range map[string]*compiled{"agents": agents, "api-ns": apins} {
					mustAllow(t, polName+" live shape "+c.Name, pol.eval(t, "CREATE", e.apiUser(), c.DeepCopy(), nil))
					mustAllow(t, polName+" longhorn "+c.Name, pol.eval(t, "CREATE", e.apiUser(), with(c, "longhorn"), nil))
					mustAllow(t, polName+" nfs "+c.Name, pol.eval(t, "CREATE", e.apiUser(), with(c, "nfs"), nil))
					for _, class := range []string{"fast", ""} {
						v := pol.eval(t, "CREATE", e.apiUser(), with(c, class), nil)
						if isFiles {
							mustAllow(t, polName+" files keeps its own rule, class "+class, v)
						} else {
							mustRefuse(t, polName+" sessions outside the cap, class "+class, v)
						}
					}
				}
			}
		})
	}
}
