package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/harness/runtime"
)

// IMM-2732: the provider address check is tier-aware. The install tier uses
// HUDDLE_PROVIDER_PRIVATE_CIDRS, an organization's provider uses
// HUDDLE_ORG_PROVIDER_PRIVATE_CIDRS (empty by default), so a cloud operator
// lists a private llama-swap address for the Admin without opening it to every
// organization.

var someOrg = pgtype.UUID{Bytes: [16]byte{1, 2, 3}, Valid: true}

// neverAllowed are addresses no private list in these tests names, in the forms
// an SSRF probe uses.
var neverAllowed = []string{
	"127.0.0.1", "[::1]", "0.0.0.0", "[::]", "169.254.169.254", "[fe80::1]", "[fd00:ec2::254]",
	"10.0.0.1", "172.16.0.1", "192.168.78.1", "100.64.0.1", "[fc00::1]",
	"[::ffff:169.254.169.254]", "[::ffff:127.0.0.1]", "[::ffff:10.0.0.1]", "[::ffff:192.168.77.11]",
	"[64:ff9b::a9fe:a9fe]", "[::127.0.0.1]", "[2002:7f00:1::1]",
}

func tierAPI(t *testing.T, install, org string) *ProviderAPI {
	t.Helper()
	p := NewProviderAPI(nil, nil, nil)
	if _, err := p.WithPrivateCIDRs(install); err != nil {
		t.Fatal(err)
	}
	if _, err := p.WithOrganizationPrivateCIDRs(org); err != nil {
		t.Fatal(err)
	}
	return p
}

// An address the install list names is accepted for an install provider and
// refused for an organization's, in every form of the address.
func TestTierInstallMayUsePrivateListOrganizationMayNot(t *testing.T) {
	t.Parallel()
	p := tierAPI(t, "192.168.77.11/32,fd00::/8", "")
	for _, a := range []string{"192.168.77.11", "[::ffff:192.168.77.11]", "[fd00::5]"} {
		if dialErrIsAddress(t, p.clientFor(mustInstallID()), a+":9") {
			t.Errorf("install tier refused listed %s", a)
		}
		if !dialErrIsAddress(t, p.clientFor(someOrg), a+":9") {
			t.Errorf("organization tier allowed %s from the install list", a)
		}
	}
	// An unset or unknown organization is the organization tier.
	if !dialErrIsAddress(t, p.clientFor(pgtype.UUID{}), "192.168.77.11:9") {
		t.Error("an unset organization id got the install tier's client")
	}
}

// The two lists are independent: an organization list does not open the
// install tier, and neither names anything outside its own list.
func TestTierListsAreIndependent(t *testing.T) {
	t.Parallel()
	p := tierAPI(t, "192.168.77.11/32", "10.1.0.0/16")
	for tier, c := range map[string]struct {
		org  pgtype.UUID
		addr string
		ok   bool
	}{
		"install own":   {mustInstallID(), "192.168.77.11", true},
		"install other": {mustInstallID(), "10.1.2.3", false},
		"org own":       {someOrg, "10.1.2.3", true},
		"org other":     {someOrg, "192.168.77.11", false},
	} {
		if got := !dialErrIsAddress(t, p.clientFor(c.org), c.addr+":9"); got != c.ok {
			t.Errorf("%s: %s allowed = %v, want %v", tier, c.addr, got, c.ok)
		}
	}
}

