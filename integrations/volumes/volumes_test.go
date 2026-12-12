package volumes

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/andrewmyhre/huddle/integrations"
	kv "github.com/andrewmyhre/huddle/volumes"
)

const (
	testProject = "11111111-1111-4111-8111-111111111111"
	testOrg     = "22222222-2222-4222-8222-222222222222"
	otherProj   = "33333333-3333-4333-8333-333333333333"
)

type rig struct {
	k      *Integration
	client *fake.Clientset
}

// newRig is the kind over the real Kubernetes provisioner on a fake client.
// The cluster has classes longhorn (the default), nfs and ebs; the operator's
// install allow-list names longhorn and nfs and the global config longhorn
// (largest 20Gi, RWX) and nfs (largest 100Gi, RWO), cap 50Gi.
func newRig(t *testing.T, global map[string]any) *rig {
	t.Helper()
	c := fake.NewSimpleClientset()
	for name, def := range map[string]bool{"longhorn": true, "nfs": false, "ebs": false} {
		sc := &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: name}, Provisioner: "x"}
		if def {
			sc.Annotations = map[string]string{"storageclass.kubernetes.io/is-default-class": "true"}
		}
		if _, err := c.StorageV1().StorageClasses().Create(context.Background(), sc, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	k, err := kv.New(c, "agents", kv.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if global == nil {
		global = map[string]any{
			"enabled": true,
			"classes": []any{
				map[string]any{"name": "longhorn", "largest": "20Gi"},
				map[string]any{"name": "nfs", "access_mode": "ReadWriteOnce", "largest": "100Gi"},
			},
			"org_cap": "50Gi",
		}
	}
	return &rig{k: New(k, func() (integrations.Config, bool) { return integrations.Config{Public: global}, true }, nil), client: c}
}

func volList(vs ...map[string]any) []any {
	out := make([]any, 0, len(vs))
	for _, v := range vs {
		out = append(out, v)
	}
	return out
}

func v(name, size, class string) map[string]any {
	return map[string]any{"name": name, "size": size, "class": class}
}

// save runs the guard for a project whose stored config is old and whose
// request is want, against other projects' stored configs.
func (r *rig) save(old map[string]any, want []any, others ...integrations.StoredProjectConfig) (map[string]any, error) {
	return r.k.GuardProjectConfig(context.Background(), integrations.ProjectConfigSave{
		OrganizationID: testOrg, ProjectID: testProject, Old: old,
		New: map[string]any{"volumes": want}, Others: others,
	})
}

func refusal(t *testing.T, err error, contains string) {
	t.Helper()
	var ref integrations.Refusal
	if !errors.As(err, &ref) || !strings.Contains(string(ref), contains) {
		t.Fatalf("error = %v, want a refusal containing %q", err, contains)
	}
}

func (r *rig) claimExists(t *testing.T, name string) bool {
	t.Helper()
	_, err := r.client.CoreV1().PersistentVolumeClaims("agents").Get(context.Background(), kv.ExtraClaim(testProject, name), metav1.GetOptions{})
	return err == nil
}

func names(t *testing.T, cfg map[string]any, key string) []string {
	t.Helper()
	list, err := volsOf(cfg, key)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, x := range list {
		out = append(out, x.Name)
	}
	return out
}

func TestSizeOverTheClassLargestIsRefused(t *testing.T) {
	r := newRig(t, nil)
	_, err := r.save(nil, volList(v("data", "21Gi", "longhorn")))
	refusal(t, err, "over the largest 20Gi")
	if r.claimExists(t, "data") {
		t.Error("a refused save created a claim")
	}
	// Exactly the largest is allowed.
	if _, err := r.save(nil, volList(v("data", "20Gi", "longhorn"))); err != nil {
		t.Errorf("a volume of exactly the largest: %v", err)
	}
	// The limit is per class: 21Gi is fine on nfs.
	if _, err := r.save(nil, volList(v("big", "21Gi", "nfs"))); err != nil {
		t.Errorf("21Gi on nfs: %v", err)
	}
}

func TestOrgCapOffByOne(t *testing.T) {
	r := newRig(t, nil)
	// 20Gi + 20Gi + 10Gi = 50Gi = the cap: allowed.
	if _, err := r.save(nil, volList(v("a", "20Gi", "longhorn"), v("b", "20Gi", "longhorn"), v("c", "10Gi", "nfs"))); err != nil {
		t.Errorf("a total equal to the cap: %v", err)
	}
	// One Gi more: refused (a fresh rig, so nothing above is in the way).
	r = newRig(t, nil)
	_, err := r.save(nil, volList(v("a", "20Gi", "longhorn"), v("b", "20Gi", "longhorn"), v("c", "11Gi", "nfs")))
	refusal(t, err, "over its cap of 50Gi")
	if r.claimExists(t, "a") {
		t.Error("a refused save created a claim")
	}
}

func TestOrgCapCountsEveryOtherProjectAndEveryClass(t *testing.T) {
	r := newRig(t, nil)
	other := integrations.StoredProjectConfig{ProjectID: otherProj, Public: map[string]any{
		"volumes":  volList(v("x", "20Gi", "longhorn")),
		"retained": volList(v("y", "20Gi", "nfs")),
	}}
	// 40Gi elsewhere (one of it removed but kept, on another class): 10Gi fits, 11Gi does not.
	if _, err := r.save(nil, volList(v("a", "10Gi", "longhorn")), other); err != nil {
		t.Errorf("fits exactly: %v", err)
	}
	_, err := r.save(nil, volList(v("a", "11Gi", "longhorn")), other)
	refusal(t, err, "over its cap")
}

func TestRemovedVolumesAreKeptAndStillCounted(t *testing.T) {
	r := newRig(t, nil)
	first, err := r.save(nil, volList(v("a", "20Gi", "longhorn"), v("b", "20Gi", "longhorn")))
	if err != nil {
		t.Fatal(err)
	}
	// Remove b: it moves to retained.
	second, err := r.save(first, volList(v("a", "20Gi", "longhorn")))
	if err != nil {
		t.Fatal(err)
	}
	if got := names(t, second, "volumes"); len(got) != 1 || got[0] != "a" {
		t.Errorf("volumes = %v", got)
	}
	if got := names(t, second, "retained"); len(got) != 1 || got[0] != "b" {
		t.Errorf("retained = %v", got)
	}
	if !r.claimExists(t, "b") {
		t.Error("removing a volume deleted its claim")
	}
	// b's 20Gi still counts: a new 11Gi volume would make 51Gi.
	_, err = r.save(second, volList(v("a", "20Gi", "longhorn"), v("c", "11Gi", "nfs")))
	refusal(t, err, "over its cap")
	if _, err := r.save(second, volList(v("a", "20Gi", "longhorn"), v("c", "10Gi", "nfs"))); err != nil {
		t.Errorf("10Gi beside a kept 20Gi: %v", err)
	}
}

func TestReattachSameClaimIfSizeAndClassMatch(t *testing.T) {
	r := newRig(t, nil)
	first, _ := r.save(nil, volList(v("a", "5Gi", "longhorn")))
	removed, _ := r.save(first, volList())
	if got := names(t, removed, "retained"); len(got) != 1 {
		t.Fatalf("retained = %v", got)
	}
	before, _ := r.client.CoreV1().PersistentVolumeClaims("agents").Get(context.Background(), kv.ExtraClaim(testProject, "a"), metav1.GetOptions{})

	// A different size or class is refused, and the kept record stays.
	_, err := r.save(removed, volList(v("a", "6Gi", "longhorn")))
	refusal(t, err, "same size and class")
	_, err = r.save(removed, volList(v("a", "5Gi", "nfs")))
	refusal(t, err, "same size and class")

	// The same size and class (spelled differently, and via the default
	// class, which is longhorn) reattaches the same claim.
	back, err := r.save(removed, volList(v("a", "5120Mi", "default")))
	if err != nil {
		t.Fatalf("reattach: %v", err)
	}
	if got := names(t, back, "volumes"); len(got) != 1 || got[0] != "a" {
		t.Errorf("volumes = %v", got)
	}
	if got := names(t, back, "retained"); len(got) != 0 {
		t.Errorf("retained = %v, want none", got)
	}
	after, err := r.client.CoreV1().PersistentVolumeClaims("agents").Get(context.Background(), kv.ExtraClaim(testProject, "a"), metav1.GetOptions{})
	if err != nil || after.UID != before.UID || after.CreationTimestamp != before.CreationTimestamp {
		t.Errorf("claim after reattach = %v %v, want the same claim", after, err)
	}
}

func TestClassNotOfferedIsRefused(t *testing.T) {
	r := newRig(t, nil)
	// ebs is in the cluster and the install allow-list but not the global config.
	_, err := r.save(nil, volList(v("a", "1Gi", "ebs")))
	refusal(t, err, `storage class "ebs" is not offered`)
	// Not in the cluster at all.
	_, err = r.save(nil, volList(v("a", "1Gi", "nope")))
	refusal(t, err, "is not offered")
	if r.claimExists(t, "a") {
		t.Error("a refused save created a claim")
	}
}

func TestDefaultIsResolvedToAConcreteClass(t *testing.T) {
	r := newRig(t, nil)
	for _, spelled := range []string{"default", ""} {
		got, err := r.save(nil, volList(v("a", "1Gi", spelled)))
		if err != nil {
			t.Fatalf("class %q: %v", spelled, err)
		}
		list, _ := volsOf(got, "volumes")
		if len(list) != 1 || list[0].Class != "longhorn" {
			t.Errorf("class %q stored as %+v, want longhorn", spelled, list)
		}
	}
	pvc, err := r.client.CoreV1().PersistentVolumeClaims("agents").Get(context.Background(), kv.ExtraClaim(testProject, "a"), metav1.GetOptions{})
	if err != nil || pvc.Spec.StorageClassName == nil || *pvc.Spec.StorageClassName != "longhorn" {
		t.Errorf("the claim's class = %v %v, want longhorn, never empty", pvc, err)
	}
	if len(pvc.Spec.AccessModes) != 1 || pvc.Spec.AccessModes[0] != corev1.ReadWriteMany {
		t.Errorf("access modes = %v, want the default ReadWriteMany", pvc.Spec.AccessModes)
	}
	// The class's own access mode is used.
	if _, err := r.save(nil, volList(v("n", "1Gi", "nfs"))); err != nil {
		t.Fatal(err)
	}
	n, _ := r.client.CoreV1().PersistentVolumeClaims("agents").Get(context.Background(), kv.ExtraClaim(testProject, "n"), metav1.GetOptions{})
	if len(n.Spec.AccessModes) != 1 || n.Spec.AccessModes[0] != corev1.ReadWriteOnce {
		t.Errorf("nfs access modes = %v, want ReadWriteOnce", n.Spec.AccessModes)
	}
}

func TestDefaultNotOfferedIsRefused(t *testing.T) {
	r := newRig(t, map[string]any{
		"enabled": true, "org_cap": "50Gi",
		"classes": []any{map[string]any{"name": "nfs", "largest": "10Gi"}}, // the cluster default is longhorn
	})
	_, err := r.save(nil, volList(v("a", "1Gi", "default")))
	refusal(t, err, "default storage class is not one of the allowed ones")
}

func TestResizeAndClassChangeAreRefused(t *testing.T) {
	r := newRig(t, nil)
	first, err := r.save(nil, volList(v("a", "5Gi", "longhorn")))
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.save(first, volList(v("a", "6Gi", "longhorn")))
	refusal(t, err, `volume "a"`)
	refusal(t, err, "cannot be resized")
	_, err = r.save(first, volList(v("a", "5Gi", "nfs")))
	refusal(t, err, "cannot be resized or moved")
	// Unchanged, and spelled differently, is fine.
	if _, err := r.save(first, volList(v("a", "5120Mi", "longhorn"))); err != nil {
		t.Errorf("the same size spelled differently: %v", err)
	}
}

func TestNamesAreUniquePerProject(t *testing.T) {
	r := newRig(t, nil)
	err := r.k.Validate(context.Background(), integrations.LevelProject, integrations.Config{Public: map[string]any{
		"volumes": volList(v("a", "1Gi", "longhorn"), v("a", "2Gi", "longhorn")),
	}})
	if err == nil || !strings.Contains(err.Error(), "listed twice") {
		t.Errorf("duplicate names = %v", err)
	}
	for _, bad := range []string{"", "Data", "has_underscore", "fifteen-chars-xx", "-a"} {
		err := r.k.Validate(context.Background(), integrations.LevelProject, integrations.Config{Public: map[string]any{
			"volumes": volList(v(bad, "1Gi", "longhorn")),
		}})
		if err == nil {
			t.Errorf("name %q was accepted", bad)
		}
	}
}

func TestMountsListOnlyActiveVolumes(t *testing.T) {
	r := newRig(t, nil)
	stored := map[string]any{
		"volumes":  volList(v("a", "1Gi", "longhorn"), v("c", "1Gi", "nfs")),
		"retained": volList(v("b", "1Gi", "longhorn")),
	}
	r.k.reader = fakeReader{cfg: stored}
	got, err := r.k.SessionMounts(context.Background(), nil, integrations.Call{OrganizationID: testOrg, ProjectID: testProject})
	if err != nil {
		t.Fatal(err)
	}
	want := []integrations.Mount{
		{Name: "a", ClaimName: kv.ExtraClaim(testProject, "a"), Path: "/mnt/a"},
		{Name: "c", ClaimName: kv.ExtraClaim(testProject, "c"), Path: "/mnt/c"},
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("mounts = %+v, want %+v", got, want)
	}
	// Nothing saved: no mounts.
	r.k.reader = fakeReader{}
	if got, err := r.k.SessionMounts(context.Background(), nil, integrations.Call{ProjectID: testProject}); err != nil || len(got) != 0 {
		t.Errorf("no config: %v %v", got, err)
	}
}

type fakeReader struct {
	cfg map[string]any
	// gone: the project's row no longer exists.
	gone bool
}

func (f fakeReader) ProjectExists(context.Context, string) (bool, error) { return !f.gone, nil }

func (f fakeReader) ProjectConfig(context.Context, string, string) (map[string]any, error) {
	return f.cfg, nil
}

func TestDisabledGlobalRefusesAndMountsNothing(t *testing.T) {
	r := newRig(t, map[string]any{"enabled": false, "org_cap": "50Gi", "classes": []any{map[string]any{"name": "longhorn", "largest": "20Gi"}}})
	_, err := r.save(nil, volList(v("a", "1Gi", "longhorn")))
	refusal(t, err, "not turned on")
	r.k.reader = fakeReader{cfg: map[string]any{"volumes": volList(v("a", "1Gi", "longhorn"))}}
	if got, err := r.k.SessionMounts(context.Background(), nil, integrations.Call{ProjectID: testProject}); err != nil || len(got) != 0 {
		t.Errorf("mounts while off = %v %v", got, err)
	}
	// No global config at all behaves the same.
	r.k.global = func() (integrations.Config, bool) { return integrations.Config{}, false }
	_, err = r.save(nil, volList(v("a", "1Gi", "longhorn")))
	refusal(t, err, "not turned on")
}

func TestProvisioningFailureStoresNothing(t *testing.T) {
	r := newRig(t, nil)
	// A claim of another size already exists: the provisioner refuses it.
	if err := r.k.prov.ProvisionExtra(context.Background(), testProject, []kv.ExtraVolume{{Name: "a", Size: "9Gi", Class: "longhorn"}}); err != nil {
		t.Fatal(err)
	}
	_, err := r.save(nil, volList(v("a", "1Gi", "longhorn")))
	refusal(t, err, "cannot be resized")
	// A cluster failure is not a refusal: the core answers it as a 502.
	r.client.PrependReactor("create", "persistentvolumeclaims", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("the cluster is down")
	})
	_, err = r.save(nil, volList(v("z", "1Gi", "longhorn")))
	var ref integrations.Refusal
	if err == nil || errors.As(err, &ref) {
		t.Errorf("a cluster failure = %v, want a plain error (502), not a refusal", err)
	}
}

