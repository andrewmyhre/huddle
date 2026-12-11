// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package kube

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/andrewmyhre/huddle/egress"
	"github.com/andrewmyhre/huddle/harness/runtime"
)

const (
	ns      = "huddle-go-agents"
	project = "0b6c2a1e-6c8f-4a52-9a43-3f1d2e7c9b10"
	repo    = "192.168.77.10:30500/huddle-go-harness-claude"
	image   = repo + ":abc123"
	launch  = "Ab-_launch-id"
	token   = "tok-SECRET-value"
)

type recProvisioner struct {
	mu   sync.Mutex
	ids  []string
	fail error
}

func (r *recProvisioner) Provision(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ids = append(r.ids, id)
	return r.fail
}
func (r *recProvisioner) Remove(context.Context, string) error { return nil }

func hub() HubPeer {
	return HubPeer{Namespace: "huddle-go-dev", PodLabels: map[string]string{"app.kubernetes.io/name": "huddle-go-api"}, Port: 9090}
}

func newDriver(t *testing.T, objs ...k8sruntime.Object) (*Driver, *fake.Clientset, *recProvisioner) {
	t.Helper()
	cs := fake.NewClientset(objs...)
	vols := &recProvisioner{}
	d, err := New(Options{
		Client: cs, Namespace: ns, ImageRepo: repo, Volumes: vols, Hub: hub(),
		Providers:    []Endpoint{{CIDR: "160.79.104.0/23", Port: 443}},
		PollInterval: 5 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	return d, cs, vols
}

func spec() runtime.Spec {
	return runtime.Spec{
		HarnessKind: "claude-agent-sdk",
		ProjectID:   project,
		Image:       image,
		Env: map[string]string{
			"ANTHROPIC_API_KEY": "sk-SECRET",
			"MODEL":             "claude-x",
			"HUDDLE_HUB_TOKEN":  "forged",
			"HOME":              "/root",
		},
	}
}

func dial() runtime.DialInfo {
	return runtime.DialInfo{Addr: "huddle-go-api.huddle-go-dev.svc:9090", Token: token}
}

// TestPodSecurityFields asserts every security field of the pod spec
// explicitly, one field per check, so a mutant of any one reddens a named
// check.
func TestPodSecurityFields(t *testing.T) {
	d, _, _ := newDriver(t)
	pod := d.Pod(launch, spec(), dial())
	ps := pod.Spec
	if ps.AutomountServiceAccountToken == nil || *ps.AutomountServiceAccountToken {
		t.Error("automountServiceAccountToken is not false")
	}
	if ps.EnableServiceLinks == nil || *ps.EnableServiceLinks {
		t.Error("enableServiceLinks is not false")
	}
	if ps.HostNetwork || ps.HostPID || ps.HostIPC {
		t.Error("pod shares a host namespace")
	}
	if ps.RestartPolicy != corev1.RestartPolicyNever {
		t.Errorf("restartPolicy = %q, want Never", ps.RestartPolicy)
	}
	psc := ps.SecurityContext
	if psc == nil {
		t.Fatal("no pod securityContext")
	}
	if psc.RunAsNonRoot == nil || !*psc.RunAsNonRoot {
		t.Error("pod runAsNonRoot is not true")
	}
	if psc.RunAsUser == nil || *psc.RunAsUser != 10001 {
		t.Errorf("pod runAsUser = %v, want 10001", psc.RunAsUser)
	}
	if psc.RunAsGroup == nil || *psc.RunAsGroup != 10001 {
		t.Errorf("pod runAsGroup = %v, want 10001", psc.RunAsGroup)
	}
	if psc.FSGroup == nil || *psc.FSGroup != 10001 {
		t.Errorf("pod fsGroup = %v, want 10001", psc.FSGroup)
	}
	if psc.FSGroupChangePolicy == nil || *psc.FSGroupChangePolicy != corev1.FSGroupChangeOnRootMismatch {
		t.Errorf("pod fsGroupChangePolicy = %v, want OnRootMismatch", psc.FSGroupChangePolicy)
	}
	if psc.SeccompProfile == nil || psc.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
		t.Errorf("pod seccompProfile = %+v, want RuntimeDefault", psc.SeccompProfile)
	}
	if len(ps.Containers) != 1 || len(ps.InitContainers) != 0 || len(ps.EphemeralContainers) != 0 {
		t.Fatalf("containers = %d (init %d), want exactly one", len(ps.Containers), len(ps.InitContainers))
	}
	c := ps.Containers[0]
	sc := c.SecurityContext
	if sc == nil {
		t.Fatal("no container securityContext")
	}
	if sc.RunAsNonRoot == nil || !*sc.RunAsNonRoot {
		t.Error("container runAsNonRoot is not true")
	}
	if sc.RunAsUser == nil || *sc.RunAsUser != 10001 {
		t.Errorf("container runAsUser = %v, want 10001", sc.RunAsUser)
	}
	if sc.Privileged == nil || *sc.Privileged {
		t.Error("container privileged is not false")
	}
	if sc.AllowPrivilegeEscalation == nil || *sc.AllowPrivilegeEscalation {
		t.Error("container allowPrivilegeEscalation is not false")
	}
	if sc.ReadOnlyRootFilesystem == nil || !*sc.ReadOnlyRootFilesystem {
		t.Error("container readOnlyRootFilesystem is not true")
	}
	if sc.Capabilities == nil || !reflect.DeepEqual(sc.Capabilities.Drop, []corev1.Capability{"ALL"}) || len(sc.Capabilities.Add) != 0 {
		t.Errorf("container capabilities = %+v, want drop [ALL] and add nothing", sc.Capabilities)
	}
	if sc.SeccompProfile == nil || sc.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
		t.Errorf("container seccompProfile = %+v, want RuntimeDefault", sc.SeccompProfile)
	}
	for _, r := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
		if q, ok := c.Resources.Requests[r]; !ok || q.IsZero() {
			t.Errorf("no %s request", r)
		}
		if q, ok := c.Resources.Limits[r]; !ok || q.IsZero() {
			t.Errorf("no %s limit", r)
		}
	}
	for _, v := range ps.Volumes {
		if v.HostPath != nil {
			t.Errorf("volume %s is a hostPath", v.Name)
		}
	}
}

// TestPodMountsAndEnv pins the project claims, the writable mounts, the
// paths and the env the harness reads.
func TestPodMountsAndEnv(t *testing.T) {
	d, _, _ := newDriver(t)
	pod := d.Pod(launch, spec(), dial())
	name := ObjectName(launch)
	if pod.Name != name || pod.Namespace != ns {
		t.Errorf("pod is %s/%s, want %s/%s", pod.Namespace, pod.Name, ns, name)
	}
	if pod.Labels[ProjectLabel] != project || pod.Labels[PartOfLabel] != PartOfValue || pod.Labels[ComponentLabel] != ComponentValue {
		t.Errorf("labels = %v", pod.Labels)
	}
	if pod.Annotations[LaunchIDAnnotation] != launch {
		t.Errorf("launch annotation = %q", pod.Annotations[LaunchIDAnnotation])
	}
	vols := map[string]corev1.VolumeSource{}
	for _, v := range pod.Spec.Volumes {
		vols[v.Name] = v.VolumeSource
	}
	if len(vols) != 4 || vols[TokenVolume].Projected == nil {
		t.Errorf("volumes = %v, want files, sessions, tmp and the token volume only", vols)
	}
	if v := vols["files"].PersistentVolumeClaim; v == nil || v.ClaimName != "project-"+project+"-files" || v.ReadOnly {
		t.Errorf("files volume = %+v", vols["files"])
	}
	if v := vols["sessions"].PersistentVolumeClaim; v == nil || v.ClaimName != "project-"+project+"-sessions" {
		t.Errorf("sessions volume = %+v", vols["sessions"])
	}
	if v := vols["tmp"].EmptyDir; v == nil || v.Medium != corev1.StorageMediumMemory || v.SizeLimit == nil {
		t.Errorf("tmp volume = %+v, want a bounded in-memory emptyDir", vols["tmp"])
	}
	c := pod.Spec.Containers[0]
	if c.Image != image || c.WorkingDir != "/workspace" {
		t.Errorf("image %q workdir %q", c.Image, c.WorkingDir)
	}
	mounts := map[string]string{}
	for _, m := range c.VolumeMounts {
		mounts[m.Name] = m.MountPath
	}
	if want := map[string]string{"files": "/workspace", "sessions": "/sessions", "tmp": "/tmp", TokenVolume: TokenMountPath}; !reflect.DeepEqual(mounts, want) {
		t.Errorf("mounts = %v, want %v", mounts, want)
	}
	env := map[string]string{}
	for _, e := range c.Env {
		if e.ValueFrom != nil {
			t.Errorf("env %s uses valueFrom", e.Name)
		}
		env[e.Name] = e.Value
	}
	want := map[string]string{
		"HUDDLE_HUB_ADDR":   dial().Addr,
		"HUDDLE_LAUNCH_ID":  launch,
		"CLAUDE_CONFIG_DIR": "/sessions",
		"HOME":              "/sessions/home",
	}
	if !reflect.DeepEqual(env, want) {
		t.Errorf("env = %v, want %v", env, want)
	}
	for _, e := range c.Env {
		if strings.Contains(e.Value, token) || strings.Contains(e.Value, "sk-SECRET") {
			t.Errorf("env %s carries a secret in the pod spec", e.Name)
		}
	}
	if len(c.EnvFrom) != 1 || c.EnvFrom[0].SecretRef == nil || c.EnvFrom[0].SecretRef.Name != name {
		t.Errorf("envFrom = %+v, want the launch Secret %s", c.EnvFrom, name)
	}
}

func TestSecretHoldsEnvAndToken(t *testing.T) {
	d, _, _ := newDriver(t)
	s := d.Secret(launch, spec(), dial())
	got := map[string]string{}
	for k, v := range s.Data {
		got[k] = string(v)
	}
	want := map[string]string{"ANTHROPIC_API_KEY": "sk-SECRET", "MODEL": "claude-x", "HUDDLE_HUB_TOKEN": token}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("secret data keys = %v, want the env minus reserved names plus the hub token", keys(got))
	}
	if s.Immutable == nil || !*s.Immutable {
		t.Error("secret is not immutable")
	}
	if s.Name != ObjectName(launch) || s.Namespace != ns {
		t.Errorf("secret is %s/%s", s.Namespace, s.Name)
	}
}

