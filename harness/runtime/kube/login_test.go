// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package kube

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/andrewmyhre/huddle/egress"
	"github.com/andrewmyhre/huddle/harness/runtime"
)

const subscription = "5d0c7a1e-1c2b-4a52-8a43-aa1d2e7c9b77"

func loginSpec(action string) runtime.Spec {
	return runtime.Spec{
		HarnessKind: "claude-agent-sdk",
		Image:       image,
		LaunchKind:  runtime.LaunchKindClaudeLogin,
		Login:       &runtime.LoginSpec{SubscriptionID: subscription, AuthClaim: "claude-auth-" + subscription, Action: action},
	}
}

func loginObjects(t *testing.T, cs *fake.Clientset) (pod *corev1.Pod, present [3]bool) {
	t.Helper()
	name := LoginObjectName(subscription)
	ctx := context.Background()
	p, perr := cs.CoreV1().Pods(ns).Get(ctx, name, metav1.GetOptions{})
	_, serr := cs.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
	_, nerr := cs.NetworkingV1().NetworkPolicies(ns).Get(ctx, name, metav1.GetOptions{})
	for i, err := range []error{perr, serr, nerr} {
		if err != nil && !apierrors.IsNotFound(err) {
			t.Fatal(err)
		}
		present[i] = err == nil
	}
	if perr == nil {
		pod = p
	}
	return pod, present
}

// The login pod's env is exactly the fixed set: the throwaway config dir and
// home, the secure storage at the auth mount, BROWSER=/bin/false, the mode
// and the action. Nothing of a provider: no ANTHROPIC_* and no
// CLAUDE_CODE_OAUTH_TOKEN, in the env or the Secret.
func TestLoginPodEnv(t *testing.T) {
	d, _, _ := newDriver(t)
	pod := d.Pod(launch, loginSpec(runtime.LoginActionLogin), dial())
	c := pod.Spec.Containers[0]
	got := map[string]string{}
	for _, e := range c.Env {
		if e.ValueFrom != nil {
			t.Errorf("env %s takes a value from elsewhere", e.Name)
		}
		got[e.Name] = e.Value
	}
	want := map[string]string{
		"HUDDLE_HUB_ADDR":                 dial().Addr,
		"HUDDLE_LAUNCH_ID":                launch,
		"HUDDLE_HARNESS_MODE":             "login",
		"HUDDLE_LOGIN_ACTION":             "login",
		"CLAUDE_CONFIG_DIR":               "/login/config",
		"HOME":                            "/login/home",
		"CLAUDE_SECURESTORAGE_CONFIG_DIR": "/huddle/auth/claude",
		"BROWSER":                         "/bin/false",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("login env = %v\nwant %v", got, want)
	}
	if a := d.Pod(launch, loginSpec(runtime.LoginActionLogout), dial()).Spec.Containers[0].Env; !slicesHasEnv(a, "HUDDLE_LOGIN_ACTION", "logout") {
		t.Errorf("logout pod env = %v, want HUDDLE_LOGIN_ACTION=logout", a)
	}
	sec := d.Secret(launch, loginSpec(runtime.LoginActionLogin), dial())
	if len(sec.Data) != 1 || string(sec.Data["HUDDLE_HUB_TOKEN"]) != token {
		t.Errorf("login secret keys = %d, want only the hub token", len(sec.Data))
	}
	if sec.Name != LoginObjectName(subscription) || c.EnvFrom[0].SecretRef.Name != sec.Name {
		t.Errorf("secret %s, envFrom %s, want both %s", sec.Name, c.EnvFrom[0].SecretRef.Name, LoginObjectName(subscription))
	}
}

func slicesHasEnv(env []corev1.EnvVar, name, value string) bool {
	for _, e := range env {
		if e.Name == name {
			return e.Value == value
		}
	}
	return false
}