func TestRemoveGuardKeepsConfigWithVolumes(t *testing.T) {
	r := newRig(t, nil)
	save := func(old map[string]any) error {
		return r.k.GuardProjectConfigRemove(context.Background(), integrations.ProjectConfigSave{Old: old})
	}
	refusal(t, save(map[string]any{"volumes": volList(v("a", "1Gi", "longhorn"))}), "cannot be removed")
	refusal(t, save(map[string]any{"volumes": volList(), "retained": volList(v("a", "1Gi", "longhorn"))}), "cannot be removed")
	if err := save(map[string]any{"volumes": volList()}); err != nil {
		t.Errorf("an empty config is removable: %v", err)
	}
}

func TestSchemasCompile(t *testing.T) {
	r := newRig(t, nil)
	reg := integrations.NewRegistry()
	if err := reg.Register(r.k); err != nil {
		t.Fatal(err)
	}
	if got := r.k.Levels(); len(got) != 2 || got[0] != integrations.LevelGlobal || got[1] != integrations.LevelProject {
		t.Errorf("levels = %v", got)
	}
	sc, _ := reg.Schema(Kind, integrations.LevelProject)
	if !sc.IsServerSet("retained") {
		t.Error("retained must be server-set so a request cannot write it")
	}
}

func TestFractionalAndTinySizesAreRefused(t *testing.T) {
	r := newRig(t, nil)
	for _, size := range []string{"1n", "1u", "1500m", "1073741825500m", "1", "512Mi", "1023Mi"} {
		_, err := r.save(nil, volList(v("a", size, "longhorn")))
		if err == nil {
			t.Errorf("size %q was accepted", size)
		}
		var ref integrations.Refusal
		if !errors.As(err, &ref) {
			t.Errorf("size %q: %v, want a refusal", size, err)
		}
		if r.claimExists(t, "a") {
			t.Errorf("size %q created a claim", size)
		}
	}
	// A fractional size is also refused by the kind's own validation.
	err := r.k.Validate(context.Background(), integrations.LevelProject, integrations.Config{Public: map[string]any{"volumes": volList(v("a", "1n", "longhorn"))}})
	if err == nil || !strings.Contains(err.Error(), "whole number of bytes") {
		t.Errorf("Validate 1n = %v", err)
	}
	// The smallest is allowed exactly, and is per class.
	if _, err := r.save(nil, volList(v("a", "1Gi", "longhorn"))); err != nil {
		t.Errorf("exactly the default smallest: %v", err)
	}
	g := map[string]any{"enabled": true, "org_cap": "50Gi", "classes": []any{map[string]any{"name": "longhorn", "smallest": "2Gi", "largest": "20Gi"}}}
	r2 := newRig(t, g)
	if _, err := r2.save(nil, volList(v("a", "1Gi", "longhorn"))); err == nil {
		t.Error("1Gi under a 2Gi smallest was accepted")
	}
	if _, err := r2.save(nil, volList(v("a", "2Gi", "longhorn"))); err != nil {
		t.Errorf("exactly 2Gi: %v", err)
	}
}

