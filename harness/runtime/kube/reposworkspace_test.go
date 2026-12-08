package kube

import (
	"context"
	"errors"
	"sync"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"

	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/volumes"
)

const sessionID = "7d1f5c0e-3a42-4b8e-9d6a-0c2b4e8f1a39"

// repoProv is a volume provisioner that also makes repository workspaces and
// records what it was asked.
type repoProv struct {
	recProvisioner
	rmu     sync.Mutex
	calls   []volumes.SessionRepos
	ids     []string
	fail    error
	removed []string
}

func (r *repoProv) ProvisionSessionRepos(_ context.Context, projectID, sessionID string, v volumes.SessionRepos) (bool, error) {
	r.rmu.Lock()
	defer r.rmu.Unlock()
	r.calls = append(r.calls, v)
	r.ids = append(r.ids, projectID+"/"+sessionID)
	return true, r.fail
}

func (r *repoProv) RemoveSessionRepos(_ context.Context, ids []string) error {
	r.rmu.Lock()
	defer r.rmu.Unlock()
	r.removed = append(r.removed, ids...)
	return nil
}

func repoSpec() runtime.Spec {
	s := spec()
	s.SessionID = sessionID
	s.RepoWorkspace = &runtime.RepoWorkspace{Size: "20Gi", Class: "longhorn"}
	return s
}

// TestPodMountsTheSessionRepoWorkspace: the session's own claim is mounted
// read-write at /repos, once, and a launch without a workspace has none.
func TestPodMountsTheSessionRepoWorkspace(t *testing.T) {
	d, _, _ := newDriver(t)
	s := repoSpec()
	if err := d.validate(launch, s); err != nil {
		t.Fatal(err)
	}
	pod := d.Pod(launch, s, dial())
	var vol, mnt int
	for _, v := range pod.Spec.Volumes {
		if v.Name == RepoWorkspaceVolume && v.PersistentVolumeClaim != nil &&
			v.PersistentVolumeClaim.ClaimName == "session-"+sessionID+"-repos" && !v.PersistentVolumeClaim.ReadOnly {
			vol++
		}
	}
	for _, m := range pod.Spec.Containers[0].VolumeMounts {
		if m.Name == RepoWorkspaceVolume && m.MountPath == "/repos" && !m.ReadOnly {
			mnt++
		}
	}
	if vol != 1 || mnt != 1 {
		t.Errorf("repo workspace volumes = %d, mounts = %d, want 1 and 1", vol, mnt)
	}
	for _, v := range d.Pod(launch, spec(), dial()).Spec.Volumes {
		if v.Name == RepoWorkspaceVolume {
			t.Error("a launch with no repository workspace mounts one")
		}
	}
}

