package volumes

import (
	"context"
	"errors"
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stesting "k8s.io/client-go/testing"
)

const inspectSid = "7d1f5c0e-3a42-4b8e-9d6a-0c2b4e8f1a39"

func testClaim(name, class string, phase corev1.PersistentVolumeClaimPhase, vol string, labels map[string]string) *corev1.PersistentVolumeClaim {
	return &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: labels},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			StorageClassName: &class,
			VolumeName:       vol,
			Resources:        corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("5Gi")}},
		},
		Status: corev1.PersistentVolumeClaimStatus{Phase: phase},
	}
}

func testPod(name, claim, session, node string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: map[string]string{ProjectLabel: pid, SessionLabel: session}},
		Spec: corev1.PodSpec{NodeName: node, Volumes: []corev1.Volume{{Name: "v", VolumeSource: corev1.VolumeSource{
			PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim}}}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
}

func pinnedPV(name string, nodes ...string) *corev1.PersistentVolume {
	return &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: corev1.PersistentVolumeSpec{NodeAffinity: &corev1.VolumeNodeAffinity{Required: &corev1.NodeSelector{
			NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchExpressions: []corev1.NodeSelectorRequirement{
				{Key: "kubernetes.io/hostname", Operator: corev1.NodeSelectorOpIn, Values: nodes},
				{Key: "topology.kubernetes.io/zone", Operator: corev1.NodeSelectorOpIn, Values: []string{"z1"}},
			}}}}}},
	}
}

func TestSessionStorageListsClaimsPinsAndMounts(t *testing.T) {
	proj := map[string]string{ProjectLabel: pid}
	extra := map[string]string{ProjectLabel: pid, VolumeKindLabel: VolumeKindExtra}
	repos := map[string]string{ProjectLabel: pid, SessionLabel: inspectSid, VolumeKindLabel: VolumeKindRepos}
	k, _ := newKube(t, Config{},
		testClaim(FilesClaim(pid), "nfs", corev1.ClaimBound, "pv-files", proj),
		testClaim(SessionsClaim(pid), "longhorn", corev1.ClaimPending, "", proj),
		testClaim(ExtraClaim(pid, "data"), "local-path", corev1.ClaimBound, "pv-data", extra),
		testClaim(SessionReposClaim(inspectSid), "local-path", corev1.ClaimBound, "pv-repos", repos),
		// Another session's workspace and a claim of another project: not listed.
		testClaim(SessionReposClaim("aaaaaaaa-2222-4333-8444-555555555555"), "local-path", corev1.ClaimBound, "x", map[string]string{ProjectLabel: pid}),
		testClaim("project-other-files", "nfs", corev1.ClaimBound, "x", map[string]string{ProjectLabel: "other"}),
		&corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "pv-files"}},
		pinnedPV("pv-data", "node-b"),
		pinnedPV("pv-repos", "node-a"),
		testPod("harness-1", SessionReposClaim(inspectSid), inspectSid, "node-a"),
		testPod("harness-2", FilesClaim(pid), inspectSid, "node-a"),
	)
	got, err := k.SessionStorage(context.Background(), pid, inspectSid)
	if err != nil {
		t.Fatal(err)
	}
	var names, roles []string
	for _, c := range got {
		names, roles = append(names, c.Name), append(roles, c.Role)
	}
	wantNames := []string{SessionReposClaim(inspectSid), FilesClaim(pid), SessionsClaim(pid), ExtraClaim(pid, "data")}
	if !reflect.DeepEqual(names, wantNames) {
		t.Fatalf("claims = %v, want %v", names, wantNames)
	}
	if want := []string{RoleRepos, RoleFiles, RoleSessions, RoleVolume}; !reflect.DeepEqual(roles, want) {
		t.Errorf("roles = %v, want %v", roles, want)
	}
	repo := got[0]
	if !reflect.DeepEqual(repo.PinnedNodes, []string{"node-a"}) || !repo.PinKnown {
		t.Errorf("repos pin = %v known %v, want [node-a] (zone key ignored)", repo.PinnedNodes, repo.PinKnown)
	}
	if repo.StorageClass != "local-path" || repo.RequestedSize != "5Gi" || repo.Phase != "Bound" || !reflect.DeepEqual(repo.AccessModes, []string{"ReadWriteOnce"}) {
		t.Errorf("repos = %+v", repo)
	}
	if want := []ClaimMount{{Pod: "harness-1", SessionID: inspectSid, Phase: "Running", Node: "node-a"}}; !reflect.DeepEqual(repo.Mounts, want) {
		t.Errorf("repos mounts = %+v, want %+v", repo.Mounts, want)
	}
	if len(got[1].PinnedNodes) != 0 || !got[1].PinKnown || len(got[1].Mounts) != 1 {
		t.Errorf("files = %+v, want unpinned and known with one mount", got[1])
	}
	if got[2].Phase != "Pending" || len(got[2].Mounts) != 0 || !got[2].PinKnown {
		t.Errorf("sessions = %+v, want Pending with no mounts", got[2])
	}
}

