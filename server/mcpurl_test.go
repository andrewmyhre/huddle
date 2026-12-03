package server

import (
	"context"
	"net/netip"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/egress"
)

// The url policy (IMM-2673, mcpurl.go): one case per class of address the
// API must never be pointed at, and the controls that show the policy
// admits a public url.

func mcpTestPolicy() mcpURLPolicy { return mcpURLPolicy{resolve: mcpResolve} }

// TestMCPURLPolicy refuses every class and admits the public controls.
func TestMCPURLPolicy(t *testing.T) {
	t.Parallel()
	p := mcpTestPolicy()
	for _, c := range []struct{ class, url string }{
		// IP literals, IPv4.
		{"loopback", "https://127.0.0.1/mcp"},
		{"loopback, other address", "https://127.1.2.3/mcp"},
		{"unspecified", "https://0.0.0.0/mcp"},
		{"this network", "https://0.1.2.3/mcp"},
		{"private 10/8", "https://10.1.2.3/mcp"},
		{"private 172.16/12", "https://172.16.5.5/mcp"},
		{"private 192.168/16", "https://192.168.77.10/mcp"},
		{"link-local and metadata", "https://169.254.169.254/latest/meta-data"},
		{"CGNAT", "https://100.64.0.1/mcp"},
		{"multicast", "https://224.0.0.1/mcp"},
		{"reserved 240/4", "https://240.0.0.1/mcp"},
		{"broadcast", "https://255.255.255.255/mcp"},
		{"cluster Service range", "https://10.96.0.1/mcp"},
		{"cluster pod range", "https://10.244.1.7/mcp"},
		{"benchmarking", "https://198.18.0.1/mcp"},
		{"protocol assignments", "https://192.0.0.8/mcp"},
		{"documentation", "https://192.0.2.1/mcp"},
		// IP literals, IPv6.
		{"IPv6 loopback", "https://[::1]/mcp"},
		{"IPv6 unspecified", "https://[::]/mcp"},
		{"IPv6 link-local", "https://[fe80::1]/mcp"},
		{"IPv6 unique local", "https://[fd12:3456::1]/mcp"},
		{"IPv6 multicast", "https://[ff02::1]/mcp"},
		{"IPv4-mapped private", "https://[::ffff:10.0.0.1]/mcp"},
		{"IPv4-mapped loopback", "https://[::ffff:127.0.0.1]/mcp"},
		{"NAT64 of a private address", "https://[64:ff9b::a00:1]/mcp"},
		{"6to4 of a private address", "https://[2002:a00:1::]/mcp"},
		{"IPv6 documentation", "https://[2001:db8::1]/mcp"},
		{"IPv6 with a zone", "https://[fe80::1%25eth0]/mcp"},
		// Names that are local whatever they resolve to.
		{"localhost", "https://localhost/mcp"},
		{"a localhost subdomain", "https://app.localhost/mcp"},
		{"cluster service name", "https://redis.huddle-go-dev.svc/mcp"},
		{"cluster.local name", "https://huddle-api.huddle-go-prod.svc.cluster.local/mcp"},
		{"single-label name", "https://redis/mcp"},
		{"internal name", "https://metadata.google.internal/mcp"},
		{"mdns name", "https://printer.local/mcp"},
		// An address in a spelling the resolver may accept and netip does not.
		{"decimal address", "https://2130706433/mcp"},
		{"hex address", "https://0x7f000001/mcp"},
		{"octal-ish address", "https://0177.0.0.1/mcp"},
		// A public name that answers privately (DNS rebinding at save time).
		{"name resolving to a private address", "https://rebind.example.com/mcp"},
		{"one private answer among public ones", "https://mixed.example.com/mcp"},
		{"name resolving to IPv6 unique local", "https://v6.example.com/mcp"},
		// Shape.
		{"http", "http://api.example.com/mcp"},
		{"ftp", "ftp://api.example.com/mcp"},
		{"no scheme", "api.example.com/mcp"},
		{"userinfo", "https://user:pw@api.example.com/mcp"},
		{"user only", "https://user@api.example.com/mcp"},
		{"userinfo disguising the host", "https://api.example.com@127.0.0.1/mcp"},
		{"query", "https://api.example.com/mcp?key=abc"},
		{"empty query", "https://api.example.com/mcp?"},
		{"fragment", "https://api.example.com/mcp#x"},
		{"no host", "https:///mcp"},
		{"bad port", "https://api.example.com:99999/mcp"},
		{"port zero", "https://api.example.com:0/mcp"},
		{"space", "https://api.example.com/m cp"},
		{"newline", "https://api.example.com/mcp\n"},
		{"empty", ""},
		{"too long", "https://api.example.com/" + strings.Repeat("a", maxMCPURL)},
		{"does not resolve", "https://nowhere.example.net/mcp"},
		{"resolves to nothing", "https://empty.example.com/mcp"},
		{"cluster name that would resolve publicly here", "https://app.svc/mcp"},
		{"cluster.local name that would resolve publicly here", "https://x.cluster.local/mcp"},
		{"mdns name that would resolve publicly here", "https://printer.local/mcp"},
		{"internal name that would resolve publicly here", "https://metadata.google.internal/mcp"},
		{"localhost subdomain that would resolve publicly here", "https://a.localhost/mcp"},
		{"lan name that would resolve publicly here", "https://nas.lan/mcp"},
		{"home.arpa name that would resolve publicly here", "https://router.home.arpa/mcp"},
		{"single label that would resolve publicly here", "https://redis/mcp"},
		{"opaque url", "https:example.com/mcp"},
	} {
		err := p.Validate(context.Background(), c.url)
		if err == nil {
			t.Errorf("%s: %q was admitted", c.class, c.url)
			continue
		}
		if _, ok := err.(errMCPURL); !ok {
			t.Errorf("%s: error %v is not an errMCPURL (it would be a 500)", c.class, err)
		}
		// The refusal says the class, never the address behind a name.
		if strings.Contains(err.Error(), "10.0.0.5") || strings.Contains(err.Error(), "192.168.77.10") {
			t.Errorf("%s: the refusal quotes an address: %v", c.class, err)
		}
	}
	// Controls: the policy admits a public url, or the refusals above prove nothing.
	for _, u := range []string{
		"https://api.example.com/mcp",
		"https://api.example.com",
		"https://api.example.com:8443/v1/mcp",
		"https://mcp.example.org/sse",
		"https://93.184.216.34/mcp",
		"https://[2606:2800:220:1:248:1893:25c8:1946]/mcp",
		"https://API.EXAMPLE.COM./mcp",
	} {
		if err := p.Validate(context.Background(), u); err != nil {
			t.Errorf("public url %q refused: %v", u, err)
		}
	}
	// http is the test hook only.
	if err := (mcpURLPolicy{resolve: mcpResolve, allowInsecure: true}).Validate(context.Background(), "http://api.example.com/mcp"); err != nil {
		t.Errorf("http with the test hook = %v", err)
	}
	if err := (mcpURLPolicy{resolve: mcpResolve, allowInsecure: true}).Validate(context.Background(), "http://127.0.0.1/mcp"); err == nil {
		t.Error("the test hook admitted a loopback address")
	}
}