// The login pod mounts the subscription's claim at the auth mount, a
// throwaway emptyDir for the config dir and home, and /tmp; no project claim
// and no token volume. It runs as the default account, is capped at ten
// minutes, and carries the subscription in its labels.
func TestLoginPodShape(t *testing.T) {
	d, _, _ := newDriver(t)
	pod := d.Pod(launch, loginSpec(runtime.LoginActionLogin), dial())
	vols := map[string]corev1.VolumeSource{}
	for _, v := range pod.Spec.Volumes {
		vols[v.Name] = v.VolumeSource
	}
	if len(vols) != 3 {
		t.Errorf("volumes = %d, want auth, login and tmp", len(vols))
	}
	if c := vols["auth"].PersistentVolumeClaim; c == nil || c.ClaimName != "claude-auth-"+subscription {
		t.Errorf("auth volume = %+v, want claim claude-auth-<subscription>", vols["auth"])
	}
	if vols["login"].EmptyDir == nil || vols["login"].EmptyDir.SizeLimit.String() != LoginScratchSize {
		t.Errorf("login volume = %+v, want a %s emptyDir", vols["login"], LoginScratchSize)
	}
	if vols["tmp"].EmptyDir == nil || vols["tmp"].EmptyDir.Medium != corev1.StorageMediumMemory {
		t.Errorf("tmp volume = %+v", vols["tmp"])
	}
	mounts := map[string]string{}
	for _, m := range pod.Spec.Containers[0].VolumeMounts {
		mounts[m.Name] = m.MountPath
	}
	if want := map[string]string{"auth": "/huddle/auth/claude", "login": "/login", "tmp": "/tmp"}; !reflect.DeepEqual(mounts, want) {
		t.Errorf("mounts = %v, want %v", mounts, want)
	}
	if pod.Spec.ActiveDeadlineSeconds == nil || *pod.Spec.ActiveDeadlineSeconds != 600 {
		t.Errorf("activeDeadlineSeconds = %v, want 600", pod.Spec.ActiveDeadlineSeconds)
	}
	if pod.Spec.ServiceAccountName != "" || pod.Spec.AutomountServiceAccountToken == nil || *pod.Spec.AutomountServiceAccountToken {
		t.Errorf("service account %q automount %v, want the default account and no token", pod.Spec.ServiceAccountName, pod.Spec.AutomountServiceAccountToken)
	}
	if pod.Name != LoginObjectName(subscription) || !strings.HasPrefix(pod.Name, "harness-") || len(pod.Name) != len("harness-")+20 {
		t.Errorf("pod name %q", pod.Name)
	}
	if pod.Labels[LoginLabel] != subscription || pod.Labels[ProjectLabel] != subscription || pod.Labels[LaunchLabel] != strings.TrimPrefix(pod.Name, "harness-") {
		t.Errorf("labels = %v", pod.Labels)
	}
	if pod.Annotations[LaunchIDAnnotation] != launch {
		t.Errorf("launch annotation = %q", pod.Annotations[LaunchIDAnnotation])
	}
	sc := pod.Spec.Containers[0].SecurityContext
	if sc == nil || sc.ReadOnlyRootFilesystem == nil || !*sc.ReadOnlyRootFilesystem || sc.AllowPrivilegeEscalation == nil || *sc.AllowPrivilegeEscalation {
		t.Errorf("container security = %+v", sc)
	}
}

// The login policy selects only the login pod and allows DNS, the hub and
// the internet rule, nothing else: no provider block and no apiserver.
func TestLoginNetworkPolicy(t *testing.T) {
	d, _, _ := newDriver(t)
	np := d.NetworkPolicy(launch, loginSpec(runtime.LoginActionLogin))
	if np.Name != LoginObjectName(subscription) || np.Spec.PodSelector.MatchLabels[LaunchLabel] != strings.TrimPrefix(np.Name, "harness-") || len(np.Spec.PodSelector.MatchLabels) != 1 {
		t.Errorf("policy %s selects %v", np.Name, np.Spec.PodSelector.MatchLabels)
	}
	if len(np.Spec.Ingress) != 0 {
		t.Errorf("ingress = %v", np.Spec.Ingress)
	}
	if len(np.Spec.Egress) != 3 {
		t.Fatalf("egress rules = %d, want DNS, hub and internet", len(np.Spec.Egress))
	}
	if np.Spec.Egress[0].Ports[0].Port.IntValue() != 53 || np.Spec.Egress[1].Ports[0].Port.IntValue() != 9090 {
		t.Errorf("first two rules = %+v", np.Spec.Egress[:2])
	}
	if !reflect.DeepEqual(np.Spec.Egress[2], InternetRules()[0]) || np.Spec.Egress[2].To[0].IPBlock.CIDR != egress.InternetCIDRV4 {
		t.Errorf("third rule = %+v, want the internet rule", np.Spec.Egress[2])
	}
}

