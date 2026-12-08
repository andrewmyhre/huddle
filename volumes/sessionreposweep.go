package volumes

import (
	"context"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

// The retention sweep's view of the repository workspaces (IMM-3136): which
// claims exist, how old they are and whether a pod mounts them.

// SessionRepoClaim is one session's repository workspace claim.
type SessionRepoClaim struct {
	// Name is the claim's name, SessionID the session it belongs to.
	Name      string
	SessionID string
	// Created is when the claim was made.
	Created time.Time
	// Mounted is whether a pod that has not finished references the claim:
	// it is then in use, and never deleted.
	Mounted bool
	// Terminating is whether the claim is already being deleted.
	Terminating bool
}

// SessionRepoLister lists repository workspaces for the retention sweep.
type SessionRepoLister interface {
	ListSessionRepoClaims(ctx context.Context) ([]SessionRepoClaim, error)
}

var _ SessionRepoLister = (*Kube)(nil)

// ListSessionRepoClaims implements SessionRepoLister: every repository
// workspace claim of the namespace, with whether a pod mounts it. A pod counts
// when it has not succeeded or failed; every pod of the namespace is looked
// at, not only a session's harness, so no claim in use is ever called unused.
func (k *Kube) ListSessionRepoClaims(ctx context.Context) ([]SessionRepoClaim, error) {
	sel := labels.SelectorFromSet(labels.Set{VolumeKindLabel: VolumeKindRepos})
	list, err := k.client.CoreV1().PersistentVolumeClaims(k.namespace).List(ctx, metav1.ListOptions{LabelSelector: sel.String()})
	if err != nil {
		return nil, fmt.Errorf("list repository workspace claims: %w", err)
	}
	if len(list.Items) == 0 {
		return nil, nil
	}
	pods, err := k.client.CoreV1().Pods(k.namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list pods to find mounted repository workspaces: %w", err)
	}
	mounted := map[string]bool{}
	for _, p := range pods.Items {
		if p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		for _, v := range p.Spec.Volumes {
			if v.PersistentVolumeClaim != nil {
				mounted[v.PersistentVolumeClaim.ClaimName] = true
			}
		}
	}
	out := make([]SessionRepoClaim, 0, len(list.Items))
	for _, p := range list.Items {
		id := p.Labels[SessionLabel]
		if !canonicalUUID.MatchString(id) || p.Name != SessionReposClaim(id) {
			continue
		}
		out = append(out, SessionRepoClaim{
			Name: p.Name, SessionID: id, Created: p.CreationTimestamp.Time,
			Mounted: mounted[p.Name], Terminating: p.DeletionTimestamp != nil,
		})
	}
	return out, nil
}

// IsQuotaExceeded reports whether err is the API server refusing a create
// because a ResourceQuota is spent (Forbidden, "exceeded quota").
func IsQuotaExceeded(err error) bool {
	return err != nil && apierrors.IsForbidden(err) && strings.Contains(err.Error(), "exceeded quota")
}