func TestPerProjectVolumeCountLimit(t *testing.T) {
	g := map[string]any{"enabled": true, "org_cap": "500Gi", "max_volumes": 3,
		"classes": []any{map[string]any{"name": "longhorn", "largest": "20Gi"}}}
	r := newRig(t, g)
	three := volList(v("a", "1Gi", "longhorn"), v("b", "1Gi", "longhorn"), v("c", "1Gi", "longhorn"))
	first, err := r.save(nil, three)
	if err != nil {
		t.Fatalf("exactly the limit: %v", err)
	}
	_, err = r.save(first, append(three, v("d", "1Gi", "longhorn")))
	refusal(t, err, "may hold 3 volumes")
	// Kept volumes count: remove c (kept), then a new d makes 3 active + 1 kept.
	kept, err := r.save(first, volList(v("a", "1Gi", "longhorn"), v("b", "1Gi", "longhorn")))
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.save(kept, volList(v("a", "1Gi", "longhorn"), v("b", "1Gi", "longhorn"), v("d", "1Gi", "longhorn")))
	refusal(t, err, "may hold 3 volumes")
	// Reattaching the kept one is 3 in all.
	if _, err := r.save(kept, three); err != nil {
		t.Errorf("reattach within the limit: %v", err)
	}
}

func TestDefaultMeansTheStoredClassOnExistingVolumes(t *testing.T) {
	r := newRig(t, nil)
	first, err := r.save(nil, volList(v("n", "1Gi", "nfs"))) // the cluster default is longhorn
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.save(first, volList(v("n", "1Gi", "default"))); err != nil {
		t.Errorf("an unchanged nfs volume asking for default: %v", err)
	}
	removed, _ := r.save(first, volList())
	if _, err := r.save(removed, volList(v("n", "1Gi", ""))); err != nil {
		t.Errorf("reattaching an nfs volume with no class: %v", err)
	}
}

