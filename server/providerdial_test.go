package server

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// These cover the provider client's connect-time address check (IMM-2259):
// the API's own fetch of a provider's base_url (Models and ListedModels, both
// through getModels) connects only to a public address, or one inside
// HUDDLE_PROVIDER_PRIVATE_CIDRS, checked on the address actually dialled.

// allowLoopbackUpstreams lets p's client reach httptest upstreams on loopback.
func allowLoopbackUpstreams(t *testing.T, p *ProviderAPI) *ProviderAPI {
	t.Helper()
	p, err := p.WithPrivateCIDRs("127.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	// Both tiers: most tests build a provider row with no organization.
	if _, err := p.WithOrganizationPrivateCIDRs("127.0.0.0/8"); err != nil {
		t.Fatal(err)
	}
	return p
}

// dialRefused reports whether the guarded client's dialer refuses addr (an
// ip:port) before connecting. A literal address is dialled as it is, so no
// DNS is involved; an allowed address would try a real connection, which
// is why the allowed cases use dialErrIsAddress and a closed loopback port
// elsewhere.
func dialErrIsAddress(t *testing.T, c *http.Client, addr string) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	conn, err := c.Transport.(*http.Transport).DialContext(ctx, "tcp", addr)
	if err == nil {
		_ = conn.Close()
		return false
	}
	return errors.Is(err, errProviderAddress)
}

func TestProviderClientRefusesEachRange(t *testing.T) {
	t.Parallel()
	c := newProviderClient(nil)
	refused := []string{
		"127.0.0.1", "[::1]", "0.0.0.0", "[::]", "169.254.169.254", "[fe80::1]",
		"10.0.0.1", "172.16.0.1", "192.168.78.1", "100.64.0.1", "[fc00::1]", "[fd00:ec2::254]",
		"198.18.0.1", "224.0.0.1", "255.255.255.255", "239.1.1.1", "[ff0e::1]", "0.1.2.3", "[fec0::1]", "192.0.0.1",
		"[::ffff:169.254.169.254]", "[::ffff:127.0.0.1]", "[::ffff:10.0.0.1]", "[::ffff:100.64.0.1]",
		"[64:ff9b::a9fe:a9fe]", "[::127.0.0.1]", "[2002:7f00:1::1]", "[2001:0:4136:e378:8000:63bf:3fff:fdd2]",
	}
	for _, a := range refused {
		if !dialErrIsAddress(t, c, a+":9") {
			t.Errorf("dial %s was not refused as a disallowed address", a)
		}
	}
}

// A public address passes the check (the dial then fails or not on the
// network, but never with errProviderAddress).
func TestProviderClientAllowsPublic(t *testing.T) {
	t.Parallel()
	c := newProviderClient(nil)
	for _, a := range []string{"8.8.8.8", "[2606:4700::1111]", "[::ffff:8.8.8.8]"} {
		if dialErrIsAddress(t, c, a+":9") {
			t.Errorf("dial %s was refused, want allowed", a)
		}
	}
}

func TestProviderClientAllowList(t *testing.T) {
	t.Parallel()
	p, err := NewProviderAPI(nil, nil, nil).WithPrivateCIDRs(" 192.168.77.11/32 , 10.1.0.0/16 ")
	if err != nil {
		t.Fatal(err)
	}
	for a, want := range map[string]bool{
		"192.168.77.11": true, "[::ffff:192.168.77.11]": true, "10.1.2.3": true,
		"192.168.77.12": false, "192.168.77.10": false, "10.2.0.1": false, "127.0.0.1": false, "169.254.169.254": false,
	} {
		if got := !dialErrIsAddress(t, p.installClient, a+":9"); got != want {
			t.Errorf("allow-listed install client, %s allowed = %v, want %v", a, got, want)
		}
	}
	if _, err := NewProviderAPI(nil, nil, nil).WithPrivateCIDRs("192.168.77.11"); err == nil {
		t.Error("a bare address is not a CIDR, want an error")
	}
}