// TestMCPURLRefusalNames: a few refusals say why, by message, so a user can
// act on them.
func TestMCPURLRefusalNames(t *testing.T) {
	t.Parallel()
	p := mcpTestPolicy()
	for url, want := range map[string]string{
		"https:///mcp":                    "no host",
		"http://api.example.com/mcp":      "https",
		"https://u:p@api.example.com/mcp": "user name or password",
		"https://api.example.com/mcp?k=v": "query",
		"https://127.0.0.1/mcp":           "not a public address",
		"https://rebind.example.com/mcp":  "not a public address",
		"https://nowhere.example.net/mcp": "could not be resolved",
		"https://app.svc/mcp":             "cluster or local name",
	} {
		if err := p.Validate(context.Background(), url); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s = %v, want a refusal mentioning %q", url, err, want)
		}
	}
	if err := CheckMCPAddr(netip.Addr{}); err == nil {
		t.Error("the zero address was admitted")
	}
}

// TestMCPURLPolicyCoversTheEgressExceptList: every block the internet egress
// rule leaves out is refused here too, at its first and last address, so the
// two lists cannot drift apart silently.
func TestMCPURLPolicyCoversTheEgressExceptList(t *testing.T) {
	t.Parallel()
	blocks := egress.InternetExceptV4()
	if len(blocks) < 10 {
		t.Fatalf("the egress except list has %d entries; the control is broken", len(blocks))
	}
	for _, c := range blocks {
		pfx := netip.MustParsePrefix(c)
		first := pfx.Masked().Addr()
		last := first
		for i := 0; i < 32-pfx.Bits(); i++ {
			// walk to the top of the block bit by bit
			b := last.As4()
			bit := i
			b[3-bit/8] |= 1 << (bit % 8)
			last = netip.AddrFrom4(b)
		}
		for _, a := range []netip.Addr{first, last} {
			if err := CheckMCPAddr(a); err == nil {
				t.Errorf("%s of %s is admitted", a, c)
			}
		}
		// And one past each end is not caught by accident of a wide rule,
		// unless it is itself in another listed block.
	}
	// Controls on the neighbours: the addresses just outside the private
	// blocks are public.
	for _, ok := range []string{"9.255.255.255", "11.0.0.0", "172.15.255.255", "172.32.0.0", "192.167.255.255", "192.169.0.0", "100.63.255.255", "100.128.0.0", "126.255.255.255", "128.0.0.0"} {
		if err := CheckMCPAddr(netip.MustParseAddr(ok)); err != nil {
			t.Errorf("%s is public and was refused: %v", ok, err)
		}
	}
}

