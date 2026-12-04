package kube

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/integrations"
	"github.com/andrewmyhre/huddle/volumes"
)

const otherProject = "7d1e4c3a-0b2f-4e55-8a91-5c6d7e8f9a0b"

func mountFor(proj, name string) integrations.Mount {
	return integrations.Mount{Name: name, ClaimName: volumes.ExtraClaim(proj, name), Path: "/mnt/" + name}
}

// TestPodMountsExtraVolumes: one PVC volume and one mount per entry, at
// /mnt/<name>, under a prefixed pod volume name.
func TestPodMountsExtraVolumes(t *testing.T) {
	d, _, _ := newDriver(t)
	s := spec()
	ro := mountFor(project, "data")
	ro.ReadOnly = true
	s.Mounts = []integrations.Mount{ro, mountFor(project, "files")}
	if err := d.validate(launch, s); err != nil {
		t.Fatal(err)
	}
	pod := d.Pod(launch, s, dial())
	for _, m := range s.Mounts {
		var vol, mnt bool
		for _, v := range pod.Spec.Volumes {
			if v.Name == "vol-"+m.Name && v.PersistentVolumeClaim != nil &&
				v.PersistentVolumeClaim.ClaimName == volumes.ExtraClaim(project, m.Name) && v.PersistentVolumeClaim.ReadOnly == m.ReadOnly {
				vol = true
			}
		}
		for _, vm := range pod.Spec.Containers[0].VolumeMounts {
			if vm.Name == "vol-"+m.Name && vm.MountPath == "/mnt/"+m.Name && vm.ReadOnly == m.ReadOnly {
				mnt = true
			}
		}
		if !vol || !mnt {
			t.Errorf("mount %q: volume %v, mount %v", m.Name, vol, mnt)
		}
	}
	seen := map[string]int{}
	for _, v := range pod.Spec.Volumes {
		seen[v.Name]++
	}
	for n, c := range seen {
		if c != 1 {
			t.Errorf("pod volume %q appears %d times", n, c)
		}
	}
	if base := len(d.Pod(launch, spec(), dial()).Spec.Volumes); len(pod.Spec.Volumes) != base+2 {
		t.Errorf("pod has %d volumes, want %d (base) + 2", len(pod.Spec.Volumes), base)
	}
}

// TestMountsAreValidated: each refusal is a validation error, so no pod is
// created.
func TestMountsAreValidated(t *testing.T) {
	d, cs, _ := newDriver(t)
	for name, mut := range map[string]func(*runtime.Spec){
		"another project's claim": func(s *runtime.Spec) {
			s.Mounts = []integrations.Mount{{Name: "data", ClaimName: volumes.ExtraClaim(otherProject, "data"), Path: "/mnt/data"}}
		},
		"another volume's claim": func(s *runtime.Spec) {
			s.Mounts = []integrations.Mount{{Name: "data", ClaimName: volumes.ExtraClaim(project, "other"), Path: "/mnt/data"}}
		},
		"the files claim": func(s *runtime.Spec) {
			s.Mounts = []integrations.Mount{{Name: "data", ClaimName: volumes.FilesClaim(project), Path: "/mnt/data"}}
		},
		"a path outside /mnt": func(s *runtime.Spec) {
			m := mountFor(project, "data")
			m.Path = "/etc"
			s.Mounts = []integrations.Mount{m}
		},
		"a path with a dot-dot": func(s *runtime.Spec) {
			m := mountFor(project, "a")
			m.Path = "/mnt/a/../etc"
			s.Mounts = []integrations.Mount{m}
		},
		"a path with a trailing slash": func(s *runtime.Spec) {
			m := mountFor(project, "a")
			m.Path = "/mnt/a/"
			s.Mounts = []integrations.Mount{m}
		},
		"an empty project id": func(s *runtime.Spec) {
			s.ProjectID = ""
			s.Mounts = []integrations.Mount{mountFor("", "data")}
		},
		"a path of another name": func(s *runtime.Spec) {
			m := mountFor(project, "data")
			m.Path = "/mnt/other"
			s.Mounts = []integrations.Mount{m}
		},
		"a bad name": func(s *runtime.Spec) {
			s.Mounts = []integrations.Mount{mountFor(project, "Bad_Name")}
		},
		"a name over 14 characters": func(s *runtime.Spec) {
			s.Mounts = []integrations.Mount{mountFor(project, "abcdefghijklmno")}
		},
		"a repeated name": func(s *runtime.Spec) {
			s.Mounts = []integrations.Mount{mountFor(project, "data"), mountFor(project, "data")}
		},
		"a scratch launch": func(s *runtime.Spec) {
			s.Scratch = true
			s.Mounts = []integrations.Mount{mountFor(project, "data")}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := spec()
			mut(&s)
			if err := d.validate(launch, s); err == nil {
				t.Error("the launch was accepted")
			}
			if _, err := d.Start(t.Context(), launch, s, dial()); err == nil {
				t.Error("Start accepted the launch")
			}
		})
	}
	pods, _ := cs.CoreV1().Pods(ns).List(t.Context(), metav1.ListOptions{})
	if len(pods.Items) != 0 {
		t.Errorf("%d pods were created by refused launches", len(pods.Items))
	}
}