func keys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestNetworkPolicy(t *testing.T) {
	d, _, _ := newDriver(t)
	np := d.NetworkPolicy(launch, spec())
	if want := []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress}; !reflect.DeepEqual(np.Spec.PolicyTypes, want) {
		t.Errorf("policyTypes = %v, want %v", np.Spec.PolicyTypes, want)
	}
	if len(np.Spec.Ingress) != 0 {
		t.Errorf("ingress rules = %d, want none (deny all)", len(np.Spec.Ingress))
	}
	pod := d.Pod(launch, spec(), dial())
	sel := np.Spec.PodSelector.MatchLabels
	if len(sel) != 1 || pod.Labels[LaunchLabel] == "" || sel[LaunchLabel] != pod.Labels[LaunchLabel] {
		t.Errorf("podSelector = %v, want only this launch's pod (%s)", sel, pod.Labels[LaunchLabel])
	}
	eg := np.Spec.Egress
	if len(eg) != 3 {
		t.Fatalf("egress rules = %d, want DNS, hub and one provider", len(eg))
	}
	type portKey struct {
		proto corev1.Protocol
		port  int32
	}
	ports := func(r networkingv1.NetworkPolicyEgressRule) []portKey {
		var out []portKey
		for _, p := range r.Ports {
			out = append(out, portKey{*p.Protocol, p.Port.IntVal})
		}
		return out
	}
	// DNS.
	if len(eg[0].To) != 1 || eg[0].To[0].NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] != "kube-system" ||
		eg[0].To[0].PodSelector.MatchLabels["k8s-app"] != "kube-dns" {
		t.Errorf("dns peer = %+v", eg[0].To)
	}
	if want := []portKey{{corev1.ProtocolUDP, 53}, {corev1.ProtocolTCP, 53}}; !reflect.DeepEqual(ports(eg[0]), want) {
		t.Errorf("dns ports = %v", ports(eg[0]))
	}
	// Hub.
	if len(eg[1].To) != 1 || eg[1].To[0].NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] != "huddle-go-dev" ||
		!reflect.DeepEqual(eg[1].To[0].PodSelector.MatchLabels, hub().PodLabels) || eg[1].To[0].IPBlock != nil {
		t.Errorf("hub peer = %+v", eg[1].To)
	}
	if want := []portKey{{corev1.ProtocolTCP, 9090}}; !reflect.DeepEqual(ports(eg[1]), want) {
		t.Errorf("hub ports = %v", ports(eg[1]))
	}
	// Provider.
	if len(eg[2].To) != 1 || eg[2].To[0].IPBlock == nil || eg[2].To[0].IPBlock.CIDR != "160.79.104.0/23" ||
		eg[2].To[0].NamespaceSelector != nil || eg[2].To[0].PodSelector != nil {
		t.Errorf("provider peer = %+v", eg[2].To)
	}
	if want := []portKey{{corev1.ProtocolTCP, 443}}; !reflect.DeepEqual(ports(eg[2]), want) {
		t.Errorf("provider ports = %v", ports(eg[2]))
	}
	// Every egress rule names its peers and ports: an empty list would mean
	// "anywhere" or "any port".
	for i, r := range eg {
		if len(r.To) == 0 || len(r.Ports) == 0 {
			t.Errorf("egress rule %d is open: %+v", i, r)
		}
	}
}

func get(t *testing.T, cs *fake.Clientset) (*corev1.Pod, *corev1.Secret, *networkingv1.NetworkPolicy) {
	t.Helper()
	name := ObjectName(launch)
	ctx := context.Background()
	pod, perr := cs.CoreV1().Pods(ns).Get(ctx, name, metav1.GetOptions{})
	sec, serr := cs.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
	np, nerr := cs.NetworkingV1().NetworkPolicies(ns).Get(ctx, name, metav1.GetOptions{})
	for _, err := range []error{perr, serr, nerr} {
		if err != nil && !apierrors.IsNotFound(err) {
			t.Fatal(err)
		}
	}
	if perr != nil {
		pod = nil
	}
	if serr != nil {
		sec = nil
	}
	if nerr != nil {
		np = nil
	}
	return pod, sec, np
}

func TestStartCreatesObjectsInOrderWithOwnerRefs(t *testing.T) {
	d, cs, vols := newDriver(t)
	cs.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		p := a.(k8stesting.CreateAction).GetObject().(*corev1.Pod)
		p.UID = "pod-uid-1"
		return false, nil, nil
	})
	h, err := d.Start(context.Background(), launch, spec(), dial())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Stop(context.Background()) }()
	if !reflect.DeepEqual(vols.ids, []string{project}) {
		t.Errorf("provisioned %v, want %v", vols.ids, []string{project})
	}
	var order []string
	for _, a := range cs.Actions() {
		if a.GetVerb() == "create" {
			order = append(order, a.GetResource().Resource)
		}
	}
	if want := []string{"serviceaccounts", "pods", "networkpolicies", "secrets"}; !reflect.DeepEqual(order, want) {
		t.Errorf("create order = %v, want %v (the Secret gates the container, so the policy must come first)", order, want)
	}
	pod, sec, np := get(t, cs)
	if pod == nil || sec == nil || np == nil {
		t.Fatalf("pod %v secret %v policy %v", pod != nil, sec != nil, np != nil)
	}
	want := []metav1.OwnerReference{{APIVersion: "v1", Kind: "Pod", Name: pod.Name, UID: "pod-uid-1"}}
	if !reflect.DeepEqual(sec.OwnerReferences, want) {
		t.Errorf("secret owners = %+v, want %+v", sec.OwnerReferences, want)
	}
	if !reflect.DeepEqual(np.OwnerReferences, want) {
		t.Errorf("policy owners = %+v, want %+v", np.OwnerReferences, want)
	}
	st, err := h.(*Handle).Status(context.Background())
	if err != nil || st.Reason == "deleted" {
		t.Errorf("status = %+v, %v; want the pod present", st, err)
	}
}

func TestStartRefuses(t *testing.T) {
	cases := map[string]func(*runtime.Spec){
		"other repo":      func(s *runtime.Spec) { s.Image = "docker.io/library/busybox:1" },
		"repo prefix":     func(s *runtime.Spec) { s.Image = repo + "-evil:1" },
		"repo subpath":    func(s *runtime.Spec) { s.Image = repo + ":x/y" },
		"no tag":          func(s *runtime.Spec) { s.Image = repo },
		"short digest":    func(s *runtime.Spec) { s.Image = repo + "@sha256:abc" },
		"other digest":    func(s *runtime.Spec) { s.Image = repo + "@md5:" + strings.Repeat("a", 32) },
		"tag and digest":  func(s *runtime.Spec) { s.Image = repo + ":1@sha256:" + strings.Repeat("a", 64) },
		"empty tag":       func(s *runtime.Spec) { s.Image = repo + ":" },
		"empty image":     func(s *runtime.Spec) { s.Image = "" },
		"bad project":     func(s *runtime.Spec) { s.ProjectID = "../x" },
		"bad env name":    func(s *runtime.Spec) { s.Env["A-B"] = "v" },
		"empty env name":  func(s *runtime.Spec) { s.Env[""] = "v" },
		"upper uuid":      func(s *runtime.Spec) { s.ProjectID = strings.ToUpper(project) },
		"bad session":     func(s *runtime.Spec) { s.SessionID = "x,y=z" },
		"digest accepted": nil,
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			d, cs, vols := newDriver(t)
			s := spec()
			if mut == nil {
				s.Image = repo + "@sha256:" + strings.Repeat("a", 64)
				h, err := d.Start(context.Background(), launch, s, dial())
				if err != nil {
					t.Fatal(err)
				}
				_ = h.Stop(context.Background())
				return
			}
			mut(&s)
			_, err := d.Start(context.Background(), launch, s, dial())
			if err == nil {
				t.Fatal("Start accepted it")
			}
			if strings.Contains(err.Error(), "sk-SECRET") {
				t.Error("error quotes an env value")
			}
			if len(cs.Actions()) != 0 || len(vols.ids) != 0 {
				t.Errorf("refused launch still made %d API calls and %d provisions", len(cs.Actions()), len(vols.ids))
			}
		})
	}
	d, _, _ := newDriver(t)
	if _, err := d.Start(context.Background(), "", spec(), dial()); err == nil {
		t.Error("empty launch id accepted")
	}
}

func TestStartProvisionFailureCreatesNothing(t *testing.T) {
	d, cs, vols := newDriver(t)
	vols.fail = errors.New("quota")
	if _, err := d.Start(context.Background(), launch, spec(), dial()); err == nil || !strings.Contains(err.Error(), "quota") {
		t.Fatalf("err = %v, want the provision failure", err)
	}
	if len(cs.Actions()) != 0 {
		t.Errorf("made %d API calls after a failed provision", len(cs.Actions()))
	}
}

func TestStartUndoesOnFailure(t *testing.T) {
	for _, res := range []string{"networkpolicies", "secrets"} {
		t.Run(res, func(t *testing.T) {
			d, cs, _ := newDriver(t)
			cs.PrependReactor("create", res, func(k8stesting.Action) (bool, k8sruntime.Object, error) {
				return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: res}, "x", errors.New("denied"))
			})
			if _, err := d.Start(context.Background(), launch, spec(), dial()); err == nil {
				t.Fatal("Start succeeded")
			}
			pod, sec, np := get(t, cs)
			if pod != nil || sec != nil || np != nil {
				t.Errorf("left behind: pod %v secret %v policy %v", pod != nil, sec != nil, np != nil)
			}
		})
	}
}

func wait(t *testing.T, h runtime.Handle) error {
	t.Helper()
	select {
	case err := <-h.Exited():
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("harness never exited")
		return nil
	}
}

func TestStopDeletesEverythingAndExits(t *testing.T) {
	d, cs, _ := newDriver(t)
	h, err := d.Start(context.Background(), launch, spec(), dial())
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := wait(t, h); !errors.Is(err, ErrStopped) {
		t.Errorf("exit = %v, want ErrStopped", err)
	}
	if pod, sec, np := get(t, cs); pod != nil || sec != nil || np != nil {
		t.Errorf("after Stop: pod %v secret %v policy %v", pod != nil, sec != nil, np != nil)
	}
	if err := h.Stop(context.Background()); err != nil {
		t.Errorf("second Stop = %v, want nil", err)
	}
}