func TestProjectStorageLeavesOutSessionRepos(t *testing.T) {
	k, _ := newKube(t, Config{},
		testClaim(FilesClaim(pid), "nfs", corev1.ClaimBound, "", map[string]string{ProjectLabel: pid}),
		testClaim(SessionReposClaim(inspectSid), "local-path", corev1.ClaimBound, "", map[string]string{ProjectLabel: pid, SessionLabel: inspectSid, VolumeKindLabel: VolumeKindRepos}),
	)
	got, err := k.ProjectStorage(context.Background(), pid)
	if err != nil || len(got) != 1 || got[0].Role != RoleFiles {
		t.Fatalf("got %+v, err %v; want the files claim alone", got, err)
	}
}

func TestStorageWithoutPVReadSaysPinUnknown(t *testing.T) {
	k, client := newKube(t, Config{}, testClaim(FilesClaim(pid), "nfs", corev1.ClaimBound, "pv-files", map[string]string{ProjectLabel: pid}))
	client.PrependReactor("get", "persistentvolumes", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "persistentvolumes"}, "pv-files", errors.New("no"))
	})
	got, err := k.ProjectStorage(context.Background(), pid)
	if err != nil || len(got) != 1 {
		t.Fatalf("got %+v, err %v", got, err)
	}
	if got[0].PinKnown || len(got[0].PinnedNodes) != 0 {
		t.Errorf("pin known = %v nodes %v, want unknown and empty", got[0].PinKnown, got[0].PinnedNodes)
	}
}

func TestStorageRefusesBadIDs(t *testing.T) {
	k, _ := newKube(t, Config{})
	if _, err := k.ProjectStorage(context.Background(), "nope"); !errors.Is(err, ErrProjectID) {
		t.Errorf("project id error = %v", err)
	}
	if _, err := k.SessionStorage(context.Background(), pid, "nope"); err == nil {
		t.Error("bad session id accepted")
	}
}

func TestSessionStorageShowsOnlyItsOwnPods(t *testing.T) {
	const other = "aaaaaaaa-2222-4333-8444-555555555555"
	k, _ := newKube(t, Config{},
		testClaim(FilesClaim(pid), "nfs", corev1.ClaimBound, "", map[string]string{ProjectLabel: pid}),
		testPod("mine", FilesClaim(pid), inspectSid, "n1"),
		testPod("theirs", FilesClaim(pid), other, "n1"),
	)
	got, err := k.SessionStorage(context.Background(), pid, inspectSid)
	if err != nil || len(got) != 1 || len(got[0].Mounts) != 1 || got[0].Mounts[0].Pod != "mine" {
		t.Fatalf("session view = %+v, err %v; want only its own pod", got, err)
	}
	proj, _ := k.ProjectStorage(context.Background(), pid)
	if len(proj[0].Mounts) != 2 {
		t.Errorf("project view mounts = %d, want 2", len(proj[0].Mounts))
	}
}

func TestStorageAnyPVReadErrorLeavesPinUnknown(t *testing.T) {
	k, client := newKube(t, Config{}, testClaim(FilesClaim(pid), "nfs", corev1.ClaimBound, "pv-files", map[string]string{ProjectLabel: pid}))
	client.PrependReactor("get", "persistentvolumes", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewServiceUnavailable("down")
	})
	var warned string
	k.SetWarn(func(v string, _ error) { warned = v })
	got, err := k.ProjectStorage(context.Background(), pid)
	if err != nil || len(got) != 1 || got[0].PinKnown {
		t.Fatalf("got %+v, err %v; want the claim with an unknown pin", got, err)
	}
	if warned != "pv-files" {
		t.Errorf("warned %q", warned)
	}
}
