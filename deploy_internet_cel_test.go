package huddle

import (
	"net"
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/andrewmyhre/huddle/egress"
	"github.com/andrewmyhre/huddle/harness/runtime/kube"
)

// A project's internet egress (IMM-2486, ADR 0002 section 10) through the
// netpol policy's CEL, in both environments: the driver's real output is
// admitted, and each way of making the rule wider is refused by a false
// validation. IPv6 is not offered, so any ::/0 rule is refused.

// cidrListLiteral is a list of CIDRs as the CEL list literal the netpol
// policy's variables hold.
func cidrListLiteral(l []string) string { return "['" + strings.Join(l, "', '") + "']" }

// TestNetpolInternetExceptIsTheAPIs pins variables.internetExceptV4 in both
// environments to the egress package's list, so admission admits exactly
// what the driver builds, and says there is no IPv6 list.
func TestNetpolInternetExceptIsTheAPIs(t *testing.T) {
	forEachEnv(t, func(t *testing.T, e deployEnv) {
		if got, want := netpolVariable(t, e, "internetExceptV4"), cidrListLiteral(egress.InternetExceptV4()); got != want {
			t.Errorf("%s internetExceptV4 = %q, want %q", e.dir, got, want)
		}
		if got := netpolVariable(t, e, "internetExceptV6"); got != "" {
			t.Errorf("%s has an IPv6 internet except list %q; IPv6 internet egress is not offered", e.dir, got)
		}
	})
}

// TestInternetExceptCoversTheCluster: every address the cluster gives a
// pod, a Service or a node (read from the cluster on 2026-11-19, see
// egress/internet.go), the LAN's hosts and llama-swap is inside an except
// block, and a public address is in none. Each except passes the API
// server's own strict-subset check.
func TestInternetExceptCoversTheCluster(t *testing.T) {
	_, outer, err := net.ParseCIDR(egress.InternetCIDRV4)
	if err != nil {
		t.Fatal(err)
	}
	outerLen, _ := outer.Mask.Size()
	var blocks []*net.IPNet
	for _, c := range egress.InternetExceptV4() {
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			t.Fatalf("%s: %v", c, err)
		}
		if n.String() != c {
			t.Errorf("%s is not canonical (%s)", c, n)
		}
		// The API server's NetworkPolicy check (ValidateIPBlock): each
		// except a strict subset of the cidr, parsed the same way.
		if l, _ := n.Mask.Size(); !outer.Contains(n.IP) || outerLen >= l {
			t.Errorf("%s is not a strict subset of %s, so the API server would refuse the policy", c, egress.InternetCIDRV4)
		}
		blocks = append(blocks, n)
	}
	excepted := func(ip string) bool {
		a := net.ParseIP(ip)
		for _, b := range blocks {
			if b.Contains(a) {
				return true
			}
		}
		return false
	}
	for _, ip := range []string{
		"10.0.0.19", "10.0.1.28", "10.0.2.46", // the nodes' CiliumInternalIPs
		"10.0.0.13", "10.0.0.84", // CoreDNS pods
		"10.96.0.1", "10.96.0.10", "10.111.255.254", // the Service range, kube-dns's ClusterIP
		"192.168.77.10", "192.168.77.67", "192.168.77.68", "192.168.77.69", // the nodes' InternalIPs
		"192.168.77.11", "192.168.78.1", // llama-swap, the router
		"127.0.0.1", "169.254.169.254", "172.17.0.1", "100.64.0.1", "0.0.0.0", "224.0.0.1", "255.255.255.255",
		"192.0.0.8", "198.18.0.1", "198.19.255.254",
	} {
		if !excepted(ip) {
			t.Errorf("%s is reachable through the internet rule", ip)
		}
	}
	for _, ip := range []string{"151.101.0.223", "1.1.1.1", "8.8.8.8", "192.0.2.1", "198.20.0.1"} {
		if excepted(ip) {
			t.Errorf("public %s is excepted", ip)
		}
	}
}

func internetRule(t *testing.T) networkingv1.NetworkPolicyEgressRule {
	t.Helper()
	r := kube.InternetRules()
	if len(r) != 1 {
		t.Fatalf("%d internet rules, want 1 (IPv4 only)", len(r))
	}
	return r[0]
}

