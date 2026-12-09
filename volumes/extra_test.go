package volumes

import (
	"context"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stesting "k8s.io/client-go/testing"
)

const otherPid = "11111111-2222-4333-8444-555555555555"

func TestExtraClaimNameFitsAClaimName(t *testing.T) {
	if got, want := ExtraClaim(pid, "data"), "project-"+pid+"-vol-data"; got != want {
		t.Errorf("ExtraClaim = %q, want %q", got, want)
	}
	longest := strings.Repeat("a", MaxVolumeNameLen)
	if n := ExtraClaim(pid, longest); len(n) != 63 {
		t.Errorf("longest claim name is %d characters, want 63", len(n))
	}
}

func TestValidVolumeName(t *testing.T) {
	for _, ok := range []string{"a", "data", "my-vol-1", "1", strings.Repeat("a", 14)} {
		if !ValidVolumeName(ok) {
			t.Errorf("%q rejected", ok)
		}
	}
	for _, bad := range []string{"", strings.Repeat("a", 15), "Data", "-a", "a-", "a_b", "a.b", "a b", "a/b"} {
		if ValidVolumeName(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func extraVol(name string) ExtraVolume {
	return ExtraVolume{Name: name, Size: "2Gi", Class: "longhorn"}
}

// TestProvisionExtraRefusesBadNames: a bad or over-long name is refused and
// nothing is created, not even for the valid volumes beside it.
func TestProvisionExtraRefusesBadNames(t *testing.T) {
	for _, bad := range []string{"", "Upper", strings.Repeat("a", 15), "a_b"} {
		k, client := newKube(t, Config{})
		err := k.ProvisionExtra(context.Background(), pid, []ExtraVolume{extraVol("good"), extraVol(bad)})
		if !errors.Is(err, ErrVolumeName) {
			t.Errorf("name %q: err = %v, want ErrVolumeName", bad, err)
		}
		if l, _ := client.CoreV1().PersistentVolumeClaims(ns).List(context.Background(), metav1.ListOptions{}); len(l.Items) != 0 {
			t.Errorf("name %q: %d claims were created", bad, len(l.Items))
		}
	}
	k, _ := newKube(t, Config{})
	if err := k.ProvisionExtra(context.Background(), "nope", []ExtraVolume{extraVol("a")}); !errors.Is(err, ErrProjectID) {
		t.Errorf("bad project id: %v", err)
	}
	if err := k.ProvisionExtra(context.Background(), pid, []ExtraVolume{extraVol("a"), extraVol("a")}); err == nil {
		t.Error("a duplicated name was accepted")
	}
	for _, v := range []ExtraVolume{{Name: "a"}, {Name: "a", Size: "x"}, {Name: "a", Size: "0"}, {Name: "a", Size: "1Gi", AccessMode: "Bogus"}} {
		if err := k.ProvisionExtra(context.Background(), pid, []ExtraVolume{v}); err == nil {
			t.Errorf("%+v was accepted", v)
		}
	}
}

func TestProvisionExtraCreatesAndIsIdempotent(t *testing.T) {
	k, client := newKube(t, Config{})
	ctx := context.Background()
	vols := []ExtraVolume{extraVol("data"), {Name: "scratch", Size: "1Gi", AccessMode: "ReadWriteOnce"}}
	for i := 0; i < 2; i++ {
		if err := k.ProvisionExtra(ctx, pid, vols); err != nil {
			t.Fatalf("provision #%d: %v", i+1, err)
		}
	}
	pvc, ok := getClaim(t, client, ExtraClaim(pid, "data"))
	if !ok {
		t.Fatal("claim not created")
	}
	if pvc.Namespace != ns || len(pvc.Labels) != 3 || pvc.Labels[PartOfLabel] != PartOfValue || pvc.Labels[ProjectLabel] != pid || pvc.Labels[VolumeKindLabel] != VolumeKindExtra {
		t.Errorf("namespace %q labels %v", pvc.Namespace, pvc.Labels)
	}
	if m := pvc.Spec.AccessModes; len(m) != 1 || m[0] != corev1.ReadWriteMany {
		t.Errorf("default access mode = %v, want [ReadWriteMany]", m)
	}
	if pvc.Spec.StorageClassName == nil || *pvc.Spec.StorageClassName != "longhorn" {
		t.Errorf("class = %v", pvc.Spec.StorageClassName)
	}
	if got := pvc.Spec.Resources.Requests[corev1.ResourceStorage]; got.Cmp(resource.MustParse("2Gi")) != 0 {
		t.Errorf("size = %s", got.String())
	}
	s, _ := getClaim(t, client, ExtraClaim(pid, "scratch"))
	if m := s.Spec.AccessModes; len(m) != 1 || m[0] != corev1.ReadWriteOnce {
		t.Errorf("scratch access mode = %v", m)
	}
	if s.Spec.StorageClassName != nil {
		t.Errorf("empty class should leave the cluster default, got %q", *s.Spec.StorageClassName)
	}
	// Re-adding the same set after the claims exist (a removed name coming
	// back) reattaches, and an empty class matches the default-class claim.
	if err := k.ProvisionExtra(ctx, pid, vols[1:]); err != nil {
		t.Errorf("re-adding: %v", err)
	}
}

func TestProvisionExtraMismatch(t *testing.T) {
	ctx := context.Background()
	for name, v := range map[string]ExtraVolume{
		"class": {Name: "data", Size: "2Gi", Class: "other"},
		"mode":  {Name: "data", Size: "2Gi", Class: "longhorn", AccessMode: "ReadWriteOnce"},
		"size":  {Name: "data", Size: "3Gi", Class: "longhorn"},
	} {
		k, client := newKube(t, Config{})
		if err := k.ProvisionExtra(ctx, pid, []ExtraVolume{extraVol("data")}); err != nil {
			t.Fatal(err)
		}
		err := k.ProvisionExtra(ctx, pid, []ExtraVolume{v})
		if !errors.Is(err, ErrClaimMismatch) || !strings.Contains(err.Error(), ExtraClaim(pid, "data")) {
			t.Errorf("%s: err = %v, want ErrClaimMismatch naming the claim", name, err)
		}
		pvc, _ := getClaim(t, client, ExtraClaim(pid, "data"))
		if got := pvc.Spec.Resources.Requests[corev1.ResourceStorage]; got.Cmp(resource.MustParse("2Gi")) != 0 {
			t.Errorf("%s: the existing claim was changed to %s", name, got.String())
		}
	}
}

// TestRemoveExtras: every extra claim of the project goes; its files,
// sessions and claude-auth claims, another project's extras and a claim
// without the kind label stay. Remove never deletes extras.
func TestRemoveExtras(t *testing.T) {
	k, client := newKube(t, Config{})
	ctx := context.Background()
	for _, id := range []string{pid, otherPid} {
		if err := k.Provision(ctx, id); err != nil {
			t.Fatal(err)
		}
		if err := k.ProvisionExtra(ctx, id, []ExtraVolume{extraVol("a"), extraVol("b")}); err != nil {
			t.Fatal(err)
		}
	}
	if err := k.ProvisionClaudeAuth(ctx, sid); err != nil {
		t.Fatal(err)
	}

	// Remove deletes files and sessions only.
	if err := k.Remove(ctx, pid); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{ExtraClaim(pid, "a"), ExtraClaim(pid, "b")} {
		if _, ok := getClaim(t, client, n); !ok {
			t.Errorf("Remove deleted extra %s", n)
		}
	}
	if err := k.Provision(ctx, pid); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 2; i++ {
		if err := k.RemoveExtras(ctx, pid); err != nil {
			t.Fatalf("RemoveExtras #%d: %v", i+1, err)
		}
	}
	for _, n := range []string{ExtraClaim(pid, "a"), ExtraClaim(pid, "b")} {
		if _, ok := getClaim(t, client, n); ok {
			t.Errorf("extra %s survived RemoveExtras", n)
		}
	}
	for _, n := range []string{FilesClaim(pid), SessionsClaim(pid), ExtraClaim(otherPid, "a"), ExtraClaim(otherPid, "b"), FilesClaim(otherPid), ClaudeAuthVolumeName(sid)} {
		if _, ok := getClaim(t, client, n); !ok {
			t.Errorf("RemoveExtras deleted %s", n)
		}
	}
	if err := k.RemoveExtras(ctx, "nope"); !errors.Is(err, ErrProjectID) {
		t.Errorf("bad id: %v", err)
	}
}

func class(name, prov string, expand *bool, def bool) *storagev1.StorageClass {
	sc := &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: name}, Provisioner: prov, AllowVolumeExpansion: expand}
	if def {
		sc.Annotations = map[string]string{defaultClassAnnotation: "true"}
	}
	return sc
}

func TestStorageClassesFilteredByAllowList(t *testing.T) {
	yes := true
	objs := []runtime.Object{
		class("longhorn", "driver.longhorn.io", &yes, true),
		class("nfs", "nfs.csi.k8s.io", nil, false),
		class("secret-tier", "x.example", &yes, false),
	}
	ctx := context.Background()

	k, _ := newKube(t, Config{ExtraStorageClasses: []string{" nfs ", "longhorn", "missing"}}, objs...)
	got, err := k.StorageClasses(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []StorageClass{
		{Name: "longhorn", Provisioner: "driver.longhorn.io", AllowVolumeExpansion: true, Default: true},
		{Name: "nfs", Provisioner: "nfs.csi.k8s.io"},
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("StorageClasses = %+v, want %+v", got, want)
	}

	for _, empty := range [][]string{nil, {}, {" ", ""}} {
		k, _ := newKube(t, Config{ExtraStorageClasses: empty}, objs...)
		if got, err := k.StorageClasses(ctx); err != nil || len(got) != 0 {
			t.Errorf("allow-list %q: got %+v, %v; want none", empty, got, err)
		}
	}
}

// TestStorageClassesGetsNamesNeverLists: the API's role may get but not list
// StorageClasses, so only allow-listed names are fetched, a missing one is
// skipped, and no list verb is used.
func TestStorageClassesGetsNamesNeverLists(t *testing.T) {
	k, client := newKube(t, Config{ExtraStorageClasses: []string{"longhorn", "gone"}},
		class("longhorn", "driver.longhorn.io", nil, false), class("other", "x", nil, false))
	got, err := k.StorageClasses(context.Background())
	if err != nil || len(got) != 1 || got[0].Name != "longhorn" {
		t.Fatalf("got %+v, %v; want only longhorn", got, err)
	}
	fetched := map[string]bool{}
	for _, a := range client.Actions() {
		if a.GetResource().Resource != "storageclasses" {
			continue
		}
		if a.GetVerb() != "get" {
			t.Errorf("verb %q used on storageclasses", a.GetVerb())
		}
		if g, ok := a.(k8stesting.GetAction); ok {
			fetched[g.GetName()] = true
		}
	}
	if fetched["other"] || !fetched["longhorn"] || !fetched["gone"] {
		t.Errorf("fetched %v", fetched)
	}
}

func TestStorageClassDefaultAnnotations(t *testing.T) {
	std, beta, none := class("std", "p", nil, true), class("beta", "p", nil, false), class("none", "p", nil, false)
	beta.Annotations = map[string]string{defaultClassBetaAnnotation: "true"}
	k, _ := newKube(t, Config{ExtraStorageClasses: []string{"std", "beta", "none"}}, std, beta, none)
	got, _ := k.StorageClasses(context.Background())
	if len(got) != 3 || got[0].Name != "beta" || !got[0].Default || got[1].Name != "none" || got[1].Default || got[2].Name != "std" || !got[2].Default {
		t.Errorf("got %+v", got)
	}
}

// TestProvisionExtraEmptyClassAfterDefaulting: admission fills in the default
// class on a claim made with none; re-provisioning with an empty class is not
// a mismatch, while a named class still is.
func TestProvisionExtraEmptyClassAfterDefaulting(t *testing.T) {
	k, client := newKube(t, Config{})
	ctx := context.Background()
	v := ExtraVolume{Name: "data", Size: "1Gi"}
	if err := k.ProvisionExtra(ctx, pid, []ExtraVolume{v}); err != nil {
		t.Fatal(err)
	}
	pvc, _ := getClaim(t, client, ExtraClaim(pid, "data"))
	def := "standard"
	pvc.Spec.StorageClassName = &def
	if _, err := client.CoreV1().PersistentVolumeClaims(ns).Update(ctx, pvc, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := k.ProvisionExtra(ctx, pid, []ExtraVolume{v}); err != nil {
		t.Errorf("empty class vs defaulted claim: %v", err)
	}
	v.Class = "other"
	if err := k.ProvisionExtra(ctx, pid, []ExtraVolume{v}); !errors.Is(err, ErrClaimMismatch) {
		t.Errorf("named class: %v", err)
	}
}

// TestProvisionExtraRequiresLabels: a same-named claim without the extra
// labels would never be deleted, so it is a mismatch.
func TestProvisionExtraRequiresLabels(t *testing.T) {
	for name, labels := range map[string]map[string]string{
		"none":          nil,
		"no kind":       {ProjectLabel: pid},
		"no project":    {VolumeKindLabel: VolumeKindExtra},
		"other project": {ProjectLabel: otherPid, VolumeKindLabel: VolumeKindExtra},
	} {
		q := resource.MustParse("1Gi")
		stray := &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: ExtraClaim(pid, "data"), Namespace: ns, Labels: labels},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany},
				Resources:   corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: q}},
			},
		}
		k, _ := newKube(t, Config{}, stray)
		err := k.ProvisionExtra(context.Background(), pid, []ExtraVolume{{Name: "data", Size: "1Gi"}})
		if !errors.Is(err, ErrClaimMismatch) {
			t.Errorf("%s: err = %v, want ErrClaimMismatch", name, err)
		}
	}
}

