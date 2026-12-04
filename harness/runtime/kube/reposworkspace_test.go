package kube

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/volumes"
)

const sessionID = "7d1f5c0e-3a42-4b8e-9d6a-0c2b4e8f1a39"

// repoProv is a volume provisioner that also makes repository workspaces and
// records what it was asked.
type repoProv struct {
	recProvisioner
	rmu   sync.Mutex
	calls []volumes.SessionRepos
	ids   []string
	fail  error
}

func (r *repoProv) ProvisionSessionRepos(_ context.Context, projectID, sessionID string, v volumes.SessionRepos) (bool, error) {
	r.rmu.Lock()
	defer r.rmu.Unlock()
	r.calls = append(r.calls, v)
	r.ids = append(r.ids, projectID+"/"+sessionID)
	return true, r.fail
}

func (r *repoProv) RemoveSessionRepos(context.Context, []string) error { return nil }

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
// claim with the spec's size and class (the provisioner keeps an existing one),
// a launch with no workspace asks for none, and a failure stops the launch.
func TestStartProvisionsTheRepoWorkspaceEveryLaunch(t *testing.T) {
	prov := &repoProv{}
	d, _ := newDriverWith(t, func(o *Options) { o.Volumes = prov })
	for i := 0; i < 2; i++ {
		h, err := d.Start(context.Background(), launch, repoSpec(), dial())
		if err != nil {
			t.Fatal(err)
		}
		_ = h.Stop(context.Background())
	}
	if len(prov.calls) != 2 || prov.calls[0] != (volumes.SessionRepos{Size: "20Gi", Class: "longhorn"}) {
		t.Fatalf("provision calls = %+v, want two with 20Gi longhorn", prov.calls)
	}
	if prov.ids[0] != project+"/"+sessionID {
		t.Errorf("provisioned %q, want the launch's project and session", prov.ids[0])
	}
	h, err := d.Start(context.Background(), launch, func() runtime.Spec { s := spec(); s.SessionID = sessionID; return s }(), dial())
	if err != nil {
		t.Fatal(err)
	}
	_ = h.Stop(context.Background())
	if len(prov.calls) != 2 {
		t.Errorf("a launch with no workspace provisioned one: %d calls", len(prov.calls))
	}
	prov.fail = errors.New("quota")
	if _, err := d.Start(context.Background(), launch, repoSpec(), dial()); err == nil {
		t.Error("a failed provision did not stop the launch")
	}
}

// TestStartRefusesARepoWorkspaceTheProvisionerCannotMake: a provisioner with no
// workspace support fails the launch loudly rather than mount a missing claim.
func TestStartRefusesARepoWorkspaceTheProvisionerCannotMake(t *testing.T) {
	d, _, _ := newDriver(t)
	if _, err := d.Start(context.Background(), launch, repoSpec(), dial()); err == nil {
		t.Error("started with no way to make the workspace")
	}
}
