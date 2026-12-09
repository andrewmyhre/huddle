package volumes

import (
	"context"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

const (
	ns  = "huddle-go-dev"
	pid = "0f8fad5b-d9cb-469f-a165-70867728950e"
)

func newKube(t *testing.T, cfg Config, objs ...runtime.Object) (*Kube, *fake.Clientset) {
	t.Helper()
	client := fake.NewClientset(objs...)
	k, err := New(client, ns, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return k, client
}

func getClaim(t *testing.T, client *fake.Clientset, name string) (*corev1.PersistentVolumeClaim, bool) {
	t.Helper()
	pvc, err := client.CoreV1().PersistentVolumeClaims(ns).Get(context.Background(), name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return pvc, true
}

func TestClaimNamesFitADNSLabel(t *testing.T) {
	if got, want := FilesClaim(pid), "project-"+pid+"-files"; got != want {
		t.Errorf("FilesClaim = %q, want %q", got, want)
	}
	if got, want := SessionsClaim(pid), "project-"+pid+"-sessions"; got != want {
		t.Errorf("SessionsClaim = %q, want %q", got, want)
	}
	for _, n := range []string{FilesClaim(pid), SessionsClaim(pid)} {
		if len(n) > 63 {
			t.Errorf("%q is %d characters, over 63", n, len(n))
		}
	}
}

// TestProvisionCreatesBothClaims pins each claim's name, namespace, labels,
// access mode, size and class. The files claim is ReadWriteMany and defaults
// to the nfs class; the sessions claim is ReadWriteMany and defaults to the
// longhorn class (IMM-3134). Configured sizes and
// classes are used when set; a configured files class does not change the
// files access mode.
func TestProvisionCreatesBothClaims(t *testing.T) {
	fast, nfs, longhorn := "fast", "nfs", "longhorn"
	for _, tc := range []struct {
		name                   string
		cfg                    Config
		filesSize, sessionSize string
		filesClass, sessClass  *string
	}{
		{"defaults", Config{}, "5Gi", "1Gi", &nfs, &longhorn},
		{"configured", Config{
			Files:    Volume{StorageClass: "fast", Size: "20Gi"},
			Sessions: Volume{StorageClass: "fast", Size: "2Gi"},
		}, "20Gi", "2Gi", &fast, &fast},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k, client := newKube(t, tc.cfg)
			if err := k.Provision(context.Background(), pid); err != nil {
				t.Fatal(err)
			}
			for _, w := range []struct {
				name  string
				size  string
				class *string
				mode  corev1.PersistentVolumeAccessMode
			}{
				{FilesClaim(pid), tc.filesSize, tc.filesClass, corev1.ReadWriteMany},
				{SessionsClaim(pid), tc.sessionSize, tc.sessClass, corev1.ReadWriteMany},
			} {
				pvc, ok := getClaim(t, client, w.name)
				if !ok {
					t.Fatalf("claim %s was not created", w.name)
				}
				if pvc.Namespace != ns {
					t.Errorf("%s namespace = %q, want %q", w.name, pvc.Namespace, ns)
				}
				if got := pvc.Labels[PartOfLabel]; got != "huddle-go" {
					t.Errorf("%s label %s = %q, want huddle-go", w.name, PartOfLabel, got)
				}
				if got := pvc.Labels[ProjectLabel]; got != pid {
					t.Errorf("%s label %s = %q, want %q", w.name, ProjectLabel, got, pid)
				}
				if len(pvc.Labels) != 2 {
					t.Errorf("%s labels = %v, want exactly two", w.name, pvc.Labels)
				}
				if m := pvc.Spec.AccessModes; len(m) != 1 || m[0] != w.mode {
					t.Errorf("%s access modes = %v, want [%s]", w.name, m, w.mode)
				}
				got := pvc.Spec.Resources.Requests[corev1.ResourceStorage]
				if want := resource.MustParse(w.size); got.Cmp(want) != 0 {
					t.Errorf("%s size = %s, want %s", w.name, got.String(), w.size)
				}
				switch {
				case w.class == nil && pvc.Spec.StorageClassName != nil:
					t.Errorf("%s storage class = %q, want unset (cluster default)", w.name, *pvc.Spec.StorageClassName)
				case w.class != nil && (pvc.Spec.StorageClassName == nil || *pvc.Spec.StorageClassName != *w.class):
					t.Errorf("%s storage class = %v, want %q", w.name, pvc.Spec.StorageClassName, *w.class)
				}
			}
		})
	}
}

// claimWith is an existing claim with the given access modes and class (nil
// for no class), labelled kept=yes so a test can tell it was not replaced.
func claimWith(name string, modes []corev1.PersistentVolumeAccessMode, class *string) *corev1.PersistentVolumeClaim {
	return &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: map[string]string{"kept": "yes"}},
		Spec:       corev1.PersistentVolumeClaimSpec{AccessModes: modes, StorageClassName: class},
	}
}

