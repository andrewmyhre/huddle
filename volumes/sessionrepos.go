package volumes

import (
	"context"
	"errors"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

// A session's repository workspace (IMM-3041): the claim the linked
// repositories are cloned into, mounted at SessionReposPath. It is per
// session, not per project, and it is not one of the project's volumes: it is
// made at the session's first launch, kept across a resume and a restart (so
// unpushed commits survive a pod restart), and deleted with the session. Its
// name is session-<session uuid>-repos and it carries the project, the
// session and volume-kind=repos labels, so deleting a project can find every
// workspace its sessions made.

// SessionLabel is the session id on a repository workspace claim (and on a
// harness pod of the session).
const SessionLabel = "huddle-go/session"

// VolumeKindRepos marks a claim as a session's repository workspace.
const VolumeKindRepos = "repos"

// SessionReposPath is where a session's repository workspace is mounted. A
// repository is cloned to SessionReposPath/<folder>.
const SessionReposPath = "/repos"

// DefaultSessionReposSize is a repository workspace's size when none is
// configured.
const DefaultSessionReposSize = "10Gi"

// SessionReposClaim names the repository workspace claim of session
// sessionID: 8 + 36 + 6 = 50 characters.
func SessionReposClaim(sessionID string) string { return "session-" + sessionID + "-repos" }

// SessionRepos is the storage of one repository workspace. An empty Size is
// DefaultSessionReposSize and an empty Class is the cluster's default class.
type SessionRepos struct {
	Size  string
	Class string
}

// SessionRepoRemover removes repository workspaces; the API's session delete
// needs no more than this.
type SessionRepoRemover interface {
	// RemoveSessionRepos deletes the workspace claim of each session. A claim
	// already gone is success.
	RemoveSessionRepos(ctx context.Context, sessionIDs []string) error
}

// SessionRepoProvisioner makes and removes repository workspaces.
type SessionRepoProvisioner interface {
	// ProvisionSessionRepos creates session sessionID's workspace claim when
	// it is absent. An existing claim is left as it is whatever its size and
	// class (the install setting changes what later sessions get, never a
	// claim that holds a session's work), so a resume always mounts it.
	ProvisionSessionRepos(ctx context.Context, projectID, sessionID string, v SessionRepos) (created bool, err error)
	// RemoveSessionRepos deletes the workspace claim of each session. A claim
	// already gone is success.
	RemoveSessionRepos(ctx context.Context, sessionIDs []string) error
}

var _ SessionRepoProvisioner = (*Kube)(nil)

// ProvisionSessionRepos implements SessionRepoProvisioner. The claim is
// ReadWriteOnce: one pod of the session mounts it at a time.
func (k *Kube) ProvisionSessionRepos(ctx context.Context, projectID, sessionID string, v SessionRepos) (bool, error) {
	if !canonicalUUID.MatchString(projectID) {
		return false, ErrProjectID
	}
	if !canonicalUUID.MatchString(sessionID) {
		return false, errors.New("volumes: session id is not a canonical lowercase uuid")
	}
	// The built-in settings, when there are any, decide a workspace made now
	// (IMM-3151); the caller's v is the fallback for a Kube without them.
	if k.builtin != nil {
		if b, ok := k.builtin(); ok {
			v = b.Repos
		}
	}
	size := strings.TrimSpace(v.Size)
	if size == "" {
		size = DefaultSessionReposSize
	}
	q, err := resource.ParseQuantity(size)
	if err != nil || q.Sign() <= 0 {
		return false, fmt.Errorf("volumes: repository workspace size %q is not a positive quantity", size)
	}
	pvc := k.object(projectID, claim{name: SessionReposClaim(sessionID), accessMode: corev1.ReadWriteOnce, storageClass: strings.TrimSpace(v.Class), size: q})
	pvc.Labels[SessionLabel] = sessionID
	pvc.Labels[VolumeKindLabel] = VolumeKindRepos
	_, err = k.client.CoreV1().PersistentVolumeClaims(k.namespace).Create(ctx, pvc, metav1.CreateOptions{})
	switch {
	case err == nil:
		return true, nil
	case apierrors.IsAlreadyExists(err):
		return false, nil
	}
	return false, fmt.Errorf("create claim %s: %w", pvc.Name, err)
}

// RemoveSessionRepos implements SessionRepoProvisioner.
func (k *Kube) RemoveSessionRepos(ctx context.Context, sessionIDs []string) error {
	pvcs := k.client.CoreV1().PersistentVolumeClaims(k.namespace)
	var errs []error
	for _, id := range sessionIDs {
		if !canonicalUUID.MatchString(id) {
			errs = append(errs, fmt.Errorf("volumes: session id %q is not a canonical lowercase uuid", id))
			continue
		}
		if err := pvcs.Delete(ctx, SessionReposClaim(id), metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("delete claim %s: %w", SessionReposClaim(id), err))
		}
	}
	return errors.Join(errs...)
}

// removeProjectSessionRepos deletes every repository workspace of the
// project's sessions, selected by label: the sessions go with the project's
// row, so nothing else remembers their claims. RemoveExtras calls it.
func (k *Kube) removeProjectSessionRepos(ctx context.Context, projectID string) error {
	sel := labels.SelectorFromSet(labels.Set{ProjectLabel: projectID, VolumeKindLabel: VolumeKindRepos})
	pvcs := k.client.CoreV1().PersistentVolumeClaims(k.namespace)
	list, err := pvcs.List(ctx, metav1.ListOptions{LabelSelector: sel.String()})
	if err != nil {
		return fmt.Errorf("list repository workspace claims: %w", err)
	}
	var errs []error
	for _, p := range list.Items {
		if !strings.HasPrefix(p.Name, "session-") || !strings.HasSuffix(p.Name, "-repos") {
			continue
		}
		if err := pvcs.Delete(ctx, p.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("delete claim %s: %w", p.Name, err))
		}
	}
	return errors.Join(errs...)
}