// Loopback, private, link-local, the metadata address and the IPv6 and mapped
// forms are refused on both tiers with no list, and with lists that do not
// name them.
func TestTierRefusesNonPublicForms(t *testing.T) {
	t.Parallel()
	for name, p := range map[string]*ProviderAPI{
		"no lists":       tierAPI(t, "", ""),
		"unrelated list": tierAPI(t, "203.0.113.0/24", "203.0.113.0/24"),
	} {
		for tier, org := range map[string]pgtype.UUID{"install": mustInstallID(), "organization": someOrg} {
			for _, a := range neverAllowed {
				if a == "[::ffff:192.168.77.11]" && name == "unrelated list" {
					continue
				}
				if !dialErrIsAddress(t, p.clientFor(org), a+":9") {
					t.Errorf("%s, %s tier: %s was not refused", name, tier, a)
				}
			}
		}
	}
	// A public address stays reachable on both tiers.
	p := tierAPI(t, "", "")
	for _, org := range []pgtype.UUID{mustInstallID(), someOrg} {
		if dialErrIsAddress(t, p.clientFor(org), "8.8.8.8:9") {
			t.Error("a public address was refused")
		}
	}
}

// The check runs on the address actually dialled, after DNS, so a name an
// attacker controls that resolves to a private address (what a rebinding
// answer is at dial time) is refused on the tier whose list does not name it,
// and reaches the upstream on the tier whose list does.
func TestTierNameResolvingPrivateAtDial(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"data":[{"id":"m1"}]}`))
	}))
	defer ts.Close()
	u, _ := url.Parse(ts.URL)
	endpoint := "http://localhost:" + u.Port() + "/v1/models"
	get := func(p *ProviderAPI, org pgtype.UUID) error {
		_, err := p.getModels(context.Background(), org, endpoint, func(http.Header) {})
		return err
	}
	loop := "127.0.0.0/8,::1/128"
	for _, c := range []struct {
		name         string
		install, org string
		tier         pgtype.UUID
		reached      bool
	}{
		{"install listed", loop, "", mustInstallID(), true},
		{"org not listed", loop, "", someOrg, false},
		{"org listed", "", loop, someOrg, true},
		{"install not listed", "", loop, mustInstallID(), false},
		{"neither", "", "", mustInstallID(), false},
		{"neither, org", "", "", someOrg, false},
	} {
		hits.Store(0)
		err := get(tierAPI(t, c.install, c.org), c.tier)
		if c.reached && (err != nil || hits.Load() != 1) {
			t.Errorf("%s: err %v, hits %d, want reached", c.name, err, hits.Load())
		}
		if !c.reached && (err == nil || !strings.Contains(err.Error(), "not allowed") || hits.Load() != 0) {
			t.Errorf("%s: err %v, hits %d, want refused before connecting", c.name, err, hits.Load())
		}
	}
}

// Every server-side fetch picks its client from the provider row: the models
// listing of both kinds and the capability probe.
func TestTierUpstreamEntryPointsUseRowTier(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"data":[{"id":"m1"}]}`))
	}))
	defer ts.Close()
	p := tierAPI(t, "127.0.0.0/8", "")
	for _, kind := range []ProviderKind{KindOpenAICompatible, KindAnthropicAPIKey} {
		inst := sqlc.Provider{Kind: string(kind), BaseUrl: ts.URL, OrganizationID: mustInstallID()}
		org := inst
		org.OrganizationID = someOrg
		hits.Store(0)
		if got, err := p.upstreamModels(context.Background(), inst); err != nil || len(got) != 1 {
			t.Errorf("%s install: %v, %v", kind, got, err)
		}
		if _, err := p.upstreamModels(context.Background(), org); err == nil || !strings.Contains(err.Error(), "not allowed") {
			t.Errorf("%s organization: err %v, want refused", kind, err)
		}
		if hits.Load() == 0 {
			t.Errorf("%s: the install provider never reached the upstream", kind)
		}
	}
	// The capability probe.
	for tier, c := range map[string]struct {
		org pgtype.UUID
		ok  bool
	}{"install": {mustInstallID(), true}, "organization": {someOrg, false}} {
		hits.Store(0)
		row := sqlc.Provider{Kind: string(KindOpenAICompatible), BaseUrl: ts.URL, OrganizationID: c.org}
		_, ok := p.newProbe(row, nil).do(context.Background(), http.MethodGet, ts.URL+"/v1/models", nil)
		if ok != c.ok || (hits.Load() > 0) != c.ok {
			t.Errorf("probe %s: ok %v, hits %d, want reached = %v", tier, ok, hits.Load(), c.ok)
		}
	}
}

