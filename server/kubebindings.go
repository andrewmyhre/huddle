package server

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/andrewmyhre/huddle/agentdocs"
)

// kubeBindingsTimeout bounds the two list calls a launch makes (IMM-2963), and
// kubeBindingsTTL is how long one read is reused by every launch and network
// refresh. A read slower than the timeout never holds a launch.
const (
	kubeBindingsTimeout = 3 * time.Second
	kubeBindingsTTL     = 60 * time.Second
)

// KubeBindingReader reads which roles a project's ServiceAccount holds, from
// the RoleBindings and ClusterRoleBindings of the cluster, so session.md can
// name them (IMM-2963). It needs list on both kinds (deploy/*/api-kubebindings-rbac.yaml)
// and reads names only: no Secret, and no token. One read of the whole lists is
// cached for kubeBindingsTTL and shared by every account; on a timeout or an
// error it serves a stale read if it has one and fails otherwise, so the
// caller says "could not be read" and the launch goes on.
type KubeBindingReader struct {
	client  kubernetes.Interface
	timeout time.Duration
	ttl     time.Duration
	now     func() time.Time

	mu      sync.Mutex
	cached  []bindingRow
	fetched time.Time
	have    bool
}

// bindingRow is one binding reduced to what the matcher needs.
type bindingRow struct {
	namespace, name string // namespace is "" for a ClusterRoleBinding
	subjects        []rbacv1.Subject
	// roleKind and roleName are the RoleRef's two parts.
	roleKind, roleName string
	// argo: the binding carries an ArgoCD instance label or tracking-id
	// annotation (IMM-2964). Only that fact is kept from the metadata.
	argo bool
}

// Labels and annotations by which ArgoCD marks what it applies. Which one it
// writes depends on the install's tracking method (label or annotation).
const (
	argoInstanceLabel      = "argocd.argoproj.io/instance"
	argoTrackingAnnotation = "argocd.argoproj.io/tracking-id"
)

func argoManaged(m metav1.ObjectMeta) bool {
	return m.Labels[argoInstanceLabel] != "" || m.Annotations[argoTrackingAnnotation] != ""
}

// KubeGrant is one binding that gives a project's ServiceAccount a role
// (IMM-2964): where, which role, which binding, how the account is named in it
// and whether ArgoCD manages the binding. Namespace is empty for a
// ClusterRoleBinding (the role applies cluster-wide).
type KubeGrant struct {
	Namespace   string `json:"namespace" doc:"The namespace the role applies in. Empty for a ClusterRoleBinding, which applies cluster-wide."`
	ClusterWide bool   `json:"cluster_wide" doc:"True for a ClusterRoleBinding: the role applies in every namespace."`
	RoleKind    string `json:"role_kind" doc:"Role or ClusterRole."`
	RoleName    string `json:"role_name" doc:"The role's name, for example view."`
	BindingKind string `json:"binding_kind" doc:"RoleBinding or ClusterRoleBinding."`
	Binding     string `json:"binding" doc:"The binding's name."`
	ViaGroup    string `json:"via_group" doc:"The ServiceAccount group (system:serviceaccounts or system:serviceaccounts:<namespace>) the binding names, when it does not name the account itself. Empty when the account is named."`
	ArgoCD      bool   `json:"argocd_managed" doc:"True when the binding carries an ArgoCD instance label or tracking-id annotation, so it is applied from a GitOps source and a change to it belongs in a pull request there."`
}

// NewKubeBindingReader is the reader over client.
func NewKubeBindingReader(client kubernetes.Interface) *KubeBindingReader {
	return &KubeBindingReader{client: client, timeout: kubeBindingsTimeout, ttl: kubeBindingsTTL, now: time.Now}
}

// Bindings are the roles bound to the ServiceAccount name in namespace ns:
// bindings that name it, and bindings that name the groups it belongs to
// (system:serviceaccounts and system:serviceaccounts:<ns>). A binding to
// system:authenticated is left out: every account has it, and the project's
// own roles are what the agent needs. An error means nothing was read and
// there was no earlier read to fall back on.
func (r *KubeBindingReader) Bindings(ctx context.Context, ns, name string) ([]agentdocs.KubeBinding, error) {
	grants, err := r.Grants(ctx, ns, name)
	if err != nil {
		return nil, err
	}
	var out []agentdocs.KubeBinding
	for _, g := range grants {
		via := ""
		if g.ViaGroup != "" {
			via = " via group " + g.ViaGroup
		}
		out = append(out, agentdocs.KubeBinding{Namespace: g.Namespace, Role: g.RoleKind + "/" + g.RoleName, Binding: g.Binding + via})
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		if a.Role != b.Role {
			return a.Role < b.Role
		}
		return a.Binding < b.Binding
	})
	return out, nil
}

