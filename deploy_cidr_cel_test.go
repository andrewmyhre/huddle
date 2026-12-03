package huddle

import (
	"net/netip"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/andrewmyhre/huddle/egress"
	"github.com/andrewmyhre/huddle/harness/runtime"
)

// IMM-2762: the admission policy's custom CIDR branch (ADR 0002 3.2
// amended), evaluated with cel-go against the objects the kube driver builds
// from egress.CIDRFloor rules, and a table of mutants each of which must be
// refused by a validation evaluating to false.
//
// Fidelity limits, stated rather than glossed. Objects are untyped maps, so
// the typed server binding is unverified. The API server's own cost estimate
// for the new branch (it iterates the egress rules, and for each the floor
// list) is unverified: cel-go's actual cost is asserted below, but the server
// applies its own estimator at apply time, which is the owner's apply.

// splitFloorList reads HUDDLE_RUNTIME_KUBERNETES_EGRESS_FLOOR_CIDRS.
func splitFloorList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// cidrFloorFor is the floor an environment's api.yaml configures.
func cidrFloorFor(t *testing.T, e deployEnv) egress.CIDRFloor {
	t.Helper()
	f, err := egress.NewCIDRFloor(splitFloorList(apiEnv(t, e)["HUDDLE_RUNTIME_KUBERNETES_EGRESS_FLOOR_CIDRS"]))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// customRule is the ServiceEndpoint the API builds for a custom CIDR.
func customRule(t *testing.T, f egress.CIDRFloor, cidr, protocol string, ports ...int32) runtime.ServiceEndpoint {
	t.Helper()
	r, err := f.BuildCIDR(cidr, protocol, ports)
	if err != nil {
		t.Fatalf("BuildCIDR(%s): %v", cidr, err)
	}
	return runtime.ServiceEndpoint{CIDR: r.CIDR, Except: r.Except, Protocol: r.Protocol, Ports: r.Ports}
}

// cidrPolicyFor is the driver's policy for a launch carrying eps, in e.
func cidrPolicyFor(t *testing.T, e deployEnv, eps ...runtime.ServiceEndpoint) *networkingv1.NetworkPolicy {
	t.Helper()
	s := celSpec()
	s.ServiceEgress = eps
	return celDriverFor(t, e).NetworkPolicy(celLaunch, s)
}

// TestNetpolFloorCIDRsArePinned: the policy's floorCIDRs literal is exactly
// the floor the API builds from api.yaml's HUDDLE_RUNTIME_KUBERNETES_EGRESS_FLOOR_CIDRS
// (special-use blocks first), in both environments, so the API's except lists
// and admission's check read one list. Mutating either side reddens this.
func TestNetpolFloorCIDRsArePinned(t *testing.T) {
	forEachEnv(t, func(t *testing.T, e deployEnv) {
		quoted := make([]string, 0)
		for _, b := range cidrFloorFor(t, e).Blocks() {
			quoted = append(quoted, "'"+b+"'")
		}
		want := "[" + strings.Join(quoted, ", ") + "]"
		if got := netpolVariable(t, e, "floorCIDRs"); got != want {
			t.Errorf("%s floorCIDRs = %s, want %s", e.dir, got, want)
		}
		if !cidrFloorFor(t, e).Enabled() {
			t.Errorf("%s api.yaml sets no floor CIDRs, so custom CIDRs would be off", e.dir)
		}
	})
}

// TestNetpolAdmitsTheDriversCustomCIDRRules: every shape the API can build.
func TestNetpolAdmitsTheDriversCustomCIDRRules(t *testing.T) {
	forEachEnv(t, func(t *testing.T, e deployEnv) {
		f := cidrFloorFor(t, e)
		nps := loadPolicies(t, e.dir+"/agents-policy.yaml")[e.policy+"harness-netpols"]
		for name, ep := range map[string]runtime.ServiceEndpoint{
			// The motivating case: Home Assistant on the LAN.
			"home assistant":             customRule(t, f, "192.168.77.29/32", "tcp", 8123),
			"router, every port":         customRule(t, f, "192.168.77.1/32", ""),
			"the LAN /24 less the nodes": customRule(t, f, "192.168.77.0/24", "tcp", 8123, 443),
			"the LAN /16 less nodes":     customRule(t, f, "192.168.0.0/16", "tcp", 80),
			"everything less floor":      customRule(t, f, "0.0.0.0/0", "tcp", 443),
			"udp ports":                  customRule(t, f, "192.168.77.53/32", "udp", 53, 5353),
			"protocol only":              customRule(t, f, "192.168.78.0/24", "udp"),
			"sixteen ports":              customRule(t, f, "192.168.77.29/32", "tcp", 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16),
			"ipv6 global":                customRule(t, f, "2607:6bc0::/48", "tcp", 443),
			"cgnat":                      customRule(t, f, "100.64.0.0/10", "tcp", 22),
			"a /8 over docker's":         customRule(t, f, "172.0.0.0/8", "tcp", 22),
			"a bare address":             customRule(t, f, "192.168.77.29", "tcp", 8123),
		} {
			n := cidrPolicyFor(t, e, ep)
			mustAllow(t, name, nps.eval(t, "CREATE", e.apiUser(), n, nil))
		}
		// The whole table in one launch, with the driver's other rules: the
		// policy is evaluated per rule, so nothing about one disturbs another.
		n := cidrPolicyFor(t, e, customRule(t, f, "192.168.77.29/32", "tcp", 8123), customRule(t, f, "0.0.0.0/0", ""))
		v := nps.eval(t, "CREATE", e.apiUser(), n, nil)
		mustAllow(t, "two custom rules", v)
		// cel-go's actual cost, held to a tenth of the server's per-call limit
		// as the other netpol tests do; the server's estimator is not run.
		if v.cost == 0 || v.cost > celPerCallLimit/10 {
			t.Errorf("a validation cost %d, want 1 to %d", v.cost, celPerCallLimit/10)
		}
		t.Logf("%s: highest validation cost with two custom rules %d", e.dir, v.cost)
	})
}

// TestNetpolRefusesCustomCIDRMutants: each guard of the branch has a mutant.
func TestNetpolRefusesCustomCIDRMutants(t *testing.T) {
	tcp, udp, sctp := corev1.ProtocolTCP, corev1.ProtocolUDP, corev1.ProtocolSCTP
	port := func(p corev1.Protocol, n int32) networkingv1.NetworkPolicyPort {
		v := intstr.FromInt32(n)
		return networkingv1.NetworkPolicyPort{Protocol: &p, Port: &v}
	}
	rule := func(cidr string, except []string, ports ...networkingv1.NetworkPolicyPort) networkingv1.NetworkPolicyEgressRule {
		return networkingv1.NetworkPolicyEgressRule{
			To:    []networkingv1.NetworkPolicyPeer{{IPBlock: &networkingv1.IPBlock{CIDR: cidr, Except: except}}},
			Ports: ports,
		}
	}
	forEachEnv(t, func(t *testing.T, e deployEnv) {
		f := cidrFloorFor(t, e)
		nps := loadPolicies(t, e.dir+"/agents-policy.yaml")[e.policy+"harness-netpols"]
		floor := f.Blocks()
		allFloor := customRule(t, f, "0.0.0.0/0", "tcp", 443).Except
		lanExcept := customRule(t, f, "192.168.77.0/24", "tcp", 443).Except
		if len(allFloor) != len(floor) || !slices.Equal(lanExcept, []string{"192.168.77.10/32", "192.168.77.67/32", "192.168.77.68/32", "192.168.77.69/32"}) {
			t.Fatalf("control: 0.0.0.0/0 excepts %d of %d floor blocks, /24 excepts %v", len(allFloor), len(floor), lanExcept)
		}
		mutants := map[string]networkingv1.NetworkPolicyEgressRule{
			// Guard: the CIDR lies inside no floor block.
			"inside the pod pool":         rule("10.1.2.0/24", nil, port(tcp, 80)),
			"the pod pool itself":         rule("10.0.0.0/8", nil, port(tcp, 80)),
			"inside the service range":    rule("10.96.0.0/16", nil, port(tcp, 80)),
			"service range itself":        rule("10.96.0.0/12", nil, port(tcp, 80)),
			"docker0 on the host":         rule("172.17.0.1/32", nil, port(tcp, 30500)),
			"docker0 /16":                 rule("172.17.0.0/16", nil, port(tcp, 80)),
			"a docker user network":       rule("172.31.4.0/24", nil, port(tcp, 80)),
			"the docker range":            rule("172.16.0.0/12", nil, port(tcp, 80)),
			"a /8 over docker, no except": rule("172.0.0.0/8", nil, port(tcp, 80)),
			"a node":                      rule("192.168.77.10/32", nil, port(tcp, 80)),
			"another node":                rule("192.168.77.67/32", nil, port(tcp, 80)),
			"the third node":              rule("192.168.77.68/32", nil, port(tcp, 80)),
			"the fourth node":             rule("192.168.77.69/32", nil, port(tcp, 80)),
			"loopback":                    rule("127.0.0.1/32", nil, port(tcp, 80)),
			"metadata":                    rule("169.254.169.254/32", nil, port(tcp, 80)),
			"this network":                rule("0.1.0.0/16", nil, port(tcp, 80)),
			"multicast":                   rule("224.0.0.0/24", nil, port(tcp, 80)),
			"reserved":                    rule("240.1.0.0/16", nil, port(tcp, 80)),
			"broadcast":                   rule("255.255.255.255/32", nil, port(tcp, 80)),
			"a node with a bogus except":  rule("192.168.77.10/32", []string{"192.168.77.10/32"}, port(tcp, 80)),
			"inside the floor, all ports": rule("10.0.0.0/16", nil),
			// Guard: a block that contains a floor block excepts it.
			"lan /24 without the node":    rule("192.168.77.0/24", nil, port(tcp, 80)),
			"lan /16 missing one node":    rule("192.168.0.0/16", []string{"192.168.77.10/32", "192.168.77.67/32"}, port(tcp, 80)),
			"lan except a near miss":      rule("192.168.77.0/24", []string{"192.168.77.10/31"}, port(tcp, 80)),
			"lan except the wrong node":   rule("192.168.77.0/24", []string{"192.168.77.11/32"}, port(tcp, 80)),
			"world with no except":        rule("0.0.0.0/0", nil, port(tcp, 80)),
			"world no ports no except":    rule("0.0.0.0/0", nil),
			"a /1 without the pod pool":   rule("0.0.0.0/1", slices.DeleteFunc(slices.Clone(allFloor), func(s string) bool { return s == "10.0.0.0/8" }), port(tcp, 80)),
			"a /8 holding a node, no ex":  rule("192.0.0.0/8", nil, port(tcp, 80)),
			"world less the node /32 ips": rule("0.0.0.0/0", []string{"192.168.77.10/32", "192.168.77.67/32", "192.168.77.68/32", "192.168.77.69/32"}, port(tcp, 80)),
			// Guard: the CIDR is canonical IPv4 text.
			"host bits set":    rule("192.168.77.29/24", lanExcept, port(tcp, 80)),
			"no prefix":        rule("192.168.77.29", nil, port(tcp, 80)),
			"leading zeros":    rule("192.168.000.029/32", nil, port(tcp, 80)),
			"octet 256":        rule("192.168.77.256/32", nil, port(tcp, 80)),
			"prefix 33":        rule("192.168.77.1/33", nil, port(tcp, 80)),
			"padded prefix":    rule("192.168.77.1/032", nil, port(tcp, 80)),
			"leading zero /16": rule("010.0.0.0/16", nil, port(tcp, 80)),
			"leading zero /32": rule("010.96.0.1/32", nil, port(tcp, 80)),
			"octal-looking":    rule("010.0.0.0/8", nil, port(tcp, 80)),
			"short address":    rule("192.168.1/24", nil, port(tcp, 80)),
			"node, octal host": rule("192.168.77.012/32", nil, port(tcp, 80)),
			"trailing garbage": rule("192.168.77.29/32 ", nil, port(tcp, 80)),
			// Guard: IPv6 is global unicast, /32 or narrower, with no except.
			"v6 world":          rule("::/0", nil, port(tcp, 80)),
			"v6 /31":            rule("2607:6bc0::/31", nil, port(tcp, 80)),
			"v6 ula":            rule("fd00:1::/48", nil, port(tcp, 80)),
			"v6 link-local":     rule("fe80::/64", nil, port(tcp, 80)),
			"v6 6to4":           rule("2002:c0a8:a::/48", nil, port(tcp, 80)),
			"v6 teredo":         rule("2001::/32", nil, port(tcp, 80)),
			"v6 mapped node":    rule("::ffff:192.168.77.10/128", nil, port(tcp, 80)),
			"v6 mapped hex":     rule("0:0:0:0:0:ffff:c0a8:a/128", nil, port(tcp, 80)),
			"v6 not global":     rule("4000::/32", nil, port(tcp, 80)),
			"v6 with an except": rule("2607:6bc0::/32", []string{"2607:6bc0::/48"}, port(tcp, 80)),
			// Guard: ports are TCP or UDP, numeric, at most 16, no range.
			"sctp": rule("192.168.77.29/32", nil, port(sctp, 80)),
			"seventeen ports": rule("192.168.77.29/32", nil,
				port(tcp, 1), port(tcp, 2), port(tcp, 3), port(tcp, 4), port(tcp, 5), port(tcp, 6), port(tcp, 7), port(tcp, 8),
				port(tcp, 9), port(tcp, 10), port(tcp, 11), port(tcp, 12), port(tcp, 13), port(tcp, 14), port(tcp, 15), port(tcp, 16), port(tcp, 17)),
			"port 0":     rule("192.168.77.29/32", nil, port(tcp, 0)),
			"port 65536": rule("192.168.77.29/32", nil, port(tcp, 65536)),
			"negative":   rule("192.168.77.29/32", nil, port(tcp, -1)),
			"named port": rule("192.168.77.29/32", nil, networkingv1.NetworkPolicyPort{Protocol: &tcp, Port: ptrIntOrString(intstr.FromString("http"))}),
			"numeric string port": rule("192.168.77.29/32", nil,
				networkingv1.NetworkPolicyPort{Protocol: &tcp, Port: ptrIntOrString(intstr.FromString("8123"))}),
			"endPort":          rule("192.168.77.29/32", nil, networkingv1.NetworkPolicyPort{Protocol: &tcp, Port: ptrIntOrString(intstr.FromInt32(1)), EndPort: ptrInt32(65535)}),
			"no protocol":      rule("192.168.77.29/32", nil, networkingv1.NetworkPolicyPort{Port: ptrIntOrString(intstr.FromInt32(80))}),
			"endPort, no port": rule("192.168.77.29/32", nil, networkingv1.NetworkPolicyPort{Protocol: &udp, EndPort: ptrInt32(9)}),
			"udp ok, one sctp": rule("192.168.77.29/32", nil, port(udp, 53), port(sctp, 53)),
			// Guard: one peer, an ipBlock and nothing else.
			"plus a namespace selector": func() networkingv1.NetworkPolicyEgressRule {
				r := rule("192.168.77.29/32", nil, port(tcp, 80))
				r.To[0].NamespaceSelector = &metav1.LabelSelector{}
				return r
			}(),
			"plus a pod selector": func() networkingv1.NetworkPolicyEgressRule {
				r := rule("192.168.77.29/32", nil, port(tcp, 80))
				r.To[0].PodSelector = &metav1.LabelSelector{}
				return r
			}(),
			"two peers": func() networkingv1.NetworkPolicyEgressRule {
				r := rule("192.168.77.29/32", nil, port(tcp, 80))
				r.To = append(r.To, networkingv1.NetworkPolicyPeer{IPBlock: &networkingv1.IPBlock{CIDR: "192.168.77.10/32"}})
				return r
			}(),
			"an empty peer": {To: []networkingv1.NetworkPolicyPeer{{}}},
		}
		for name, r := range mutants {
			n := cidrPolicyFor(t, e)
			n.Spec.Egress = append(n.Spec.Egress, r)
			mustRefuse(t, name, nps.eval(t, "CREATE", e.apiUser(), n, nil))
		}
		// Portless peers other than an ipBlock stay refused: the relaxation of
		// the global port check is for ipBlocks only.
		portless := port(tcp, 0)
		portless.Port = nil
		for name, r := range map[string]networkingv1.NetworkPolicyEgressRule{
			"portless hub":             {To: cidrPolicyFor(t, e).Spec.Egress[1].To, Ports: []networkingv1.NetworkPolicyPort{portless}},
			"portless dns":             {To: cidrPolicyFor(t, e).Spec.Egress[0].To, Ports: []networkingv1.NetworkPolicyPort{portless}},
			"portless public provider": rule("160.79.104.0/23", nil, portless),
			"portless service":         {To: serviceRule("media", map[string]string{"a": "b"}, 80).To, Ports: []networkingv1.NetworkPolicyPort{portless}},
		} {
			if name == "portless public provider" {
				// A public /23 with TCP and no port is admitted as a custom CIDR
				// (every TCP port of it) when it has no except and is canonical;
				// that is the feature, so this one is a control, not a mutant.
				mustAllow(t, name, nps.eval(t, "CREATE", e.apiUser(), withRule(t, e, r), nil))
				continue
			}
			mustRefuse(t, name, nps.eval(t, "CREATE", e.apiUser(), withRule(t, e, r), nil))
		}
	})
}

func withRule(t *testing.T, e deployEnv, r networkingv1.NetworkPolicyEgressRule) *networkingv1.NetworkPolicy {
	t.Helper()
	n := cidrPolicyFor(t, e)
	n.Spec.Egress = append(n.Spec.Egress, r)
	return n
}

func ptrIntOrString(v intstr.IntOrString) *intstr.IntOrString { return &v }
func ptrInt32(v int32) *int32                                 { return &v }

// TestNetpolCustomCIDREveryPrefixLength: the branch's block arithmetic reads
// a power-of-two table (variables.pow2), so every prefix length from /0 to /32
// of a block around 192.168.77.29 is admitted as the API builds it, and refused
// when its except list is emptied while it contains a floor block. A wrong
// entry in the table breaks one length and no other test would notice.
func TestNetpolCustomCIDREveryPrefixLength(t *testing.T) {
	forEachEnv(t, func(t *testing.T, e deployEnv) {
		f := cidrFloorFor(t, e)
		nps := loadPolicies(t, e.dir+"/agents-policy.yaml")[e.policy+"harness-netpols"]
		for bits := 0; bits <= 32; bits++ {
			pfx := netip.PrefixFrom(netip.MustParseAddr("192.168.77.29"), bits).Masked().String()
			ep := customRule(t, f, pfx, "tcp", 443)
			mustAllow(t, pfx, nps.eval(t, "CREATE", e.apiUser(), cidrPolicyFor(t, e, ep), nil))
			if len(ep.Except) == 0 {
				continue
			}
			bare := ep
			bare.Except = nil
			mustRefuse(t, pfx+" without its except", nps.eval(t, "CREATE", e.apiUser(), cidrPolicyFor(t, e, bare), nil))
		}
		// And the floor side: a host inside each floor block, at every block size
		// the floor uses (/4, /8, /12, /16, /32), is refused.
		for _, host := range []string{"240.9.9.9/32", "224.9.9.9/32", "10.200.0.1/32", "10.96.1.1/32", "172.17.0.1/32", "172.20.9.9/32", "127.9.9.9/32", "169.254.9.9/32", "0.9.9.9/32", "192.168.77.67/32"} {
			ep := runtime.ServiceEndpoint{CIDR: host, Protocol: "tcp", Ports: []int32{443}}
			mustRefuse(t, host, nps.eval(t, "CREATE", e.apiUser(), cidrPolicyFor0(t, e, ep), nil))
		}
	})
}

// cidrPolicyFor0 is the base policy plus the rule for ep written out directly,
// bypassing the driver's own floor check (which would refuse a floor host
// before admission is consulted): what a compromised API could send.
func cidrPolicyFor0(t *testing.T, e deployEnv, ep runtime.ServiceEndpoint) *networkingv1.NetworkPolicy {
	t.Helper()
	tcp := corev1.ProtocolTCP
	n := cidrPolicyFor(t, e)
	var ports []networkingv1.NetworkPolicyPort
	for _, p := range ep.Ports {
		v := intstr.FromInt32(p)
		ports = append(ports, networkingv1.NetworkPolicyPort{Protocol: &tcp, Port: &v})
	}
	n.Spec.Egress = append(n.Spec.Egress, networkingv1.NetworkPolicyEgressRule{
		To:    []networkingv1.NetworkPolicyPeer{{IPBlock: &networkingv1.IPBlock{CIDR: ep.CIDR, Except: ep.Except}}},
		Ports: ports,
	})
	return n
}