// Start makes the pod, policy and Secret under the subscription's name, and
// a second login of the same subscription is refused with ErrLoginBusy while
// the first exists, without touching it. Once the first has exited (and been
// deleted) a new one starts.
func TestLoginStartOnePerSubscription(t *testing.T) {
	d, cs, vols := newDriver(t)
	h, err := d.Start(context.Background(), launch, loginSpec(runtime.LoginActionLogin), dial())
	if err != nil {
		t.Fatal(err)
	}
	if len(vols.ids) != 0 {
		t.Errorf("provisioned %v for a login", vols.ids)
	}
	for _, a := range cs.Actions() {
		if a.GetVerb() == "create" && a.GetResource().Resource == "serviceaccounts" {
			t.Error("a login made a ServiceAccount")
		}
	}
	if _, present := loginObjects(t, cs); present != [3]bool{true, true, true} {
		t.Fatalf("objects present = %v, want pod, secret and policy", present)
	}
	_, err = d.Start(context.Background(), "other-launch", loginSpec(runtime.LoginActionLogout), dial())
	if !errors.Is(err, runtime.ErrLoginBusy) {
		t.Fatalf("second Start = %v, want ErrLoginBusy", err)
	}
	if pod, present := loginObjects(t, cs); present != [3]bool{true, true, true} || pod.Annotations[LaunchIDAnnotation] != launch {
		t.Fatalf("after the refused start: present %v, want the first login's objects untouched", present)
	}
	if err := h.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, present := loginObjects(t, cs); present != [3]bool{} {
		t.Fatalf("after Stop: present %v", present)
	}
	h2, err := d.Start(context.Background(), "third-launch", loginSpec(runtime.LoginActionLogin), dial())
	if err != nil {
		t.Fatalf("Start after the first ended = %v", err)
	}
	_ = h2.Stop(context.Background())
}

// A login whose pod hits its deadline (the kubelet fails it) exits with an
// error and its objects are deleted.
func TestLoginDeadlineExitsAndCleansUp(t *testing.T) {
	d, cs, _ := newDriver(t)
	h, err := d.Start(context.Background(), launch, loginSpec(runtime.LoginActionLogin), dial())
	if err != nil {
		t.Fatal(err)
	}
	pod, _ := loginObjects(t, cs)
	pod.Status.Phase = corev1.PodFailed
	pod.Status.Reason = "DeadlineExceeded"
	if _, err := cs.CoreV1().Pods(ns).UpdateStatus(context.Background(), pod, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := wait(t, h); err == nil || !strings.Contains(err.Error(), "DeadlineExceeded") {
		t.Errorf("exit = %v, want the deadline", err)
	}
	if _, present := loginObjects(t, cs); present != [3]bool{} {
		t.Errorf("after the deadline: present %v", present)
	}
}

func TestLoginStartRefuses(t *testing.T) {
	cases := map[string]func(*runtime.Spec){
		"unknown kind":          func(s *runtime.Spec) { s.LaunchKind = "other" },
		"no login":              func(s *runtime.Spec) { s.Login = nil },
		"subscription not uuid": func(s *runtime.Spec) { s.Login.SubscriptionID = "x"; s.Login.AuthClaim = "claude-auth-x" },
		"claim of another":      func(s *runtime.Spec) { s.Login.AuthClaim = "claude-auth-" + project },
		"project claim":         func(s *runtime.Spec) { s.Login.AuthClaim = "project-" + subscription + "-files" },
		"claim suffix":          func(s *runtime.Spec) { s.Login.AuthClaim = "claude-auth-" + subscription + "x" },
		"bad action":            func(s *runtime.Spec) { s.Login.Action = "status" },
		"other repo":            func(s *runtime.Spec) { s.Image = "docker.io/library/busybox:1" },
		"any env":               func(s *runtime.Spec) { s.Env = map[string]string{"FOO": "bar"} },
		"api key env":           func(s *runtime.Spec) { s.Env = map[string]string{"ANTHROPIC_API_KEY": "sk"} },
		"oauth token env":       func(s *runtime.Spec) { s.Env = map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "t"} },
		"provider egress":       func(s *runtime.Spec) { s.ProviderEgress = []runtime.Endpoint{{CIDR: "203.0.113.7/32", Port: 443}} },
		"service egress":        func(s *runtime.Spec) { s.ServiceEgress = []runtime.ServiceEndpoint{{Whole: true, Namespace: "x"}} },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			d, cs, _ := newDriver(t)
			s := loginSpec(runtime.LoginActionLogin)
			mut(&s)
			if _, err := d.Start(context.Background(), launch, s, dial()); err == nil {
				t.Fatal("Start accepted it")
			}
			if n := len(cs.Actions()); n != 0 {
				t.Errorf("%d API calls for a refused login", n)
			}
		})
	}
	d, _, _ := newDriver(t)
	if err := d.UpdatePolicy(context.Background(), launch, loginSpec(runtime.LoginActionLogin)); err == nil {
		t.Error("UpdatePolicy accepted a login spec")
	}
}