// The per-launch egress check holds the tiers apart as well.
func TestTierLaunchEgress(t *testing.T) {
	t.Parallel()
	res := &stubResolver{answers: map[string][]string{"lan": {"192.168.77.11"}, "meta": {"169.254.169.254"}, "back": {"127.0.0.1"}}}
	pfx := func(s string) []netip.Prefix { return []netip.Prefix{netip.MustParsePrefix(s)} }
	prov := func(base string, org pgtype.UUID) sqlc.Provider {
		return sqlc.Provider{Kind: "openai_compatible", BaseUrl: base, OrganizationID: org}
	}
	e := &LaunchEgress{Resolver: res, Private: pfx("192.168.77.11/32"), OrgPrivate: pfx("10.1.0.0/16")}
	got, err := e.Endpoints(context.Background(), prov("http://lan:9100", mustInstallID()))
	if err != nil || len(got) != 1 || got[0] != (runtime.Endpoint{CIDR: "192.168.77.11/32", Port: 9100}) {
		t.Errorf("install: %v, %v", got, err)
	}
	if _, err := e.Endpoints(context.Background(), prov("http://lan:9100", someOrg)); err == nil {
		t.Error("an organization provider got the install list")
	}
	if got, err := e.Endpoints(context.Background(), prov("http://10.1.2.3:9100", someOrg)); err != nil || len(got) != 1 {
		t.Errorf("organization own list: %v, %v", got, err)
	}
	if _, err := e.Endpoints(context.Background(), prov("http://10.1.2.3:9100", mustInstallID())); err == nil {
		t.Error("an install provider got the organization list")
	}
	for _, base := range []string{"http://meta", "http://back", "http://[::ffff:169.254.169.254]", "http://169.254.169.254"} {
		for _, org := range []pgtype.UUID{mustInstallID(), someOrg} {
			if _, err := e.Endpoints(context.Background(), prov(base, org)); err == nil {
				t.Errorf("%s was allowed for %v", base, org.Valid)
			}
		}
	}
}

func TestParseOrganizationProviderPrivateCIDRs(t *testing.T) {
	t.Parallel()
	got, err := ParseOrganizationProviderPrivateCIDRs(" 10.1.2.3/16 , ,192.168.77.11/32")
	if err != nil || len(got) != 2 || got[0].String() != "10.1.0.0/16" {
		t.Errorf("got %v, %v", got, err)
	}
	if _, err := ParseOrganizationProviderPrivateCIDRs("10.1.0.1"); err == nil || !strings.Contains(err.Error(), "HUDDLE_ORG_PROVIDER_PRIVATE_CIDRS") {
		t.Errorf("err = %v, want one naming the org variable", err)
	}
	if _, err := NewProviderAPI(nil, nil, nil).WithOrganizationPrivateCIDRs("bad"); err == nil {
		t.Error("a bad CIDR was accepted")
	}
	if got, err := ParseOrganizationProviderPrivateCIDRs(""); err != nil || got != nil {
		t.Errorf("empty = %v, %v, want nothing", got, err)
	}
}

// A ProviderAPI with a nil client for either tier refuses every dial instead
// of panicking.
func TestTierNilClientRefuses(t *testing.T) {
	t.Parallel()
	p := &ProviderAPI{}
	for _, org := range []pgtype.UUID{mustInstallID(), someOrg, {}} {
		c := p.clientFor(org)
		if c == nil {
			t.Fatal("clientFor returned nil")
		}
		if !dialErrIsAddress(t, c, "8.8.8.8:9") {
			t.Error("the fallback client did not refuse a dial")
		}
	}
	if _, err := p.getModels(context.Background(), someOrg, "http://8.8.8.8/v1/models", func(http.Header) {}); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Errorf("err = %v, want the address refusal", err)
	}
}