func TestClaimMismatchTextHasNoInternals(t *testing.T) {
	r := newRig(t, nil)
	if err := r.k.prov.ProvisionExtra(context.Background(), testProject, []kv.ExtraVolume{{Name: "a", Size: "9Gi", Class: "longhorn"}}); err != nil {
		t.Fatal(err)
	}
	_, err := r.save(nil, volList(v("a", "1Gi", "longhorn")))
	refusal(t, err, "already exists with a different size")
	if strings.Contains(err.Error(), "project-") || strings.Contains(err.Error(), testProject) {
		t.Errorf("refusal leaks claim internals: %v", err)
	}
}

func TestOrganizationRemoveGuard(t *testing.T) {
	r := newRig(t, nil)
	rm := func(cfgs ...map[string]any) error {
		in := integrations.OrganizationRemove{OrganizationID: testOrg}
		for _, c := range cfgs {
			in.Projects = append(in.Projects, integrations.StoredProjectConfig{ProjectID: otherProj, Public: c})
		}
		return r.k.GuardOrganizationRemove(context.Background(), in)
	}
	refusal(t, rm(map[string]any{"volumes": volList(v("a", "1Gi", "longhorn"))}), "cannot be removed")
	refusal(t, rm(map[string]any{"volumes": volList()}, map[string]any{"retained": volList(v("a", "1Gi", "longhorn"))}), "cannot be removed")
	if err := rm(map[string]any{"volumes": volList()}); err != nil {
		t.Errorf("only empty configs: %v", err)
	}
	if err := rm(); err != nil {
		t.Errorf("no configs: %v", err)
	}
}

