package egress

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

// Custom CIDR egress (IMM-2762, ADR 0002 section 3.2 as amended): an
// Organization Admin may put a CIDR, with an optional protocol and port
// list, on a project's allow-list. It builds one ipBlock rule, which under
// Cilium reaches hosts outside the cluster (an ipBlock does not match pods
// or nodes by their cluster identities, ADR 0002 section 10), which is what
// it is for: a LAN host such as Home Assistant at 192.168.77.29:8123.
//
// The CIDR floor is what a custom CIDR may never open. A CIDR inside a
// floor block is refused; a CIDR that contains floor blocks is built with
// those blocks in its except list, so 192.168.77.0/24 works though the node
// 192.168.77.10 is in it, and 0.0.0.0/0 works with every floor block excepted.
// The floor is the special-use blocks below (never cluster specific) plus
// the cluster's own ranges, which the install supplies
// (HUDDLE_RUNTIME_KUBERNETES_EGRESS_FLOOR_CIDRS): the pod pool, the Service
// range and every node address, including non-InternalIP interfaces such as
// docker bridges (172.16.0.0/12 holds node-a's docker0). With none supplied custom CIDRs are off.
// The same list is the admission policy's variables.floorCIDRs, and a deploy
// test pins them together.

// MaxCIDRPorts is the most ports one custom CIDR rule names.
const MaxCIDRPorts = 16

// specialUseV4 are the blocks every floor holds, whatever the cluster: "this
// network", loopback, link-local (cloud metadata), multicast and reserved.
var specialUseV4 = []string{"0.0.0.0/8", "127.0.0.0/8", "169.254.0.0/16", "224.0.0.0/4", "240.0.0.0/4"}

// CIDR protocols, as stored and built. Empty means any, and takes no ports.
const (
	ProtocolAny = ""
	ProtocolTCP = "tcp"
	ProtocolUDP = "udp"
)

// CIDRFloor is the set of IPv4 blocks a custom CIDR may not open.
type CIDRFloor struct {
	blocks     []netip.Prefix
	configured bool
}

// NewCIDRFloor is the floor of the special-use blocks plus the cluster
// ranges, each an IPv4 prefix written canonically. With none given the
// floor is not Enabled, and BuildCIDR refuses every CIDR.
func NewCIDRFloor(cluster []string) (CIDRFloor, error) {
	f := CIDRFloor{configured: len(cluster) > 0}
	for _, s := range slices.Concat(specialUseV4, cluster) {
		p, err := netip.ParsePrefix(strings.TrimSpace(s))
		if err != nil || !p.Addr().Is4() || p != p.Masked() {
			return CIDRFloor{}, fmt.Errorf("floor CIDR %q is not an IPv4 prefix written canonically (192.168.77.10/32)", s)
		}
		if !slices.Contains(f.blocks, p) {
			f.blocks = append(f.blocks, p)
		}
	}
	return f, nil
}

// Enabled reports whether the install supplied the cluster's ranges.
func (f CIDRFloor) Enabled() bool { return f.configured }

// Blocks is the floor, in order (special-use first), as written in admission's
// variables.floorCIDRs.
func (f CIDRFloor) Blocks() []string {
	out := make([]string, 0, len(f.blocks))
	for _, p := range f.blocks {
		out = append(out, p.String())
	}
	return out
}

// CIDRRule is one custom rule, built: the CIDR, the floor blocks it
// contains as Except (IPv4 only, in floor order), and the protocol and ports
// (sorted, distinct) it allows.
type CIDRRule struct {
	CIDR     string
	Except   []string
	Protocol string
	Ports    []int32
}

// ErrCIDRDisabled: the install supplied no cluster ranges, so no floor can
// be applied and every custom CIDR is refused.
var ErrCIDRDisabled = errors.New("custom CIDR egress is off: the install sets no cluster ranges (HUDDLE_RUNTIME_KUBERNETES_EGRESS_FLOOR_CIDRS)")

// CIDRError is why a CIDR rule was refused; Floor is set when the cause is
// the floor.
type CIDRError struct {
	Msg   string
	Floor bool
}

func (e *CIDRError) Error() string { return e.Msg }

func refuse(floor bool, format string, a ...any) error {
	return &CIDRError{Msg: fmt.Sprintf(format, a...), Floor: floor}
}

// ParseCIDR reads s as a prefix, or as one address (a /32 or /128), and
// requires it canonical: no host bits, no zone, no IPv4-mapped form.
func ParseCIDR(s string) (netip.Prefix, error) {
	s = strings.TrimSpace(s)
	if !strings.Contains(s, "/") {
		a, err := netip.ParseAddr(s)
		if err != nil {
			return netip.Prefix{}, refuse(false, "%q is not a CIDR or an address", s)
		}
		s += fmt.Sprintf("/%d", a.BitLen())
	}
	p, err := netip.ParsePrefix(s)
	if err != nil {
		return netip.Prefix{}, refuse(false, "%q is not a CIDR (for example 192.168.77.0/24)", s)
	}
	if p.Addr().Zone() != "" || p.Addr().Is4In6() {
		return netip.Prefix{}, refuse(false, "%s is an IPv4-mapped or zoned address, which is not accepted", s)
	}
	if p != p.Masked() {
		return netip.Prefix{}, refuse(false, "%s has host bits set; write %s", s, p.Masked())
	}
	return p, nil
}

