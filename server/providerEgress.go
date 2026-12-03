package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"sort"
	"strconv"
	"time"

	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/harness/runtime"
)

// Per-launch provider egress (IMM-2260, design 2.6). With
// HUDDLE_RUNTIME_KUBERNETES_LAUNCH_EGRESS on, each launch resolves its
// provider's host and hands the driver every answer as one host and the
// provider's port, so the launch's NetworkPolicy allows that organization's
// provider and nothing wider. The operator's lists still apply on top.
//
// Limits, stated so nobody relies on more: the answers are those of the API
// at launch. The pod resolves the name itself, so a host whose DNS rotates
// (a CDN) can answer the pod with an address the policy does not allow, and
// the connection is then dropped; and a long session outlives the answers it
// was launched with. More than MaxLaunchEgress answers refuse the launch
// rather than widen the block. Such a provider belongs in the operator's list.

// LaunchEgressMax is the most addresses one launch may carry.
const LaunchEgressMax = 16

// launchEgressTimeout bounds one resolution.
const launchEgressTimeout = 5 * time.Second

// HostResolver is the part of net.Resolver the egress check uses, so a test
// supplies answers and never makes a real lookup.
type HostResolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// LaunchEgress resolves a provider's address for each launch.
type LaunchEgress struct {
	Resolver HostResolver
	// Private are the networks an INSTALL provider may sit in although they
	// are not public (HUDDLE_PROVIDER_PRIVATE_CIDRS).
	Private []netip.Prefix
	// OrgPrivate is the same for an organization's provider
	// (HUDDLE_ORG_PROVIDER_PRIVATE_CIDRS); empty by default (IMM-2732).
	OrgPrivate []netip.Prefix
	// Log records the detail of a failed lookup; nil logs nothing.
	Log *zap.Logger
}

// globalUnicastV6 is the only IPv6 range a launch's provider rule may name:
// admission (variables.providerGlobalV6) refuses a block that does not start
// 2xxx: or 3xxx:, so the resolver never builds one (IMM-2487). A mapped
// answer is unmapped to IPv4 first and held to the IPv4 rules.
var globalUnicastV6 = netip.MustParsePrefix("2000::/3")

// ErrLaunchEgress marks a launch refused because its provider's address
// cannot be allowed. Its text names the provider's host, never a credential.
var ErrLaunchEgress = errors.New("the provider's address cannot be allowed for a launch")

// Endpoints resolves the provider's base URL: every A and AAAA answer, each
// checked with addrAllowed, as a /32 or /128 on the URL's port.
func (e *LaunchEgress) Endpoints(ctx context.Context, p sqlc.Provider) ([]runtime.Endpoint, error) {
	base := p.BaseUrl
	if base == "" {
		base = defaultBaseURLs[ProviderKind(p.Kind)]
	}
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" {
		return nil, fmt.Errorf("%w: base URL has no host", ErrLaunchEgress)
	}
	host := u.Hostname()
	port, err := portOf(u)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrLaunchEgress, host, err)
	}
	private := e.OrgPrivate
	if isInstallProvider(p.OrganizationID) {
		private = e.Private
	}
	return e.resolveHost(ctx, host, port, private)
}

// HostEndpoints resolves each of hosts on port, as Endpoints does a
// provider's: public addresses only, at most LaunchEgressMax per host, and an
// answer that is not allowed refuses the whole launch. Repeated addresses are
// kept once. Used for a launch on a Claude subscription (IMM-2958), whose CLI
// reaches a fixed pair of Anthropic hosts.
func (e *LaunchEgress) HostEndpoints(ctx context.Context, hosts []string, port int) ([]runtime.Endpoint, error) {
	var out []runtime.Endpoint
	seen := map[runtime.Endpoint]bool{}
	for _, h := range hosts {
		eps, err := e.resolveHost(ctx, h, port, nil)
		if err != nil {
			return nil, err
		}
		for _, ep := range eps {
			if !seen[ep] {
				seen[ep] = true
				out = append(out, ep)
			}
		}
	}
	return out, nil
}

// resolveHost is every A and AAAA answer of host as a /32 or /128 on port,
// each checked with addrAllowed against private.
func (e *LaunchEgress) resolveHost(ctx context.Context, host string, port int, private []netip.Prefix) ([]runtime.Endpoint, error) {
	var addrs []netip.Addr
	if a, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{a}
	} else {
		ctx, cancel := context.WithTimeout(ctx, launchEgressTimeout)
		defer cancel()
		addrs, err = e.Resolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			// The resolver's own text names the cluster's DNS server, so it
			// is logged and not returned.
			if e.Log != nil {
				e.Log.Warn("provider address lookup failed", zap.String("host", host), zap.Error(err))
			}
			return nil, fmt.Errorf("%w: %s did not resolve", ErrLaunchEgress, host)
		}
	}
	seen := map[netip.Addr]bool{}
	var uniq []netip.Addr
	for _, a := range addrs {
		a = a.Unmap().WithZone("")
		if !seen[a] {
			seen[a] = true
			uniq = append(uniq, a)
		}
	}
	if len(uniq) == 0 {
		return nil, fmt.Errorf("%w: %s resolved to no address", ErrLaunchEgress, host)
	}
	if len(uniq) > LaunchEgressMax {
		return nil, fmt.Errorf("%w: %s resolved to %d addresses, the limit is %d", ErrLaunchEgress, host, len(uniq), LaunchEgressMax)
	}
	sort.Slice(uniq, func(i, j int) bool { return uniq[i].Less(uniq[j]) })
	out := make([]runtime.Endpoint, 0, len(uniq))
	for _, a := range uniq {
		if !addrAllowed(a, private) || (a.Is6() && !globalUnicastV6.Contains(a)) {
			return nil, fmt.Errorf("%w: %s resolved to an address that is not allowed", ErrLaunchEgress, host)
		}
		out = append(out, runtime.Endpoint{CIDR: netip.PrefixFrom(a, a.BitLen()).String(), Port: int32(port)})
	}
	return out, nil
}

func portOf(u *url.URL) (int, error) {
	if s := u.Port(); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 65535 {
			return 0, errors.New("port is not valid")
		}
		return n, nil
	}
	switch u.Scheme {
	case "https":
		return 443, nil
	case "http":
		return 80, nil
	}
	return 0, errors.New("scheme has no default port")
}

// netResolver is the real resolver.
func netResolver() HostResolver { return net.DefaultResolver }

// WithLaunchEgress turns per-launch provider egress on (or off with nil).
func (p *ProviderAPI) WithLaunchEgress(e *LaunchEgress) *ProviderAPI {
	p.egress = e
	return p
}

// LaunchEgressFor is the endpoints a launch with provider row row carries:
// none when the setting is off.
func (p *ProviderAPI) LaunchEgressFor(ctx context.Context, row sqlc.Provider) ([]runtime.Endpoint, error) {
	if p == nil || p.egress == nil {
		return nil, nil
	}
	return p.egress.Endpoints(ctx, row)
}

// LaunchEgressForHosts is the endpoints a launch reaching hosts on port 443
// carries: none when the setting is off, as LaunchEgressFor.
func (p *ProviderAPI) LaunchEgressForHosts(ctx context.Context, hosts []string) ([]runtime.Endpoint, error) {
	if p == nil || p.egress == nil {
		return nil, nil
	}
	return p.egress.HostEndpoints(ctx, hosts, 443)
}
