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
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

const sid = "7c9e6679-7425-40de-944b-e07fc1f90ae7"

func TestClaudeAuthVolumeName(t *testing.T) {
	if got, want := ClaudeAuthVolumeName(sid), "claude-auth-"+sid; got != want {
		t.Fatalf("ClaudeAuthVolumeName = %q, want %q", got, want)
	}
	if n := ClaudeAuthVolumeName(sid); len(n) > 63 {
		t.Fatalf("%q is %d characters, over 63", n, len(n))
	}
}

// TestClaudeAuthLifecycle: provision creates the one claim with its name,
// labels, access mode, size and class; provisioning again is success; remove
// deletes it; removing again is success; another subscription's claim and the
// project claims are untouched.
func TestClaudeAuthLifecycle(t *testing.T) {
	k, client := newKube(t, Config{})
	ctx := context.Background()
	other := "11111111-2222-4333-8444-555555555555"
	if err := k.ProvisionClaudeAuth(ctx, other); err != nil {
		t.Fatal(err)
	}
	if err := k.Provision(ctx, pid); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := k.ProvisionClaudeAuth(ctx, sid); err != nil {
			t.Fatalf("provision #%d: %v", i+1, err)
		}
	}
	pvc, ok := getClaim(t, client, ClaudeAuthVolumeName(sid))
	if !ok {
		t.Fatal("the claim was not created")
	}
	if pvc.Namespace != ns || pvc.Labels[PartOfLabel] != PartOfValue || pvc.Labels[ClaudeSubscriptionLabel] != sid || len(pvc.Labels) != 2 {
		t.Errorf("namespace %q labels %v", pvc.Namespace, pvc.Labels)
	}
	if m := pvc.Spec.AccessModes; len(m) != 1 || m[0] != corev1.ReadWriteMany {
		t.Errorf("access modes = %v, want [ReadWriteMany]", m)
	}
	if pvc.Spec.StorageClassName == nil || *pvc.Spec.StorageClassName != "longhorn" {
		t.Errorf("storage class = %v, want longhorn", pvc.Spec.StorageClassName)
	}
	if got, want := pvc.Spec.Resources.Requests[corev1.ResourceStorage], resource.MustParse(DefaultClaudeAuthSize); got.Cmp(want) != 0 {
		t.Errorf("size = %s, want %s", got.String(), DefaultClaudeAuthSize)
	}

	for i := 0; i < 2; i++ {
		if err := k.RemoveClaudeAuth(ctx, sid); err != nil {
			t.Fatalf("remove #%d: %v", i+1, err)
		}
	}
	if _, ok := getClaim(t, client, ClaudeAuthVolumeName(sid)); ok {
		t.Error("the claim survived Remove")
	}
	if _, ok := getClaim(t, client, ClaudeAuthVolumeName(other)); !ok {
		t.Error("removing one subscription's volume removed another's")
	}
	if _, ok := getClaim(t, client, FilesClaim(pid)); !ok {
		t.Error("removing a subscription's volume removed a project claim")
	}
}

func TestClaudeAuthConfiguredAndMismatch(t *testing.T) {
	k, client := newKube(t, Config{ClaudeAuth: Volume{StorageClass: "fast", Size: "1Gi", AccessMode: "ReadWriteMany"}})
	if err := k.ProvisionClaudeAuth(context.Background(), sid); err != nil {
		t.Fatal(err)
	}
	pvc, _ := getClaim(t, client, ClaudeAuthVolumeName(sid))
	if m := pvc.Spec.AccessModes; len(m) != 1 || m[0] != corev1.ReadWriteMany || *pvc.Spec.StorageClassName != "fast" {
		t.Errorf("configured claim = %v %v", pvc.Spec.AccessModes, pvc.Spec.StorageClassName)
	}
	// An existing claim with another access mode is refused and left alone.
	existing := claimWith(ClaudeAuthVolumeName(sid), []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}, strPtr(DefaultClaudeAuthStorageClass))
	k2, _ := newKube(t, Config{}, existing)
	if err := k2.ProvisionClaudeAuth(context.Background(), sid); !errors.Is(err, ErrClaimMismatch) {
		t.Errorf("a mismatched existing claim = %v, want ErrClaimMismatch", err)
	}
	// So is a claim from before IMM-2969: local-path, ReadWriteOnce, pinned
	// to the login node. It must be deleted and the subscription added again.
	old := claimWith(ClaudeAuthVolumeName(sid), []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany}, strPtr("local-path"))
	k3, _ := newKube(t, Config{}, old)
	if err := k3.ProvisionClaudeAuth(context.Background(), sid); !errors.Is(err, ErrClaimMismatch) || !strings.Contains(err.Error(), "local-path") {
		t.Errorf("an old local-path claim = %v, want ErrClaimMismatch naming local-path", err)
	}
	if _, err := New(fake.NewClientset(), ns, Config{ClaudeAuth: Volume{AccessMode: "ReadOnlyMany"}}); err == nil {
		t.Error("New accepted a bad claude-auth access mode")
	}
	if _, err := New(fake.NewClientset(), ns, Config{ClaudeAuth: Volume{Size: "lots"}}); err == nil {
		t.Error("New accepted a bad claude-auth size")
	}
}

