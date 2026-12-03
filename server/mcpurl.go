package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/andrewmyhre/huddle/egress"
)

// Validation of a project MCP server's url (IMM-2673, epic IMM-2672). The
// API process calls the url itself (IMM-2675), holding the project's OAuth
// token, so a member who may register a server must not be able to aim that
// call at the cluster, the LAN or the host: an SSRF. The checks:
//
//   - https only. http is allowed only through mcpURLPolicy.allowInsecure,
//     which no route sets (a test sets it).
//   - no userinfo, query or fragment: a credential in a url would be stored,
//     audited and shown to every member in the clear; a header secret is the
//     place for one.
//   - the host is a DNS name, or an IP literal, and every address it
//     resolves to is public: not loopback, private, link-local, CGNAT,
//     multicast, reserved, the cluster's pod and Service ranges, or an IPv6
//     equivalent (including IPv4-mapped, NAT64 and 6to4 forms). One refused
//     address refuses the host.
//
// The IPv4 list is egress.InternetExceptV4, the blocks the internet egress
// rule of a harness pod leaves out, so what a pod may not reach the API may
// not be pointed at either; the extra blocks below add documentation ranges
// and the IPv6 equivalents, which that list leaves out because the cluster is
// IPv4 only.
//
// Internationalised host names must be entered as punycode (xn--...): the url
// is checked and stored as typed, and a unicode host would reach the resolver
// in a form this check never judged.
//
// THIS CHECK IS A SNAPSHOT. Resolution can change after it (DNS rebinding:
// a name that answers with a public address now and 10.0.0.5 a minute
// later), and a redirect can lead anywhere. IMM-2675's client must resolve
// the host again at connect time, dial the address it checked, and refuse
// redirects, using CheckMCPAddr below. Saving a url proves nothing about the
// call that follows it.

// mcpExtraBlocked are the blocks refused beyond egress.InternetExceptV4.
var mcpExtraBlocked = []string{
	// IPv4 documentation ranges: never routable.
	"192.0.2.0/24", "198.51.100.0/24", "203.0.113.0/24",
	// IPv6 equivalents of the list above.
	"::/128",         // unspecified
	"::1/128",        // loopback
	"::/96",          // deprecated IPv4-compatible
	"64:ff9b::/96",   // NAT64: embeds an IPv4 address
	"64:ff9b:1::/48", // local-use NAT64
	"100::/64",       // discard-only
	"2001::/32",      // Teredo
	"2001:db8::/32",  // documentation
	"2002::/16",      // 6to4: embeds an IPv4 address
	"fc00::/7",       // unique local
	"fe80::/10",      // link-local
	"fec0::/10",      // deprecated site-local
	"ff00::/8",       // multicast
}

var mcpBlocked = func() []netip.Prefix {
	var out []netip.Prefix
	for _, c := range append(egress.InternetExceptV4(), mcpExtraBlocked...) {
		out = append(out, netip.MustParsePrefix(c))
	}
	return out
}()

// mcpBlockedSuffixes are host names that are cluster or local ones whatever
// they resolve to. A name with no dot at all is refused too: inside the
// cluster the search domains turn "svc" or "redis" into a Service.
var mcpBlockedSuffixes = []string{".localhost", ".local", ".internal", ".svc", ".cluster.local", ".lan", ".home.arpa", ".intranet", ".corp"}

// maxMCPURL is the longest url, in bytes (the column's check is the same).
const maxMCPURL = 2048

// mcpDNSTimeout bounds the lookup a create or edit makes.
const mcpDNSTimeout = 5 * time.Second

// errMCPURL is why a url cannot be used; the answer is 422. It never quotes
// an address the host resolved to.
type errMCPURL string

func (e errMCPURL) Error() string { return string(e) }

// mcpURLPolicy decides which urls are acceptable.
type mcpURLPolicy struct {
	// allowInsecure admits http. Only tests set it.
	allowInsecure bool
	// personal is the policy of a user's own servers. A user has no header
	// secret to name, so the advice differs, and any signed-in user may call
	// Validate, so it must not tell an unresolvable host from a non-public
	// one (a probe of the API pod's resolver and network).
	personal bool
	// resolve looks a host up; nil uses the system resolver.
	resolve func(ctx context.Context, host string) ([]netip.Addr, error)
}

// LookupMCPHost resolves host for an MCP server call. IMM-2675's dialer must
// resolve through it (and check every address with CheckMCPAddr) so the url
// is judged and called on the same answer. The name is made absolute (a
// trailing dot) so the cluster's resolv.conf search domains never apply: a
// bare "redis" or "app.svc" cannot turn into a cluster Service.
func LookupMCPHost(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip", absoluteMCPHost(host))
}

// absoluteMCPHost is host with exactly one trailing dot.
func absoluteMCPHost(host string) string { return strings.TrimSuffix(host, ".") + "." }

