package volumes

import (
	"context"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func podMounting(name, claim string, phase corev1.PodPhase) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec: corev1.PodSpec{Volumes: []corev1.Volume{{Name: "repos", VolumeSource: corev1.VolumeSource{
			PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim}}}}},
		Status: corev1.PodStatus{Phase: phase},
	}
}

// TestListSessionRepoClaimsSaysWhichAreMounted (IMM-3136): a claim a running
// pod references is mounted, one only a finished pod references is not, and a
// claim that is not a session workspace is not listed.
func TestListSessionRepoClaimsSaysWhichAreMounted(t *testing.T) {
	k, _ := newKube(t, Config{},
		podMounting("running", SessionReposClaim(repoSid), corev1.PodRunning),
		podMounting("done", SessionReposClaim(repoOtherSid), corev1.PodSucceeded))
	ctx := context.Background()
	for _, id := range []string{repoSid, repoOtherSid} {
		if _, err := k.ProvisionSessionRepos(ctx, pid, id, SessionRepos{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := k.Provision(ctx, pid); err != nil {
		t.Fatal(err)
	}
	got, err := k.ListSessionRepoClaims(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("listed %d claims, want the 2 workspaces: %+v", len(got), got)
	}
	for _, c := range got {
		switch c.SessionID {
		case repoSid:
			if !c.Mounted {
				t.Errorf("claim of the session with a running pod is not mounted: %+v", c)
			}
		case repoOtherSid:
			if c.Mounted {
				t.Errorf("claim only a finished pod references is mounted: %+v", c)
			}
		default:
			t.Errorf("unexpected claim %+v", c)
		}
		if c.Name != SessionReposClaim(c.SessionID) {
			t.Errorf("claim = %+v", c)
		}
	}
}

// TestIsQuotaExceeded (IMM-3136): only a Forbidden whose message says the
// quota was exceeded is the quota.
func TestIsQuotaExceeded(t *testing.T) {
	gr := schema.GroupResource{Resource: "persistentvolumeclaims"}
	quota := apierrors.NewForbidden(gr, "x", errors.New("exceeded quota: harness, requested: requests.storage=10Gi, used: requests.storage=3Ti, limited: requests.storage=3Ti"))
	if !IsQuotaExceeded(quota) {
		t.Error("a Forbidden exceeded quota is not the quota")
	}
	if IsQuotaExceeded(apierrors.NewForbidden(gr, "x", errors.New("no permission"))) {
		t.Error("another Forbidden is the quota")
	}
	if IsQuotaExceeded(errors.New("exceeded quota")) || IsQuotaExceeded(nil) {
		t.Error("a non-Forbidden error is the quota")
	}
}

// TestProvisionSessionReposQuotaErrorIsRecognisable: the error the claim create
// returns when the quota is spent still reads as it through the wrapping.
func TestProvisionSessionReposQuotaErrorIsRecognisable(t *testing.T) {
	client := fake.NewClientset()
	client.PrependReactor("create", "persistentvolumeclaims", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "persistentvolumeclaims"}, "x", errors.New("exceeded quota: harness"))
	})
	k, err := New(client, ns, Config{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = k.ProvisionSessionRepos(context.Background(), pid, repoSid, SessionRepos{})
	if err == nil || !IsQuotaExceeded(err) {
		t.Errorf("err = %v, want it to read as the quota", err)
	}
}