// TestProvisionIsIdempotent: a claim that already exists is success, and is
// left as it was. A files claim that matches the configuration (ReadWriteMany
// on nfs) is one of them.
func TestProvisionIsIdempotent(t *testing.T) {
	nfs := "nfs"
	existing := claimWith(FilesClaim(pid), []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany}, &nfs)
	k, client := newKube(t, Config{}, existing)
	for i := 0; i < 2; i++ {
		if err := k.Provision(context.Background(), pid); err != nil {
			t.Fatalf("Provision #%d: %v", i+1, err)
		}
	}
	if pvc, _ := getClaim(t, client, FilesClaim(pid)); pvc.Labels["kept"] != "yes" {
		t.Errorf("existing claim was replaced: labels %v", pvc.Labels)
	}
	if _, ok := getClaim(t, client, SessionsClaim(pid)); !ok {
		t.Error("sessions claim was not created")
	}
}

// TestProvisionRefusesAMismatchedFilesClaim: an existing files claim whose
// access modes or class differ from the configuration fails Provision with
// ErrClaimMismatch naming the claim, and the claim is not changed. Each
// mismatch is its own case: the access-mode check and the class check each
// have to be the one that fires.
func TestProvisionRefusesAMismatchedFilesClaim(t *testing.T) {
	nfs, fast := "nfs", "fast"
	rwx := []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany}
	for _, tc := range []struct {
		name     string
		modes    []corev1.PersistentVolumeAccessMode
		class    *string
		wantCall string // "mode" or "class"
	}{
		{"old RWO claim on nfs", []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}, &nfs, "mode"},
		{"RWX plus RWO", []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany, corev1.ReadWriteOnce}, &nfs, "mode"},
		{"no access modes", nil, &nfs, "mode"},
		{"RWX on another class", rwx, &fast, "class"},
		{"RWX with no class", rwx, nil, "class"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			existing := claimWith(FilesClaim(pid), tc.modes, tc.class)
			k, client := newKube(t, Config{}, existing)
			err := k.Provision(context.Background(), pid)
			if !errors.Is(err, ErrClaimMismatch) {
				t.Fatalf("Provision = %v, want ErrClaimMismatch", err)
			}
			if !strings.Contains(err.Error(), FilesClaim(pid)) {
				t.Errorf("error %q does not name the claim %s", err, FilesClaim(pid))
			}
			if want := tc.wantCall; (want == "mode") != strings.Contains(err.Error(), "access modes") {
				t.Errorf("error %q: want the %s check to fire", err, want)
			}
			pvc, _ := getClaim(t, client, FilesClaim(pid))
			if pvc.Labels["kept"] != "yes" || !equalModes(pvc.Spec.AccessModes, tc.modes) || !equalClass(pvc.Spec.StorageClassName, tc.class) {
				t.Errorf("mismatched claim was changed: %+v", pvc.Spec)
			}
			if _, ok := getClaim(t, client, SessionsClaim(pid)); ok {
				t.Error("sessions claim was created after the files claim mismatched")
			}
		})
	}
}

