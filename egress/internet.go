package egress

import "slices"

// Internet egress (IMM-2486, ADR 0002 section 10, replacing D2): a project
// toggle that, when on, gives each launch's NetworkPolicy one more rule:
// every IPv4 address (0.0.0.0/0) except the blocks below, on TCP 80 and 443
// only. It reaches public addresses and never the LAN or the cluster's
// internal addresses. A cluster app published publicly (through Cloudflare,
// say) is reachable at its public URL like any other public site.
//
// IPv6 internet egress is deliberately not offered. The cluster is IPv4
// only (enable-ipv6=false), and a ::/0 rule is unsafe two ways: an older
// Cilium mapped a zero-length prefix to the plain world entity, which with
// an IPv6-only except list would open the LAN and the ClusterIPs; and on a
// dual-stack cluster a short except list would leave the LAN's global IPv6
// prefix, NAT64 (64:ff9b::/96) and 6to4 (2002::/16) open. Admission refuses
// any ::/0 rule. Offering IPv6 needs its own except list, decided then.
//
// The except list is fixed, not configured: admission
// (charts/huddle-platform/templates/agents-policy.yaml, variables.internetExceptV4) admits
// exactly this list in this order, and deploy_internet_cel_test.go pins the
// two together.
//
// The cluster's own ranges, read from the cluster on 2026-11-19 (read-only):
// Cilium's cluster-pool IPAM hands pods 10.0.0.0/8 (cilium-config
// cluster-pool-ipv4-cidr; the nodes' .spec.podCIDR is empty under that
// IPAM), the kube-apiserver's --service-cluster-ip-range is 10.96.0.0/12,
// the nodes' InternalIPs are 192.168.77.10, .67 and .68 and their
// CiliumInternalIPs are in 10.0.0.0/8. Every one of them is inside 10/8 or
// 192.168/16. The Service range is listed on its own anyway, so the list
// says so and stays right if the private block were ever narrowed.

// internetPorts are the TCP ports the internet rule allows, in order.
var internetPorts = []int32{80, 443}

// internetExceptV4 is what 0.0.0.0/0 leaves out.
var internetExceptV4 = []string{
	"0.0.0.0/8",      // "this network"
	"10.0.0.0/8",     // private; the cluster's pod pool (Cilium cluster-pool-ipv4-cidr)
	"10.96.0.0/12",   // the cluster's Service range (kube-apiserver --service-cluster-ip-range)
	"100.64.0.0/10",  // carrier-grade NAT
	"127.0.0.0/8",    // loopback
	"169.254.0.0/16", // link-local, including cloud metadata
	"172.16.0.0/12",  // private
	"192.0.0.0/24",   // IETF protocol assignments
	"192.168.0.0/16", // private: the LAN, the nodes (192.168.77.10, .67, .68) and llama-swap
	"198.18.0.0/15",  // benchmarking
	"224.0.0.0/4",    // multicast
	"240.0.0.0/4",    // reserved, and broadcast
}

// InternetCIDRV4 is the internet rule's block.
const InternetCIDRV4 = "0.0.0.0/0"

// InternetPorts is the internet rule's TCP ports, in a fresh slice.
func InternetPorts() []int32 { return slices.Clone(internetPorts) }

// InternetExceptV4 is what the internet rule leaves out, in a fresh slice,
// in the order admission pins.
func InternetExceptV4() []string { return slices.Clone(internetExceptV4) }