// TestRepoWorkspaceNeedsASessionAndNoScratch: refused before a pod is built.
func TestRepoWorkspaceNeedsASessionAndNoScratch(t *testing.T) {
	d, _, _ := newDriver(t)
	for name, mut := range map[string]func(*runtime.Spec){
		"no session":         func(s *runtime.Spec) { s.SessionID = "" },
		"session not a uuid": func(s *runtime.Spec) { s.SessionID = "../x" },
		"scratch":            func(s *runtime.Spec) { s.Scratch = true },
	} {
		s := repoSpec()
		mut(&s)
		if err := d.validate(launch, s); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// TestStartProvisionsTheRepoWorkspaceEveryLaunch: each Start asks for the
// claim with the spec's size and class (the provisioner keeps an existing one)
// and mounts it; a launch with no workspace asks for none.
func TestStartProvisionsTheRepoWorkspaceEveryLaunch(t *testing.T) {
	prov := &repoProv{}
	d, cs := newDriverWith(t, func(o *Options) { o.Volumes = prov })
	mounted := false
	for i := 0; i < 2; i++ {
		h, err := d.Start(context.Background(), launch, repoSpec(), dial())
		if err != nil {
			t.Fatal(err)
		}
		mounted = podMountsRepos(t, cs)
		_ = h.Stop(context.Background())
	}
	if len(prov.calls) != 2 || prov.calls[0] != (volumes.SessionRepos{Size: "20Gi", Class: "longhorn"}) {
		t.Fatalf("provision calls = %+v, want two with 20Gi longhorn", prov.calls)
	}
	if prov.ids[0] != project+"/"+sessionID {
		t.Errorf("provisioned %q, want the launch's project and session", prov.ids[0])
	}
	if !mounted {
		t.Error("the started pod does not mount the workspace")
	}
	h, err := d.Start(context.Background(), launch, func() runtime.Spec { s := spec(); s.SessionID = sessionID; return s }(), dial())
	if err != nil {
		t.Fatal(err)
	}
	_ = h.Stop(context.Background())
	if len(prov.calls) != 2 {
		t.Errorf("a launch with no workspace provisioned one: %d calls", len(prov.calls))
	}
}

func podMountsRepos(t *testing.T, cs interface {
	CoreV1() corev1client.CoreV1Interface
}) bool {
	t.Helper()
	pods, err := cs.CoreV1().Pods(ns).List(context.Background(), metav1.ListOptions{})
	if err != nil || len(pods.Items) == 0 {
		t.Fatalf("pods: %v %v", len(pods.Items), err)
	}
	pod := pods.Items[len(pods.Items)-1]
	for _, v := range pod.Spec.Volumes {
		if v.Name == RepoWorkspaceVolume {
			return true
		}
	}
	return false
}

// TestStartWithoutAWorkspaceStillLaunches: a claim that cannot be made (policy
// not applied yet, quota, a provisioner with no support) never fails a launch
// or a resume: the pod starts with no /repos.
// Kills: returning the provision error from Start, and mounting the claim
// anyway.
func TestStartWithoutAWorkspaceStillLaunches(t *testing.T) {
	prov := &repoProv{fail: errors.New(`persistentvolumeclaims "session-x-repos" is forbidden: ValidatingAdmissionPolicy denied`)}
	d, cs := newDriverWith(t, func(o *Options) { o.Volumes = prov })
	h, err := d.Start(context.Background(), launch, repoSpec(), dial())
	if err != nil {
		t.Fatalf("a failed workspace claim stopped the launch: %v", err)
	}
	if podMountsRepos(t, cs) {
		t.Error("the pod mounts a workspace that was not made")
	}
	_ = h.Stop(context.Background())
	// A provisioner that cannot make workspaces at all.
	d2, cs2, _ := newDriver(t)
	h2, err := d2.Start(context.Background(), launch, repoSpec(), dial())
	if err != nil {
		t.Fatalf("no workspace support stopped the launch: %v", err)
	}
	if podMountsRepos(t, cs2) {
		t.Error("mounted a workspace with no support")
	}
	_ = h2.Stop(context.Background())
}

// TestStartRechecksTheSessionAfterMakingTheClaim: a session deleted while its
// launch was under way gets its fresh claim deleted again and no pod.
// Kills: skipping the recheck (no removal, a pod is made) and not removing.
func TestStartRechecksTheSessionAfterMakingTheClaim(t *testing.T) {
	prov := &repoProv{}
	d, cs := newDriverWith(t, func(o *Options) { o.Volumes = prov })
	s := repoSpec()
	s.RepoWorkspace.StillWanted = func(context.Context) bool { return false }
	if _, err := d.Start(context.Background(), launch, s, dial()); err == nil {
		t.Fatal("a deleted session launched")
	}
	if len(prov.removed) != 1 || prov.removed[0] != sessionID {
		t.Errorf("removed claims of %v, want [%s]", prov.removed, sessionID)
	}
	if pods, _ := cs.CoreV1().Pods(ns).List(context.Background(), metav1.ListOptions{}); len(pods.Items) != 0 {
		t.Error("a pod was made for a deleted session")
	}
	// A session that is still there keeps its claim.
	prov.removed = nil
	s.RepoWorkspace.StillWanted = func(context.Context) bool { return true }
	h, err := d.Start(context.Background(), launch, s, dial())
	if err != nil {
		t.Fatal(err)
	}
	_ = h.Stop(context.Background())
	if len(prov.removed) != 0 {
		t.Errorf("a live session's claim was removed: %v", prov.removed)
	}
}

// TestStartReportsTheWorkspaceResult (IMM-3136): the launch is told whether
// the claim is mounted, and with the error when it could not be made, so the
// session can say why /repos is missing. The launch goes ahead either way.
func TestStartReportsTheWorkspaceResult(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail error
	}{{"made", nil}, {"quota", errors.New("exceeded quota: harness")}} {
		t.Run(tc.name, func(t *testing.T) {
			prov := &repoProv{fail: tc.fail}
			d, _ := newDriverWith(t, func(o *Options) { o.Volumes = prov })
			s := repoSpec()
			var calls int
			var gotMounted bool
			var gotErr error
			s.RepoWorkspace.Result = func(mounted bool, err error) { calls, gotMounted, gotErr = calls+1, mounted, err }
			h, err := d.Start(context.Background(), launch, s, dial())
			if err != nil {
				t.Fatal(err)
			}
			defer h.Stop(context.Background())
			if calls != 1 || gotMounted != (tc.fail == nil) || !errors.Is(gotErr, tc.fail) {
				t.Errorf("Result called %d times with mounted=%v err=%v, want once with mounted=%v err=%v", calls, gotMounted, gotErr, tc.fail == nil, tc.fail)
			}
		})
	}
}
