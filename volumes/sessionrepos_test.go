package volumes

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
)

const repoSid = "7d1f5c0e-3a42-4b8e-9d6a-0c2b4e8f1a39"
const repoOtherSid = "aaaaaaaa-2222-4333-8444-555555555555"

// TestSessionReposClaimIsPerSessionAndLabelled: the claim is named for the
// session, ReadWriteOnce, in the requested size and class, and carries the
// project, session and kind labels that admission and the project delete use.
func TestSessionReposClaimIsPerSessionAndLabelled(t *testing.T) {
	k, client := newKube(t, Config{})
	created, err := k.ProvisionSessionRepos(context.Background(), pid, repoSid, SessionRepos{Size: "20Gi", Class: "longhorn"})
	if err != nil || !created {
		t.Fatalf("created = %v, err = %v", created, err)
	}
	pvc, ok := getClaim(t, client, "session-"+repoSid+"-repos")
	if !ok {
		t.Fatal("no claim")
	}
	if len(pvc.Spec.AccessModes) != 1 || pvc.Spec.AccessModes[0] != corev1.ReadWriteOnce {
		t.Errorf("access modes = %v, want ReadWriteOnce", pvc.Spec.AccessModes)
	}
	if got := pvc.Spec.Resources.Requests[corev1.ResourceStorage]; got.String() != "20Gi" {
		t.Errorf("size = %s, want 20Gi", got.String())
	}
	if pvc.Spec.StorageClassName == nil || *pvc.Spec.StorageClassName != "longhorn" {
		t.Errorf("class = %v, want longhorn", pvc.Spec.StorageClassName)
	}
	for k, want := range map[string]string{ProjectLabel: pid, SessionLabel: repoSid, VolumeKindLabel: VolumeKindRepos} {
		if pvc.Labels[k] != want {
			t.Errorf("label %s = %q, want %q", k, pvc.Labels[k], want)
		}
	}
	// A second session gets a claim of its own.
	if _, err := k.ProvisionSessionRepos(context.Background(), pid, repoOtherSid, SessionRepos{}); err != nil {
		t.Fatal(err)
	}
	if _, ok := getClaim(t, client, "session-"+repoOtherSid+"-repos"); !ok {
		t.Error("the second session has no claim of its own")
	}
}

// TestSessionReposClaimDefaults: no size is 10Gi and no class leaves the
// cluster default (a nil class name, never an empty string).
func TestSessionReposClaimDefaults(t *testing.T) {
	k, client := newKube(t, Config{})
	if _, err := k.ProvisionSessionRepos(context.Background(), pid, repoSid, SessionRepos{}); err != nil {
		t.Fatal(err)
	}
	pvc, _ := getClaim(t, client, SessionReposClaim(repoSid))
	if got := pvc.Spec.Resources.Requests[corev1.ResourceStorage]; got.String() != DefaultSessionReposSize {
		t.Errorf("size = %s, want %s", got.String(), DefaultSessionReposSize)
	}
	if pvc.Spec.StorageClassName != nil {
		t.Errorf("class = %q, want the cluster default (nil)", *pvc.Spec.StorageClassName)
	}
}

// TestSessionReposClaimIsKeptOnResume: a second provision of the same session
// finds the claim and changes nothing, even when the install setting has since
// changed, so a resume never loses or resizes a session's clones.
func TestSessionReposClaimIsKeptOnResume(t *testing.T) {
	k, client := newKube(t, Config{})
	if _, err := k.ProvisionSessionRepos(context.Background(), pid, repoSid, SessionRepos{Size: "10Gi"}); err != nil {
		t.Fatal(err)
	}
	created, err := k.ProvisionSessionRepos(context.Background(), pid, repoSid, SessionRepos{Size: "50Gi", Class: "other"})
	if err != nil || created {
		t.Fatalf("second provision: created = %v, err = %v; want the claim reused", created, err)
	}
	pvc, _ := getClaim(t, client, SessionReposClaim(repoSid))
	if got := pvc.Spec.Resources.Requests[corev1.ResourceStorage]; got.String() != "10Gi" || pvc.Spec.StorageClassName != nil {
		t.Errorf("the kept claim changed: size %s, class %v", got.String(), pvc.Spec.StorageClassName)
	}
}

func TestSessionReposRefusesBadInput(t *testing.T) {
	k, client := newKube(t, Config{})
	for name, c := range map[string]struct {
		project, session, size string
	}{
		"bad project": {"x", repoSid, "1Gi"},
		"bad session": {pid, "x", "1Gi"},
		"bad size":    {pid, repoSid, "lots"},
		"zero size":   {pid, repoSid, "0"},
	} {
		if _, err := k.ProvisionSessionRepos(context.Background(), c.project, c.session, SessionRepos{Size: c.size}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, ok := getClaim(t, client, SessionReposClaim(repoSid)); ok {
		t.Error("a refused request still made a claim")
	}
}

// TestRemoveSessionReposDeletesOnlyTheNamedSessions: the named sessions' claims
// go, another session's stays, and a claim already gone is success.
func TestRemoveSessionReposDeletesOnlyTheNamedSessions(t *testing.T) {
	k, client := newKube(t, Config{})
	for _, id := range []string{repoSid, repoOtherSid} {
		if _, err := k.ProvisionSessionRepos(context.Background(), pid, id, SessionRepos{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := k.RemoveSessionRepos(context.Background(), []string{repoSid, "bbbbbbbb-2222-4333-8444-555555555555"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := getClaim(t, client, SessionReposClaim(repoSid)); ok {
		t.Error("the deleted session's claim is still there")
	}
	if _, ok := getClaim(t, client, SessionReposClaim(repoOtherSid)); !ok {
		t.Error("another session's claim was deleted")
	}
	if err := k.RemoveSessionRepos(context.Background(), []string{"../x"}); err == nil || !strings.Contains(err.Error(), "canonical") {
		t.Errorf("a bad id was not refused: %v", err)
	}
}

// TestRemoveExtrasAlsoRemovesTheProjectsSessionWorkspaces: a project delete
// takes every repository workspace of the project's sessions, and none of
// another project's.
func TestRemoveExtrasAlsoRemovesTheProjectsSessionWorkspaces(t *testing.T) {
	k, client := newKube(t, Config{})
	ctx := context.Background()
	if _, err := k.ProvisionSessionRepos(ctx, pid, repoSid, SessionRepos{}); err != nil {
		t.Fatal(err)
	}
	if _, err := k.ProvisionSessionRepos(ctx, otherPid, repoOtherSid, SessionRepos{}); err != nil {
		t.Fatal(err)
	}
	if err := k.RemoveExtras(ctx, pid); err != nil {
		t.Fatal(err)
	}
	if _, ok := getClaim(t, client, SessionReposClaim(repoSid)); ok {
		t.Error("the project's session workspace survived the project")
	}
	if _, ok := getClaim(t, client, SessionReposClaim(repoOtherSid)); !ok {
		t.Error("another project's session workspace was deleted")
	}
}