// Grants are the bindings that give the account its roles, from the same
// cached read as Bindings, with what the Kubernetes tab shows (IMM-2964).
// Ordered by namespace (cluster-wide first), role, then binding.
func (r *KubeBindingReader) Grants(ctx context.Context, ns, name string) ([]KubeGrant, error) {
	rows, err := r.rows(ctx)
	if err != nil {
		return nil, err
	}
	var out []KubeGrant
	for _, b := range rows {
		via, ok := subjectVia(b.subjects, ns, name)
		if !ok {
			continue
		}
		kind := "RoleBinding"
		if b.namespace == "" {
			kind = "ClusterRoleBinding"
		}
		out = append(out, KubeGrant{Namespace: b.namespace, ClusterWide: b.namespace == "", RoleKind: b.roleKind, RoleName: b.roleName,
			BindingKind: kind, Binding: b.name, ViaGroup: via, ArgoCD: b.argo})
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		if a.RoleKind != b.RoleKind {
			return a.RoleKind < b.RoleKind
		}
		if a.RoleName != b.RoleName {
			return a.RoleName < b.RoleName
		}
		return a.Binding < b.Binding
	})
	return out, nil
}

// rows is the cached read, refreshed when older than the TTL.
func (r *KubeBindingReader) rows(ctx context.Context) ([]bindingRow, error) {
	r.mu.Lock()
	if r.have && r.now().Sub(r.fetched) < r.ttl {
		rows := r.cached
		r.mu.Unlock()
		return rows, nil
	}
	r.mu.Unlock()
	rows, err := r.fetch(ctx)
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		if r.have {
			return r.cached, nil
		}
		return nil, err
	}
	r.cached, r.fetched, r.have = rows, r.now(), true
	return rows, nil
}

// fetch lists both kinds from the API server's cache (ResourceVersion "0"),
// abandoning the call when the timeout passes: the client-go call is made in
// its own goroutine so a slow server cannot hold the caller.
func (r *KubeBindingReader) fetch(ctx context.Context) ([]bindingRow, error) {
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	type result struct {
		rows []bindingRow
		err  error
	}
	done := make(chan result, 1)
	go func() {
		opts := metav1.ListOptions{ResourceVersion: "0"}
		rbs, err := r.client.RbacV1().RoleBindings(metav1.NamespaceAll).List(ctx, opts)
		if err != nil {
			done <- result{err: fmt.Errorf("list rolebindings: %w", err)}
			return
		}
		crbs, err := r.client.RbacV1().ClusterRoleBindings().List(ctx, opts)
		if err != nil {
			done <- result{err: fmt.Errorf("list clusterrolebindings: %w", err)}
			return
		}
		var rows []bindingRow
		for _, b := range rbs.Items {
			rows = append(rows, bindingRow{b.Namespace, b.Name, b.Subjects, b.RoleRef.Kind, b.RoleRef.Name, argoManaged(b.ObjectMeta)})
		}
		for _, b := range crbs.Items {
			rows = append(rows, bindingRow{"", b.Name, b.Subjects, b.RoleRef.Kind, b.RoleRef.Name, argoManaged(b.ObjectMeta)})
		}
		done <- result{rows: rows}
	}()
	select {
	case res := <-done:
		return res.rows, res.err
	case <-ctx.Done():
		return nil, fmt.Errorf("list role bindings: %w", ctx.Err())
	}
}

// subjectVia reports whether subjects include the account, and how: "" when
// named directly, the group's name through a ServiceAccount group.
func subjectVia(subjects []rbacv1.Subject, ns, name string) (string, bool) {
	via, found := "", false
	for _, s := range subjects {
		switch {
		case s.Kind == rbacv1.ServiceAccountKind && s.Name == name && s.Namespace == ns:
			return "", true
		case s.Kind == rbacv1.GroupKind && !found && (s.Name == "system:serviceaccounts" || s.Name == "system:serviceaccounts:"+ns):
			via, found = s.Name, true
		}
	}
	return via, found
}