// TestClaudeAuthDeleteRemovesTheClaimThatTheClassDeletes: deleting a
// subscription deletes its claim, and the default class is one whose reclaim
// policy removes the data with it (CheckClaudeAuthClass is what refuses one
// that does not, below). The fake clientset has no provisioner, so the data's
// deletion is the class's job and the claim's is all that can be tested here.
func TestClaudeAuthDeleteRemovesTheClaim(t *testing.T) {
	k, client := newKube(t, Config{})
	ctx := context.Background()
	if err := k.ProvisionClaudeAuth(ctx, sid); err != nil {
		t.Fatal(err)
	}
	pvc, _ := getClaim(t, client, ClaudeAuthVolumeName(sid))
	if pvc.Spec.StorageClassName == nil || *pvc.Spec.StorageClassName != DefaultClaudeAuthStorageClass || DefaultClaudeAuthStorageClass != "longhorn" {
		t.Fatalf("the default class is %v, want longhorn", pvc.Spec.StorageClassName)
	}
	if err := k.RemoveClaudeAuth(ctx, sid); err != nil {
		t.Fatal(err)
	}
	if _, ok := getClaim(t, client, ClaudeAuthVolumeName(sid)); ok {
		t.Fatal("the claim survived RemoveClaudeAuth")
	}
}

func storageClass(name string, policy *corev1.PersistentVolumeReclaimPolicy) *storagev1.StorageClass {
	return &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: name}, Provisioner: "x", ReclaimPolicy: policy}
}

// TestCheckClaudeAuthClass: a class that retains is refused by name, a
// deleting class and an unset policy pass, a missing class is an error, and a
// class that cannot be read is the distinct unverified error.
func TestCheckClaudeAuthClass(t *testing.T) {
	del, retain := corev1.PersistentVolumeReclaimDelete, corev1.PersistentVolumeReclaimRetain
	ctx := context.Background()
	k, _ := newKube(t, Config{}, storageClass("longhorn", &del))
	if err := k.CheckClaudeAuthClass(ctx); err != nil {
		t.Errorf("a Delete class = %v", err)
	}
	k, _ = newKube(t, Config{}, storageClass("longhorn", nil))
	if err := k.CheckClaudeAuthClass(ctx); err != nil {
		t.Errorf("an unset policy (the API default, Delete) = %v", err)
	}
	k, _ = newKube(t, Config{ClaudeAuth: Volume{StorageClass: "nfs"}}, storageClass("nfs", &retain))
	err := k.CheckClaudeAuthClass(ctx)
	if !errors.Is(err, ErrReclaimRetain) || !strings.Contains(err.Error(), `"nfs"`) {
		t.Errorf("a Retain class = %v, want ErrReclaimRetain naming nfs", err)
	}
	k, _ = newKube(t, Config{})
	if err := k.CheckClaudeAuthClass(ctx); err == nil || errors.Is(err, ErrClassUnverified) || errors.Is(err, ErrReclaimRetain) {
		t.Errorf("a missing class = %v, want a plain error", err)
	}
	k, client := newKube(t, Config{}, storageClass("longhorn", &del))
	client.PrependReactor("get", "storageclasses", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "storageclasses"}, "longhorn", errors.New("no"))
	})
	if err := k.CheckClaudeAuthClass(ctx); !errors.Is(err, ErrClassUnverified) {
		t.Errorf("an unreadable class = %v, want ErrClassUnverified", err)
	}
}