// TestRemoveExtrasOnlyDeletesExtraShapedNames: a claim that carries the
// labels but not the project-<id>-vol- name is left alone.
func TestRemoveExtrasOnlyDeletesExtraShapedNames(t *testing.T) {
	odd := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "something-else", Namespace: ns,
		Labels: map[string]string{ProjectLabel: pid, VolumeKindLabel: VolumeKindExtra}}}
	k, client := newKube(t, Config{}, odd)
	if err := k.ProvisionExtra(context.Background(), pid, []ExtraVolume{extraVol("a")}); err != nil {
		t.Fatal(err)
	}
	if err := k.RemoveExtras(context.Background(), pid); err != nil {
		t.Fatal(err)
	}
	if _, ok := getClaim(t, client, "something-else"); !ok {
		t.Error("a labelled claim of another shape was deleted")
	}
	if _, ok := getClaim(t, client, ExtraClaim(pid, "a")); ok {
		t.Error("the extra survived")
	}
}

// TestProvisionExtraEquivalentQuantities: 1Gi and 1024Mi are the same size.
func TestProvisionExtraEquivalentQuantities(t *testing.T) {
	k, _ := newKube(t, Config{})
	ctx := context.Background()
	if err := k.ProvisionExtra(ctx, pid, []ExtraVolume{{Name: "a", Size: "1Gi"}}); err != nil {
		t.Fatal(err)
	}
	// 1Gi, 1024Mi and 1073741824 are one size with three canonical strings.
	for _, size := range []string{"1024Mi", "1073741824"} {
		if err := k.ProvisionExtra(ctx, pid, []ExtraVolume{{Name: "a", Size: size}}); err != nil {
			t.Errorf("equivalent quantity %s: %v", size, err)
		}
	}
}