// A name that resolves to a private address is refused at dial, and the
// refusal is the same for the 502 the handler answers, with no address in it.
func TestProviderGetModelsRefusesPrivateName(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer ts.Close()
	// "localhost" resolves to loopback: the dialer sees the resolved address.
	port := ts.Listener.Addr().(*net.TCPAddr).Port
	p := NewProviderAPI(nil, nil, nil)
	_, err := p.getModels(context.Background(), pgtype.UUID{}, "http://localhost:"+strconv.Itoa(port)+"/v1/models", func(http.Header) {})
	if err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("err = %v, want the address refusal", err)
	}
	for _, leak := range []string{"127.0.0.1", "::1", "localhost"} {
		if strings.Contains(err.Error(), leak) {
			t.Errorf("error %q leaks %q", err, leak)
		}
	}
	if hits.Load() != 0 {
		t.Errorf("upstream was reached %d times, want 0", hits.Load())
	}
	// Listed, the same name is reached.
	if _, err := p.WithOrganizationPrivateCIDRs("127.0.0.0/8,::1/128"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.getModels(context.Background(), pgtype.UUID{}, "http://localhost:"+strconv.Itoa(port)+"/v1/models", func(http.Header) {}); err != nil {
		t.Errorf("listed loopback: %v", err)
	}
	if hits.Load() != 1 {
		t.Errorf("upstream hits = %d, want 1", hits.Load())
	}
}

// A redirect is never followed, so a hop to a private address is never
// dialled either.
func TestProviderGetModelsDoesNotFollowRedirect(t *testing.T) {
	t.Parallel()
	var target atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { target.Add(1) }))
	defer other.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusFound)
	}))
	defer redirect.Close()
	p := allowLoopbackUpstreams(t, NewProviderAPI(nil, nil, nil))
	if _, err := p.getModels(context.Background(), pgtype.UUID{}, redirect.URL, func(http.Header) {}); err == nil {
		t.Error("a 302 should be an error")
	}
	if target.Load() != 0 {
		t.Errorf("redirect target reached %d times, want 0", target.Load())
	}
}

// Every provider fetch goes through p.client, which is the guarded one: the
// constructor's client has no proxy and refuses loopback, and the one client
// is the only http.Client in ProviderAPI.
func TestProviderConstructorClientIsGuarded(t *testing.T) {
	t.Parallel()
	p := NewProviderAPI(nil, nil, nil)
	tr, ok := p.client.Transport.(*http.Transport)
	if !ok || tr.Proxy != nil || tr.DialContext == nil {
		t.Fatalf("client transport = %#v, want a proxy-less transport with a guarded dialer", p.client.Transport)
	}
	if !dialErrIsAddress(t, p.client, netip.MustParseAddrPort("127.0.0.1:9").String()) {
		t.Error("the default provider client dials loopback")
	}
	if p.client.CheckRedirect == nil {
		t.Error("redirects are not disabled")
	}
}

// Models' and ListedModels' upstream fetch (both provider kinds) is
// refused for a loopback base_url on a default ProviderAPI, and reaches it
// once listed: one client serves all four paths.
func TestProviderUpstreamEntryPointsUseGuardedClient(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"data":[{"id":"m1"}]}`))
	}))
	defer ts.Close()
	for _, kind := range []ProviderKind{KindOpenAICompatible, KindAnthropicAPIKey} {
		row := sqlc.Provider{Kind: string(kind), BaseUrl: ts.URL}
		p := NewProviderAPI(nil, nil, nil)
		if _, err := p.upstreamModels(context.Background(), row); err == nil || !strings.Contains(err.Error(), "not allowed") {
			t.Errorf("%s upstreamModels on loopback: err = %v, want refused", kind, err)
		}
		p.loadProvider = func(context.Context, pgtype.UUID) (sqlc.Provider, error) { return row, nil }
		if got := p.ListedModels(context.Background(), pgtype.UUID{Valid: true}); got != nil {
			t.Errorf("%s ListedModels on loopback = %v, want nil", kind, got)
		}
		if hits.Load() != 0 {
			t.Fatalf("%s: upstream reached %d times while refused", kind, hits.Load())
		}
		allowLoopbackUpstreams(t, p)
		if got, err := p.upstreamModels(context.Background(), row); err != nil || len(got) != 1 {
			t.Errorf("%s listed loopback: %v, %v", kind, got, err)
		}
		hits.Store(0)
	}
}

// addrAllowed unmaps an IPv4-mapped address before it checks it. A real dial
// of ::ffff:a.b.c.d reaches the dialer's Control as plain IPv4, so only a
// direct call pins the Unmap.
func TestAddrAllowedUnmapsMapped(t *testing.T) {
	t.Parallel()
	for _, a := range []string{"::ffff:169.254.169.254", "::ffff:100.64.0.1", "::ffff:10.0.0.1"} {
		if addrAllowed(netip.MustParseAddr(a), nil) {
			t.Errorf("addrAllowed(%s) = true, want refused", a)
		}
	}
	if !addrAllowed(netip.MustParseAddr("::ffff:10.1.2.3"), []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}) {
		t.Error("a mapped address inside a listed IPv4 network should be allowed")
	}
}
