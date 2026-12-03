package volumes

import (
	"context"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// A Claude subscription's auth volume (IMM-2956, epic IMM-2955). Huddle never
// stores a subscription's credential in its database: Claude Code writes and
// refreshes it, and only it, inside claude-auth-<subscription id>. Each
// subscription has its own volume, named by ClaudeAuthVolumeName, in the API's
// namespace, labelled app.kubernetes.io/part-of: huddle-go and
// huddle-go/claude-subscription: <id>.
//
// The credential must die with the subscription, so the volume's class must
// have the reclaim policy Delete: DefaultClaudeAuthStorageClass is longhorn
// (a CSI class, reclaim policy Delete), so the PV is deleted with its claim. A
// Retain class (nfs, replicated) keeps .credentials.json after the claim is
// gone, so CheckClaudeAuthClass refuses one at startup.
//
// The volume is ReadWriteMany (IMM-2969). It was local-path (IMM-2956), whose
// PV is pinned to the node the login pod ran on; a session pod must also mount
// its project's sessions volume, which sits on another node, so no node could
// mount both and the pod never scheduled. Longhorn RWX is served by a
// share-manager over NFSv4, so any node can mount it, concurrent sessions in
// different projects share one credential file, and the server-side rename and
// mkdir the CLI uses for .credentials.json and its lock directory stay atomic.
// Longhorn binds Immediate, so the claim is provisioned at create and never
// waits for a first consumer.
//
// A claim made under the old local-path class is not changed in place: a
// mismatch is ErrClaimMismatch, and the subscription must be deleted and added
// again (huddle-go data is disposable).
//
// File ownership (uid and fsGroup) between the login pod and the session pods
// is not verified here: IMM-2961 and IMM-2958 must run both as the same uid
// and set the same fsGroup, and prove the session pod can read and refresh
// what the login pod wrote.
//
// Volumes are never copied or snapshotted. A restored copy holds a refresh
// token Claude Code has since rotated, and using it burns the whole refresh
// chain: the subscription then needs a new login.

// ClaudeSubscriptionLabel's value is the subscription id.
const ClaudeSubscriptionLabel = "huddle-go/claude-subscription"

// DefaultClaudeAuthStorageClass is a claude-auth claim's class when none is
// configured: longhorn, reclaim policy Delete.
const DefaultClaudeAuthStorageClass = "longhorn"

// DefaultClaudeAuthSize is a claude-auth claim's size when none is configured:
// the credential is a few kilobytes, and the claim holds nothing else.
const DefaultClaudeAuthSize = "64Mi"

// ErrReclaimRetain is CheckClaudeAuthClass's answer for a class whose reclaim
// policy is not Delete: deleting a subscription would leave its credential on
// disk. ErrClassUnverified means the class could not be read (no permission to
// read StorageClasses), so the policy is unknown: the caller warns.
var (
	ErrReclaimRetain   = errors.New("volumes: the claude-auth storage class does not delete its volumes with their claims")
	ErrClassUnverified = errors.New("volumes: cannot read the claude-auth storage class")
)

// ErrSubscriptionID refuses an id that is not a canonical lowercase uuid.
var ErrSubscriptionID = errors.New("volumes: subscription id is not a canonical lowercase uuid")

// ClaudeAuthProvisioner creates and removes a subscription's auth volume. Both
// calls are idempotent: a claim that already exists counts as provisioned, and
// one that is already gone counts as removed.
type ClaudeAuthProvisioner interface {
	ProvisionClaudeAuth(ctx context.Context, subscriptionID string) error
	RemoveClaudeAuth(ctx context.Context, subscriptionID string) error
}

// ClaudeAuthVolumeName is the name of subscription subscriptionID's volume:
// claude-auth-<id>. With a 36-character uuid it is 48 characters, inside the
// 63 of a DNS label. The name is also what the claim, the pod's volume and
// server.OpenSubscription call it.
func ClaudeAuthVolumeName(subscriptionID string) string {
	return "claude-auth-" + subscriptionID
}

// ValidSubscriptionID reports whether id is a canonical lowercase uuid, the
// only form a volume name is made from.
func ValidSubscriptionID(id string) bool { return canonicalUUID.MatchString(id) }

var _ ClaudeAuthProvisioner = (*Kube)(nil)

// ProvisionClaudeAuth creates the subscription's volume. An existing claim of
// the same name is success only if its access mode and storage class are the
// configured ones; otherwise the error wraps ErrClaimMismatch and the claim is
// left as it is.
func (k *Kube) ProvisionClaudeAuth(ctx context.Context, subscriptionID string) error {
	if !canonicalUUID.MatchString(subscriptionID) {
		return ErrSubscriptionID
	}
	c := k.claudeAuth
	c.name = ClaudeAuthVolumeName(subscriptionID)
	pvc := k.object(subscriptionID, c)
	delete(pvc.Labels, ProjectLabel)
	pvc.Labels[ClaudeSubscriptionLabel] = subscriptionID
	_, err := k.client.CoreV1().PersistentVolumeClaims(k.namespace).Create(ctx, pvc, metav1.CreateOptions{})
	if err == nil {
		return nil
	}
	if !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("create claim %s: %w", c.name, err)
	}
	return k.checkFiles(ctx, c)
}

// RemoveClaudeAuth deletes the subscription's volume. A claim that is already
// gone is success, and one still mounted by a pod stays Terminating until the
// pod lets go (the pvc-protection finalizer), which is success too.
func (k *Kube) RemoveClaudeAuth(ctx context.Context, subscriptionID string) error {
	if !canonicalUUID.MatchString(subscriptionID) {
		return ErrSubscriptionID
	}
	name := ClaudeAuthVolumeName(subscriptionID)
	err := k.client.CoreV1().PersistentVolumeClaims(k.namespace).Delete(ctx, name, metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete claim %s: %w", name, err)
	}
	return nil
}

// CheckClaudeAuthClass reads the claude-auth storage class and refuses one
// whose reclaim policy is not Delete (ErrReclaimRetain, naming the class). A
// class that does not exist is an error too. A read that fails otherwise (for
// instance no permission to get StorageClasses) is ErrClassUnverified: the
// policy is unknown, and the caller says so.
func (k *Kube) CheckClaudeAuthClass(ctx context.Context) error {
	name := k.claudeAuth.storageClass
	sc, err := k.client.StorageV1().StorageClasses().Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return fmt.Errorf("volumes: the claude-auth storage class %q does not exist", name)
	}
	if err != nil {
		return fmt.Errorf("%w %q: %v", ErrClassUnverified, name, err)
	}
	// An unset policy is Delete: the API server fills it in on create.
	if sc.ReclaimPolicy != nil && *sc.ReclaimPolicy != corev1.PersistentVolumeReclaimDelete {
		return fmt.Errorf("%w: %q has reclaim policy %s; deleting a subscription would leave its credential on disk. Use a class with reclaim policy Delete (longhorn)", ErrReclaimRetain, name, *sc.ReclaimPolicy)
	}
	return nil
}
