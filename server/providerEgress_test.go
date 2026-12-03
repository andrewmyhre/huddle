package server

import (
	"context"
	"errors"
	"net/netip"
	"reflect"
	"strings"
	"testing"

	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/harness/runtime"
)

// stubResolver answers from a table and counts lookups; no test makes a real
// one.
type stubResolver struct {
	answers map[string][]string
	err     error
	// all answers any host not in answers.
	all   []string
	calls []string
}

func (s *stubResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	s.calls = append(s.calls, host)
	if s.err != nil {
		return nil, s.err
	}
	var out []netip.Addr
	list, ok := s.answers[host]
	if !ok {
		list = s.all
	}
	for _, a := range list {
		out = append(out, netip.MustParseAddr(a))
	}
	return out, nil
}

func TestLaunchEgressEndpoints(t *testing.T) {
	t.Parallel()
	res := &stubResolver{answers: map[string][]string{
		"a.example":   {"203.0.113.7", "2001:db8::7", "203.0.113.7"},
		"b.example":   {"198.51.100.9"},
		"lan.example": {"192.168.77.11"},
		"mixed":       {"203.0.113.7", "10.0.0.5"},
		"mapped":      {"::ffff:203.0.113.7"},
		"none":        {},
	}}
	many := make([]string, LaunchEgressMax+1)
	for i := range many {
		many[i] = netip.AddrFrom4([4]byte{203, 0, 113, byte(i + 1)}).String()
	}
	res.answers["many"] = many
	e := &LaunchEgress{Resolver: res, Private: []netip.Prefix{netip.MustParsePrefix("192.168.77.11/32")}}
	prov := func(base string) sqlc.Provider { return sqlc.Provider{Kind: "openai_compatible", BaseUrl: base} }
	install := func(p sqlc.Provider) sqlc.Provider { p.OrganizationID = mustInstallID(); return p }
	ep := func(c string, p int32) runtime.Endpoint { return runtime.Endpoint{CIDR: c, Port: p} }

	ok := map[string]struct {
		p    sqlc.Provider
		want []runtime.Endpoint
	}{
		// Org A's provider yields only A's addresses, deduplicated and sorted.
		"org A":                {prov("https://a.example/v1"), []runtime.Endpoint{ep("203.0.113.7/32", 443), ep("2001:db8::7/128", 443)}},
		"org B":                {prov("http://b.example:8080"), []runtime.Endpoint{ep("198.51.100.9/32", 8080)}},
		"http default":         {prov("http://b.example"), []runtime.Endpoint{ep("198.51.100.9/32", 80)}},
		"v6 literal 3fff":      {prov("https://[3fff::1]:9443"), []runtime.Endpoint{ep("3fff::1/128", 9443)}},
		"v6 literal 2001:4860": {prov("https://[2001:4860::1]:9443"), []runtime.Endpoint{ep("2001:4860::1/128", 9443)}},
		"v6 literal 2003":      {prov("https://[2003::1]:9443"), []runtime.Endpoint{ep("2003::1/128", 9443)}},
		"v6 literal 2000":      {prov("https://[2000::1]:9443"), []runtime.Endpoint{ep("2000::1/128", 9443)}},
		"ip literal":           {prov("https://203.0.113.50:9443"), []runtime.Endpoint{ep("203.0.113.50/32", 9443)}},
		"allow-listed":         {install(prov("http://lan.example:9100")), []runtime.Endpoint{ep("192.168.77.11/32", 9100)}},
		"mapped v6":            {prov("https://mapped"), []runtime.Endpoint{ep("203.0.113.7/32", 443)}},
		"at the limit":         {prov("https://many-ok"), nil},
		"kind default":         {sqlc.Provider{Kind: string(KindAnthropicAPIKey)}, []runtime.Endpoint{ep("203.0.113.7/32", 443)}},
	}
	res.answers["many-ok"] = many[:LaunchEgressMax]
	res.answers["api.anthropic.com"] = []string{"203.0.113.7"}
	for name, c := range ok {
		t.Run(name, func(t *testing.T) {
			got, err := e.Endpoints(context.Background(), c.p)
			if err != nil {
				t.Fatal(err)
			}
			if name == "at the limit" {
				if len(got) != LaunchEgressMax {
					t.Errorf("got %d endpoints, want %d", len(got), LaunchEgressMax)
				}
				return
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
	before := len(res.calls)
	if _, err := e.Endpoints(context.Background(), prov("https://203.0.113.50")); err != nil || len(res.calls) != before {
		t.Errorf("an IP literal made a lookup (err %v)", err)
	}

	bad := map[string]sqlc.Provider{
		"private not allow-listed": prov("https://mixed"),
		// IMM-2732: the install list does not open an organization's provider.
		"org provider on the install list":         prov("http://lan.example:9100"),
		"org provider literal on the install list": prov("http://192.168.77.11:9100"),
		"private alone":    prov("http://lan2"),
		"literal private":  prov("http://10.1.2.3:9100"),
		"literal loopback": prov("http://127.0.0.1:8080"),
		// IMM-2487: ranges admission refuses for a provider block.
		"literal cgnat":           prov("http://100.64.0.1:8080"),
		"literal cgnat high":      prov("http://100.127.255.254:8080"),
		"literal benchmarking":    prov("http://198.18.0.1:8080"),
		"literal benchmarking 19": prov("http://198.19.255.1:8080"),
		"literal ietf":            prov("http://192.0.0.9:8080"),
		"literal multicast":       prov("http://224.0.0.1:8080"),
		"literal mapped lan":      prov("http://[::ffff:c0a8:a]:8080"),
		"literal mapped cgnat":    prov("http://[::ffff:100.64.0.1]:8080"),
		"literal expanded mapped": prov("http://[0:0:0:0:0:ffff:c0a8:a]:8080"),
		"literal v4 compatible":   prov("http://[::c0a8:a]:8080"),
		"literal v6 outside 2000": prov("http://[4000::1]:8080"),
		"literal 6to4":            prov("http://[2002:c0a8:a::1]:8080"),
		"literal teredo":          prov("http://[2001:0:4136::1]:8080"),
		"literal teredo short":    prov("http://[2001::1]:8080"),
		"literal v6 below 2000":   prov("http://[1fff::1]:8080"),
		"too many":                prov("https://many"),
		"no answers":              prov("https://none"),
		"no host":                 prov("https:///x"),
		"no default port":         prov("ftp://a.example"),
		"bad port":                prov("https://a.example:99999"),
	}
	res.answers["lan2"] = []string{"192.168.77.12"}
	for name, p := range bad {
		t.Run("refuses "+name, func(t *testing.T) {
			got, err := e.Endpoints(context.Background(), p)
			if !errors.Is(err, ErrLaunchEgress) || got != nil {
				t.Errorf("got %v, %v; want ErrLaunchEgress", got, err)
			}
		})
	}
	// A failed lookup fails the launch; there is no fallback.
	res.err = errors.New("no such host")
	if got, err := e.Endpoints(context.Background(), prov("https://a.example")); !errors.Is(err, ErrLaunchEgress) || got != nil {
		t.Errorf("lookup failure: got %v, %v", got, err)
	}
}

// TestLaunchEgressForOff: off by default, so no lookup is made and the launch
// carries nothing.
func TestLaunchEgressForOff(t *testing.T) {
	t.Parallel()
	res := &stubResolver{answers: map[string][]string{"a.example": {"203.0.113.7"}}}
	row := sqlc.Provider{Kind: "openai_compatible", BaseUrl: "https://a.example"}
	var nilAPI *ProviderAPI
	for name, p := range map[string]*ProviderAPI{"nil api": nilAPI, "unset": {}} {
		if got, err := p.LaunchEgressFor(context.Background(), row); got != nil || err != nil {
			t.Errorf("%s: got %v, %v", name, got, err)
		}
	}
	on := (&ProviderAPI{}).WithLaunchEgress(&LaunchEgress{Resolver: res})
	got, err := on.LaunchEgressFor(context.Background(), row)
	if err != nil || len(got) != 1 || len(res.calls) != 1 {
		t.Errorf("on: got %v, %v, %d lookups", got, err, len(res.calls))
	}
}

// A lookup failure's Go text (it names the cluster's DNS server) is logged,
// not returned: the user sees the provider's host only.
func TestLaunchEgressHidesResolverText(t *testing.T) {
	t.Parallel()
	core, logs := observer.New(zap.WarnLevel)
	detail := "lookup a.example on 10.96.0.10:53: no such host"
	e := &LaunchEgress{Resolver: &stubResolver{err: errors.New(detail)}, Log: zap.New(core)}
	_, err := e.Endpoints(context.Background(), sqlc.Provider{Kind: "openai_compatible", BaseUrl: "https://a.example"})
	if !errors.Is(err, ErrLaunchEgress) {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "a.example") || strings.Contains(err.Error(), "10.96.0.10") || strings.Contains(err.Error(), "no such host") {
		t.Errorf("error text = %q, want the host and no resolver detail", err)
	}
	if logs.Len() != 1 || !strings.Contains(logs.All()[0].ContextMap()["error"].(string), "10.96.0.10") {
		t.Errorf("log = %v, want the detail logged once", logs.All())
	}
}