// TestStopRetriesAfterFailedDelete: a Stop whose pod delete fails returns
// the error, and the next Stop deletes again rather than replaying it, so a
// transient API error cannot leave a pod (and its token) running.
func TestStopRetriesAfterFailedDelete(t *testing.T) {
	d, cs, _ := newDriver(t)
	h, err := d.Start(context.Background(), launch, spec(), dial())
	if err != nil {
		t.Fatal(err)
	}
	var fail sync.Once
	cs.PrependReactor("delete", "pods", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
		failed := false
		fail.Do(func() { failed = true })
		if failed {
			return true, nil, apierrors.NewServiceUnavailable("down")
		}
		return false, nil, nil
	})
	if err := h.Stop(context.Background()); !apierrors.IsServiceUnavailable(err) {
		t.Fatalf("first Stop = %v, want the delete error", err)
	}
	if err := h.Stop(context.Background()); err != nil {
		t.Fatalf("second Stop = %v, want nil", err)
	}
	if err := wait(t, h); !errors.Is(err, ErrStopped) {
		t.Errorf("exit = %v, want ErrStopped", err)
	}
	if pod, sec, np := get(t, cs); pod != nil || sec != nil || np != nil {
		t.Errorf("after retried Stop: pod %v secret %v policy %v", pod != nil, sec != nil, np != nil)
	}
}

func TestStartContextCancelStops(t *testing.T) {
	d, cs, _ := newDriver(t)
	ctx, cancel := context.WithCancel(context.Background())
	h, err := d.Start(ctx, launch, spec(), dial())
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := wait(t, h); !errors.Is(err, ErrStopped) {
		t.Errorf("exit = %v, want ErrStopped", err)
	}
	if pod, sec, _ := get(t, cs); pod != nil || sec != nil {
		t.Error("cancel left the pod or secret")
	}
}

func setPhase(t *testing.T, cs *fake.Clientset, phase corev1.PodPhase, exit int32) {
	t.Helper()
	ctx := context.Background()
	pod, err := cs.CoreV1().Pods(ns).Get(ctx, ObjectName(launch), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	pod.Status.Phase = phase
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: ContainerName, State: corev1.ContainerState{
		Terminated: &corev1.ContainerStateTerminated{ExitCode: exit, Reason: "Completed"},
	}}}
	if _, err := cs.CoreV1().Pods(ns).UpdateStatus(ctx, pod, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func TestPodExitReportsAndCleansUp(t *testing.T) {
	for _, tc := range []struct {
		phase   corev1.PodPhase
		exit    int32
		wantErr bool
	}{{corev1.PodSucceeded, 0, false}, {corev1.PodFailed, 3, true}} {
		t.Run(string(tc.phase), func(t *testing.T) {
			d, cs, _ := newDriver(t)
			h, err := d.Start(context.Background(), launch, spec(), dial())
			if err != nil {
				t.Fatal(err)
			}
			setPhase(t, cs, tc.phase, tc.exit)
			err = wait(t, h)
			if (err != nil) != tc.wantErr {
				t.Errorf("exit = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.wantErr && !strings.Contains(err.Error(), "exit 3") {
				t.Errorf("exit = %v, want the container exit code", err)
			}
			if pod, sec, np := get(t, cs); pod != nil || sec != nil || np != nil {
				t.Errorf("after exit: pod %v secret %v policy %v", pod != nil, sec != nil, np != nil)
			}
		})
	}
}

func TestPodDeletedOutsideReportsExit(t *testing.T) {
	d, cs, _ := newDriver(t)
	h, err := d.Start(context.Background(), launch, spec(), dial())
	if err != nil {
		t.Fatal(err)
	}
	if err := cs.CoreV1().Pods(ns).Delete(context.Background(), ObjectName(launch), metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := wait(t, h); err == nil || errors.Is(err, ErrStopped) {
		t.Errorf("exit = %v, want a deleted-pod error", err)
	}
	if _, sec, _ := get(t, cs); sec != nil {
		t.Error("the secret outlived its pod")
	}
}

func TestCleanupDeletesOnlyHarnessObjects(t *testing.T) {
	lbl := map[string]string{PartOfLabel: PartOfValue, ComponentLabel: ComponentValue}
	other := map[string]string{PartOfLabel: PartOfValue}
	objs := []k8sruntime.Object{
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "harness-old", Namespace: ns, Labels: lbl}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "harness-old", Namespace: ns, Labels: lbl}},
		&networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Name: "harness-old", Namespace: ns, Labels: lbl}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "postgres", Namespace: ns, Labels: other}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "keep", Namespace: ns}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "harness-elsewhere", Namespace: "other", Labels: lbl}},
	}
	d, cs, _ := newDriver(t, objs...)
	if err := d.Cleanup(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	pods, _ := cs.CoreV1().Pods("").List(ctx, metav1.ListOptions{})
	var podNames []string
	for _, p := range pods.Items {
		podNames = append(podNames, p.Namespace+"/"+p.Name)
	}
	if want := []string{"huddle-go-agents/postgres", "other/harness-elsewhere"}; !sameSet(podNames, want) {
		t.Errorf("pods left = %v, want %v", podNames, want)
	}
	secs, _ := cs.CoreV1().Secrets(ns).List(ctx, metav1.ListOptions{})
	if len(secs.Items) != 1 || secs.Items[0].Name != "keep" {
		t.Errorf("secrets left = %v", secs.Items)
	}
	nps, _ := cs.NetworkingV1().NetworkPolicies(ns).List(ctx, metav1.ListOptions{})
	if len(nps.Items) != 0 {
		t.Errorf("policies left = %d", len(nps.Items))
	}
	// The Cleaner the hub looks for.
	var _ runtime.Cleaner = d
}

func sameSet(a, b []string) bool {
	m := map[string]int{}
	for _, s := range a {
		m[s]++
	}
	for _, s := range b {
		m[s]--
	}
	for _, v := range m {
		if v != 0 {
			return false
		}
	}
	return len(a) == len(b)
}

