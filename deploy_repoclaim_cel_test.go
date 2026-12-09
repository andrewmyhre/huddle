package huddle

import (
	"context"
	"testing"

	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/settings"
	"github.com/andrewmyhre/huddle/volumes"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

// celSession is a session's uuid for the repository workspace tests.
const celSession = "7d1f5c0e-3a42-4b8e-9d6a-0c2b4e8f1a39"

// celRepoClaim is the claim volumes.Kube really makes for a session's
// repository workspace (IMM-3041), read back from a fake cluster so the test
// judges the production object, not a copy of it.
func celRepoClaim(t *testing.T, size string) *corev1.PersistentVolumeClaim {
	t.Helper()
	c := fake.NewSimpleClientset()
	k, err := volumes.New(c, celAgentsNS, volumes.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k.ProvisionSessionRepos(context.Background(), celProject, celSession, volumes.SessionRepos{Size: size, Class: "longhorn"}); err != nil {
		t.Fatal(err)
	}
	pvc, err := c.CoreV1().PersistentVolumeClaims(celAgentsNS).Get(context.Background(), volumes.SessionReposClaim(celSession), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return pvc
}

// TestRepoWorkspaceClaimAdmission (IMM-3041): in dev and prod, the agents
// claims policy admits the repository workspace claim as volumes.Kube makes it
// and refuses every near miss.
func TestRepoWorkspaceClaimAdmission(t *testing.T) {
	for _, e := range []deployEnv{devEnv, prodEnv} {
		t.Run(e.name, func(t *testing.T) {
			pol := loadPolicies(t, e.dir+"/agents-policy.yaml")[e.policy+"agents-claims"]
			base := celRepoClaim(t, "10Gi")
			mustAllow(t, "create", pol.eval(t, "CREATE", e.apiUser(), base, nil))
			nfs := base.DeepCopy()
			nfsClass := "nfs"
			nfs.Spec.StorageClassName = &nfsClass
			mustAllow(t, "create on nfs, the other admitted class", pol.eval(t, "CREATE", e.apiUser(), nfs, nil))
			mustAllow(t, "create at the cap", pol.eval(t, "CREATE", e.apiUser(), celRepoClaim(t, "1Ti"), nil))
			bound := base.DeepCopy()
			bound.Spec.VolumeName = "pvc-1"
			mustAllow(t, "delete a bound claim", pol.eval(t, "DELETE", e.apiUser(), nil, bound))

			for name, mut := range map[string]func(*corev1.PersistentVolumeClaim){
				"another session's label":  func(c *corev1.PersistentVolumeClaim) { c.Labels["huddle-go/session"] = celOther },
				"no session label":         func(c *corev1.PersistentVolumeClaim) { delete(c.Labels, "huddle-go/session") },
				"no project label":         func(c *corev1.PersistentVolumeClaim) { delete(c.Labels, "huddle-go/project") },
				"project label not a uuid": func(c *corev1.PersistentVolumeClaim) { c.Labels["huddle-go/project"] = "x" },
				"wrong volume kind":        func(c *corev1.PersistentVolumeClaim) { c.Labels["huddle-go/volume-kind"] = "extra" },
				"no volume kind":           func(c *corev1.PersistentVolumeClaim) { delete(c.Labels, "huddle-go/volume-kind") },
				"another session's name":   func(c *corev1.PersistentVolumeClaim) { c.Name = "session-" + celOther + "-repos" },
				"other suffix":             func(c *corev1.PersistentVolumeClaim) { c.Name = "session-" + celSession + "-repo" },
				"non-hex uuid":             func(c *corev1.PersistentVolumeClaim) { c.Name = "session-zzzzzzzz-6c8f-4a52-9a43-3f1d2e7c9b10-repos" },
				"ReadWriteMany": func(c *corev1.PersistentVolumeClaim) {
					c.Spec.AccessModes = []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany}
				},
				"over the cap": func(c *corev1.PersistentVolumeClaim) {
					c.Spec.Resources.Requests[corev1.ResourceStorage] = resource.MustParse("2Ti")
				},
				"class outside the cap": func(c *corev1.PersistentVolumeClaim) {
					other := "fast"
					c.Spec.StorageClassName = &other
				},
				"no class (the cluster default)": func(c *corev1.PersistentVolumeClaim) { c.Spec.StorageClassName = nil },
				"names a volume":                 func(c *corev1.PersistentVolumeClaim) { c.Spec.VolumeName = "pvc-postgres" },
				"selects volumes": func(c *corev1.PersistentVolumeClaim) {
					c.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{"a": "b"}}
				},
				"clones a data source": func(c *corev1.PersistentVolumeClaim) {
					c.Spec.DataSource = &corev1.TypedLocalObjectReference{Kind: "PersistentVolumeClaim", Name: "postgres-data"}
				},
			} {
				t.Run(name, func(t *testing.T) {
					c := base.DeepCopy()
					mut(c)
					mustRefuse(t, name, pol.eval(t, "CREATE", e.apiUser(), c, nil))
				})
			}
			other := base.DeepCopy()
			other.Labels["huddle-go/session"] = celOther
			mustRefuse(t, "delete with another session's label", pol.eval(t, "DELETE", e.apiUser(), nil, other))
		})
	}
}

// TestPodMountsOnlyItsOwnRepoWorkspace (IMM-3041): a harness pod of a session
// may mount session-<its own session uuid>-repos and no other session's.
func TestPodMountsOnlyItsOwnRepoWorkspace(t *testing.T) {
	for _, e := range []deployEnv{devEnv, prodEnv} {
		t.Run(e.name, func(t *testing.T) {
			pods := loadPolicies(t, e.dir+"/agents-policy.yaml")[e.policy+"harness-pods"]
			d := celDriverFor(t, e)
			spec := runtime.Spec{ProjectID: celProject, SessionID: celSession, Image: settings.DefaultKubeImageRepo + ":abc123",
				Env: map[string]string{"K": "v"}, RepoWorkspace: &runtime.RepoWorkspace{}}
			pod := d.Pod(celLaunch, spec, runtime.DialInfo{Addr: "hub:8080", Token: "t"})
			var claimVol *corev1.PersistentVolumeClaimVolumeSource
			for _, v := range pod.Spec.Volumes {
				if v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == volumes.SessionReposClaim(celSession) {
					claimVol = v.PersistentVolumeClaim
				}
			}
			if claimVol == nil {
				t.Fatal("the pod does not mount the session's repository workspace")
			}
			mustAllow(t, "own workspace", pods.eval(t, "CREATE", e.apiUser(), pod, nil))
			mustAllow(t, "own workspace, server-defaulted", pods.eval(t, "CREATE", e.apiUser(), defaulted(pod), nil))

			for name, mut := range map[string]func(*corev1.Pod){
				"another session's workspace": func(p *corev1.Pod) { claimVol.ClaimName = volumes.SessionReposClaim(celOther) },
				"pod with no session label":   func(p *corev1.Pod) { delete(p.Labels, "huddle-go/session") },
				"session label not a uuid":    func(p *corev1.Pod) { p.Labels["huddle-go/session"] = "x" },
				"workspace of a prefix":       func(p *corev1.Pod) { claimVol.ClaimName = "session-" + celSession },
			} {
				t.Run(name, func(t *testing.T) {
					p := pod.DeepCopy()
					// claimVol points into pod; rebind to the copy's volume.
					for i := range p.Spec.Volumes {
						if pv := p.Spec.Volumes[i].PersistentVolumeClaim; pv != nil && pv.ClaimName == volumes.SessionReposClaim(celSession) {
							claimVol = pv
						}
					}
					mut(p)
					mustRefuse(t, name, pods.eval(t, "CREATE", e.apiUser(), p, nil))
				})
			}
		})
	}
}