type deadlineProv struct {
	kv.ExtraProvisioner
	deadlines []bool
}

func (d *deadlineProv) ProvisionExtra(ctx context.Context, p string, vs []kv.ExtraVolume) error {
	_, ok := ctx.Deadline()
	d.deadlines = append(d.deadlines, ok)
	return d.ExtraProvisioner.ProvisionExtra(ctx, p, vs)
}

func (d *deadlineProv) ClusterStorageClasses(ctx context.Context) ([]kv.StorageClass, error) {
	_, ok := ctx.Deadline()
	d.deadlines = append(d.deadlines, ok)
	return d.ExtraProvisioner.ClusterStorageClasses(ctx)
}

func TestClusterCallsHaveADeadline(t *testing.T) {
	r := newRig(t, nil)
	d := &deadlineProv{ExtraProvisioner: r.k.prov}
	r.k.prov = d
	if _, err := r.save(nil, volList(v("a", "1Gi", "longhorn"))); err != nil {
		t.Fatal(err)
	}
	if len(d.deadlines) < 2 {
		t.Fatalf("cluster calls seen = %d, want the class list and the provision", len(d.deadlines))
	}
	for i, ok := range d.deadlines {
		if !ok {
			t.Errorf("cluster call %d ran with no deadline", i)
		}
	}
}