// TestProvisionIgnoresTheSessionsClaimsSettings: an existing sessions claim
// is success whatever its access mode or class, as before.
func TestProvisionIgnoresTheSessionsClaimsSettings(t *testing.T) {
	nfs := "nfs"
	k, _ := newKube(t, Config{},
		claimWith(FilesClaim(pid), []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany}, &nfs),
		claimWith(SessionsClaim(pid), []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany}, &nfs))
	if err := k.Provision(context.Background(), pid); err != nil {
		t.Fatalf("Provision with a differing sessions claim: %v", err)
	}
}

func equalModes(a, b []corev1.PersistentVolumeAccessMode) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func equalClass(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func TestProvisionReportsAFailure(t *testing.T) {
	k, client := newKube(t, Config{})
	boom := errors.New("boom")
	client.PrependReactor("create", "persistentvolumeclaims", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.(k8stesting.CreateAction).GetObject().(*corev1.PersistentVolumeClaim).Name == SessionsClaim(pid) {
			return true, nil, boom
		}
		return false, nil, nil
	})
	if err := k.Provision(context.Background(), pid); !errors.Is(err, boom) {
		t.Fatalf("Provision = %v, want %v", err, boom)
	}
}

// TestRemoveDeletesBothAndIsIdempotent: Remove deletes both claims, only
// this project's, and succeeds again once they are gone.
func TestRemoveDeletesBothAndIsIdempotent(t *testing.T) {
	other := "1f8fad5b-d9cb-469f-a165-70867728950e"
	k, client := newKube(t, Config{})
	for _, id := range []string{pid, other} {
		if err := k.Provision(context.Background(), id); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ {
		if err := k.Remove(context.Background(), pid); err != nil {
			t.Fatalf("Remove #%d: %v", i+1, err)
		}
	}
	for _, n := range []string{FilesClaim(pid), SessionsClaim(pid)} {
		if _, ok := getClaim(t, client, n); ok {
			t.Errorf("claim %s survived Remove", n)
		}
	}
	for _, n := range []string{FilesClaim(other), SessionsClaim(other)} {
		if _, ok := getClaim(t, client, n); !ok {
			t.Errorf("another project's claim %s was removed", n)
		}
	}
}

// TestRemoveTriesBothClaims: a failure on the first claim does not stop the
// second being deleted, and the failure is returned.
func TestRemoveTriesBothClaims(t *testing.T) {
	k, client := newKube(t, Config{})
	if err := k.Provision(context.Background(), pid); err != nil {
		t.Fatal(err)
	}
	boom := errors.New("boom")
	client.PrependReactor("delete", "persistentvolumeclaims", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.(k8stesting.DeleteAction).GetName() == FilesClaim(pid) {
			return true, nil, boom
		}
		return false, nil, nil
	})
	if err := k.Remove(context.Background(), pid); !errors.Is(err, boom) {
		t.Fatalf("Remove = %v, want %v", err, boom)
	}
	if _, ok := getClaim(t, client, SessionsClaim(pid)); ok {
		t.Error("sessions claim was not deleted after the files claim failed")
	}
}

func TestRefusesANonCanonicalID(t *testing.T) {
	k, client := newKube(t, Config{})
	for _, id := range []string{"", "0F8FAD5B-D9CB-469F-A165-70867728950E", "0f8fad5bd9cb469fa16570867728950e", "../x"} {
		if err := k.Provision(context.Background(), id); !errors.Is(err, ErrProjectID) {
			t.Errorf("Provision(%q) = %v, want ErrProjectID", id, err)
		}
		if err := k.Remove(context.Background(), id); !errors.Is(err, ErrProjectID) {
			t.Errorf("Remove(%q) = %v, want ErrProjectID", id, err)
		}
	}
	if n := len(client.Actions()); n != 0 {
		t.Errorf("refused ids reached the API: %d actions", n)
	}
}

func TestNewRefusesBadSettings(t *testing.T) {
	for _, cfg := range []Config{
		{Files: Volume{Size: "lots"}},
		{Sessions: Volume{Size: "0"}},
		{Sessions: Volume{Size: "-1Gi"}},
	} {
		if _, err := New(fake.NewClientset(), ns, cfg); err == nil {
			t.Errorf("New(%+v) succeeded, want an error", cfg)
		}
	}
	if _, err := New(fake.NewClientset(), "", Config{}); err == nil {
		t.Error("New with no namespace succeeded")
	}
}