// BuildCIDR checks a custom CIDR rule and builds it.
//
//   - IPv4: any prefix not inside a floor block (floor refusal), with every
//     floor block it strictly contains as except.
//   - IPv6: global unicast (2000::/3) at /32 or narrower, never 6to4
//     (2002::/16) or Teredo (2001::/32), the rule providers already follow.
//     The cluster is IPv4 only, so there is no IPv6 floor and no except.
//   - protocol "", "tcp" or "udp"; ports (1-65535, at most MaxCIDRPorts)
//     need a protocol. No ports means every port of the protocol (or
//     every protocol).
func (f CIDRFloor) BuildCIDR(cidr, protocol string, ports []int32) (CIDRRule, error) {
	if !f.configured {
		return CIDRRule{}, ErrCIDRDisabled
	}
	p, err := ParseCIDR(cidr)
	if err != nil {
		return CIDRRule{}, err
	}
	protocol = strings.ToLower(strings.TrimSpace(protocol))
	switch protocol {
	case ProtocolAny, ProtocolTCP, ProtocolUDP:
	default:
		return CIDRRule{}, refuse(false, "protocol %q must be tcp, udp or empty", protocol)
	}
	if len(ports) > MaxCIDRPorts {
		return CIDRRule{}, refuse(false, "a rule names at most %d ports", MaxCIDRPorts)
	}
	if len(ports) > 0 && protocol == ProtocolAny {
		return CIDRRule{}, refuse(false, "ports need a protocol (tcp or udp)")
	}
	norm := append([]int32{}, ports...) // never nil: the column is NOT NULL
	slices.Sort(norm)
	norm = slices.Compact(norm)
	for _, n := range norm {
		if n < 1 || n > 65535 {
			return CIDRRule{}, refuse(false, "port %d is not 1 to 65535", n)
		}
	}
	r := CIDRRule{CIDR: p.String(), Protocol: protocol, Ports: norm}
	if p.Addr().Is6() {
		if err := checkGlobalV6(p); err != nil {
			return CIDRRule{}, err
		}
		return r, nil
	}
	for _, b := range f.blocks {
		if b.Bits() <= p.Bits() && b.Contains(p.Addr()) {
			return CIDRRule{}, refuse(true, "%s is inside %s, which is cluster or special-use space no rule may open", p, b)
		}
		if p.Bits() < b.Bits() && p.Contains(b.Addr()) {
			r.Except = append(r.Except, b.String())
		}
	}
	return r, nil
}

var (
	globalUnicastV6 = netip.MustParsePrefix("2000::/3")
	sixToFour       = netip.MustParsePrefix("2002::/16")
	teredo          = netip.MustParsePrefix("2001::/32")
)

// checkGlobalV6 is the IPv6 rule of BuildCIDR.
func checkGlobalV6(p netip.Prefix) error {
	switch {
	case p.Bits() < 32:
		return refuse(false, "an IPv6 CIDR must be /32 or narrower")
	case !globalUnicastV6.Contains(p.Addr()):
		return refuse(false, "an IPv6 CIDR must be global unicast (2000::/3); %s is not", p)
	case sixToFour.Contains(p.Addr()) || teredo.Contains(p.Addr()):
		return refuse(false, "%s is 6to4 or Teredo, which embed IPv4 addresses and are refused", p)
	}
	return nil
}

// Text is the rule in words, for the audit and the notices: "192.168.77.29/32
// tcp 8123".
func (r CIDRRule) Text() string { return CIDRText(r.CIDR, r.Protocol, r.Ports) }

// CIDRText is a CIDR entry in words.
func CIDRText(cidr, protocol string, ports []int32) string {
	var b strings.Builder
	b.WriteString("cidr " + cidr)
	if protocol != "" {
		b.WriteString(" " + protocol)
	}
	if len(ports) > 0 {
		s := make([]string, len(ports))
		for i, n := range ports {
			s[i] = fmt.Sprint(n)
		}
		b.WriteString(" " + strings.Join(s, ","))
	}
	return b.String()
}

// Uncovered are the IPv4 addresses in ips that no floor block holds, in the
// order given (IMM-2762). A node address in it means the floor is stale: a
// custom CIDR containing it would open that node's NodePorts, kubelet and
// hostNetwork pods. An address that does not parse, and an IPv6 address (the
// cluster is IPv4 only, so there is no IPv6 floor), are skipped.
func (f CIDRFloor) Uncovered(ips []string) []string {
	var out []string
	for _, s := range ips {
		a, err := netip.ParseAddr(strings.TrimSpace(s))
		if err != nil || !a.Is4() {
			continue
		}
		if !slices.ContainsFunc(f.blocks, func(b netip.Prefix) bool { return b.Contains(a) }) {
			out = append(out, s)
		}
	}
	return out
}