// TestAbsoluteMCPHost: the name handed to the resolver ends in one dot, so
// search domains never apply; LookupMCPHost and the policy both use it.
func TestAbsoluteMCPHost(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"redis": "redis.", "api.example.com": "api.example.com.", "api.example.com.": "api.example.com."} {
		if got := absoluteMCPHost(in); got != want {
			t.Errorf("absoluteMCPHost(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestMCPURLPersonalPolicy (IMM-2746): a personal server has no header secret,
// so the advice for a credential in the url must not send the user to one, and
// a personal user cannot tell an unresolvable host from a non-public one.
func TestMCPURLPersonalPolicy(t *testing.T) {
	t.Parallel()
	shared, personal := mcpTestPolicy(), mcpURLPolicy{resolve: mcpResolve, personal: true}
	for _, u := range []string{"https://u:p@api.example.com/mcp", "https://api.example.com/mcp?key=abc", "https://api.example.com/mcp#x"} {
		if err := shared.Validate(context.Background(), u); err == nil || !strings.Contains(err.Error(), "header secret") {
			t.Errorf("project policy, %s = %v, want advice naming a header secret", u, err)
		}
		err := personal.Validate(context.Background(), u)
		if err == nil || strings.Contains(err.Error(), "header") || !strings.Contains(err.Error(), "personal server cannot") {
			t.Errorf("personal policy, %s = %v, want advice with no header secret", u, err)
		}
	}
	// Every address refusal reads the same at the personal tier.
	var want string
	for _, u := range []string{
		"https://nowhere.example.net/mcp", // does not resolve
		"https://empty.example.com/mcp",   // resolves to nothing
		"https://rebind.example.com/mcp",  // resolves to a private address
		"https://mixed.example.com/mcp",   // one private answer
		"https://127.0.0.1/mcp",           // a private literal
		"https://169.254.169.254/mcp",     // link-local literal
	} {
		err := personal.Validate(context.Background(), u)
		if err == nil {
			t.Fatalf("personal policy admitted %s", u)
		}
		if want == "" {
			want = err.Error()
		}
		if err.Error() != want || want != "the address is not reachable as a public address" {
			t.Errorf("personal policy, %s = %q, want the one generic message", u, err)
		}
	}
	// The project tier keeps telling them apart, which is the control.
	a, b := shared.Validate(context.Background(), "https://nowhere.example.net/mcp"), shared.Validate(context.Background(), "https://rebind.example.com/mcp")
	if a == nil || b == nil || a.Error() == b.Error() {
		t.Errorf("project policy answers %v and %v, want two different answers", a, b)
	}
	// A success is still a success.
	if err := personal.Validate(context.Background(), "https://api.example.com/mcp"); err != nil {
		t.Errorf("personal policy refused a public url: %v", err)
	}
}