func TestNewValidates(t *testing.T) {
	cs := fake.NewClientset()
	ok := Options{Client: cs, Namespace: ns, ImageRepo: repo, Hub: hub()}
	if _, err := New(ok); err != nil {
		t.Fatalf("valid options: %v", err)
	}
	for name, mut := range map[string]func(*Options){
		"no client":            func(o *Options) { o.Client = nil },
		"no namespace":         func(o *Options) { o.Namespace = "" },
		"no repo":              func(o *Options) { o.ImageRepo = "" },
		"repo w/ tag":          func(o *Options) { o.ImageRepo = repo + "@sha256:x" },
		"no hub ns":            func(o *Options) { o.Hub.Namespace = "" },
		"no hub labels":        func(o *Options) { o.Hub.PodLabels = nil },
		"no hub port":          func(o *Options) { o.Hub.Port = 0 },
		"bad cidr":             func(o *Options) { o.Providers = []Endpoint{{CIDR: "nope", Port: 443}} },
		"bad port":             func(o *Options) { o.Providers = []Endpoint{{CIDR: "160.79.104.0/23", Port: 0}} },
		"private cidr":         func(o *Options) { o.Providers = []Endpoint{{CIDR: "10.0.0.0/16", Port: 443}} },
		"lan cidr":             func(o *Options) { o.Providers = []Endpoint{{CIDR: "192.168.77.10/32", Port: 443}} },
		"cgnat-ish 172":        func(o *Options) { o.Providers = []Endpoint{{CIDR: "172.20.0.0/16", Port: 443}} },
		"loopback":             func(o *Options) { o.Providers = []Endpoint{{CIDR: "127.0.0.1/32", Port: 443}} },
		"link-local":           func(o *Options) { o.Providers = []Endpoint{{CIDR: "169.254.169.254/32", Port: 80}} },
		"wide v4":              func(o *Options) { o.Providers = []Endpoint{{CIDR: "0.0.0.0/0", Port: 443}} },
		"wide v4 /15":          func(o *Options) { o.Providers = []Endpoint{{CIDR: "160.78.0.0/15", Port: 443}} },
		"wide v6":              func(o *Options) { o.Providers = []Endpoint{{CIDR: "2607::/16", Port: 443}} },
		"ula v6":               func(o *Options) { o.Providers = []Endpoint{{CIDR: "fd00::/48", Port: 443}} },
		"private /24":          func(o *Options) { o.PrivateProviders = []Endpoint{{CIDR: "192.168.77.0/24", Port: 9100}} },
		"private /31":          func(o *Options) { o.PrivateProviders = []Endpoint{{CIDR: "192.168.77.10/31", Port: 9100}} },
		"private 10/8":         func(o *Options) { o.PrivateProviders = []Endpoint{{CIDR: "10.0.0.0/8", Port: 9100}} },
		"private external":     func(o *Options) { o.PrivateProviders = []Endpoint{{CIDR: "160.79.104.10/32", Port: 443}} },
		"private loopback":     func(o *Options) { o.PrivateProviders = []Endpoint{{CIDR: "127.0.0.1/32", Port: 9100}} },
		"private metadata":     func(o *Options) { o.PrivateProviders = []Endpoint{{CIDR: "169.254.169.254/32", Port: 80}} },
		"private unspecified":  func(o *Options) { o.PrivateProviders = []Endpoint{{CIDR: "0.0.0.0/32", Port: 9100}} },
		"private v6 mapped":    func(o *Options) { o.PrivateProviders = []Endpoint{{CIDR: "::ffff:192.168.77.11/128", Port: 9100}} },
		"private bad port":     func(o *Options) { o.PrivateProviders = []Endpoint{{CIDR: "192.168.77.11/32", Port: 0}} },
		"private port too big": func(o *Options) { o.PrivateProviders = []Endpoint{{CIDR: "192.168.77.11/32", Port: 65536}} },
		"private bad cidr":     func(o *Options) { o.PrivateProviders = []Endpoint{{CIDR: "192.168.77.11", Port: 9100}} },
	} {
		o := ok
		mut(&o)
		if _, err := New(o); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// TestPrivateProviders: a private host is accepted and becomes exactly one
// egress rule, to that /32 on that TCP port, after the providers.
func TestPrivateProviders(t *testing.T) {
	d, err := New(Options{
		Client: fake.NewClientset(), Namespace: ns, ImageRepo: repo, Hub: hub(),
		Providers:        []Endpoint{{CIDR: "160.79.104.0/23", Port: 443}},
		PrivateProviders: []Endpoint{{CIDR: "192.168.77.11/32", Port: 9100}, {CIDR: "fd00::11/128", Port: 9100}},
	})
	if err != nil {
		t.Fatal(err)
	}
	eg := d.NetworkPolicy(launch, spec()).Spec.Egress
	if len(eg) != 5 {
		t.Fatalf("egress rules = %d, want DNS, hub, one provider and two private", len(eg))
	}
	for i, want := range []string{"192.168.77.11/32", "fd00::11/128"} {
		r := eg[3+i]
		if len(r.To) != 1 || r.To[0].IPBlock == nil || r.To[0].IPBlock.CIDR != want || r.To[0].IPBlock.Except != nil ||
			r.To[0].PodSelector != nil || r.To[0].NamespaceSelector != nil {
			t.Errorf("private rule %d peers = %+v, want only %s", i, r.To, want)
		}
		if len(r.Ports) != 1 || *r.Ports[0].Protocol != corev1.ProtocolTCP || r.Ports[0].Port.IntVal != 9100 || r.Ports[0].EndPort != nil {
			t.Errorf("private rule %d ports = %+v, want TCP 9100 only", i, r.Ports)
		}
	}
}

func TestParse(t *testing.T) {
	l, err := ParseLabels(" app.kubernetes.io/name=huddle-go-api , a=b")
	if err != nil || !reflect.DeepEqual(l, map[string]string{"app.kubernetes.io/name": "huddle-go-api", "a": "b"}) {
		t.Errorf("ParseLabels = %v, %v", l, err)
	}
	if _, err := ParseLabels("novalue"); err == nil {
		t.Error("ParseLabels accepted a bare key")
	}
	e, err := ParseEndpoints("160.79.104.0/23:443, 2607:6bc0::/48:443")
	if err != nil || !reflect.DeepEqual(e, []Endpoint{{"160.79.104.0/23", 443}, {"2607:6bc0::/48", 443}}) {
		t.Errorf("ParseEndpoints = %v, %v", e, err)
	}
	for _, bad := range []string{"10.0.0.0/8", "10.0.0.0/8:0", "host:443", "10.0.0.0/8:x"} {
		if _, err := ParseEndpoints(bad); err == nil {
			t.Errorf("ParseEndpoints(%q) accepted", bad)
		}
	}
}

func TestObjectNameIsADNSLabel(t *testing.T) {
	n := ObjectName("--__AZ")
	if len(n) != 28 || strings.ToLower(n) != n || strings.ContainsAny(n, "_") {
		t.Errorf("ObjectName = %q", n)
	}
	if ObjectName("a") == ObjectName("b") {
		t.Error("names collide")
	}
}

// TestScratchPod pins a scratch launch's volumes: disk emptyDirs with the
// scratch size limits, named and mounted like the claims, and no claim.
func TestScratchPod(t *testing.T) {
	d, _, _ := newDriver(t)
	s := spec()
	s.Scratch = true
	pod := d.Pod(launch, s, dial())
	vols := map[string]corev1.VolumeSource{}
	for _, v := range pod.Spec.Volumes {
		if v.PersistentVolumeClaim != nil {
			t.Errorf("scratch volume %s mounts claim %s", v.Name, v.PersistentVolumeClaim.ClaimName)
		}
		vols[v.Name] = v.VolumeSource
	}
	if len(vols) != 4 || vols[TokenVolume].Projected == nil {
		t.Errorf("volumes = %v, want files, sessions, tmp and the token volume only", vols)
	}
	for name, size := range map[string]string{"files": "1Gi", "sessions": "256Mi"} {
		e := vols[name].EmptyDir
		if e == nil || e.SizeLimit == nil || e.SizeLimit.Cmp(resource.MustParse(size)) != 0 || e.Medium != corev1.StorageMediumDefault {
			t.Errorf("%s volume = %+v, want a disk emptyDir limited to %s", name, vols[name], size)
		}
	}
	if v := vols["tmp"].EmptyDir; v == nil || v.Medium != corev1.StorageMediumMemory {
		t.Errorf("tmp volume = %+v", vols["tmp"])
	}
	mounts := map[string]string{}
	for _, m := range pod.Spec.Containers[0].VolumeMounts {
		mounts[m.Name] = m.MountPath
	}
	if want := map[string]string{"files": "/workspace", "sessions": "/sessions", "tmp": "/tmp", TokenVolume: TokenMountPath}; !reflect.DeepEqual(mounts, want) {
		t.Errorf("mounts = %v, want %v", mounts, want)
	}
	if pod.Labels[ProjectLabel] != project {
		t.Errorf("project label = %q, want %q", pod.Labels[ProjectLabel], project)
	}
}

func TestStartScratchProvisionsNothing(t *testing.T) {
	d, cs, vols := newDriver(t)
	s := spec()
	s.Scratch = true
	h, err := d.Start(context.Background(), launch, s, dial())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Stop(context.Background()) }()
	if len(vols.ids) != 0 {
		t.Errorf("scratch launch provisioned %v", vols.ids)
	}
	pod, _, _ := get(t, cs)
	if pod == nil {
		t.Fatal("no pod")
	}
	for _, v := range pod.Spec.Volumes {
		if v.PersistentVolumeClaim != nil {
			t.Errorf("created pod mounts claim %s", v.PersistentVolumeClaim.ClaimName)
		}
	}
}

func TestStartScratchStillRequiresProject(t *testing.T) {
	d, cs, _ := newDriver(t)
	s := spec()
	s.Scratch = true
	s.ProjectID = ""
	if _, err := d.Start(context.Background(), launch, s, dial()); err == nil {
		t.Fatal("scratch launch with no project id accepted")
	}
	if len(cs.Actions()) != 0 {
		t.Errorf("refused launch made %d API calls", len(cs.Actions()))
	}
}

// launchEgressDriver is a driver with one operator provider block and the dev
// llama-swap private host.
func launchEgressDriver(t *testing.T) (*Driver, *fake.Clientset) {
	t.Helper()
	cs := fake.NewClientset()
	d, err := New(Options{
		Client: cs, Namespace: ns, ImageRepo: repo, Hub: hub(),
		Providers:        []Endpoint{{CIDR: "160.79.104.0/23", Port: 443}},
		PrivateProviders: []Endpoint{{CIDR: "192.168.77.11/32", Port: 9100}},
		PollInterval:     5 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	return d, cs
}

// ipBlocks lists a policy's ipBlock rules as "cidr:port".
func ipBlocks(np *networkingv1.NetworkPolicy) []string {
	var out []string
	for _, r := range np.Spec.Egress {
		if len(r.To) == 1 && r.To[0].IPBlock != nil {
			out = append(out, fmt.Sprintf("%s:%d", r.To[0].IPBlock.CIDR, r.Ports[0].Port.IntVal))
		}
	}
	return out
}

// TestLaunchEgress: each launch's policy carries its own provider's
// addresses on top of the operator's, and a launch without any (the setting
// off) is the policy it always was (IMM-2260).
func TestLaunchEgress(t *testing.T) {
	d, _ := launchEgressDriver(t)
	base := []string{"160.79.104.0/23:443", "192.168.77.11/32:9100"}
	if got := ipBlocks(d.NetworkPolicy(launch, spec())); !reflect.DeepEqual(got, base) {
		t.Fatalf("no per-launch egress: blocks = %v, want %v", got, base)
	}
	a, b := spec(), spec()
	a.ProviderEgress = []runtime.Endpoint{{CIDR: "203.0.113.7/32", Port: 443}, {CIDR: "2001:db8::7/128", Port: 443}}
	b.ProviderEgress = []runtime.Endpoint{{CIDR: "198.51.100.9/32", Port: 8443}}
	gotA, gotB := ipBlocks(d.NetworkPolicy(launch, a)), ipBlocks(d.NetworkPolicy(launch, b))
	if want := append(append([]string{}, base...), "203.0.113.7/32:443", "2001:db8::7/128:443"); !reflect.DeepEqual(gotA, want) {
		t.Errorf("org A blocks = %v, want %v", gotA, want)
	}
	if want := append(append([]string{}, base...), "198.51.100.9/32:8443"); !reflect.DeepEqual(gotB, want) {
		t.Errorf("org B blocks = %v, want %v", gotB, want)
	}
	for _, x := range gotA {
		if strings.HasPrefix(x, "198.51.100.9") {
			t.Errorf("org A's policy carries org B's provider: %v", gotA)
		}
	}
	// An address the operator already lists is not repeated.
	dup := spec()
	dup.ProviderEgress = []runtime.Endpoint{{CIDR: "192.168.77.11/32", Port: 9100}}
	if got := ipBlocks(d.NetworkPolicy(launch, dup)); !reflect.DeepEqual(got, base) {
		t.Errorf("duplicate private endpoint: blocks = %v, want %v", got, base)
	}
}

// TestLaunchEgressRefused: Start refuses, before any API call, an endpoint
// the operator's rules would not allow.
func TestLaunchEgressRefused(t *testing.T) {
	many := make([]runtime.Endpoint, MaxLaunchEgress+1)
	for i := range many {
		many[i] = runtime.Endpoint{CIDR: fmt.Sprintf("203.0.113.%d/32", i+1), Port: 443}
	}
	for name, eps := range map[string][]runtime.Endpoint{
		"private not listed": {{CIDR: "192.168.77.99/32", Port: 9100}},
		"private wrong port": {{CIDR: "192.168.77.11/32", Port: 9101}},
		"loopback":           {{CIDR: "127.0.0.1/32", Port: 443}},
		// IMM-2487: what admission refuses for a provider block.
		"cgnat":               {{CIDR: "100.64.0.1/32", Port: 443}},
		"cgnat high":          {{CIDR: "100.127.255.1/32", Port: 443}},
		"benchmarking":        {{CIDR: "198.18.0.1/32", Port: 443}},
		"benchmarking 19":     {{CIDR: "198.19.255.1/32", Port: 443}},
		"ietf":                {{CIDR: "192.0.0.9/32", Port: 443}},
		"multicast":           {{CIDR: "224.0.0.1/32", Port: 443}},
		"reserved":            {{CIDR: "240.0.0.1/32", Port: 443}},
		"mapped lan":          {{CIDR: "::ffff:c0a8:a/128", Port: 443}},
		"mapped lan expanded": {{CIDR: "0:0:0:0:0:ffff:c0a8:a/128", Port: 443}},
		"mapped public":       {{CIDR: "::ffff:cb00:7107/128", Port: 443}},
		"v6 outside 2000":     {{CIDR: "4000::1/128", Port: 443}},
		"metadata":            {{CIDR: "169.254.169.254/32", Port: 80}},
		"wide block":          {{CIDR: "203.0.113.0/24", Port: 443}},
		"world":               {{CIDR: "0.0.0.0/0", Port: 443}},
		"not canonical":       {{CIDR: "203.0.113.7/32 ", Port: 443}},
		"v6 prefix":           {{CIDR: "2001:db8::/64", Port: 443}},
		"zero port":           {{CIDR: "203.0.113.7/32", Port: 0}},
		"too many":            many,
		"unparseable":         {{CIDR: "nope", Port: 443}},
		"one bad among good":  {{CIDR: "203.0.113.7/32", Port: 443}, {CIDR: "10.0.0.5/32", Port: 443}},
	} {
		t.Run(name, func(t *testing.T) {
			d, cs := launchEgressDriver(t)
			s := spec()
			s.ProviderEgress = eps
			if _, err := d.Start(context.Background(), launch, s, dial()); err == nil {
				t.Fatal("Start accepted it")
			}
			if len(cs.Actions()) != 0 {
				t.Errorf("refused launch made %d API calls", len(cs.Actions()))
			}
		})
	}
	// The limit itself is allowed.
	d, _ := launchEgressDriver(t)
	if err := d.validateLaunchEgress(many[:MaxLaunchEgress]); err != nil {
		t.Errorf("exactly %d endpoints refused: %v", MaxLaunchEgress, err)
	}
}

func mediaService(name string, port int32) runtime.ServiceEndpoint {
	return runtime.ServiceEndpoint{Namespace: "media", Selector: map[string]string{"app.kubernetes.io/name": name}, Port: port}
}

// TestServiceEgress: each in-cluster Service the launch carries (IMM-2464)
// is one rule, its pods by selector in its namespace named exactly, on one
// TCP port, after the operator's and the provider's rules; a launch with
// none is the policy it always was.
func TestServiceEgress(t *testing.T) {
	d, _ := launchEgressDriver(t)
	before := d.NetworkPolicy(launch, spec()).Spec.Egress
	s := spec()
	s.ServiceEgress = []runtime.ServiceEndpoint{mediaService("tv", 8989), mediaService("seerr", 5055)}
	got := d.NetworkPolicy(launch, s).Spec.Egress
	if len(got) != len(before)+2 || !reflect.DeepEqual(got[:len(before)], before) {
		t.Fatalf("egress = %d rules, want the %d it had plus 2", len(got), len(before))
	}
	tcp := corev1.ProtocolTCP
	for i, want := range []struct {
		app  string
		port int32
	}{{"tv", 8989}, {"seerr", 5055}} {
		r := got[len(before)+i]
		wantRule := networkingv1.NetworkPolicyEgressRule{
			To: []networkingv1.NetworkPolicyPeer{{
				NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": "media"}},
				PodSelector:       &metav1.LabelSelector{MatchLabels: map[string]string{"app.kubernetes.io/name": want.app}},
			}},
			Ports: []networkingv1.NetworkPolicyPort{{Protocol: &tcp, Port: ptr(intstr.FromInt32(want.port))}},
		}
		if !reflect.DeepEqual(r, wantRule) {
			t.Errorf("rule %d = %+v, want %+v", i, r, wantRule)
		}
	}
	// The selector is the policy's own copy.
	s.ServiceEgress[0].Selector["x"] = "y"
	if _, ok := got[len(before)].To[0].PodSelector.MatchLabels["x"]; ok {
		t.Error("the rule's pod selector is the spec's map")
	}
}

// TestWholeNamespaceAndClusterEgress (IMM-2761, IMM-3114): a whole-namespace
// rule is a namespaceSelector on the name and nothing else; the whole-network
// rule is one egress rule with no peers and no ports, which allows every
// destination on every port.
func TestWholeNamespaceAndClusterEgress(t *testing.T) {
	d, _ := launchEgressDriver(t)
	before := d.NetworkPolicy(launch, spec()).Spec.Egress
	s := spec()
	s.ServiceEgress = []runtime.ServiceEndpoint{
		{Namespace: "media", Whole: true},
		{Cluster: true},
	}
	got := d.NetworkPolicy(launch, s).Spec.Egress
	if len(got) != len(before)+2 || !reflect.DeepEqual(got[:len(before)], before) {
		t.Fatalf("egress = %d rules, want the %d it had plus 2", len(got), len(before))
	}
	wantWhole := networkingv1.NetworkPolicyEgressRule{
		To: []networkingv1.NetworkPolicyPeer{{
			NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": "media"}},
		}},
	}
	if !reflect.DeepEqual(got[len(before)], wantWhole) {
		t.Errorf("whole-namespace rule = %+v, want %+v", got[len(before)], wantWhole)
	}
	// Nil, not empty: an empty `to` or `ports` list is the same rule in
	// Kubernetes, but admission admits only the absent fields.
	if c := got[len(before)+1]; c.To != nil || c.Ports != nil {
		t.Errorf("whole-network rule = %+v, want the empty rule", c)
	}
}

// TestClusterEgressRefused: the driver refuses a whole-network rule that
// carries anything beside its flag, and a whole-namespace rule in the floor
// or with a selector or port.
func TestClusterEgressRefused(t *testing.T) {
	for name, ep := range map[string]runtime.ServiceEndpoint{
		"cluster with except":    {Cluster: true, Except: egress.Floor()},
		"cluster with namespace": {Cluster: true, Namespace: "media"},
		"cluster with selector":  {Cluster: true, Selector: map[string]string{"a": "b"}},
		"cluster with port":      {Cluster: true, Port: 80},
		"cluster with ports":     {Cluster: true, Ports: []int32{80}},
		"cluster with protocol":  {Cluster: true, Protocol: "tcp"},
		"cluster and whole":      {Cluster: true, Whole: true},
		"cluster with a cidr":    {Cluster: true, CIDR: "192.168.77.0/24"},
		"whole in floor":         {Namespace: "kube-system", Whole: true},
		"whole in floor prefix":  {Namespace: "huddle-go-dev", Whole: true},
		"cluster as a grant":     {Cluster: true, Floor: true},
		"whole proj prefix":      {Namespace: "proj-abc", Whole: true},
		"whole no namespace":     {Whole: true},
		"whole with selector":    {Namespace: "media", Whole: true, Selector: map[string]string{"a": "b"}},
		"whole with port":        {Namespace: "media", Whole: true, Port: 80},
		"whole with except":      {Namespace: "media", Whole: true, Except: []string{"x"}},
		"service with except":    {Namespace: "media", Selector: map[string]string{"a": "b"}, Port: 80, Except: []string{"x"}},
	} {
		t.Run(name, func(t *testing.T) {
			d, cs := launchEgressDriver(t)
			s := spec()
			s.ServiceEgress = []runtime.ServiceEndpoint{ep}
			if _, err := d.Start(context.Background(), launch, s, dial()); err == nil {
				t.Fatal("Start accepted it")
			}
			if len(cs.Actions()) != 0 {
				t.Errorf("refused launch made %d API calls", len(cs.Actions()))
			}
		})
	}
	for name, ep := range map[string]runtime.ServiceEndpoint{
		"the whole network":    {Cluster: true},
		"a whole namespace":    {Namespace: "media", Whole: true},
		"a near miss of floor": {Namespace: "pai-media", Whole: true},
	} {
		if err := (&Driver{}).validateServiceEgress([]runtime.ServiceEndpoint{ep}); err != nil {
			t.Errorf("%s refused: %v", name, err)
		}
	}
	// Both new shapes are one rule each against the cap.
	eps := make([]runtime.ServiceEndpoint, MaxServiceEgress)
	for i := range eps {
		eps[i] = runtime.ServiceEndpoint{Namespace: fmt.Sprintf("ns%d", i), Whole: true}
	}
	eps[0] = runtime.ServiceEndpoint{Cluster: true}
	if err := (&Driver{}).validateServiceEgress(eps); err != nil {
		t.Errorf("%d rules refused: %v", len(eps), err)
	}
	if err := (&Driver{}).validateServiceEgress(append(eps, runtime.ServiceEndpoint{Namespace: "x", Whole: true})); err == nil {
		t.Error("one past the cap accepted")
	}
}

// TestServiceEgressRefused: Start refuses, before any API call, a Service
// rule in the floor, with no or a bad selector, a bad port or namespace, or
// past the limit.
func TestServiceEgressRefused(t *testing.T) {
	many := make([]runtime.ServiceEndpoint, MaxServiceEgress+1)
	for i := range many {
		many[i] = mediaService(fmt.Sprintf("s%d", i), 8080)
	}
	for name, eps := range map[string][]runtime.ServiceEndpoint{
		"floor":           {{Namespace: "kube-system", Selector: map[string]string{"k8s-app": "x"}, Port: 443}},
		"floor prefix":    {{Namespace: "huddle-go-dev", Selector: map[string]string{"app": "postgres"}, Port: 5432}},
		"ingress":         {{Namespace: "ingress-nginx", Selector: map[string]string{"app": "c"}, Port: 80}},
		"no selector":     {{Namespace: "media", Port: 8989}},
		"empty selector":  {{Namespace: "media", Selector: map[string]string{}, Port: 8989}},
		"bad label key":   {{Namespace: "media", Selector: map[string]string{"a b": "c"}, Port: 8989}},
		"bad label value": {{Namespace: "media", Selector: map[string]string{"a": "c d"}, Port: 8989}},
		"bad namespace":   {{Namespace: "Media", Selector: map[string]string{"a": "b"}, Port: 8989}},
		"empty namespace": {{Selector: map[string]string{"a": "b"}, Port: 8989}},
		"zero port":       {mediaService("tv", 0)},
		"port too big":    {mediaService("tv", 65536)},
		"too many":        many,
		"one bad among":   {mediaService("tv", 8989), {Namespace: "pai", Selector: map[string]string{"a": "b"}, Port: 1}},
	} {
		t.Run(name, func(t *testing.T) {
			d, cs := launchEgressDriver(t)
			s := spec()
			s.ServiceEgress = eps
			if _, err := d.Start(context.Background(), launch, s, dial()); err == nil {
				t.Fatal("Start accepted it")
			}
			if len(cs.Actions()) != 0 {
				t.Errorf("refused launch made %d API calls", len(cs.Actions()))
			}
		})
	}
	// The limit itself, and a near miss of the floor, are allowed.
	if err := (&Driver{}).validateServiceEgress(many[:MaxServiceEgress]); err != nil {
		t.Errorf("exactly %d rules refused: %v", MaxServiceEgress, err)
	}
	if err := (&Driver{}).validateServiceEgress([]runtime.ServiceEndpoint{{Namespace: "pai-media", Selector: map[string]string{"a": "b"}, Port: 65535}}); err != nil {
		t.Errorf("pai-media refused: %v", err)
	}
}

// TestCatalogImages (IMM-2482): with ImagePrefix set the driver also runs a
// catalog image, the prefix plus one name plus a digest, and refuses
// anything else under the prefix before any API call; without it, a
// catalog image is refused like any other repository. The stock repository
// keeps its tag form either way.
func TestCatalogImages(t *testing.T) {
	const prefix = "192.168.77.10:30500/huddle-go-harness-"
	digest := "@sha256:" + strings.Repeat("b", 64)
	withPrefix := func(t *testing.T) (*Driver, *fake.Clientset) {
		t.Helper()
		cs := fake.NewClientset()
		d, err := New(Options{Client: cs, Namespace: ns, ImageRepo: repo, ImagePrefix: prefix, Hub: hub(), PollInterval: 5 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		return d, cs
	}
	start := func(d *Driver, img string) error {
		s := spec()
		s.Image = img
		h, err := d.Start(context.Background(), launch, s, dial())
		if err == nil {
			_ = h.Stop(context.Background())
		}
		return err
	}
	for _, img := range []string{prefix + "python" + digest, prefix + "claude" + digest, image} {
		d, _ := withPrefix(t)
		if err := start(d, img); err != nil {
			t.Errorf("%s refused: %v", img, err)
		}
	}
	for name, img := range map[string]string{
		"a tag under the prefix":  prefix + "python:1",
		"a path below the prefix": prefix + "a/b" + digest,
		"the bare prefix":         prefix + digest,
		"a short digest":          prefix + "python@sha256:" + strings.Repeat("b", 63),
		"upper case name":         prefix + "Python" + digest,
		"another prefix":          "192.168.77.10:30500/huddle-go-other-python" + digest,
	} {
		d, cs := withPrefix(t)
		if err := start(d, img); err == nil {
			t.Errorf("%s (%s) accepted", name, img)
		} else if n := len(cs.Actions()); n != 0 {
			t.Errorf("%s: refused launch made %d API calls", name, n)
		}
	}
	d, _, _ := newDriver(t)
	if err := start(d, prefix+"python"+digest); err == nil {
		t.Error("a catalog image ran with no ImagePrefix set")
	}
	for _, bad := range []string{"no-slash", "host/path:tag-", "host/a@b", "/path"} {
		if _, err := New(Options{Client: fake.NewClientset(), Namespace: ns, ImageRepo: repo, ImagePrefix: bad, Hub: hub()}); err == nil {
			t.Errorf("ImagePrefix %q accepted", bad)
		}
	}
}

// TestExternalCIDR (IMM-2487): the provider block rule admission mirrors,
// each range at its edges, for an operator block as for a launch's.
func TestExternalCIDR(t *testing.T) {
	for cidr, ok := range map[string]bool{
		"203.0.113.7/32": true, "160.79.104.0/24": true, "2607:6bc0::/48": true, "2000::/32": true, "3fff::1/128": true,
		"100.63.255.1/32": true, "100.128.0.1/32": true, "198.17.255.1/32": true, "198.20.0.1/32": true,
		"192.0.1.1/32": true, "191.255.255.1/32": true, "223.255.255.1/32": true,
		"100.64.0.0/16": false, "100.127.255.1/32": false, "198.18.0.0/16": false, "198.19.255.1/32": false,
		"192.0.0.9/32": false, "224.0.0.1/32": false, "255.255.255.255/32": false, "0.1.0.0/16": false,
		"10.0.0.0/16": false, "169.254.0.0/16": false, "127.0.0.1/32": false,
		"::ffff:8.8.8.8/128": false, "::ffff:c0a8:a/128": false, "0:0:0:0:0:ffff:c0a8:a/128": false,
		"0000:0000:0000:0000:0000:ffff:c0a8:000a/128": false, "::c0a8:a/128": false, "1fff::/32": false, "4000::/32": false,
		"fd00:1::/48": false,
		"2002::/32":   false, "2002:c0a8:a::/48": false, "2001::/32": false, "2001:0:4136::/48": false, "2001:0:ffff::1/128": false, "2001:0::/32": false,
		"2001:1::/32": true, "2001:4860::/32": true, "2600:2002::/32": true, "2a00:2001::/32": true, "2003::/32": true, "2001:db8::/32": true, "2001:10::/32": true, "2001:100::/32": true,
	} {
		if err := externalCIDR(cidr); (err == nil) != ok {
			t.Errorf("externalCIDR(%q) = %v, want ok=%v", cidr, err, ok)
		}
	}
}

// TestPodResourcesPerImage pins IMM-2619: an image's overrides reach the
// container, and a field it leaves empty keeps the driver's default.
func TestPodResourcesPerImage(t *testing.T) {
	d, _, _ := newDriver(t)
	cases := []struct {
		name                           string
		res                            runtime.Resources
		memLim, memReq, cpuLim, cpuReq string
	}{
		{"none", runtime.Resources{}, "2Gi", "512Mi", "2", "250m"},
		{"memory limit", runtime.Resources{MemoryLimit: "4Gi"}, "4Gi", "512Mi", "2", "250m"},
		{"memory request", runtime.Resources{MemoryRequest: "1Gi"}, "2Gi", "1Gi", "2", "250m"},
		{"cpu limit", runtime.Resources{CPULimit: "4"}, "2Gi", "512Mi", "4", "250m"},
		{"small limit lowers the request", runtime.Resources{MemoryLimit: "256Mi"}, "256Mi", "256Mi", "2", "250m"},
		{"small cpu lowers the request", runtime.Resources{CPULimit: "100m"}, "2Gi", "512Mi", "100m", "100m"},
		{"all", runtime.Resources{MemoryLimit: "8Gi", MemoryRequest: "2Gi", CPULimit: "3"}, "8Gi", "2Gi", "3", "250m"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := spec()
			s.Resources = tc.res
			if err := d.validate(launch, s); err != nil {
				t.Fatal(err)
			}
			r := d.Pod(launch, s, dial()).Spec.Containers[0].Resources
			for _, c := range []struct {
				got  resource.Quantity
				want string
				what string
			}{
				{*r.Limits.Memory(), tc.memLim, "memory limit"}, {*r.Requests.Memory(), tc.memReq, "memory request"},
				{*r.Limits.Cpu(), tc.cpuLim, "cpu limit"}, {*r.Requests.Cpu(), tc.cpuReq, "cpu request"},
			} {
				if w := resource.MustParse(c.want); c.got.Cmp(w) != 0 {
					t.Errorf("%s = %s, want %s", c.what, c.got.String(), c.want)
				}
			}
		})
	}
	// The driver's own defaults are untouched by a launch with overrides.
	s := spec()
	s.Resources = runtime.Resources{MemoryLimit: "4Gi"}
	_ = d.Pod(launch, s, dial())
	if q := d.resources.Limits[corev1.ResourceMemory]; q.Cmp(resource.MustParse("2Gi")) != 0 {
		t.Errorf("driver default memory limit = %s after an override launch, want 2Gi", q.String())
	}
}

// TestStartRefusesBadResources: a launch whose image resources are not
// quantities, are over the ceiling, or ask for more memory than the limit
// is refused before anything is created.
func TestStartRefusesBadResources(t *testing.T) {
	for name, res := range map[string]runtime.Resources{
		"not a quantity":       {MemoryLimit: "lots"},
		"over memory ceiling":  {MemoryLimit: "9Gi"},
		"over cpu ceiling":     {CPULimit: "5"},
		"zero":                 {MemoryLimit: "0"},
		"negative":             {CPULimit: "-1"},
		"request over limit":   {MemoryLimit: "1Gi", MemoryRequest: "2Gi"},
		"request over default": {MemoryRequest: "5Gi"},
	} {
		t.Run(name, func(t *testing.T) {
			d, cs, vols := newDriver(t)
			s := spec()
			s.Resources = res
			if _, err := d.Start(context.Background(), launch, s, dial()); err == nil {
				t.Fatal("Start accepted it")
			}
			if len(cs.Actions()) != 0 || len(vols.ids) != 0 {
				t.Errorf("refused launch still made %d API calls and %d provisions", len(cs.Actions()), len(vols.ids))
			}
		})
	}
}

// TestOOMKilledExitNamesIt: the exit status of a pod the kernel killed for
// memory carries OOMKilled, which the session runner turns into "out of
// memory" (IMM-2619).
func TestOOMKilledExitNamesIt(t *testing.T) {
	d, cs, _ := newDriver(t)
	h, err := d.Start(context.Background(), launch, spec(), dial())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	pod, _ := cs.CoreV1().Pods(ns).Get(ctx, ObjectName(launch), metav1.GetOptions{})
	pod.Status.Phase = corev1.PodFailed
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: ContainerName, State: corev1.ContainerState{
		Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "OOMKilled"},
	}}}
	if _, err := cs.CoreV1().Pods(ns).UpdateStatus(ctx, pod, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	err = wait(t, h)
	if !runtime.IsOutOfMemory(err) {
		t.Errorf("exit = %v, want IsOutOfMemory", err)
	}
	if runtime.IsOutOfMemory(errors.New("kube: harness pod failed: Error exit 3")) || runtime.IsOutOfMemory(nil) {
		t.Error("IsOutOfMemory matched a non-OOM exit")
	}
}

// A launch whose context is cancelled while the pod create is in flight may
// still have made the pod server-side, so the driver deletes it by name.
// Kills: dropping the ctx.Err() branch leaves no delete (assertion).
func TestStartReapsAPodWhoseCreateWasCancelledMidFlight(t *testing.T) {
	d, cs, _ := newDriver(t)
	ctx, cancel := context.WithCancel(context.Background())
	cs.PrependReactor("create", "pods", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
		cancel()
		return true, nil, context.Canceled
	})
	if _, err := d.Start(ctx, launch, spec(), dial()); err == nil {
		t.Fatal("Start succeeded with its context cancelled")
	}
	deleted := false
	for _, a := range cs.Actions() {
		if a.GetVerb() == "delete" && a.GetResource().Resource == "pods" {
			deleted = true
		}
	}
	if !deleted {
		t.Error("no pod delete after a create cancelled mid-flight")
	}
}

// TestFloorGrantEgress (IMM-2914): a rule flagged as a floor grant may name a
// namespace of the grantable floor and is built exactly like the same rule for
// any other namespace; the core is refused with or without the flag, the
// floor without it, and the flag on a namespace outside the floor. Kills: the
// core test dropped (huddle-go-dev built), the flag ignored (kube-system built
// for an ungranted rule), the grant shape differing from an ordinary rule's.
func TestFloorGrantEgress(t *testing.T) {
	sel := map[string]string{"k8s-app": "kube-dns"}
	d, _ := launchEgressDriver(t)
	for name, ep := range map[string]runtime.ServiceEndpoint{
		"whole kube-system":   {Namespace: "kube-system", Whole: true, Floor: true},
		"whole huddle":        {Namespace: "huddle", Whole: true, Floor: true},
		"whole huddle-test":   {Namespace: "huddle-test", Whole: true, Floor: true},
		"whole registry":      {Namespace: "registry", Whole: true, Floor: true},
		"service kube-system": {Namespace: "kube-system", Selector: sel, Port: 53, Floor: true},
		"service huddle-1812": {Namespace: "huddle-1812", Selector: sel, Port: 80, Floor: true},
	} {
		if err := d.validateServiceEgress([]runtime.ServiceEndpoint{ep}); err != nil {
			t.Errorf("%s refused: %v", name, err)
		}
	}
	for name, ep := range map[string]runtime.ServiceEndpoint{
		"whole huddle-go-dev as a grant":   {Namespace: "huddle-go-dev", Whole: true, Floor: true},
		"whole huddle-go-prod-agents":      {Namespace: "huddle-go-prod-agents", Whole: true, Floor: true},
		"whole proj-abc as a grant":        {Namespace: "proj-abc", Whole: true, Floor: true},
		"whole cilium-secrets as a grant":  {Namespace: "cilium-secrets", Whole: true, Floor: true},
		"whole ingress-nginx as a grant":   {Namespace: "ingress-nginx", Whole: true, Floor: true},
		"service ingress-nginx as a grant": {Namespace: "ingress-nginx", Selector: map[string]string{"app": "c"}, Port: 80, Floor: true},
		"whole common-secrets as a grant":  {Namespace: "common-secrets", Whole: true, Floor: true},
		"service huddle-go-dev as a grant": {Namespace: "huddle-go-dev", Selector: map[string]string{"app": "postgres"}, Port: 5432, Floor: true},
		"whole kube-system not a grant":    {Namespace: "kube-system", Whole: true},
		"whole huddle not a grant":         {Namespace: "huddle", Whole: true},
		"service kube-system not a grant":  {Namespace: "kube-system", Selector: sel, Port: 53},
		"whole media flagged as a grant":   {Namespace: "media", Whole: true, Floor: true},
		"service media flagged as a grant": {Namespace: "media", Selector: sel, Port: 53, Floor: true},
		"grant whole with a selector":      {Namespace: "kube-system", Whole: true, Floor: true, Selector: sel},
		"grant service without a selector": {Namespace: "kube-system", Port: 53, Floor: true},
	} {
		if err := d.validateServiceEgress([]runtime.ServiceEndpoint{ep}); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	// The same rule, granted or not, builds the same peer.
	grant := runtime.ServiceEndpoint{Namespace: "kube-system", Selector: sel, Port: 53, Floor: true}
	s := spec()
	s.ServiceEgress = []runtime.ServiceEndpoint{grant}
	np := d.NetworkPolicy(launch, s)
	last := np.Spec.Egress[len(np.Spec.Egress)-1]
	if len(last.To) != 1 || last.To[0].NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] != "kube-system" ||
		!reflect.DeepEqual(last.To[0].PodSelector.MatchLabels, sel) || len(last.Ports) != 1 || last.Ports[0].Port.IntValue() != 53 {
		t.Errorf("a granted Service rule = %+v", last)
	}
	s.ServiceEgress = []runtime.ServiceEndpoint{{Namespace: "huddle", Whole: true, Floor: true}}
	np = d.NetworkPolicy(launch, s)
	last = np.Spec.Egress[len(np.Spec.Egress)-1]
	if len(last.To) != 1 || last.To[0].PodSelector != nil || len(last.Ports) != 0 ||
		last.To[0].NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] != "huddle" {
		t.Errorf("a granted whole-namespace rule = %+v", last)
	}
	// And Start accepts a launch carrying one.
	s.ServiceEgress = []runtime.ServiceEndpoint{grant}
	d2, _ := launchEgressDriver(t)
	if _, err := d2.Start(context.Background(), launch, s, dial()); err != nil {
		t.Errorf("Start refused a floor grant: %v", err)
	}
}

