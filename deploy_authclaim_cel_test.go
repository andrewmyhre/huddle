// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package huddle

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/andrewmyhre/huddle/volumes"
)

// celAuthClaim is the claim IMM-2956's ProvisionClaudeAuth really creates for
// celSubscription, read back from the fake clientset: so the policy test pins
// the shape the code makes, and a later change to the name, labels, class,
// access mode or size reaches this test as a refusal rather than as a
// production create the policy turns away.
func celAuthClaim(t *testing.T) *corev1.PersistentVolumeClaim {
	t.Helper()
	client := fake.NewClientset()
	k, err := volumes.New(client, celAgentsNS, volumes.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := k.ProvisionClaudeAuth(context.Background(), celSubscription); err != nil {
		t.Fatal(err)
	}
	pvc, err := client.CoreV1().PersistentVolumeClaims(celAgentsNS).Get(context.Background(), volumes.ClaudeAuthVolumeName(celSubscription), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return pvc
}

// TestAgentsPolicyAuthClaims (IMM-2965): in dev and prod, the API may create
// and delete a subscription's auth claim, exactly the shape IMM-2956 makes,
// and no other shape of claude-auth claim.
func TestAgentsPolicyAuthClaims(t *testing.T) {
	for _, e := range []deployEnv{devEnv, prodEnv} {
		t.Run(e.name, func(t *testing.T) {
			claims := loadPolicies(t, e.dir+"/agents-policy.yaml")[e.policy+"agents-claims"]
			base := celAuthClaim(t)
			mustAllow(t, "create the auth claim", claims.eval(t, "CREATE", e.apiUser(), base, nil))
			bound := base.DeepCopy()
			bound.Spec.VolumeName = "pvc-123"
			bound.Status.Phase = corev1.ClaimBound
			mustAllow(t, "delete the bound auth claim", claims.eval(t, "DELETE", e.apiUser(), nil, bound))
			// The cap is inclusive, and a project claim is untouched by it.
			edge := base.DeepCopy()
			edge.Spec.Resources.Requests[corev1.ResourceStorage] = resource.MustParse("128Mi")
			mustAllow(t, "create at the 128Mi cap", claims.eval(t, "CREATE", e.apiUser(), edge, nil))
			mustAllow(t, "create a project claim", claims.eval(t, "CREATE", e.apiUser(), &celClaims(t)[0], nil))

			rwo := corev1.ReadWriteOnce
			for name, mut := range map[string]func(*corev1.PersistentVolumeClaim){
				"wrong name":        func(c *corev1.PersistentVolumeClaim) { c.Name = "claude-auth-x" },
				"name suffix":       func(c *corev1.PersistentVolumeClaim) { c.Name += "x" },
				"name prefix trick": func(c *corev1.PersistentVolumeClaim) { c.Name = "claude-auths-" + celSubscription },
				"label mismatch": func(c *corev1.PersistentVolumeClaim) {
					c.Labels[volumes.ClaudeSubscriptionLabel] = celOther
				},
				"label missing": func(c *corev1.PersistentVolumeClaim) { delete(c.Labels, volumes.ClaudeSubscriptionLabel) },
				"no labels":     func(c *corev1.PersistentVolumeClaim) { c.Labels = nil },
				"project label only": func(c *corev1.PersistentVolumeClaim) {
					c.Labels = map[string]string{volumes.ProjectLabel: celSubscription}
				},
				"ReadWriteOnce": func(c *corev1.PersistentVolumeClaim) { c.Spec.AccessModes = []corev1.PersistentVolumeAccessMode{rwo} },
				"two access modes": func(c *corev1.PersistentVolumeClaim) {
					c.Spec.AccessModes = append(c.Spec.AccessModes, corev1.ReadOnlyMany)
				},
				"no access modes": func(c *corev1.PersistentVolumeClaim) { c.Spec.AccessModes = nil },
				"oversized": func(c *corev1.PersistentVolumeClaim) {
					c.Spec.Resources.Requests[corev1.ResourceStorage] = resource.MustParse("1Gi")
				},
				"just over the cap": func(c *corev1.PersistentVolumeClaim) {
					c.Spec.Resources.Requests[corev1.ResourceStorage] = resource.MustParse("129Mi")
				},
				"zero request": func(c *corev1.PersistentVolumeClaim) {
					c.Spec.Resources.Requests[corev1.ResourceStorage] = resource.MustParse("0")
				},
				"negative request": func(c *corev1.PersistentVolumeClaim) {
					c.Spec.Resources.Requests[corev1.ResourceStorage] = resource.MustParse("-1Mi")
				},
				"no request": func(c *corev1.PersistentVolumeClaim) { c.Spec.Resources.Requests = nil },
				"the old local-path class": func(c *corev1.PersistentVolumeClaim) {
					old := "local-path"
					c.Spec.StorageClassName = &old
				},
				"different class": func(c *corev1.PersistentVolumeClaim) {
					other := "nfs"
					c.Spec.StorageClassName = &other
				},
				"retain class named like it": func(c *corev1.PersistentVolumeClaim) {
					other := "longhorn-retain"
					c.Spec.StorageClassName = &other
				},
				"no class":   func(c *corev1.PersistentVolumeClaim) { c.Spec.StorageClassName = nil },
				"volumeName": func(c *corev1.PersistentVolumeClaim) { c.Spec.VolumeName = "pvc-postgres" },
				"dataSource": func(c *corev1.PersistentVolumeClaim) {
					c.Spec.DataSource = &corev1.TypedLocalObjectReference{Kind: "PersistentVolumeClaim", Name: "postgres-data"}
				},
			} {
				t.Run(name, func(t *testing.T) {
					c := base.DeepCopy()
					mut(c)
					mustRefuse(t, name, claims.eval(t, "CREATE", e.apiUser(), c, nil))
				})
			}
			// A delete is checked on the stored claim's name and label alone.
			other := base.DeepCopy()
			other.Labels[volumes.ClaudeSubscriptionLabel] = celOther
			mustRefuse(t, "delete with a mismatched label", claims.eval(t, "DELETE", e.apiUser(), nil, other))
			other = base.DeepCopy()
			other.Name = "claude-auth-x"
			mustRefuse(t, "delete a misnamed claim", claims.eval(t, "DELETE", e.apiUser(), nil, other))
		})
	}
}

// TestAPIStorageClassRole pins charts/huddle-platform/templates/api-storageclass-rbac.yaml
// (IMM-2965): a ClusterRole granting exactly get and list on storageclasses (list: IMM-3146), bound to
// the API's ServiceAccount and nothing else.
func TestAPIStorageClassRole(t *testing.T) { forEachEnv(t, checkAPIStorageClassRole) }

func checkAPIStorageClassRole(t *testing.T, e deployEnv) {
	data, err := chartManifest(e.dir + "/api-storageclass-rbac.yaml")
	if err != nil {
		t.Fatal(err)
	}
	type ref struct {
		APIGroup  string `yaml:"apiGroup"`
		Kind      string `yaml:"kind"`
		Name      string `yaml:"name"`
		Namespace string `yaml:"namespace"`
	}
	name := e.policy + "storageclass-read"
	var (
		kinds    []string
		grants   = map[string][]string{}
		roleRef  ref
		subjects []ref
	)
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	for {
		var doc struct {
			Kind     string     `yaml:"kind"`
			Metadata ref        `yaml:"metadata"`
			Rules    []rbacRule `yaml:"rules"`
			RoleRef  ref        `yaml:"roleRef"`
			Subjects []ref      `yaml:"subjects"`
		}
		if err := dec.Decode(&doc); err != nil {
			break
		}
		kinds = append(kinds, doc.Kind)
		if doc.Metadata.Name != name || doc.Metadata.Namespace != "" {
			t.Errorf("%s is %q in %q, want cluster-scoped %s", doc.Kind, doc.Metadata.Name, doc.Metadata.Namespace, name)
		}
		for _, r := range doc.Rules {
			if len(r.ResourceNames) != 0 {
				t.Errorf("rule %+v names resources", r)
			}
			for _, g := range r.APIGroups {
				for _, res := range r.Resources {
					grants[g+"/"+res] = append(grants[g+"/"+res], r.Verbs...)
				}
			}
		}
		if doc.Kind == "ClusterRoleBinding" {
			roleRef, subjects = doc.RoleRef, doc.Subjects
		}
	}
	if want := []string{"ClusterRole", "ClusterRoleBinding"}; !reflect.DeepEqual(kinds, want) {
		t.Fatalf("api-storageclass-rbac.yaml kinds = %v, want %v", kinds, want)
	}
	if want := map[string][]string{"storage.k8s.io/storageclasses": {"get", "list"}}; !reflect.DeepEqual(grants, want) {
		t.Errorf("storage class ClusterRole grants %v, want exactly %v", grants, want)
	}
	if want := (ref{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: name}); roleRef != want {
		t.Errorf("ClusterRoleBinding roleRef = %+v, want %+v", roleRef, want)
	}
	if want := []ref{{Kind: "ServiceAccount", Name: "huddle-go-api", Namespace: e.ns}}; !reflect.DeepEqual(subjects, want) {
		t.Errorf("ClusterRoleBinding subjects = %+v, want %+v", subjects, want)
	}
}

// TestAPIPersistentVolumeRole pins charts/huddle-platform/templates/api-pv-rbac.yaml
// (IMM-3153): a ClusterRole granting exactly get on persistentvolumes, bound to
// the API's ServiceAccount and nothing else.
func TestAPIPersistentVolumeRole(t *testing.T) { forEachEnv(t, checkAPIPersistentVolumeRole) }

func checkAPIPersistentVolumeRole(t *testing.T, e deployEnv) {
	data, err := chartManifest(e.dir + "/api-pv-rbac.yaml")
	if err != nil {
		t.Fatal(err)
	}
	type ref struct {
		APIGroup  string `yaml:"apiGroup"`
		Kind      string `yaml:"kind"`
		Name      string `yaml:"name"`
		Namespace string `yaml:"namespace"`
	}
	name := e.policy + "pv-read"
	var (
		kinds    []string
		grants   = map[string][]string{}
		roleRef  ref
		subjects []ref
	)
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	for {
		var doc struct {
			Kind     string     `yaml:"kind"`
			Metadata ref        `yaml:"metadata"`
			Rules    []rbacRule `yaml:"rules"`
			RoleRef  ref        `yaml:"roleRef"`
			Subjects []ref      `yaml:"subjects"`
		}
		if err := dec.Decode(&doc); err != nil {
			break
		}
		kinds = append(kinds, doc.Kind)
		if doc.Metadata.Name != name || doc.Metadata.Namespace != "" {
			t.Errorf("%s is %q in %q, want cluster-scoped %s", doc.Kind, doc.Metadata.Name, doc.Metadata.Namespace, name)
		}
		for _, r := range doc.Rules {
			if len(r.ResourceNames) != 0 {
				t.Errorf("rule %+v names resources", r)
			}
			for _, g := range r.APIGroups {
				for _, res := range r.Resources {
					grants[g+"/"+res] = append(grants[g+"/"+res], r.Verbs...)
				}
			}
		}
		if doc.Kind == "ClusterRoleBinding" {
			roleRef, subjects = doc.RoleRef, doc.Subjects
		}
	}
	if want := []string{"ClusterRole", "ClusterRoleBinding"}; !reflect.DeepEqual(kinds, want) {
		t.Fatalf("api-pv-rbac.yaml kinds = %v, want %v", kinds, want)
	}
	if want := map[string][]string{"/persistentvolumes": {"get"}}; !reflect.DeepEqual(grants, want) {
		t.Errorf("persistent volume ClusterRole grants %v, want exactly %v", grants, want)
	}
	if want := (ref{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: name}); roleRef != want {
		t.Errorf("ClusterRoleBinding roleRef = %+v, want %+v", roleRef, want)
	}
	if want := []ref{{Kind: "ServiceAccount", Name: "huddle-go-api", Namespace: e.ns}}; !reflect.DeepEqual(subjects, want) {
		t.Errorf("ClusterRoleBinding subjects = %+v, want %+v", subjects, want)
	}
}