// TestNetpolAdmitsTheDriversInternetEgress: the policy the kube driver
// really builds for a launch with InternetEgress is the base policy plus
// the one internet rule, and is admitted in both environments; with the
// toggle off the rule is absent.
func TestNetpolAdmitsTheDriversInternetEgress(t *testing.T) {
	tcp := corev1.ProtocolTCP
	p80, p443 := intstr.FromInt32(80), intstr.FromInt32(443)
	want := []networkingv1.NetworkPolicyEgressRule{
		{To: []networkingv1.NetworkPolicyPeer{{IPBlock: &networkingv1.IPBlock{CIDR: "0.0.0.0/0", Except: egress.InternetExceptV4()}}},
			Ports: []networkingv1.NetworkPolicyPort{{Protocol: &tcp, Port: &p80}, {Protocol: &tcp, Port: &p443}}},
	}
	forEachEnv(t, func(t *testing.T, e deployEnv) {
		nps := loadPolicies(t, e.dir+"/agents-policy.yaml")[e.policy+"harness-netpols"]
		d := celDriverFor(t, e)
		off := d.NetworkPolicy(celLaunch, celSpec())
		s := celSpec()
		s.InternetEgress = true
		on := d.NetworkPolicy(celLaunch, s)
		if got := on.Spec.Egress[len(off.Spec.Egress):]; !reflect.DeepEqual(got, want) {
			t.Fatalf("internet rules = %+v, want %+v", got, want)
		}
		if !reflect.DeepEqual(on.Spec.Egress[:len(off.Spec.Egress)], off.Spec.Egress) {
			t.Error("the toggle changed the other rules")
		}
		for _, r := range off.Spec.Egress {
			if r.To[0].IPBlock != nil && r.To[0].IPBlock.Except != nil {
				t.Errorf("with the toggle off the policy has an except rule: %+v", r)
			}
		}
		v := nps.eval(t, "CREATE", e.apiUser(), on, nil)
		mustAllow(t, "driver output with internet egress", v)
		if v.cost == 0 || v.cost > celPerCallLimit/10 {
			t.Errorf("a validation cost %d, want 1 to %d", v.cost, celPerCallLimit/10)
		}
		t.Logf("highest validation cost %d", v.cost)
		mustAllow(t, "delete", nps.eval(t, "DELETE", e.apiUser(), nil, on))
		// And beside a project Service rule.
		mustAllow(t, "with a Service rule", nps.eval(t, "CREATE", e.apiUser(), netpolWith(t, e, append(want, tv())...), nil))
	})
}

