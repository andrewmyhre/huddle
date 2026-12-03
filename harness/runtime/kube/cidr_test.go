package kube

import (
	"context"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/andrewmyhre/huddle/harness/runtime"
)

// Custom CIDR egress rules (IMM-2762) in the driver: the rule it builds and
// the floor it refuses with, before any API call.

var testFloorCIDRs = []string{"10.0.0.0/8", "10.96.0.0/12", "172.16.0.0/12", "192.168.77.10/32", "192.168.77.67/32", "192.168.77.68/32"}

func cidrDriver(t *testing.T, floor []string) (*Driver, *fake.Clientset) {
	t.Helper()
	cs := fake.NewClientset()
	d, err := New(Options{
		Client: cs, Namespace: ns, ImageRepo: repo, Hub: hub(),
		Providers:        []Endpoint{{CIDR: "160.79.104.0/23", Port: 443}},
		EgressFloorCIDRs: floor,
		PollInterval:     5 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	return d, cs
}

// customEgressRules are the policy's rules past the fixed ones (DNS, hub and
// the one provider).
func customEgressRules(np *networkingv1.NetworkPolicy) []networkingv1.NetworkPolicyEgressRule {
	return np.Spec.Egress[3:]
}

// TestNetworkPolicyCIDRRules: each rule shape becomes one ipBlock rule.
func TestNetworkPolicyCIDRRules(t *testing.T) {
	d, _ := cidrDriver(t, testFloorCIDRs)
	s := spec()
	s.ServiceEgress = []runtime.ServiceEndpoint{
		{CIDR: "192.168.77.29/32", Protocol: "tcp", Ports: []int32{80, 8123}},
		{CIDR: "192.168.78.0/24", Protocol: "udp", Ports: []int32{}},
		{CIDR: "192.168.2.0/24", Ports: []int32{}},
		{CIDR: "192.168.77.0/24", Except: []string{"192.168.77.10/32", "192.168.77.67/32", "192.168.77.68/32"}, Protocol: "udp", Ports: []int32{53}},
	}
	rules := customEgressRules(d.NetworkPolicy("l1", s))
	if len(rules) != 4 {
		t.Fatalf("%d custom rules, want 4", len(rules))
	}
	type portShape struct {
		proto corev1.Protocol
		port  int32
	}
	shape := func(r networkingv1.NetworkPolicyEgressRule) []portShape {
		var out []portShape
		for _, p := range r.Ports {
			n := int32(0)
			if p.Port != nil {
				n = p.Port.IntVal
			}
			out = append(out, portShape{*p.Protocol, n})
		}
		return out
	}
	for i, want := range []struct {
		cidr   string
		except []string
		ports  []portShape
	}{
		{"192.168.77.29/32", nil, []portShape{{corev1.ProtocolTCP, 80}, {corev1.ProtocolTCP, 8123}}},
		{"192.168.78.0/24", nil, []portShape{{corev1.ProtocolUDP, 0}}}, // a protocol alone: every UDP port
		{"192.168.2.0/24", nil, nil}, // no ports field: every port, every protocol
		{"192.168.77.0/24", []string{"192.168.77.10/32", "192.168.77.67/32", "192.168.77.68/32"}, []portShape{{corev1.ProtocolUDP, 53}}},
	} {
		r := rules[i]
		if len(r.To) != 1 || r.To[0].IPBlock == nil || r.To[0].NamespaceSelector != nil || r.To[0].PodSelector != nil {
			t.Fatalf("rule %d = %+v, want one ipBlock peer", i, r)
		}
		if b := r.To[0].IPBlock; b.CIDR != want.cidr || !slices.Equal(b.Except, want.except) {
			t.Errorf("rule %d ipBlock = %+v, want %s except %v", i, b, want.cidr, want.except)
		}
		if got := shape(r); !slices.Equal(got, want.ports) {
			t.Errorf("rule %d ports = %v, want %v", i, got, want.ports)
		}
	}
	// The except slice is a copy: editing the policy does not touch the spec.
	rules[3].To[0].IPBlock.Except[0] = "x"
	if s.ServiceEgress[3].Except[0] != "192.168.77.10/32" {
		t.Error("the rule's except list is the spec's slice")
	}
}

// TestCIDREgressRefused: Start refuses, before any API call, a CIDR rule
// that the floor does not allow as written, whatever the API built.
func TestCIDREgressRefused(t *testing.T) {
	lan := []string{"192.168.77.10/32", "192.168.77.67/32", "192.168.77.68/32"}
	for name, ep := range map[string]runtime.ServiceEndpoint{
		"a node":                  {CIDR: "192.168.77.10/32", Ports: []int32{}},
		"a node, with an except":  {CIDR: "192.168.77.10/32", Except: []string{"192.168.77.10/32"}, Ports: []int32{}},
		"inside the pod pool":     {CIDR: "10.4.0.0/16", Ports: []int32{}},
		"inside the services":     {CIDR: "10.96.1.0/24", Ports: []int32{}},
		"loopback":                {CIDR: "127.0.0.1/32", Ports: []int32{}},
		"metadata":                {CIDR: "169.254.169.254/32", Ports: []int32{}},
		"lan /24 with no except":  {CIDR: "192.168.77.0/24", Ports: []int32{}},
		"lan /24 missing a node":  {CIDR: "192.168.77.0/24", Except: lan[:2], Ports: []int32{}},
		"world with no except":    {CIDR: "0.0.0.0/0", Ports: []int32{}},
		"world with a short list": {CIDR: "0.0.0.0/0", Except: []string{"10.0.0.0/8"}, Ports: []int32{}},
		"an extra except":         {CIDR: "192.168.77.0/24", Except: append(slices.Clone(lan), "192.168.77.99/32"), Ports: []int32{}},
		"host bits":               {CIDR: "192.168.77.29/24", Except: lan, Ports: []int32{}},
		"not a cidr":              {CIDR: "lan", Ports: []int32{}},
		"v6 mapped":               {CIDR: "::ffff:192.168.77.10/128", Ports: []int32{}},
		"v6 world":                {CIDR: "::/0", Ports: []int32{}},
		"v6 ula":                  {CIDR: "fd00::/48", Ports: []int32{}},
		"v6 with an except":       {CIDR: "2607:6bc0::/32", Except: []string{"2607:6bc0::/48"}, Ports: []int32{}},
		"protocol upper-case":     {CIDR: "192.168.77.29/32", Protocol: "UDP", Ports: []int32{}},
		"bare address":            {CIDR: "192.168.77.29", Ports: []int32{}},
		"v6 upper-case":           {CIDR: "2607:6BC0::/48", Ports: []int32{}},
		"v6 uncompressed":         {CIDR: "2607:6bc0:0:0:0:0:0:0/48", Ports: []int32{}},
		"protocol sctp":           {CIDR: "192.168.77.29/32", Protocol: "sctp", Ports: []int32{}},
		"ports with no protocol":  {CIDR: "192.168.77.29/32", Ports: []int32{80}},
		"port 0":                  {CIDR: "192.168.77.29/32", Protocol: "tcp", Ports: []int32{0}},
		"port too big":            {CIDR: "192.168.77.29/32", Protocol: "tcp", Ports: []int32{65536}},
		"ports unsorted":          {CIDR: "192.168.77.29/32", Protocol: "tcp", Ports: []int32{80, 22}},
		"ports repeated":          {CIDR: "192.168.77.29/32", Protocol: "tcp", Ports: []int32{22, 22}},
		"seventeen ports":         {CIDR: "192.168.77.29/32", Protocol: "tcp", Ports: []int32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17}},
		"a cidr with a namespace": {CIDR: "192.168.77.29/32", Namespace: "media", Ports: []int32{}},
		"a cidr with a selector":  {CIDR: "192.168.77.29/32", Selector: map[string]string{"a": "b"}, Ports: []int32{}},
		"a cidr with a port":      {CIDR: "192.168.77.29/32", Port: 80, Ports: []int32{}},
		"a cidr and whole":        {CIDR: "192.168.77.29/32", Whole: true, Ports: []int32{}},
		"a cidr and cluster":      {CIDR: "192.168.77.29/32", Cluster: true, Ports: []int32{}},
	} {
		t.Run(name, func(t *testing.T) {
			d, cs := cidrDriver(t, testFloorCIDRs)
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
	// With no floor configured every custom rule is refused, even a harmless one.
	d, cs := cidrDriver(t, nil)
	s := spec()
	s.ServiceEgress = []runtime.ServiceEndpoint{{CIDR: "192.168.77.29/32", Ports: []int32{}}}
	if _, err := d.Start(context.Background(), launch, s, dial()); err == nil {
		t.Error("a driver with no floor started a custom CIDR rule")
	}
	if len(cs.Actions()) != 0 {
		t.Errorf("refused launch made %d API calls", len(cs.Actions()))
	}
	// A bad floor is refused when the driver is made.
	if _, err := New(Options{Client: fake.NewClientset(), Namespace: ns, ImageRepo: repo, Hub: hub(), EgressFloorCIDRs: []string{"10.0.0.1/8"}}); err == nil {
		t.Error("New accepted a floor block with host bits")
	}
}

// TestCIDREgressAllowed: the rules the API builds pass, and count against the
// 64-rule cap with the other shapes.
func TestCIDREgressAllowed(t *testing.T) {
	d, _ := cidrDriver(t, testFloorCIDRs)
	good := []runtime.ServiceEndpoint{
		{CIDR: "192.168.77.29/32", Protocol: "tcp", Ports: []int32{8123}},
		{CIDR: "0.0.0.0/0", Protocol: "tcp", Ports: []int32{443}, Except: []string{"0.0.0.0/8", "127.0.0.0/8", "169.254.0.0/16", "224.0.0.0/4", "240.0.0.0/4",
			"10.0.0.0/8", "10.96.0.0/12", "172.16.0.0/12", "192.168.77.10/32", "192.168.77.67/32", "192.168.77.68/32"}},
		{CIDR: "2607:6bc0::/48", Protocol: "tcp", Ports: []int32{443}},
	}
	if err := d.validateServiceEgress(good); err != nil {
		t.Errorf("good rules refused: %v", err)
	}
	many := make([]runtime.ServiceEndpoint, MaxServiceEgress)
	for i := range many {
		many[i] = runtime.ServiceEndpoint{CIDR: "192.168.5.1/32", Ports: []int32{}}
	}
	if err := d.validateServiceEgress(many); err != nil {
		t.Errorf("%d CIDR rules refused: %v", len(many), err)
	}
	if err := d.validateServiceEgress(append(many, runtime.ServiceEndpoint{CIDR: "192.168.5.2/32", Ports: []int32{}})); err == nil {
		t.Error("one CIDR rule past the cap accepted")
	}
}