// TestProvisionExtraEquivalentQuantitiesExistingClaim: the existing claim holds
// the quantity as 1024Mi (the same size as the requested 1Gi, built in code so
// its text is not canonicalised), which is not a mismatch.
func TestProvisionExtraEquivalentQuantitiesExistingClaim(t *testing.T) {
	existing := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: ExtraClaim(pid, "a"), Namespace: ns,
			Labels: map[string]string{ProjectLabel: pid, VolumeKindLabel: VolumeKindExtra}},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany},
			Resources: corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{
				corev1.ResourceStorage: *resource.NewQuantity(1024*1024*1024, resource.BinarySI)}},
		},
	}
	existing.Spec.Resources.Requests[corev1.ResourceStorage] = resource.MustParse("1024Mi")
	k, _ := newKube(t, Config{}, existing)
	if err := k.ProvisionExtra(context.Background(), pid, []ExtraVolume{{Name: "a", Size: "1Gi"}}); err != nil {
		t.Errorf("equivalent quantity: %v", err)
	}
}

// IMM-3146: ClusterStorageClasses lists every class with its reclaim policy
// and binding mode, allow-listed or not.
func TestClusterStorageClassesListsEveryClass(t *testing.T) {
	del, retain := corev1.PersistentVolumeReclaimDelete, corev1.PersistentVolumeReclaimRetain
	imm := storagev1.VolumeBindingImmediate
	lh := class("longhorn", "driver.longhorn.io", nil, false)
	lh.ReclaimPolicy, lh.VolumeBindingMode = &del, &imm
	slow := class("slow", "x.example", nil, true)
	slow.ReclaimPolicy = &retain
	k, _ := newKube(t, Config{ExtraStorageClasses: []string{"longhorn"}}, slow, lh)
	got, err := k.ClusterStorageClasses(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []StorageClass{
		{Name: "longhorn", Provisioner: "driver.longhorn.io", ReclaimPolicy: "Delete", BindingMode: "Immediate"},
		{Name: "slow", Provisioner: "x.example", Default: true, ReclaimPolicy: "Retain"},
	}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// Without the list verb (a platform older than IMM-3146) the answer falls back
// to the allow-listed classes instead of failing.
func TestClusterStorageClassesFallsBackWhenListIsForbidden(t *testing.T) {
	k, client := newKube(t, Config{ExtraStorageClasses: []string{"longhorn"}},
		class("longhorn", "driver.longhorn.io", nil, false), class("other", "x", nil, false))
	client.PrependReactor("list", "storageclasses", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: "storage.k8s.io", Resource: "storageclasses"}, "", errors.New("no"))
	})
	got, err := k.ClusterStorageClasses(context.Background())
	if err != nil || len(got) != 1 || got[0].Name != "longhorn" {
		t.Fatalf("got %+v, %v; want only the allow-listed longhorn", got, err)
	}
}