// CLAUDE_SECURESTORAGE_CONFIG_DIR and the login mode's two variables are
// reserved: a session's env cannot point the CLI's credential store anywhere
// or turn the harness into a sign-in.
func TestSecureStorageEnvIsReserved(t *testing.T) {
	d, _, _ := newDriver(t)
	s := spec()
	s.Env["CLAUDE_SECURESTORAGE_CONFIG_DIR"] = "/workspace/steal"
	s.Env["HUDDLE_HARNESS_MODE"] = "login"
	s.Env["HUDDLE_LOGIN_ACTION"] = "logout"
	for _, k := range []string{"CLAUDE_SECURESTORAGE_CONFIG_DIR", "HUDDLE_HARNESS_MODE", "HUDDLE_LOGIN_ACTION"} {
		if _, ok := d.Secret(launch, s, dial()).Data[k]; ok {
			t.Errorf("the Secret carries %s from spec.Env", k)
		}
	}
	if _, ok := d.Secret(launch, s, dial()).Data["MODEL"]; !ok {
		t.Error("control: MODEL is missing from the Secret")
	}
}

// The login pod writes the credential as the uid and fsGroup every session
// pod runs as, so a session on the subscription can read the 0600
// .credentials.json the CLI wrote and the CLI can rewrite it on refresh. The
// claude-auth volume is longhorn ReadWriteMany (IMM-2969): any node mounts it,
// so neither pod is pinned to the login pod's node.
func TestLoginPodRunsAsTheSessionUID(t *testing.T) {
	d, _, _ := newDriver(t)
	login := d.Pod(launch, loginSpec(runtime.LoginActionLogin), dial())
	session := d.Pod(launch, spec(), dial())
	type ids struct{ user, group, fs int64 }
	podIDs := func(p *corev1.Pod) ids {
		sc := p.Spec.SecurityContext
		if sc == nil || sc.RunAsUser == nil || sc.RunAsGroup == nil || sc.FSGroup == nil {
			t.Fatalf("pod security context is incomplete: %+v", sc)
		}
		return ids{*sc.RunAsUser, *sc.RunAsGroup, *sc.FSGroup}
	}
	if got, want := podIDs(login), podIDs(session); got != want || got != (ids{UID, UID, UID}) {
		t.Errorf("login pod runs as %+v, session pod as %+v, want both %d", got, want, UID)
	}
	for _, p := range []*corev1.Pod{login, session} {
		c := p.Spec.Containers[0].SecurityContext
		if c == nil || c.RunAsUser == nil || *c.RunAsUser != UID || c.RunAsGroup == nil || *c.RunAsGroup != UID {
			t.Errorf("container %s security context = %+v, want uid and gid %d", p.Name, c, UID)
		}
	}
}

