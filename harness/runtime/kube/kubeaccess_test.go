// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package kube

import (
	"context"
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// Kubernetes API access (IMM-2763): every launch runs as its project's
// ServiceAccount with the driver's one-hour token volume and may reach the one
// configured API server endpoint.

var apiserver = Endpoint{CIDR: "192.168.77.10/32", Port: 6443}

func newKubeDriver(t *testing.T) (*Driver, *fake.Clientset) {
	t.Helper()
	d, cs := newDriverWith(t, func(o *Options) { o.APIServer = apiserver })
	return d, cs
}

func TestEveryPodRunsAsItsProjectsServiceAccount(t *testing.T) {
	d, _ := newKubeDriver(t)
	s := spec()
	p := d.Pod(launch, s, dial())
	if p.Spec.ServiceAccountName != "proj-"+project {
		t.Errorf("service account = %q, want proj-%s", p.Spec.ServiceAccountName, project)
	}
	// Automount stays false: the injected token would last a year. The
	// driver writes its own volume, one hour, default audience.
	if p.Spec.AutomountServiceAccountToken == nil || *p.Spec.AutomountServiceAccountToken {
		t.Errorf("automount = %v, want false", p.Spec.AutomountServiceAccountToken)
	}
	var tok *corev1.ProjectedVolumeSource
	for _, v := range p.Spec.Volumes {
		if v.Secret != nil {
			t.Errorf("volume %s is a secret", v.Name)
		}
		if v.Projected != nil {
			if v.Name != TokenVolume || tok != nil {
				t.Errorf("unexpected projected volume %s", v.Name)
			}
			tok = v.Projected
		}
	}
	if tok == nil || len(tok.Sources) != 3 {
		t.Fatalf("token volume = %+v, want three sources", tok)
	}
	if st := tok.Sources[0].ServiceAccountToken; st == nil || st.ExpirationSeconds == nil || *st.ExpirationSeconds != 3600 || st.Audience != "" || st.Path != "token" {
		t.Errorf("token source = %+v, want one hour, default audience, path token", st)
	}
	if cm := tok.Sources[1].ConfigMap; cm == nil || cm.Name != "kube-root-ca.crt" {
		t.Errorf("ca source = %+v", cm)
	}
	if d := tok.Sources[2].DownwardAPI; d == nil || len(d.Items) != 1 || d.Items[0].FieldRef.FieldPath != "metadata.namespace" {
		t.Errorf("namespace source = %+v", d)
	}
	var mounted bool
	for _, m := range p.Spec.Containers[0].VolumeMounts {
		if m.Name == TokenVolume {
			mounted = m.MountPath == TokenMountPath && m.ReadOnly
		}
	}
	if !mounted {
		t.Error("the token volume is not mounted read-only at the standard path")
	}
	np := d.NetworkPolicy(launch, s)
	var rules []string
	for _, r := range np.Spec.Egress {
		if len(r.To) == 1 && r.To[0].IPBlock != nil && r.To[0].IPBlock.CIDR == apiserver.CIDR {
			if len(r.Ports) != 1 || r.Ports[0].Port.IntValue() != 6443 || *r.Ports[0].Protocol != corev1.ProtocolTCP || len(r.To[0].IPBlock.Except) != 0 {
				t.Errorf("apiserver rule = %+v, want exactly TCP 6443", r)
			}
			rules = append(rules, r.To[0].IPBlock.CIDR)
		}
	}
	if len(rules) != 1 {
		t.Errorf("%d apiserver rules, want 1", len(rules))
	}
}

func TestNewRefusesABadAPIServerEndpoint(t *testing.T) {
	for name, e := range map[string]Endpoint{
		"public host":  {CIDR: "160.79.104.10/32", Port: 6443},
		"a /24":        {CIDR: "192.168.77.0/24", Port: 6443},
		"loopback":     {CIDR: "127.0.0.1/32", Port: 6443},
		"no port":      {CIDR: "192.168.77.10/32", Port: 0},
		"port too big": {CIDR: "192.168.77.10/32", Port: 65536},
		"not a cidr":   {CIDR: "192.168.77.10", Port: 6443},
	} {
		if _, err := New(Options{Client: fake.NewClientset(), Namespace: ns, ImageRepo: repo, Hub: hub(), APIServer: e}); err == nil {
			t.Errorf("%s: New accepted %+v", name, e)
		}
	}
}

func TestStartMakesTheServiceAccountFirst(t *testing.T) {
	d, cs := newKubeDriver(t)
	s := spec()
	h, err := d.Start(context.Background(), launch, s, dial())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Stop(context.Background()) }()
	var order []string
	for _, a := range cs.Actions() {
		if a.GetVerb() == "create" {
			order = append(order, a.GetResource().Resource)
		}
	}
	if want := []string{"serviceaccounts", "pods", "networkpolicies", "secrets"}; !reflect.DeepEqual(order, want) {
		t.Errorf("create order = %v, want %v (the pod is refused without its account)", order, want)
	}
	sa, err := cs.CoreV1().ServiceAccounts(ns).Get(context.Background(), "proj-"+project, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if sa.Labels[ProjectLabel] != project || sa.Labels[PartOfLabel] != PartOfValue || len(sa.Secrets) != 0 || len(sa.ImagePullSecrets) != 0 {
		t.Errorf("service account = %+v", sa.ObjectMeta)
	}
}

func TestEnsureServiceAccountIsIdempotent(t *testing.T) {
	d, cs := newKubeDriver(t)
	for i := 0; i < 2; i++ {
		if err := d.EnsureServiceAccount(context.Background(), project); err != nil {
			t.Fatalf("ensure %d: %v", i, err)
		}
	}
	l, err := cs.CoreV1().ServiceAccounts(ns).List(context.Background(), metav1.ListOptions{})
	if err != nil || len(l.Items) != 1 {
		t.Fatalf("%d accounts, %v", len(l.Items), err)
	}
	// Only create is used: no get, update or patch.
	for _, a := range cs.Actions() {
		if v := a.GetVerb(); a.GetResource().Resource == "serviceaccounts" && v != "create" && v != "list" {
			t.Errorf("verb %s on service accounts; the API's role grants create and delete only", v)
		}
	}
}

func TestEnsureServiceAccountFailureIsReported(t *testing.T) {
	d, cs := newKubeDriver(t)
	cs.PrependReactor("create", "serviceaccounts", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
		return true, nil, apierrors.NewForbidden(corev1.Resource("serviceaccounts"), "x", nil)
	})
	if err := d.EnsureServiceAccount(context.Background(), project); err == nil {
		t.Error("a refused create was swallowed")
	}
	s := spec()
	if _, err := d.Start(context.Background(), launch, s, dial()); err == nil {
		t.Error("Start went on without the account")
	}
	for _, a := range cs.Actions() {
		if a.GetVerb() == "create" && a.GetResource().Resource == "pods" {
			t.Error("a pod was made without its account")
		}
	}
}

