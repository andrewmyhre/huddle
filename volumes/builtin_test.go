package volumes

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
)

// IMM-3151: a sessions claim made after a settings change takes the new class,
// access mode and size; one that exists is left as it is.
func TestProvisionSessionsClaimFollowsTheBuiltinSettings(t *testing.T) {
	k, client := newKube(t, Config{})
	cur := Builtin{Sessions: Volume{StorageClass: "nfs", AccessMode: "ReadWriteOnce", Size: "3Gi"}}
	k.SetBuiltin(func() (Builtin, bool) { return cur, true })
	if err := k.Provision(context.Background(), pid); err != nil {
		t.Fatal(err)
	}
	pvc, ok := getClaim(t, client, SessionsClaim(pid))
	if !ok {
		t.Fatal("no sessions claim")
	}
	if got := pvc.Spec.Resources.Requests[corev1.ResourceStorage]; got.String() != "3Gi" {
		t.Errorf("size = %s, want 3Gi", got.String())
	}
	if pvc.Spec.StorageClassName == nil || *pvc.Spec.StorageClassName != "nfs" {
		t.Errorf("class = %v, want nfs", pvc.Spec.StorageClassName)
	}
	if len(pvc.Spec.AccessModes) != 1 || pvc.Spec.AccessModes[0] != corev1.ReadWriteOnce {
		t.Errorf("access modes = %v, want ReadWriteOnce", pvc.Spec.AccessModes)
	}
	// The files claim keeps the configuration: it is not a built-in setting yet.
	files, _ := getClaim(t, client, FilesClaim(pid))
	if files.Spec.StorageClassName == nil || *files.Spec.StorageClassName != DefaultFilesStorageClass {
		t.Errorf("files class = %v, want %s", files.Spec.StorageClassName, DefaultFilesStorageClass)
	}
	// A change applies to a claim made now, never to the one that exists.
	cur = Builtin{Sessions: Volume{StorageClass: "longhorn", Size: "9Gi"}}
	if err := k.Provision(context.Background(), pid); err != nil {
		t.Fatalf("an existing sessions claim of other settings must be reused: %v", err)
	}
	again, _ := getClaim(t, client, SessionsClaim(pid))
	if got := again.Spec.Resources.Requests[corev1.ResourceStorage]; got.String() != "3Gi" {
		t.Errorf("existing claim size = %s, want it left at 3Gi", got.String())
	}
	other := "bbbbbbbb-2222-4333-8444-555555555555"
	if err := k.Provision(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	next, _ := getClaim(t, client, SessionsClaim(other))
	if got := next.Spec.Resources.Requests[corev1.ResourceStorage]; got.String() != "9Gi" {
		t.Errorf("new claim size = %s, want 9Gi", got.String())
	}
}

// Without a resolver, or when it has nothing, the Config the Kube was built
// with decides, as before.
func TestProvisionWithoutBuiltinUsesTheConfig(t *testing.T) {
	k, client := newKube(t, Config{Sessions: Volume{StorageClass: "fast", Size: "2Gi"}})
	k.SetBuiltin(func() (Builtin, bool) { return Builtin{}, false })
	if err := k.Provision(context.Background(), pid); err != nil {
		t.Fatal(err)
	}
	pvc, _ := getClaim(t, client, SessionsClaim(pid))
	if pvc.Spec.StorageClassName == nil || *pvc.Spec.StorageClassName != "fast" {
		t.Errorf("class = %v, want fast", pvc.Spec.StorageClassName)
	}
}

// A new repository workspace takes the built-in settings over what the caller
// passed; an existing one is reused.
func TestSessionReposFollowsTheBuiltinSettings(t *testing.T) {
	k, client := newKube(t, Config{})
	k.SetBuiltin(func() (Builtin, bool) { return Builtin{Repos: SessionRepos{Size: "7Gi", Class: "nfs"}}, true })
	if _, err := k.ProvisionSessionRepos(context.Background(), pid, repoSid, SessionRepos{Size: "20Gi", Class: "longhorn"}); err != nil {
		t.Fatal(err)
	}
	pvc, _ := getClaim(t, client, SessionReposClaim(repoSid))
	if got := pvc.Spec.Resources.Requests[corev1.ResourceStorage]; got.String() != "7Gi" {
		t.Errorf("size = %s, want 7Gi", got.String())
	}
	if pvc.Spec.StorageClassName == nil || *pvc.Spec.StorageClassName != "nfs" {
		t.Errorf("class = %v, want nfs", pvc.Spec.StorageClassName)
	}
	k.SetBuiltin(func() (Builtin, bool) { return Builtin{Repos: SessionRepos{Size: "8Gi", Class: "longhorn"}}, true })
	created, err := k.ProvisionSessionRepos(context.Background(), pid, repoSid, SessionRepos{})
	if err != nil || created {
		t.Fatalf("created = %v, err = %v, want the existing claim reused", created, err)
	}
}