func TestInClusterFailsOutsideACluster(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("KUBERNETES_SERVICE_PORT", "")
	if _, err := InCluster(Config{}); err == nil {
		t.Error("InCluster succeeded outside a cluster")
	}
}

// TestFilesAccessModeIsConfigured: the files claim is created in the
// configured access mode, and the mismatch check compares with that mode,
// not the default. Each direction is its own case.
func TestFilesAccessModeIsConfigured(t *testing.T) {
	rwo := []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}
	rwx := []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany}
	t.Run("create ReadWriteOnce", func(t *testing.T) {
		k, client := newKube(t, Config{Files: Volume{AccessMode: "ReadWriteOnce"}})
		if err := k.Provision(context.Background(), pid); err != nil {
			t.Fatal(err)
		}
		pvc, _ := getClaim(t, client, FilesClaim(pid))
		if !equalModes(pvc.Spec.AccessModes, rwo) {
			t.Errorf("files access modes = %v, want [ReadWriteOnce]", pvc.Spec.AccessModes)
		}
	})
	t.Run("existing RWO matches a RWO config", func(t *testing.T) {
		k, _ := newKube(t, Config{Files: Volume{AccessMode: "ReadWriteOnce"}}, claimWith(FilesClaim(pid), rwo, strPtr("nfs")))
		if err := k.Provision(context.Background(), pid); err != nil {
			t.Fatalf("Provision: %v", err)
		}
	})
	t.Run("existing RWX refused by a RWO config", func(t *testing.T) {
		k, _ := newKube(t, Config{Files: Volume{AccessMode: "ReadWriteOnce"}}, claimWith(FilesClaim(pid), rwx, strPtr("nfs")))
		if err := k.Provision(context.Background(), pid); !errors.Is(err, ErrClaimMismatch) {
			t.Fatalf("Provision = %v, want ErrClaimMismatch", err)
		}
	})
	t.Run("existing RWO refused by the RWX default", func(t *testing.T) {
		k, _ := newKube(t, Config{}, claimWith(FilesClaim(pid), rwo, strPtr("nfs")))
		if err := k.Provision(context.Background(), pid); !errors.Is(err, ErrClaimMismatch) {
			t.Fatalf("Provision = %v, want ErrClaimMismatch", err)
		}
	})
}

// TestSessionsAccessModeIsConfigured: the sessions claim is ReadWriteMany by
// default and ReadWriteOnce when configured (IMM-3134).
func TestSessionsAccessModeIsConfigured(t *testing.T) {
	for name, tc := range map[string]struct {
		cfg  Config
		want corev1.PersistentVolumeAccessMode
	}{
		"default":  {Config{}, corev1.ReadWriteMany},
		"explicit": {Config{Sessions: Volume{AccessMode: "ReadWriteOnce"}}, corev1.ReadWriteOnce},
	} {
		t.Run(name, func(t *testing.T) {
			k, client := newKube(t, tc.cfg)
			if err := k.Provision(context.Background(), pid); err != nil {
				t.Fatal(err)
			}
			pvc, _ := getClaim(t, client, SessionsClaim(pid))
			if m := pvc.Spec.AccessModes; len(m) != 1 || m[0] != tc.want {
				t.Errorf("sessions access modes = %v, want [%s]", m, tc.want)
			}
		})
	}
}

// TestNewRefusesBadAccessModes: a files access mode other than the two
// Kubernetes names fails New, on the files and the sessions claim alike.
func TestNewRefusesBadAccessModes(t *testing.T) {
	for _, cfg := range []Config{
		{Files: Volume{AccessMode: "ReadOnlyMany"}},
		{Files: Volume{AccessMode: "readwritemany"}},
		{Files: Volume{AccessMode: "ReadWriteOncePod"}},
		{Sessions: Volume{AccessMode: "ReadOnlyMany"}},
	} {
		if _, err := New(fake.NewClientset(), ns, cfg); err == nil {
			t.Errorf("New(%+v) succeeded, want an error", cfg)
		}
	}
}

func strPtr(s string) *string { return &s }