// TestNetpolRefusesInternetMutants: each way of making the internet rule
// wider than the driver's, or other than it, and any ::/0 rule, is refused
// by a false validation (not an evaluation error), in both environments.
// Each term of the branch has at least one mutant here.
func TestNetpolRefusesInternetMutants(t *testing.T) {
	tcp, udp, sctp := corev1.ProtocolTCP, corev1.ProtocolUDP, corev1.ProtocolSCTP
	mut := func(f func(r *networkingv1.NetworkPolicyEgressRule)) networkingv1.NetworkPolicyEgressRule {
		r := internetRule(t)
		f(&r)
		return r
	}
	port := func(n int32) *intstr.IntOrString { p := intstr.FromInt32(n); return &p }
	v6 := func(except []string) networkingv1.NetworkPolicyEgressRule {
		return mut(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].IPBlock = &networkingv1.IPBlock{CIDR: "::/0", Except: except}
		})
	}
	mutants := map[string]networkingv1.NetworkPolicyEgressRule{
		"no except": mut(func(r *networkingv1.NetworkPolicyEgressRule) { r.To[0].IPBlock.Except = nil }),
		"except reordered": mut(func(r *networkingv1.NetworkPolicyEgressRule) {
			x := r.To[0].IPBlock.Except
			x[0], x[1] = x[1], x[0]
		}),
		"an except entry too many": mut(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].IPBlock.Except = append(r.To[0].IPBlock.Except, "203.0.113.0/24")
		}),
		// IPv6 is not offered: no ::/0 rule passes, whatever its excepts.
		"::/0 with the v4 except list": v6(egress.InternetExceptV4()),
		"::/0 with a v6 except list":   v6([]string{"::/128", "::1/128", "fc00::/7", "fe80::/10", "ff00::/8"}),
		"::/0 with no except":          v6(nil),
		// "a narrower block" (0.0.0.0/1 with this except list) is no longer a
		// mutant: since IMM-2762 it is a valid custom CIDR, since the list
		// holds every floor block it contains (it also names blocks outside it,
		// which only narrow the rule). The custom branch has its own mutants.
		"another block": mut(func(r *networkingv1.NetworkPolicyEgressRule) { r.To[0].IPBlock.CIDR = "192.168.0.0/16" }),
		"an extra port": mut(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.Ports = append(r.Ports, networkingv1.NetworkPolicyPort{Protocol: &tcp, Port: port(22)})
		}),
		"one port only": mut(func(r *networkingv1.NetworkPolicyEgressRule) { r.Ports = r.Ports[1:] }),
		"ports swapped": mut(func(r *networkingv1.NetworkPolicyEgressRule) { r.Ports[0], r.Ports[1] = r.Ports[1], r.Ports[0] }),
		"80 to 22":      mut(func(r *networkingv1.NetworkPolicyEgressRule) { r.Ports[0].Port = port(22) }),
		"443 to 22":     mut(func(r *networkingv1.NetworkPolicyEgressRule) { r.Ports[1].Port = port(22) }),
		"udp 80":        mut(func(r *networkingv1.NetworkPolicyEgressRule) { r.Ports[0].Protocol = &udp }),
		"udp 443":       mut(func(r *networkingv1.NetworkPolicyEgressRule) { r.Ports[1].Protocol = &udp }),
		"sctp 443":      mut(func(r *networkingv1.NetworkPolicyEgressRule) { r.Ports[1].Protocol = &sctp }),
		"udp 53 added": mut(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.Ports = append(r.Ports, networkingv1.NetworkPolicyPort{Protocol: &udp, Port: port(53)})
		}),
		"named port": mut(func(r *networkingv1.NetworkPolicyEgressRule) { p := intstr.FromString("http"); r.Ports[0].Port = &p }),
		"port as a numeric string": mut(func(r *networkingv1.NetworkPolicyEgressRule) {
			p := intstr.FromString("443")
			r.Ports[1].Port = &p
		}),
		"endPort":     mut(func(r *networkingv1.NetworkPolicyEgressRule) { e := int32(8443); r.Ports[1].EndPort = &e }),
		"no ports":    mut(func(r *networkingv1.NetworkPolicyEgressRule) { r.Ports = nil }),
		"no protocol": mut(func(r *networkingv1.NetworkPolicyEgressRule) { r.Ports[0].Protocol = nil }),
		"plus a namespace selector": mut(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].NamespaceSelector = &metav1.LabelSelector{}
		}),
		"plus a pod selector": mut(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].PodSelector = &metav1.LabelSelector{}
		}),
		"an empty peer": mut(func(r *networkingv1.NetworkPolicyEgressRule) { r.To[0] = networkingv1.NetworkPolicyPeer{} }),
		"two peers": mut(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To = append(r.To, internetRule(t).To[0])
		}),
	}
	// A narrower except list: each entry left out, one at a time.
	for i, c := range egress.InternetExceptV4() {
		mutants["missing except "+c] = mut(func(r *networkingv1.NetworkPolicyEgressRule) {
			r.To[0].IPBlock.Except = append(r.To[0].IPBlock.Except[:i:i], r.To[0].IPBlock.Except[i+1:]...)
		})
	}
	forEachEnv(t, func(t *testing.T, e deployEnv) {
		nps := loadPolicies(t, e.dir+"/agents-policy.yaml")[e.policy+"harness-netpols"]
		// The control: the unmutated rule is admitted through the same path.
		mustAllow(t, "control", nps.eval(t, "CREATE", e.apiUser(), netpolWith(t, e, internetRule(t)), nil))
		for name, r := range mutants {
			mustRefuse(t, name, nps.eval(t, "CREATE", e.apiUser(), netpolWith(t, e, r), nil))
		}
	})
}