func TestRemoveServiceAccount(t *testing.T) {
	d, cs := newKubeDriver(t)
	other := "11111111-1111-4111-8111-111111111111"
	for _, p := range []string{project, other} {
		if err := d.EnsureServiceAccount(context.Background(), p); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.RemoveServiceAccount(context.Background(), project); err != nil {
		t.Fatal(err)
	}
	// A second delete finds it gone and is not an error.
	if err := d.RemoveServiceAccount(context.Background(), project); err != nil {
		t.Errorf("delete of a missing account = %v", err)
	}
	l, _ := cs.CoreV1().ServiceAccounts(ns).List(context.Background(), metav1.ListOptions{})
	if len(l.Items) != 1 || l.Items[0].Name != "proj-"+other {
		t.Errorf("left %v, want only proj-%s", l.Items, other)
	}
	cs.PrependReactor("delete", "serviceaccounts", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
		return true, nil, apierrors.NewForbidden(corev1.Resource("serviceaccounts"), "x", nil)
	})
	if err := d.RemoveServiceAccount(context.Background(), other); err == nil {
		t.Error("a refused delete was swallowed")
	}
	if err := d.RemoveServiceAccount(context.Background(), "../x"); err == nil {
		t.Error("a bad project id was accepted")
	}
	if err := d.EnsureServiceAccount(context.Background(), "../x"); err == nil {
		t.Error("a bad project id was accepted")
	}
}

func TestServiceAccountSubject(t *testing.T) {
	if got, want := ServiceAccountSubject("huddle-go-agents", project), "system:serviceaccount:huddle-go-agents:proj-"+project; got != want {
		t.Errorf("subject = %q, want %q", got, want)
	}
}

// With no endpoint configured the launch goes ahead, without the rule: fail
// open on the egress only, never on the account.
func TestLaunchWithoutAnAPIServerEndpointHasNoRuleButHasTheAccount(t *testing.T) {
	d, cs, _ := newDriver(t)
	p := d.Pod(launch, spec(), dial())
	if p.Spec.ServiceAccountName != "proj-"+project {
		t.Errorf("account = %q", p.Spec.ServiceAccountName)
	}
	for _, r := range d.NetworkPolicy(launch, spec()).Spec.Egress {
		if len(r.To) == 1 && r.To[0].IPBlock != nil && r.To[0].IPBlock.CIDR == apiserver.CIDR {
			t.Errorf("an apiserver rule with none configured: %+v", r)
		}
	}
	h, err := d.Start(context.Background(), launch, spec(), dial())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Stop(context.Background()) }()
	if _, err := cs.CoreV1().ServiceAccounts(ns).Get(context.Background(), "proj-"+project, metav1.GetOptions{}); err != nil {
		t.Errorf("account not made: %v", err)
	}
}

// Every project's launch has the rule when the endpoint is set, scratch ones too.
func TestEveryLaunchHasTheAPIServerRule(t *testing.T) {
	d, _ := newKubeDriver(t)
	for _, scratch := range []bool{false, true} {
		s := spec()
		s.Scratch = scratch
		n := 0
		for _, r := range d.NetworkPolicy(launch, s).Spec.Egress {
			if len(r.To) == 1 && r.To[0].IPBlock != nil && r.To[0].IPBlock.CIDR == apiserver.CIDR {
				n++
			}
		}
		if n != 1 {
			t.Errorf("scratch=%v: %d apiserver rules, want 1", scratch, n)
		}
	}
}