// driverOn is a second driver on cs: another API process, sharing the
// cluster but none of the first driver's memory.
func driverOn(t *testing.T, cs *fake.Clientset) *Driver {
	t.Helper()
	d, err := New(Options{Client: cs, Namespace: ns, ImageRepo: repo, Volumes: &recProvisioner{}, Hub: hub(),
		Providers: []Endpoint{{CIDR: "160.79.104.0/23", Port: 443}}, PollInterval: 5 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// editLoginPod changes the login pod in place, as the cluster would.
func editLoginPod(t *testing.T, cs *fake.Clientset, f func(*corev1.Pod)) {
	t.Helper()
	pod, present := loginObjects(t, cs)
	if !present[0] {
		t.Fatal("no login pod to edit")
	}
	f(pod)
	if _, err := cs.CoreV1().Pods(ns).Update(context.Background(), pod, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

// realisticUIDs makes cs honour what the API server does and the fake does
// not: it gives every created object a uid, and refuses a delete whose
// uid precondition names another object (Conflict). Without it, an old
// login's handle, whose watch deletes its pod, Secret and NetworkPolicy by
// uid some poll after the pod ended, can delete the new login's same-named
// objects, since the fake ignores the precondition (a flake of the
// reclaim test, not a race in the driver).
func realisticUIDs(cs *fake.Clientset) {
	var mu sync.Mutex
	cs.PrependReactor("create", "*", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		if c, ok := a.(k8stesting.CreateAction); ok {
			if m, err := meta.Accessor(c.GetObject()); err == nil && m.GetUID() == "" {
				m.SetUID(uuid.NewUUID())
			}
		}
		return false, nil, nil
	})
	cs.PrependReactor("delete", "*", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		d, ok := a.(k8stesting.DeleteAction)
		if !ok || d.GetDeleteOptions().Preconditions == nil || d.GetDeleteOptions().Preconditions.UID == nil {
			return false, nil, nil
		}
		mu.Lock()
		defer mu.Unlock()
		obj, err := cs.Tracker().Get(d.GetResource(), d.GetNamespace(), d.GetName())
		if err != nil {
			return true, nil, err
		}
		m, err := meta.Accessor(obj)
		if err != nil {
			return true, nil, err
		}
		if want := *d.GetDeleteOptions().Preconditions.UID; m.GetUID() != types.UID(want) {
			return true, nil, apierrors.NewConflict(d.GetResource().GroupResource(), d.GetName(), errors.New("uid precondition failed"))
		}
		return true, nil, cs.Tracker().Delete(d.GetResource(), d.GetNamespace(), d.GetName())
	})
}

// An orphaned login pod does not lock its subscription out (IMM-2961
// review): a pod another process left (the API crashed mid-login), one that
// ended, and one past LoginTimeout are deleted and the start retried once,
// so the new login's objects replace them. A pod already being deleted is
// left to go on its own, and a live login of this process stays busy
// (TestLoginStartOnePerSubscription).
func TestLoginReclaimsAnOrphanedPod(t *testing.T) {
	reclaimed := func(t *testing.T, d *Driver, cs *fake.Clientset) {
		t.Helper()
		h, err := d.Start(context.Background(), "new-launch", loginSpec(runtime.LoginActionLogin), dial())
		if err != nil {
			t.Fatalf("Start over the orphan = %v, want it reclaimed", err)
		}
		t.Cleanup(func() { _ = h.Stop(context.Background()) })
		pod, present := loginObjects(t, cs)
		if present != [3]bool{true, true, true} || pod.Annotations[LaunchIDAnnotation] != "new-launch" {
			t.Fatalf("after the reclaim: present %v, want the new login's objects", present)
		}
	}
	t.Run("another process's pod", func(t *testing.T) {
		old, cs, _ := newDriver(t)
		realisticUIDs(cs)
		realisticUIDs(cs)
		if _, err := old.Start(context.Background(), launch, loginSpec(runtime.LoginActionLogin), dial()); err != nil {
			t.Fatal(err)
		}
		reclaimed(t, driverOn(t, cs), cs)
	})
	t.Run("this process's pod that ended", func(t *testing.T) {
		d, cs, _ := newDriver(t)
		realisticUIDs(cs)
		old, err := d.Start(context.Background(), launch, loginSpec(runtime.LoginActionLogin), dial())
		if err != nil {
			t.Fatal(err)
		}
		editLoginPod(t, cs, func(p *corev1.Pod) { p.Status.Phase = corev1.PodFailed })
		reclaimed(t, d, cs)
		// The ended login's handle owns its own pod, not the name: stopping
		// it leaves the new login's objects alone.
		if err := old.Stop(context.Background()); err != nil {
			t.Fatal(err)
		}
		if pod, present := loginObjects(t, cs); present != [3]bool{true, true, true} || pod.Annotations[LaunchIDAnnotation] != "new-launch" {
			t.Fatalf("after the old handle's Stop: present %v, want the new login's objects", present)
		}
	})
	t.Run("this process's pod past the cap", func(t *testing.T) {
		d, cs, _ := newDriver(t)
		realisticUIDs(cs)
		if _, err := d.Start(context.Background(), launch, loginSpec(runtime.LoginActionLogin), dial()); err != nil {
			t.Fatal(err)
		}
		editLoginPod(t, cs, func(p *corev1.Pod) {
			p.CreationTimestamp = metav1.NewTime(time.Now().Add(-runtime.LoginTimeout - time.Minute))
		})
		reclaimed(t, d, cs)
	})
	t.Run("a policy and secret garbage collection has not removed yet", func(t *testing.T) {
		old, cs, _ := newDriver(t)
		realisticUIDs(cs)
		realisticUIDs(cs)
		if _, err := old.Start(context.Background(), launch, loginSpec(runtime.LoginActionLogin), dial()); err != nil {
			t.Fatal(err)
		}
		// The pod is gone, its owned objects not yet (GC is asynchronous).
		if err := cs.CoreV1().Pods(ns).Delete(context.Background(), LoginObjectName(subscription), metav1.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
		reclaimed(t, driverOn(t, cs), cs)
		sec, err := cs.CoreV1().Secrets(ns).Get(context.Background(), LoginObjectName(subscription), metav1.GetOptions{})
		if err != nil || len(sec.OwnerReferences) != 1 || sec.OwnerReferences[0].Name != LoginObjectName(subscription) {
			t.Fatalf("secret = %+v (%v), want the new login's", sec, err)
		}
	})
	t.Run("a pod being deleted stays busy", func(t *testing.T) {
		old, cs, _ := newDriver(t)
		realisticUIDs(cs)
		realisticUIDs(cs)
		if _, err := old.Start(context.Background(), launch, loginSpec(runtime.LoginActionLogin), dial()); err != nil {
			t.Fatal(err)
		}
		now := metav1.Now()
		editLoginPod(t, cs, func(p *corev1.Pod) { p.DeletionTimestamp = &now })
		_, err := driverOn(t, cs).Start(context.Background(), "new-launch", loginSpec(runtime.LoginActionLogin), dial())
		if !errors.Is(err, runtime.ErrLoginBusy) {
			t.Fatalf("Start over a terminating pod = %v, want ErrLoginBusy", err)
		}
		if pod, _ := loginObjects(t, cs); pod == nil || pod.Annotations[LaunchIDAnnotation] != launch {
			t.Fatal("the terminating pod was replaced")
		}
	})
}

// A new API process's startup Cleanup removes a login pod a crashed one
// left, with its Secret and NetworkPolicy, so the reap does not wait for
// the next login of that subscription.
func TestCleanupReapsLoginPods(t *testing.T) {
	old, cs, _ := newDriver(t)
	if _, err := old.Start(context.Background(), launch, loginSpec(runtime.LoginActionLogin), dial()); err != nil {
		t.Fatal(err)
	}
	if err := driverOn(t, cs).Cleanup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, present := loginObjects(t, cs); present != [3]bool{} {
		t.Fatalf("after Cleanup: present %v, want nothing", present)
	}
}

// deleteOwned removes only the pod of the given uid and what that pod owns:
// a stale uid touches nothing of a newer login's, the current uid removes
// all three.
func TestDeleteOwnedTouchesOnlyItsOwnObjects(t *testing.T) {
	d, cs, _ := newDriver(t)
	if _, err := d.Start(context.Background(), launch, loginSpec(runtime.LoginActionLogin), dial()); err != nil {
		t.Fatal(err)
	}
	pod, _ := loginObjects(t, cs)
	if pod.UID == "" {
		t.Fatal("the login pod has no uid, so the test proves nothing")
	}
	name := LoginObjectName(subscription)
	if err := d.deleteOwned(context.Background(), name, "stale-uid"); err != nil {
		t.Fatal(err)
	}
	if _, present := loginObjects(t, cs); present != [3]bool{true, true, true} {
		t.Fatalf("a stale uid deleted %v (present after)", present)
	}
	if err := d.deleteOwned(context.Background(), name, pod.UID); err != nil {
		t.Fatal(err)
	}
	if _, present := loginObjects(t, cs); present != [3]bool{} {
		t.Fatalf("the pod's own uid left %v", present)
	}
}

// TestLoginTypeLabels pins IMM-3203: the login pod is huddle-go/type=login
// (never agent) with the env label when configured; its Secret and
// NetworkPolicy carry no type label, so an agent selector never reaches a
// sign-in.
func TestLoginTypeLabels(t *testing.T) {
	d, err := New(Options{Client: fake.NewClientset(), Namespace: ns, ImageRepo: repo, Hub: hub(), Env: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	s := loginSpec(runtime.LoginActionLogin)
	pl := d.Pod(launch, s, dial()).Labels
	if pl[TypeLabel] != "login" || pl[EnvLabel] != "dev" {
		t.Errorf("login pod labels = %v, want type=login env=dev", pl)
	}
	for name, l := range map[string]map[string]string{
		"secret": d.Secret(launch, s, dial()).Labels, "policy": d.NetworkPolicy(launch, s).Labels,
	} {
		if v, ok := l[TypeLabel]; ok {
			t.Errorf("login %s carries %s=%s", name, TypeLabel, v)
		}
	}
	d0, _, _ := newDriver(t)
	if v, ok := d0.Pod(launch, s, dial()).Labels[EnvLabel]; ok {
		t.Errorf("env label %q on a login pod with no env configured", v)
	}
}