// injectedDriver is a driver whose prefix admits a toolbox image and the
// harness CLI image (IMM-3087).
func injectedDriver(t *testing.T) (*Driver, runtime.Spec) {
	t.Helper()
	const prefix = "192.168.77.10:30500/huddle-go-harness-"
	d, err := New(Options{Client: fake.NewClientset(), Namespace: ns, ImageRepo: repo, ImagePrefix: prefix, Hub: hub(), PollInterval: 5 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	s := spec()
	s.Image = prefix + "debian@sha256:" + strings.Repeat("c", 64)
	s.HarnessCLIImage = prefix + "cli@sha256:" + strings.Repeat("d", 64)
	return d, s
}

// TestInjectedPod (IMM-3087): a launch with a harness CLI image gets an init
// container that copies /harness into an emptyDir, which the agent container
// mounts read-only and starts the harness from; both containers keep the
// toolbox contract's security context.
func TestInjectedPod(t *testing.T) {
	d, s := injectedDriver(t)
	pod := d.Pod(launch, s, dial())
	ps := pod.Spec
	if len(ps.InitContainers) != 1 || len(ps.Containers) != 1 {
		t.Fatalf("init %d containers %d, want one each", len(ps.InitContainers), len(ps.Containers))
	}
	init, c := ps.InitContainers[0], ps.Containers[0]
	if init.Name != "harness-cli" || init.Name == c.Name {
		t.Errorf("init container name %q (agent %q)", init.Name, c.Name)
	}
	if init.Image != s.HarnessCLIImage || c.Image != s.Image {
		t.Errorf("images: init %q agent %q", init.Image, c.Image)
	}
	if want := []string{"cp", "-R", "/harness/.", "/mnt/harness/"}; !reflect.DeepEqual(init.Command, want) {
		t.Errorf("init command = %v, want %v", init.Command, want)
	}
	if len(init.EnvFrom) != 0 || len(init.Env) != 0 {
		t.Errorf("init container has env %v / %v, want none (no Secret)", init.Env, init.EnvFrom)
	}
	if len(init.VolumeMounts) != 1 || init.VolumeMounts[0].Name != "harness" || init.VolumeMounts[0].MountPath != "/mnt/harness" || init.VolumeMounts[0].ReadOnly {
		t.Errorf("init mounts = %+v, want the harness emptyDir, writable, at /mnt/harness", init.VolumeMounts)
	}
	var vol *corev1.Volume
	for i := range ps.Volumes {
		if ps.Volumes[i].Name == "harness" {
			vol = &ps.Volumes[i]
		}
	}
	if vol == nil || vol.EmptyDir == nil || vol.EmptyDir.Medium != "" || vol.EmptyDir.SizeLimit == nil {
		t.Fatalf("harness volume = %+v, want a bounded disk emptyDir", vol)
	}
	var mount *corev1.VolumeMount
	for i := range c.VolumeMounts {
		if c.VolumeMounts[i].Name == "harness" {
			mount = &c.VolumeMounts[i]
		}
	}
	if mount == nil || mount.MountPath != "/harness" || !mount.ReadOnly {
		t.Errorf("agent harness mount = %+v, want /harness readOnly", mount)
	}
	if want := []string{"/harness/bin/node", "/harness/lib/main.mjs"}; !reflect.DeepEqual(c.Command, want) {
		t.Errorf("agent command = %v, want %v", c.Command, want)
	}
	env := map[string]string{}
	for _, e := range c.Env {
		env[e.Name] = e.Value
	}
	if env["HUDDLE_CLAUDE_CLI"] != "/harness/claude" || env["CLAUDE_CONFIG_DIR"] != "/sessions" || env["NODE_ENV"] != "production" || env["HOME"] != "/sessions/home" {
		t.Errorf("agent env = %v", env)
	}
	for name, ctr := range map[string]corev1.Container{"init": init, "agent": c} {
		sc := ctr.SecurityContext
		if sc == nil || sc.RunAsNonRoot == nil || !*sc.RunAsNonRoot || sc.RunAsUser == nil || *sc.RunAsUser != 10001 || sc.RunAsGroup == nil || *sc.RunAsGroup != 10001 ||
			sc.Privileged == nil || *sc.Privileged || sc.AllowPrivilegeEscalation == nil || *sc.AllowPrivilegeEscalation ||
			sc.ReadOnlyRootFilesystem == nil || !*sc.ReadOnlyRootFilesystem ||
			sc.Capabilities == nil || !reflect.DeepEqual(sc.Capabilities.Drop, []corev1.Capability{"ALL"}) || len(sc.Capabilities.Add) != 0 ||
			sc.SeccompProfile == nil || sc.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
			t.Errorf("%s securityContext = %+v", name, sc)
		}
	}
	for _, r := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
		if q := init.Resources.Requests[r]; q.IsZero() {
			t.Errorf("init has no %s request", r)
		}
		if q := init.Resources.Limits[r]; q.IsZero() {
			t.Errorf("init has no %s limit", r)
		}
	}
	// IMM-3142: the copy's page cache is charged to the init container, and
	// 128Mi was OOMKilled on prod. At least 512Mi, and still well under the
	// agent container's limit so it adds no quota.
	if lim := init.Resources.Limits[corev1.ResourceMemory]; lim.Cmp(resource.MustParse("512Mi")) < 0 || lim.Cmp(resource.MustParse("1Gi")) > 0 {
		t.Errorf("init memory limit %s, want 512Mi to 1Gi", lim.String())
	}
	// The writable paths of the agent container are still only these.
	writable := map[string]bool{}
	for _, m := range c.VolumeMounts {
		if !m.ReadOnly {
			writable[m.MountPath] = true
		}
	}
	for _, p := range []string{"/workspace", "/sessions", "/tmp"} {
		if !writable[p] {
			t.Errorf("%s is not writable", p)
		}
	}
	for p := range writable {
		if p != "/workspace" && p != "/sessions" && p != "/tmp" && p != TokenMountPath {
			t.Errorf("agent container has an extra writable mount %s", p)
		}
	}
	// A project env cannot redirect the CLI path.
	s.Env["HUDDLE_CLAUDE_CLI"] = "/tmp/evil"
	if v, ok := d.Secret(launch, s, dial()).Data["HUDDLE_CLAUDE_CLI"]; ok {
		t.Errorf("the Secret carries HUDDLE_CLAUDE_CLI = %q", v)
	}
}