func TestClaudeAuthRefusesANonCanonicalIDAndReportsFailures(t *testing.T) {
	k, client := newKube(t, Config{})
	ctx := context.Background()
	for _, id := range []string{"", "../x", strings.ToUpper(sid), sid + "x"} {
		if err := k.ProvisionClaudeAuth(ctx, id); !errors.Is(err, ErrSubscriptionID) {
			t.Errorf("Provision(%q) = %v", id, err)
		}
		if err := k.RemoveClaudeAuth(ctx, id); !errors.Is(err, ErrSubscriptionID) {
			t.Errorf("Remove(%q) = %v", id, err)
		}
	}
	if !ValidSubscriptionID(sid) || ValidSubscriptionID("nope") {
		t.Error("ValidSubscriptionID")
	}
	boom := errors.New("api down")
	client.PrependReactor("create", "persistentvolumeclaims", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, boom })
	client.PrependReactor("delete", "persistentvolumeclaims", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, boom })
	if err := k.ProvisionClaudeAuth(ctx, sid); !errors.Is(err, boom) {
		t.Errorf("a failed create = %v", err)
	}
	if err := k.RemoveClaudeAuth(ctx, sid); !errors.Is(err, boom) {
		t.Errorf("a failed delete = %v", err)
	}
}

// TestClaudeAuthClaimMatchesTheAdmissionPolicy pins the claim ProvisionClaudeAuth
// creates (default config) against what the API's admission policy
// (charts/huddle-platform/templates/agents-policy.yaml, huddle-go-api-agents-claims, IMM-2965)
// admits: name claude-auth-<uuid>, label huddle-go/claude-subscription=<the
// same uuid>, class longhorn, ReadWriteMany alone, a request above 0 and at
// most 128Mi, and no volumeName, selector or data source. The root package's
// deploy_authclaim_cel_test.go evaluates the policy on this very claim, so a
// drift fails there as a refusal and here by name.
func TestClaudeAuthClaimMatchesTheAdmissionPolicy(t *testing.T) {
	k, client := newKube(t, Config{})
	if err := k.ProvisionClaudeAuth(context.Background(), sid); err != nil {
		t.Fatal(err)
	}
	pvc, ok := getClaim(t, client, "claude-auth-"+sid)
	if !ok {
		t.Fatal("no claim named claude-auth-<uuid>")
	}
	if pvc.Labels["huddle-go/claude-subscription"] != sid || ClaudeSubscriptionLabel != "huddle-go/claude-subscription" {
		t.Errorf("labels %v (const %q), want huddle-go/claude-subscription=%s", pvc.Labels, ClaudeSubscriptionLabel, sid)
	}
	if pvc.Spec.StorageClassName == nil || *pvc.Spec.StorageClassName != "longhorn" || DefaultClaudeAuthStorageClass != "longhorn" {
		t.Errorf("class %v (default %q), want longhorn", pvc.Spec.StorageClassName, DefaultClaudeAuthStorageClass)
	}
	if m := pvc.Spec.AccessModes; len(m) != 1 || m[0] != corev1.ReadWriteMany {
		t.Errorf("access modes %v, want [ReadWriteMany]", m)
	}
	req := pvc.Spec.Resources.Requests[corev1.ResourceStorage]
	limit := resource.MustParse("128Mi")
	if req.Sign() <= 0 || req.Cmp(limit) > 0 {
		t.Errorf("request %s, want above 0 and at most 128Mi", req.String())
	}
	if pvc.Spec.VolumeName != "" || pvc.Spec.Selector != nil || pvc.Spec.DataSource != nil || pvc.Spec.DataSourceRef != nil {
		t.Errorf("volumeName %q selector %v dataSource %v dataSourceRef %v, want none", pvc.Spec.VolumeName, pvc.Spec.Selector, pvc.Spec.DataSource, pvc.Spec.DataSourceRef)
	}
}
