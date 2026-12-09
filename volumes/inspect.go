package volumes

import (
	"context"
	"fmt"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

// The storage view (IMM-3153, epic IMM-3148): a read-only listing of the
// claims a project and a session own, with what the cluster says about each:
// class, access modes, requested size, phase, the node its volume is pinned
// to and the pods that mount it. It reads claims, pods and (to learn the pin)
// the bound PersistentVolume; it changes nothing.

// Roles of a claim in the storage view.
const (
	RoleFiles    = "files"
	RoleSessions = "sessions"
	RoleRepos    = "repos"
	RoleVolume   = "volume"
)

// ClaimMount is one pod that mounts a claim.
type ClaimMount struct {
	Pod       string
	SessionID string // the huddle-go/session label; empty when the pod has none
	Phase     string
	Node      string // the node the pod is scheduled on; empty while unscheduled
}

// ClaimInfo is one claim in the storage view.
type ClaimInfo struct {
	Name          string
	Role          string
	StorageClass  string
	AccessModes   []string
	RequestedSize string
	// Phase is the claim's phase: Pending, Bound or Lost. Empty is Pending.
	Phase string
	// PinnedNodes are the nodes the bound volume can only be used from, from
	// the volume's required node affinity; none when it is not node-local.
	PinnedNodes []string
	// PinKnown is false when the claim is bound but its volume could not be
	// read (the API lacks get on persistentvolumes), so the pin is unknown
	// rather than absent.
	PinKnown bool
	Mounts   []ClaimMount
}

// StorageInspector lists the claims behind a project and a session.
type StorageInspector interface {
	// ProjectStorage lists the project's files, sessions and extra volume
	// claims. Claims that do not exist are left out.
	ProjectStorage(ctx context.Context, projectID string) ([]ClaimInfo, error)
	// SessionStorage lists the session's repository claim (when it exists)
	// followed by the project's claims.
	SessionStorage(ctx context.Context, projectID, sessionID string) ([]ClaimInfo, error)
}

var _ StorageInspector = (*Kube)(nil)

// ProjectStorage implements StorageInspector.
func (k *Kube) ProjectStorage(ctx context.Context, projectID string) ([]ClaimInfo, error) {
	if !canonicalUUID.MatchString(projectID) {
		return nil, ErrProjectID
	}
	return k.inspect(ctx, projectID, "")
}

// SessionStorage implements StorageInspector.
func (k *Kube) SessionStorage(ctx context.Context, projectID, sessionID string) ([]ClaimInfo, error) {
	if !canonicalUUID.MatchString(projectID) {
		return nil, ErrProjectID
	}
	if !canonicalUUID.MatchString(sessionID) {
		return nil, fmt.Errorf("volumes: session id %q is not a canonical lowercase uuid", sessionID)
	}
	return k.inspect(ctx, projectID, sessionID)
}

func (k *Kube) inspect(ctx context.Context, projectID, sessionID string) ([]ClaimInfo, error) {
	pvcs := k.client.CoreV1().PersistentVolumeClaims(k.namespace)
	sel := labels.SelectorFromSet(labels.Set{ProjectLabel: projectID}).String()
	list, err := pvcs.List(ctx, metav1.ListOptions{LabelSelector: sel})
	if err != nil {
		return nil, fmt.Errorf("list claims: %w", err)
	}
	extraPrefix := ExtraClaim(projectID, "")
	wantRepos := ""
	if sessionID != "" {
		wantRepos = SessionReposClaim(sessionID)
	}
	var kept []corev1.PersistentVolumeClaim
	roles := map[string]string{}
	for _, p := range list.Items {
		var role string
		switch {
		case p.Name == FilesClaim(projectID):
			role = RoleFiles
		case p.Name == SessionsClaim(projectID):
			role = RoleSessions
		case strings.HasPrefix(p.Name, extraPrefix) && p.Labels[VolumeKindLabel] == VolumeKindExtra:
			role = RoleVolume
		case wantRepos != "" && p.Name == wantRepos:
			role = RoleRepos
		default:
			continue
		}
		roles[p.Name] = role
		kept = append(kept, p)
	}
	rank := map[string]int{RoleRepos: 0, RoleFiles: 1, RoleSessions: 2, RoleVolume: 3}
	sort.Slice(kept, func(i, j int) bool {
		ri, rj := rank[roles[kept[i].Name]], rank[roles[kept[j].Name]]
		if ri != rj {
			return ri < rj
		}
		return kept[i].Name < kept[j].Name
	})
	if len(kept) == 0 {
		return []ClaimInfo{}, nil
	}

	mounts, err := k.mountsByClaim(ctx, projectID)
	if err != nil {
		return nil, err
	}
	// The session route shows the session's own pods only: a caller limited to
	// its own sessions must not learn other sessions' ids or pod names.
	if sessionID != "" {
		for name, ms := range mounts {
			own := ms[:0:0]
			for _, m := range ms {
				if m.SessionID == sessionID {
					own = append(own, m)
				}
			}
			mounts[name] = own
		}
	}
	out := make([]ClaimInfo, 0, len(kept))
	for i := range kept {
		p := &kept[i]
		info := ClaimInfo{
			Name:         p.Name,
			Role:         roles[p.Name],
			AccessModes:  accessModes(p),
			Phase:        string(p.Status.Phase),
			PinKnown:     true,
			Mounts:       mounts[p.Name],
			StorageClass: "",
		}
		if info.Phase == "" {
			info.Phase = string(corev1.ClaimPending)
		}
		if p.Spec.StorageClassName != nil {
			info.StorageClass = *p.Spec.StorageClassName
		}
		if q, ok := p.Spec.Resources.Requests[corev1.ResourceStorage]; ok {
			info.RequestedSize = q.String()
		}
		if info.Mounts == nil {
			info.Mounts = []ClaimMount{}
		}
		if p.Status.Phase == corev1.ClaimBound && p.Spec.VolumeName != "" {
			// Any failure to read the volume leaves the pin unknown; it never
			// fails the whole listing.
			var perr error
			info.PinnedNodes, info.PinKnown, perr = k.pinOf(ctx, p.Spec.VolumeName)
			if perr != nil && k.warn != nil {
				k.warn(p.Spec.VolumeName, perr)
			}
		}
		if info.PinnedNodes == nil {
			info.PinnedNodes = []string{}
		}
		out = append(out, info)
	}
	return out, nil
}

func accessModes(p *corev1.PersistentVolumeClaim) []string {
	out := make([]string, 0, len(p.Spec.AccessModes))
	for _, m := range p.Spec.AccessModes {
		out = append(out, string(m))
	}
	return out
}

// mountsByClaim lists the project's pods and groups them by the claims they
// mount. A pod of the project is one carrying the project label, which every
// harness pod does.
func (k *Kube) mountsByClaim(ctx context.Context, projectID string) (map[string][]ClaimMount, error) {
	sel := labels.SelectorFromSet(labels.Set{ProjectLabel: projectID}).String()
	pods, err := k.client.CoreV1().Pods(k.namespace).List(ctx, metav1.ListOptions{LabelSelector: sel})
	if err != nil {
		return nil, fmt.Errorf("list pods: %w", err)
	}
	out := map[string][]ClaimMount{}
	for _, pod := range pods.Items {
		seen := map[string]bool{}
		for _, v := range pod.Spec.Volumes {
			if v.PersistentVolumeClaim == nil || seen[v.PersistentVolumeClaim.ClaimName] {
				continue
			}
			seen[v.PersistentVolumeClaim.ClaimName] = true
			out[v.PersistentVolumeClaim.ClaimName] = append(out[v.PersistentVolumeClaim.ClaimName], ClaimMount{
				Pod: pod.Name, SessionID: pod.Labels[SessionLabel], Phase: string(pod.Status.Phase), Node: pod.Spec.NodeName,
			})
		}
	}
	for _, ms := range out {
		sort.Slice(ms, func(i, j int) bool { return ms[i].Pod < ms[j].Pod })
	}
	return out, nil
}

// hostnameKey is the node label a node-local volume's affinity names.
const hostnameKey = "kubernetes.io/hostname"

// pinOf reads a bound volume's required node affinity. known is false when
// the API may not read volumes (Forbidden) or the volume is gone, so the view
// says "unknown" instead of claiming the claim is not node-local.
func (k *Kube) pinOf(ctx context.Context, volumeName string) (nodes []string, known bool, err error) {
	pv, err := k.client.CoreV1().PersistentVolumes().Get(ctx, volumeName, metav1.GetOptions{})
	if apierrors.IsForbidden(err) || apierrors.IsNotFound(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("get volume %s: %w", volumeName, err)
	}
	if pv.Spec.NodeAffinity == nil || pv.Spec.NodeAffinity.Required == nil {
		return nil, true, nil
	}
	seen := map[string]bool{}
	for _, term := range pv.Spec.NodeAffinity.Required.NodeSelectorTerms {
		for _, e := range term.MatchExpressions {
			if e.Operator != corev1.NodeSelectorOpIn || e.Key != hostnameKey {
				continue
			}
			for _, v := range e.Values {
				if !seen[v] {
					seen[v] = true
					nodes = append(nodes, v)
				}
			}
		}
	}
	sort.Strings(nodes)
	return nodes, true, nil
}

// SetWarn sets where a failed volume read (other than Forbidden or NotFound)
// is reported; the view shows the pin as unknown either way.
func (k *Kube) SetWarn(f func(volume string, err error)) { k.warn = f }