// IMM-3030: a mount must never point at a claim that is not there.
func TestMountsEnsureTheClaimsExist(t *testing.T) {
	r := newRig(t, nil)
	r.k.reader = fakeReader{cfg: map[string]any{"volumes": volList(v("a", "1Gi", "longhorn"))}}
	ctx := context.Background()
	// The claim was never made (a save's commit failed after it, or it was
	// deleted by hand): launching makes it.
	if _, err := r.k.SessionMounts(ctx, nil, integrations.Call{ProjectID: testProject}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.client.CoreV1().PersistentVolumeClaims("agents").Get(ctx, kv.ExtraClaim(testProject, "a"), metav1.GetOptions{}); err != nil {
		t.Errorf("the claim was not ensured: %v", err)
	}
	// Asked again it is idempotent.
	if _, err := r.k.SessionMounts(ctx, nil, integrations.Call{ProjectID: testProject}); err != nil {
		t.Errorf("second call: %v", err)
	}
	// A claim of another size is not resized and not refused either: it is
	// mounted as it is, with a warning, so one edited setting cannot stop the
	// project's launches.
	var warned []string
	r.k.OnWarning(func(m string) { warned = append(warned, m) })
	r.k.reader = fakeReader{cfg: map[string]any{"volumes": volList(v("a", "2Gi", "longhorn"))}}
	got, err := r.k.SessionMounts(ctx, nil, integrations.Call{ProjectID: testProject})
	if err != nil || len(got) != 1 || len(warned) != 1 {
		t.Errorf("differing claim = %v, %v, warnings %v; want the mount and one warning", got, err, warned)
	}
	// A retained volume is not made again.
	r.k.reader = fakeReader{cfg: map[string]any{"retained": volList(v("gone", "1Gi", "longhorn"))}}
	if _, err := r.k.SessionMounts(ctx, nil, integrations.Call{ProjectID: testProject}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.client.CoreV1().PersistentVolumeClaims("agents").Get(ctx, kv.ExtraClaim(testProject, "gone"), metav1.GetOptions{}); err == nil {
		t.Error("a retained volume's claim was made by a launch")
	}
}

// IMM-3030: an operator removing a class from the global config after a volume
// was made with it must not stop the project's launches.
// Kills: SessionMounts using the strict ProvisionExtra (assertion: error).
func TestMountsSurviveAClassRemovedFromTheAllowList(t *testing.T) {
	r := newRig(t, nil)
	r.k.reader = fakeReader{cfg: map[string]any{"volumes": volList(v("a", "1Gi", "nfs"))}}
	ctx := context.Background()
	if _, err := r.k.SessionMounts(ctx, nil, integrations.Call{ProjectID: testProject}); err != nil {
		t.Fatal(err)
	}
	// nfs is RWO there; now the global config drops nfs and changes nothing
	// else, so the claim's access mode no longer matches what a lookup finds.
	r.k.global = func() (integrations.Config, bool) {
		return integrations.Config{Public: map[string]any{"enabled": true, "org_cap": "50Gi",
			"classes": []any{map[string]any{"name": "longhorn", "largest": "20Gi"}}}}, true
	}
	got, err := r.k.SessionMounts(ctx, nil, integrations.Call{ProjectID: testProject})
	if err != nil || len(got) != 1 || got[0].Name != "a" {
		t.Errorf("mounts after the class was removed = %v, %v; want the mount", got, err)
	}
}

type ensureDeadlineProv struct {
	kv.ExtraProvisioner
	deadline bool
	called   bool
}

func (d *ensureDeadlineProv) EnsureExtra(ctx context.Context, p string, vs []kv.ExtraVolume) ([]string, []string, error) {
	_, d.deadline = ctx.Deadline()
	d.called = true
	return d.ExtraProvisioner.EnsureExtra(ctx, p, vs)
}

// Kills: the self-heal using the caller's context with no timeout (assertion).
func TestMountsClusterCallHasADeadline(t *testing.T) {
	r := newRig(t, nil)
	d := &ensureDeadlineProv{ExtraProvisioner: r.k.prov}
	r.k.prov = d
	r.k.reader = fakeReader{cfg: map[string]any{"volumes": volList(v("a", "1Gi", "longhorn"))}}
	if _, err := r.k.SessionMounts(context.Background(), nil, integrations.Call{ProjectID: testProject}); err != nil {
		t.Fatal(err)
	}
	if !d.called || !d.deadline {
		t.Errorf("EnsureExtra called %v with a deadline %v, want both", d.called, d.deadline)
	}
}

// A launch that raced a project delete removes the claim it made and refuses.
// Kills: no existence re-check after the claim is made (assertion).
func TestMountsOfADeletedProjectLeaveNoClaim(t *testing.T) {
	r := newRig(t, nil)
	r.k.reader = fakeReader{cfg: map[string]any{"volumes": volList(v("a", "1Gi", "longhorn"))}, gone: true}
	ctx := context.Background()
	got, err := r.k.SessionMounts(ctx, nil, integrations.Call{ProjectID: testProject})
	if err == nil || len(got) != 0 {
		t.Errorf("mounts of a deleted project = %v, %v; want a refusal", got, err)
	}
	l, lerr := r.client.CoreV1().PersistentVolumeClaims("agents").List(ctx, metav1.ListOptions{})
	if lerr != nil || len(l.Items) != 0 {
		t.Errorf("claims left = %d (%v), want none", len(l.Items), lerr)
	}
}

// TestOfferedClassesAreDetectedAndAllowed: the picker's list is the classes
// the cluster has AND the global config names, with the provisioner, the
// default flag and the limits from the config. ebs is detected but not
// allowed, so it is absent.
func TestOfferedClassesAreDetectedAndAllowed(t *testing.T) {
	r := newRig(t, nil)
	got, err := r.k.OfferedClasses(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []integrations.ClassOffer{
		{Name: "longhorn", Provisioner: "x", Default: true, Smallest: "1Gi", Largest: "20Gi"},
		{Name: "nfs", Provisioner: "x", Default: false, Smallest: "1Gi", Largest: "100Gi"},
	}
	if len(got) != len(want) {
		t.Fatalf("classes = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("class %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestOfferedClassesEmptyWhileOff(t *testing.T) {
	r := newRig(t, map[string]any{"enabled": false, "org_cap": "50Gi", "classes": []any{map[string]any{"name": "longhorn", "largest": "20Gi"}}})
	if got, err := r.k.OfferedClasses(context.Background()); err != nil || len(got) != 0 {
		t.Errorf("classes while off = %v %v", got, err)
	}
}

// fakeAdmission is the platform's published list.
type fakeAdmission struct {
	classes []string
	known   bool
	err     error
}

func (f fakeAdmission) AdmittedClasses(context.Context) ([]string, bool, error) {
	return f.classes, f.known, f.err
}

// IMM-3146: a class the cluster has and the config allows, but the platform
// policy does not admit, is refused at save with a 422 text naming it.
func TestSaveRefusesAClassThePlatformDoesNotAdmit(t *testing.T) {
	r := newRig(t, nil)
	r.k.SetAdmission(fakeAdmission{classes: []string{"longhorn"}, known: true})
	_, err := r.save(nil, volList(v("data", "1Gi", "nfs")))
	refusal(t, err, `storage class "nfs" cannot be used`)
	refusal(t, err, "admittedStorageClasses")
	if r.claimExists(t, "data") {
		t.Error("a refused save created a claim")
	}
	if _, err := r.save(nil, volList(v("data", "1Gi", "longhorn"))); err != nil {
		t.Fatalf("an admitted class was refused: %v", err)
	}
	// Once the platform admits it, the same save goes through.
	r.k.SetAdmission(fakeAdmission{classes: []string{"longhorn", "nfs"}, known: true})
	if _, err := r.save(nil, volList(v("web", "1Gi", "nfs"))); err != nil {
		t.Fatalf("a newly admitted class was refused: %v", err)
	}
}

// An unpublished list (older platform) admits only longhorn and says so.
func TestSaveWithAnUnpublishedAdmittedListTakesOnlyLonghorn(t *testing.T) {
	r := newRig(t, nil)
	r.k.SetAdmission(fakeAdmission{classes: []string{"longhorn"}, known: false})
	_, err := r.save(nil, volList(v("data", "1Gi", "nfs")))
	refusal(t, err, `storage class "nfs"`)
	refusal(t, err, "does not publish its admitted storage classes")
	refusal(t, err, "only longhorn")
	if _, err := r.save(nil, volList(v("data", "1Gi", "longhorn"))); err != nil {
		t.Fatalf("longhorn was refused: %v", err)
	}
}

// A platform list that cannot be read admits only longhorn: a longhorn save
// goes through, another class is a refusal, not a plain error.
func TestSaveWhenTheAdmittedListCannotBeReadTakesOnlyLonghorn(t *testing.T) {
	r, warns := offerRig(t, fakeAdmission{err: errors.New("boom")})
	if _, err := r.save(nil, volList(v("data", "1Gi", "longhorn"))); err != nil {
		t.Fatalf("longhorn was refused: %v", err)
	}
	_, err := r.save(nil, volList(v("web", "1Gi", "nfs")))
	refusal(t, err, `storage class "nfs" cannot be used`)
	if len(*warns) == 0 {
		t.Error("no warning logged")
	}
}

// A cluster default the platform does not admit is not a usable default.
func TestSaveDefaultClassNotAdmittedIsRefused(t *testing.T) {
	r, _ := offerRig(t, fakeAdmission{classes: []string{"nfs"}, known: true})
	_, err := r.save(nil, volList(v("data", "1Gi", "default")))
	refusal(t, err, "default storage class is not one of the allowed ones")
}

// Test() reports from the admitted classes, not the cluster's.
func TestTestCountsOnlyAdmittedClasses(t *testing.T) {
	r, _ := offerRig(t, fakeAdmission{classes: []string{"nfs"}, known: true})
	res, err := r.k.Test(context.Background(), nil, integrations.Config{})
	if err != nil || !res.OK || !strings.Contains(res.Message, "1 storage classes") {
		t.Errorf("Test = %+v %v, want 1 class offered", res, err)
	}
	r, _ = offerRig(t, fakeAdmission{classes: []string{"ebs"}, known: true})
	res, _ = r.k.Test(context.Background(), nil, integrations.Config{})
	if res.OK {
		t.Errorf("Test OK with no admitted class the config names: %+v", res)
	}
}

func TestClusterClassesMarkAdmission(t *testing.T) {
	r := newRig(t, nil)
	r.k.SetAdmission(fakeAdmission{classes: []string{"longhorn"}, known: true})
	got, err := r.k.ClusterClasses(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]ClusterClass{}
	for _, c := range got {
		by[c.Name] = c
	}
	if len(got) != 3 || got[0].Name != "ebs" || got[1].Name != "longhorn" || got[2].Name != "nfs" {
		t.Fatalf("classes = %+v, want ebs, longhorn, nfs", got)
	}
	if lh := by["longhorn"]; !lh.Admitted || lh.Reason != "" || !lh.Default {
		t.Errorf("longhorn = %+v, want admitted, no reason, default", lh)
	}
	if n := by["nfs"]; n.Admitted || !strings.Contains(n.Reason, `"nfs"`) || !strings.Contains(n.Reason, "admittedStorageClasses") {
		t.Errorf("nfs = %+v, want not admitted with a reason naming the class and the value", n)
	}
	// Older platform: the reason says why only longhorn is admitted.
	r.k.SetAdmission(fakeAdmission{classes: []string{"longhorn"}, known: false})
	got, _ = r.k.ClusterClasses(context.Background())
	for _, c := range got {
		if c.Name == "nfs" && (c.Admitted || !strings.Contains(c.Reason, "does not publish")) {
			t.Errorf("nfs on an older platform = %+v", c)
		}
	}
}

// Without an admission source (no cluster to ask) everything is admitted.
func TestClusterClassesWithoutAdmissionAdmitAll(t *testing.T) {
	r := newRig(t, nil)
	got, err := r.k.ClusterClasses(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range got {
		if !c.Admitted {
			t.Errorf("%s not admitted with no admission source", c.Name)
		}
	}
}

// The contract with the UI (IMM-3147): the schema marks the class fields as
// storage-classes pickers and the size fields carry examples.
func TestSchemasCarryTheUIMarkers(t *testing.T) {
	var g, p map[string]any
	if err := json.Unmarshal((*Integration)(nil).Schema(integrations.LevelGlobal), &g); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal((*Integration)(nil).Schema(integrations.LevelProject), &p); err != nil {
		t.Fatal(err)
	}
	prop := func(doc map[string]any, path ...string) map[string]any {
		cur := doc
		for _, k := range path {
			if next, ok := cur["properties"].(map[string]any); ok {
				cur, _ = next[k].(map[string]any)
			} else if items, ok := cur["items"].(map[string]any); ok && k == "items" {
				cur = items
			}
			if cur == nil {
				t.Fatalf("no %v in the schema", path)
			}
		}
		return cur
	}
	classes := prop(g, "classes")
	itemProps := classes["items"].(map[string]any)["properties"].(map[string]any)
	if itemProps["name"].(map[string]any)["x-options"] != "storage-classes" {
		t.Error("global classes[].name lacks x-options storage-classes")
	}
	if ex, _ := itemProps["largest"].(map[string]any)["examples"].([]any); len(ex) != 1 || ex[0] != "50Gi" {
		t.Errorf("global largest examples = %v, want [50Gi]", ex)
	}
	vols := prop(p, "volumes")["items"].(map[string]any)["properties"].(map[string]any)
	if vols["class"].(map[string]any)["x-options"] != "storage-classes" {
		t.Error("project volumes[].class lacks x-options storage-classes")
	}
	if ex, _ := vols["size"].(map[string]any)["examples"].([]any); len(ex) != 1 || ex[0] != "10Gi" {
		t.Errorf("project size examples = %v, want [10Gi]", ex)
	}
}

// offerRig is the rig with an empty env allow-list (IMM-3282): the cluster's
// own classes, not the allow-list, are what a project is offered from.
func offerRig(t *testing.T, adm Admission) (*rig, *[]string) {
	t.Helper()
	r := newRig(t, nil)
	k, err := kv.New(r.client, "agents", kv.Config{})
	if err != nil {
		t.Fatal(err)
	}
	r.k = New(k, r.k.global, nil)
	var warns []string
	r.k.OnWarning(func(m string) { warns = append(warns, m) })
	if adm != nil {
		r.k.SetAdmission(adm)
	}
	return r, &warns
}

func offerNames(t *testing.T, r *rig) []string {
	t.Helper()
	got, err := r.k.OfferedClasses(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range got {
		names = append(names, c.Name)
	}
	return names
}

// Cluster classes (longhorn, nfs, ebs) intersected with the admitted list and
// the global config (longhorn, nfs) with the env allow-list empty.
func TestOfferedClassesAreTheThreeWayIntersection(t *testing.T) {
	r, _ := offerRig(t, fakeAdmission{classes: []string{"longhorn", "nfs", "ebs", "ghost"}, known: true})
	if got := strings.Join(offerNames(t, r), ","); got != "longhorn,nfs" {
		t.Errorf("offered = %s, want longhorn,nfs (ebs is not in the global config)", got)
	}
	r, _ = offerRig(t, fakeAdmission{classes: []string{"nfs", "ebs"}, known: true})
	if got := strings.Join(offerNames(t, r), ","); got != "nfs" {
		t.Errorf("offered = %s, want nfs (longhorn is not admitted)", got)
	}
	if _, err := r.save(nil, volList(v("data", "1Gi", "longhorn"))); err == nil {
		t.Error("a non-admitted class was accepted on save")
	}
	if _, err := r.save(nil, volList(v("data", "1Gi", "nfs"))); err != nil {
		t.Errorf("an admitted class was refused: %v", err)
	}
}

func TestOfferedClassesWhenAdmissionCannotBeReadAreLonghornOnly(t *testing.T) {
	r, warns := offerRig(t, fakeAdmission{err: errors.New("boom")})
	if got := strings.Join(offerNames(t, r), ","); got != "longhorn" {
		t.Errorf("offered = %s, want longhorn", got)
	}
	if len(*warns) == 0 || !strings.Contains((*warns)[0], "boom") {
		t.Errorf("no warning naming the cause: %v", *warns)
	}
}

// A role that may not list StorageClasses makes the offer an error, not a guess.
func TestOfferedClassesWithAGetOnlyRoleIsAnError(t *testing.T) {
	r := newRig(t, nil)
	r.client.PrependReactor("list", "storageclasses", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: "storage.k8s.io", Resource: "storageclasses"}, "", errors.New("no list"))
	})
	r.k.SetAdmission(fakeAdmission{classes: []string{"longhorn", "nfs"}, known: true})
	if got, err := r.k.offered(context.Background(), limits{classes: map[string]classCfg{"nfs": {}}}); err == nil {
		t.Errorf("offered = %v, want an error", got)
	}
}

// Where the API's role cannot list StorageClasses, a save that needs no class
// still succeeds and one that adds a volume fails with the list error.
func TestSaveWithoutListVerbOnlyFailsWhenAClassIsNeeded(t *testing.T) {
	r := newRig(t, nil)
	first, err := r.save(nil, volList(v("a", "1Gi", "longhorn")))
	if err != nil {
		t.Fatal(err)
	}
	r.client.PrependReactor("list", "storageclasses", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: "storage.k8s.io", Resource: "storageclasses"}, "", errors.New("no list"))
	})
	if _, err := r.save(first, volList(v("a", "1Gi", "longhorn"))); err != nil {
		t.Errorf("unchanged save = %v, want success", err)
	}
	if _, err := r.save(first, nil); err != nil {
		t.Errorf("save removing a volume = %v, want success", err)
	}
	_, err = r.save(first, volList(v("a", "1Gi", "longhorn"), v("b", "1Gi", "longhorn")))
	if err == nil || !strings.Contains(err.Error(), "list storage classes") {
		t.Errorf("save adding a volume = %v, want the list error", err)
	}
}
