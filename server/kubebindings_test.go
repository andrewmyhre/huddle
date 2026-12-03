package server

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"

	"github.com/andrewmyhre/huddle/agentdocs"
)

// countLists counts list calls and records their ResourceVersion options.
func countLists(cs *fake.Clientset, n *atomic.Int32, rv *atomic.Value) {
	cs.PrependReactor("list", "*", func(a ktesting.Action) (bool, runtime.Object, error) {
		n.Add(1)
		if la, ok := a.(ktesting.ListActionImpl); ok {
			rv.Store(la.ListOptions.ResourceVersion)
		}
		return false, nil, nil
	})
}

// TestKubeBindingReaderCache (IMM-2963): a second call within the TTL makes no
// list (the fake counts them), the lists ask the API server's cache
// (ResourceVersion "0"), and after the TTL it lists again and sees the change.
// Kills: no cache, a cache that never expires, a missing ResourceVersion.
func TestKubeBindingReaderCache(t *testing.T) {
	cs := fake.NewClientset(rb("m", "b1", "ClusterRole", "view", sa("agents", "proj-p1")))
	var n atomic.Int32
	var rv atomic.Value
	countLists(cs, &n, &rv)
	now := time.Unix(1000, 0)
	r := NewKubeBindingReader(cs)
	r.now = func() time.Time { return now }
	ctx := context.Background()
	got, err := r.Bindings(ctx, "agents", "proj-p1")
	if err != nil || len(got) != 1 || n.Load() != 2 {
		t.Fatalf("first read: %+v, %v, %d lists, want 1 binding and 2 lists", got, err, n.Load())
	}
	if rv.Load() != "0" {
		t.Errorf("lists used ResourceVersion %v, want \"0\"", rv.Load())
	}
	// A different account shares the same read.
	if _, err := r.Bindings(ctx, "agents", "proj-p2"); err != nil || n.Load() != 2 {
		t.Fatalf("second account within the TTL: %v, %d lists, want still 2", err, n.Load())
	}
	if _, err := cs.RbacV1().RoleBindings("m").Create(ctx, rb("m", "b2", "ClusterRole", "edit", sa("agents", "proj-p1")), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	n.Store(0)
	now = now.Add(kubeBindingsTTL - time.Second)
	if got, _ := r.Bindings(ctx, "agents", "proj-p1"); len(got) != 1 || n.Load() != 0 {
		t.Errorf("just inside the TTL: %d bindings, %d lists, want 1 and 0", len(got), n.Load())
	}
	now = now.Add(2 * time.Second)
	got, err = r.Bindings(ctx, "agents", "proj-p1")
	if err != nil || len(got) != 2 || n.Load() != 2 {
		t.Errorf("after the TTL: %+v, %v, %d lists, want 2 bindings and 2 lists", got, err, n.Load())
	}
}

// A read slower than the timeout returns promptly with an error (so the launch
// says "could not be read"), and a stale cached read is served instead when
// there is one. Kills: no timeout, a timeout that blocks on the call, no stale
// fallback, a stale fallback that is never used.
func TestKubeBindingReaderSlowAPI(t *testing.T) {
	cs := fake.NewClientset()
	release := make(chan struct{})
	cs.PrependReactor("list", "*", func(ktesting.Action) (bool, runtime.Object, error) {
		<-release
		return false, nil, nil
	})
	t.Cleanup(func() { close(release) })
	now := time.Unix(1000, 0)
	r := NewKubeBindingReader(cs)
	r.now = func() time.Time { return now }
	r.timeout = 50 * time.Millisecond
	ctx := context.Background()

	start := time.Now()
	if _, err := r.Bindings(ctx, "agents", "proj-p1"); err == nil {
		t.Fatal("a slow API with no cache returned no error")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("took %s, want about the 50ms timeout", d)
	}

	// With an expired cached read, the stale one is served.
	r.cached = []bindingRow{{namespace: "m", name: "b1", roleKind: "ClusterRole", roleName: "view", subjects: []rbacv1.Subject{sa("agents", "proj-p1")}}}
	r.have, r.fetched = true, now
	now = now.Add(time.Hour)
	start = time.Now()
	got, err := r.Bindings(ctx, "agents", "proj-p1")
	if err != nil || len(got) != 1 {
		t.Errorf("slow API with a stale cache: %+v, %v, want the stale binding and no error", got, err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("stale fallback took %s", d)
	}
}

// The default timeout is the tightened 3s and the TTL about a minute.
func TestKubeBindingReaderDefaults(t *testing.T) {
	r := NewKubeBindingReader(fake.NewClientset())
	if r.timeout != 3*time.Second || r.ttl != 60*time.Second {
		t.Errorf("timeout %s ttl %s, want 3s and 60s", r.timeout, r.ttl)
	}
}

func rb(ns, name, kind, role string, subs ...rbacv1.Subject) *rbacv1.RoleBinding {
	return &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}, RoleRef: rbacv1.RoleRef{Kind: kind, Name: role}, Subjects: subs}
}