// TestStockPodIsNotInjected: no harness CLI image, no init container, no
// harness volume and no command, so the stock path is unchanged.
func TestStockPodIsNotInjected(t *testing.T) {
	d, _, _ := newDriver(t)
	pod := d.Pod(launch, spec(), dial())
	if len(pod.Spec.InitContainers) != 0 || len(pod.Spec.Containers[0].Command) != 0 {
		t.Errorf("init %d, command %v", len(pod.Spec.InitContainers), pod.Spec.Containers[0].Command)
	}
	for _, v := range pod.Spec.Volumes {
		if v.Name == "harness" {
			t.Error("a stock pod has a harness volume")
		}
	}
	for _, e := range pod.Spec.Containers[0].Env {
		if e.Name == "HUDDLE_CLAUDE_CLI" || e.Name == "NODE_ENV" {
			t.Errorf("a stock pod sets %s", e.Name)
		}
	}
}

// TestInjectedLaunchRefusals: the harness CLI image must be a catalog image
// (digest-pinned under the prefix), and a launch refused for it makes no API
// call.
func TestInjectedLaunchRefusals(t *testing.T) {
	d, s := injectedDriver(t)
	for name, img := range map[string]string{
		"a tag":           "192.168.77.10:30500/huddle-go-harness-cli:latest",
		"another prefix":  "evil.example/cli@sha256:" + strings.Repeat("d", 64),
		"a short digest":  "192.168.77.10:30500/huddle-go-harness-cli@sha256:abc",
		"the stock image": image,
	} {
		bad := s
		bad.HarnessCLIImage = img
		if _, err := d.Start(context.Background(), launch, bad, dial()); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	// No prefix at all: nothing is a catalog image.
	d2, _, _ := newDriver(t)
	if _, err := d2.Start(context.Background(), launch, s, dial()); err == nil {
		t.Error("an injected launch ran with no ImagePrefix set")
	}
}

// IMM-3142: a pod whose harness-cli init container was OOMKilled fails with the
// agent container still waiting; its reason names the init container.
func TestStatusOfFailedInitContainer(t *testing.T) {
	t.Parallel()
	pod := &corev1.Pod{Status: corev1.PodStatus{
		Phase: corev1.PodFailed,
		InitContainerStatuses: []corev1.ContainerStatus{{Name: HarnessCLIContainerName, State: corev1.ContainerState{
			Terminated: &corev1.ContainerStateTerminated{Reason: "OOMKilled", ExitCode: 137}}}},
		ContainerStatuses: []corev1.ContainerStatus{{Name: "harness", State: corev1.ContainerState{
			Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}}}},
	}}
	if got, want := statusOf(pod).Reason, "init harness-cli: OOMKilled exit 137"; got != want {
		t.Errorf("reason = %q, want %q", got, want)
	}
	// An init container that completed does not mask the agent's own exit.
	pod.Status.InitContainerStatuses[0].State.Terminated = &corev1.ContainerStateTerminated{Reason: "Completed"}
	pod.Status.ContainerStatuses[0].State = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 1}}
	if got, want := statusOf(pod).Reason, "Error exit 1"; got != want {
		t.Errorf("reason = %q, want %q", got, want)
	}
}