func (p mcpURLPolicy) lookup(ctx context.Context, host string) ([]netip.Addr, error) {
	if p.resolve != nil {
		return p.resolve(ctx, absoluteMCPHost(host))
	}
	return LookupMCPHost(ctx, host)
}

// CheckMCPAddr reports why addr may not be called, or nil. It is the check
// IMM-2675's client repeats on the address it is about to dial.
func CheckMCPAddr(addr netip.Addr) error {
	if !addr.IsValid() {
		return errMCPURL("the host's address is not valid")
	}
	if addr.Zone() != "" {
		return errMCPURL("the host may not name an interface zone")
	}
	addr = addr.Unmap() // ::ffff:10.0.0.1 is 10.0.0.1
	for _, b := range mcpBlocked {
		if b.Contains(addr) {
			return errMCPURL("the url's host is not a public address: loopback, private, link-local, shared, multicast, reserved and cluster addresses are refused")
		}
	}
	return nil
}

// Validate reports why raw may not be a server's url, or nil. It parses,
// checks the shape, then resolves the host and checks every address.
func (p mcpURLPolicy) Validate(ctx context.Context, raw string) error {
	if raw == "" || len(raw) > maxMCPURL {
		return errMCPURL(fmt.Sprintf("the url must be 1 to %d bytes", maxMCPURL))
	}
	if strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, "\x00\r\n\t ") {
		return errMCPURL("the url may not contain spaces or control characters")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errMCPURL("the url is not valid")
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && p.allowInsecure:
	case u.Scheme == "http":
		return errMCPURL("the url must use https")
	default:
		return errMCPURL("the url must use https")
	}
	if u.User != nil {
		return errMCPURL("the url may not carry a user name or password" + p.credentialAdvice())
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#") {
		return errMCPURL("the url may not carry a query or fragment" + p.credentialAdvice())
	}
	host := u.Hostname()
	if host == "" {
		return errMCPURL("the url has no host")
	}
	// Any port is allowed, deliberately: every address the host resolves to
	// is public, so a port reaches only a public service, and MCP servers
	// run on whatever port their operator chose. An internal service is
	// refused by its address, not by its port.
	if port := u.Port(); port != "" {
		if n, err := parsePort(port); err != nil || n < 1 {
			return errMCPURL("the url's port is not valid")
		}
	}
	// An IP literal is checked as it stands.
	if addr, err := netip.ParseAddr(host); err == nil {
		return p.hideProbe(CheckMCPAddr(addr))
	}
	if strings.Contains(host, ":") || strings.Contains(host, "%") {
		return errMCPURL("the url's host is not valid")
	}
	name := strings.ToLower(strings.TrimSuffix(host, "."))
	if !strings.Contains(name, ".") {
		return errMCPURL("the url's host must be a fully qualified public name")
	}
	for _, s := range mcpBlockedSuffixes {
		if strings.HasSuffix(name, s) {
			return errMCPURL("the url's host is a cluster or local name, not a public one")
		}
	}
	// A last label with no letter (2130706433, 0x7f, 017) is an IPv4
	// address in a spelling the resolver may accept and netip does not.
	last := name[strings.LastIndex(name, ".")+1:]
	if !strings.ContainsAny(last, "abcdefghijklmnopqrstuvwxyz") {
		return errMCPURL("the url's host is not a valid public name")
	}
	lctx, cancel := context.WithTimeout(ctx, mcpDNSTimeout)
	defer cancel()
	addrs, err := p.lookup(lctx, name)
	if err != nil || len(addrs) == 0 {
		return p.hideProbe(errMCPURL("the url's host could not be resolved"))
	}
	for _, a := range addrs {
		if err := CheckMCPAddr(a); err != nil {
			return p.hideProbe(err)
		}
	}
	return nil
}

// credentialAdvice is the end of the refusal of a url that carries a
// credential: a project server has header secrets, a personal one does not.
func (p mcpURLPolicy) credentialAdvice() string {
	if p.personal {
		return ": a personal server cannot send a credential in its url, so use a url without one (sign in with OAuth, or none)"
	}
	return ": put a credential in a header secret"
}

// errMCPPersonalAddr is the one answer a personal server gets for a host that
// does not resolve and for one that resolves to a non-public address.
const errMCPPersonalAddr = errMCPURL("the address is not reachable as a public address")

// hideProbe makes a personal server's address refusal generic; err is
// returned unchanged for any other tier.
func (p mcpURLPolicy) hideProbe(err error) error {
	if err != nil && p.personal {
		return errMCPPersonalAddr
	}
	return err
}

func parsePort(s string) (int, error) {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' || n > 65535 {
			return 0, errors.New("bad port")
		}
		n = n*10 + int(c-'0')
	}
	if n > 65535 {
		return 0, errors.New("bad port")
	}
	return n, nil
}