func sa(ns, name string) rbacv1.Subject {
	return rbacv1.Subject{Kind: rbacv1.ServiceAccountKind, Namespace: ns, Name: name}
}

func grp(name string) rbacv1.Subject { return rbacv1.Subject{Kind: rbacv1.GroupKind, Name: name} }

// TestKubeBindingReaderSeveralBindings (IMM-2963): the reader returns the
// bindings that name the account (RoleBinding and ClusterRoleBinding), the
// ones that name its namespace's ServiceAccount group and the all-accounts
// group, and none for another account of the same name in another namespace,
// another account in the same one, a user, or system:authenticated. Each
// non-match is a mutant: matching on name alone, ignoring the namespace, taking
// every Group.
func TestKubeBindingReaderSeveralBindings(t *testing.T) {
	cs := fake.NewClientset(
		rb("media", "proj-media-agent-admin", "ClusterRole", "admin", sa("agents", "proj-p1")),
		rb("apps", "two", "Role", "deployer", sa("agents", "proj-p1"), sa("agents", "other")),
		rb("lab", "group-ns", "ClusterRole", "view", grp("system:serviceaccounts:agents")),
		rb("lab", "group-all", "ClusterRole", "view", grp("system:serviceaccounts")),
		rb("lab", "group-both", "ClusterRole", "edit", grp("system:serviceaccounts"), grp("system:serviceaccounts:agents")),
		rb("lab", "wrong-ns", "ClusterRole", "admin", sa("elsewhere", "proj-p1")),
		rb("lab", "wrong-name", "ClusterRole", "admin", sa("agents", "proj-p2")),
		rb("lab", "other-group", "ClusterRole", "admin", grp("system:serviceaccounts:elsewhere"), grp("system:authenticated")),
		rb("lab", "a-user", "ClusterRole", "admin", rbacv1.Subject{Kind: rbacv1.UserKind, Name: "proj-p1"}),
		&rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "everywhere"}, RoleRef: rbacv1.RoleRef{Kind: "ClusterRole", Name: "view"}, Subjects: []rbacv1.Subject{sa("agents", "proj-p1")}},
		&rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "not-ours"}, RoleRef: rbacv1.RoleRef{Kind: "ClusterRole", Name: "cluster-admin"}, Subjects: []rbacv1.Subject{sa("agents", "other")}},
	)
	got, err := NewKubeBindingReader(cs).Bindings(context.Background(), "agents", "proj-p1")
	if err != nil {
		t.Fatal(err)
	}
	want := []agentdocs.KubeBinding{
		{Role: "ClusterRole/view", Binding: "everywhere"},
		{Namespace: "apps", Role: "Role/deployer", Binding: "two"},
		{Namespace: "lab", Role: "ClusterRole/edit", Binding: "group-both via group system:serviceaccounts"},
		{Namespace: "lab", Role: "ClusterRole/view", Binding: "group-all via group system:serviceaccounts"},
		{Namespace: "lab", Role: "ClusterRole/view", Binding: "group-ns via group system:serviceaccounts:agents"},
		{Namespace: "media", Role: "ClusterRole/admin", Binding: "proj-media-agent-admin"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d bindings, want %d:\n%+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("binding %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// No binding at all is an empty list and no error; an API error is an error
// (so the launch says "could not be read" and never "none bound").
func TestKubeBindingReaderNoneAndError(t *testing.T) {
	got, err := NewKubeBindingReader(fake.NewClientset()).Bindings(context.Background(), "agents", "proj-p1")
	if err != nil || len(got) != 0 {
		t.Errorf("no bindings: %+v, %v", got, err)
	}
	for _, res := range []string{"rolebindings", "clusterrolebindings"} {
		cs := fake.NewClientset()
		cs.PrependReactor("list", res, func(ktesting.Action) (bool, runtime.Object, error) {
			return true, nil, errors.New("forbidden")
		})
		if _, err := NewKubeBindingReader(cs).Bindings(context.Background(), "agents", "proj-p1"); err == nil || !strings.Contains(err.Error(), res) {
			t.Errorf("a refused list of %s gave %v", res, err)
		}
	}
}

// The reader makes two list calls, on rolebindings and clusterrolebindings,
// and touches nothing else: no Secret, no get, no write.
func TestKubeBindingReaderOnlyListsBindings(t *testing.T) {
	cs := fake.NewClientset(rb("m", "b", "ClusterRole", "view", sa("agents", "proj-p1")))
	if _, err := NewKubeBindingReader(cs).Bindings(context.Background(), "agents", "proj-p1"); err != nil {
		t.Fatal(err)
	}
	acts := cs.Actions()
	if len(acts) != 2 {
		t.Fatalf("%d API calls, want 2: %v", len(acts), acts)
	}
	for _, a := range acts {
		if a.GetVerb() != "list" || (a.GetResource().Resource != "rolebindings" && a.GetResource().Resource != "clusterrolebindings") {
			t.Errorf("unexpected call %s %s", a.GetVerb(), a.GetResource().Resource)
		}
	}
}

// TestSessionContextListsTheRoles (IMM-2963): a launch under the Kubernetes
// runtime with several bindings puts every namespace and role in session.md,
// for the create and again for a resume; a launch whose read fails still
// starts and says the roles could not be read; a launch with no bindings says
// none bound; and no token value is anywhere in it.
func TestSessionContextListsTheRoles(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.api.WithKubeNamespace("huddle-go-agents")
	var gotNS, gotSA string
	rig.api.WithKubeBindings(func(_ context.Context, ns, name string) ([]agentdocs.KubeBinding, error) {
		gotNS, gotSA = ns, name
		return []agentdocs.KubeBinding{
			{Namespace: "media", Role: "ClusterRole/admin", Binding: "proj-media-agent-admin"},
			{Namespace: "apps", Role: "ClusterRole/view", Binding: "v"},
		}, nil
	}, true)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	got := rig.launcher.all()[0].spec.Env[SessionContextEnv]
	for _, want := range []string{
		"    - namespace apps: ClusterRole/view (RoleBinding v)\n    - namespace media: ClusterRole/admin (RoleBinding proj-media-agent-admin)\n",
		"The API server is allowed by your network policy.",
		"name: proj-" + rig.project + ", namespace: huddle-go-agents.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("session.md lacks %q:\n%s", want, got)
		}
	}
	if gotNS != "huddle-go-agents" || gotSA != "proj-"+rig.project {
		t.Errorf("the reader was asked for %s/%s", gotNS, gotSA)
	}
	if strings.Contains(got, "eyJ") || strings.Contains(got, "Bearer") {
		t.Errorf("a token-like value is in session.md:\n%s", got)
	}
}

func TestSessionContextRolesUnreadableAndNone(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		read func(context.Context, string, string) ([]agentdocs.KubeBinding, error)
		want string
		not  string
	}{
		"read fails": {func(context.Context, string, string) ([]agentdocs.KubeBinding, error) {
			return nil, errors.New("forbidden")
		}, "Roles: could not be read at launch", "none bound"},
		"no reader":  {nil, "Roles: could not be read at launch", "none bound"},
		"none bound": {func(context.Context, string, string) ([]agentdocs.KubeBinding, error) { return nil, nil }, "Roles: none bound", "could not be read"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newConvAPIRig(t, nil)
			rig.api.WithKubeNamespace("huddle-go-agents")
			if tc.read != nil {
				rig.api.WithKubeBindings(tc.read, false)
			}
			c := rig.create(t, "hi")
			rig.waitTurns(t, c.ID, 1)
			got := rig.launcher.all()[0].spec.Env[SessionContextEnv]
			if !strings.Contains(got, tc.want) || strings.Contains(got, tc.not) {
				t.Errorf("session.md:\n%s", got)
			}
			if !strings.Contains(got, "no API server egress rule configured") {
				t.Errorf("without the rule the file must warn:\n%s", got)
			}
		})
	}
}

// A launch with no Kubernetes namespace (the local runtime) never calls the
// reader and says none.
func TestSessionContextNoKubernetesNeverReadsBindings(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	called := false
	rig.api.WithKubeBindings(func(context.Context, string, string) ([]agentdocs.KubeBinding, error) {
		called = true
		return nil, nil
	}, true)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	got := rig.launcher.all()[0].spec.Env[SessionContextEnv]
	if called || !strings.Contains(got, "Kubernetes access: none.") || strings.Contains(got, "kubectl") {
		t.Errorf("called=%v session.md:\n%s", called, got)
	}
}