// IMM-3202: a pod the cluster ended (evicted, OOMKilled, SIGKILLed, deleted
// under the harness) exits with runtime.ErrInfraKilled; a harness that
// crashed on its own, or an init container that died, does not.
func TestExitOfInfraKill(t *testing.T) {
	t.Parallel()
	agent := func(reason string, code int32) []corev1.ContainerStatus {
		return []corev1.ContainerStatus{{Name: "harness", State: corev1.ContainerState{
			Terminated: &corev1.ContainerStateTerminated{Reason: reason, ExitCode: code}}}}
	}
	for _, tc := range []struct {
		name  string
		pod   *corev1.Pod
		infra bool
	}{
		{"evicted", &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted", ContainerStatuses: agent("Error", 137)}}, true},
		{"evicted, containers not terminated", &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted"}}, true},
		{"OOMKilled", &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodFailed, ContainerStatuses: agent("OOMKilled", 137)}}, true},
		{"exit 137", &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodFailed, ContainerStatuses: agent("Error", 137)}}, true},
		{"node lost", &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodFailed, Reason: "NodeLost"}}, true},
		{"crash exit 1", &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodFailed, ContainerStatuses: agent("Error", 1)}}, false},
		{"init container OOMKilled", &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodFailed,
			InitContainerStatuses: []corev1.ContainerStatus{{Name: HarnessCLIContainerName, State: corev1.ContainerState{
				Terminated: &corev1.ContainerStateTerminated{Reason: "OOMKilled", ExitCode: 137}}}},
			ContainerStatuses: []corev1.ContainerStatus{{Name: "harness", State: corev1.ContainerState{
				Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}}}}}}, false},
	} {
		exit, terminal := exitOf(statusOf(tc.pod))
		if !terminal || runtime.IsInfraKilled(exit) != tc.infra {
			t.Errorf("%s: exit %v terminal %v, want infra kill %v", tc.name, exit, terminal, tc.infra)
		}
	}
	if exit, _ := exitOf(statusOf(nil)); !runtime.IsInfraKilled(exit) {
		t.Errorf("pod deleted: exit %v, want an infra kill", exit)
	}
	if exit, _ := exitOf(statusOf(&corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodSucceeded}})); exit != nil {
		t.Errorf("clean exit = %v", exit)
	}
}

// TestPodTypeAndEnvLabels pins IMM-3203: every pod is huddle-go/type=agent,
// and huddle-go/env is there only when the driver was given one.
func TestPodTypeAndEnvLabels(t *testing.T) {
	d, _, _ := newDriver(t)
	l := d.Pod(launch, spec(), dial()).Labels
	if l[TypeLabel] != "agent" {
		t.Errorf("type label = %q, want agent", l[TypeLabel])
	}
	if v, ok := l[EnvLabel]; ok {
		t.Errorf("env label %q set with no env configured", v)
	}
	d2, err := New(Options{Client: fake.NewClientset(), Namespace: ns, ImageRepo: repo, Hub: hub(), Env: "prod"})
	if err != nil {
		t.Fatal(err)
	}
	l = d2.Pod(launch, spec(), dial()).Labels
	if l[TypeLabel] != "agent" || l[EnvLabel] != "prod" {
		t.Errorf("labels = %v, want type=agent env=prod", l)
	}
	if _, err := New(Options{Client: fake.NewClientset(), Namespace: ns, ImageRepo: repo, Hub: hub(), Env: "not a label"}); err == nil {
		t.Error("an env that is not a label value was accepted")
	}
}

// TestPodPlacementAndMemoryRequest pins IMM-3205: the configured preferred
// node affinity and memory request reach the agent and login pods, nothing
// is added when unset, and the request is a floor under an image's own.
func TestPodPlacementAndMemoryRequest(t *testing.T) {
	plain, _, _ := newDriver(t)
	p := plain.Pod(launch, spec(), dial())
	if p.Spec.Affinity != nil {
		t.Errorf("affinity = %+v with none configured", p.Spec.Affinity)
	}
	if q := p.Spec.Containers[0].Resources.Requests[corev1.ResourceMemory]; q.Cmp(resource.MustParse(DefaultMemoryRequest)) != 0 {
		t.Errorf("memory request = %s unconfigured, want %s", q.String(), DefaultMemoryRequest)
	}

	d, _ := newDriverWith(t, func(o *Options) {
		o.MemoryRequest = "3Gi"
		o.PreferredNodes = "node.immutablesoftware.dev/class NotIn laptop"
	})
	p = d.Pod(launch, spec(), dial())
	terms := p.Spec.Affinity.NodeAffinity.PreferredDuringSchedulingIgnoredDuringExecution
	if len(terms) != 1 || terms[0].Weight != 100 || p.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution != nil {
		t.Fatalf("affinity = %+v, want one preferred term and no required one", p.Spec.Affinity)
	}
	if e := terms[0].Preference.MatchExpressions; len(e) != 1 || e[0].Key != "node.immutablesoftware.dev/class" ||
		e[0].Operator != corev1.NodeSelectorOpNotIn || len(e[0].Values) != 1 || e[0].Values[0] != "laptop" {
		t.Errorf("expression = %+v", e)
	}
	login := d.Pod(launch, loginSpec(runtime.LoginActionLogin), dial())
	if login.Spec.Affinity == nil || len(login.Spec.Affinity.NodeAffinity.PreferredDuringSchedulingIgnoredDuringExecution) != 1 {
		t.Errorf("login pod affinity = %+v, want the same preferred term", login.Spec.Affinity)
	}
	// The login pod keeps the driver's own request, not the agent floor.
	if q := login.Spec.Containers[0].Resources.Requests[corev1.ResourceMemory]; q.Cmp(resource.MustParse(DefaultMemoryRequest)) != 0 {
		t.Errorf("login pod memory request = %s, want %s", q.String(), DefaultMemoryRequest)
	}

	// The configured request is the default and a floor under an image's own.
	for name, c := range map[string]struct {
		res  runtime.Resources
		want string
	}{
		"default (2Gi limit)":     {runtime.Resources{}, "2Gi"},
		"raised limit":            {runtime.Resources{MemoryLimit: "6Gi"}, "3Gi"},
		"image below the floor":   {runtime.Resources{MemoryRequest: "1Gi", MemoryLimit: "6Gi"}, "3Gi"},
		"image above the floor":   {runtime.Resources{MemoryRequest: "4Gi", MemoryLimit: "8Gi"}, "4Gi"},
		"limit below the floor":   {runtime.Resources{MemoryLimit: "2Gi", MemoryRequest: "1Gi"}, "2Gi"},
		"small limit, no request": {runtime.Resources{MemoryLimit: "256Mi"}, "256Mi"},
	} {
		got := d.resourcesFor(c.res).Requests[corev1.ResourceMemory]
		if got.Cmp(resource.MustParse(c.want)) != 0 {
			t.Errorf("%s: memory request = %s, want %s", name, got.String(), c.want)
		}
	}
}

// TestNewRefusesBadPlacement: a malformed affinity term, or a bad quantity refuses New, so the API will not start.
func TestNewRefusesBadPlacement(t *testing.T) {
	for name, mut := range map[string]func(*Options){
		"unknown operator":   func(o *Options) { o.PreferredNodes = "class Sideways laptop" },
		"In without values":  func(o *Options) { o.PreferredNodes = "class In" },
		"Exists with values": func(o *Options) { o.PreferredNodes = "class Exists laptop" },
		"bad key":            func(o *Options) { o.PreferredNodes = "not a key NotIn laptop" },
		"bad value":          func(o *Options) { o.PreferredNodes = "class NotIn lap top!" },
		"one word":           func(o *Options) { o.PreferredNodes = "class" },
		"bad quantity":       func(o *Options) { o.MemoryRequest = "lots" },
		"zero quantity":      func(o *Options) { o.MemoryRequest = "0" },
	} {
		o := Options{Client: fake.NewClientset(), Namespace: ns, ImageRepo: repo, Hub: hub()}
		mut(&o)
		if _, err := New(o); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	a, err := ParsePreferredNodes("a NotIn x,y; b Exists ;")
	if err != nil || len(a.NodeAffinity.PreferredDuringSchedulingIgnoredDuringExecution) != 2 {
		t.Errorf("two terms = %+v, %v", a, err)
	}
}
